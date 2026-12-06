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
	if _, err := ReadINI("x", []byte("[a]\nnot a setting\n")); err == nil || err.Error() != "x:2: expected key = value" {
		t.Errorf("got %v", err)
	}
}

func TestRepository(t *testing.T) {
	if r := Repository("https://repo1.maven.org/maven2"); r != model.MavenCentral {
		t.Errorf("central: %+v", r)
	}
	r := Repository(" https://user:secret@nexus.example.com/repo/ ")
	if r.ID != "https://nexus.example.com/repo" || r.URL != "https://user:secret@nexus.example.com/repo/" {
		t.Errorf("got %+v", r)
	}
}
