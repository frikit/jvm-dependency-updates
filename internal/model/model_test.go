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
