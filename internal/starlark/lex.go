package starlark

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

type tokKind int

const (
	tEOF tokKind = iota
	tNewline
	tIdent
	tString
	tNumber
	tOp
)

type token struct {
	kind tokKind
	text string // identifier, operator, number literal or decoded string
	line int
	// start and end are byte offsets into the source.
	start, end int
	// indented marks the first token of a logical line that does not start
	// in column 0, i.e. a line inside a block.
	indented bool
	format   bool // f-string: its value cannot be computed
}

type lexError struct {
	line int
	msg  string
}

func (e *lexError) Error() string { return fmt.Sprintf("%d: %s", e.line, e.msg) }

var ops = []string{
	"**=", "//=", ">>=", "<<=", "...",
	"==", "!=", "<=", ">=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "**", "//", "<<", ">>", "->", ":=",
}

const singleOps = "()[]{},:;.=+-*/%<>&|^~@"

// lex splits src into tokens. Newlines inside brackets are not tokens, as in
// Python; only unterminated strings, stray characters and unbalanced
// brackets are errors.
func lex(src string) ([]token, error) {
	var toks []token
	type open struct {
		c    byte
		line int
	}
	var stack []open
	line, lineStart, atLineStart := 1, 0, true
	emit := func(t token) {
		if atLineStart && t.kind != tNewline {
			t.indented = t.start > lineStart
			atLineStart = false
		}
		toks = append(toks, t)
	}
	newline := func(at int) {
		if len(stack) == 0 && len(toks) > 0 && toks[len(toks)-1].kind != tNewline {
			emit(token{kind: tNewline, line: line, start: at, end: at})
		}
	}
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '\n':
			newline(i)
			i++
			line++
			lineStart = i
			if len(stack) == 0 {
				atLineStart = true
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '\\':
			j := i + 1
			if j < len(src) && src[j] == '\r' {
				j++
			}
			if j >= len(src) || src[j] != '\n' {
				return nil, &lexError{line, "unexpected backslash"}
			}
			i = j + 1
			line++
		case isIdentStart(c):
			j := i
			for j < len(src) && isIdentPart(src[j]) {
				j++
			}
			word := src[i:j]
			if j < len(src) && (src[j] == '"' || src[j] == '\'') && isStringPrefix(word) {
				t, err := lexString(src, j, line, word)
				if err != nil {
					return nil, err
				}
				t.start = i
				emit(t)
				line += strings.Count(src[i:t.end], "\n")
				i = t.end
				continue
			}
			emit(token{kind: tIdent, text: word, line: line, start: i, end: j})
			i = j
		case c == '"' || c == '\'':
			t, err := lexString(src, i, line, "")
			if err != nil {
				return nil, err
			}
			emit(t)
			line += strings.Count(src[i:t.end], "\n")
			i = t.end
		case isDigit(c) || c == '.' && i+1 < len(src) && isDigit(src[i+1]):
			j := i + 1
			for j < len(src) {
				d := src[j]
				if isIdentPart(d) || d == '.' {
					j++
				} else if (d == '+' || d == '-') && (src[j-1] == 'e' || src[j-1] == 'E') && !strings.HasPrefix(strings.ToLower(src[i:j]), "0x") {
					j++
				} else {
					break
				}
			}
			emit(token{kind: tNumber, text: src[i:j], line: line, start: i, end: j})
			i = j
		default:
			op := ""
			for _, o := range ops {
				if strings.HasPrefix(src[i:], o) {
					op = o
					break
				}
			}
			if op == "" && strings.IndexByte(singleOps, c) >= 0 {
				op = string(c)
			}
			if op == "" {
				r, _ := utf8.DecodeRuneInString(src[i:])
				return nil, &lexError{line, fmt.Sprintf("unexpected character %q", r)}
			}
			switch op {
			case "(", "[", "{":
				stack = append(stack, open{op[0], line})
			case ")", "]", "}":
				want := map[string]byte{")": '(', "]": '[', "}": '{'}[op]
				if len(stack) == 0 || stack[len(stack)-1].c != want {
					return nil, &lexError{line, fmt.Sprintf("unexpected %q", op)}
				}
				stack = stack[:len(stack)-1]
			}
			emit(token{kind: tOp, text: op, line: line, start: i, end: i + len(op)})
			i += len(op)
		}
	}
	if len(stack) > 0 {
		o := stack[len(stack)-1]
		return nil, &lexError{o.line, fmt.Sprintf("%q is never closed", o.c)}
	}
	newline(len(src))
	toks = append(toks, token{kind: tEOF, line: line, start: len(src), end: len(src)})
	return toks, nil
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isIdentPart(c byte) bool { return isIdentStart(c) || isDigit(c) }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isStringPrefix(w string) bool {
	switch strings.ToLower(w) {
	case "r", "b", "u", "f", "rb", "br", "fr", "rf":
		return true
	}
	return false
}

// lexString reads the string literal whose opening quote is at src[i].
func lexString(src string, i, line int, prefix string) (token, error) {
	lower := strings.ToLower(prefix)
	raw, format := strings.Contains(lower, "r"), strings.Contains(lower, "f")
	q := src[i]
	delim := string(q)
	if strings.HasPrefix(src[i:], strings.Repeat(delim, 3)) {
		delim = strings.Repeat(delim, 3)
	}
	start, startLine := i, line
	i += len(delim)
	var b strings.Builder
	for {
		if i >= len(src) {
			return token{}, &lexError{startLine, "unterminated string"}
		}
		if strings.HasPrefix(src[i:], delim) {
			return token{kind: tString, text: b.String(), line: startLine, start: start, end: i + len(delim), format: format}, nil
		}
		c := src[i]
		switch {
		case c == '\n' && len(delim) == 1:
			return token{}, &lexError{startLine, "unterminated string"}
		case c == '\\' && i+1 < len(src):
			if raw {
				b.WriteString(src[i : i+2])
				i += 2
				continue
			}
			n := unescape(src[i+1:], &b)
			i += 1 + n
		default:
			b.WriteByte(c)
			i++
		}
	}
}

// unescape decodes the escape sequence at the start of s (just after the
// backslash) into b and returns how many bytes of s it used. Unknown escapes
// are kept as written.
func unescape(s string, b *strings.Builder) int {
	c := s[0]
	simple := map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', 'a': '\a', 'b': '\b', 'f': '\f', 'v': '\v', '\\': '\\', '\'': '\'', '"': '"'}
	if r, ok := simple[c]; ok {
		b.WriteByte(r)
		return 1
	}
	switch {
	case c == '\n':
		return 1
	case c == '\r' && len(s) > 1 && s[1] == '\n':
		return 2
	case c >= '0' && c <= '7':
		n := 1
		for n < 3 && n < len(s) && s[n] >= '0' && s[n] <= '7' {
			n++
		}
		v, _ := strconv.ParseUint(s[:n], 8, 8)
		b.WriteByte(byte(v))
		return n
	case c == 'x' || c == 'u' || c == 'U':
		width := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
		if len(s) > width {
			if v, err := strconv.ParseUint(s[1:1+width], 16, 32); err == nil {
				if c == 'x' {
					b.WriteByte(byte(v))
				} else {
					b.WriteRune(rune(v))
				}
				return 1 + width
			}
		}
	}
	b.WriteByte('\\')
	b.WriteByte(c)
	return 1
}
