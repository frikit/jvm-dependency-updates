package bazel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// gsonJSON reads a MODULE.bazel.lock as Bazel does, with Gson's lenient
// JsonReader (Gson.fromJson in Gson 2.9.0 to 2.11.0, Bazel 7.0 to 9.3),
// and returns the same value as strict JSON for encoding/json. Gson also
// takes comments (//, # and /* */), unquoted and single-quoted names and
// strings, = or => after a name, ; between members and elements, a missing
// array element as null, any case of true, false and null, unescaped
// control characters in strings, and the prefix )]}' with a newline; after
// the top-level value it takes only whitespace (checked with Bazel 7.7.3,
// 8.9.0 and 9.3.3). An unquoted string becomes a JSON string.
//
// null is true when Gson reads no value: the file holds none (only
// whitespace and comments) or its top-level value is null, after which Gson
// checks nothing.
func gsonJSON(data []byte) (out []byte, null bool, err error) {
	g := &gsonReader{data: data}
	// Gson skips a byte order mark at the start.
	if bytes.HasPrefix(data, []byte("\xEF\xBB\xBF")) {
		g.pos = len("\xEF\xBB\xBF")
		g.lineStart = g.pos
	}
	// consumeNonExecutePrefix.
	c, err := g.nextNonWhitespace()
	if err != nil {
		return nil, false, err
	}
	if c == -1 {
		return []byte("null"), true, nil
	}
	g.pos--
	if bytes.HasPrefix(data[g.pos:], []byte(")]}'\n")) {
		g.pos += 5
		g.line++
		g.lineStart = g.pos
	}
	c, err = g.nextNonWhitespace()
	if err != nil {
		return nil, false, err
	}
	if c == -1 {
		return []byte("null"), true, nil
	}
	if c != '{' {
		// BazelLockFileValue's adapter takes null, else it begins an
		// object before it reads any further.
		g.pos--
		if g.keyword() == "null" {
			return []byte("null"), true, nil
		}
		return nil, false, errNoObject
	}
	if err := g.object(1); err != nil {
		return nil, false, err
	}
	// Gson.assertFullConsumption peeks once more in its strict mode, which
	// takes nothing but whitespace.
	for g.pos < len(data) {
		c := data[g.pos]
		g.pos++
		switch c {
		case '\n':
			g.line++
			g.lineStart = g.pos
			continue
		case ' ', '\t', '\r':
			continue
		}
		return nil, false, g.syntax("Use JsonReader.setLenient(true) to accept malformed JSON")
	}
	return g.out.Bytes(), false, nil
}

// errNoObject: the file's value is no JSON object ("Expected BEGIN_OBJECT
// but was ...", checked with Bazel 7.7.3, 8.9.0 and 9.3.3).
var errNoObject = errors.New("it holds no JSON object")

// gsonReader is Gson's JsonReader in its lenient mode, writing what it
// reads to out.
type gsonReader struct {
	data            []byte
	pos             int
	line, lineStart int
	out             bytes.Buffer
}

// maxDepth bounds the nesting, as encoding/json does.
const maxDepth = 10000

// gsonNumberMax is the length of Gson's buffer: a number that long or
// longer is an unquoted string to it.
const gsonNumberMax = 1024

func (g *gsonReader) syntax(msg string) error {
	return fmt.Errorf("%s at line %d column %d", msg, g.line+1, g.pos-g.lineStart+1)
}

// nextNonWhitespace returns the next character that is no whitespace or
// comment and moves past it, -1 at the end.
func (g *gsonReader) nextNonWhitespace() (int, error) {
	for g.pos < len(g.data) {
		c := g.data[g.pos]
		g.pos++
		switch c {
		case '\n':
			g.line++
			g.lineStart = g.pos
			continue
		case ' ', '\r', '\t':
			continue
		case '/':
			if g.pos == len(g.data) {
				return int(c), nil
			}
			switch g.data[g.pos] {
			case '*':
				end := bytes.Index(g.data[g.pos+1:], []byte("*/"))
				if end < 0 {
					g.pos = len(g.data)
					return 0, g.syntax("Unterminated comment")
				}
				g.skipLines(g.pos + 1 + end + 2)
				continue
			case '/':
				g.pos++
				g.skipToEndOfLine()
				continue
			}
			return int(c), nil
		case '#':
			g.skipToEndOfLine()
			continue
		}
		return int(c), nil
	}
	return -1, nil
}

// skipLines moves to end, counting the lines it passes.
func (g *gsonReader) skipLines(end int) {
	for ; g.pos < end; g.pos++ {
		if g.data[g.pos] == '\n' {
			g.line++
			g.lineStart = g.pos + 1
		}
	}
}

func (g *gsonReader) skipToEndOfLine() {
	for g.pos < len(g.data) {
		c := g.data[g.pos]
		g.pos++
		if c == '\n' {
			g.line++
			g.lineStart = g.pos
			return
		}
		if c == '\r' {
			return
		}
	}
}

// literal is Gson's isLiteral: the characters of an unquoted name or
// value.
func literal(c byte) bool {
	switch c {
	case '/', '\\', ';', '#', '=', '{', '}', '[', ']', ':', ',', ' ', '\t', '\f', '\r', '\n':
		return false
	}
	return true
}

// value reads the value that starts with c, which nextNonWhitespace
// returned; in an array, a separator or a closing bracket there is a
// missing element (null).
func (g *gsonReader) value(c, depth int, inArray bool) error {
	if depth > maxDepth {
		return g.syntax("Nesting too deep")
	}
	switch c {
	case -1:
		return g.syntax("End of input")
	case ']', ';', ',':
		if inArray {
			g.pos--
			g.out.WriteString("null")
			return nil
		}
		return g.syntax("Unexpected value")
	case '"', '\'':
		return g.quoted(byte(c))
	case '[':
		return g.array(depth + 1)
	case '{':
		return g.object(depth + 1)
	}
	g.pos--
	if kw := g.keyword(); kw != "" {
		g.out.WriteString(kw)
		return nil
	}
	if n := g.number(); n != "" {
		g.out.WriteString(n)
		return nil
	}
	if !literal(g.data[g.pos]) {
		return g.syntax("Expected value")
	}
	g.unquoted()
	return nil
}

// keyword is Gson's peekKeyword: true, false or null in any case, not
// followed by a literal character.
func (g *gsonReader) keyword() string {
	for _, kw := range []string{"true", "false", "null"} {
		end := g.pos + len(kw)
		// Over len(kw) bytes, EqualFold matches only ASCII letters.
		if end > len(g.data) || !strings.EqualFold(string(g.data[g.pos:end]), kw) {
			continue
		}
		if end < len(g.data) && literal(g.data[end]) {
			return ""
		}
		g.pos = end
		return kw
	}
	return ""
}

// gsonNumber is the number grammar of Gson's peekNumber, which is JSON's.
var gsonNumber = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?`)

// number is Gson's peekNumber: a JSON number not followed by a literal
// character.
func (g *gsonReader) number() string {
	m := gsonNumber.Find(g.data[g.pos:])
	if m == nil || len(m) >= gsonNumberMax {
		return ""
	}
	end := g.pos + len(m)
	if end < len(g.data) && literal(g.data[end]) {
		return ""
	}
	g.pos = end
	return string(m)
}

// unquoted reads an unquoted name or value, which becomes a JSON string.
func (g *gsonReader) unquoted() {
	start := g.pos
	for g.pos < len(g.data) && literal(g.data[g.pos]) {
		g.pos++
	}
	g.writeString(string(g.data[start:g.pos]))
}

func (g *gsonReader) writeString(s string) {
	b, _ := json.Marshal(s) // a string always encodes
	g.out.Write(b)
}

// quoted reads a string after its opening quote, " or ', as Gson's
// nextQuotedValue does: control characters pass as they are.
func (g *gsonReader) quoted(quote byte) error {
	var units []uint16 // the \u escapes in a row, for surrogate pairs
	var b strings.Builder
	flush := func() {
		if len(units) > 0 {
			b.WriteString(string(utf16.Decode(units)))
			units = units[:0]
		}
	}
	for g.pos < len(g.data) {
		c := g.data[g.pos]
		g.pos++
		switch c {
		case quote:
			flush()
			g.writeString(b.String())
			return nil
		case '\n':
			g.line++
			g.lineStart = g.pos
		case '\\':
			if g.pos == len(g.data) {
				return g.syntax("Unterminated escape sequence")
			}
			e := g.data[g.pos]
			g.pos++
			if e == 'u' {
				if g.pos+4 > len(g.data) {
					return g.syntax("Unterminated escape sequence")
				}
				n, err := strconv.ParseUint(string(g.data[g.pos:g.pos+4]), 16, 16)
				if err != nil {
					return g.syntax("Malformed Unicode escape \\u" + string(g.data[g.pos:g.pos+4]))
				}
				g.pos += 4
				units = append(units, uint16(n))
				continue
			}
			flush()
			switch e {
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 'f':
				b.WriteByte('\f')
			case '\n':
				g.line++
				g.lineStart = g.pos
				b.WriteByte('\n')
			case '\'', '"', '\\', '/':
				b.WriteByte(e)
			default:
				return g.syntax("Invalid escape sequence")
			}
			continue
		}
		flush()
		b.WriteByte(c)
	}
	return g.syntax("Unterminated string")
}

// array reads an array after its [.
func (g *gsonReader) array(depth int) error {
	g.out.WriteByte('[')
	for first := true; ; first = false {
		if !first {
			c, err := g.nextNonWhitespace()
			if err != nil {
				return err
			}
			switch c {
			case ']':
				g.out.WriteByte(']')
				return nil
			case ';', ',':
			default:
				return g.syntax("Unterminated array")
			}
			g.out.WriteByte(',')
		}
		c, err := g.nextNonWhitespace()
		if err != nil {
			return err
		}
		if c == ']' && first {
			g.out.WriteByte(']')
			return nil
		}
		if err := g.value(c, depth, true); err != nil {
			return err
		}
	}
}

// object reads an object after its {.
func (g *gsonReader) object(depth int) error {
	g.out.WriteByte('{')
	for first := true; ; first = false {
		if !first {
			c, err := g.nextNonWhitespace()
			if err != nil {
				return err
			}
			switch c {
			case '}':
				g.out.WriteByte('}')
				return nil
			case ';', ',':
			default:
				return g.syntax("Unterminated object")
			}
			g.out.WriteByte(',')
		}
		c, err := g.nextNonWhitespace()
		if err != nil {
			return err
		}
		switch {
		case c == -1:
			return g.syntax("End of input")
		case c == '"' || c == '\'':
			if err := g.quoted(byte(c)); err != nil {
				return err
			}
		case c == '}' && first:
			g.out.WriteByte('}')
			return nil
		case c != '}' && literal(byte(c)):
			g.pos--
			g.unquoted()
		default:
			return g.syntax("Expected name")
		}
		g.out.WriteByte(':')
		c, err = g.nextNonWhitespace()
		if err != nil {
			return err
		}
		switch c {
		case ':':
		case '=':
			if g.pos < len(g.data) && g.data[g.pos] == '>' {
				g.pos++
			}
		default:
			return g.syntax("Expected ':'")
		}
		c, err = g.nextNonWhitespace()
		if err != nil {
			return err
		}
		if err := g.value(c, depth, false); err != nil {
			return err
		}
	}
}

// javaInt says whether Gson's JsonReader.nextInt reads the JSON value raw
// as a Java int, as BazelLockFileValue's lockFileVersion: an integral
// number within its range, or a string that Integer.parseInt reads, or
// Double.parseDouble as such a number; null and no value count as one too,
// as Bazel then keeps its default (checked with Bazel 7.7.3, 8.9.0 and
// 9.3.3).
func javaInt(raw json.RawMessage) bool {
	s := string(raw)
	switch {
	case s == "" || s == "null":
		return true
	case s[0] == '"':
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return false
		}
		if javaParseInt(str) {
			return true
		}
		f, ok := javaDouble(str)
		return ok && integralInt(f)
	case s[0] == '-' || s[0] >= '0' && s[0] <= '9':
		if _, err := strconv.ParseInt(s, 10, 32); err == nil {
			return true
		}
		f, err := strconv.ParseFloat(s, 64)
		return err == nil && integralInt(f)
	}
	// true, false, an object or an array: "Expected an int".
	return false
}

// javaParseInt says whether Java's Integer.parseInt reads s: a sign, then
// digits that Character.digit takes, within an int's range. Those are the
// decimal digits (Unicode's Nd) of any script, such as ٢٨ or ２８, but only
// in the Basic Multilingual Plane: parseInt walks UTF-16 units, and a digit
// beyond it is two surrogates (checked with Bazel 7.7.3 and 9.3.3 on a
// quoted top-level lockFileVersion; #157).
func javaParseInt(s string) bool {
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" {
		return false
	}
	var n int64
	for _, r := range s {
		d := javaDigit(r)
		if d < 0 {
			return false
		}
		if n = n*10 + int64(d); n > math.MaxInt32+1 {
			return false
		}
	}
	return neg || n <= math.MaxInt32
}

// javaDigit is Character.digit(c, 10) for a character of the Basic
// Multilingual Plane, -1 for no digit. Unicode puts the digits of a script
// in runs of ten from zero, so a digit's value is its place in its run.
func javaDigit(r rune) int {
	if r > 0xFFFF || !unicode.IsDigit(r) {
		return -1
	}
	n := 0
	for unicode.IsDigit(r - rune(n) - 1) {
		n++
	}
	return n % 10
}

func integralInt(f float64) bool {
	return f == math.Trunc(f) && f >= math.MinInt32 && f <= math.MaxInt32
}

var (
	javaDecimal = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?[fFdD]?$`)
	javaHex     = regexp.MustCompile(`^[+-]?0[xX](?:[0-9a-fA-F]+\.?[0-9a-fA-F]*|\.[0-9a-fA-F]+)[pP][+-]?[0-9]+[fFdD]?$`)
)

// javaDouble is Java's Double.parseDouble for the finite numbers: it
// trims the characters up to a space at both ends, and takes a float or
// double suffix and hexadecimal numbers. NaN and Infinity are no int.
func javaDouble(s string) (float64, bool) {
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	if !utf8.ValidString(s) || !javaDecimal.MatchString(s) && !javaHex.MatchString(s) {
		return 0, false
	}
	s = strings.TrimRight(s, "fFdD")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return f, true
}
