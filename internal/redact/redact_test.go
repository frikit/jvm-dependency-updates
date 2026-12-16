package redact

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:p@host/x", "https://host/x"},
		{"https://tok@host/x", "https://host/x"},
		// A password with an unencoded /, ?, # or @ goes whole.
		{"https://u:pa/ss@host/x", "https://host/x"},
		{"https://u:12/34@host:8443/m2", "https://host:8443/m2"},
		{"https://AbC/dEf+==@host/m2", "https://host/m2"},
		{"https://u:p?w#x@host/m2", "https://host/m2"},
		{"https://u:p@ss/w@host/m2", "https://host/m2"},
		// An @ in a path or query reads as the end of userinfo too.
		{"https://host/path@v2", "https://v2"},
		{"https://host/path%40v2", "https://host/path%40v2"},
		// Each URL ends at whitespace, a quote or an angle bracket.
		{"see https://u:p@host and mail a@b.example", "see https://host and mail a@b.example"},
		{`'https://a@h1' "http://b@h2" <ftp://c@h3> ` + "`s3://d@h4`", `'https://h1' "http://h2" <ftp://h3> ` + "`s3://h4`"},
		{"mvn:https://u:p@host:8443/m2:g:a", "mvn:https://host:8443/m2:g:a"},
		{"git+ssh://git@github.com:x/y", "git+ssh://github.com:x/y"},
		{"https://host/x", "https://host/x"},
		{"user@host", "user@host"},
		// Text leaves // without a scheme alone: Bazel labels start with it.
		{"//app:lib,@maven//:guava", "//app:lib,@maven//:guava"},
		{"see //tok@host", "see //tok@host"},
		{"", ""},
	} {
		if got := Text(tc.in); got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if HasUserinfo(tc.want) {
			t.Errorf("HasUserinfo(%q)", tc.want)
		}
	}
}

func TestURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:p@host/x?q=1", "https://host/x?q=1"},
		{"https://u:p%2Fq@host/x", "https://host/x"},
		// net/url reads host "u" and port "12"; the rest is still userinfo.
		{"https://u:12/34@host/x", "https://host/x"},
		// net/url rejects the port "pa": redacted as text.
		{"https://u:pa/ss@host/x", "https://host/x"},
		{"https://u:p@ss/w@host/x", "https://host/x"},
		{"https://u:p@host:port/m2", "https://host:port/m2"},
		// A whole scheme-relative URL loses its userinfo.
		{"//u:p%@host/x", "//host/x"},
		{"//@A://%@0", "//0"},
		{"//app:lib,@maven//:guava", "//maven//:guava"},
		// The fragment holds the rest of the password for net/url.
		{"https://u:@#secret@host/x", "https://host/x"},
		{"a://u:@#secret@0", "a://0"},
		// Without userinfo the URL is kept as written.
		{"${REPO_URL}", "${REPO_URL}"},
		{"https://host/a b", "https://host/a b"},
		// Quotes and spaces do not end a whole URL.
		{"https://u:p'w x@host/x", "https://host/x"},
		{"//'@//'@0#@'@//'@0", "//0"},
		{"mvn:https://u:p@h/m2:g:a", "mvn:https://h/m2:g:a"},
		{"file:///C:/m2", "file:///C:/m2"},
	} {
		got := URL(tc.in)
		if got != tc.want || URLHasUserinfo(got) {
			t.Errorf("URL(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if u, err := url.Parse(got); err == nil && u.User != nil {
			t.Errorf("URL(%q) = %q: net/url reads userinfo %q", tc.in, got, u.User)
		}
	}
}

func TestRepository(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:p@nexus.example.com/m2/", "https://nexus.example.com/m2/"},
		{" https://tok@nexus.example.com:8443/m2 ", "https://nexus.example.com:8443/m2"},
		{"https://u:p@ss@nexus.example.com/m2", "https://nexus.example.com/m2"},
		// An @ after a dotted host without a port stays in the path or query.
		{"https://nexus.example.com/path@v2", "https://nexus.example.com/path@v2"},
		{"https://nexus.example.com/m2?q=a@b#c@d", "https://nexus.example.com/m2?q=a@b#c@d"},
		{"http://10.0.0.1/m2@v2", "http://10.0.0.1/m2@v2"},
		{"http://[::1]/m2@v2", "http://[::1]/m2@v2"},
		{"https://nexus/m2", "https://nexus/m2"},
		{"https://host/path@v2", "https://host/path@v2"},
		// The remedies the refusal names: a percent-encoded password, or @.
		{"https://u:12%2FZq9@host.example/m2", "https://host.example/m2"},
		{"https://nexus.example.com:8443/m2%40v2", "https://nexus.example.com:8443/m2%40v2"},
		// Known gap: a token with a / and no colon reads as a valid host and
		// a path, and is kept.
		{"https://first.last/tok@host.example", "https://first.last/tok@host.example"},
		{"file:///home/me/.m2/repository", "file:///home/me/.m2/repository"},
		{"ivy2Local", "ivy2Local"},
	} {
		u, err := Repository(tc.in)
		if err != nil || u.String() != tc.want {
			t.Errorf("Repository(%q) = %v, %v, want %s", tc.in, u, err, tc.want)
		}
	}
	for _, in := range []string{
		"https://u:12/Zq9@nexus.example.com/m2",
		"https://u:Zq9/x@nexus.example.com/m2",
		"https://u:Zq9?x@nexus.example.com/m2",
		"https://u:12#Zq9@nexus.example.com/m2",
		"https://u:Zq9%zz@nexus.example.com/m2",
		"https://first.last:12/Zq9@nexus.example.com/m2",
		// Refused though no password moved the host: an @ after a host
		// with a port cannot be told apart from https://user:12/pass@host.
		"https://nexus.example.com:8443/m2@v2",
		// No host, or userinfo and an @ after the host.
		"mvn:https://u:Zq9@host/m2:g:a",
		"A://u:@#Zq9@0",
		"//::A://u:0Zq9@0",
		"http://[::1]:/Zq9@host.example",
		"//.# A://u:Zq9@0",
		"https://a..b/Zq9@host.example",
		"https://a'b/Zq9@host.example",
		"https://a.example/m2#see:https://u:Zq9@host.example",
		"file:///home/me/.m2@x/repository",
		"https://u:@nexus.example.com#Zq9@host.example",
	} {
		u, err := Repository(in)
		if !Refused(err) || u != nil || strings.Contains(err.Error(), "Zq9") ||
			!strings.Contains(err.Error(), "is not searched") || !strings.Contains(err.Error(), "JVMUP_REPO_") {
			t.Errorf("Repository(%q) = %v, %v", in, u, err)
		}
	}
	// Other parse errors are not refusals, and quote no URL.
	if _, err := Repository("http://[::1"); err == nil || Refused(err) || strings.Contains(err.Error(), "::1") {
		t.Errorf("got %v", err)
	}
	if Refused(nil) || Refused(errors.New("x")) {
		t.Error("Refused")
	}
}

// FuzzRedact checks that a secret written as userinfo never survives Text or
// URL, whatever the characters around it, that Text is idempotent, and that
// net/url never finds userinfo in what URL returns.
func FuzzRedact(f *testing.F) {
	for _, s := range [][3]string{
		{"https://", "user", "host/x"},
		{"see http://", "a/b?c#d@e", "host:8443/m2 and more"},
		{"mvn:https://", "", "host/m2:g:a"},
		{"'s3://", "x", "bucket/path@v2'"},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, before, pass, after string) {
		// Whatever the string, net/url finds no userinfo in what URL returns.
		for _, in := range []string{before + pass + after, before + "@" + after, pass} {
			if u, err := url.Parse(URL(in)); err == nil && u.User != nil {
				t.Fatalf("URL(%q) = %q: net/url reads userinfo %q", in, URL(in), u.User)
			}
			if u, err := Repository(in); err == nil && u.User != nil || Refused(err) && HasUserinfo(err.Error()) {
				t.Fatalf("Repository(%q) = %v, %v", in, u, err)
			}
		}
		const marker = "S3CR3T"
		if strings.ContainsAny(pass, " \t\n\r\f\v\"'`<>") || strings.Contains(before+after, marker) ||
			!strings.HasSuffix(before, "://") || len(before) < 4 {
			t.Skip()
		}
		scheme := before[:len(before)-3]
		if i := strings.LastIndexAny(scheme, " \t\n\r\f\v\"'`<>:"); i >= 0 {
			scheme = scheme[i+1:]
		}
		if scheme == "" || !(scheme[0] >= 'a' && scheme[0] <= 'z' || scheme[0] >= 'A' && scheme[0] <= 'Z') ||
			strings.IndexFunc(scheme, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '.' || r == '-')
			}) >= 0 {
			t.Skip()
		}
		s := before + "u:" + pass + marker + "@" + after
		for name, got := range map[string]string{"Text": Text(s), "URL": URL(s)} {
			if strings.Contains(got, marker) {
				t.Fatalf("%s(%q) = %q keeps the secret", name, s, got)
			}
		}
		// Repository keeps the secret neither in the URL nor in its error.
		if u, err := Repository(s); err != nil && strings.Contains(err.Error(), marker) ||
			err == nil && (u.User != nil || strings.Contains(u.String(), marker)) {
			t.Fatalf("Repository(%q) = %v, %v", s, u, err)
		}
		for _, in := range []string{s, before + after} {
			r := Text(in)
			if again := Text(r); again != r {
				t.Fatalf("Text(%q) = %q, but Text of that is %q", in, r, again)
			}
			if HasUserinfo(r) {
				t.Fatalf("Text(%q) = %q still has userinfo", in, r)
			}
		}
	})
}

// SplitUserinfo finds the user information net/url reads and keeps the rest
// of the URL as written.
func TestSplitUserinfo(t *testing.T) {
	for _, tc := range []struct {
		in, bare, user, pass string
		ok                   bool
	}{
		{"https://u%40x:p%2Fy@host/m2", "https://host/m2", "u%40x", "p%2Fy", true},
		{"https://u:p@ss@host/m2?q=a@b#f@g", "https://host/m2?q=a@b#f@g", "u", "p@ss", true},
		{"https://user@host", "https://host", "user", "", true},
		{"https://u:a:b@host:8443", "https://host:8443", "u", "a:b", true},
		{"//tok@host/m2", "//host/m2", "tok", "", true},
		{"HTTP://@host/", "HTTP://host/", "", "", true},
		{"https://host/m2@x", "https://host/m2@x", "", "", false},
		{"https://host?u@x", "https://host?u@x", "", "", false},
		{"mvn:https://u@host/m2", "mvn:https://u@host/m2", "", "", false},
		{"1x://u@host", "1x://u@host", "", "", false},
		{"host/u@x", "host/u@x", "", "", false},
	} {
		bare, user, pass, ok := SplitUserinfo(tc.in)
		if bare != tc.bare || user != tc.user || pass != tc.pass || ok != tc.ok {
			t.Errorf("SplitUserinfo(%q) = %q %q %q %v", tc.in, bare, user, pass, ok)
		}
		// net/url agrees on what is user information.
		if u, err := url.Parse(tc.in); err == nil && (u.User != nil) != tc.ok {
			t.Errorf("%q: net/url reads user information %v", tc.in, u.User)
		}
	}
}
