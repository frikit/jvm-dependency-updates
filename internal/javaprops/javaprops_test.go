package javaprops

import (
	"reflect"
	"strings"
	"testing"
)

// The expected values are what java.util.Properties.load (JDK 21) reads
// from the same text, except where noted.
func TestParse(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []Entry
	}{
		{"unicode escape", "key=p\\u0040ss\n", []Entry{{"key", "p@ss", 1}}},
		{"upper and lower hex", "key=\\u00e9\\u00C9\n", []Entry{{"key", "éÉ", 1}}},
		{"surrogate pair is one character", "key=\\uD83D\\uDE00x\n", []Entry{{"key", "😀x", 1}}},
		{"lone surrogate", "key=\\uD83Dx\n", []Entry{{"key", "\uFFFDx", 1}}},
		{"low before high is not a pair", "key=\\uDE00\\uD83D\n", []Entry{{"key", "\uFFFD\uFFFD", 1}}},
		{"high then a non-surrogate escape", "key=\\uD83D\\u0041\n", []Entry{{"key", "\uFFFDA", 1}}},
		// Java throws "Malformed \uxxxx encoding" and loads nothing.
		{"high then a malformed escape", "key=\\uD83D\\uZZ\n", []Entry{{"key", "\uFFFD\\uZZ", 1}}},
		{"malformed escape kept", "key=\\uZZZZ\nother=\\u00\n", []Entry{{"key", `\uZZZZ`, 1}, {"other", `\u00`, 2}}},
		{"trailing white space kept", "key=a \t\n", []Entry{{"key", "a \t", 1}}},
		{"escaped trailing space", "key=a\\ \n", []Entry{{"key", "a ", 1}}},
		{"backslash at the end of the text", "key=end\\", []Entry{{"key", "end", 1}}},
		{"escaped key", "k\\u0065y=1\nk\\=e\\:y = v\n", []Entry{{"key", "1", 1}, {"k=e:y", "v", 2}}},
		{"lone carriage return ends a line", "key=x\rother=y\n", []Entry{{"key", "x", 1}, {"other", "y", 2}}},
		{"continuation and line numbers", "# c\n\n  key = one\\\n    two\r\nnext:3", []Entry{{"key", "onetwo", 3}, {"next", "3", 5}}},
		{"comment is not continued", "# a\\\nkey=1", []Entry{{"key", "1", 2}}},
		{"key alone", "key\n", []Entry{{"key", "", 1}}},
		{"other escapes", "key=\\t\\n\\r\\f\\q\\\\", []Entry{{"key", "\t\n\r\fq\\", 1}}},
		{"second separator is value", "key = = v", []Entry{{"key", "= v", 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Parse(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestMapLastWins(t *testing.T) {
	got := Map("a=1\nb=2\na=3 \n")
	if want := map[string]string{"a": "3 ", "b": "2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

// Decoding as Java reads a file: Properties.load(InputStream) as ISO-8859-1,
// a UTF-8 Reader with U+FFFD for each maximal invalid part. The expected
// strings are what JDK 21 decodes from the same bytes (#14).
func TestDecode(t *testing.T) {
	for _, tc := range []struct {
		name             string
		data             string
		latin1, utf8Want string
	}{
		{"ascii", "p=x", "p=x", "p=x"},
		{"utf-8 e acute", "p=\xc3\xa9", "p=Ã©", "p=é"},
		{"latin-1 e acute", "p=\xe9x", "p=éx", "p=\uFFFDx"},
		{"truncated three-byte sequence", "\xe2\x82x", "â\u0082x", "\uFFFDx"},
		{"two lone bytes", "\xe9\xe9", "éé", "\uFFFD\uFFFD"},
		{"overlong is not a prefix", "\xe0\x80x", "à\u0080x", "\uFFFD\uFFFDx"},
		{"encoded surrogate is one sequence", "\xed\xa0\x80", "í\u00a0\u0080", "\uFFFD"},
		{"truncated four-byte at the end", "a\xf0\x9f\x98", "að\u009f\u0098", "a\uFFFD"},
		{"above U+10FFFF", "\xf4\x90\x80\x80", "ô\u0090\u0080\u0080", "\uFFFD\uFFFD\uFFFD\uFFFD"},
		{"continuation alone", "\x80a", "\u0080a", "\uFFFDa"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Latin1([]byte(tc.data)); got != tc.latin1 {
				t.Errorf("Latin1 = %+q, want %+q", got, tc.latin1)
			}
			if got := UTF8([]byte(tc.data)); got != tc.utf8Want {
				t.Errorf("UTF8 = %+q, want %+q", got, tc.utf8Want)
			}
		})
	}
}

// Reading a value continued over many lines takes time linear in them (#284).
func TestManyContinuedLines(t *testing.T) {
	const n = 1 << 20
	m := Map("a=" + strings.Repeat("x\\\n", n) + "y\nb=\\\\\\\n  c\\\n")
	if len(m["a"]) != n+1 || m["b"] != `\c` {
		t.Errorf("a has %d characters, b is %q", len(m["a"]), m["b"])
	}
}
