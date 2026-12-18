package metadata

import "strings"

// javaRegexRejects reports whether java.util.regex.Pattern (JDK 21) is
// sure to reject expr, for the errors jvmup can tell without reading the
// whole of Java's syntax:
//
//   - a parenthesis or character class that does not close (classes nest
//     in Java, and a "]" right after "[" or "[^" is literal), or a ")"
//     without its "(";
//   - a backslash at the end, or before a letter Java gives no meaning
//     (\i, \E outside \Q, and in a class also \b, \A, \G, \R, \X, \Z and
//     \z), or with what must follow it missing: \x without two hex digits
//     or {hex}, \u without four, \c without a character, \0 without an
//     octal digit;
//   - a "{" outside a class that is no {n}, {n,} or {n,m}, or one with n
//     above m.
//
// \Q quotes up to \E or the end. With the comments flag (?x) it gives up:
// white space and # comments change what the rest means. Anything else is
// left to Go's parser. Checked against JDK 21 on the patterns of
// TestJavaRegexRejects (#183).
func javaRegexRejects(expr string) bool {
	r := []rune(expr)
	depth := 0
	for i := 0; i < len(r); {
		switch r[i] {
		case '\\':
			next, bad := javaEscape(r, i, false)
			if bad {
				return true
			}
			i = next
		case '[':
			next, bad := javaClass(r, i)
			if bad {
				return true
			}
			i = next
		case '(':
			depth++
			i++
			if i < len(r) && r[i] == '?' {
				for j := i + 1; j < len(r) && (r[j] == '-' || r[j] >= 'a' && r[j] <= 'z' || r[j] >= 'A' && r[j] <= 'Z'); j++ {
					if r[j] == 'x' {
						return false
					}
				}
			}
		case ')':
			depth--
			if depth < 0 {
				return true
			}
			i++
		case '{':
			next, ok := javaRepetition(r, i)
			if !ok {
				return true
			}
			i = next
		default:
			i++
		}
	}
	return depth != 0
}

// javaClass reads the character class that starts at r[i], "[", and
// returns the index after it; bad when Java rejects it.
func javaClass(r []rune, i int) (next int, bad bool) {
	i++
	if i < len(r) && r[i] == '^' {
		i++
	}
	if i < len(r) && r[i] == ']' {
		i++
	}
	for i < len(r) {
		switch r[i] {
		case ']':
			return i + 1, false
		case '[':
			if i, bad = javaClass(r, i); bad {
				return i, true
			}
		case '\\':
			if i, bad = javaEscape(r, i, true); bad {
				return i, true
			}
		default:
			i++
		}
	}
	return i, true
}

// javaEscape reads the escape that starts at r[i], "\", and returns the
// index after it; bad when Java rejects it.
func javaEscape(r []rune, i int, inClass bool) (next int, bad bool) {
	if i+1 >= len(r) {
		return i, true
	}
	c := r[i+1]
	i += 2
	if strings.ContainsRune("CEFIJKLMOTUYgijlmoqy", c) || inClass && strings.ContainsRune("ABGRXZbz", c) {
		return i, true
	}
	hex := func(n int) bool {
		for k := range n {
			if i+k >= len(r) || !strings.ContainsRune("0123456789abcdefABCDEF", r[i+k]) {
				return false
			}
		}
		return true
	}
	// after skips to just past the rune end, when r[i] is open.
	after := func(open, end rune) int {
		if i < len(r) && r[i] == open {
			for k := i + 1; k < len(r); k++ {
				if r[k] == end {
					return k + 1
				}
			}
		}
		return i
	}
	switch c {
	case 'Q':
		for k := i; k+1 < len(r); k++ {
			if r[k] == '\\' && r[k+1] == 'E' {
				return k + 2, false
			}
		}
		return len(r), false
	case 'x':
		if i < len(r) && r[i] == '{' {
			end := after('{', '}')
			if end == i || end == i+2 {
				return i, true
			}
			for k := i + 1; k < end-1; k++ {
				if !strings.ContainsRune("0123456789abcdefABCDEF", r[k]) {
					return i, true
				}
			}
			return end, false
		}
		if !hex(2) {
			return i, true
		}
		return i + 2, false
	case 'u':
		if !hex(4) {
			return i, true
		}
		return i + 4, false
	case 'c':
		if i >= len(r) {
			return i, true
		}
		return i + 1, false
	case '0':
		if i >= len(r) || r[i] < '0' || r[i] > '7' {
			return i, true
		}
		return i, false
	case 'b':
		// \b{g}, a grapheme boundary.
		return after('{', '}'), false
	case 'k':
		return after('<', '>'), false
	case 'N':
		return after('{', '}'), false
	case 'p', 'P':
		if end := after('{', '}'); end != i {
			return end, false
		}
		return min(i+1, len(r)), false
	}
	return i, false
}

// javaRepetition reads the counted repetition that starts at r[i], "{",
// and returns the index after it; ok is false when Java rejects it: no
// {n}, {n,} or {n,m}, or n above m.
func javaRepetition(r []rune, i int) (next int, ok bool) {
	i++
	number := func() (n int, digits bool) {
		for i < len(r) && r[i] >= '0' && r[i] <= '9' {
			if n < 1<<30 {
				n = n*10 + int(r[i]-'0')
			}
			i++
			digits = true
		}
		return n, digits
	}
	low, digits := number()
	if !digits {
		return i, false
	}
	high := low
	if i < len(r) && r[i] == ',' {
		i++
		var d bool
		if high, d = number(); !d {
			high = low
		}
	}
	if i >= len(r) || r[i] != '}' || high < low {
		return i, false
	}
	return i + 1, true
}
