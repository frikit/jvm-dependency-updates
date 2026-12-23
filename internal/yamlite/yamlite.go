// Package yamlite reads the subset of YAML that build files use: block maps
// and lists, plain and quoted scalars, single-line or multi-line flow
// collections (with single-pair maps such as [key: value] in flow lists),
// block scalars, explicit keys ("? key"), comments and one optional
// document start. It reads them as snakeyaml-engine 3.2 (Mill's and
// bleep's parser) does, or with Options.LibYAML as libyaml 0.2.5 does.
// Anchors, aliases, tags, directives, keys that are not scalars and
// multi-document streams are rejected.
//
// Tabs are read as the two parsers read them. A tab is a blank after a
// token on its line, in a flow collection and inside a scalar. A tab in
// the blanks a line starts with: snakeyaml-engine takes it as a blank
// before a node that does not start a block collection, also after a '-',
// '?' or ':' indicator ("-\tx" is a list) and after the spaces that indent
// the first node of a block ("a:\n  \tx"), and skips a line of blanks
// with one, but not after a block scalar; the line of a plain scalar that
// goes on after such a line or tab is not the scalar's ("[a\n  \tb]" fails).
// libyaml fails on one after an indicator, and on a line of blanks with one,
// but where a plain scalar goes on over the line: there a tab is a blank at
// a column deeper than the block the scalar is in, and fails at another.
//
// A "..." line at column 0 ends the document, also inside a quoted scalar
// or a flow collection; both parsers fail on text after it, and on one
// before the document starts. A block scalar may start at the column of
// its key or '-' ("a:", then "|"). snakeyaml-engine also ends a plain
// scalar at a line that starts with "---" and fails there, starts no plain
// scalar with '-' or '?' before ',' or ']' in a flow collection ("[?]"
// fails) but reads "? " there as an explicit key, takes the scalar after
// an explicit key whose own scalar has ended as the key's value ("? 'a'"
// then "  b" is {a: b}, as is "? a # c" then "  b"), which libyaml fails
// on, and fails on a block scalar whose first lines are blank lines deeper
// than the next line, unless that line starts at column 0.
package yamlite

import (
	"errors"
	"fmt"
	"math"
	"sort"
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

// Error is a parse error with its line. Msg names the problem and never
// repeats the text of the line, a key included, as a value cut wrong may be
// a password ("password: > S3cretPw", "{user, S3cretPw, S3cretPw}"). It
// quotes at most the indicators the syntax gives a meaning ('@', ']', the x
// of \x), each one of a fixed set (#210).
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
	// cmt is set when a comment ends the line; dir when it starts with a
	// '%' at column 0, a directive where a node starts and else text.
	cmt, dir bool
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
	// tabs are the source lines that hold only blanks and maybe a comment,
	// with a tab in the blanks; for LibYAML, read is set for each one a
	// scalar or flow collection reads (markTabs), which libyaml allows.
	tabs []tabLine
	// docIdx is the source line of the "---" marker, -1 for none.
	docIdx int
	// inKey is set, without LibYAML, while an explicit key is read: a plain
	// scalar in it ends at a comment or a tab before its next line, where
	// the key's value may start (explicitValue).
	inKey bool
	// after is the text after a quoted scalar on its line in an explicit
	// key, where the key's value starts ("? 'a' b"); tabEnd is set when a
	// tab before its next line ended a plain scalar in one ("? a", then
	// "  \t b"), after which the blanks before the value may hold a tab.
	// afterCol is the column after starts at, in characters, on a later
	// line than the key's (quotedLines): snakeyaml-engine fails on a
	// value there that is not deeper than the map.
	// afterIdx is the source line after is on, afterCmt set when a comment
	// ends it. head, -1 for none, is the source line explicitValue reads
	// after from, which the scalar readers take as the line read last
	// (cur), and headCmt is afterCmt for it.
	after    string
	afterCol int
	afterIdx int
	afterCmt bool
	head     int
	headCmt  bool
	tabEnd   bool
}

// tabLine is a source line of blanks, and maybe a comment, whose blanks
// hold a tab.
type tabLine struct {
	idx, col int // the line in parser.raw, and the column of its first tab
	read     bool
}

// Options change how ParseWith reads a document.
type Options struct {
	// DuplicateKeys keeps every entry of a map whose key repeats, in file
	// order, instead of failing (Get returns the first).
	DuplicateKeys bool
	// LibYAML reads as libyaml (0.2.5, and unsafe-libyaml 0.2.11, the Rust
	// port serde_yaml reads with) does where it differs from SnakeYAML. It
	// refuses, in a flow collection, a ':' in a plain scalar followed by one
	// of ,?[]{} ("[a:]", "{a:?}", "[a :,b]"; "found unexpected ':'"). A key
	// whose ':' is on a later line ("[a\n  : x]") or more than 1024 bytes
	// after its start ("could not find expected ':'") fails, libyaml's
	// limits on a simple key; without LibYAML it fails too, at 1024
	// characters, as in SnakeYAML. (unsafe-libyaml counts bytes there, as
	// Pants 2.33.2 does; PyYAML's libyaml 0.2.5 counts characters.) A
	// carriage return, NEL, LS and PS are line breaks, as the line feed is:
	// a folded scalar takes a space for one ("[a<NEL>b]" is "a b"), but
	// keeps an LS or PS, and a line feed for each blank line ("[a\n\nb]" is
	// "a\nb"). A tab after a block indicator ('-', '?', ':'), and one in
	// the blanks of a line of blanks or a comment that no plain scalar goes
	// on over, fails (see the package doc). A flow collection may go on at any
	// indentation, and a quoted scalar over lines too ("a: \"x\ny\"" is
	// "x y"). A flow node that starts with '?' is an explicit key ("{?a:
	// x}", "[?a]"), which the simple-key limits do not apply to; elsewhere
	// it fails, and a '#' right after it starts a comment ("{?#c"), as
	// after the header of a block scalar ("|#c"). A tab before a line of a
	// plain scalar is a blank ("a: x\n  \ty" is "x y"), but not at a column
	// of the block the scalar is in ("- [a\n\tb]" fails); a tab where a block
	// scalar's indentation is not known yet, or not reached, fails. A block
	// scalar at the end of the input without a line break ends without one.
	// A map key that is a list or a map is read, but fails with an error
	// whose ComplexKey is true, also a flow collection where a block key
	// starts ("- [a]: x"). A plain scalar goes on over a line that starts
	// with "---" but is no document start ("a" then "---x" is "a ---x"), a
	// '-' before ',' or ']' in a flow collection is a plain scalar ("[-]"),
	// and a block scalar may start below blank lines deeper than its first
	// line; snakeyaml-engine fails on these. An explicit key takes no value
	// but after a ':' (see the package doc).
	LibYAML bool
}

// maxSimpleKey is how many bytes (libyaml) or characters (SnakeYAML)
// after its start a parser looks for the ':' of a key.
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
	var tabs []tabLine
	started, ended := false, false
	docIdx := -1
	raws, nums, brks := splitLines(src, o.LibYAML)
	for i, raw := range raws {
		num := nums[i]
		body := strings.TrimLeft(raw, " ")
		indent := len(raw) - len(body)
		docStart := indent == 0 && marker(body, "---")
		if docStart {
			if started || len(lines) > 0 {
				return nil, &Error{num, "multiple documents are not supported"}
			}
			started, docIdx = true, i
			// The node on the line starts after the marker: its comments
			// and quotes are read from there.
			body = strings.TrimLeft(body[3:], " \t")
			raws[i] = body
		}
		if indent == 0 && !docStart && marker(body, "...") {
			// A document end marker, also inside a quoted scalar or a flow
			// collection, where libyaml and snakeyaml-engine fail on it. It
			// ends no document before the first node or "---": both fail
			// there too ("expected the node content").
			if rest := strings.TrimLeft(body[3:], " \t"); rest != "" && rest[0] != '#' {
				return nil, &Error{num, "content after document end"}
			}
			if !started && len(lines) == 0 {
				return nil, &Error{num, "a document end marker before the document"}
			}
			ended = true
			continue
		}
		text, cmt := stripComment(body, o.LibYAML)
		text = strings.TrimRight(text, " \t")
		if text == "" {
			if col := tabColumn(raws[i]); col >= 0 && !docStart {
				tabs = append(tabs, tabLine{idx: i, col: col})
			}
			continue
		}
		dir := indent == 0 && !docStart && strings.HasPrefix(text, "%")
		if dir && (ended || !started && len(lines) == 0) {
			return nil, &Error{num, "directives are not supported"}
		}
		if ended {
			return nil, &Error{num, "content after document end"}
		}
		if docStart && startsBlock(text) {
			// No block collection starts on the "---" line: libyaml and
			// snakeyaml-engine allow no simple key, '-' or '?' there.
			return nil, &Error{num, "a block collection cannot start on the document start line"}
		}
		lines = append(lines, line{num: num, idx: i, indent: indent, text: text, cmt: cmt, dir: dir})
	}
	p := &parser{raw: raws, nums: nums, brks: brks, lines: lines, dupes: o.DuplicateKeys, libyaml: o.LibYAML, tabs: tabs, docIdx: docIdx, head: -1}
	n := &Node{Kind: Scalar, Line: 1}
	if len(lines) > 0 {
		// The document's own scalar may go on at column 0.
		var err error
		if n, err = p.block(lines[0].indent, -1); err != nil {
			return nil, err
		}
		if _, err := p.structural(); err != nil {
			return nil, err
		}
		if p.pos < len(p.lines) {
			l := p.lines[p.pos]
			return nil, &Error{l.num, "unexpected indentation"}
		}
	}
	if p.libyaml {
		// libyaml skips a tab before the next token only in a flow
		// collection or after a token on the line: one in the blanks of a
		// line between nodes fails, as it would indent the line.
		for _, t := range p.tabs {
			if !t.read {
				return nil, &Error{p.nums[t.idx], msgTabBlank}
			}
		}
	}
	return n, nil
}

// marker reports whether body, a line at column 0, starts with the
// document marker m ("---" or "...") followed by a blank or the end of the
// line.
func marker(body, m string) bool {
	return strings.HasPrefix(body, m) && (len(body) == 3 || isBlank(body[3]))
}

// msgTabBlank is the error for a tab in the blanks of a line of blanks or
// a comment, where it is not valid.
const msgTabBlank = "tab in the indentation of a blank or comment line"

// tabColumn returns the column of the first tab in the blanks line starts
// with, -1 for none.
func tabColumn(line string) int {
	for i := 0; i < len(line) && isBlank(line[i]); i++ {
		if line[i] == '\t' {
			return i
		}
	}
	return -1
}

// tabsIn returns the lines of p.tabs between source lines from and to,
// both excluded.
func (p *parser) tabsIn(from, to int) []tabLine {
	i := sort.Search(len(p.tabs), func(i int) bool { return p.tabs[i].idx > from })
	j := i
	for j < len(p.tabs) && p.tabs[j].idx < to {
		j++
	}
	return p.tabs[i:j]
}

// markTabs records that a scalar or flow collection reads the lines of
// p.tabs between source lines from and to, both excluded.
func (p *parser) markTabs(from, to int) {
	ts := p.tabsIn(from, to)
	for i := range ts {
		ts[i].read = true
	}
}

// stripComment removes the comment that ends the text of a line, read as
// a line of a block collection, and reports whether it did. A '#' starts a
// comment at the start of the text and after a blank, and right after a
// token that is not a plain scalar: a quoted scalar, an indicator of a flow
// collection (flowScanner) and, for libyaml, the header of a block scalar
// ("|#c"). A quote opens a scalar only where a node starts: at the start of
// the text, after the indicators "- ", "? " and ": " and after a key's ':'.
func stripComment(s string, libyaml bool) (string, bool) {
	i := 0
node:
	for {
		for i < len(s) && isBlank(s[i]) {
			i++
		}
		if i == len(s) {
			return s, false
		}
		if strings.IndexByte("-?:", s[i]) >= 0 && (i+1 == len(s) || isBlank(s[i+1])) {
			i++
			continue
		}
		switch c := s[i]; c {
		case '#':
			return s[:i], true
		case '"', '\'':
			end, _ := quotedEnd(s, c, i+1)
			if end < 0 {
				return s, false // it goes on over lines
			}
			j := end + 1
			if j < len(s) && s[j] == '#' {
				return s[:j], true
			}
			k := j
			for k < len(s) && isBlank(s[k]) {
				k++
			}
			if k < len(s) && s[k] == ':' && (k+1 == len(s) || isBlank(s[k+1])) {
				i = k + 1
				continue node
			}
			if k > j && k < len(s) && (s[k] == '"' || s[k] == '\'') {
				// A second quoted scalar, the value snakeyaml-engine takes
				// after an explicit key ("? 'a' 'b #c'"): a '#' in it is
				// text. Anywhere else it fails.
				i = k
				continue node
			}
			return plainCut(s, j)
		case '[', '{':
			sc := flowScanner{libyaml: libyaml}
			if n := sc.scan(s[i:]); i+n < len(s) {
				return s[:i+n], true
			}
			return s, false
		case '|', '>':
			j := i + 1
			for j < len(s) && strings.IndexByte("+-123456789", s[j]) >= 0 {
				j++
			}
			if libyaml && j < len(s) && s[j] == '#' {
				return s[:j], true
			}
			return plainCut(s, j)
		}
		// A plain scalar, which may be a key.
		for j := i; j < len(s); j++ {
			switch {
			case s[j] == '#' && isBlank(s[j-1]):
				return s[:j], true
			case s[j] == ':' && (j+1 == len(s) || isBlank(s[j+1])):
				i = j + 1
				continue node
			}
		}
		return s, false
	}
}

// plainCut removes the comment that ends s, looking from from on as in a
// plain scalar: a '#' after a blank, or at the start of s.
func plainCut(s string, from int) (string, bool) {
	for j := from; j < len(s); j++ {
		if s[j] == '#' && (j == 0 || isBlank(s[j-1])) {
			return s[:j], true
		}
	}
	return s, false
}

func (p *parser) peek() *line {
	if p.pos < len(p.lines) {
		return &p.lines[p.pos]
	}
	return nil
}

// structural returns the next line, where a node starts: there a tab
// cannot indent, and a '%' at column 0 starts a directive.
func (p *parser) structural() (*line, error) {
	l := p.peek()
	switch {
	case l == nil:
	case l.dir:
		return nil, &Error{l.num, "directives are not supported"}
	case strings.HasPrefix(l.text, "\t"):
		return nil, &Error{l.num, "tab used for indentation"}
	}
	return l, nil
}

// isItem reports whether text starts with the '-' of a list item.
func isItem(text string) bool { return indicator(text, '-') }

// explicit reports whether text starts with the '?' of an explicit key.
func explicit(text string) bool { return indicator(text, '?') }

// indicator reports whether text starts with c followed by a blank or
// nothing: a block indicator.
func indicator(text string, c byte) bool {
	return text != "" && text[0] == c && (len(text) == 1 || isBlank(text[1]))
}

// block parses the map or list whose lines start at indent, or a lone
// scalar or flow value, whose lines after the first must be indented
// deeper than outer.
func (p *parser) block(indent, outer int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if l := p.peek(); l != nil && p.tabbed(l) {
		// snakeyaml-engine takes a tab after the spaces that indent the
		// first node of a block as a blank, before a node that does not
		// start a block collection.
		rest := strings.TrimLeft(l.text, "\t")
		if rest[0] == ' ' || startsBlock(rest) {
			return nil, &Error{l.num, "tab used for indentation"}
		}
		p.pos++
		return p.value(l.num, rest, outer)
	}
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
	if explicit(l.text) {
		return p.mapping(indent)
	}
	if _, _, ok, err := splitKey(l.text); err != nil && !p.quoteGoesOn(l.text) {
		return nil, &Error{l.num, err.Error()}
	} else if !ok {
		// A lone scalar or flow value at block level (e.g. the whole document).
		p.pos++
		return p.value(l.num, l.text, outer)
	}
	return p.mapping(indent)
}

// compact parses what follows the indicator ('-', '?' or ':') that starts
// line l of the block at indent: the block below when nothing follows (in
// a map also a list at indent), a block that starts on the line ("- a: b",
// "- - c", "? - d"), or a value.
func (p *parser) compact(l *line, indent int, inMap bool) (*Node, error) {
	// The blanks after the indicator, which the text does not end with.
	after := p.raw[l.idx][l.indent+1:]
	tab := strings.IndexByte(after[:len(after)-len(strings.TrimLeft(after, " \t"))], '\t') >= 0
	if tab && p.libyaml {
		// libyaml skips no tab before the token after a block indicator.
		return nil, &Error{l.num, "tab after a block indicator"}
	}
	rest := strings.TrimLeft(l.text[1:], " \t")
	if rest == "" {
		p.pos++
		return p.nested(l.num, indent, inMap)
	}
	col := l.indent + len(l.text) - len(rest)
	if startsBlock(rest) {
		if tab {
			// snakeyaml-engine: a tab is a blank there, but cannot indent a
			// block collection.
			return nil, &Error{l.num, "a block collection after a tab"}
		}
		// The rest opens a block at its own column.
		l.indent, l.text = col, rest
		return p.block(col, col)
	}
	p.pos++
	return p.value(l.num, rest, indent)
}

// startsBlock reports whether text starts a block collection: a list item,
// an explicit key or a map entry.
func startsBlock(text string) bool {
	_, _, ok, _ := splitKey(text)
	return ok || isItem(text) || emptyKey(text) || explicit(text)
}

// msgDuplicateKey does not name the key (Error).
const msgDuplicateKey = "duplicate key"

// complexKey is the error for a map key at line num that is not a scalar.
func (p *parser) complexKey(num int) error {
	if p.libyaml {
		return &Error{num, msgComplexKey}
	}
	return &Error{num, "complex keys are not supported"}
}

// msgComplexKey is the message of an error for a map key that is not a
// scalar, which LibYAML reads.
const msgComplexKey = "a map key that is not a scalar"

// ComplexKey reports whether the error is for a map key that is not a
// scalar: YAML that LibYAML reads, but its key is no string.
func (e *Error) ComplexKey() bool { return e.Msg == msgComplexKey }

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
		item, err := p.compact(l, indent, false)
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
		if explicit(l.text) {
			// "? key", then maybe ": value" at the same indentation. An
			// explicit key has none of the limits of a simple one.
			num := l.num
			p.inKey, p.tabEnd = !p.libyaml, false
			k, err := p.compact(l, indent, false)
			p.inKey = false
			if err != nil {
				return nil, err
			}
			if k.Kind != Scalar {
				return nil, p.complexKey(num)
			}
			v := &Node{Kind: Scalar, Line: num}
			if ev, ok, err := p.explicitValue(indent); err != nil {
				return nil, err
			} else if ok {
				v = ev
			} else if l := p.peek(); l != nil && l.indent == indent && !l.dir && emptyKey(l.text) {
				if v, err = p.compact(l, indent, true); err != nil {
					return nil, err
				}
			}
			if seen[k.Value] && !p.dupes {
				return nil, &Error{num, msgDuplicateKey}
			}
			seen[k.Value] = true
			n.Entries = append(n.Entries, Entry{Key: k.Value, Line: num, Value: v, KeyQuoted: k.Quoted})
			continue
		}
		key, rest, ok, err := splitKey(l.text)
		if err != nil {
			return nil, &Error{l.num, err.Error()}
		}
		if !ok {
			return nil, &Error{l.num, "expected a map key"}
		}
		if tooLong(l.text[:keyColon(l.text)], p.libyaml) {
			return nil, &Error{l.num, keyTooLongMsg(p.libyaml)}
		}
		if isItem(rest) {
			return nil, &Error{l.num, "a list item cannot start on the line of its key"}
		}
		quoted := l.text[0] == '"' || l.text[0] == '\''
		if seen[key] && !p.dupes {
			return nil, &Error{l.num, msgDuplicateKey}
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

// explicitValue reads, without LibYAML, the value snakeyaml-engine and
// SnakeYAML take after an explicit key whose scalar has ended (a quoted
// scalar, a comment, a tab before the next line, a block scalar): a scalar
// (plain, quoted or block) on the rest of a quoted key's line ("? 'a' b"),
// or that starts a line deeper than the map at indent, also after tabs
// ("? 'a'" then "  b" is {a: b}, as are "? a # c" then "  b", and "? a"
// then "  \tb"), or at indent a block scalar or a scalar after a tab.
// libyaml fails on it. ok is false when there is no such scalar.
func (p *parser) explicitValue(indent int) (n *Node, ok bool, err error) {
	if text := p.after; text != "" {
		p.after = ""
		num := p.lines[p.pos-1].num
		if p.afterCol != math.MaxInt {
			// On the line that closes a quoted key over lines, which may
			// look like a comment line and then is not in p.lines.
			num, p.head, p.headCmt = p.nums[p.afterIdx], p.afterIdx, p.afterCmt
			defer func() { p.head = -1 }()
		}
		if strings.IndexByte("[{&*!", text[0]) >= 0 || startsBlock(text) || p.afterCol <= indent {
			return nil, false, &Error{num, "unexpected text after quoted scalar"}
		}
		n, err = p.value(num, text, indent)
		return n, err == nil, err
	}
	l := p.peek()
	if p.libyaml || l == nil || l.dir || l.indent < indent || l.indent == indent && !(l.text[0] == '|' || l.text[0] == '>' || p.tabbed(l)) {
		return nil, false, nil
	}
	// A blank after a tab there fails ("? 'a'", then "  \t b"), but not
	// after a plain key that the tab ended.
	text := strings.TrimLeft(l.text, "\t")
	if p.tabEnd {
		text = strings.TrimLeft(text, " \t")
	}
	if strings.IndexByte(" [{&*!", text[0]) >= 0 || startsBlock(text) {
		return nil, false, nil
	}
	p.pos++
	n, err = p.value(l.num, text, indent)
	return n, err == nil, err
}

// nested parses the block below a key or dash that has no inline value. A
// map value may be a list at the same indentation as its key, and a block
// scalar may start there too: libyaml and SnakeYAML take no simple key at
// a block scalar. A scalar there goes on over the lines indented deeper
// than the key or dash.
func (p *parser) nested(num, indent int, inMap bool) (*Node, error) {
	l := p.peek()
	if l == nil {
		return &Node{Kind: Scalar, Line: num}, nil
	}
	col := l.indent
	if p.tabbed(l) {
		// The node starts after the tabs (block).
		col += len(l.text) - len(strings.TrimLeft(l.text, "\t"))
	}
	if col > indent || inMap && l.indent == indent && isItem(l.text) {
		return p.block(l.indent, indent)
	}
	if l.indent == indent && !l.dir && (l.text[0] == '|' || l.text[0] == '>') {
		p.pos++
		return p.value(l.num, l.text, indent)
	}
	return &Node{Kind: Scalar, Line: num}, nil
}

// tabbed reports whether, without LibYAML, line l starts with spaces and
// then a tab, which snakeyaml-engine takes as a blank before the first
// node of a block (block).
func (p *parser) tabbed(l *line) bool {
	return !p.libyaml && !l.dir && l.indent > 0 && l.text[0] == '\t'
}

// cur returns the source line read last, and whether a comment ends it.
func (p *parser) cur() (int, bool) {
	if p.head >= 0 {
		return p.head, p.headCmt
	}
	l := p.lines[p.pos-1]
	return l.idx, l.cmt
}

// properties are the errors for a node that starts with an anchor, an
// alias or a tag.
var properties = map[byte]string{'&': "anchors are not supported", '*': "aliases are not supported", '!': "tags are not supported"}

// splitKey splits "key: value" or "key:". ok is false when text is not a
// map entry.
func splitKey(text string) (key, rest string, ok bool, err error) {
	if text[0] == '"' || text[0] == '\'' {
		end, err := quoteEnd(text)
		if err != nil {
			return "", "", false, err
		}
		// A tab is a blank after a quoted scalar, as after a key's ':'.
		after := strings.TrimLeft(text[end:], " \t")
		if !strings.HasPrefix(after, ":") || len(after) > 1 && !isBlank(after[1]) {
			return "", "", false, nil
		}
		key, err = unquote(text[:end])
		return key, strings.TrimLeft(after[1:], " \t"), err == nil, err
	}
	if strings.IndexByte("[{,]}|>%@`", text[0]) >= 0 {
		// A flow collection, or text no plain scalar starts with.
		return "", "", false, nil
	}
	if msg, ok := properties[text[0]]; ok {
		// "&a x: y" is the key "x" with an anchor, not "&a x", and "*a : y"
		// has an alias as its key. Text that holds no key after them is no
		// map entry: libyaml and snakeyaml-engine fail on it.
		end := strings.IndexAny(text, " \t")
		if end < 0 {
			return "", "", false, nil
		}
		rest := strings.TrimLeft(text[end:], " \t")
		if text[0] == '*' && emptyKey(rest) {
			return "", "", false, errors.New(msg)
		}
		if text[0] != '*' {
			if _, _, ok, err := splitKey(rest); ok || err != nil {
				return "", "", false, errors.New(msg)
			}
		}
		return "", "", false, nil
	}
	if explicit(text) {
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
// more lines, or a plain scalar folded over the lines indented deeper than
// indent.
func (p *parser) value(num int, text string, indent int) (*Node, error) {
	switch text[0] {
	case '&':
		return nil, &Error{num, "anchors are not supported"}
	case '*':
		return nil, &Error{num, "aliases are not supported"}
	case '!':
		return nil, &Error{num, "tags are not supported"}
	case '|', '>':
		return p.blockScalar(num, text, max(indent, 0))
	case '@', '`', ',', ']', '}', '%', '\t':
		// Indicators, and a tab, that no node starts with.
		return nil, &Error{num, fmt.Sprintf("a plain scalar cannot start with %q", text[0])}
	case '[', '{':
		return p.flowLines(num, text, indent)
	case '"', '\'':
		if p.quoteGoesOn(text) {
			return p.quotedLines(num, text)
		}
		end, err := quoteEnd(text)
		if err != nil {
			return nil, &Error{num, err.Error()}
		}
		if rest := strings.TrimLeft(text[end:], " \t"); rest != "" {
			if !p.inKey {
				return nil, &Error{num, "unexpected text after quoted scalar"}
			}
			// The key's value may start there (explicitValue).
			p.after, p.afterCol = rest, math.MaxInt // on the key's line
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
	if explicit(text) {
		return nil, &Error{num, "an explicit key where a value was expected"}
	}
	if _, _, ok, _ := splitKey(text); ok {
		// Not valid YAML, also when the scalar goes on over the lines below
		// ("a: b:", a blank line, then "  c").
		return nil, &Error{num, "a map key inside a scalar value"}
	}
	var b strings.Builder
	b.WriteString(text)
	// The scalar ends at a comment: a line after it fails.
	prev, cmt := p.cur()
	for {
		l := p.peek()
		if l == nil || l.indent <= indent {
			break
		}
		if !p.libyaml && l.indent == 0 && strings.HasPrefix(p.raw[l.idx], "---") {
			// snakeyaml-engine ends a plain scalar at a line that starts
			// with "---", whatever follows, and then fails on it.
			return nil, &Error{l.num, "a line that starts with \"---\" after a scalar"}
		}
		if emptyKey(l.text) {
			return nil, &Error{l.num, errEmptyKey.Error()}
		}
		if _, _, ok, _ := splitKey(l.text); ok {
			return nil, &Error{l.num, "unexpected map key after a scalar"}
		}
		if cmt || p.commentBetween(prev, l.idx) {
			if p.inKey {
				break // the key's value may follow (explicitValue)
			}
			return nil, &Error{l.num, "text after a comment that ends a scalar"}
		}
		if !p.libyaml && len(p.tabsIn(prev, l.idx)) > 0 {
			// snakeyaml-engine skips only spaces before the next line of a
			// plain scalar: a tab on a line between ends the scalar.
			if p.inKey {
				break
			}
			return nil, &Error{l.num, "text after a tab that ends a scalar"}
		}
		if err := p.plainTabs(prev, l.idx, indent, false); err != nil {
			return nil, err
		}
		// The line read as a scalar's: a quote in it is text.
		t, c := plainCut(strings.TrimLeft(p.raw[l.idx], " "), 0)
		t = strings.TrimRight(t, " \t")
		if p.libyaml {
			// libyaml skips the blanks a line starts with.
			t = strings.TrimLeft(t, " \t")
		} else if t[0] == '\t' {
			if p.inKey {
				p.tabEnd = true
				break
			}
			return nil, &Error{l.num, "tab used for indentation"}
		}
		if i := strings.IndexByte(t, ':'); i >= 0 && keyColon(t[i:]) < len(t)-i {
			// "|: x" is no key, but its ':' is a map's: not valid after a
			// scalar over lines.
			return nil, &Error{l.num, "a ':' after a scalar over lines"}
		}
		b.WriteString(p.fold(prev, l.idx))
		b.WriteString(t)
		prev, cmt = l.idx, c
		p.pos++
	}
	next := len(p.raw)
	if l := p.peek(); l != nil {
		next = l.idx
	}
	if err := p.plainTabs(prev, next, indent, cmt); err != nil {
		return nil, err
	}
	return &Node{Kind: Scalar, Line: num, Value: b.String()}, nil
}

// plainTabs checks, for LibYAML, the tabs on the lines of blanks between
// source lines from, the last of a plain scalar, and to, as libyaml reads
// them after the scalar: a tab at a column not deeper than indent, the
// indentation of the block the scalar is in, fails; else it is a blank.
// A comment ends the scalar: cmt is set when one ends line from, and the
// lines after a comment line are not the scalar's.
func (p *parser) plainTabs(from, to, indent int, cmt bool) error {
	if !p.libyaml || cmt {
		return nil
	}
	end := to
	for i := from + 1; i < to; i++ {
		if t := strings.TrimLeft(p.raw[i], " \t"); t != "" {
			end = i + 1 // a comment line: its blanks are the scalar's
			break
		}
	}
	ts := p.tabsIn(from, end)
	for i := range ts {
		if ts[i].col <= indent {
			return &Error{p.nums[ts[i].idx], "tab in the indentation of a plain scalar's line"}
		}
		ts[i].read = true
	}
	return nil
}

// flowLines parses a flow collection that text, on the line read last,
// starts, and the lines it goes on over. The lines are read from the
// source, as libyaml and SnakeYAML read them in a flow collection
// (flowScanner): a comment ends a plain scalar, and a quoted scalar may go
// on over lines, in which a '#' is text. indent is that of the block the
// collection is in.
func (p *parser) flowLines(num int, text string, indent int) (*Node, error) {
	// The lines are joined as they are read, and only the new text is
	// scanned for the brackets that close the collection: rescanning it
	// all made a long multi-line collection take quadratic time.
	var breaks, cuts []int
	var b strings.Builder
	sc := flowScanner{libyaml: p.libyaml}
	idx := p.lines[p.pos-1].idx
	first := idx
	cur := p.rawText(idx, text)
	from := cur // the collection's start, to the end of its line
	for {
		n := sc.scan(cur)
		if sc.quote != 0 {
			b.WriteString(cur[:sc.start])
			// A break inside it, for a key's simpleKey check.
			breaks = append(breaks, b.Len()+1)
			i, rest, ok := p.quoteLines(&b, sc.quote, cur[sc.start:], 1, idx)
			if !ok {
				if i < len(p.raw) {
					return nil, p.unterminated(num, i)
				}
				return nil, &Error{num, "unterminated flow collection"}
			}
			for p.pos < len(p.lines) && p.lines[p.pos].idx <= i {
				p.pos++
			}
			cur, idx = rest, i
			sc.closeQuote()
			continue
		}
		b.WriteString(strings.TrimRight(cur[:n], " \t"))
		if n < len(cur) {
			cuts = append(cuts, b.Len())
		}
		if sc.closed() {
			break
		}
		// Neither libyaml nor SnakeYAML checks the indentation in a flow
		// collection.
		l := p.peek()
		if l == nil {
			return nil, &Error{num, "unterminated flow collection"}
		}
		if !p.libyaml && sc.plain && l.indent == 0 && strings.HasPrefix(p.raw[l.idx], "---") {
			// snakeyaml-engine ends the plain scalar there (value), and
			// then reads the line as a second scalar.
			return nil, &Error{l.num, "a line that starts with \"---\" after a scalar"}
		}
		if p.commentBetween(idx, l.idx) {
			cuts = append(cuts, b.Len())
		}
		if sc.plain {
			if cut, err := p.flowPlainTabs(idx, l.idx, indent); err != nil {
				return nil, err
			} else if cut {
				cuts = append(cuts, b.Len())
			}
		}
		breaks = append(breaks, b.Len())
		b.WriteString(p.fold(idx, l.idx))
		blanks := " "
		if p.libyaml {
			// libyaml skips the tabs a line starts with too.
			blanks = " \t"
		}
		cur, idx = strings.TrimLeft(p.raw[l.idx], blanks), l.idx
		sc.newLine()
		p.pos++
	}
	p.markTabs(first, idx+1)
	f := &flow{s: b.String(), line: num, dupes: p.dupes, libyaml: p.libyaml, breaks: breaks, cuts: cuts}
	n, err := f.parse()
	if err != nil {
		return nil, err
	}
	f.space()
	if f.i < len(f.s) {
		if f.s[f.i] == ':' && (f.i+1 == len(f.s) || f.blank(f.i+1) > 0) && idx == first && p.keyStarts(first, from) {
			// "[a]: x" where a block key may start: a map key that is not
			// a scalar, which libyaml reads.
			return nil, p.complexKey(num)
		}
		return nil, &Error{num, "unexpected text after flow collection"}
	}
	return n, nil
}

// keyStarts reports whether rest, the end of source line idx, starts where
// a block map key may: the line holds nothing before it but block
// indicators ('-', '?', ':'), and it is not the "---" line.
func (p *parser) keyStarts(idx int, rest string) bool {
	if idx == p.docIdx {
		return false
	}
	raw := p.raw[idx]
	for before := strings.TrimLeft(raw[:len(raw)-len(rest)], " "); before != ""; before = strings.TrimLeft(before[1:], " \t") {
		if strings.IndexByte("-?:", before[0]) < 0 || len(before) > 1 && !isBlank(before[1]) {
			return false
		}
	}
	return true
}

// flowPlainTabs checks the tabs a plain scalar that ends source line
// from, in a flow collection, goes on over: those in the blanks of the
// lines after it, up to and with the next line of text or comment, to. For
// LibYAML, as in a block (plainTabs), one at a column not deeper than
// indent fails. snakeyaml-engine skips only spaces before the next line of
// a plain scalar: cut is set when a tab there ends the scalar.
func (p *parser) flowPlainTabs(from, to, indent int) (cut bool, err error) {
	for i := from + 1; i <= to; i++ {
		if col := tabColumn(p.raw[i]); col >= 0 {
			if !p.libyaml {
				return true, nil
			}
			if col <= indent {
				return false, &Error{p.nums[i], "tab in the indentation of a plain scalar's line"}
			}
		}
		if strings.TrimLeft(p.raw[i], " \t") != "" {
			break
		}
	}
	return false, nil
}

// rawText is the source text of line idx from where text starts, text
// being the end of the line's text: with the comment and the blanks that
// end the line.
func (p *parser) rawText(idx int, text string) string {
	body := strings.TrimLeft(p.raw[idx], " ")
	t, _ := stripComment(body, p.libyaml)
	return body[len(strings.TrimRight(t, " \t"))-len(text):]
}

// commentBetween reports whether a source line between lines from and to
// holds only a comment.
func (p *parser) commentBetween(from, to int) bool {
	for i := from + 1; i < to; i++ {
		if t := strings.TrimLeft(p.raw[i], " \t"); t != "" && t[0] == '#' {
			return true
		}
	}
	return false
}

// fold is what a scalar folded over lines puts between source lines from
// and to: a line feed for each blank line between them (a space when there
// is none), and with LibYAML an LS or PS that ends line from before them.
func (p *parser) fold(from, to int) string {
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

// quoteGoesOn reports whether text starts a quoted scalar that goes on
// over the next lines: one its line does not close.
func (p *parser) quoteGoesOn(text string) bool {
	if text[0] != '"' && text[0] != '\'' {
		return false
	}
	_, err := quoteEnd(text)
	return err != nil
}

// quotedLines reads a quoted scalar that text, on the line read last,
// starts and a later line closes, as libyaml and SnakeYAML do: from the
// source lines, in which a '#' is text, at any indentation. A comment may
// follow the closing quote. A line break folds as in
// fold, the blanks around it dropped; a backslash before it in a
// double-quoted scalar drops it, and the blanks after it.
func (p *parser) quotedLines(num int, text string) (*Node, error) {
	open, _ := p.cur()
	// The text keeps the blanks that end its line, which the scan needs.
	body := strings.TrimLeft(p.raw[open], " ")
	var b strings.Builder
	i, rest, ok := p.quoteLines(&b, text[0], text+body[len(strings.TrimRight(body, " \t")):], 1, open)
	if !ok {
		return nil, p.unterminated(num, i)
	}
	if r := strings.TrimLeft(rest, " \t"); r != "" && r[0] != '#' {
		if !p.inKey {
			return nil, &Error{p.nums[i], "unexpected text after quoted scalar"}
		}
		// The key's value may start there (explicitValue).
		t, cmt := stripComment(r, p.libyaml)
		raw := p.raw[i]
		p.after, p.afterCol = strings.TrimRight(t, " \t"), utf8.RuneCountInString(raw[:len(raw)-len(r)])
		p.afterIdx, p.afterCmt = i, cmt
	}
	// The closing line is the scalar's too: its text may look like a
	// comment line.
	p.markTabs(open, i+1)
	for p.pos < len(p.lines) && p.lines[p.pos].idx <= i {
		p.pos++
	}
	v, err := unquote(b.String())
	if err != nil {
		return nil, &Error{num, err.Error()}
	}
	return &Node{Kind: Scalar, Line: num, Value: v, Quoted: true}, nil
}

// unterminated is the error for a quoted scalar that starts on line num and
// that no line closes, or that a document end marker on source line i
// ends.
func (p *parser) unterminated(num, i int) error {
	if i < len(p.raw) {
		return &Error{p.nums[i], "a document end marker inside a quoted scalar"}
	}
	return &Error{num, "unterminated quoted scalar"}
}

// quoteLines writes to b a quoted scalar with quote q that goes on from
// cur, the text of source line i (with the blanks that end it) scanned
// from start, as libyaml reads one: up to its closing quote, the lines
// folded as fold does, the blanks around each break dropped; a backslash
// that ends a line of a double-quoted scalar drops the break, and the
// blanks after it. It returns the line of the closing quote and its text
// after the quote; ok is false when no line closes it, or when a "..."
// line at column 0 comes first (it returns that line).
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
		if i == len(p.raw) || marker(p.raw[i], "...") {
			// libyaml and snakeyaml-engine fail on a document end marker
			// inside a quoted scalar, also where the line after it looks
			// like a comment.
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

// flowScanner finds where a flow collection that spans lines ends, and
// where a comment ends each line: it counts the brackets of each line as
// the line is added, outside quoted scalars, which may go on over lines. As
// libyaml and SnakeYAML read it, a quote opens a scalar where a node
// starts, not in a plain scalar ("[a \"b]"), and a '#' starts a comment
// after a blank or a line break, and right after a token that is not a
// plain scalar ("[a,#c", "[\"a\"#c", and with libyaml "{?#c"). A ':' or a
// '?' where a node starts is an indicator; in a plain scalar a ':' is one
// before a blank, a line break or one of ,[]{}. A '?' is one with libyaml
// always, else before a blank.
type flowScanner struct {
	depth   int
	quote   byte // the open quoted scalar's quote, or 0
	start   int  // where the open quoted scalar starts in the line
	libyaml bool
	// plain is set in a plain scalar, tok after a token that is not one,
	// blank after a blank or a line break.
	plain, tok, blank bool
}

// newLine marks a line break.
func (sc *flowScanner) newLine() { sc.blank = true }

// token marks the end of a token that is not a plain scalar.
func (sc *flowScanner) token() { sc.plain, sc.tok, sc.blank = false, true, false }

// closeQuote marks the end of the open quoted scalar.
func (sc *flowScanner) closeQuote() {
	sc.quote = 0
	sc.token()
}

// scan reads the next line of the collection, and returns where a comment
// starts in it, len(s) for none.
func (sc *flowScanner) scan(s string) int {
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
		case c == '#' && (sc.blank || sc.tok):
			sc.plain = false
			return i
		case strings.IndexByte(",[]{}", c) >= 0:
			switch c {
			case '[', '{':
				sc.depth++
			case ']', '}':
				sc.depth--
			}
			sc.token()
		case sc.plain && c == ':' && (i+1 == len(s) || isBlank(s[i+1]) || strings.IndexByte(",[]{}", s[i+1]) >= 0):
			sc.token()
		case sc.plain:
			sc.blank = false
		case c == '"' || c == '\'':
			sc.quote, sc.start = c, i
		case c == ':' || c == '?' && (sc.libyaml || i+1 == len(s) || isBlank(s[i+1])):
			sc.token()
		default:
			sc.plain, sc.tok, sc.blank = true, false, false
		}
	}
	return len(s)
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
			return "", errors.New("unknown escape")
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
	// breaks are the offsets in s where the source lines were joined, cuts
	// those where a comment ended a line; bi and ci are the first not
	// behind the reader.
	breaks, cuts []int
	bi, ci       int
}

// blank is the length of the blank at s[i], 0 for none: a space or tab,
// and what fold joins lines with, a line feed and for LibYAML an LS or PS
// (the lines hold no line break).
func (f *flow) blank(i int) int {
	switch {
	case i == len(f.s):
		return 0
	case f.s[i] == ' ' || f.s[i] == '\t' || f.s[i] == '\n':
		return 1
	case !f.libyaml:
		return 0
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

// complexKey is the error for a map key that is not a scalar.
func (f *flow) complexKey() error {
	if f.libyaml {
		return f.err(msgComplexKey)
	}
	return f.err("complex keys are not supported")
}

// simpleKey checks that the ':' at the reader's position is on the line
// of the key that starts at start, and at most 1024 bytes (for LibYAML) or
// characters after it: else neither libyaml nor SnakeYAML takes it as the
// key's.
func (f *flow) simpleKey(start int) error {
	// The keys come in order: the first break not before start is the
	// one to check.
	for f.bi < len(f.breaks) && f.breaks[f.bi] < start {
		f.bi++
	}
	if f.bi < len(f.breaks) && f.breaks[f.bi] < f.i {
		return f.err("a key and its ':' on different lines")
	}
	if tooLong(f.s[start:f.i], f.libyaml) {
		return f.err(keyTooLongMsg(f.libyaml))
	}
	return nil
}

// tooLong reports whether a key's ':' comes after key, when key is more
// than 1024 bytes (libyaml) or characters (SnakeYAML, which counts code
// points) long.
func tooLong(key string, libyaml bool) bool {
	if libyaml {
		return len(key) > maxSimpleKey
	}
	return len(key) > maxSimpleKey && utf8.RuneCountInString(key) > maxSimpleKey
}

func keyTooLongMsg(libyaml bool) string {
	if libyaml {
		return "could not find expected ':' within 1024 bytes of a key"
	}
	return "could not find expected ':' within 1024 characters of a key"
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
				// snakeyaml-engine skips none ("[? , a]" has a null key).
				if f.libyaml {
					f.i++
					f.space()
				}
			} else if item, err = f.parse(); err != nil {
				return nil, err
			}
			f.space()
			if colon := f.i < len(f.s) && f.s[f.i] == ':'; colon || explicit {
				// "[key: value]", "[?key]": a map of one entry.
				if item.Kind != Scalar {
					return nil, f.complexKey()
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
			if k.Kind != Scalar && (explicit || f.libyaml) {
				return nil, f.complexKey()
			}
			if k.Kind != Scalar {
				return nil, f.err("flow map keys must be scalars")
			}
			if seen[k.Value] && !f.dupes {
				return nil, f.err(msgDuplicateKey)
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
	if c := f.s[f.i]; !f.libyaml && (c == '-' || c == '?') && f.i+1 < len(f.s) && (f.s[f.i+1] == ',' || f.s[f.i+1] == ']') {
		// snakeyaml-engine starts no plain scalar with '-' or '?' before
		// ',' or ']' ("[?]", "[a: -]"); libyaml reads "-" there.
		return nil, f.err(fmt.Sprintf("a plain scalar cannot start with %q before %q", c, f.s[f.i+1]))
	}
	// Plain scalar: ends at , ] } or at ':' followed by space or a delimiter.
	start := f.i
	for f.i < len(f.s) && !f.cut() {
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
	v := strings.TrimRight(f.s[start:f.i], " \t\n")
	if f.libyaml {
		v = strings.TrimRight(v, " \t\n\u2028\u2029")
	}
	return &Node{Kind: Scalar, Line: f.line, Value: v}, nil
}

// cut reports whether a comment ended a line at the reader's position,
// which ends a plain scalar.
func (f *flow) cut() bool {
	for f.ci < len(f.cuts) && f.cuts[f.ci] < f.i {
		f.ci++
	}
	return f.ci < len(f.cuts) && f.cuts[f.ci] == f.i
}

// explicitKey reads the '?' that starts an explicit key where a flow node
// starts a key, and the blanks after it: for LibYAML any '?' there, else
// one before a blank, as snakeyaml-engine reads it ("[? a]").
func (f *flow) explicitKey() bool {
	if f.i == len(f.s) || f.s[f.i] != '?' || !f.libyaml && f.blank(f.i+1) == 0 {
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
// below num that are blank or indented deeper than indent, as libyaml and
// SnakeYAML read one: its indentation is that of its first line that is
// not blank, a blank line before it may not be indented deeper, and on a
// blank line the blanks past the indentation are text. Keep chomping (+)
// keeps the blank lines at the end. libyaml fails on a tab where the
// indentation is not known yet, or not reached, and adds no line break at
// the end of the input; snakeyaml-engine adds one.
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
			return nil, &Error{num, "bad block scalar header"}
		}
	}
	// body are its lines without the indentation, "" for a blank one, and
	// brks the breaks that end them.
	var body, brks []string
	tab := func(i, sp int) error {
		if raw := p.raw[i]; p.libyaml && sp < len(raw) && raw[sp] == '\t' && (width == 0 || sp < width) {
			return &Error{p.nums[i], "tab where the block scalar's indentation was expected"}
		}
		return nil
	}
	// deep is the most spaces a blank line before the first line that is
	// not blank has, and col where that line, or the end of the input after
	// blank lines, starts.
	head, _ := p.cur()
	i, top, deep, col := head+1, 0, 0, 0
	for ; i < len(p.raw); i++ {
		sp := len(p.raw[i]) - len(strings.TrimLeft(p.raw[i], " "))
		if err := tab(i, sp); err != nil {
			return nil, err
		}
		if sp < len(p.raw[i]) || width > 0 && sp > width {
			top, col = max(top, sp), sp
			break
		}
		top = max(top, sp)
		if p.brks[i] != "" {
			deep = max(deep, sp)
		} else {
			col = sp
		}
		body, brks = append(body, ""), append(brks, p.brks[i])
	}
	if width == 0 && !p.libyaml && col > 0 && col < deep {
		// snakeyaml-engine fails on it (but not at column 0), also where
		// the line ends the scalar.
		return nil, &Error{p.nums[min(i, len(p.raw)-1)], "a block scalar's first blank lines are deeper than its first line"}
	}
	if width == 0 {
		width = max(top, indent+1)
	}
	last := -1 // the last line that is not blank
	for ; i < len(p.raw); i++ {
		raw := p.raw[i]
		sp := len(raw) - len(strings.TrimLeft(raw, " "))
		if sp == len(raw) && sp <= width {
			body, brks = append(body, ""), append(brks, p.brks[i])
			continue
		}
		if sp < width {
			if err := tab(i, sp); err != nil {
				return nil, err
			}
			if sp > indent && raw[sp] != '#' && !p.inKey {
				// A comment ends the scalar there, and in an explicit key,
				// where the key's value may start (explicitValue), a line.
				return nil, &Error{p.nums[i], "block scalar line is less indented than its first line"}
			}
			break
		}
		body, brks = append(body, raw[width:]), append(brks, p.brks[i])
		last = len(body) - 1
	}
	p.markTabs(head, i)
	if !p.libyaml {
		// snakeyaml-engine skips no tab before the next token after a
		// block scalar, also on the token's line.
		for j := i; j < len(p.raw); j++ {
			if tabColumn(p.raw[j]) >= 0 {
				return nil, &Error{p.nums[j], "tab in the indentation of a line after a block scalar"}
			}
			if t := strings.TrimLeft(p.raw[j], " \t"); t != "" && t[0] != '#' {
				break
			}
		}
	}
	for p.pos < len(p.lines) && p.lines[p.pos].idx < i {
		p.pos++
	}
	var b strings.Builder
	p.foldBlock(&b, body[:last+1], brks[:last+1], folded)
	if last >= 0 && chomp != '-' {
		end := brks[last]
		if end == "" && !p.libyaml {
			end = "\n"
		}
		b.WriteString(end)
	}
	if chomp == '+' {
		b.WriteString(strings.Join(brks[last+1:], ""))
	}
	return &Node{Kind: Scalar, Line: num, Value: b.String(), Quoted: true}, nil
}
