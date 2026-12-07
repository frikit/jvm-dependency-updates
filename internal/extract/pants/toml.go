package pants

import (
	"fmt"
	"strings"
)

// tomlValue is a string or a list of strings; other TOML values keep their
// text. Inline tables are flattened into dotted keys.
type tomlValue struct {
	str    string
	list   []string
	isList bool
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

func (t *tomlReader) errorf(format string, args ...any) error {
	return fmt.Errorf("%s:%d: %s", t.name, t.line, fmt.Sprintf(format, args...))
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
	table := ""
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
			table = key
		} else {
			key, err := t.key()
			if err != nil {
				return err
			}
			if t.peek() != '=' {
				return t.errorf("expected = after key %s", key)
			}
			t.pos++
			t.space(false)
			if table != "" {
				key = table + "." + key
			}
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

// key reads a dotted key such as scala.version_for_resolve or "jvm-default".
func (t *tomlReader) key() (string, error) {
	var parts []string
	for {
		t.space(false)
		switch c := t.peek(); {
		case c == '"' || c == '\'':
			s, err := t.str()
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		default:
			start := t.pos
			for t.pos < len(t.src) && isBare(t.src[t.pos]) {
				t.pos++
			}
			if t.pos == start {
				return "", t.errorf("expected a key")
			}
			parts = append(parts, t.src[start:t.pos])
		}
		t.space(false)
		if t.peek() != '.' {
			return strings.Join(parts, "."), nil
		}
		t.pos++
	}
}

func isBare(c byte) bool {
	return c == '_' || c == '-' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (t *tomlReader) value(key string) error {
	if t.depth >= maxTOMLDepth {
		return t.errorf("arrays and inline tables nested deeper than %d", maxTOMLDepth)
	}
	t.depth++
	defer func() { t.depth-- }()
	switch c := t.peek(); c {
	case '"', '\'':
		s, err := t.str()
		if err != nil {
			return err
		}
		t.out[key] = tomlValue{str: s}
	case '[':
		t.pos++
		v := tomlValue{isList: true}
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
				if err := t.value(key + ".[]"); err != nil {
					return err
				}
				delete(t.out, key+".[]")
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
			if err := t.value(key + "." + k); err != nil {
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
		t.out[key] = tomlValue{str: text}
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
			t.pos += len(delim)
			return b.String(), nil
		}
		c := t.src[t.pos]
		switch {
		case c == '\n' && len(delim) == 1:
			t.line = startLine
			return "", t.errorf("unterminated string")
		case c == '\\' && q == '"' && t.pos+1 < len(t.src):
			e := t.src[t.pos+1]
			if r, ok := map[byte]string{'n': "\n", 't': "\t", 'r': "\r", '"': `"`, '\\': `\`, 'b': "\b", 'f': "\f"}[e]; ok {
				b.WriteString(r)
				t.pos += 2
				continue
			}
			b.WriteByte(c)
			t.pos++
		default:
			if c == '\n' {
				t.line++
			}
			b.WriteByte(c)
			t.pos++
		}
	}
}
