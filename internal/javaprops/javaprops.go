// Package javaprops reads the java.util.Properties text format, which build
// tools use for their settings and credentials files.
package javaprops

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Entry is one key and value, in file order.
type Entry struct {
	Key, Value string
	// Line is the 1-based line the key starts on.
	Line int
}

// Parse reads a .properties document as java.util.Properties.load does:
// '#' and '!' comments, a key ending at the first unescaped '=', ':' or
// white space, logical lines continued by a trailing backslash, and the
// escapes \t \n \r \f \uXXXX. Values keep their trailing white space, as in
// Java; a key alone on its line has an empty value. Entries come in file
// order, so a repeated key's last entry is the one Java keeps.
func Parse(text string) []Entry {
	var out []Entry
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
	for i := 0; i < len(lines); i++ {
		first := i + 1
		line := strings.TrimLeft(lines[i], " \t\f")
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		// A line ending in an odd number of backslashes continues on the next
		// one, without that line's leading white space. At the end of the
		// text the backslash is dropped.
		if continued(line) && i+1 < len(lines) {
			var b strings.Builder
			for continued(line) && i+1 < len(lines) {
				i++
				b.WriteString(line[:len(line)-1])
				line = strings.TrimLeft(lines[i], " \t\f")
			}
			b.WriteString(line)
			line = b.String()
		}
		if continued(line) {
			line = line[:len(line)-1]
		}
		end := len(line)
		for j := 0; j < len(line); j++ {
			if line[j] == '\\' {
				j++
				continue
			}
			if strings.IndexByte("=: \t\f", line[j]) >= 0 {
				end = j
				break
			}
		}
		key, rest := line[:end], strings.TrimLeft(line[end:], " \t\f")
		if rest != "" && (rest[0] == '=' || rest[0] == ':') {
			rest = strings.TrimLeft(rest[1:], " \t\f")
		}
		out = append(out, Entry{Key: Unescape(key), Value: Unescape(rest), Line: first})
	}
	return out
}

// Map returns the properties of a document; a repeated key keeps its last value.
func Map(text string) map[string]string {
	props := map[string]string{}
	for _, e := range Parse(text) {
		props[e.Key] = e.Value
	}
	return props
}

func continued(line string) bool {
	n := 0
	for n < len(line) && line[len(line)-1-n] == '\\' {
		n++
	}
	return n%2 == 1
}

// Unescape decodes the escapes of a key or value: \t \n \r \f, \uXXXX
// (a surrogate pair of two escapes is one character, as Java's UTF-16
// strings hold it) and a backslash before any other character, which stands
// for that character. Java rejects a \u not followed by four hex digits
// ("Malformed \uxxxx encoding") and loads nothing; such text is kept as it
// is here, so one bad escape does not cost the rest of the file.
func Unescape(s string) string {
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
			r, ok := hex4(s[i+1:])
			if !ok {
				b.WriteString(`\u`)
				continue
			}
			i += 4
			if utf16.IsSurrogate(r) && strings.HasPrefix(s[i+1:], `\u`) {
				if low, ok := hex4(s[i+3:]); ok {
					if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
						b.WriteRune(pair)
						i += 6
						continue
					}
				}
			}
			// A lone surrogate has no UTF-8 encoding: it becomes U+FFFD.
			b.WriteRune(r)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// hex4 reads four hex digits at the start of s.
func hex4(s string) (rune, bool) {
	if len(s) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range []byte(s[:4]) {
		var d byte
		switch {
		case '0' <= c && c <= '9':
			d = c - '0'
		case 'a' <= c && c <= 'f':
			d = c - 'a' + 10
		case 'A' <= c && c <= 'F':
			d = c - 'A' + 10
		default:
			return 0, false
		}
		r = r<<4 | rune(d)
	}
	return r, true
}

// Latin1 decodes a file as Properties.load(InputStream) does: as ISO-8859-1,
// each byte the character of the same code point. Gradle, JeKa, sbt, Ant,
// Ivy and the wrappers read their .properties files this way, so a UTF-8
// "é" in them is the two characters "Ã©".
func Latin1(data []byte) string {
	var b strings.Builder
	b.Grow(len(data))
	for _, c := range data {
		b.WriteRune(rune(c))
	}
	return b.String()
}

// UTF8 decodes a file as a Java Reader for UTF-8 does (bld, Amper, coursier
// on JDK 18 and later): each maximal part of an invalid sequence becomes
// one U+FFFD, as the JDK's decoder replaces them.
func UTF8(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var b strings.Builder
	for len(data) > 0 {
		r, n := utf8.DecodeRune(data)
		if r == utf8.RuneError && n == 1 {
			n = invalidPrefix(data)
		}
		b.WriteRune(r)
		data = data[n:]
	}
	return b.String()
}

// invalidPrefix is the length of the maximal subpart of the invalid
// sequence data starts with: a lead byte and the continuation bytes that
// could still have completed it. Unlike the Unicode standard, the JDK takes
// an encoded surrogate (ED A0..BF ..) as one invalid sequence.
func invalidPrefix(data []byte) int {
	need, lo, hi := 0, byte(0x80), byte(0xBF)
	switch c := data[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 1
	case c == 0xE0:
		need, lo = 2, 0xA0
	case c >= 0xE1 && c <= 0xEF:
		need = 2
	case c == 0xF0:
		need, lo = 3, 0x90
	case c == 0xF4:
		need, hi = 3, 0x8F
	case c >= 0xF1 && c <= 0xF3:
		need = 3
	}
	n := 1
	for ; n <= need && n < len(data); n++ {
		if data[n] < lo || data[n] > hi {
			break
		}
		lo, hi = 0x80, 0xBF
	}
	return n
}
