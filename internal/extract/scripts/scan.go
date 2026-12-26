package scripts

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// annotation is one @Name(...) found outside comments and strings.
type annotation struct {
	name string // simple name: Grab, GrabResolver, DependsOn, Repository
	line int
	args []arg
}

type arg struct {
	name     string // empty for a positional argument
	strs     []literal
	rawValue string // the argument text after "name ="
}

type literal struct {
	value    string
	template bool // contains string interpolation
}

// positional returns the string literals of positional arguments and of the
// named arguments listed in names.
func (a annotation) positional(names ...string) []literal {
	var out []literal
	for _, x := range a.args {
		if x.name == "" || contains(names, x.name) {
			out = append(out, x.strs...)
		}
	}
	return out
}

func (a annotation) named(names ...string) (literal, bool) {
	for _, x := range a.args {
		if contains(names, x.name) && len(x.strs) > 0 {
			return x.strs[0], true
		}
	}
	return literal{}, false
}

func (a annotation) raw(name string) (string, bool) {
	for _, x := range a.args {
		if x.name == name {
			return x.rawValue, true
		}
	}
	return "", false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// scanner walks Java, Groovy or Kotlin source, skipping comments and string
// literals. It is lenient: an unterminated single-line string ends at the
// line break, since Groovy's slashy strings are not understood.
type scanner struct {
	src         string
	interpolate bool // "..." strings may contain $templates (Groovy, Kotlin)
	kotlin      bool // no escapes in """...""", $$"..." needs $$ for a template, and /* */ nest
	lines       []int
}

func newScanner(src string, interpolate bool) *scanner {
	s := &scanner{src: src, interpolate: interpolate}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			s.lines = append(s.lines, i)
		}
	}
	return s
}

func (s *scanner) line(pos int) int {
	return sort.SearchInts(s.lines, pos) + 1
}

// skip returns the end of the comment or string starting at i, or i.
func (s *scanner) skip(i int) (int, *literal) {
	src := s.src
	switch {
	case strings.HasPrefix(src[i:], "//"):
		if j := strings.IndexByte(src[i:], '\n'); j >= 0 {
			return i + j, nil
		}
		return len(src), nil
	case strings.HasPrefix(src[i:], "/*") && s.kotlin:
		depth, j := 1, i+2
		for depth > 0 && j < len(src) {
			switch {
			case strings.HasPrefix(src[j:], "/*"):
				depth++
				j += 2
			case strings.HasPrefix(src[j:], "*/"):
				depth--
				j += 2
			default:
				j++
			}
		}
		return j, nil
	case strings.HasPrefix(src[i:], "/*"):
		if j := strings.Index(src[i+2:], "*/"); j >= 0 {
			return i + 2 + j + 2, nil
		}
		return len(src), nil
	case src[i] == '"' || src[i] == '\'':
		return s.str(i)
	}
	return i, nil
}

func (s *scanner) str(i int) (int, *literal) {
	src := s.src
	q := src[i : i+1]
	triple := strings.HasPrefix(src[i:], strings.Repeat(q, 3))
	start := i + 1
	if triple {
		start = i + 3
	}
	template := "$"
	for k := i - 2; s.kotlin && k >= 0 && src[k] == '$' && src[k+1] == '$'; k-- {
		template += "$"
	}
	var b strings.Builder
	lit := &literal{}
	for j := start; j < len(src); j++ {
		c := src[j]
		switch {
		case triple && strings.HasPrefix(src[j:], strings.Repeat(q, 3)):
			lit.value = b.String()
			return j + 3, lit
		case !triple && c == q[0]:
			lit.value = b.String()
			return j + 1, lit
		case !triple && c == '\n':
			lit.value = b.String()
			return j, lit
		case c == '\\' && j+1 < len(src) && !(triple && s.kotlin):
			j++
			switch src[j] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'b':
				b.WriteByte('\b')
			case 'u':
				if n, err := strconv.ParseUint(src[j+1:min(j+5, len(src))], 16, 16); err == nil && j+5 <= len(src) {
					b.WriteRune(rune(n))
					j += 4
				} else {
					b.WriteByte('u')
				}
			default:
				b.WriteByte(src[j])
			}
		case s.kotlin && q == `"` && strings.HasPrefix(src[j:], template+"{'$'}"):
			// A dollar sign as raw strings write it.
			b.WriteByte('$')
			j += len(template+"{'$'}") - 1
		case q == `"` && s.interpolate && strings.HasPrefix(src[j:], template) && j+len(template) < len(src) &&
			(src[j+len(template)] == '{' || isIdentStart(src[j+len(template)])):
			lit.template = true
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	lit.value = b.String()
	return len(src), lit
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isIdent(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' || c == '.' }

// annotations returns every annotation whose simple name is in names, with
// its arguments parsed. Annotations not listed (@Grapes) are entered, so the
// @Grab inside @Grapes([...]) is found too.
func (s *scanner) annotations(names ...string) ([]annotation, error) {
	src := s.src
	var out []annotation
	for i := 0; i < len(src); {
		if j, _ := s.skip(i); j != i {
			i = j
			continue
		}
		if src[i] != '@' {
			i++
			continue
		}
		at := i
		i++
		i += len(prefixFile(src[i:]))
		start := i
		for i < len(src) && isIdent(src[i]) {
			i++
		}
		qualified := src[start:i]
		simple := qualified[strings.LastIndexByte(qualified, '.')+1:]
		if !contains(names, simple) {
			continue
		}
		j := i
		for j < len(src) && strings.IndexByte(" \t\r\n", src[j]) >= 0 {
			j++
		}
		if j == len(src) || src[j] != '(' {
			continue
		}
		args, end, err := s.args(j)
		if err != nil {
			return nil, fmt.Errorf("%d: @%s: %v", s.line(at), simple, err)
		}
		out = append(out, annotation{name: simple, line: s.line(at), args: args})
		i = end
	}
	return out, nil
}

// prefixFile returns the Kotlin use-site target "file:" (with any spacing).
var fileTarget = regexp.MustCompile(`^file\s*:\s*`)

func prefixFile(s string) string { return fileTarget.FindString(s) }

var namedArg = regexp.MustCompile(`^\s*([A-Za-z_]\w*)\s*=([^=]|$)`)

// uncommented is the source from start to end with a blank for each comment.
func (s *scanner) uncommented(start, end int) string {
	var b strings.Builder
	for i := start; i < end; {
		j, lit := s.skip(i)
		switch {
		case j == i:
			b.WriteByte(s.src[i])
			i++
			continue
		case lit != nil:
			b.WriteString(s.src[i:j])
		default:
			b.WriteByte(' ')
		}
		i = j
	}
	return b.String()
}

// args parses the argument list whose "(" is at open. It returns the
// position after the closing ")".
func (s *scanner) args(open int) ([]arg, int, error) {
	src := s.src
	var out []arg
	cur := arg{}
	argStart := open + 1
	depth := 0
	finish := func(end int) {
		text := s.uncommented(argStart, end)
		if m := namedArg.FindStringSubmatch(text); m != nil {
			cur.name = m[1]
			cur.rawValue = strings.TrimSpace(text[strings.IndexByte(text, '=')+1:])
		} else {
			cur.rawValue = strings.TrimSpace(text)
		}
		if strings.TrimSpace(text) != "" {
			out = append(out, cur)
		}
		cur = arg{}
	}
	for i := open + 1; i < len(src); {
		if j, lit := s.skip(i); j != i {
			if lit != nil {
				cur.strs = append(cur.strs, *lit)
			}
			i = j
			continue
		}
		switch src[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				if src[i] != ')' {
					return nil, 0, fmt.Errorf("unbalanced %q", src[i])
				}
				finish(i)
				return out, i + 1, nil
			}
			depth--
		case ',':
			if depth == 0 {
				finish(i)
				argStart = i + 1
			}
		}
		i++
	}
	return nil, 0, fmt.Errorf("argument list is not closed")
}
