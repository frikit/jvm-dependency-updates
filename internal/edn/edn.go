// Package edn reads EDN data and Clojure source (deps.edn, project.clj)
// into a tree of values. It never evaluates anything: reader macros such as
// quote, unquote, deref, #(...) and #= are kept as wrapper forms so callers
// can tell literal data from code.
package edn

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind is the type of a Value.
type Kind int

const (
	Nil Kind = iota
	Bool
	Number  // Str holds the literal text: 42, -1.5M, 1/2, 0xFF, ##Inf
	String  // Str holds the unescaped contents
	Char    // Str holds the character
	Keyword // Str holds the name without the leading colon (mvn/version, :auto)
	Symbol  // Str holds the name (org.clojure/clojure)
	List
	Vector
	Map    // Items holds keys and values alternately, in source order
	Set    //
	Tagged // Str holds the tag (inst, ?, ?@), Items[0] the value
	Regex  // Str holds the pattern as written
)

var kindNames = [...]string{"nil", "boolean", "number", "string", "character", "keyword", "symbol", "list", "vector", "map", "set", "tagged literal", "regex"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

// Reader macros are read as two-element lists headed by these symbols.
const (
	Quote           = "quote"
	SyntaxQuote     = "syntax-quote"
	Unquote         = "clojure.core/unquote"
	UnquoteSplicing = "clojure.core/unquote-splicing"
	Deref           = "clojure.core/deref"
	Var             = "var"
	Fn              = "fn*" // #(...): the body list
	ReaderEval      = "#="  // #=: the form that would be evaluated
	maxDepth        = 512   // nesting limit, so hostile input cannot exhaust the stack
	terminators     = "\";@^`~()[]{}\\"
)

// Value is one read form.
type Value struct {
	Kind  Kind
	Line  int // 1-based line the form starts on
	Str   string
	Bool  bool
	Items []Value
	// Meta holds the forms attached with ^ (a map, keyword, symbol or string
	// each), outermost first.
	Meta []Value
}

// Error is a syntax error at a line.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

// ReadAll reads every top-level form.
func ReadAll(data []byte) ([]Value, error) {
	r := &reader{src: data, line: 1}
	if len(data) > 2 && data[0] == '#' && data[1] == '!' { // shebang
		r.skipLine()
	}
	var out []Value
	for {
		v, ok, err := r.read(0, 0)
		if err != nil {
			return nil, err
		}
		if !ok {
			if r.pos < len(r.src) {
				return nil, r.errorf("unexpected %q", r.src[r.pos])
			}
			return out, nil
		}
		out = append(out, v)
	}
}

// ReadOne reads a document that must hold exactly one form, such as deps.edn.
func ReadOne(data []byte) (Value, error) {
	vs, err := ReadAll(data)
	if err != nil {
		return Value{}, err
	}
	switch len(vs) {
	case 0:
		return Value{}, &Error{1, "no data"}
	case 1:
		return vs[0], nil
	}
	return Value{}, &Error{vs[1].Line, "more than one top-level form"}
}

// Get returns the value of a keyword key in a map.
func (v Value) Get(keyword string) (Value, bool) {
	if v.Kind != Map {
		return Value{}, false
	}
	for i := 0; i+1 < len(v.Items); i += 2 {
		if k := v.Items[i]; k.Kind == Keyword && k.Str == keyword {
			return v.Items[i+1], true
		}
	}
	return Value{}, false
}

// Form returns the head symbol and argument of a reader-macro wrapper such as
// 'x (quote x) or ~x (clojure.core/unquote x). Only wrappers made by the
// reader match: their head symbol has no source line.
func (v Value) Form() (head string, arg Value, ok bool) {
	if v.Kind == List && len(v.Items) == 2 && v.Items[0].Kind == Symbol && v.Items[0].Line == 0 {
		return v.Items[0].Str, v.Items[1], true
	}
	return "", Value{}, false
}

// HasMeta reports whether a ^:keyword flag (or ^{:keyword true}) is attached.
func (v Value) HasMeta(keyword string) bool {
	for _, m := range v.Meta {
		if m.Kind == Keyword && m.Str == keyword {
			return true
		}
		if x, ok := m.Get(keyword); ok && !(x.Kind == Nil || x.Kind == Bool && !x.Bool) {
			return true
		}
	}
	return false
}

// String renders v roughly as source, for messages.
func (v Value) String() string {
	var b strings.Builder
	v.write(&b)
	return b.String()
}

func (v Value) write(b *strings.Builder) {
	seq := func(open, close string) {
		b.WriteString(open)
		for i, x := range v.Items {
			if i > 0 {
				b.WriteByte(' ')
			}
			x.write(b)
		}
		b.WriteString(close)
	}
	switch v.Kind {
	case Nil:
		b.WriteString("nil")
	case Bool:
		b.WriteString(strconv.FormatBool(v.Bool))
	case String:
		b.WriteString(strconv.Quote(v.Str))
	case Char:
		b.WriteString(`\` + v.Str)
	case Keyword:
		b.WriteString(":" + v.Str)
	case List:
		if head, arg, ok := v.Form(); ok {
			prefix := map[string]string{Quote: "'", SyntaxQuote: "`", Unquote: "~", UnquoteSplicing: "~@", Deref: "@", Var: "#'", Fn: "#", ReaderEval: "#="}[head]
			b.WriteString(prefix)
			arg.write(b)
			return
		}
		seq("(", ")")
	case Vector:
		seq("[", "]")
	case Map:
		seq("{", "}")
	case Set:
		seq("#{", "}")
	case Tagged:
		b.WriteString("#" + v.Str + " ")
		if len(v.Items) > 0 {
			v.Items[0].write(b)
		}
	case Regex:
		b.WriteString(`#"` + v.Str + `"`)
	default:
		b.WriteString(v.Str)
	}
}

type reader struct {
	src  []byte
	pos  int
	line int
}

func (r *reader) errorf(format string, args ...any) error {
	return &Error{r.line, fmt.Sprintf(format, args...)}
}

func (r *reader) skipLine() {
	for r.pos < len(r.src) && r.src[r.pos] != '\n' {
		r.pos++
	}
}

func (r *reader) skipSpace() {
	for r.pos < len(r.src) {
		switch c := r.src[r.pos]; {
		case c == '\n':
			r.line++
			r.pos++
		case c == ' ' || c == '\t' || c == '\r' || c == ',' || c == '\f' || c == '\v':
			r.pos++
		case c == ';':
			r.skipLine()
		default:
			return
		}
	}
}

// read reads the next form. ok is false at end of input or when the next
// character is the closing delimiter close (left unconsumed).
func (r *reader) read(depth int, close byte) (v Value, ok bool, err error) {
	if depth > maxDepth {
		return v, false, r.errorf("nesting deeper than %d", maxDepth)
	}
	for {
		r.skipSpace()
		if r.pos >= len(r.src) {
			return v, false, nil
		}
		line := r.line
		c := r.src[r.pos]
		switch c {
		case ')', ']', '}':
			if c != close {
				return v, false, r.errorf("unexpected %q", c)
			}
			return v, false, nil
		case '(', '[', '{':
			r.pos++
			kind, end := List, byte(')')
			if c == '[' {
				kind, end = Vector, ']'
			} else if c == '{' {
				kind, end = Map, '}'
			}
			return r.collection(kind, end, line, depth)
		case '"':
			r.pos++
			s, err := r.str(line)
			return Value{Kind: String, Line: line, Str: s}, err == nil, err
		case '\\':
			return r.char(line)
		case ':':
			tok := r.token()
			if tok == ":" || tok == "::" || strings.HasSuffix(tok, "/") || strings.HasPrefix(tok, ":::") {
				return v, false, &Error{line, fmt.Sprintf("invalid keyword %q", tok)}
			}
			return Value{Kind: Keyword, Line: line, Str: tok[1:]}, true, nil
		case '\'', '`', '~', '@':
			r.pos++
			head := map[byte]string{'\'': Quote, '`': SyntaxQuote, '~': Unquote, '@': Deref}[c]
			if c == '~' && r.pos < len(r.src) && r.src[r.pos] == '@' {
				r.pos++
				head = UnquoteSplicing
			}
			return r.wrap(head, line, depth)
		case '^':
			r.pos++
			meta, err := r.operand(depth, "metadata")
			if err != nil {
				return v, false, err
			}
			switch meta.Kind {
			case Map, Keyword, Symbol, String:
			default:
				return v, false, &Error{line, "metadata must be a map, keyword, symbol or string"}
			}
			target, err := r.operand(depth, "a form after metadata")
			if err != nil {
				return v, false, err
			}
			target.Meta = append([]Value{meta}, target.Meta...)
			return target, true, nil
		case '#':
			v, ok, err = r.dispatch(line, depth)
			if err != nil || ok {
				return v, ok, err
			}
			// #_ discarded a form: read the next one.
		default:
			return r.atom(line)
		}
	}
}

// operand reads a form that must follow a prefix such as ' or ^.
func (r *reader) operand(depth int, what string) (Value, error) {
	line := r.line
	v, ok, err := r.read(depth+1, 0)
	if err == nil && !ok {
		err = &Error{line, "missing " + what}
	}
	return v, err
}

func (r *reader) wrap(head string, line, depth int) (Value, bool, error) {
	arg, err := r.operand(depth, "form after "+head)
	if err != nil {
		return Value{}, false, err
	}
	return Value{Kind: List, Line: line, Items: []Value{{Kind: Symbol, Str: head}, arg}}, true, nil
}

func (r *reader) collection(kind Kind, end byte, line, depth int) (Value, bool, error) {
	v := Value{Kind: kind, Line: line, Items: []Value{}}
	for {
		item, ok, err := r.read(depth+1, end)
		if err != nil {
			return v, false, err
		}
		if !ok {
			if r.pos >= len(r.src) {
				return v, false, &Error{line, fmt.Sprintf("unterminated %s", kind)}
			}
			r.pos++ // the closing delimiter
			break
		}
		v.Items = append(v.Items, item)
	}
	if kind == Map && len(v.Items)%2 != 0 {
		return v, false, &Error{line, "map has an odd number of forms"}
	}
	return v, true, nil
}

func (r *reader) dispatch(line, depth int) (Value, bool, error) {
	r.pos++
	if r.pos >= len(r.src) {
		return Value{}, false, r.errorf("unexpected end of input after #")
	}
	c := r.src[r.pos]
	switch c {
	case '{':
		r.pos++
		return r.collection(Set, '}', line, depth)
	case '_':
		r.pos++
		_, err := r.operand(depth, "form after #_")
		return Value{}, false, err
	case '"':
		r.pos++
		s, err := r.regex(line)
		return Value{Kind: Regex, Line: line, Str: s}, err == nil, err
	case '\'':
		r.pos++
		return r.wrap(Var, line, depth)
	case '=':
		r.pos++
		return r.wrap(ReaderEval, line, depth)
	case '(':
		body, err := r.operand(depth, "body")
		if err != nil {
			return Value{}, false, err
		}
		return Value{Kind: List, Line: line, Items: []Value{{Kind: Symbol, Str: Fn}, body}}, true, nil
	case '!':
		r.skipLine()
		return Value{}, false, nil
	case '#':
		r.pos--
		tok := r.token()
		switch tok {
		case "##Inf", "##-Inf", "##NaN":
			return Value{Kind: Number, Line: line, Str: tok}, true, nil
		}
		return Value{}, false, &Error{line, fmt.Sprintf("invalid symbolic value %q", tok)}
	case ':':
		r.pos--
		return r.namespacedMap(line, depth)
	case '?':
		r.pos++
		tag := "?"
		if r.pos < len(r.src) && r.src[r.pos] == '@' {
			r.pos++
			tag = "?@"
		}
		val, err := r.operand(depth, "reader conditional")
		if err == nil && val.Kind != List {
			err = &Error{line, "reader conditional must be a list"}
		}
		return Value{Kind: Tagged, Line: line, Str: tag, Items: []Value{val}}, err == nil, err
	}
	r.pos-- // the tag token starts at #
	tok := r.token()[1:]
	if tok == "" || !(tok[0] >= 'a' && tok[0] <= 'z' || tok[0] >= 'A' && tok[0] <= 'Z') {
		return Value{}, false, &Error{line, fmt.Sprintf("unsupported dispatch #%c", c)}
	}
	val, err := r.operand(depth, "value for tag #"+tok)
	return Value{Kind: Tagged, Line: line, Str: tok, Items: []Value{val}}, err == nil, err
}

// namespacedMap expands #:ns{:a 1} to {:ns/a 1}.
func (r *reader) namespacedMap(line, depth int) (Value, bool, error) {
	tok := r.token() // #:ns
	ns := tok[2:]
	if ns == "" || ns[0] == ':' {
		return Value{}, false, &Error{line, "auto-resolved namespaced maps (#::) are not supported"}
	}
	r.skipSpace()
	if r.pos >= len(r.src) || r.src[r.pos] != '{' {
		return Value{}, false, &Error{line, "namespaced map must be followed by a map"}
	}
	m, err := r.operand(depth, "map")
	if err != nil {
		return Value{}, false, err
	}
	for i := 0; i < len(m.Items); i += 2 {
		k := &m.Items[i]
		if k.Kind != Keyword && k.Kind != Symbol || strings.HasPrefix(k.Str, ":") {
			continue
		}
		if name, ok := strings.CutPrefix(k.Str, "_/"); ok {
			k.Str = name
		} else if !strings.Contains(k.Str, "/") || k.Str == "/" {
			k.Str = ns + "/" + k.Str
		}
	}
	m.Line = line
	return m, true, nil
}

// token reads up to the next whitespace or terminating macro character.
func (r *reader) token() string {
	start := r.pos
	r.pos++
	for r.pos < len(r.src) {
		c := r.src[r.pos]
		if c <= ' ' || c == ',' || strings.IndexByte(terminators, c) >= 0 {
			break
		}
		r.pos++
	}
	return string(r.src[start:r.pos])
}

var number = regexp.MustCompile(`^[-+]?(?:` +
	`(?:0[xX][0-9a-fA-F]+|0[0-7]*|[1-9][0-9]*|[1-9][0-9]?[rR][0-9a-zA-Z]+)N?` + // integers
	`|[0-9]+/[0-9]+` + // ratios
	`|[0-9]+(?:\.[0-9]*)?(?:[eE][-+]?[0-9]+)?M?)$`) // floats and decimals

func (r *reader) atom(line int) (Value, bool, error) {
	tok := r.token()
	if c := tok[0]; c >= '0' && c <= '9' || (c == '+' || c == '-') && len(tok) > 1 && tok[1] >= '0' && tok[1] <= '9' {
		if !number.MatchString(tok) {
			return Value{}, false, &Error{line, fmt.Sprintf("invalid number %q", tok)}
		}
		return Value{Kind: Number, Line: line, Str: tok}, true, nil
	}
	if !utf8.ValidString(tok) {
		return Value{}, false, &Error{line, "invalid UTF-8"}
	}
	switch tok {
	case "nil":
		return Value{Kind: Nil, Line: line}, true, nil
	case "true", "false":
		return Value{Kind: Bool, Line: line, Bool: tok == "true"}, true, nil
	}
	if strings.HasSuffix(tok, "/") && tok != "/" || strings.HasPrefix(tok, "/") && tok != "/" {
		return Value{}, false, &Error{line, fmt.Sprintf("invalid symbol %q", tok)}
	}
	return Value{Kind: Symbol, Line: line, Str: tok}, true, nil
}

var charNames = map[string]string{"newline": "\n", "space": " ", "tab": "\t", "return": "\r", "backspace": "\b", "formfeed": "\f"}

func (r *reader) char(line int) (Value, bool, error) {
	r.pos++ // backslash
	if r.pos >= len(r.src) {
		return Value{}, false, &Error{line, "unterminated character"}
	}
	// The first character is always part of the literal, even a delimiter.
	_, size := utf8.DecodeRune(r.src[r.pos:])
	start := r.pos
	r.pos += size
	for r.pos < len(r.src) {
		c := r.src[r.pos]
		if c <= ' ' || c == ',' || strings.IndexByte(terminators, c) >= 0 {
			break
		}
		r.pos++
	}
	tok := string(r.src[start:r.pos])
	if utf8.RuneCountInString(tok) == 1 {
		if tok == "\n" {
			r.line++
		}
		return Value{Kind: Char, Line: line, Str: tok}, true, nil
	}
	if s, ok := charNames[tok]; ok {
		return Value{Kind: Char, Line: line, Str: s}, true, nil
	}
	if len(tok) == 5 && tok[0] == 'u' {
		if n, err := strconv.ParseUint(tok[1:], 16, 16); err == nil {
			return Value{Kind: Char, Line: line, Str: string(rune(n))}, true, nil
		}
	}
	if len(tok) >= 2 && len(tok) <= 4 && tok[0] == 'o' {
		if n, err := strconv.ParseUint(tok[1:], 8, 16); err == nil && n <= 0377 {
			return Value{Kind: Char, Line: line, Str: string(rune(n))}, true, nil
		}
	}
	return Value{}, false, &Error{line, fmt.Sprintf("invalid character \\%s", tok)}
}

func (r *reader) str(line int) (string, error) {
	var b strings.Builder
	for r.pos < len(r.src) {
		c := r.src[r.pos]
		r.pos++
		switch c {
		case '"':
			return b.String(), nil
		case '\n':
			r.line++
			b.WriteByte(c)
		case '\\':
			if r.pos >= len(r.src) {
				return "", &Error{line, "unterminated string"}
			}
			e := r.src[r.pos]
			r.pos++
			switch e {
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'n':
				b.WriteByte('\n')
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case '\\', '"':
				b.WriteByte(e)
			case 'u':
				if r.pos+4 > len(r.src) {
					return "", r.errorf("invalid unicode escape")
				}
				n, err := strconv.ParseUint(string(r.src[r.pos:r.pos+4]), 16, 16)
				if err != nil {
					return "", r.errorf("invalid unicode escape")
				}
				r.pos += 4
				b.WriteRune(rune(n))
			default:
				if e < '0' || e > '7' {
					return "", r.errorf("invalid escape \\%c", e)
				}
				end := r.pos - 1
				for end < len(r.src) && end < r.pos+2 && r.src[end] >= '0' && r.src[end] <= '7' {
					end++
				}
				n, _ := strconv.ParseUint(string(r.src[r.pos-1:end]), 8, 16)
				if n > 0377 {
					return "", r.errorf("octal escape out of range")
				}
				r.pos = end
				b.WriteRune(rune(n))
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", &Error{line, "unterminated string"}
}

// regex keeps the pattern as written; only \" is special to the reader.
func (r *reader) regex(line int) (string, error) {
	start := r.pos
	for r.pos < len(r.src) {
		switch r.src[r.pos] {
		case '"':
			s := string(r.src[start:r.pos])
			r.pos++
			return s, nil
		case '\\':
			r.pos++
			if r.pos < len(r.src) && r.src[r.pos] == '\n' {
				r.line++
			}
		case '\n':
			r.line++
		}
		r.pos++
	}
	return "", &Error{line, "unterminated regex"}
}
