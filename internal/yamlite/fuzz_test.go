package yamlite

import (
	"regexp"
	"strings"
	"testing"
)

// libyamlOnly matches what LibYAML reads otherwise: its other line breaks,
// '?' in a flow collection, and a line that starts with a tab after its
// indentation, which LibYAML skips in a plain scalar and refuses in a block
// scalar; and a block scalar at the end of the input without a line break,
// which only snakeyaml-engine ends with one.
var libyamlOnly = regexp.MustCompile("[\r\u0085\u2028\u2029?]|\n *\t|[|>][^\n]*(\n[^\n]*)*[^\n]$")

// FuzzParse checks that Parse never panics, reports errors and nodes at lines
// inside the input, and gives the same result twice.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"a: 1\nb: two words\n",
		"---\na:\n  b:\n    c: d\n  e: f\n...\n",
		"deps:\n- a\n- b\nnext: x\n",
		"r:\n  - id: x\n    url: https://x.invalid/m2\n  - url: y\n",
		"d:\n  - g:a:1.0\n  - g:a:2.0: exported\n  - g:a:3.0:\n      scope: compile-only\n",
		"a: \"x # y\"\nb: 'it''s'\nc: \"tab\\tq\\\"\\u00e9\"\n",
		"a: [x, \"y z\", g:a:1]\nb: {name: js, version: 1.2}\nc: [\n  x,\n  y\n]\n",
		"a: |\n  one # kept\n\n  two\nb: >-\n  x\n  y\nc: |+\n  z\n",
		"- - a\n  - b\n- c\n",
		"a: 1\r\nb:\r\n  - x\r\n",
		"\ufeffa: &x 1\nb: *x\nc: !!str 1\n%YAML 1.2\n",
		"a:\n\tb: 1\n",
		"a: [x\u0085y, \"p\r\n  q\"]\nb: \"r\n\n s\"\nc: {?k: v, ? l\n  : w}\n",
		"[00000000 \"\n 00 #\n \"]",
		"[0,\"\n#\n 0\"]",
		">\n 0\n \t",
		"a: [x,#c\n  y]#d\nb: \"q\"#e\nc: \"r\n  # s\n  t\"\n",
		"? a\n: x\n- ? b\n",
		"k: |+\n  a\n\n\nn: >\n  b\n     \n  c\n",
		"top\nlevel\n%20\n",
		"k: a\n  # c\n  b\n",
		"a:\n  -\tb\n  \t\n  - ? \tc\n",
		"k: [a\n \tb,\n\tc]\n  \t\n",
		"- |\n  x\n\t\n- \t#c\nk:\n  \t'q'\n",
		"...\na\n---x\n[a\n---x, ?, -, ? b]\n",
		"a:\n|\n x\n-\n>\n y\n? 'k' v\n? \"k\n z\" w\n",
		"? a # c\n  b\n? c\n  \t d\n? |\n  e\n f\n- [] : x\n",
		"a: b:\n\n  c\n  k: |\n     \n  d: 1\n&a x: y\n",
		"? 'a' 'b #c'\n# d'\n? \"e\n  # f\" |\n  x\ng: \"h\n... # i\"\n*j\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		lines := strings.Count(src, "\n") + 1
		n, err := Parse([]byte(src))
		n2, err2 := Parse([]byte(src))
		if (err == nil) != (err2 == nil) {
			t.Fatalf("not deterministic: %v, %v", err, err2)
		}
		// What both read, they read the same, but where LibYAML reads
		// otherwise.
		l, lerr := ParseWith([]byte(src), Options{LibYAML: true})
		if l2, lerr2 := ParseWith([]byte(src), Options{LibYAML: true}); (lerr == nil) != (lerr2 == nil) || lerr == nil && dump(l) != dump(l2) {
			t.Fatalf("LibYAML not deterministic: %v, %v", lerr, lerr2)
		}
		if lerr == nil && err == nil && dump(l) != dump(n) && !libyamlOnly.MatchString(src) {
			t.Fatalf("LibYAML read %s, Parse %s", dump(l), dump(n))
		}
		if e, ok := lerr.(*Error); lerr != nil && (!ok || e.Line < 1 || e.Line > lines) {
			t.Fatalf("LibYAML error %#v outside the input", lerr)
		} else if lerr == nil {
			checkNode(t, l, lines)
		}
		if err != nil {
			e, ok := err.(*Error)
			if !ok || e.Line < 1 || e.Line > lines {
				t.Fatalf("error %#v outside the input", err)
			}
			if err.Error() != err2.Error() {
				t.Fatalf("not deterministic: %v, %v", err, err2)
			}
			return
		}
		if n == nil {
			t.Fatal("nil node without an error")
		}
		if a, b := dump(n), dump(n2); a != b {
			t.Fatalf("not deterministic: %s, %s", a, b)
		}
		checkNode(t, n, lines)
	})
}

func checkNode(t *testing.T, n *Node, lines int) {
	t.Helper()
	if n == nil {
		t.Fatal("nil node")
	}
	if n.Line < 1 || n.Line > lines {
		t.Fatalf("node %s at line %d of %d", dump(n), n.Line, lines)
	}
	seen := map[string]bool{}
	for _, e := range n.Entries {
		if seen[e.Key] {
			t.Fatalf("duplicate key %q accepted", e.Key)
		}
		seen[e.Key] = true
		if e.Line < 1 || e.Line > lines {
			t.Fatalf("key %q at line %d of %d", e.Key, e.Line, lines)
		}
		checkNode(t, e.Value, lines)
	}
	for _, i := range n.Items {
		checkNode(t, i, lines)
	}
}
