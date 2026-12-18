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
// jvmup needs: tables, dotted and quoted keys, strings, arrays and inline
// tables. Keys are joined with "." (quoted keys keep their dots, which is
// fine for the keys looked up here).
func readTOML(name string, src string) (map[string]tomlValue, error) {
	t := &tomlReader{name: name, src: src, line: 1, out: map[string]tomlValue{}}
	if err := t.document(); err != nil {
		return nil, err
	}
	return t.out, nil
}

type tomlReader struct {
	name  string
	src   string
	pos   int
	line  int
	out   map[string]tomlValue
	depth int
}

// maxTOMLDepth limits nested arrays and inline tables, so a hostile file
// cannot exhaust the stack or build ever longer keys.
const maxTOMLDepth = 64

// tomlError is text that is not TOML, at a line of a file. The message
// never quotes the text: a key or value may hold a password.
type tomlError struct {
	msg  string
	line int
}

func (e *tomlError) Error() string { return e.msg }

func (t *tomlReader) errorf(format string, args ...any) error {
	return &tomlError{fmt.Sprintf("%s:%d: %s", t.name, t.line, fmt.Sprintf(format, args...)), t.line}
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
		case c == ' ' || c == '\t' || c == '\r':
			t.pos++
		case c == '#':
			for t.pos < len(t.src) && t.src[t.pos] != '\n' {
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
			if !array {
				t.table(key)
			}
			if t.peek() != ']' || array && !strings.HasPrefix(t.src[t.pos:], "]]") {
				return t.errorf("expected ] after table name")
			}
			t.pos++
			if array {
				t.pos++
			}
			table = key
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
			key = append(slices.Clone(table), key...)
			if err := t.value(key); err != nil {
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
func (t *tomlReader) table(path []string) {
	for i := 1; i <= len(path); i++ {
		k := strings.Join(path[:i], ".")
		if _, ok := t.out[k]; !ok {
			t.out[k] = tomlValue{isTable: true, path: slices.Clone(path[:i])}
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

func (t *tomlReader) value(path []string) error {
	key := strings.Join(path, ".")
	t.table(path[:len(path)-1])
	if t.depth >= maxTOMLDepth {
		// A limit of jvmup, not text that is not TOML.
		return fmt.Errorf("%s:%d: arrays and inline tables nested deeper than %d", t.name, t.line, maxTOMLDepth)
	}
	t.depth++
	defer func() { t.depth-- }()
	switch c := t.peek(); c {
	case '"', '\'':
		s, err := t.str()
		if err != nil {
			return err
		}
		t.out[key] = tomlValue{str: s, path: path}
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
				if err := t.value(append(slices.Clone(path), "[]")); err != nil {
					return err
				}
				for _, k := range slices.Sorted(maps.Keys(t.out)) {
					if k == key+".[]" || strings.HasPrefix(k, key+".[].") {
						c := t.out[k]
						if c.isString() {
							v.nested = append(v.nested, c.str)
						}
						v.nested = append(append(v.nested, c.list...), c.nested...)
						delete(t.out, k)
					}
				}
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
		t.out[key] = v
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
			if err := t.value(append(slices.Clone(path), k...)); err != nil {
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
		for t.pos < len(t.src) && !strings.ContainsRune(",]}\n#", rune(t.src[t.pos])) {
			t.pos++
		}
		text := strings.TrimSpace(t.src[start:t.pos])
		if text == "" {
			return t.errorf("expected a value")
		}
		t.out[key] = tomlValue{str: text, raw: true, path: path}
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
					for t.pos < len(t.src) && strings.IndexByte(" \t\r\n", t.src[t.pos]) >= 0 {
						if t.src[t.pos] == '\n' {
							t.line++
						}
						t.pos++
					}
					continue
				}
			}
			return "", t.errorf("invalid escape sequence in string")
		default:
			if c == '\n' {
				t.line++
			}
			b.WriteByte(c)
			t.pos++
		}
	}
}
