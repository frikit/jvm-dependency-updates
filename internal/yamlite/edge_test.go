package yamlite

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseEdgeCases(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"lone scalar", "hello\n", "hello@1"},
		{"lone quoted scalar", "'x'\n", "\"x\"@1"},
		{"lone flow", "[a, b]\n", "[a@1 b@1]"},
		{"document start with value", "--- [a]\n", "[a@1]"},
		{"empty item", "-\n- a\n", "[@1 a@2]"},
		{"item with nested block", "-\n  a: 1\n  b: 2\n", "[{a@2=1@2 b@3=2@3}@2]"},
		{"item map then sibling key", "- a: 1\n  b: 2\n- c\n", "[{a@1=1@1 b@2=2@2}@1 c@3]"},
		{"deeper dash folds into the scalar", "- a\n  - b\n", "[a - b@1]"},
		{"tab after colon", "a:\tb\n", "{a@1=b@1}"},
		{"colon inside value", "url: https://x.invalid:8080/m2\n", "{url@1=https://x.invalid:8080/m2@1}"},
		{"key with spaces before colon", "a  : 1\n", "{a@1=1@1}"},
		{"quoted key with colon", "\"a:b\": 1\n", "{a:b@1=1@1}"},
		{"quoted value then comment", "a: 'x' # c\n", "{a@1=\"x\"@1}"},
		{"flow map without values", "a: {x, y: , z}\n", "{a@1={x@1=@1 y@1=@1 z@1=@1}@1}"},
		{"flow nested", "a: [[x], {k: [y]}]\n", "{a@1=[[x@1]@1 {k@1=[y@1]@1}@1]@1}"},
		{"flow quoted items", "a: ['x, y', \"z]\"]\n", "{a@1=[\"x, y\"@1 \"z]\"@1]@1}"},
		{"flow trailing comma", "a: [x, y,]\n", "{a@1=[x@1 y@1]@1}"},
		{"flow closer on own line", "a: [\n  x\n]\n", "{a@1=[x@1]@1}"},
		{"escapes", "a: \"\\0\\a\\b\\v\\f\\r\\e\\ \\/\\x41\\U0001F600\\\t\"\n", "{a@1=\"\\x00\\a\\b\\v\\f\\r\\x1b /A😀\\t\"@1}"},
		{"unicode", "名前: 値\n", "{名前@1=値@1}"},
		{"explicit indent indicator", "a: |2\n    x\n  y\n", "{a@1=\"  x\\ny\\n\"@1}"},
		{"folded more indented", "a: >\n  x\n    y\n  z\n", "{a@1=\"x\\n  y\\nz\\n\"@1}"},
		{"empty block scalar", "a: |\nb: 1\n", "{a@1=\"\"@1 b@2=1@2}"},
		{"keep chomping keeps the blank lines at the end", "a: |+\n  x\n\n\nb: 1\n", "{a@1=\"x\\n\\n\\n\"@1 b@5=1@5}"},
		{"crlf block scalar", "a: |\r\n  x\r\n  y\r\n", "{a@1=\"x\\ny\\n\"@1}"},
		{"long line", "a: " + strings.Repeat("x", 100000) + "\n", "{a@1=" + strings.Repeat("x", 100000) + "@1}"},
		// A quoted empty key, and a block scalar that starts with ':', are
		// YAML (#108).
		{"quoted empty flow keys", "a: {'': x}\nb: {\"\": y}\n", "{a@1={@1=x@1}@1 b@2={@2=y@2}@2}"},
		{"colon scalars in block", "a: :x\nb:\n  - :y\n", "{a@1=:x@1 b@2=[:y@3]@3}"},
		// snakeyaml-engine reads an explicit key in a flow collection (#180).
		{"explicit key in flow list", "a: [? x : 1]\n", "{a@1=[{x@1=1@1}@1]@1}"},
		{"explicit key in flow map", "a: {? x : 1}\n", "{a@1={x@1=1@1}@1}"},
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
				t.Fatalf("got  %.200s\nwant %.200s", got, tc.want)
			}
		})
	}
}

func TestParseEdgeErrors(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"invalid utf-8", "a: \xff\n", "line 1: not valid UTF-8"},
		{"content after end", "a: 1\n...\nb: 2\n", "line 3: content after document end"},
		{"less indented after block", "  a: 1\nb: 2\n", "line 2: unexpected indentation"},
		{"tab in list", "-\n\t- a\n", "line 2: tab"},
		{"tab in mapping", "a: 1\n\tb: 2\n", "line 2: tab"},
		{"complex key", "? - a\n: b\n", "line 1: complex keys"},
		{"complex key in map", "a: 1\n? [b]\n", "line 2: complex keys"},
		{"deeper item", "- a\n - b\n- c\n  d: 1\n", "line 4: unexpected map key after a scalar"},
		{"error in item block", "- a: 1\n  a: 2\n", "line 2: duplicate key"},
		{"error in nested item", "-\n  a: &x 1\n", "line 2: anchors"},
		{"error in item value", "- *x\n", "line 1: aliases"},
		{"error in map value", "a:\n  b: !t 1\n", "line 2: tags"},
		{"not a key", "a: 1\njust text\n", "line 2: expected a map key"},
		{"unterminated quoted key", "\"a: 1\n", "line 1: unterminated quoted"},
		{"bad escape in key", "\"\\q\": 1\n", "line 1: unknown escape"},
		{"at sign", "a: @x\n", "line 1: a plain scalar cannot start with '@'"},
		{"backtick", "- `x`\n", "line 1: a plain scalar cannot start with '`'"},
		{"text after quoted", "a: 'x' y\n", "line 1: unexpected text after quoted"},
		{"bad escape in value", "a: \"\\q\"\n", "line 1: unknown escape"},
		{"key after scalar", "a: x\n  b: y\n", "line 2: unexpected map key after a scalar"},
		{"text after flow", "a: [x] y\n", "line 1: unexpected text after flow"},
		{"flow closer at key indentation", "a: [\nb: 1\n", "line 1: unterminated flow"},
		{"unterminated quote in flow", "a: ['x]\n", "line 1: unterminated flow"},
		{"list as key in flow list", "a: [[x]: 1]\n", "line 1: complex keys"},
		{"map as key in flow list", "a: [{x: y}: 1]\n", "line 1: complex keys"},
		// A flow node never starts with ':', and a block key is never
		// empty: libyaml, SnakeYAML 2.5 and snakeyaml-engine 2.10 fail on
		// each of these (#108).
		{"empty key in flow list", "a: [: x]\n", "line 1: unexpected ':' in flow"},
		{"empty key in flow map", "a: {: x}\n", "line 1: unexpected ':' in flow"},
		{"empty key and no value in flow map", "a: {:}\n", "line 1: unexpected ':' in flow"},
		{"empty key after a key in flow map", "a: {b: 1, : x}\n", "line 1: unexpected ':' in flow"},
		{"empty key after a key without value", "a: {b, : x}\n", "line 1: unexpected ':' in flow"},
		{"empty key on its own line", "a: {\n  : x\n  }\n", "line 1: unexpected ':' in flow"},
		{"colon scalar in flow map", "a: {:x}\n", "line 1: unexpected ':' in flow"},
		{"colon scalar in flow list", "a: [b, :x]\n", "line 1: unexpected ':' in flow"},
		{"colon value in flow map", "a: {b: :x}\n", "line 1: unexpected ':' in flow"},
		{"empty key in block map", "a: 1\n: x\n", "line 2: expected a key before ':'"},
		{"empty key as the document", ": x\n", "line 1: expected a key before ':'"},
		{"empty key with no value", "a:\n  :\n", "line 2: expected a key before ':'"},
		{"empty key in a nested map", "a:\n  : x\n", "line 2: expected a key before ':'"},
		{"empty key in a list item", "a:\n  - : x\n", "line 2: expected a key before ':'"},
		{"empty key as a value", "a: : x\n", "line 1: expected a key before ':'"},
		{"empty key as a list value", "- : x\n", "line 1: expected a key before ':'"},
		{"empty key after a scalar", "a: b\n  : x\n", "line 2: expected a key before ':'"},
		{"list as explicit key in flow list", "a: [? [x] : 1]\n", "line 1: complex keys"},
		{"map as explicit key in flow map", "a: {? {x: y} : 1}\n", "line 1: complex keys"},
		{"two colons in flow list", "a: [x: y: z]\n", "line 1: expected ',' or ']'"},
		{"list as flow key", "a: {[x]: 1}\n", "line 1: flow map keys must be scalars"},
		{"duplicate flow key", "a: {x: 1, x: 2}\n", "line 1: duplicate key"},
		{"anchor in flow", "a: [&x 1]\n", "line 1: anchors are not supported"},
		{"alias in flow", "a: [k: *x]\n", "line 1: aliases are not supported"},
		{"tag in flow", "a: {k: !t x}\n", "line 1: tags are not supported"},
		{"at sign in flow", "a: [k: @x]\n", "line 1: unexpected '@' in flow"},
		{"backtick in flow", "a: [`x`]\n", "line 1: unexpected '`' in flow"},
		{"percent in flow", "a: [%x]\n", "line 1: unexpected '%' in flow"},
		{"item in flow", "a: [k: - x]\n", "line 1: unexpected list item in flow"},
		{"dash at the end of a flow", "a: [-", "line 1: unterminated flow"},
		{"empty flow item", "a: [x, , y]\n", "line 1: unexpected ',' in flow"},
		{"missing separator", "a: [x y]z]\n", "line 1: unexpected text after flow"},
		{"missing comma", "a: [[x] [y]]\n", "line 1: expected ',' or ']'"},
		{"bad quote in flow", "a: [\"\\q\"]\n", "line 1: unknown escape"},
		{"bad escape in flow key", "a: {\"\\q\": 1}\n", "line 1: unknown escape"},
		{"error in flow value", "a: {k: [[x]: 1]}\n", "line 1: complex keys"},
		{"error in flow list value", "a: [k: [&x 1]]\n", "line 1: anchors are not supported"},
		{"short hex escape", "a: \"\\x4\"\n", "line 1: short \\x escape"},
		{"bad hex escape", "a: \"\\xZZ\"\n", "line 1: bad \\x escape"},
		{"escape at end", "a: \"\\\"\n", "line 1: unterminated quoted"},
		{"less indented block line", "a: |\n    x\n  y\n", "line 3: block scalar line is less indented"},
		{"two chomping indicators", "a: |-+\n  x\n", "line 1: bad block scalar header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.in))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestErrorType(t *testing.T) {
	_, err := Parse([]byte("a: 1\na: 2\n"))
	e, ok := err.(*Error)
	if !ok || e.Line != 2 || e.Error() != `line 2: duplicate key` {
		t.Fatalf("got %#v", err)
	}
}

// Nesting is limited, so "- - - ..." or "[[[...]]]" cannot take quadratic
// time or exhaust the stack.
func TestNestingLimit(t *testing.T) {
	indented := ""
	for i := range maxDepth {
		indented += strings.Repeat(" ", i) + "k:\n"
	}
	for _, tc := range []struct {
		name, ok, deep string
	}{
		{"dashes", strings.Repeat("- ", maxDepth) + "x", strings.Repeat("- ", maxDepth+1) + "x"},
		{"flow", "a: " + strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth), "a: " + strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1)},
		{"indentation", indented, indented + strings.Repeat(" ", maxDepth) + "k: v\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.ok)); err != nil {
				t.Errorf("%d levels: %v", maxDepth, err)
			}
			if _, err := Parse([]byte(tc.deep)); err == nil || !strings.Contains(err.Error(), "nested deeper than 128 levels") {
				t.Errorf("%d levels: %v", maxDepth+1, err)
			}
		})
	}
	start := time.Now()
	if _, err := Parse([]byte(strings.Repeat("- ", 1_000_000) + "x")); err == nil {
		t.Error("a million nested items accepted")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("a million nested items took %v", d)
	}
}

// A large document takes linear time: a flow collection or a quoted
// scalar in one over many lines, a plain scalar folded over many lines,
// and a flow map with many keys each took quadratic time (#136; a 1.7 MB
// flow list over 100,000 lines took about 48 s). Each case gets 2 s,
// and took 15 s or more before.
func TestLinearTime(t *testing.T) {
	const n = 200_000
	var keys, explicitKeys, tabKeys, explicitValues, sameLine, blockKeys strings.Builder
	for i := range n {
		fmt.Fprintf(&keys, "k%d: v, ", i)
		fmt.Fprintf(&explicitKeys, "? k%d\n: v\n", i)
		fmt.Fprintf(&tabKeys, "k%d: v\n \t\n", i)
		fmt.Fprintf(&explicitValues, "? k%d # c\n  v\n", i)
		fmt.Fprintf(&sameLine, "? 'k%d' v\n", i)
		fmt.Fprintf(&blockKeys, "k%d:\n|\n x\n", i)
	}
	for _, tc := range []struct{ name, in string }{
		{"flow list over lines", "a: [\n" + strings.Repeat("  x12345,\n", n) + "  ]\n"},
		{"quoted scalar in a flow list over lines", "a: [\"x\n" + strings.Repeat("  y12345\n", n) + "  \"]\n"},
		{"plain scalar over lines", "a: x\n" + strings.Repeat("  y12345\n", n)},
		{"flow map with many keys", "a: {" + keys.String() + "}\n"},
		// #152
		{"flow map with a key on each line", "a: {\n" + strings.ReplaceAll(keys.String(), ", ", ",\n") + "}\n"},
		{"flow list with a comment on each line", "a: [\n" + strings.Repeat("  x12345, # c\n", n) + "  ]\n"},
		{"quoted scalar over lines", "a: \"x\n" + strings.Repeat("  y12345\n", n) + "  \"\n"},
		{"block scalar over lines", "a: |+\n" + strings.Repeat("  y12345\n\n", n)},
		{"explicit keys", explicitKeys.String()},
		// #166
		{"map with a line of blanks and a tab after each entry", tabKeys.String()},
		{"flow list with a line of blanks and a tab after each line", "a: [\n" + strings.Repeat("  x12345\n  \t\n  , y\n", n) + "  ]\n"},
		{"block scalar with a line of blanks and a tab after each line", "a: |\n" + strings.Repeat("  y12345\n   \t\n", n)},
		{"plain scalar with a line of blanks and a tab after it", "a: x\n" + strings.Repeat("  y12345\n", n) + strings.Repeat(" \t\n", n)},
		// #180
		{"explicit keys with a value on the next line", explicitValues.String()},
		{"explicit keys with a value on their line", sameLine.String()},
		{"block scalars at their key's column", blockKeys.String()},
		{"quoted explicit key over lines", "? \"k\n" + strings.Repeat("  y12345\n", n) + "  \" v\n"},
		{"flow list with a dash on each line", "a: [\n" + strings.Repeat("  -x,\n", n) + "  ]\n"},
	} {
		opts := []Options{{}, {LibYAML: true}}
		if strings.Contains(tc.in, "? 'k0' v") || strings.Contains(tc.in, "# c\n  v") || strings.HasPrefix(tc.in, "? \"") {
			opts = opts[:1] // libyaml fails on a value there
		}
		for _, o := range opts {
			t.Run(fmt.Sprintf("%s/%+v", tc.name, o), func(t *testing.T) {
				done := make(chan error, 1)
				go func() {
					_, err := ParseWith([]byte(tc.in), o)
					done <- err
				}()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("took more than 2 s")
				}
			})
		}
	}
}

// No error repeats the text of the file, which may be a password: not the
// text after a block scalar's indicator, a key, or the character after a
// backslash (#210).
func TestErrorsHoldNoText(t *testing.T) {
	for _, in := range []string{
		"password: > S3cretPw\n", "password: |S3cretPw\n", "password: >-S3cretPw\n", "- > S3cretPw\n", "--- > S3cretPw\n", "? > S3cretPw\n",
		"S3cretPw: 1\nS3cretPw: 2\n", "\"S3cretPw\": 1\n? S3cretPw\n", "password: {u, S3cretPw, S3cretPw}\n",
		"password: \"\\S3cretPw\"\n", "password: [\"\\S3cretPw\"]\n", "\"\\S3cretPw\": 1\n", "password: \"\\xS3cretPw\"\n", "password: \"\\x\"\n",
		"password: @S3cretPw\n", "password: `S3cretPw\n", "password: %S3cretPw\n", "password: &S3cretPw\n", "password: *S3cretPw\n", "password: !S3cretPw\n",
		"password: 'S3cretPw\n", "password: \"S3cretPw\n", "password: 'a' S3cretPw\n", "password: {S3cretPw\n", "password: [a] S3cretPw\n", "password: [%S3cretPw]\n",
		"password: a: S3cretPw\n", "password: a\n S3cretPw: b\n", "S3cretPw\nb\n", "%S3cretPw\n", "...\nS3cretPw\n", "a: 1\n  S3cretPw\n", "[a, ?S3cretPw: {]\n",
	} {
		for _, lib := range []bool{false, true} {
			_, err := ParseWith([]byte(in), Options{LibYAML: lib})
			if err != nil && (strings.Contains(err.Error(), "S3") || strings.Contains(err.Error(), "cret")) {
				t.Errorf("%q: %v", in, err)
			}
		}
	}
	for in, want := range map[string]string{
		"password: > S3cretPw\n":       "line 1: bad block scalar header",
		"S3cretPw: 1\nS3cretPw: 2\n":   "line 2: duplicate key",
		"password: \"\\S3cretPw\"\n":   "line 1: unknown escape",
		"p: {S3cretPw, S3cretPw}\n":    "line 1: duplicate key",
		"? S3cretPw\n? \"S3cretPw\"\n": "line 2: duplicate key",
	} {
		if _, err := Parse([]byte(in)); err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %s", in, err, want)
		}
	}
}
