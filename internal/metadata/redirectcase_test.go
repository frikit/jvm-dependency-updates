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

// coursier follows a redirect only when the URL and the Location resolved
// against it start with "http://" or "https://" as written: a Location
// written HTTP:// or HTTPS://, and any redirect from a repository written
// so, gives the 3xx as the answer (observed with scala-cli 1.20.0 and Mill
// 1.1.10). Other tools follow them (#135).
func TestCoursierRedirectSchemeCase(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		base := strings.TrimPrefix(srv.URL, "http://")
		// HTTPS:// and https:// to this plain server: a lookup that follows
		// fails in the TLS handshake, never with the 302.
		for prefix, loc := range map[string]string{"/lower/": "http://" + base + "/real/", "/upper/": "HTTP://" + base + "/real/", "/rel/": "/real/",
			"/tls/": "https://" + base + "/real/", "/upper-tls/": "HTTPS://" + base + "/real/"} {
			if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok {
				http.Redirect(w, r, loc+rest, http.StatusFound)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/real/") {
			fmt.Fprint(w, fixture)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	upper := "HTTP://" + strings.TrimPrefix(srv.URL, "http://")
	for _, tc := range []struct {
		tool, version, repo string
		follows             bool
	}{
		{"scala-cli", "1.20.0", srv.URL + "/lower/", true},
		{"scala-cli", "1.20.0", srv.URL + "/upper/", false},
		{"scala-cli", "1.20.0", srv.URL + "/rel/", true},
		{"scala-cli", "1.20.0", srv.URL + "/upper-tls/", false},
		{"mill", "1.1.10", srv.URL + "/upper-tls/", false},
		{"scala-cli", "1.20.0", upper + "/rel/", false},
		{"mill", "1.1.10", srv.URL + "/upper/", false},
		{"mill", "1.4.1", srv.URL + "/upper/", false},
		{"mill", "1.4.1", upper + "/lower/", false},
		{"sbt", "1.13.2", srv.URL + "/upper/", false},
		{"maven", "3.10.3", srv.URL + "/upper/", true},
		{"gradle", "9.9.4", upper + "/rel/", true},
	} {
		t.Run(tc.tool+" "+tc.version+" "+strings.ReplaceAll(strings.ReplaceAll(tc.repo, srv.URL, "server"), upper, "SERVER"), func(t *testing.T) {
			mu.Lock()
			asked = nil
			mu.Unlock()
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: tc.repo}, "g", "a")
			mu.Lock()
			defer mu.Unlock()
			followed := slices.ContainsFunc(asked, func(p string) bool { return strings.HasPrefix(p, "/real/") })
			if followed != tc.follows {
				t.Fatalf("followed %v, want %v; asked %q", followed, tc.follows, asked)
			}
			if tc.follows && (err != nil || len(vs) == 0) {
				t.Errorf("versions %v, error %v", vs, err)
			}
			// Not followed: the 302 is the answer, from the first request.
			if !tc.follows && (err == nil || !strings.Contains(err.Error(), "HTTP 302") || len(asked) != 1) {
				t.Errorf("versions %v, error %v, asked %q; want the 302", vs, err, asked)
			}
		})
	}
	// The same lookup to https:// follows: it fails at the TLS handshake.
	for _, tool := range []struct{ name, version string }{{"scala-cli", "1.20.0"}, {"mill", "1.1.10"}} {
		t.Run(tool.name+" "+tool.version+" server/tls/", func(t *testing.T) {
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/tls/"}, "g", "a")
			if err == nil || strings.Contains(err.Error(), "HTTP 302") {
				t.Errorf("error %v, want one of the https:// request", err)
			}
		})
	}
}
