package edn

import (
	"strings"
	"testing"
)

// FuzzReadAll checks that the reader never panics and that errors and forms
// have lines within the input. String is a debug rendering (Go escapes), not
// an EDN writer, so there is no round trip to check.
func FuzzReadAll(f *testing.F) {
	for _, s := range []string{
		`{:deps {org.clojure/clojure {:mvn/version "1.11.1"}} :mvn/repos {"c" {:url "https://x.invalid"}}}`,
		"(defproject a \"1\"\r\n  :repositories ^:replace [\"x\"]\r\n  :v ~(str \"1.\" x))",
		`"a\tb\"c\\d\u0041\101\0" \a \newline \u0041 \o101`,
		`42 -1 +1 1.5 -2.5e3 1.5M 7N 1/2 0x1F 36rZZ 017 ##Inf ##-Inf ##NaN`,
		`[1 #_ 2 3] #_ #_ x y z {:a 1 #_ :b} #inst "2020" #my.ns/tag [1]`,
		"'x `(a ~b ~@c) @x #'foo #(inc %) #\"a\\\"b\" #=(+ 1 2)",
		`#:mvn{:version "1" :_/plain 2} #?(:clj 1 :cljs 2) #?@(:clj [1])`,
		"#!/usr/bin/env bb\n[1] ; c\n,,",
		"^{:a 1} ^:b ^String x",
		"\xef\xbb\xbf{:a 1}",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		vs, err := ReadAll([]byte(src))
		if err != nil {
			if e, ok := err.(*Error); !ok || e.Line < 1 || e.Line > strings.Count(src, "\n")+1 {
				t.Fatalf("error %#v outside the input", err)
			}
			return
		}
		lines := strings.Count(src, "\n") + 1
		for _, v := range vs {
			checkLines(t, v, lines)
			_ = v.String()
		}
	})
}

func checkLines(t *testing.T, v Value, lines int) {
	t.Helper()
	// The head symbols of reader wrappers ('x is (quote x)) are synthetic
	// and have line 0.
	if v.Line < 0 || v.Line > lines || v.Line == 0 && v.Kind != Symbol {
		t.Fatalf("form %s at line %d of %d", v, v.Line, lines)
	}
	for _, c := range append(v.Items, v.Meta...) {
		checkLines(t, c, lines)
	}
}
