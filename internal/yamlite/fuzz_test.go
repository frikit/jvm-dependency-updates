package yamlite

import (
	"strings"
	"testing"
)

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
		// LibYAML only refuses more: what it reads reads the same without.
		if l, lerr := ParseWith([]byte(src), Options{LibYAML: true}); lerr == nil && (err != nil || dump(l) != dump(n)) {
			t.Fatalf("LibYAML read what Parse does not: %v", err)
		} else if e, ok := lerr.(*Error); lerr != nil && (!ok || e.Line < 1 || e.Line > lines) {
			t.Fatalf("LibYAML error %#v outside the input", lerr)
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
