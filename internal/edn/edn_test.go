package edn

import (
	"errors"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{:a 1, :b [2 3]}`, `{:a 1 :b [2 3]}`},
		{`(foo bar) #{1 2}`, `(foo bar) #{1 2}`},
		{`nil true false`, `nil true false`},
		{`"a\tb\"c\\d\u0041\101\0"`, `"a\tb\"c\\dAA\x00"`},
		{`\a \newline \space \u0041 \o101 \" \; \) \λ`, `\a \` + "\n" + ` \  \A \A \" \; \) \λ`},
		{`42 -1 +1 1.5 -2.5e3 1.5M 7N 1/2 0x1F 36rZZ 017 ##Inf ##-Inf ##NaN`, `42 -1 +1 1.5 -2.5e3 1.5M 7N 1/2 0x1F 36rZZ 017 ##Inf ##-Inf ##NaN`},
		{`+ - -foo foo/bar / . a.b/c* <=> foo#  a'b`, `+ - -foo foo/bar / . a.b/c* <=> foo# a'b`},
		{`:mvn/version ::auto :a.b/c-d?`, `:mvn/version ::auto :a.b/c-d?`},
		{`; comment
		  a ;; another
		  b`, `a b`},
		{`[1 #_ 2 3] #_ #_ x y z {:a 1 #_ :b} [#_ x]`, `[1 3] z {:a 1} []`},
		{`#inst "2020-01-01" #uuid "x" #my.ns/tag [1]`, `#inst "2020-01-01" #uuid "x" #my.ns/tag [1]`},
		{`'x '(a b) ` + "`(a ~b ~@c)" + ` @x #'foo`, `'x '(a b) ` + "`(a ~b ~@c)" + ` @x #'foo`},
		{`#(inc %) #"a\"b\d" #=(+ 1 2)`, `#(inc %) #"a\"b\d" #=(+ 1 2)`},
		{`#:mvn{:version "1" :_/plain 2 :other/kw 3}`, `{:mvn/version "1" :plain 2 :other/kw 3}`},
		{`#?(:clj 1 :cljs 2) #?@(:clj [1])`, `#? (:clj 1 :cljs 2) #?@ (:clj [1])`},
		{"#!/usr/bin/env bb\n[1]", `[1]`},
		{"a,b,,c", `a b c`},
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
			t.Errorf("%q:\n got %s\nwant %s", tc.in, g, tc.want)
		}
	}
}

func TestKinds(t *testing.T) {
	vs, err := ReadAll([]byte(`"s" \c 1 :k sym nil true () [] {} #{} #t 1 #"r"`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Kind{String, Char, Number, Keyword, Symbol, Nil, Bool, List, Vector, Map, Set, Tagged, Regex}
	for i, v := range vs {
		if v.Kind != want[i] {
			t.Errorf("%d: %v, want %v", i, v.Kind, want[i])
		}
	}
}

func TestLinesMetaAndWrappers(t *testing.T) {
	src := "(defproject a \"1\"\r\n" +
		"  :repositories ^:replace [\"x\"]\r\n" +
		"  :doc \"two\nlines\"\r\n" +
		"  :v ~(str \"1.\" x)\r\n" +
		"  :m ^{:private true} ^String y)\r\n"
	v, err := ReadOne([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if v.Line != 1 || len(v.Items) != 11 {
		t.Fatal(v)
	}
	repos := v.Items[4]
	if repos.Line != 2 || !repos.HasMeta("replace") || repos.HasMeta("other") {
		t.Errorf("repos %+v", repos)
	}
	if v.Items[7].Line != 5 {
		t.Errorf("line after multi-line string: %d", v.Items[7].Line)
	}
	head, arg, ok := v.Items[8].Form()
	if !ok || head != Unquote || arg.Kind != List || arg.Items[0].Str != "str" || v.Items[8].Line != 5 {
		t.Errorf("unquote %v %v %v", head, arg, ok)
	}
	if _, _, ok := v.Form(); ok {
		t.Error("a source list is not a reader wrapper")
	}
	y := v.Items[10]
	if y.Str != "y" || len(y.Meta) != 2 || !y.HasMeta("private") || y.Meta[1].Str != "String" {
		t.Errorf("meta %+v", y)
	}
	m, _ := ReadOne([]byte(`{:a 1 "b" 2 :c nil}`))
	if x, ok := m.Get("a"); !ok || x.Str != "1" {
		t.Error("Get :a")
	}
	if _, ok := m.Get("b"); ok {
		t.Error("Get matches only keywords")
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		in   string
		line int
		msg  string
	}{
		{"{:a\n 1\n :b}", 1, "odd number"},
		{"\n\"abc", 2, "unterminated string"},
		{"[1 2\n", 1, "unterminated vector"},
		{"(a))", 1, "unexpected ')'"},
		{"[1}", 1, "unexpected '}'"},
		{"\n\n1.2.3", 3, "invalid number"},
		{`"\q"`, 1, "invalid escape"},
		{`\foo`, 1, "invalid character"},
		{"#<x>", 1, "unsupported dispatch"},
		{"#::{:a 1}", 1, "auto-resolved"},
		{"'", 1, "missing"},
		{"^1 x", 1, "metadata must be"},
		{":", 1, "invalid keyword"},
		{"foo/", 1, "invalid symbol"},
		{"#\"abc", 1, "unterminated regex"},
		{strings.Repeat("[", 10000), 1, "nesting deeper"},
		{"", 1, "no data"},
		{"1 2", 1, "more than one"},
	} {
		_, err := ReadOne([]byte(tc.in))
		var e *Error
		if !errors.As(err, &e) || e.Line != tc.line || !strings.Contains(e.Msg, tc.msg) {
			t.Errorf("%q: %v, want line %d %q", tc.in, err, tc.line, tc.msg)
		}
	}
}

func TestClojureSource(t *testing.T) {
	src := `(ns build (:require [clojure.string :as str]))
(def version "1.2.3")
(defn- helper [x & {:keys [a] :or {a 1}}] (str/join "," [x a]))
(set-env! :dependencies '[[me.raynes/conch "0.8.0"]] :source-paths #{"src"})
(deftask build [] (comp (pom) (jar) (install)))
(defmacro m [x] ` + "`(let [y# ~x] (println @y# #'foo ~@[1 2]))" + `)
(def re #"[a-z]+\.clj")
(let [f #(+ % %2)] (f 1 2))
`
	vs, err := ReadAll([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 8 || vs[3].Line != 4 || vs[7].Line != 8 {
		t.Fatalf("%d forms", len(vs))
	}
}
