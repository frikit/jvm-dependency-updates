package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// What java.net.URI parses, as java.net.URI.resolve of the JDK 21 took or
// refused each (#151); bytes beyond US-ASCII are header bytes.
func TestJavaURIParses(t *testing.T) {
	for _, loc := range []string{
		"http://127.0.0.1:abc/real/x", "http:/real/x", "http:real/x", "/real/\xc3\xa9/x", "/real/\xc2\xa1/x",
		"/real/\xff/x", "/real/?q=[x]&p=x", "/real/", "//127.0.0.1:18151/real/x", "///real/x",
		"http://127.0.0.1:18151", "http://127.0.0.1:18151?x", "/real/#frag", "http://[::1]:18151/x",
		"http://a@b@127.0.0.1/x", "HTTP://127.0.0.1/x", "http://[::1%en0]/x", "http://h_ost/x",
		"http://ex%41mple/x", "http://h:80:90/x", "/a?b#c", "?x", "#f", "",
	} {
		if !javaURIParses(loc) {
			t.Errorf("%q refused", loc)
		}
	}
	for _, loc := range []string{
		"/real/a b/x", "/real/a|b/x", "/real/?q=%zz&p=x", "/real/%zz/x", "/real/\xe2\x82\xac/x",
		"/real/[x]/x", `/real/a"b/x`, "http://", "http:", "/real/a`b", "/real/a{b}", `/real/a\b`,
		"/real/#a#b", "/real/a%", "http://ho st/", "http://[::1/x", "1http://x/", ":foo", "/real/a<b>",
		"/real/a^b", "http://[::1%]/x", "http://u%zz@h/x", "http://[x]/x", "http://a[b/x", "mailto:a b",
		"http:x y", "//", "http://h/%", "/real/\xc2\xa0/x", "/real/\x80/x", "/real/a\tb",
	} {
		if javaURIParses(loc) {
			t.Errorf("%q parsed", loc)
		}
	}
}

func TestJavaASCII(t *testing.T) {
	for in, want := range map[string]string{
		"/real/\xc3\xa9/x": "/real/%C3%83%C2%A9/x",
		"/real/\xff/x":     "/real/%C3%BF/x",
		"/a%20b?c":         "/a%20b?c",
	} {
		if got := javaASCII(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// coursier resolves a redirect's Location with java.net.URI and fails the
// download on one it refuses, also where net/url takes it (a space), and
// on one that names a port that is not a number; it takes the 3xx as the
// answer for a Location that does not start with http:// or https://
// once resolved (http:/x); and it asks for the bytes beyond US-ASCII of
// the header percent-encoded as UTF-8, each an ISO-8859-1 character
// (observed with scala-cli 1.20.0 against a local server) (#151).
func TestCoursierLocationAsJava(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for prefix, loc := range map[string]string{
			"/space/":    "/real/a b/",
			"/quote/":    `/real/a"b/`,
			"/euro/":     "/real/\xe2\x82\xac/",
			"/badport/":  "http://127.0.0.1:abc/real/",
			"/noauth/":   "http:/real/",
			"/opaque/":   "http:real/",
			"/brackq/":   "/real/?q=[x]&p=",
			"/eacute/":   "/real/\xc3\xa9/",
			"/userinfo/": "//reader:pw@bad%host/",
			"/atat/":     "http://a@b@" + r.Host + "/real/",
		} {
			if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok {
				w.Header()["Location"] = []string{loc + rest}
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	const unparsable = "metadata request failed: failed to parse the Location header of a redirect"
	for _, tc := range []struct {
		path, err string
		seen      []string
	}{
		{"/space/", unparsable, nil},
		{"/quote/", unparsable, nil},
		{"/euro/", unparsable, nil},
		{"/badport/", unparsable, nil},
		{"/userinfo/", unparsable, nil},
		{"/atat/", "metadata request failed: the Location header of a redirect names no host (more than one @ in its authority)", nil},
		{"/noauth/", "metadata request returned HTTP 302 (redirect not followed: coursier follows only a Location that starts with http://)", nil},
		{"/opaque/", "metadata request returned HTTP 302 (redirect not followed: coursier follows only a Location that starts with http://)", nil},
		{"/brackq/", "", []string{"/real/?q=[x]&p=g/a/maven-metadata.xml"}},
		{"/eacute/", "", []string{"/real/%C3%83%C2%A9/g/a/maven-metadata.xml"}},
	} {
		for _, tool := range []struct{ name, version string }{{"scala-cli", "1.20.0"}, {"sbt", "1.13.2"}} {
			t.Run(tool.name+tc.path, func(t *testing.T) {
				mu.Lock()
				seen = nil
				mu.Unlock()
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version})
				vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + tc.path}, "g", "a")
				mu.Lock()
				got := slices.Clone(seen)
				mu.Unlock()
				if tc.err != "" && (err == nil || err.Error() != tc.err) || tc.err == "" && (err != nil || len(vs) == 0) {
					t.Errorf("versions %v, error %v; want %q", vs, err, tc.err)
				}
				if !slices.Equal(got, tc.seen) {
					t.Errorf("requests %q, want %q", got, tc.seen)
				}
			})
		}
	}
}
