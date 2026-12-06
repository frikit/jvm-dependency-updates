package bld

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// token is one Java token: an identifier or number, a string literal
// (decoded, str set), or a single punctuation character.
type token struct {
	text string
	str  bool
	line int
}

// tokenize splits Java source into tokens, dropping comments and
// whitespace. Text blocks and char literals are kept as strings.
func tokenize(src string) ([]token, error) {
	var tokens []token
	line := 1
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case strings.HasPrefix(src[i:], "//"):
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return nil, fmt.Errorf("line %d: unterminated comment", line)
			}
			line += strings.Count(src[i:i+2+end], "\n")
			i += end + 4
		case strings.HasPrefix(src[i:], `"""`):
			end := strings.Index(src[i+3:], `"""`)
			if end < 0 {
				return nil, fmt.Errorf("line %d: unterminated text block", line)
			}
			tokens = append(tokens, token{src[i+3 : i+3+end], true, line})
			line += strings.Count(src[i:i+6+end], "\n")
			i += end + 6
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(src) && src[j] != c && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(src) || src[j] != c {
				return nil, fmt.Errorf("line %d: unterminated string", line)
			}
			text := src[i+1 : j]
			if c == '"' {
				if v, err := strconv.Unquote(`"` + text + `"`); err == nil {
					text = v
				}
			}
			tokens = append(tokens, token{text, true, line})
			i = j + 1
		case isIdent(rune(c)):
			j := i
			for j < len(src) && isIdent(rune(src[j])) {
				j++
			}
			tokens = append(tokens, token{src[i:j], false, line})
			i = j
		default:
			tokens = append(tokens, token{string(c), false, line})
			i++
		}
	}
	return tokens, nil
}

func isIdent(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) || r >= 0x80
}

// args splits the tokens of a call's argument list, starting just after
// its '(', into arguments. It returns them and the index after ')'.
func args(tokens []token, i int) ([][]token, int, bool) {
	var out [][]token
	var cur []token
	depth := 0
	for ; i < len(tokens); i++ {
		t := tokens[i]
		if !t.str {
			switch t.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth == 0 {
					if len(cur) > 0 || len(out) > 0 {
						out = append(out, cur)
					}
					return out, i + 1, true
				}
				depth--
			case ",":
				if depth == 0 {
					out = append(out, cur)
					cur = nil
					continue
				}
			case ";":
				return nil, i, false
			}
		}
		cur = append(cur, t)
	}
	return nil, i, false
}
