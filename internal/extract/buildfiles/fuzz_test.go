package buildfiles

import (
	"net/url"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// FuzzRedact checks that no userinfo survives Redact or Repository.
func FuzzRedact(f *testing.F) {
	for _, s := range []string{
		"https://u:p@host/x", "https://u:p@ss@host:8443/m2:g:a", `"http://tok@x/y" and 'ftp://a@b'`,
		"https://host?q=a@b", "git+ssh://git@github.com:x/y", "mvn:https://u@h/p:g:a:jar:1", "https://u:p/w@host/r",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r := Redact(s)
		if again := Redact(r); again != r {
			t.Fatalf("Redact(%q) = %q, but Redact of that is %q", s, r, again)
		}
		if redact.HasUserinfo(r) {
			t.Fatalf("Redact(%q) = %q still has userinfo", s, r)
		}
		repo, err := Repository(s)
		if err != nil && (!redact.Refused(err) || redact.HasUserinfo(err.Error())) {
			t.Fatalf("Repository(%q): %v", s, err)
		}
		for _, v := range []string{repo.ID, repo.URL} {
			if u, err := url.Parse(v); err == nil && u.User != nil && u.Host != "" {
				t.Fatalf("Repository(%q) = %+v keeps userinfo", s, repo)
			}
		}
	})
}

// FuzzReadINI checks that ReadINI never panics and that every setting it
// returns has a lower-case key and a line inside the input.
func FuzzReadINI(f *testing.F) {
	for _, s := range []string{
		"; comment\n[Plugin \"Java\"]\nMavenRepo = https://a.example.com # note\r\nmavenrepo = \"https://b.example.com\"\n",
		"<file:other.buckconfig>\n[a]\nbare\nk = one \\\n  two\nafter = 1\n",
		"\ufeff[a\n", "[a]\nk = x\\", "[\"q\"]\n=\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		settings, err := ReadINI("f", []byte(s))
		if err != nil {
			if !strings.HasPrefix(err.Error(), "f:") {
				t.Fatalf("error without the file name: %v", err)
			}
			return
		}
		lines := strings.Count(s, "\n") + 1
		for _, x := range settings {
			if x.Line < 1 || x.Line > lines {
				t.Fatalf("setting %+v outside %d lines", x, lines)
			}
			if x.Key != strings.ToLower(x.Key) || x.Key != strings.TrimSpace(x.Key) {
				t.Fatalf("key %q not normalised", x.Key)
			}
		}
	})
}
