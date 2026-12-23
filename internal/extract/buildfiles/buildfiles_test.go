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

func TestUserinfo(t *testing.T) {
	for _, tc := range []struct {
		raw, user, password, host string
		ok                        bool
	}{
		{" https://us%40er:p%2Fa%25ss@Nexus.Example.com:8443/repo/ ", "us@er", "p/a%ss", "nexus.example.com:8443", true},
		{"https://token@nexus.example.com/repo", "token", "", "nexus.example.com", true},
		{"https://:pass@nexus.example.com/repo", "", "", "", false},
		{"https://nexus.example.com/repo", "", "", "", false},
		{"https://user:pa/ss@nexus.example.com/repo", "", "", "", false}, // refused
		{"file://user@/srv/m2", "", "", "", false},
		{"%zz", "", "", "", false},
	} {
		user, password, host, ok := Userinfo(tc.raw)
		if user != tc.user || password != tc.password || host != tc.host || ok != tc.ok {
			t.Errorf("%q: got %q %q %q %v", tc.raw, user, password, host, ok)
		}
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

func TestRawUserinfo(t *testing.T) {
	for _, tc := range []struct{ in, user, pass, host string }{
		{"https://u%40x:p%2Fy@repo.example.com/m2", "u%40x", "p%2Fy", "repo.example.com"},
		{" http://user@repo.example.com:8080?q=1 ", "user", "", "repo.example.com:8080"},
		{"https://u:a:b@repo.example.com#frag", "u", "a:b", "repo.example.com"},
	} {
		user, pass, u, ok := RawUserinfo(tc.in)
		if !ok || user != tc.user || pass != tc.pass || u == nil || u.Host != tc.host {
			t.Errorf("%q: %q %q %v %v", tc.in, user, pass, u, ok)
		}
	}
	for _, in := range []string{
		"https://repo.example.com/m2@x",      // an @ in the path is not userinfo
		"https://u:p@ss@repo.example.com/m2", // two @ in the authority
		"https://:p@repo.example.com/m2",     // no user
		"ftp://u:p@repo.example.com/m2",      // not http(s)
		"file:///tmp/repo",
		"not a url",
	} {
		if user, _, _, ok := RawUserinfo(in); ok {
			t.Errorf("%q: user %q, want none", in, user)
		}
	}
}

// The scheme stays as written (coursier before 2.1.27 compares it so), and
// Maven Central in any case is still Maven Central (#120).
func TestRepositoryWrittenScheme(t *testing.T) {
	if r, err := Repository("HTTP://u:p@nexus.example.com/repo/"); err != nil || r.URL != "HTTP://nexus.example.com/repo/" || r.ID != "HTTP://nexus.example.com/repo" {
		t.Errorf("got %+v, %v", r, err)
	}
	if r, err := Repository("HTTPS://repo1.maven.org/maven2/"); r != model.MavenCentral || err != nil {
		t.Errorf("central: %+v, %v", r, err)
	}
}
