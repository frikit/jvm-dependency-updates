package yamlite

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// dump renders a node compactly with line numbers: {k@1=v@1} [a@2] "q"@3.
func dump(n *Node) string {
	switch n.Kind {
	case Map:
		var parts []string
		for _, e := range n.Entries {
			parts = append(parts, fmt.Sprintf("%s@%d=%s", e.Key, e.Line, dump(e.Value)))
		}
		return fmt.Sprintf("{%s}@%d", strings.Join(parts, " "), n.Line)
	case List:
		var parts []string
		for _, i := range n.Items {
			parts = append(parts, dump(i))
		}
		return fmt.Sprintf("[%s]@%d", strings.Join(parts, " "), n.Line)
	}
	if n.Quoted {
		return fmt.Sprintf("%q@%d", n.Value, n.Line)
	}
	return fmt.Sprintf("%s@%d", n.Value, n.Line)
}

func TestParse(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", "@1"},
		{"comment only", "# nothing\n", "@1"},
		{"scalar map", "a: 1\nb: two words\n", "{a@1=1@1 b@2=two words@2}"},
		{"document start", "---\na: 1\n", "{a@2=1@2}"},
		{"document end", "a: 1\n...\n", "{a@1=1@1}"},
		{"nested map", "a:\n  b:\n    c: d\n  e: f\n", "{a@1={b@2={c@3=d@3}@3 e@4=f@4}@2}"},
		{"list", "- a\n- b\n", "[a@1 b@2]"},
		{"indentless list", "deps:\n- a\n- b\nnext: x\n", "{deps@1=[a@2 b@3]@2 next@4=x@4}"},
		{"indented list", "deps:\n  - a\n  - b\n", "{deps@1=[a@2 b@3]@2}"},
		{"null value", "a:\nb: 1\n", "{a@1=@1 b@2=1@2}"},
		{"list of maps", "r:\n  - id: x\n    url: https://x.invalid/m2\n  - url: y\n", "{r@1=[{id@2=x@2 url@3=https://x.invalid/m2@3}@2 {url@4=y@4}@4]@2}"},
		{"coordinate keys", "d:\n  - g:a:1.0\n  - g:a:2.0: exported\n  - g:a:3.0:\n      scope: compile-only\n  - bom: g:bom:1\n",
			"{d@1=[g:a:1.0@2 {g:a:2.0@3=exported@3}@3 {g:a:3.0@4={scope@5=compile-only@5}@5}@4 {bom@6=g:bom:1@6}@6]@2}"},
		{"scala coordinates", "- org::name:1.0\n- org:::name:1.0\n", "[org::name:1.0@1 org:::name:1.0@2]"},
		{"dollar and at keys", "$version: 1.0\ndependencies@jvm:\n  - x\n", "{$version@1=1.0@1 dependencies@jvm@2=[x@3]@3}"},
		{"comments", "a: b # note\n# full line\nc: d#not-a-comment\nurl: x #(1)!\n", "{a@1=b@1 c@3=d#not-a-comment@3 url@4=x@4}"},
		{"quoted", "a: \"x # y\"\nb: 'it''s'\nc: \"tab\\tq\\\"\\u00e9\"\n", "{a@1=\"x # y\"@1 b@2=\"it's\"@2 c@3=\"tab\\tq\\\"é\"@3}"},
		{"quoted key", "\"a b\": 1\n'c': 2\n", "{a b@1=1@1 c@2=2@2}"},
		{"plain with quote inside", "a: it's\n", "{a@1=it's@1}"},
		{"flow list", "a: [x, \"y z\", g:a:1]\nb: []\n", "{a@1=[x@1 \"y z\"@1 g:a:1@1]@1 b@2=[]@2}"},
		{"flow map", "a: {name: js, version: 1.2}\nb: {}\n", "{a@1={name@1=js@1 version@1=1.2@1}@1 b@2={}@2}"},
		// A "key: value" item of a flow list is a map of one entry.
		{"map in flow list", "a: [x: 1, y, \"q\":z, 'r': [1], s: {t: u}, n: , m:, o:p]\n",
			"{a@1=[{x@1=1@1}@1 y@1 {q@1=z@1}@1 {r@1=[1@1]@1}@1 {s@1={t@1=u@1}@1}@1 {n@1=@1}@1 {m@1=@1}@1 o:p@1]@1}"},
		{"map in multi-line flow list", "a: [x: 1,\n  y : 2]\n", "{a@1=[{x@1=1@1}@1 {y@1=2@1}@1]@1}"},
		{"map at the end of a flow list", "- [x: ]\n", "[[{x@1=@1}@1]@1]"},
		{"quoted value right after a quoted key", "a: [\"k\":\"x # y\", 'l':'z # w'] # c\n", "{a@1=[{k@1=\"x # y\"@1}@1 {l@1=\"z # w\"@1}@1]@1}"},
		{"dashes in flow scalars", "a: [-1, -x, a-b]\n", "{a@1=[-1@1 -x@1 a-b@1]@1}"},
		{"multi-line flow", "a: [\n  x,\n  y\n]\nb: 1\n", "{a@1=[x@1 y@1]@1 b@5=1@5}"},
		{"folded plain", "a: one\n  two\nb: 3\n", "{a@1=one two@1 b@3=3@3}"},
		{"nested lists", "- - a\n  - b\n- c\n", "[[a@1 b@2]@1 c@3]"},
		{"crlf", "a: 1\r\nb:\r\n  - x\r\n", "{a@1=1@1 b@2=[x@3]@3}"},
		{"glob value", "modules:\n  - plugins/*\n", "{modules@1=[plugins/*@2]@2}"},
		{"odd spacing", "a:    1   \nb:\n    - x\n    -   y\n", "{a@1=1@1 b@2=[x@3 y@4]@3}"},
		{"literal block", "a: |\n  one # kept\n\n  two\nb: 1\n", "{a@1=\"one # kept\\n\\ntwo\\n\"@1 b@5=1@5}"},
		{"folded block", "a: >-\n  one\n  two\n\n  three\nb: |+\n  x\n", "{a@1=\"one two\\nthree\"@1 b@6=\"x\\n\"@6}"},
		{"block in list", "- |\n  x\n- y\n", "[\"x\\n\"@1 y@3]"},
		{"bom prefix", "\ufeffa: 1\n", "{a@1=1@1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := Parse([]byte(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			got := dump(n)
			if n.Kind != Scalar {
				got = got[:strings.LastIndexByte(got, '@')]
			}
			if got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"anchor", "a: &x 1\n", "line 1: anchors"},
		{"alias", "a: 1\nb: *x\n", "line 2: aliases"},
		{"tag", "a: !!str 1\n", "line 1: tags"},
		{"block scalar header", "a: |x\n  text\n", "line 1: bad block scalar header"},
		{"multi document", "a: 1\n---\nb: 2\n", "line 2: multiple documents"},
		{"duplicate", "a: 1\na: 2\n", "line 2: duplicate key"},
		{"bad indent", "a:\n    b: 1\n  c: 2\n", "line 3: unexpected indentation"},
		{"tab", "a:\n\tb: 1\n", "line 2: tab"},
		{"unterminated quote", "a: \"x\n", "line 1: unterminated quoted"},
		{"unterminated flow", "a: [x, y\nb: 1\n", "line 1: unterminated flow"},
		{"item in map", "a: 1\n- b\n", "line 2: list item"},
		{"inline map", "a: b: c\n", "line 1: a map key inside a scalar value"},
		{"directive", "%YAML 1.2\na: 1\n", "line 1: directives"},
		{"bad escape", "a: \"\\q\"\n", "line 1: unknown escape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.in))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAccessors(t *testing.T) {
	n, err := Parse([]byte("a: x\nb:\nc: ~\nd: ''\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := n.Get("a").Text(); !ok || v != "x" {
		t.Fatal(v, ok)
	}
	if !n.Get("b").Null() || !n.Get("c").Null() || n.Get("d").Null() || !n.Get("missing").Null() {
		t.Fatal("null handling")
	}
	if _, ok := n.Text(); ok || n.Get("a").Get("x") != nil {
		t.Fatal("kind checks")
	}
}

// Unsupported tells YAML this package does not read from text that is
// not YAML.
func TestUnsupported(t *testing.T) {
	for text, want := range map[string]bool{
		"a: &x 1\n":         true,
		"a: *x\n":           true,
		"a: !!str 1\n":      true,
		"%YAML 1.2\n---\n":  true,
		"a: 1\n---\nb: 2\n": true,
		"a: \"open\n":       false,
		"a:\n\t- b\n":       false,
		"a: [[x]: 1]\n":     true,
		"a: [? [x]]\n":      true,
		"a: [: x]\n":        false,
		"a: {: x}\n":        false,
		": x\n":             false,
		"a: [k: &v x]\n":    true,
		"a: [k: @x]\n":      false,
	} {
		_, err := Parse([]byte(text))
		var e *Error
		if !errors.As(err, &e) || e.Unsupported() != want {
			t.Errorf("%q: %v, unsupported %v", text, err, want)
		}
	}
}

func TestKeyQuoted(t *testing.T) {
	n, err := Parse([]byte("plain: 1\n'single': 2\n\"double\": 3\nflow: {7: a, \"8\": b, '9': c}\nlist:\n  - k: x\n  - 'q': y\npairs: [5: a, \"6\": b]\n"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var walk func(n *Node)
	walk = func(n *Node) {
		for _, e := range n.Entries {
			got = append(got, fmt.Sprintf("%s=%v", e.Key, e.KeyQuoted))
			walk(e.Value)
		}
		for _, it := range n.Items {
			walk(it)
		}
	}
	walk(n)
	if want := "plain=false single=true double=true flow=false 7=false 8=true 9=true list=false k=false q=true pairs=false 5=false 6=true"; strings.Join(got, " ") != want {
		t.Errorf("got %s, want %s", strings.Join(got, " "), want)
	}
}

// With DuplicateKeys every entry of a repeated key is kept, in file order;
// Parse still fails on one.
func TestDuplicateKeys(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"block map", "a: 1\nb:\n  c: 2\n  c: 3\na: 4\n", "{a@1=1@1 b@2={c@3=2@3 c@4=3@4}@3 a@5=4@5}"},
		{"quoted and plain", "a: 1\n\"a\": 2\n", "{a@1=1@1 a@2=2@2}"},
		{"flow map", "a: {x: 1, x: [2]}\n", "{a@1={x@1=1@1 x@1=[2@1]@1}@1}"},
		{"flow map in a list", "- {x: 1, x: 2}\n", "[{x@1=1@1 x@1=2@1}@1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := ParseWith([]byte(tc.in), Options{DuplicateKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := dump(n); got != tc.want+"@1" {
				t.Errorf("got %s, want %s", got, tc.want)
			}
			if _, err := Parse([]byte(tc.in)); err == nil || !strings.Contains(err.Error(), "duplicate key") {
				t.Errorf("Parse: %v", err)
			}
		})
	}
}

// With LibYAML, what libyaml refuses and SnakeYAML reads fails: a ':'
// followed by one of ,?[]{} in a flow plain scalar, a flow key whose ':'
// is on a later line, and a key whose ':' is more than 1024 bytes after
// its start (checked with Pants 2.33.2, #122). Without it they are read,
// but a key whose ':' is on a later line or more than 1024 characters
// after its start, which SnakeYAML 2.5 and snakeyaml-engine 3.2 refuse too
// (#152).
func TestLibYAML(t *testing.T) {
	long := func(n int, s string) string { return strings.Repeat(s, n) }
	for _, tc := range []struct{ name, in, want string }{
		{"empty value in a flow map", "{a:}\n", "found unexpected ':'"},
		{"empty value in a flow list", "[a:]\n", "found unexpected ':'"},
		{"before a comma", "[a:,b]\n", "found unexpected ':'"},
		{"before a flow list", "{a:[x]}\n", "found unexpected ':'"},
		{"before a question mark", "{a:?}\n", "found unexpected ':'"},
		{"before a question mark and text", "[a:?x]\n", "found unexpected ':'"},
		{"before a flow map", "[a:{b}]\n", "found unexpected ':'"},
		{"second colon", "[a::]\n", "found unexpected ':'"},
		{"after a blank", "[a :]\n", "found unexpected ':'"},
		{"after a blank, before a comma", "[a :,b]\n", "found unexpected ':'"},
		{"in a value", "x: [r, a:]\n", "found unexpected ':'"},
		{"split key in a flow list", "[a\n  : x]\n", "different lines"},
		{"split key in a flow map", "{a\n  : x}\n", "different lines"},
		{"split quoted key", "[\"a\"\n  : x]\n", "different lines"},
		// libyaml's other line breaks (review of #122).
		{"carriage return in a flow key", "{x: [r], a\r  : s}\n", "different lines"},
		{"NEL in a flow key", "{x: [r], a\u0085b: s}\n", "different lines"},
		{"LS in a flow key", "{x: [r], a\u2028  : s}\n", "different lines"},
		{"NEL in a block key", "x: [r]\na\u0085b: s\n", "expected a map key"},
		{"PS in a quoted block key", "'a\u2029b': s\n", "unexpected text after quoted scalar"},
		{"long block key", long(1025, "a") + ": x\n", "within 1024 bytes"},
		{"long block key in bytes", long(513, "é") + ": x\n", "within 1024 bytes"},
		{"blanks before the colon count", long(1020, "a") + "     : x\n", "within 1024 bytes"},
		{"long quoted block key", "\"" + long(1023, "a") + "\": x\n", "within 1024 bytes"},
		{"long key in a list item", "- " + long(1025, "a") + ": x\n", "within 1024 bytes"},
		{"long flow key", "{x: [r], " + long(1025, "a") + ": s}\n", "within 1024 bytes"},
		{"long flow list key", "[" + long(1025, "a") + ": s]\n", "within 1024 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Without the option (bleep, Amper, Mill) these are read, but
			// for a flow collection right after the ':', which never was,
			// and the simple-key limits, counted in characters.
			_, err := ParseWith([]byte(tc.in), Options{DuplicateKeys: true})
			fails := strings.Contains(tc.in, ":[") || strings.Contains(tc.in, ":{") ||
				strings.Contains(tc.want, "within") && utf8.RuneCountInString(tc.in) > 1025 ||
				strings.Contains(tc.want, "different lines") && strings.Contains(strings.TrimSuffix(tc.in, "\n"), "\n")
			if (err != nil) != fails {
				t.Errorf("without LibYAML: %v", err)
			}
			_, err = ParseWith([]byte(tc.in), Options{DuplicateKeys: true, LibYAML: true})
			var e *Error
			if !errors.As(err, &e) || !strings.Contains(e.Msg, tc.want) || e.Unsupported() {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	// A key that is not a scalar is YAML libyaml reads, but not a string
	// (#152); without the option it fails as before.
	for _, in := range []string{"[?[a]]\n", "[? {a: b}: x]\n", "{? [a]: x}\n", "{?{a: b}}\n", "{[a]: x}\n", "[[a]: x]\n",
		"? [a]\n: x\n", "? - a\n", "- ? a: b\n", "?\n  a: b\n: x\n"} {
		_, err := ParseWith([]byte(in), Options{LibYAML: true})
		var e *Error
		if !errors.As(err, &e) || !e.ComplexKey() || e.Unsupported() {
			t.Errorf("%q: got %v", in, err)
		}
		_, err = Parse([]byte(in))
		if !errors.As(err, &e) || e.ComplexKey() {
			t.Errorf("%q without LibYAML: got %v", in, err)
		}
	}
	// What libyaml reads (Pants 2.33.2 gives these values).
	for _, tc := range []struct{ name, in, want string }{
		{"colon inside a scalar", "[a:b, a::b, a:b:c, a:-, a:#c, 'x']\n", `[a:b@1 a::b@1 a:b:c@1 a:-@1 a:#c@1 "x"@1]`},
		{"url", "[http://x.example/r]\n", "[http://x.example/r@1]"},
		{"blank before a colon in a scalar", "[a :b]\n", "[a :b@1]"},
		{"scalar folded over lines", "[a\n  :b]\n", "[a :b@1]"},
		{"quote after a colon", "[a:\"x\"]\n", `[a:"x"@1]`},
		{"key with two colons", "{x: [r], a::b: s}\n", "{x@1=[r@1]@1 a::b@1=s@1}"},
		{"adjacent value after a quoted key", "{\"a\":[r]}\n", "{a@1=[r@1]@1}"},
		{"pair in a flow list", "[a: b, c:\td]\n", "[{a@1=b@1}@1 {c@1=d@1}@1]"},
		{"colon at the end of a line", "[a:\n  ]\n", "[{a@1=@1}@1]"},
		{"key and colon on one line, value on the next", "{a:\n  b}\n", "{a@1=b@1}"},
		{"block key of 1024 bytes", long(1024, "a") + ": x\n", "{" + long(1024, "a") + "@1=x@1}"},
		{"block key of 1024 bytes in é", long(512, "é") + ": x\n", "{" + long(512, "é") + "@1=x@1}"},
		{"flow key of 1024 bytes", "{" + long(1024, "a") + ": x}\n", "{" + long(1024, "a") + "@1=x@1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := ParseWith([]byte(tc.in), Options{LibYAML: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := dump(n); !strings.HasPrefix(got, tc.want) {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

// With LibYAML a carriage return, NEL, LS and PS are line breaks
// everywhere, a quoted scalar or flow collection goes on over lines at any
// indentation, and a flow node that starts with '?' is an explicit key, as
// in libyaml 0.2.5 (#136; checked with Pants 2.33.2 through @files, and
// each value with libyaml 0.2.5).
func TestLibYAMLLineBreaksAndExplicitKeys(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"NEL in a flow scalar", "[a\u0085b]\n", "[a b@1]"},
		{"carriage return in a flow scalar", "[a\rb]\n", "[a b@1]"},
		{"CRLF in a flow scalar", "[a\r\nb]\n", "[a b@1]"},
		{"LS in a flow scalar is kept", "[a \u2028 b]\n", "[a\u2028b@1]"},
		{"PS between flow items", "[a,\u2029b\u2029,c]\n", "[a@1 b@1 c@1]"},
		{"blank line in a flow scalar", "[a\n\nb, c\n \n\nd]\n", "[a\nb@1 c\n\nd@1]"},
		{"blank LS line in a flow scalar", "[a\u2028\u2028b]\n", "[a\u2028\u2028b@1]"},
		{"NEL between block keys", "a: x\u0085b: y\n", "{a@1=x@1 b@1=y@1}"},
		{"carriage return between block keys", "a: x\rb:\r  - y\r", "{a@1=x@1 b@1=[y@1]@1}"},
		{"NEL in a plain scalar", "a: x\u0085  y\n", "{a@1=x y@1}"},
		{"LS in a plain scalar", "a: x\u2028  y\n", "{a@1=x\u2028y@1}"},
		{"blank line in a plain scalar", "a: x\n\n  y\n", "{a@1=x\ny@1}"},
		{"NEL ends a comment", "a: x # c\u0085b: y\n", "{a@1=x@1 b@1=y@1}"},
		{"NEL in a double-quoted scalar", "a: \"x\u0085y\"\n", `{a@1="x y"@1}`},
		{"PS in a single-quoted scalar", "- 'x\u2029  y'\n", `["x\u2029y"@1]`},
		{"quoted scalar over lines", "a: \"x\n  # y\n\n  z \" # c\nb: 'it''s\n  q'\n", `{a@1="x # y\nz "@1 b@5="it's q"@5}`},
		{"quoted scalar over lines at any indentation", "\"x\ny\"\n", `"x y"@1`},
		{"escaped line break", "a: \"x \\\n   y\\\n\n  z\"\n", `{a@1="x y\nz"@1}`},
		{"NEL in a literal scalar", "a: |\n  x\u0085  y\n", `{a@1="x\ny\n"@1}`},
		{"LS in a literal scalar", "a: |\n  x\u2028  y\u2028", `{a@1="x\u2028y\u2028"@1}`},
		{"LS in a folded scalar", "a: >\n  x\u2028  y\n", `{a@1="x\u2028y\n"@1}`},
		{"blank LS line in a folded scalar", "- >-\n  x\n\u2028  y\n", `["x\u2028y"@1]`},
		{"blank PS line in a literal scalar", "- |-\n  x\n\u2029  y\n", `["x\n\u2029y"@1]`},
		{"blank lines before a folded scalar", "- >-\n\n  x\n  y\n", `["\nx y"@1]`},
		{"more indented after a blank line", "- >-\n  x\n\n    y\n  z\n", `["x\n\n  y\nz"@1]`},
		{"quote after an explicit key's '?'", "{r: [s], ?\"a # b\": x}\n", `{r@1=[s@1]@1 a # b@1=x@1}@1`},
		{"flow collection below its key", "a:\n  - [x,\ny]\n", "{a@1=[[x@2 y@2]@2]@2}"},
		{"quoted scalars over lines in a flow list", "[\"x\\\n\n y\", \"p\n # q r\" # c\n, 's\n\n\n  t', \"u\\ \n v\"]\n", `["x\ny"@1 "p # q r"@1 "s\n\nt"@1 "u  v"@1]`},
		{"explicit flow key", "{?a: x, ? b\n  : y, ?'c', ?}\n", `{a@1=x@1 b@1=y@1 c@1=@1 @1=@1}`},
		{"explicit key in a flow list", "[?a: x, ? b, ?\"c\" : y]\n", `[{a@1=x@1}@1 {b@1=@1}@1 {c@1=y@1}@1]`},
		{"empty explicit keys", "[{?: x}, [?, ], [?: ]]\n", "[{@1=x@1}@1 [{@1=@1}@1]@1 [{@1=@1}@1]@1]"},
		{"long explicit key", "{? " + strings.Repeat("a", 1100) + " : x}\n", "{" + strings.Repeat("a", 1100) + "@1=x@1}"},
		{"question mark inside a key", "{? a ? b, ?-a: x}\n", "{a ? b@1=@1 -a@1=x@1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := ParseWith([]byte(tc.in), Options{LibYAML: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := dump(n); got != tc.want && got != tc.want+"@1" {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, in, want string }{
		{"question mark as a value", "{a: ?b}\n", "unexpected '?'"},
		{"question mark after an explicit key", "{? ?a: x}\n", "unexpected '?'"},
		{"empty explicit key before an item", "[?, a]\n", "expected ',' or ']'"},
		{"empty explicit key before a value", "[?: x]\n", "expected ',' or ']'"},
		{"lone explicit key", "[?]\n", "unterminated flow collection"},
		{"quoted scalar over lines never closed", "a: \"x\n  y\n", "unterminated quoted scalar"},
		{"text after a quoted scalar over lines", "a: \"x\n  y\" z\n", "unexpected text after quoted scalar"},
		{"flow key over lines", "{\"a\n b\": x}\n", "different lines"},
		{"quoted scalar in a flow list never closed", "[\"x\n  y\n", "unterminated flow collection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseWith([]byte(tc.in), Options{LibYAML: true})
			var e *Error
			if !errors.As(err, &e) || !strings.Contains(e.Msg, tc.want) || e.Unsupported() {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	// Without LibYAML only a line feed is a line break.
	if n, err := Parse([]byte("[a\u0085b]\n")); err != nil || dump(n) != "[a\u0085b@1]@1" {
		t.Errorf("without LibYAML: %v, %v", n, err)
	}
}

// modeCase is a document read with and without LibYAML: lib or plain,
// when set, is what it reads as in that mode, else want. "error: " starts
// a part of the error's message.
type modeCase struct{ name, in, want, lib, plain string }

// libyaml 0.2.5 (lib, LibYAML) and snakeyaml-engine 3.2 (plain, Parse;
// Mill's and bleep's parser) read these as want says, but where lib or
// plain say otherwise (#152; each value checked with both, and with Pants
// 2.33.2 for LibYAML). SnakeYAML 2.5 reads them as snakeyaml-engine does,
// but for "a: x\n%b\n" and "a: {?#c\n  b: x}\n", which it reads, a key
// that is not a scalar, which it reads too, and a block scalar at the end
// of the input without a line break, which it ends without one.
// A want that starts with "error: " is the error's message.
func TestCommentsExplicitKeysAndBlockScalars(t *testing.T) {
	testModes(t, []modeCase{
		// A '#' right after a token that is not a plain scalar.
		{name: "comment after a comma", in: "a: [x,#c\n  y]\n", want: "{a@1=[x@1 y@1]@1}"},
		{name: "comment after a bracket", in: "a: [x]#c\n", want: "{a@1=[x@1]@1}"},
		{name: "comment after a quoted scalar", in: "\"q\"#c\n", want: `"q"@1`},
		{name: "comment after a quoted value", in: "a: 'q'#c\nb: [\"r\"#c\n  ]\n", want: `{a@1="q"@1 b@2=["r"@2]@2}`},
		{name: "comment after a quoted scalar over lines", in: "a: \"x\n  y\"#c\n", want: `{a@1="x y"@1}`},
		{name: "comment after an explicit key's '?'", in: "a: {?#c\n  b: x}\n", lib: "{a@1={b@1=x@1}@1}"},
		{name: "comment after a block scalar header", in: "a: |#c\n  x\n", lib: `{a@1="x\n"@1}`, plain: "error: bad block scalar header"},
		{name: "'#' in a plain scalar", in: "a: [x#y, 'z'#c\n  ]\n", want: `{a@1=[x#y@1 "z"@1]@1}`},
		// A comment ends a plain scalar.
		{name: "comment line in a plain scalar", in: "a: x\n  # c\n  y\n", want: "error: text after a comment"},
		{name: "comment after a plain scalar", in: "- x # c\n  y\n", want: "error: text after a comment"},
		{name: "comment after a flow scalar", in: "[https://a.example/m2 # c\nhttps://b.example/m2]\n", want: "error: expected ',' or ']'"},
		{name: "comment line in a flow scalar", in: "[x\n # c\n y]\n", want: "error: expected ',' or ']'"},
		{name: "comment after a flow item", in: "[x # c\n , y]\n", want: "[x@1 y@1]"},
		{name: "':' after a scalar over lines", in: "-}\n\n|: \nb\n", want: "error: a ':' after a scalar over lines"},
		{name: "':' in a scalar over lines", in: "x\n\n|:b\n", want: "x\n|:b@1"},
		// Review of #152.
		{name: "comment less indented than a block scalar", in: "a: |\n    x\n  # c\nb: [y]\n", want: "{a@1=\"x\\n\"@1 b@4=[y@4]@4}"},
		{name: "text less indented than a block scalar", in: "a: |\n    x\n  y\n", want: "error: block scalar line is less indented"},
		{name: "a list item after a tab on a key's line", in: "a: -\tx\n", want: "error: a list item cannot start"},
		{name: "an explicit key after a tab on a key's line", in: "a: ?\tx\n", want: "error: an explicit key where a value was expected"},
		{name: "tab before a flow line", in: "[-Dname=one\n  \ttwo]\n", lib: "[-Dname=one two@1]", plain: "error: expected ',' or ']'"},
		{name: "comment after a quoted scalar on the document start", in: "--- \"a # b\"#c\n", want: "\"a # b\"@1"},
		{name: "'%' on the document start", in: "--- %x\n", want: "error: a plain scalar cannot start with '%'"},
		{name: "tab after the document start", in: "---\t[a]\n", want: "[a@1]"},
		{name: "comment after a block scalar header on the document start", in: "--- |#c\n x\n", lib: "\"x\\n\"@1", plain: "error: bad block scalar header"},
		// The simple-key limits, in characters without LibYAML.
		{name: "key and ':' on different lines", in: "k: [a, b\nk: a b\n]\n", want: "error: a key and its ':' on different lines"},
		{name: "long key in characters", in: strings.Repeat("é", 1024) + ": x\n", lib: "error: within 1024 bytes", plain: "{" + strings.Repeat("é", 1024) + "@1=x@1}"},
		{name: "too long key in characters", in: "[" + strings.Repeat("é", 1025) + ": x]\n", lib: "error: within 1024 bytes", plain: "error: within 1024 characters"},
		// Quotes in a flow collection, and quoted scalars over lines.
		{name: "quote after text in a flow map", in: "a: {b  \"- \n}\n", want: `{a@1={b  "-@1=@1}@1}`},
		{name: "comment line in a quoted flow scalar", in: "a: [\"x\n # c\n y\"]\n", want: `{a@1=["x # c y"@1]@1}`},
		{name: "quoted scalar over lines", in: "a: \"x\n  # y\n\n  z\"\nb: - \n", want: "error: a list item cannot start"},
		{name: "quoted value over lines", in: "a: 'x\n\n  y'\n- \"p\\\n  q\"\n", want: "error: list item where a map key"},
		{name: "quoted item over lines", in: "- \"p\\\n  q\"\n- 'r\ns'\n", want: `["pq"@1 "r s"@3]`},
		{name: "'%' in a quoted scalar over lines", in: "[\"https://repo.example/\\\n%20m2\"]\n", want: `["https://repo.example/%20m2"@1]`},
		{name: "'%' in a plain scalar over lines", in: "[a\n%b]\n", want: "[a %b@1]"},
		{name: "'%' where a flow node starts", in: "[a,\n%b]\n", want: "error: unexpected '%'"},
		{name: "'%' where a block node starts", in: "a: x\n%b\n", want: "error: directives are not supported"},
		// Explicit keys.
		{name: "explicit key", in: "? a\n: x\n? 'b'\n? c\n:\n  - y\n", want: `{a@1=x@2 b@3=@3 c@4=[y@6]@6}`},
		{name: "explicit key in a list item", in: "- ? a\n  : x\n- ? b\n", want: "[{a@1=x@2}@1 {b@3=@3}@3]"},
		{name: "explicit key over lines", in: "?\n  a\n  b\n: x\n? |\n  c\n", want: "{a b@1=x@4 c\n@5=@5}"},
		{name: "explicit key as a value", in: "a: ? b\n", want: "error: an explicit key where a value"},
		{name: "list key", in: "? - a\n: x\n", lib: "error: a map key that is not a scalar", plain: "error: complex keys are not supported"},
		{name: "list key in a flow map", in: "{?[a]: x}\n", lib: "error: a map key that is not a scalar"},
		{name: "list item on a key's line", in: "'s': - \n", want: "error: a list item cannot start"},
		// Plain scalars over lines.
		{name: "document scalar at column 0", in: "a\nb\n", want: "a b@1"},
		{name: "flow collection at column 0", in: "[a,\nb]\n", want: "[a@1 b@1]"},
		{name: "scalar below its key", in: "a:\n  x\n y\n", want: "{a@1=x y@2}"},
		{name: "blank line in a plain scalar", in: "a: x\n\n  y\n", want: "{a@1=x\ny@1}"},
		{name: "tab before a line of a plain scalar", in: "a: x\n  \ty\n", lib: "{a@1=x y@1}", plain: "error: tab used for indentation"},
		{name: "plain scalar that starts with an indicator", in: "a: ,x\n", want: "error: a plain scalar cannot start with ','"},
		{name: "key that starts with an indicator", in: "}a: x\n", want: "error: a plain scalar cannot start with '}'"},
		// Block scalars.
		{name: "keep chomping keeps blank lines", in: "- |+\n  a\n\n", want: `["a\n\n"@1]`},
		{name: "keep chomping of an empty scalar", in: "a: |+\n\n\nb: x\n", want: `{a@1="\n\n"@1 b@4=x@4}`},
		{name: "blanks past the indentation are text", in: "a: >\n  x\n     \n  y\n", want: `{a@1="x\n   \ny\n"@1}`},
		{name: "blank line indented deeper than the first", in: "a: |\n     \n  x\n", lib: "error: less indented", plain: "error: a block scalar's first blank lines are deeper"},
		{name: "no line break at the end of the input", in: "a: |\n  x", lib: `{a@1="x"@1}`, plain: `{a@1="x\n"@1}`},
		{name: "tab after the indentation", in: "a: |\n  \tx\n", lib: "error: tab where the block scalar's indentation", plain: `{a@1="\tx\n"@1}`},
		{name: "tab after the given indentation", in: "a: |2\n  \tx\n", want: `{a@1="\tx\n"@1}`},
	})
}

func testModes(t *testing.T, cases []modeCase) {
	t.Helper()
	for _, tc := range cases {
		for _, o := range []Options{{LibYAML: true}, {}} {
			want := tc.want
			if o.LibYAML && tc.lib != "" {
				want = tc.lib
			} else if !o.LibYAML && tc.plain != "" {
				want = tc.plain
			}
			if want == "" {
				continue
			}
			t.Run(fmt.Sprintf("%s/%v", tc.name, o.LibYAML), func(t *testing.T) {
				n, err := ParseWith([]byte(tc.in), o)
				if msg, ok := strings.CutPrefix(want, "error: "); ok {
					var e *Error
					if !errors.As(err, &e) || !strings.Contains(e.Msg, msg) || e.Unsupported() != strings.HasSuffix(msg, "not supported") {
						t.Errorf("got %v, %v, want %q", n, err, msg)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := dump(n); got != want && got != want+"@1" {
					t.Errorf("got  %s\nwant %s", got, want)
				}
			})
		}
	}
}

// Tabs, and nodes on the document start line, as libyaml 0.2.5 (and Pants
// 2.33.2) and snakeyaml-engine 3.2 read them (#166).
func TestTabs(t *testing.T) {
	testModes(t, []modeCase{
		// A line of blanks with a tab: libyaml fails on it but where a
		// plain scalar goes on over it, and there at a column of the
		// scalar's block; snakeyaml-engine skips it, but it ends a plain
		// scalar, and fails after a block scalar.
		{name: "tab line after a plain value", in: "a: 1\n\t\nb: 2\n", lib: "error: tab in the indentation of a plain scalar's line", plain: "{a@1=1@1 b@3=2@3}"},
		{name: "tab line deeper than the map", in: "a: 1\n  \t\nb: 2\n", want: "{a@1=1@1 b@3=2@3}"},
		{name: "tab line at the column of a nested map", in: "a:\n  b: 1\n  \t\n  c: 2\n", lib: "error: tab in the indentation of a plain scalar's line", plain: "{a@1={b@2=1@2 c@4=2@4}@2}"},
		{name: "tab line deeper than a nested map", in: "a:\n  b: 1\n   \t\n  c: 2\n", want: "{a@1={b@2=1@2 c@4=2@4}@2}"},
		{name: "tab line after a quoted value", in: "a: 'x'\n  \t\nb: 1\n", lib: "error: " + msgTabBlank, plain: `{a@1="x"@1 b@3=1@3}`},
		{name: "tab line after a comment line", in: "a: 1\n# c\n  \t\nb: 2\n", lib: "error: " + msgTabBlank, plain: "{a@1=1@1 b@4=2@4}"},
		{name: "tab line after a comment", in: "a: 1 # c\n  \t\nb: 2\n", lib: "error: " + msgTabBlank, plain: "{a@1=1@1 b@3=2@3}"},
		{name: "comment line with a tab", in: "a: 1\n  \t# c\nb: 2\n", want: "{a@1=1@1 b@3=2@3}"},
		{name: "tab line before a key's block", in: "a:\n  \t\n  b: 1\n", lib: "error: " + msgTabBlank, plain: "{a@1={b@3=1@3}@3}"},
		{name: "tab line first", in: "\t\na: 1\n", lib: "error: " + msgTabBlank, plain: "{a@2=1@2}@2"},
		{name: "only a tab line", in: "  \t\n", lib: "error: " + msgTabBlank, plain: "@1"},
		{name: "tab line in a document scalar", in: "a\n  \t\nb\n", lib: "a\nb@1", plain: "error: text after a tab that ends a scalar"},
		{name: "tab line in a plain value", in: "a: x\n  \t\n  y\n", lib: "{a@1=x\ny@1}", plain: "error: text after a tab that ends a scalar"},
		{name: "tab line after a block scalar", in: "- |\n  x\n\t\n- y\n", lib: "error: tab where the block scalar's indentation", plain: "error: tab in the indentation of a line after a block scalar"},
		{name: "tab line after a block scalar and a comment", in: "a: |\n  x\n# c\n  \t\nb: 1\n", lib: "error: " + msgTabBlank, plain: "error: tab in the indentation of a line after a block scalar"},
		{name: "tab line in a block scalar", in: "a: |\n  x\n  \t\n  y\n", want: `{a@1="x\n\t\ny\n"@1}`},
		{name: "tab line in a flow list", in: "a: [x,\n\t\n  y]\n", want: "{a@1=[x@1 y@1]@1}"},
		{name: "quoted line that looks like a comment", in: "a: 'x\n\t#y'\n", want: `{a@1="x #y"@1}`},
		// A tab after a block indicator: libyaml fails; snakeyaml-engine
		// takes it as a blank, but not before a block collection.
		{name: "tab after a list item's dash", in: "-\tx\n", lib: "error: tab after a block indicator", plain: "[x@1]"},
		{name: "tab after a nested list item's dash", in: "- -\tx\n", lib: "error: tab after a block indicator", plain: "[[x@1]@1]"},
		{name: "tab after the blank after a dash", in: "a:\n  - \tb\n", lib: "error: tab after a block indicator", plain: "{a@1=[b@2]@2}"},
		{name: "tab after a list item's dash in a map", in: "a:\n  -\tb\n  -\t'c'\n", lib: "error: tab after a block indicator", plain: `{a@1=[b@2 "c"@3]@2}`},
		{name: "tab after an explicit key's '?'", in: "? \tx\n: y\n", lib: "error: tab after a block indicator", plain: "{x@1=y@2}"},
		{name: "tab after an explicit value's ':'", in: "? a\n:\tx\n", lib: "error: tab after a block indicator", plain: "{a@1=x@2}"},
		{name: "list after a tab after a dash", in: "-\t- x\n", lib: "error: tab after a block indicator", plain: "error: a block collection after a tab"},
		{name: "map after a tab after a dash", in: "-\ta: x\n", lib: "error: tab after a block indicator", plain: "error: a block collection after a tab"},
		// Blanks after the tab are blanks too, where snakeyaml-engine
		// fails on them after the spaces that indent a value ("tab and a
		// space before a value" below).
		{name: "tab and a space after a dash", in: "-\t x\n- \t x\n- \t \tx\n", lib: "error: tab after a block indicator", plain: "[x@1 x@2 x@3]"},
		{name: "tab and a space after an explicit key and value", in: "?\t x\n:\t y\n? a\n: \t b\n", lib: "error: tab after a block indicator", plain: "{x@1=y@2 a@3=b@4}"},
		{name: "tab and a space after a nested dash", in: "- -\t x\n", lib: "error: tab after a block indicator", plain: "[[x@1]@1]"},
		{name: "tab and a comment after a dash", in: "- \t#c\n- x\n", lib: "error: tab after a block indicator", plain: "[@1 x@2]"},
		{name: "tab after a block scalar header", in: "? |-\t\n  k\n: v\n", want: "{k@1=v@3}"},
		// A tab after the spaces that indent the first node of a block.
		{name: "tab before a value below its key", in: "a:\n  \tx\n", lib: "error: tab used for indentation", plain: "{a@1=x@2}"},
		{name: "tab before a value at its key's column", in: "  b:\n  \ty\n", lib: "error: tab used for indentation", plain: "{b@1=y@2}"},
		{name: "tab before a flow value below its key", in: "a:\n  \t[x,\n  y]\n", lib: "error: tab used for indentation", plain: "{a@1=[x@2 y@2]@2}"},
		{name: "tab before a list below its key", in: "a:\n  \t- x\n", want: "error: tab used for indentation"},
		{name: "tab and a space before a value", in: "a:\n  \t x\n", want: "error: tab used for indentation"},
		{name: "tab before a line of a value", in: "a:\n  \tx\n  \ty\n", lib: "error: tab used for indentation", plain: "error: tab used for indentation"},
		// A tab between a quoted key and its ':', and after it.
		{name: "tab after a quoted key", in: "\"a\"\t: x\n'b' :\ty\n", want: "{a@1=x@1 b@2=y@2}"},
		// A tab before a line of a plain scalar in a flow collection.
		{name: "tab before a flow line at the map's column", in: "k: [a\n\tb]\n", lib: "error: tab in the indentation of a plain scalar's line", plain: "error: expected ',' or ']'"},
		{name: "tab before a flow line deeper than the map", in: "k: [a\n \tb]\n", lib: "{k@1=[a b@1]@1}", plain: "error: expected ',' or ']'"},
		{name: "tab before a flow line in a list item", in: "- [a\n\tb]\n", lib: "error: tab in the indentation of a plain scalar's line", plain: "error: expected ',' or ']'"},
		{name: "tab line after a flow scalar", in: "k: [a\n\t\n]\n", lib: "error: tab in the indentation of a plain scalar's line", plain: "{k@1=[a@1]@1}"},
		{name: "tab before a flow line after a comma", in: "k: [a,\n\tb]\n", want: "{k@1=[a@1 b@1]@1}"},
		{name: "tab before a flow line after a ':'", in: "k: [a:\n\tb]\n", want: "{k@1=[{a@1=b@1}@1]@1}"},
		// No block collection starts on the "---" line, but a scalar or a
		// flow collection may.
		{name: "list on the document start line", in: "--- - x\n", want: "error: a block collection cannot start on the document start line"},
		{name: "list after a tab on the document start line", in: "---\t- x\n", want: "error: a block collection cannot start on the document start line"},
		{name: "map on the document start line", in: "--- a: b\n", want: "error: a block collection cannot start on the document start line"},
		{name: "quoted key on the document start line", in: "--- 'a' :\tb\n", want: "error: a block collection cannot start on the document start line"},
		{name: "explicit key on the document start line", in: "--- ? a\n", want: "error: a block collection cannot start on the document start line"},
		{name: "scalars on the document start line", in: "--- a:b\n", want: "a:b@1"},
		{name: "dash scalar on the document start line", in: "--- -x\n", want: "-x@1"},
		{name: "list after the document start line", in: "--- # c\n- x\n", want: "[x@2]@2"},
		// The simple-key limit counts bytes with LibYAML, as Pants does.
		{name: "key of 1024 bytes", in: "[" + strings.Repeat("é", 512) + ": x]\n", want: "[{" + strings.Repeat("é", 512) + "@1=x@1}@1]"},
		{name: "key of 1026 bytes", in: "[" + strings.Repeat("é", 513) + ": x]\n", lib: "error: within 1024 bytes", plain: "[{" + strings.Repeat("é", 513) + "@1=x@1}@1]"},
	})
}

// Document markers, a ':' that ends the first line of a scalar over lines,
// a '?' or '-' in a flow collection, block scalars at the column of their
// key, the value snakeyaml-engine takes after an explicit key, and a flow
// collection as a block key, as libyaml 0.2.5 (and Pants 2.33.2) and
// snakeyaml-engine 3.2 read them (#180).
func TestDocumentMarkersAndExplicitValues(t *testing.T) {
	testModes(t, []modeCase{
		// "..." at column 0 ends the document, also inside a quoted scalar
		// or a flow collection; no document ends before it starts.
		{name: "document end first", in: "...\na: b\n", want: "error: a document end marker before the document"},
		{name: "document end after a comment", in: "# c\n...\n", want: "error: a document end marker before the document"},
		{name: "text on the document end line", in: "... x\n", want: "error: content after document end"},
		{name: "text on the document end line after a scalar", in: "a\n... x\n", want: "error: content after document end"},
		{name: "text after a tab on the document end line", in: "a\n...\tx\n", want: "error: content after document end"},
		{name: "document end in a quoted scalar", in: "a: \"b\n... x\"\n", want: "error: content after document end"},
		{name: "document end in a flow collection", in: "[a,\n... x]\n", want: "error: content after document end"},
		{name: "dots in a quoted scalar", in: "a: \"b\n...x\"\n", want: `{a@1="b ...x"@1}`},
		{name: "document end before a comment-like line in a quoted scalar", in: "a: \"b\n... # c\"\n", want: "error: a document end marker inside a quoted scalar"},
		{name: "document end before a comment line in a quoted scalar", in: "a: \"b\n...\n# c\"\n", want: "error: a document end marker inside a quoted scalar"},
		{name: "document end in a quoted list item", in: "- 'b\n...\n#'\n", want: "error: a document end marker inside a quoted scalar"},
		{name: "document end in a quoted scalar in a flow list", in: "[\"b\n... # c\"]\n", want: "error: a document end marker inside a quoted scalar"},
		{name: "document end in a quoted explicit key", in: "? \"a\n... # b\" c\n", want: "error: a document end marker inside a quoted scalar"},
		{name: "dots on the document start line", in: "--- ...\n", want: "...@1"},
		{name: "two document ends", in: "a\n...\n...\n", want: "a@1"},
		// snakeyaml-engine ends a plain scalar at a line that starts with
		// "---"; libyaml only at a document start marker.
		{name: "dashes after a scalar", in: "a\n---x\n", lib: "a ---x@1", plain: `error: a line that starts with "---" after a scalar`},
		{name: "dashes after a blank line", in: "a\n\n---x\n", lib: "a\n---x@1", plain: `error: a line that starts with "---"`},
		{name: "dashes after a flow scalar", in: "[a\n---x]\n", lib: "[a ---x@1]", plain: `error: a line that starts with "---"`},
		{name: "dashes after a comma", in: "[a,\n---x]\n", want: "[a@1 ---x@1]"},
		// A ':' that ends the first line of a scalar over lines.
		{name: "colon before a blank line", in: "a: b:\n\n  c\n", want: "error: a map key inside a scalar value"},
		{name: "colon after a question mark", in: "x: ?:\n\n  '|-\n", want: "error: a map key inside a scalar value"},
		{name: "blank line in a value", in: "a: b\n\n  c\n", want: "{a@1=b\nc@1}"},
		// snakeyaml-engine starts no plain scalar with '?' or '-' before
		// ',' or ']', and reads a '?' before a blank as an explicit key.
		{name: "lone question mark", in: "[?]\n", plain: "error: a plain scalar cannot start with '?' before ']'"},
		{name: "question mark before a comma", in: "[?, a]\n", plain: "error: a plain scalar cannot start with '?' before ','"},
		{name: "question mark in a flow map", in: "{?}\n", lib: "{@1=@1}", plain: "{?@1=@1}"},
		{name: "lone dash", in: "[-]\n", lib: "[-@1]", plain: "error: a plain scalar cannot start with '-' before ']'"},
		{name: "dash value", in: "[a: -]\n", lib: "[{a@1=-@1}@1]", plain: "error: a plain scalar cannot start with '-'"},
		{name: "question mark scalar", in: "[?x]\n", lib: "[{x@1=@1}@1]", plain: "[?x@1]"},
		{name: "explicit key in a flow list", in: "[? x]\n", want: "[{x@1=@1}@1]"},
		{name: "empty explicit key in a flow list", in: "[? , a]\n", lib: "error: expected ',' or ']'", plain: "[{@1=@1}@1 a@1]"},
		{name: "empty explicit key in a flow map", in: "{? : x}\n", want: "{@1=x@1}"},
		{name: "explicit key with a list in a flow list", in: "[? [x]]\n", lib: "error: a map key that is not a scalar", plain: "error: complex keys are not supported"},
		// A block scalar at the column of its key or '-'.
		{name: "block scalar at its key's column", in: "a:\n>\n  x\n", want: `{a@1="x\n"@2}`},
		{name: "block scalar at its dash's column", in: "-\n|\n  x\n- y\n", want: `["x\n"@2 y@4]`},
		{name: "block scalar in a list at its key's column", in: "a:\n- \n|\n x\n", want: `{a@1=["x\n"@3]@2}`},
		{name: "block scalar at an explicit value's column", in: "? a\n:\n|\n x\n", want: `{a@1="x\n"@3}`},
		{name: "block scalar at its key's column with no text", in: "a:\n|\nb: 1\n", want: `{a@1=""@2 b@3=1@3}`},
		{name: "text at a block scalar's column", in: "a:\n|\nx\n", want: "error: expected a map key"},
		{name: "block scalar left of its key", in: "a:\n  b:\n |\n   x\n", want: "error: unexpected indentation"},
		// snakeyaml-engine takes a scalar after an explicit key that has
		// ended as the key's value; libyaml fails on it.
		{name: "value after a comment", in: "? a # c\n  b\n", lib: "error: text after a comment", plain: "{a@1=b@2}"},
		{name: "value after a quoted key", in: "? 'a'\n  b\n", lib: "error: unexpected indentation", plain: "{a@1=b@2}"},
		{name: "value after a tab", in: "? a\n  \tb\n", lib: "{a b@1=@1}", plain: "{a@1=b@2}"},
		{name: "value after a tab and a blank", in: "? a\n  \t b\n", lib: "{a b@1=@1}", plain: "{a@1=b@2}"},
		{name: "value after a tab line", in: "? a\n  \t\n  b\n", lib: "{a\nb@1=@1}", plain: "{a@1=b@3}"},
		{name: "value over lines after a comment line", in: "? a\n  # c\n  b\n  c\n", lib: "error: text after a comment", plain: "{a@1=b c@3}"},
		{name: "value on a quoted key's line", in: "? 'a' b\n", lib: "error: unexpected text after quoted scalar", plain: "{a@1=b@1}"},
		{name: "value after a quoted key over lines", in: "? \"a\n  b\" c # d\n", lib: "error: unexpected text after quoted scalar", plain: "{a b@1=c@2}"},
		{name: "value at the map's column after a quoted key over lines", in: "  - ? 'a\n   'b'\n", want: "error: unexpected text after quoted scalar"},
		{name: "block scalar value at the key's column", in: "? 'a'\n|\n x\n", lib: "error: expected a map key", plain: `{a@1="x\n"@2}`},
		{name: "value after a block scalar key", in: "? |\n  a\n b\n", lib: "error: less indented", plain: "{a\n@1=b@3}"},
		{name: "tab before a value after a block scalar key", in: "? |\n  x\n \tb\n", lib: "error: tab where the block scalar's indentation", plain: "error: tab in the indentation of a line after a block scalar"},
		{name: "value after a tab at the map's column", in: "- ? 'a'\n  \tb\n", lib: "error: tab used for indentation", plain: "[{a@1=b@2}@1]"},
		{name: "blank after a tab before a value after a quoted key", in: "? 'a'\n  \t b\n", want: "error: tab used for indentation"},
		{name: "map after a quoted key", in: "? 'a'\n  b: c\n", want: "error: unexpected indentation"},
		{name: "explicit value after a value", in: "? 'a'\n  b\n: c\n", lib: "error: unexpected indentation", plain: "error: expected a key before ':'"},
		{name: "flow collection on a quoted key's line", in: "? 'a' [b]\n", want: "error: unexpected text after quoted scalar"},
		// A '#' in a second quoted scalar on an explicit key's line is
		// text, and a block scalar after a quoted key over lines starts on
		// the line that closes the key, also where that looks like a
		// comment line (checked with snakeyaml-engine 3.2).
		{name: "comment sign in a quoted value", in: "? 'a' 'b #c'\n# the users'\nx: y\n", lib: "error: unexpected text after quoted scalar", plain: `{a@1="b #c"@1 x@3=y@3}`},
		{name: "comment sign in a quoted value in a list", in: "- ? 'a' 'b #c'\n  # the users'\n  x: y\n", lib: "error: unexpected text after quoted scalar", plain: `[{a@1="b #c"@1 x@3=y@3}@1]`},
		{name: "comment sign in a double-quoted value", in: "? \"a\" \"b #c\"\n# say \"\nx: y\n", lib: "error: unexpected text after quoted scalar", plain: `{a@1="b #c"@1 x@3=y@3}`},
		{name: "scalar after a quoted value", in: "? 'a' 'b #c'\n  d'\n", lib: "error: unexpected text after quoted scalar", plain: "error: unexpected indentation"},
		{name: "comment after a quoted value", in: "? 'a' 'b #c' # d\n", lib: "error: unexpected text after quoted scalar", plain: `{a@1="b #c"@1}`},
		{name: "comment right after a quoted value", in: "? 'a' 'b'#c\n", lib: "error: unexpected text after quoted scalar", plain: `{a@1="b"@1}`},
		{name: "quoted value over lines with a comment sign", in: "? 'a' 'b #c\n  d'\n", lib: "error: unexpected text after quoted scalar", plain: `{a@1="b #c d"@1}`},
		{name: "block scalar after a key closed on a comment-like line", in: "? \"a\n  # b\" |\n  x\n", lib: "error: unexpected text after quoted scalar", plain: `{a # b@1="x\n"@2}`},
		{name: "folded scalar after a key closed on a comment-like line", in: "? 'a\n  # b' >-\n  x\n  y\n", lib: "error: unexpected text after quoted scalar", plain: `{a # b@1="x y"@2}`},
		{name: "block scalar after a key closed on a comment-like line in a list", in: "- ? \"a\n    # b\" |\n    x\n", lib: "error: unexpected text after quoted scalar", plain: `[{a # b@1="x\n"@2}@1]`},
		{name: "quoted value after a key closed on a comment-like line", in: "? \"a\n  # b\" 'c\n  d'\n", lib: "error: unexpected text after quoted scalar", plain: `{a # b@1="c d"@2}`},
		{name: "plain value over lines after a key closed on a comment-like line", in: "? \"a\n  # b\" c\n  e\n", lib: "error: unexpected text after quoted scalar", plain: "{a # b@1=c e@2}"},
		{name: "comment after a value after a key over lines", in: "? \"a\n  b\" c # d\n  e\n", lib: "error: unexpected text after quoted scalar", plain: "error: text after a comment"},
		// A flow collection where a block key starts is a key that is not a
		// scalar; elsewhere a ':' after it is not valid YAML.
		{name: "flow collection as a key in a list", in: "- [] : x\n", lib: "error: a map key that is not a scalar", plain: "error: complex keys are not supported"},
		{name: "flow collection as a nested key", in: "a:\n  [x]: y\n", lib: "error: a map key that is not a scalar", plain: "error: complex keys are not supported"},
		{name: "flow collection as a key after an explicit value", in: "? k\n: [a]: x\n", lib: "error: a map key that is not a scalar", plain: "error: complex keys are not supported"},
		{name: "flow collection as a key in a value", in: "a: [b]: c\n", want: "error: unexpected text after flow collection"},
		{name: "flow collection as a key on the document start line", in: "--- [a]: x\n", want: "error: unexpected text after flow collection"},
		// A key with an anchor, a tag or an alias is not its text.
		{name: "key with an anchor", in: "&a x: y\n", want: "error: anchors are not supported"},
		{name: "key with a tag", in: "- !t x:\n", want: "error: tags are not supported"},
		{name: "alias key", in: "*a : y\n", want: "error: aliases are not supported"},
		{name: "anchor and alias key", in: "a: 1\n&b *c : e\n", want: "error: anchors are not supported"},
		// A line that starts with one and holds no key is no map entry.
		{name: "alias where a key is expected", in: "a: 1\n*b\n", want: "error: expected a map key"},
		{name: "anchor where a key is expected", in: "a: 1\n&b c\n", want: "error: expected a map key"},
		{name: "tag where a key is expected", in: "a: 1\n!b\n", want: "error: expected a map key"},
		// snakeyaml-engine fails where the first line of a block scalar
		// that is not blank, or the end of the input, is less indented than
		// a blank line before it, but not at column 0.
		{name: "key after deeper blank lines", in: "  a: |\n     \n  b: 1\n", lib: `{a@1=""@1 b@3=1@3}`, plain: "error: a block scalar's first blank lines are deeper"},
		{name: "end of the input after deeper blank lines", in: "a: |\n   \n   \n  ", lib: `{a@1=""@1}`, plain: "error: a block scalar's first blank lines are deeper"},
		{name: "comment after deeper blank lines", in: "a: |\n    \n  # c\nb: 1\n", lib: `{a@1=""@1 b@4=1@4}`, plain: "error: a block scalar's first blank lines are deeper"},
		{name: "key at column 0 after deeper blank lines", in: "a: |\n   \nb: 1\n", want: `{a@1=""@1 b@3=1@3}`},
	})
}
