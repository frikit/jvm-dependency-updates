package edn

import (
	"errors"
	"strings"
	"testing"
)

func TestReadEdgeCases(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`"\b\f\\\"\u00e9\7\77\377"`, "\"\\b\\f\\\\\\\"é\\a?ÿ\""},
		{`\tab \return \backspace \formfeed \o7 \ä`, "\\\t \\\r \\\b \\\f \\\a \\ä"},
		{"\\\n", "\\\n"},
		{`#"a\"b" #"line\` + "\n" + `next"`, `#"a\"b" #"line\` + "\n" + `next"`},
		{`#:a{:b 1 b 2 :c/d 3 / 4 ::e 5 "s" 6}`, `{:a/b 1 a/b 2 :c/d 3 a// 4 ::e 5 "s" 6}`},
		{`#:a {:b 1}`, `{:a/b 1}`},
		{`#?@(:clj [1])`, `#?@ (:clj [1])`},
		{`#tag x`, `#tag x`},
		{"a\fb\vc", "a b c"},
		{`[] () {} #{}`, `[] () {} #{}`},
		{"\"\u65e5\u672c\" 日本", "\"日本\" 日本"},
		{"x #! a comment\ny", "x y"},
		// Clojure rejects 08 as an octal literal; this reader is lenient and
		// reads it as a decimal, which no build file depends on.
		{"08 -0.5e-3M", "08 -0.5e-3M"},
	} {
		vs, err := ReadAll([]byte(tc.in))
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		var got []string
		for _, v := range vs {
			got = append(got, v.String())
		}
		if g := strings.Join(got, " "); g != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.in, g, tc.want)
		}
	}
}

func TestReadEdgeErrors(t *testing.T) {
	for _, tc := range []struct {
		in   string
		line int
		msg  string
	}{
		{"#", 1, "unexpected end of input after #"},
		{"##Foo", 1, `invalid symbolic value "##Foo"`},
		{"#1 x", 1, "unsupported dispatch #1"},
		{"#:a [1]", 1, "namespaced map must be followed by a map"},
		{"#:a", 1, "namespaced map must be followed by a map"},
		{"#:a {:b}", 1, "odd number"},
		{"#?[1]", 1, "reader conditional must be a list"},
		{"#?", 1, "missing reader conditional"},
		{"#(", 1, "unterminated list"},
		{"#tag", 1, "missing value for tag #tag"},
		{"#_", 1, "missing form after #_"},
		{"^:m", 1, "missing a form after metadata"},
		{"^", 1, "missing metadata"},
		{"^[1", 1, "unterminated vector"},
		{`\`, 1, "unterminated character"},
		{`\o400`, 1, `invalid character \o400`},
		{`\uZZZZ`, 1, `invalid character \uZZZZ`},
		{`"\`, 1, "unterminated string"},
		{"\"a\n\\u12\"", 2, "invalid unicode escape"},
		{`"\u12"`, 1, "invalid unicode escape"},
		{`"\uZZZZ"`, 1, "invalid unicode escape"},
		{`"\400"`, 1, "octal escape out of range"},
		{"\"\n\n\\q\"", 3, "invalid escape"},
		{`:::a`, 1, "invalid keyword"},
		{`::`, 1, "invalid keyword"},
		{`:a/`, 1, "invalid keyword"},
		{`/a`, 1, "invalid symbol"},
		{"a\xff", 1, "invalid UTF-8"},
		{"+1x", 1, "invalid number"},
		{"[\n(\n{\n", 3, "unterminated map"},
		{"\n\n)", 3, "unexpected ')'"},
	} {
		_, err := ReadAll([]byte(tc.in))
		var e *Error
		if !errors.As(err, &e) || e.Line != tc.line || !strings.Contains(e.Msg, tc.msg) {
			t.Errorf("%q: %v, want line %d %q", tc.in, err, tc.line, tc.msg)
		}
	}
	if err := (&Error{4, "x"}); err.Error() != "line 4: x" {
		t.Errorf("Error() = %q", err.Error())
	}
}

func TestDepthLimit(t *testing.T) {
	ok := strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth)
	if _, err := ReadOne([]byte(ok)); err != nil {
		t.Errorf("%d levels: %v", maxDepth, err)
	}
	deep := "[" + ok + "]"
	if _, err := ReadOne([]byte(deep)); err == nil || !strings.Contains(err.Error(), "nesting deeper") {
		t.Errorf("%d levels: %v", maxDepth+1, err)
	}
	quotes := strings.Repeat("'", maxDepth+5) + "x"
	if _, err := ReadOne([]byte(quotes)); err == nil || !strings.Contains(err.Error(), "nesting deeper") {
		t.Errorf("nested quotes: %v", err)
	}
}

// A UTF-8 byte order mark is not EDN whitespace; Clojure's reader does not
// skip it either, so a deps.edn saved with one is reported, not misread.
func TestByteOrderMark(t *testing.T) {
	vs, err := ReadAll([]byte("\xef\xbb\xbf{:a 1}"))
	if err != nil || len(vs) != 2 || vs[0].Kind != Symbol || vs[0].Str != "\ufeff" {
		t.Fatalf("got %v, %v", vs, err)
	}
	if _, err := ReadOne([]byte("\xef\xbb\xbf{:a 1}")); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("ReadOne: %v", err)
	}
}

func TestKindString(t *testing.T) {
	if Regex.String() != "regex" || Kind(99).String() != "Kind(99)" {
		t.Error(Regex.String(), Kind(99).String())
	}
}
