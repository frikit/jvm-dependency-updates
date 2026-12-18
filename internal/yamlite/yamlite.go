// Package yamlite reads the subset of YAML that build files use: block maps
// and lists, plain and quoted scalars, single-line or multi-line flow
// collections (with single-pair maps such as [key: value] in flow lists),
// block scalars, comments and one optional document start. Anchors,
// aliases, tags, complex keys and multi-document streams are rejected.
package yamlite

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind is the type of a node.
type Kind int

const (
	Scalar Kind = iota
	Map
	List
)

// Node is one YAML value with the 1-based line it starts on.
type Node struct {
	Kind    Kind
	Line    int
	Value   string  // Scalar: the decoded text; empty for null
	Quoted  bool    // Scalar: written in quotes
	Entries []Entry // Map, in file order
	Items   []*Node // List
}

// Entry is one key of a map.
type Entry struct {
	Key   string
	Line  int
	Value *Node
	// KeyQuoted is set for a key written in quotes, which is a string
	// whatever its text.
	KeyQuoted bool
}

// Get returns the value of key in a map, or nil.
func (n *Node) Get(key string) *Node {
	if n == nil || n.Kind != Map {
		return nil
	}
	for _, e := range n.Entries {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

// Text returns a scalar's value; ok is false for maps, lists and nil.
func (n *Node) Text() (value string, ok bool) {
	if n == nil || n.Kind != Scalar {
		return "", false
	}
	return n.Value, true
}

// Null reports whether n is absent or an empty unquoted scalar.
func (n *Node) Null() bool {
	return n == nil || n.Kind == Scalar && !n.Quoted && (n.Value == "" || n.Value == "~" || n.Value == "null")
}

// Error is a parse error with its line.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

// Unsupported reports whether the error is for YAML this package does not
// read (anchors, aliases, tags, directives, more than one document, complex
// keys, deep nesting) rather than for text that is not YAML.
func (e *Error) Unsupported() bool {
	return strings.HasSuffix(e.Msg, "not supported") || strings.HasPrefix(e.Msg, "nested deeper than")
}

type line struct {
	num    int // 1-based, in line feeds
	idx    int // in parser.raw
	indent int
	text   string // without indentation and comment
}

type parser struct {
	raw []string // source lines, for block and quoted scalars
	// nums are the raw lines' numbers, brks the breaks that end them
	// (splitLines).
	nums    []int
	brks    []string
	lines   []line
	pos     int
	depth   int
	dupes   bool
	libyaml bool
}

// Options change how ParseWith reads a document.
type Options struct {
	// DuplicateKeys keeps every entry of a map whose key repeats, in file
	// order, instead of failing (Get returns the first).
	DuplicateKeys bool
	// LibYAML reads as libyaml (0.2.5, which serde_yaml reads with) does
	// where it differs from SnakeYAML. It refuses, in a flow collection, a
	// ':' in a plain scalar followed by one of ,?[]{} ("[a:]", "{a:?}",
	// "[a :,b]"; "found unexpected ':'"), and a key whose ':' is on a later
	// line ("[a\n  : x]"); and a key whose ':' is more than 1024 bytes
	// after its start ("could not find expected ':'"), libyaml's limits on
	// a simple key. A carriage return, NEL, LS and PS are line breaks, as
	// the line feed is: a folded scalar takes a space for one ("[a<NEL>b]"
	// is "a b"), but keeps an LS or PS, and a line feed for each blank line
	// ("[a\n\nb]" is "a\nb"). A flow collection may go on at any
	// indentation, and a quoted scalar over lines too ("a: \"x\ny\"" is
	// "x y"). A flow node that starts with '?' is an explicit key ("{?a:
	// x}", "[?a]"), which the simple-key limits do not apply to; elsewhere
	// it fails.
	LibYAML bool
}

// maxSimpleKey is how many bytes after its start libyaml looks for the ':'
// of a key.
const maxSimpleKey = 1024

// splitLines splits src into lines at each line feed (a carriage return
// before it dropped) and, for libyaml, also at the other line breaks
// libyaml (YAML 1.1) has: a carriage return, NEL, LS and PS. It returns
// each line's 1-based number, counted in line feeds as an editor does,
// and the break that ends it: "" for the last, an LS or PS as is, else a
// line feed (the form libyaml reads the others in).
func splitLines(src string, libyaml bool) (raws []string, nums []int, brks []string) {
	num, start := 1, 0
	for i := 0; i < len(src); {
		n, brk := 0, "\n"
		switch c := src[i]; {
		case c == '\n':
			n = 1
		case c == '\r' && i+1 < len(src) && src[i+1] == '\n':
			n = 2
		case !libyaml:
		case c == '\r':
			n = 1
		case c == 0xc2 && src[i+1] == 0x85: // NEL; src is valid UTF-8
			n = 2
		case c == 0xe2 && src[i+1] == 0x80 && (src[i+2] == 0xa8 || src[i+2] == 0xa9): // LS, PS
			n, brk = 3, src[i:i+3]
		}
		if n == 0 {
			i++
			continue
		}
		raws, nums, brks = append(raws, src[start:i]), append(nums, num), append(brks, brk)
		if src[i+n-1] == '\n' {
			num++
		}
		i += n
		start = i
	}
	last := src[start:]
	if !libyaml {
		last = strings.TrimSuffix(last, "\r")
	}
	return append(raws, last), append(nums, num), append(brks, "")
}

// maxDepth limits nesting, so that hostile input such as "- - - ..." or
// "[[[..." cannot take quadratic time or exhaust the stack.
const maxDepth = 128

// Parse reads one YAML document. An empty document yields a null scalar.
// A map key that repeats fails.
func Parse(data []byte) (*Node, error) { return ParseWith(data, Options{}) }

// ParseWith reads one YAML document as Parse does, with options.
func ParseWith(data []byte, o Options) (*Node, error) {
	if !utf8.Valid(data) {
		return nil, &Error{1, "not valid UTF-8"}
	}
	src := strings.TrimPrefix(string(data), "\ufeff")
	var lines []line
	started, ended := false, false
	raws, nums, brks := splitLines(src, o.LibYAML)
	for i, raw := range raws {
		num := nums[i]
		body := strings.TrimLeft(raw, " ")
		indent := len(raw) - len(body)
		text, err := stripComment(body, o.LibYAML)
		if err != nil {
			return nil, &Error{num, err.Error()}
		}
		text = strings.TrimRight(text, " \t")
		if text == "" {
			continue
		}
		if indent == 0 && strings.HasPrefix(text, "%") {
			return nil, &Error{num, "directives are not supported"}
		}
		if indent == 0 && (text == "---" || strings.HasPrefix(text, "--- ")) {
			if started || len(lines) > 0 {
				return nil, &Error{num, "multiple documents are not supported"}
			}
			started = true
			if text = strings.TrimSpace(text[3:]); text == "" {
				continue
			}
		}
		if indent == 0 && text == "..." {
			ended = true
			continue
		}
		if ended {
			return nil, &Error{num, "content after document end"}
		}
		lines = append(lines, line{num, i, indent, text})
	}
	if len(lines) == 0 {
		return &Node{Kind: Scalar, Line: 1}, nil
	}
	p := &parser{raw: raws, nums: nums, brks: brks, lines: lines, dupes: o.DuplicateKeys, libyaml: o.LibYAML}
	n, err := p.block(lines[0].indent)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.lines) {
		l := p.lines[p.pos]
		return nil, &Error{l.num, "unexpected indentation"}
	}
	return n, nil
}

// stripComment removes a trailing comment. A '#' starts a comment at the
// start of the text or after whitespace, outside quotes; a quote opens only
// where a scalar can start, with libyaml also after the '?' of an explicit
// flow key ("{?'a # b': x}").
func stripComment(s string, libyaml bool) (string, error) {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '"':
			if c == '\\' {
				i++
			} else if c == '"' {
				quote = 0
			}
		case quote == '\'':
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					quote = 0
				}
			}
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i], nil
		case (c == '"' || c == '\'') && (i == 0 || strings.IndexByte(" \t[{,", s[i-1]) >= 0 || afterQuotedKey(s, i) || libyaml && afterExplicit(s, i)):
			quote = c
		}
	}
	return s, nil
}

// afterExplicit reports whether s[i] follows the '?' that starts an
// explicit flow key, as in {?"a": x}.
func afterExplicit(s string, i int) bool {
	return i >= 1 && s[i-1] == '?' && (i == 1 || strings.IndexByte(" \t[{,", s[i-2]) >= 0)
}

// afterQuotedKey reports whether s[i] follows the ':' of a quoted key, as
// in ["key":"value"], where a quoted value may start without a space.
func afterQuotedKey(s string, i int) bool {
	return i >= 2 && s[i-1] == ':' && (s[i-2] == '"' || s[i-2] == '\'')
}

func (p *parser) peek() *line {
	if p.pos < len(p.lines) {
		return &p.lines[p.pos]
	}
	return nil
}

// structural returns the next line, rejecting tab indentation there.
func (p *parser) structural() (*line, error) {
	l := p.peek()
	if l != nil && strings.HasPrefix(l.text, "\t") {
		return nil, &Error{l.num, "tab used for indentation"}
	}
	return l, nil
}

func isItem(text string) bool { return text == "-" || strings.HasPrefix(text, "- ") }

// block parses the map or list whose lines start at indent.
func (p *parser) block(indent int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	l, err := p.structural()
	if err != nil {
		return nil, err
	}
	if p.depth > maxDepth {
		return nil, &Error{l.num, fmt.Sprintf("nested deeper than %d levels", maxDepth)}
	}
	if isItem(l.text) {
		return p.list(indent)
	}
	if _, _, ok, err := splitKey(l.text); err != nil && !p.quoteGoesOn(l.text) {
		return nil, &Error{l.num, err.Error()}
	} else if !ok {
		// A lone scalar or flow value at block level (e.g. the whole document).
		p.pos++
		return p.value(l.num, l.text, indent)
	}
	return p.mapping(indent)
}

func (p *parser) list(indent int) (*Node, error) {
	n := &Node{Kind: List, Line: p.peek().num}
	for {
		l, err := p.structural()
		if err != nil {
			return nil, err
		}
		if l == nil || l.indent < indent {
			return n, nil
		}
		if l.indent > indent {
			return nil, &Error{l.num, "unexpected indentation"}
		}
		if !isItem(l.text) {
			return n, nil
		}
		rest := strings.TrimLeft(l.text[1:], " ")
		if rest == "" {
			p.pos++
			item, err := p.nested(l.num, indent, false)
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, item)
			continue
		}
		col := l.indent + len(l.text) - len(rest)
		if _, _, ok, _ := splitKey(rest); ok || isItem(rest) || emptyKey(rest) {
			// "- key: value" or "- - x": the rest opens a block at its own column.
			l.indent, l.text = col, rest
			item, err := p.block(col)
			if err != nil {
				return nil, err
			}
			n.Items = append(n.Items, item)
			continue
		}
		p.pos++
		item, err := p.value(l.num, rest, indent)
		if err != nil {
			return nil, err
		}
		n.Items = append(n.Items, item)
	}
}

func (p *parser) mapping(indent int) (*Node, error) {
	n := &Node{Kind: Map, Line: p.peek().num}
	seen := map[string]bool{}
	for {
		l, err := p.structural()
		if err != nil {
			return nil, err
		}
		if l == nil || l.indent < indent {
			return n, nil
		}
		if l.indent > indent {
			return nil, &Error{l.num, "unexpected indentation"}
		}
		if isItem(l.text) {
			return nil, &Error{l.num, "list item where a map key was expected"}
		}
		key, rest, ok, err := splitKey(l.text)
		if err != nil {
			return nil, &Error{l.num, err.Error()}
		}
		if !ok {
			return nil, &Error{l.num, "expected a map key"}
		}
		if p.libyaml {
			if keyColon(l.text) > maxSimpleKey {
				return nil, &Error{l.num, "could not find expected ':' within 1024 bytes of a key"}
			}
		}
		quoted := l.text[0] == '"' || l.text[0] == '\''
		if seen[key] && !p.dupes {
			return nil, &Error{l.num, fmt.Sprintf("duplicate key %q", key)}
		}
		seen[key] = true
		p.pos++
		var v *Node
		if rest == "" {
			v, err = p.nested(l.num, indent, true)
		} else {
			v, err = p.value(l.num, rest, indent)
		}
		if err != nil {
			return nil, err
		}
		n.Entries = append(n.Entries, Entry{Key: key, Line: l.num, Value: v, KeyQuoted: quoted})
	}
}

// nested parses the block below a key or dash that has no inline value. A
// map value may be a list at the same indentation as its key.
func (p *parser) nested(num, indent int, inMap bool) (*Node, error) {
	l := p.peek()
	if l != nil && (l.indent > indent || inMap && l.indent == indent && isItem(l.text)) {
		return p.block(l.indent)
	}
	return &Node{Kind: Scalar, Line: num}, nil
}

// splitKey splits "key: value" or "key:". ok is false when text is not a
// map entry.
func splitKey(text string) (key, rest string, ok bool, err error) {
	if text[0] == '"' || text[0] == '\'' {
		end, err := quoteEnd(text)
		if err != nil {
			return "", "", false, err
		}
		after := strings.TrimLeft(text[end:], " ")
		if !strings.HasPrefix(after, ":") || len(after) > 1 && after[1] != ' ' {
			return "", "", false, nil
		}
		key, err = unquote(text[:end])
		return key, strings.TrimLeft(after[1:], " "), err == nil, err
	}
	if strings.IndexByte("[{", text[0]) >= 0 {
		return "", "", false, nil
	}
	if strings.HasPrefix(text, "? ") || text == "?" {
		return "", "", false, fmt.Errorf("complex keys are not supported")
	}
	if emptyKey(text) {
		return "", "", false, errEmptyKey
	}
	for i := 0; i < len(text); i++ {
		if text[i] == ':' && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t') {
			return strings.TrimRight(text[:i], " \t"), strings.TrimLeft(text[i+1:], " \t"), true, nil
		}
	}
	return "", "", false, nil
}

// keyColon is the offset in text of the ':' after the key splitKey finds.
func keyColon(text string) int {
	i := 0
	if text[0] == '"' || text[0] == '\'' {
		i, _ = quoteEnd(text)
	}
	for ; i < len(text); i++ {
		if text[i] == ':' && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t') {
			break
		}
	}
	return i
}

// emptyKey reports whether text starts with a ':' that marks a value, with
// no key before it (": x"). libyaml and SnakeYAML fail on it in a block
// map; the one case libyaml reads, a document of one such entry, fails
// Pants as a map with a null key.
func emptyKey(text string) bool {
	return text[0] == ':' && (len(text) == 1 || text[1] == ' ' || text[1] == '\t')
}

var errEmptyKey = errors.New("expected a key before ':'")

// value parses an inline value: a scalar, a flow collection that may span
// more lines, or a plain scalar folded over more-indented lines.
func (p *parser) value(num int, text string, indent int) (*Node, error) {
	switch text[0] {
	case '&':
		return nil, &Error{num, "anchors are not supported"}
	case '*':
		return nil, &Error{num, "aliases are not supported"}
	case '!':
		return nil, &Error{num, "tags are not supported"}
	case '|', '>':
		return p.blockScalar(num, text, indent)
	case '@', '`':
		return nil, &Error{num, fmt.Sprintf("a plain scalar cannot start with %q", text[0])}
	case '[', '{':
		// The lines are joined as they are read, and only the new text is
		// scanned for the brackets that close the collection: rescanning
		// it all made a long multi-line collection take quadratic time.
		var breaks []int
		var b strings.Builder
		sc := flowScanner{libyaml: p.libyaml}
		for cur, idx := text, p.lines[p.pos-1].idx; ; {
			sc.scan(cur)
			if p.libyaml && sc.quote != 0 {
				// A quoted scalar that goes on over lines is read from the
				// source lines, in which a '#' is text.
				b.WriteString(cur[:sc.start])
				// A break inside it, for a key's simpleKey check.
				breaks = append(breaks, b.Len()+1)
				full := strings.TrimLeft(p.raw[idx], " ")
				i, rest, ok := p.quoteLines(&b, sc.quote, cur[sc.start:]+full[len(strings.TrimRight(full, " \t")):], 1, idx)
				if !ok {
					return nil, &Error{num, "unterminated flow collection"}
				}
				for p.pos < len(p.lines) && p.lines[p.pos].idx <= i {
					p.pos++
				}
				rest, _ = stripComment(rest, true)
				cur, idx = strings.TrimRight(rest, " \t"), i
				sc.closeQuote()
				continue
			}
			b.WriteString(cur)
			if sc.closed() {
				break
			}
			l := p.peek()
			// libyaml does not check the indentation in a flow collection.
			if l == nil || !p.libyaml && (l.indent < indent || l.indent == indent && l.text[0] != ']' && l.text[0] != '}') {
				return nil, &Error{num, "unterminated flow collection"}
			}
			breaks = append(breaks, b.Len())
			b.WriteString(p.fold(idx, l.idx))
			cur, idx = l.text, l.idx
			sc.newLine()
			p.pos++
		}
		text = b.String()
		f := &flow{s: text, line: num, dupes: p.dupes, libyaml: p.libyaml, breaks: breaks}
		n, err := f.parse()
		if err != nil {
			return nil, err
		}
		f.space()
		if f.i < len(f.s) {
			return nil, &Error{num, "unexpected text after flow collection"}
		}
		return n, nil
	case '"', '\'':
		if p.quoteGoesOn(text) {
			return p.quotedLines(num, text)
		}
		end, err := quoteEnd(text)
		if err != nil {
			return nil, &Error{num, err.Error()}
		}
		if strings.TrimSpace(text[end:]) != "" {
			return nil, &Error{num, "unexpected text after quoted scalar"}
		}
		v, err := unquote(text[:end])
		if err != nil {
			return nil, &Error{num, err.Error()}
		}
		return &Node{Kind: Scalar, Line: num, Value: v, Quoted: true}, nil
	}
	if emptyKey(text) {
		return nil, &Error{num, errEmptyKey.Error()}
	}
	var b strings.Builder
	b.WriteString(text)
	for {
		l := p.peek()
		if l == nil || l.indent <= indent {
			break
		}
		if emptyKey(l.text) {
			return nil, &Error{l.num, errEmptyKey.Error()}
		}
		if _, _, ok, _ := splitKey(l.text); ok {
			return nil, &Error{l.num, "unexpected map key after a scalar"}
		}
		b.WriteString(p.fold(p.lines[p.pos-1].idx, l.idx))
		b.WriteString(l.text)
		p.pos++
	}
	text = b.String()
	if _, _, ok, _ := splitKey(text); ok {
		return nil, &Error{num, "nested map on one line is not supported"}
	}
	return &Node{Kind: Scalar, Line: num, Value: text}, nil
}

// fold is what a scalar folded over lines puts between source lines from
// and to: a space. With LibYAML it is what libyaml puts: a line feed for
// each blank line between them (a space when there is none), and an LS or
// PS that ends line from before them.
func (p *parser) fold(from, to int) string {
	if !p.libyaml {
		return " "
	}
	lead := p.brks[from]
	var trail strings.Builder
	for i := from + 1; i < to; i++ {
		if strings.TrimLeft(p.raw[i], " \t") == "" {
			trail.WriteString(p.brks[i])
		}
	}
	if lead == "\n" {
		if trail.Len() == 0 {
			return " "
		}
		return trail.String()
	}
	return lead + trail.String()
}

// foldBlock writes to b the lines of a block scalar as libyaml joins them:
// the break that ends a line, then the breaks of the blank lines after it.
// In a folded scalar, a line feed between two lines that do not start with
// a blank is a space when no blank line comes between, and is dropped when
// one does.
func (p *parser) foldBlock(b *strings.Builder, body, brks []string, folded bool) {
	var trail strings.Builder
	prev := -1
	for i, l := range body {
		if l == "" {
			trail.WriteString(brks[i])
			continue
		}
		if prev >= 0 {
			if lead := brks[prev]; !folded || lead != "\n" || isBlank(body[prev][0]) || isBlank(l[0]) {
				b.WriteString(lead)
			} else if trail.Len() == 0 {
				b.WriteByte(' ')
			}
		}
		b.WriteString(trail.String())
		trail.Reset()
		b.WriteString(l)
		prev = i
	}
}

// isBlank reports whether c is a space or a tab.
func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// quoteGoesOn reports whether text starts a quoted scalar that LibYAML
// reads on over the next lines: one its line does not close.
func (p *parser) quoteGoesOn(text string) bool {
	if !p.libyaml || text[0] != '"' && text[0] != '\'' {
		return false
	}
	_, err := quoteEnd(text)
	return err != nil
}

// quotedLines reads a quoted scalar that text, on the line read last,
// starts and a later line closes, as libyaml does: from the source lines,
// in which a '#' is text, at any indentation. A line break folds as in
// fold, the blanks around it dropped; a backslash before it in a
// double-quoted scalar drops it, and the blanks after it.
func (p *parser) quotedLines(num int, text string) (*Node, error) {
	open := p.lines[p.pos-1]
	// The text keeps the blanks that end its line, which the scan needs.
	body := strings.TrimLeft(p.raw[open.idx], " ")
	var b strings.Builder
	i, rest, ok := p.quoteLines(&b, text[0], text+body[len(strings.TrimRight(body, " \t")):], 1, open.idx)
	if !ok {
		return nil, &Error{num, "unterminated quoted scalar"}
	}
	if r := strings.TrimLeft(rest, " \t"); r != "" && (r[0] != '#' || len(r) == len(rest)) {
		return nil, &Error{p.nums[i], "unexpected text after quoted scalar"}
	}
	for p.pos < len(p.lines) && p.lines[p.pos].idx <= i {
		p.pos++
	}
	v, err := unquote(b.String())
	if err != nil {
		return nil, &Error{num, err.Error()}
	}
	return &Node{Kind: Scalar, Line: num, Value: v, Quoted: true}, nil
}

// quoteLines writes to b a quoted scalar with quote q that goes on from
// cur, the text of source line i (with the blanks that end it) scanned
// from start, as libyaml reads one: up to its closing quote, the lines
// folded as fold does, the blanks around each break dropped; a backslash
// that ends a line of a double-quoted scalar drops the break, and the
// blanks after it. It returns the line of the closing quote and its text
// after the quote; ok is false when no line closes it.
func (p *parser) quoteLines(b *strings.Builder, q byte, cur string, start, i int) (int, string, bool) {
	var trail strings.Builder
	for {
		end, esc := quotedEnd(cur, q, start)
		if end >= 0 {
			b.WriteString(cur[:end+1])
			return i, cur[end+1:], true
		}
		t := strings.TrimRight(cur, " \t")
		switch {
		case esc:
			t = cur[:len(cur)-1]
		case q == '"' && len(t) < len(cur) && (len(t)-len(strings.TrimRight(t, "\\")))%2 == 1:
			// "\ " escapes the blank.
			t = cur[:len(t)+1]
		}
		b.WriteString(t)
		lead := p.brks[i]
		trail.Reset()
		for i++; i < len(p.raw) && strings.TrimLeft(p.raw[i], " \t") == ""; i++ {
			trail.WriteString(p.brks[i])
		}
		if i == len(p.raw) {
			return i, "", false
		}
		switch {
		case esc:
		case lead == "\n" && trail.Len() == 0:
			b.WriteByte(' ')
		case lead == "\n":
		default:
			b.WriteString(lead)
		}
		b.WriteString(trail.String())
		cur, start = strings.TrimLeft(p.raw[i], " \t"), 0
	}
}

// quotedEnd returns the index in s of the quote q that closes a quoted
// scalar, scanning from start, or -1; esc is set when s ends in a
// backslash that escapes the line break in a double-quoted scalar.
func quotedEnd(s string, q byte, start int) (end int, esc bool) {
	for i := start; i < len(s); i++ {
		switch {
		case q == '"' && s[i] == '\\':
			if i+1 == len(s) {
				return -1, true
			}
			i++
		case s[i] == q && q == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
		case s[i] == q:
			return i, false
		}
	}
	return -1, false
}

// flowScanner finds where a flow collection that spans lines ends: it
// counts the brackets of each line as the line is added, outside quoted
// scalars, which may go on over lines. A quote opens a scalar at the start
// or after one of " \t[{,:", the start of a line included (the lines are
// joined with a space). A backslash that ends a line in a double-quoted
// scalar escapes that space. With libyaml a quote opens a scalar only
// where a node starts, as libyaml reads it: after one of [{,? or a ':'
// that a blank or a quoted key comes before; else it is text of a plain
// scalar ("[a \"b]").
type flowScanner struct {
	depth   int
	quote   byte // the open quoted scalar's quote, or 0
	start   int  // where the open quoted scalar starts in the line
	libyaml bool
	// sig is the last byte outside quoted scalars that is not a blank,
	// blank is set when a blank or line break came after it, and colonQ
	// when sig is a ':' right after a quoted scalar.
	sig           byte
	blank, colonQ bool
}

// newLine marks a line break.
func (sc *flowScanner) newLine() { sc.blank = true }

// opens reports whether a quote at s[i] opens a quoted scalar.
func (sc *flowScanner) opens(s string, i int) bool {
	if !sc.libyaml {
		return i == 0 || strings.IndexByte(" \t[{,:", s[i-1]) >= 0
	}
	return sc.sig == 0 || strings.IndexByte("[{,?", sc.sig) >= 0 || sc.sig == ':' && (sc.blank || sc.colonQ)
}

// closeQuote marks the end of the open quoted scalar.
func (sc *flowScanner) closeQuote() {
	sc.sig, sc.quote, sc.blank = sc.quote, 0, false
}

// scan reads the next line of the collection.
func (sc *flowScanner) scan(s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case sc.quote == '"':
			if c == '\\' {
				i++
			} else if c == '"' {
				sc.closeQuote()
			}
		case sc.quote == '\'':
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					sc.closeQuote()
				}
			}
		case c == ' ' || c == '\t':
			sc.blank = true
		case (c == '"' || c == '\'') && sc.opens(s, i):
			sc.quote, sc.start = c, i
		default:
			switch c {
			case '[', '{':
				sc.depth++
			case ']', '}':
				sc.depth--
			}
			sc.colonQ = c == ':' && !sc.blank && (sc.sig == '"' || sc.sig == '\'')
			sc.sig, sc.blank = c, false
		}
	}
}

// closed reports whether every bracket opened so far is closed.
func (sc *flowScanner) closed() bool { return sc.quote == 0 && sc.depth <= 0 }

// quoteEnd returns the index just past the closing quote of the scalar at
// the start of s.
func quoteEnd(s string) (int, error) {
	q := s[0]
	for i := 1; i < len(s); i++ {
		switch {
		case q == '"' && s[i] == '\\':
			i++
		case s[i] == q && q == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
		case s[i] == q:
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("unterminated quoted scalar")
}

func unquote(s string) (string, error) {
	if s[0] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	var b strings.Builder
	body := s[1 : len(s)-1]
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i == len(body) {
			return "", fmt.Errorf("bad escape at end of string")
		}
		switch e := body[i]; e {
		case '0':
			b.WriteByte(0)
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 't', '\t':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'v':
			b.WriteByte('\v')
		case 'f':
			b.WriteByte('\f')
		case 'r':
			b.WriteByte('\r')
		case 'e':
			b.WriteByte(0x1b)
		case ' ', '"', '/', '\\':
			b.WriteByte(e)
		case 'x', 'u', 'U':
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
			if i+n >= len(body) {
				return "", fmt.Errorf("short \\%c escape", e)
			}
			r, err := strconv.ParseUint(body[i+1:i+1+n], 16, 32)
			if err != nil {
				return "", fmt.Errorf("bad \\%c escape", e)
			}
			b.WriteRune(rune(r))
			i += n
		default:
			return "", fmt.Errorf("unknown escape \\%c", e)
		}
	}
	return b.String(), nil
}

// flow parses a flow collection held on one logical line.
type flow struct {
	s       string
	i       int
	line    int
	depth   int
	dupes   bool
	libyaml bool
	// breaks are the offsets in s where the source lines were joined.
	breaks []int
}

// blank is the length of the blank at s[i], 0 for none: a space or tab,
// and for LibYAML what fold joins lines with, a line feed, LS or PS (the
// lines hold no line break).
func (f *flow) blank(i int) int {
	switch {
	case i == len(f.s):
		return 0
	case f.s[i] == ' ' || f.s[i] == '\t':
		return 1
	case !f.libyaml:
		return 0
	case f.s[i] == '\n':
		return 1
	case strings.HasPrefix(f.s[i:], "\u2028") || strings.HasPrefix(f.s[i:], "\u2029"):
		return 3
	}
	return 0
}

func (f *flow) space() {
	for n := f.blank(f.i); n > 0; n = f.blank(f.i) {
		f.i += n
	}
}

func (f *flow) err(msg string) error { return &Error{f.line, msg} }

// simpleKey checks, for LibYAML, that the ':' at the reader's position is
// on the line of the key that starts at start, and at most 1024 bytes
// after it: else libyaml does not take it as the key's.
func (f *flow) simpleKey(start int) error {
	if !f.libyaml {
		return nil
	}
	if i, _ := slices.BinarySearch(f.breaks, start); i < len(f.breaks) && f.breaks[i] < f.i {
		return f.err("a key and its ':' on different lines")
	}
	if f.i-start > maxSimpleKey {
		return f.err("could not find expected ':' within 1024 bytes of a key")
	}
	return nil
}

func (f *flow) parse() (*Node, error) {
	if f.depth++; f.depth > maxDepth {
		return nil, f.err(fmt.Sprintf("nested deeper than %d levels", maxDepth))
	}
	defer func() { f.depth-- }()
	f.space()
	if f.i == len(f.s) {
		return nil, f.err("unexpected end of flow collection")
	}
	switch f.s[f.i] {
	case '[':
		f.i++
		n := &Node{Kind: List, Line: f.line}
		for {
			f.space()
			if f.i < len(f.s) && f.s[f.i] == ']' {
				f.i++
				return n, nil
			}
			start := f.i
			explicit := f.explicitKey()
			item := &Node{Kind: Scalar, Line: f.line}
			var err error
			if explicit && f.i < len(f.s) && strings.IndexByte(":,]", f.s[f.i]) >= 0 {
				// An empty explicit key: libyaml 0.2.5 (parser.c,
				// parse_flow_sequence_entry_mapping_key) skips the token
				// after it, so that "[?, a]" and "[?: x]" fail, but
				// "[?, ]" and "[?: ]" are a null key and value.
				f.i++
				f.space()
			} else if item, err = f.parse(); err != nil {
				return nil, err
			}
			f.space()
			if colon := f.i < len(f.s) && f.s[f.i] == ':'; colon || explicit {
				// "[key: value]", "[?key]": a map of one entry.
				if item.Kind != Scalar {
					return nil, f.err("complex keys are not supported")
				}
				v := &Node{Kind: Scalar, Line: f.line}
				if colon {
					if !explicit {
						if err := f.simpleKey(start); err != nil {
							return nil, err
						}
					}
					f.i++
					if v, err = f.pairValue(); err != nil {
						return nil, err
					}
				}
				item = &Node{Kind: Map, Line: f.line, Entries: []Entry{{Key: item.Value, Line: f.line, Value: v, KeyQuoted: item.Quoted}}}
			}
			n.Items = append(n.Items, item)
			if err := f.separator(']'); err != nil {
				return nil, err
			}
		}
	case '{':
		f.i++
		n := &Node{Kind: Map, Line: f.line}
		seen := map[string]bool{}
		for {
			f.space()
			if f.i < len(f.s) && f.s[f.i] == '}' {
				f.i++
				return n, nil
			}
			start := f.i
			explicit := f.explicitKey()
			k := &Node{Kind: Scalar, Line: f.line} // "{?: x}" has a null key
			var err error
			if !explicit || f.i < len(f.s) && strings.IndexByte(":,}", f.s[f.i]) < 0 {
				if k, err = f.parse(); err != nil {
					return nil, err
				}
			}
			if k.Kind != Scalar && explicit {
				return nil, f.err("complex keys are not supported")
			}
			if k.Kind != Scalar {
				return nil, f.err("flow map keys must be scalars")
			}
			if seen[k.Value] && !f.dupes {
				return nil, f.err(fmt.Sprintf("duplicate key %q", k.Value))
			}
			seen[k.Value] = true
			f.space()
			v := &Node{Kind: Scalar, Line: f.line}
			if f.i < len(f.s) && f.s[f.i] == ':' {
				if !explicit {
					if err := f.simpleKey(start); err != nil {
						return nil, err
					}
				}
				f.i++
				if v, err = f.pairValue(); err != nil {
					return nil, err
				}
			}
			n.Entries = append(n.Entries, Entry{Key: k.Value, Line: f.line, Value: v, KeyQuoted: k.Quoted})
			if err := f.separator('}'); err != nil {
				return nil, err
			}
		}
	case '"', '\'':
		end, err := quoteEnd(f.s[f.i:])
		if err != nil {
			return nil, f.err(err.Error())
		}
		v, err := unquote(f.s[f.i : f.i+end])
		if err != nil {
			return nil, f.err(err.Error())
		}
		f.i += end
		return &Node{Kind: Scalar, Line: f.line, Value: v, Quoted: true}, nil
	case '&':
		return nil, f.err("anchors are not supported")
	case '*':
		return nil, f.err("aliases are not supported")
	case '!':
		return nil, f.err("tags are not supported")
	case '|', '>', ',', ']', '}', '@', '`', '%', ':':
		// '@', '`' and '%' are indicators no plain scalar starts with. In
		// a flow collection ':' always marks a value, and a node cannot
		// start with it: libyaml and SnakeYAML have no empty key ("{: x}")
		// and no ":x" scalar there.
		return nil, f.err(fmt.Sprintf("unexpected %q in flow collection", f.s[f.i]))
	case '-':
		if f.i+1 == len(f.s) || f.blank(f.i+1) > 0 {
			return nil, f.err("unexpected list item in flow collection")
		}
	}
	// libyaml takes a '?' that starts a flow node as an explicit key
	// indicator, also before text ("{?a: x}"); one that is not where a
	// key starts (explicitKey) fails ("{a: ?b}").
	if f.s[f.i] == '?' && f.libyaml {
		return nil, f.err("unexpected '?' in flow collection")
	}
	if f.s[f.i] == '?' && f.blank(f.i+1) > 0 {
		return nil, f.err("complex keys are not supported")
	}
	// Plain scalar: ends at , ] } or at ':' followed by space or a delimiter.
	start := f.i
	for f.i < len(f.s) {
		c := f.s[f.i]
		if c == ',' || c == ']' || c == '}' || c == '[' || c == '{' {
			break
		}
		if f.libyaml && c == ':' && f.i+1 < len(f.s) && strings.IndexByte(",?[]{}", f.s[f.i+1]) >= 0 {
			return nil, f.err("found unexpected ':' in a plain scalar")
		}
		if c == ':' && (f.i+1 == len(f.s) || f.blank(f.i+1) > 0 || strings.IndexByte(",]}", f.s[f.i+1]) >= 0) {
			break
		}
		f.i++
	}
	v := strings.TrimRight(f.s[start:f.i], " \t")
	if f.libyaml {
		v = strings.TrimRight(v, " \t\n\u2028\u2029")
	}
	return &Node{Kind: Scalar, Line: f.line, Value: v}, nil
}

// explicitKey reads, for LibYAML, the '?' that starts an explicit key
// where a flow node starts a key, and the blanks after it.
func (f *flow) explicitKey() bool {
	if !f.libyaml || f.i == len(f.s) || f.s[f.i] != '?' {
		return false
	}
	f.i++
	f.space()
	return true
}

// pairValue parses the value after the ':' of a flow map entry: a null
// when the entry ends there.
func (f *flow) pairValue() (*Node, error) {
	f.space()
	if f.i < len(f.s) && f.s[f.i] != ',' && f.s[f.i] != '}' && f.s[f.i] != ']' {
		return f.parse()
	}
	return &Node{Kind: Scalar, Line: f.line}, nil
}

func (f *flow) separator(closer byte) error {
	f.space()
	if f.i == len(f.s) {
		return f.err("unterminated flow collection")
	}
	switch f.s[f.i] {
	case ',':
		f.i++
		return nil
	case closer:
		return nil
	}
	return f.err(fmt.Sprintf("expected ',' or %q in flow collection", closer))
}

// blockScalar reads a literal (|) or folded (>) scalar from the source lines
// below num that are blank or indented deeper than indent.
func (p *parser) blockScalar(num int, header string, indent int) (*Node, error) {
	folded := header[0] == '>'
	chomp, width := byte(0), 0
	for _, c := range []byte(header[1:]) {
		switch {
		case (c == '-' || c == '+') && chomp == 0:
			chomp = c
		case c >= '1' && c <= '9' && width == 0:
			width = indent + int(c-'0')
		default:
			return nil, &Error{num, "bad block scalar header " + header}
		}
	}
	// brks are the breaks that end the lines of body.
	var body, brks []string
	from := p.lines[p.pos-1].idx
	last := from
	for i := from + 1; i < len(p.raw); i++ {
		raw := p.raw[i]
		trimmed := strings.TrimLeft(raw, " ")
		if trimmed == "" {
			body, brks = append(body, ""), append(brks, p.brks[i])
			continue
		}
		in := len(raw) - len(trimmed)
		if in <= indent {
			break
		}
		if width == 0 {
			width = in
		}
		if in < width {
			return nil, &Error{p.nums[i], "block scalar line is less indented than its first line"}
		}
		body, brks = append(body, raw[width:]), append(brks, p.brks[i])
		last = i
	}
	body, brks = body[:last-from], brks[:last-from]
	for p.pos < len(p.lines) && p.lines[p.pos].idx <= last {
		p.pos++
	}
	// libyaml keeps an LS or PS that ends a line as it is, also in a
	// folded scalar.
	kept := func(i int) bool { return i >= 0 && len(brks[i]) == 3 }
	var b strings.Builder
	if p.libyaml {
		p.foldBlock(&b, body, brks, folded)
	}
	for i, l := range body {
		if p.libyaml {
			break
		}
		switch {
		case i == 0:
		case folded && l != "" && body[i-1] == "":
			// the blank line before already supplied the line break
		case kept(i - 1):
			b.WriteString(brks[i-1])
		case !folded || l == "" || strings.HasPrefix(l, " ") || strings.HasPrefix(body[i-1], " "):
			b.WriteByte('\n')
		default:
			b.WriteByte(' ')
		}
		b.WriteString(l)
	}
	v, end := b.String(), "\n"
	if kept(len(brks) - 1) {
		end = brks[len(brks)-1]
	}
	switch {
	case chomp == '-' || v == "":
	case chomp == '+':
		v += end
	default:
		v = strings.TrimRight(v, "\n") + end
	}
	return &Node{Kind: Scalar, Line: num, Value: v, Quoted: true}, nil
}
