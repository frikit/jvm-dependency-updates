package pants

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// tomlValue is a string or a list of strings; other TOML values keep their
// text (raw). Tables are flattened into dotted keys, each table also
// leaving an entry of its own (isTable), so that an empty one is seen.
type tomlValue struct {
	str     string
	list    []string
	isList  bool
	isTable bool
	raw     bool
	// nonString is set for an array with an item that is not a string
	// (left out of list).
	nonString bool
	// nested are the strings inside an array's nested arrays and tables,
	// which jvmup does not read but Pants interpolates.
	nested []string
	// path is the key's parts, which may contain dots when quoted.
	path []string
}

// isString reports whether v is a TOML string.
func (v tomlValue) isString() bool { return !v.isList && !v.isTable && !v.raw }

// tomlDateTime matches the start of a TOML date or time.
var tomlDateTime = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}|\d{2}:\d{2})`)

// kind names v's TOML type for a message, which never quotes the value: a
// value may hold a secret, such as a -D password in jvm_options.
func (v tomlValue) kind() string {
	switch {
	case v.isTable:
		return "a table"
	case v.isList:
		return "an array"
	case !v.raw:
		return "a string"
	case v.str == "true" || v.str == "false":
		return "a boolean"
	case tomlDateTime.MatchString(v.str):
		return "a date or time"
	}
	return "a number"
}

// readTOML reads the part of TOML that pants.toml uses for the options
// jvmup needs: tables, dotted and quoted keys, strings, arrays, inline
// tables and arrays of tables. Each value is under the key tomlKey makes
// of its path. An array of tables is an array with items that are not
// strings, as an inline array of tables is.
func readTOML(name string, src string) (map[string]tomlValue, error) {
	t, err := parseTOML(name, src)
	if err != nil {
		return nil, err
	}
	return t.out, nil
}

// readConfigTOML reads a config file (pants.toml, an rc file or one that
// PANTS_CONFIG_FILES adds) as readTOML does, and fails as Pants 2.33.2
// does when its top level holds a value that is not a table: "Expected
// the config file pants.toml to contain tables per section, but section x
// contained a integer: 1" (#122). The message names the value's type, not
// the value: it may hold a secret. noScope is the line of the first table
// whose name no Pants scope can have (0 for none), which Pants' check of
// config files refuses (verifyStop).
func readConfigTOML(name string, src string) (_ map[string]tomlValue, noScope int, _ error) {
	t, err := parseTOML(name, src)
	if err != nil {
		return nil, 0, err
	}
	for _, k := range slices.Sorted(maps.Keys(t.root.kids)) {
		n := t.root.kids[k]
		if n.kind != nodeValue && n.kind != nodeArray {
			continue
		}
		kind := "an array"
		if n.kind == nodeValue {
			kind = t.out[tomlKey([]string{k})].kind()
		}
		// Pants names the key; jvmup does not: a key may hold a password.
		why := "Expected the config file to contain tables per section, but a top-level key holds " + kind
		return nil, 0, &tomlError{fmt.Sprintf("%s:%d: %s", name, n.line, why), n.line, why}
	}
	for k, n := range t.root.kids {
		if !isScope(k) && (noScope == 0 || n.line < noScope) {
			noScope = n.line
		}
	}
	return t.out, noScope, nil
}

// scopeName is the form of a Pants scope (option/subsystem.py
// _scope_name_re, 2.33 to 2.34): lower-case letters, digits, underscores
// and single dashes between them.
var scopeName = regexp.MustCompile(`^[a-z0-9_]+(-[a-z0-9_]+)*$`)

// isScope reports whether a config file's table name can be a Pants
// scope: GLOBAL, DEFAULT (which Pants does not check), or a scope's name,
// which is never "pants" (Subsystem.is_valid_scope_name).
func isScope(name string) bool {
	return name == "GLOBAL" || name == "DEFAULT" || name != "pants" && scopeName.MatchString(name)
}

// keyEscaper escapes a "." or "\" in a part of a key.
var keyEscaper = strings.NewReplacer(`\`, `\\`, ".", `\.`)

// tomlKey joins a key's parts with ".", with a "." or "\" inside a part
// escaped, so that the dotted key a.b and the quoted key "a.b" stay apart
// (#122). A part of a bare key needs no escape.
func tomlKey(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = keyEscaper.Replace(p)
	}
	return strings.Join(parts, ".")
}

// parseTOML reads a TOML document as readTOML does, and keeps the tree of
// its keys.
func parseTOML(name string, src string) (*tomlReader, error) {
	if !utf8.ValidString(src) {
		// Pants reads the file as UTF-8 text first, and fails.
		bad := 0
		for bad < len(src) {
			r, n := utf8.DecodeRuneInString(src[bad:])
			if r == utf8.RuneError && n == 1 {
				break
			}
			bad += n
		}
		line := 1 + strings.Count(src[:bad], "\n")
		return nil, &tomlError{fmt.Sprintf("%s:%d: not valid UTF-8", name, line), line, ""}
	}
	// Pants' toml_edit skips a byte order mark at the start (checked with
	// Pants 2.33.2).
	src = strings.TrimPrefix(src, "\ufeff")
	root := &tomlNode{kind: nodeTable}
	t := &tomlReader{name: name, src: src, line: 1, out: map[string]tomlValue{}, root: root, cur: root, arrays: map[string][]string{}}
	err := t.document()
	if t.bad != nil {
		// A control character in a comment, found before err.
		return nil, t.bad
	}
	if err != nil {
		return nil, err
	}
	t.foldArrays()
	return t, nil
}

// foldArrays makes each array of tables an array whose items are not
// strings, as an inline array of tables is: the values of its tables
// (under "[0]", "[1]", ...) leave the output, their strings kept as the
// array's nested ones, which Pants interpolates. An array inside the table
// of another goes with it. One sort, and each value is moved once.
func (t *tomlReader) foldArrays() {
	keys := slices.Sorted(maps.Keys(t.out))
	for _, path := range t.arrays {
		inner := false
		for i := 1; i < len(path) && !inner; i++ {
			_, inner = t.arrays[tomlKey(path[:i])]
		}
		if inner {
			continue
		}
		key := tomlKey(path)
		v := tomlValue{isList: true, nonString: true, path: path}
		// Only the array's tables are under key + ".": nothing else can
		// be defined there.
		for i, _ := slices.BinarySearch(keys, key+"."); i < len(keys) && strings.HasPrefix(keys[i], key+"."); i++ {
			c := t.out[keys[i]]
			if c.isString() {
				v.nested = append(v.nested, c.str)
			}
			v.nested = append(append(v.nested, c.list...), c.nested...)
			delete(t.out, keys[i])
		}
		t.out[key] = v
	}
}

type tomlReader struct {
	name  string
	src   string
	pos   int
	line  int
	out   map[string]tomlValue
	depth int
	// root is the document's tree of keys, and cur the table that the
	// last header opened.
	root, cur *tomlNode
	// bad is the first comment found with a control character.
	bad error
	// arrays are the paths of the arrays of tables, by key.
	arrays map[string][]string
	// log is the keys of the output in the order written, for an inline
	// array to find its items' values.
	log []string
}

// maxTOMLDepth is how deep arrays and inline tables nest, and maxTOMLKey
// how many parts a key or table name has, in TOML that Pants 2.33.2 reads:
// its toml_edit 0.22 fails at 80 of either (checked with Pants 2.33.2).
// The limits also keep a hostile file from exhausting the stack.
const (
	maxTOMLDepth = 79
	maxTOMLKey   = 79
)

// tomlNode is a table or a key of the document, for the rules of TOML 1.0
// on defining each only once, as toml_edit 0.22 applies them.
type tomlNode struct {
	kind byte
	kids map[string]*tomlNode
	// last is the latest table of an array of tables.
	last *tomlNode
	// line is where the key is defined or the table first named.
	line int
	// tables counts the tables of an array of tables.
	tables int
}

const (
	nodeTable    = 'h' // the root, a [table], or a table of an [[array]]
	nodeImplicit = 'm' // a table named only on the way to a [table]
	nodeDotted   = 'd' // a table that a dotted key made
	nodeValue    = 'v' // a string, number, array, ...
	nodeInline   = 'i' // an inline table
	nodeArray    = 'a' // an [[array]] of tables
)

// item is the part of an output path for the latest table of an array of
// tables: "[0]" for the first.
func (n *tomlNode) item() string { return "[" + strconv.Itoa(n.tables-1) + "]" }

func (n *tomlNode) add(key string, kind byte, line int) *tomlNode {
	if n.kids == nil {
		n.kids = map[string]*tomlNode{}
	}
	c := &tomlNode{kind: kind, line: line}
	n.kids[key] = c
	return c
}

// header opens the table of a [header], or a new table of an [[array]].
// A table may be named on the way to another one first, but defined only
// once; an array of tables takes a table for each header. out is the
// path of the table's values in the output, with the table's item after
// each array of tables.
func (t *tomlReader) header(path []string, array bool) (out []string, err error) {
	n := t.root
	for _, k := range path[:len(path)-1] {
		out = append(out, k)
		c := n.kids[k]
		switch {
		case c == nil:
			c = n.add(k, nodeImplicit, t.line)
		case c.kind == nodeArray:
			out = append(out, c.item())
			c = c.last
		case c.kind == nodeValue || c.kind == nodeInline:
			return nil, t.errorf("a table header names a key that holds a value")
		}
		n = c
	}
	leaf := path[len(path)-1]
	out = append(out, leaf)
	c := n.kids[leaf]
	switch {
	case array && (c == nil || c.kind == nodeArray):
		if c == nil {
			c = n.add(leaf, nodeArray, t.line)
			t.arrays[tomlKey(out)] = slices.Clone(out)
		}
		c.last = &tomlNode{kind: nodeTable}
		c.tables++
		t.cur = c.last
		out = append(out, c.item())
	case !array && c == nil:
		t.cur = n.add(leaf, nodeTable, t.line)
	case !array && c.kind == nodeImplicit:
		c.kind = nodeTable
		t.cur = c
	default:
		return nil, t.errorf("a table is defined twice")
	}
	return out, nil
}

// define adds a key to table n for a value of the kind. A dotted key may
// go through the tables that dotted keys made, or that only headers named,
// and into the latest table of an array; its last table must be one that
// dotted keys made. out is the path of the value in the output, from n's,
// with the table's item after an array of tables.
func (t *tomlReader) define(n *tomlNode, path []string, kind byte) (c *tomlNode, out []string, err error) {
	for _, k := range path[:len(path)-1] {
		out = append(out, k)
		c := n.kids[k]
		switch {
		case c == nil:
			c = n.add(k, nodeDotted, t.line)
		case c.kind == nodeArray:
			out = append(out, c.item())
			c = c.last
		case c.kind != nodeDotted && c.kind != nodeImplicit:
			return nil, nil, t.errorf("a key is defined twice")
		}
		n = c
	}
	leaf := path[len(path)-1]
	if len(path) > 1 && n.kind != nodeDotted || n.kids[leaf] != nil {
		return nil, nil, t.errorf("a key is defined twice")
	}
	return n.add(leaf, kind, t.line), append(out, leaf), nil
}

// kindAt is the kind of node for the value at the reader's position.
func (t *tomlReader) kindAt() byte {
	if t.peek() == '{' {
		return nodeInline
	}
	return nodeValue
}

// tomlError is text that is not TOML, at a line of a file. The message
// never quotes the text: a key or value may hold a password.
type tomlError struct {
	msg  string
	line int
	// why is set when the file is TOML, but not a config file Pants reads.
	why string
}

func (e *tomlError) Error() string { return e.msg }

func (t *tomlReader) errorf(format string, args ...any) error {
	return &tomlError{fmt.Sprintf("%s:%d: %s", t.name, t.line, fmt.Sprintf(format, args...)), t.line, ""}
}

func (t *tomlReader) peek() byte {
	if t.pos < len(t.src) {
		return t.src[t.pos]
	}
	return 0
}

// space skips blanks and, when newlines is set, line breaks and comments.
func (t *tomlReader) space(newlines bool) {
	for t.pos < len(t.src) {
		switch c := t.src[t.pos]; {
		case c == ' ' || c == '\t':
			t.pos++
		case c == '\r':
			// Only before a line feed, as in Pants.
			if !strings.HasPrefix(t.src[t.pos:], "\r\n") && t.bad == nil {
				t.bad = t.errorf("a carriage return without a line feed")
			}
			t.pos++
		case c == '#':
			for t.pos < len(t.src) && t.src[t.pos] != '\n' {
				if t.control(true) && t.bad == nil {
					t.bad = t.errorf("control character in a comment")
				}
				t.pos++
			}
		case c == '\n' && newlines:
			t.pos++
			t.line++
		default:
			return
		}
	}
}

// control reports whether the byte at the reader's position is a control
// character that TOML 1.0 does not allow in a string or comment: any but
// tab, and where lines may break (multiLine: a multi-line string, or a
// comment, which ends at the line feed) a line feed, also after a carriage
// return.
func (t *tomlReader) control(multiLine bool) bool {
	switch c := t.src[t.pos]; c {
	case '\t':
		return false
	case '\n':
		return !multiLine
	case '\r':
		return !multiLine || !strings.HasPrefix(t.src[t.pos:], "\r\n")
	default:
		return c < 0x20 || c == 0x7f
	}
}

func (t *tomlReader) document() error {
	var table []string
	for {
		t.space(true)
		if t.pos >= len(t.src) {
			return nil
		}
		if t.peek() == '[' {
			t.pos++
			array := t.peek() == '['
			if array {
				t.pos++
			}
			key, err := t.key()
			if err != nil {
				return err
			}
			if t.peek() != ']' || array && !strings.HasPrefix(t.src[t.pos:], "]]") {
				return t.errorf("expected ] after table name")
			}
			t.pos++
			if array {
				t.pos++
			}
			if table, err = t.header(key, array); err != nil {
				return err
			}
			t.table(table)
		} else {
			key, err := t.key()
			if err != nil {
				return err
			}
			if t.peek() != '=' {
				return t.errorf("expected = after a key")
			}
			t.pos++
			t.space(false)
			n, rel, err := t.define(t.cur, key, t.kindAt())
			if err != nil {
				return err
			}
			if err := t.value(append(slices.Clone(table), rel...), n); err != nil {
				return err
			}
		}
		t.space(false)
		if t.pos < len(t.src) && t.peek() != '\n' {
			return t.errorf("unexpected %q", t.peek())
		}
	}
}

// table records a table, and the tables it is in, so that each is seen
// even when empty.
// set writes a value to the output, and logs its key.
func (t *tomlReader) set(key string, v tomlValue) {
	t.out[key] = v
	t.log = append(t.log, key)
}

func (t *tomlReader) table(path []string) {
	for i := 1; i <= len(path); i++ {
		k := tomlKey(path[:i])
		if _, ok := t.out[k]; !ok {
			t.set(k, tomlValue{isTable: true, path: slices.Clone(path[:i])})
		}
	}
}

// key reads a dotted key such as scala.version_for_resolve or "jvm-default".
func (t *tomlReader) key() ([]string, error) {
	var parts []string
	for {
		t.space(false)
		switch c := t.peek(); {
		case c == '"' || c == '\'':
			s, err := t.str()
			if err != nil {
				return nil, err
			}
			parts = append(parts, s)
		default:
			start := t.pos
			for t.pos < len(t.src) && isBare(t.src[t.pos]) {
				t.pos++
			}
			if t.pos == start {
				return nil, t.errorf("expected a key")
			}
			parts = append(parts, t.src[start:t.pos])
		}
		if len(parts) > maxTOMLKey {
			return nil, t.errorf("a key or table name of more than %d parts", maxTOMLKey)
		}
		t.space(false)
		if t.peek() != '.' {
			return parts, nil
		}
		t.pos++
	}
}

func isBare(c byte) bool {
	return c == '_' || c == '-' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// value reads the value of the key at path, whose node n is the table an
// inline table fills.
func (t *tomlReader) value(path []string, n *tomlNode) error {
	key := tomlKey(path)
	t.table(path[:len(path)-1])
	c := t.peek()
	if c == '[' || c == '{' {
		if t.depth >= maxTOMLDepth {
			return t.errorf("arrays and inline tables nested deeper than %d", maxTOMLDepth)
		}
		t.depth++
		defer func() { t.depth-- }()
	}
	switch c {
	case '"', '\'':
		s, err := t.str()
		if err != nil {
			return err
		}
		t.set(key, tomlValue{str: s, path: path})
	case '[':
		t.pos++
		v := tomlValue{isList: true, path: path}
		for {
			t.space(true)
			if t.peek() == ']' {
				t.pos++
				break
			}
			switch t.peek() {
			case '"', '\'':
				s, err := t.str()
				if err != nil {
					return err
				}
				v.list = append(v.list, s)
			case 0:
				return t.errorf("unterminated array")
			default:
				// Nested arrays, tables or numbers: not needed, skip them.
				v.nonString = true
				mark := len(t.log)
				if err := t.value(append(slices.Clone(path), "[]"), &tomlNode{kind: nodeInline}); err != nil {
					return err
				}
				// The item's values are those written since mark (#122: a
				// scan of the whole output per item was quadratic).
				kept := t.log[:mark]
				for _, k := range t.log[mark:] {
					c, ok := t.out[k]
					switch {
					case !ok:
					case k == key+".[]" || strings.HasPrefix(k, key+".[]."):
						if c.isString() {
							v.nested = append(v.nested, c.str)
						}
						v.nested = append(append(v.nested, c.list...), c.nested...)
						delete(t.out, k)
					default:
						kept = append(kept, k)
					}
				}
				t.log = kept
			}
			t.space(true)
			if t.peek() == ',' {
				t.pos++
			} else if t.peek() == 0 {
				return t.errorf("unterminated array")
			} else if t.peek() != ']' {
				return t.errorf("expected , or ] in array")
			}
		}
		t.set(key, v)
	case '{':
		t.pos++
		t.table(path)
		for {
			t.space(true)
			if t.peek() == '}' {
				t.pos++
				return nil
			}
			k, err := t.key()
			if err != nil {
				return err
			}
			if t.peek() != '=' {
				return t.errorf("expected = in inline table")
			}
			t.pos++
			t.space(false)
			c, rel, err := t.define(n, k, t.kindAt())
			if err != nil {
				return err
			}
			if err := t.value(append(slices.Clone(path), rel...), c); err != nil {
				return err
			}
			t.space(true)
			if t.peek() == ',' {
				t.pos++
			} else if t.peek() != '}' {
				return t.errorf("expected , or } in inline table")
			}
		}
	default:
		start := t.pos
		for t.pos < len(t.src) && !strings.ContainsRune(",]}\r\n#", rune(t.src[t.pos])) {
			// No number, boolean or date holds a control character; Pants
			// fails on one there (#108).
			if t.control(false) {
				return t.errorf("control character in a value")
			}
			t.pos++
		}
		text := strings.TrimSpace(t.src[start:t.pos])
		if text == "" {
			return t.errorf("expected a value")
		}
		t.set(key, tomlValue{str: text, raw: true, path: path})
	}
	return nil
}

// str reads a basic, literal or multi-line string.
func (t *tomlReader) str() (string, error) {
	q := t.src[t.pos]
	delim := string(q)
	if strings.HasPrefix(t.src[t.pos:], strings.Repeat(delim, 3)) {
		delim = strings.Repeat(delim, 3)
	}
	startLine := t.line
	t.pos += len(delim)
	if len(delim) == 3 && strings.HasPrefix(t.src[t.pos:], "\n") {
		t.pos++
		t.line++
	} else if len(delim) == 3 && strings.HasPrefix(t.src[t.pos:], "\r\n") {
		t.pos += 2
		t.line++
	}
	var b strings.Builder
	for {
		if t.pos >= len(t.src) {
			t.line = startLine
			return "", t.errorf("unterminated string")
		}
		if strings.HasPrefix(t.src[t.pos:], delim) {
			// One or two quotes may come just before the closing three
			// (a sixth is text after the string, which fails).
			extra := 0
			if len(delim) == 3 {
				for extra < 2 && t.pos+3+extra < len(t.src) && t.src[t.pos+3+extra] == q {
					extra++
				}
			}
			b.WriteString(t.src[t.pos : t.pos+extra])
			t.pos += len(delim) + extra
			return b.String(), nil
		}
		c := t.src[t.pos]
		switch {
		case c == '\n' && len(delim) == 1:
			t.line = startLine
			return "", t.errorf("unterminated string")
		case t.control(len(delim) == 3):
			return "", t.errorf("control character in a string")
		case c == '\\' && q == '"':
			// TOML 1.0, which the toml crate (0.8) Pants 2.33 reads with
			// follows: any other escape, TOML 1.1's \e and \xHH too, fails
			// the file.
			if t.pos+1 == len(t.src) {
				t.line = startLine
				return "", t.errorf("unterminated string")
			}
			e := t.src[t.pos+1]
			if r, ok := map[byte]string{'n': "\n", 't': "\t", 'r': "\r", '"': `"`, '\\': `\`, 'b': "\b", 'f': "\f"}[e]; ok {
				b.WriteString(r)
				t.pos += 2
				continue
			}
			// \uXXXX and \UXXXXXXXX: a Unicode scalar value.
			if n := map[byte]int{'u': 4, 'U': 8}[e]; n > 0 && t.pos+2+n <= len(t.src) {
				if v, err := strconv.ParseUint(t.src[t.pos+2:t.pos+2+n], 16, 32); err == nil && utf8.ValidRune(rune(v)) && !strings.ContainsAny(t.src[t.pos+2:t.pos+2+n], "+-") {
					b.WriteRune(rune(v))
					t.pos += 2 + n
					continue
				}
			}
			// In a multi-line string a \ at the end of a line drops the line
			// break and the white space after it.
			if len(delim) == 3 {
				rest := strings.TrimLeft(t.src[t.pos+1:], " \t")
				if strings.HasPrefix(rest, "\n") || strings.HasPrefix(rest, "\r\n") {
					t.pos = len(t.src) - len(rest)
					// A carriage return only before a line feed (#108).
					for t.pos < len(t.src) && (strings.IndexByte(" \t\n", t.src[t.pos]) >= 0 || strings.HasPrefix(t.src[t.pos:], "\r\n")) {
						if t.src[t.pos] == '\n' {
							t.line++
						}
						t.pos++
					}
					continue
				}
			}
			return "", t.errorf("invalid escape sequence in string")
		case c == '\r' && len(delim) == 3:
			// A CRLF line break (control lets no other carriage return
			// through) is a line feed, as toml_edit 0.22 gives it (checked
			// with Pants 2.33.2, #122).
			b.WriteByte('\n')
			t.pos += 2
			t.line++
		default:
			if c == '\n' {
				t.line++
			}
			b.WriteByte(c)
			t.pos++
		}
	}
}
