package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDependencyFieldNames(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"new name", `{"uncheckedReason":"local project"}`, "local project"},
		{"0.6 name", `{"unchecked":"local project"}`, "local project"},
		{"new name wins", `{"unchecked":"old","uncheckedReason":"new"}`, "new"},
		{"new name wins in either order", `{"uncheckedReason":"new","unchecked":"old"}`, "new"},
		{"neither", `{"group":"g"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var d Dependency
			if err := json.Unmarshal([]byte(c.in), &d); err != nil {
				t.Fatal(err)
			}
			if d.UncheckedReason != c.want {
				t.Errorf("uncheckedReason %q, want %q", d.UncheckedReason, c.want)
			}
		})
	}
}

func TestContentRuleFieldNames(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"new name", `{"group":"g","artifact":"a"}`, "a"},
		{"0.6 name", `{"group":"g","module":"a"}`, "a"},
		{"new name wins", `{"group":"g","module":"old","artifact":"new"}`, "new"},
		{"neither", `{"group":"g"}`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var r ContentRule
			if err := json.Unmarshal([]byte(c.in), &r); err != nil {
				t.Fatal(err)
			}
			if r.Artifact != c.want || r.Group != "g" {
				t.Errorf("rule %+v, want artifact %q", r, c.want)
			}
		})
	}
}

// A whole model written by jvmup 0.6 loads, and is written back with the new
// names only.
func TestModelFromVersion06(t *testing.T) {
	old := `{"schemaVersion":1,"tool":"gradle","modules":[{"name":"app",
	  "repositories":[{"id":"google","url":"https://dl.google.com/dl/android/maven2/",
	    "content":{"include":[{"group":"com\\.android.*","module":"lint.*","match":"regex"}]}}],
	  "dependencies":[{"group":"g","artifact":"a","version":"1","unchecked":"project dependency"}],
	  "crossBuilds":[{"scalaVersion":"3.3.1","dependencies":[{"group":"g","artifact":"b","version":"1","unchecked":"file"}]}]}]}`
	var p Project
	if err := json.Unmarshal([]byte(old), &p); err != nil {
		t.Fatal(err)
	}
	m := p.Modules[0]
	if m.Dependencies[0].UncheckedReason != "project dependency" || m.CrossBuilds[0].Dependencies[0].UncheckedReason != "file" ||
		m.Repositories[0].Content.Include[0].Artifact != "lint.*" || m.Repositories[0].Content.Include[0].Match != MatchRegex {
		t.Fatalf("model %+v", p)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{`"unchecked"`, `"module"`} {
		if strings.Contains(string(out), unwanted) {
			t.Errorf("written model uses %s: %s", unwanted, out)
		}
	}
	for _, want := range []string{`"uncheckedReason":"project dependency"`, `"artifact":"lint.*"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("written model lacks %s: %s", want, out)
		}
	}
}

// A value of the wrong type fails the decode, with or without the 0.6
// names, rather than being dropped.
func TestFieldNamesWrongType(t *testing.T) {
	for _, in := range []string{
		`[]`, `"x"`, `{"group":1}`, `{"unchecked":1}`, `{"uncheckedReason":true}`, `{"source":"build.sbt"}`,
	} {
		var d Dependency
		if err := json.Unmarshal([]byte(in), &d); err == nil {
			t.Errorf("Dependency %s: decoded as %+v", in, d)
		}
	}
	for _, in := range []string{`[]`, `{"module":1}`, `{"artifact":[]}`, `{"match":{}}`} {
		var r ContentRule
		if err := json.Unmarshal([]byte(in), &r); err == nil {
			t.Errorf("ContentRule %s: decoded as %+v", in, r)
		}
	}
	// null is an empty dependency. (A plain Go struct would keep its old
	// value; models are always decoded into new values, so that never shows.)
	d := Dependency{Group: "g"}
	if err := json.Unmarshal([]byte(`null`), &d); err != nil || d != (Dependency{}) {
		t.Errorf("null: %+v, %v", d, err)
	}
}

// An empty "unchecked" or "module" is the same as none, and an empty new
// name does not hide the old one.
func TestFieldNamesEmptyValues(t *testing.T) {
	cases := []struct{ in, unchecked string }{
		{`{"unchecked":""}`, ""},
		{`{"uncheckedReason":"","unchecked":"old"}`, "old"},
		{`{"unchecked":null}`, ""},
	}
	for _, c := range cases {
		var d Dependency
		if err := json.Unmarshal([]byte(c.in), &d); err != nil || d.UncheckedReason != c.unchecked {
			t.Errorf("%s: %+v, %v", c.in, d, err)
		}
	}
	var r ContentRule
	if err := json.Unmarshal([]byte(`{"group":"g","artifact":"","module":"old"}`), &r); err != nil || r.Artifact != "old" {
		t.Errorf("rule %+v, %v", r, err)
	}
}

// Optional fields are left out when empty, and kind is not filled in: the
// model's kind defaults to library only when it is checked.
func TestMinimalModelRoundTrip(t *testing.T) {
	in := `{"schemaVersion":1,"tool":"x","modules":[{"name":"m","dependencies":[{"group":"g","artifact":"a","version":"1"}]}]}`
	var p Project
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != in {
		t.Errorf("got  %s\nwant %s", out, in)
	}
}

// FuzzModel decodes any JSON as a model. A model that decodes encodes to
// JSON that decodes and encodes to the same bytes: the 0.6 names are read
// once and written with the new names.
func FuzzModel(f *testing.F) {
	for _, s := range []string{
		`{"schemaVersion":1,"tool":"sbt","toolVersion":"1.9.9","root":"/x","modules":[{"name":"app","build":":b","scalaVersion":"2.13.12","scalaBinaryVersion":"2.13",
		  "crossBuilds":[{"scalaVersion":"3.3.1","dependencies":[{"group":"g","artifact":"a_3","version":"1"}]}],
		  "dependencies":[{"group":"g","artifact":"a_2.13","name":"a","version":"1","kind":"plugin","scope":"compile","crossVersion":"binary",
		    "managedBy":"bom x","source":{"file":"build.sbt","line":3},"ivyModule":"a/scala_2.12/sbt_1.0","uncheckedReason":"r"}],
		  "repositories":[{"id":"r","url":"https://r.invalid/","layout":"ivy","content":{"include":[{"group":"g","artifact":"a","match":"regex"}],"exclude":[{"group":"h"}],"releasesOnly":true,"snapshotsOnly":true}}],
		  "pluginRepositories":[{"url":"https://p.invalid/"}]}],"warnings":["w"]}`,
		`{"modules":[{"dependencies":[{"unchecked":"old"}],"repositories":[{"content":{"include":[{"module":"m"}]}}]}]}`,
		`{"warnings":[],"modules":[]}`,
		`{"modules":null}`,
		`{"modules":[{"dependencies":[{"source":{}}]}]}`,
		`{"Tool":"case","MODULES":[{"Name":"m"}]}`,
		`{"tool":"a\u0000\ud800b"}`,
		`[]`, `null`, `1`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var p Project
		if json.Unmarshal(data, &p) != nil {
			return
		}
		first, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("encode %+v: %v", p, err)
		}
		var again Project
		if err := json.Unmarshal(first, &again); err != nil {
			t.Fatalf("decode of %s: %v", first, err)
		}
		second, err := json.Marshal(again)
		if err != nil {
			t.Fatal(err)
		}
		if string(first) != string(second) {
			t.Fatalf("not stable:\n%s\n%s", first, second)
		}
		for _, old := range []string{`"unchecked":`, `"module":`} {
			if strings.Contains(string(first), old) {
				t.Fatalf("written with a 0.6 name: %s", first)
			}
		}
	})
}
