package extract

import "strings"

// Property returns the last value of key in a Java .properties document, the
// 1-based line its key starts on, and whether the key occurs. Logical lines
// continued with a trailing backslash, both separators (=, :, whitespace) and
// the common escapes are understood; \uXXXX escapes are left as they are. A
// key alone on its line is present with an empty value, as in
// java.util.Properties.
func Property(data []byte, key string) (value string, line int, found bool) {
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		first := i + 1
		l := strings.TrimLeft(strings.TrimSuffix(lines[i], "\r"), " \t\f")
		if strings.HasPrefix(l, "#") || strings.HasPrefix(l, "!") {
			continue
		}
		for i+1 < len(lines) && (len(l)-len(strings.TrimRight(l, `\`)))%2 == 1 {
			i++
			l = l[:len(l)-1] + strings.TrimLeft(strings.TrimSuffix(lines[i], "\r"), " \t\f")
		}
		sep := strings.IndexAny(l, " \t:=")
		if sep < 0 {
			sep = len(l)
		}
		if l[:sep] != key {
			continue
		}
		v := strings.TrimLeft(l[sep:], " \t\f")
		if strings.HasPrefix(v, "=") || strings.HasPrefix(v, ":") {
			v = strings.TrimLeft(v[1:], " \t\f")
		}
		value, line, found = unescape(strings.TrimRight(v, " \t\f")), first, true
	}
	return value, line, found
}

func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 'f':
			b.WriteByte('\f')
		case 'u':
			b.WriteString(`\u`)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
