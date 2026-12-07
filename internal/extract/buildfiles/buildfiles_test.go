package buildfiles

import (
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestReadINI(t *testing.T) {
	src := "; comment\n[Plugin \"Java\"]\nMavenRepo = https://a.example.com # note\r\nmavenrepo = \"https://b.example.com\"\n[http]\n  maven_repo=https://c.example.com\n"
	s, err := ReadINI(".plzconfig", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if got := Values(s, `plugin "java"`, "mavenrepo"); len(got) != 2 || got[0] != "https://a.example.com" || got[1] != "https://b.example.com" {
		t.Errorf("plugin values: %q", got)
	}
	if got := Values(s, "http", "maven_repo"); len(got) != 1 || got[0] != "https://c.example.com" || s[2].Line != 6 {
		t.Errorf("http values: %q %+v", got, s)
	}
	s, err = ReadINI("x", []byte("<file:other.buckconfig>\n[a]\nbare\nk = one \\\n  two\nafter = 1\n"))
	if err != nil || len(s) != 2 || s[0].Value != "one two" || s[1].Line != 6 {
		t.Errorf("got %+v, %v", s, err)
	}
	if _, err := ReadINI("x", []byte("[a\n")); err == nil || err.Error() != "x:1: unterminated section header" {
		t.Errorf("got %v", err)
	}
}

func TestRedact(t *testing.T) {
	if got := Redact(`mvn:https://u:p@host:8443/m2:g:a and "http://tok@x/y"`); got != `mvn:https://host:8443/m2:g:a and "http://x/y"` {
		t.Errorf("got %s", got)
	}
}

func TestRepository(t *testing.T) {
	if r, err := Repository("https://repo1.maven.org/maven2"); r != model.MavenCentral || err != nil {
		t.Errorf("central: %+v, %v", r, err)
	}
	r, err := Repository(" https://user:secret@nexus.example.com/repo/ ")
	if err != nil || r.ID != "https://nexus.example.com/repo" || r.URL != "https://nexus.example.com/repo/" {
		t.Errorf("got %+v", r)
	}
}
