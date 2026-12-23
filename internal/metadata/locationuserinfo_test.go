package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// locationServer redirects /tok/ to /real/ through a Location with a
// token as its userinfo, /pw/ through one with a user and password,
// /upper/ through a Location written HTTP:// with a token, and /chal/ to
// /auth/, which asks for Basic credentials; it records the Authorization
// each request to /real/ and /auth/ sent.
func locationServer(t *testing.T) (srv *httptest.Server, sent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var auth []string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := strings.TrimPrefix(srv.URL, "http://")
		for prefix, loc := range map[string]string{
			"/tok/":   "http://tokLoc140@" + base + "/real/",
			"/pw/":    "http://userLoc140:pwLoc140@" + base + "/real/",
			"/upper/": "HTTP://upperTok140@" + base + "/real/",
			"/chal/":  "http://chalTok140@" + base + "/auth/",
		} {
			if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok {
				w.Header().Set("Location", loc+rest)
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/auth/") && r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r140"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), auth...)
	}
}

// The userinfo of a redirect's Location is masked in all output, as the
// Basic authentication net/http sends it as, whether jvmup follows the
// redirect or not (#140).
func TestLocationUserinfoMasked(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct {
		tool, version, path string
		secrets             []string
		// sent is the Authorization the request the redirect led to
		// sent; followed says the redirect was followed.
		sent     string
		followed bool
	}{
		{"maven", "3.10.3", "/tok/", []string{"tokLoc140"}, "Basic " + basicOf("tokLoc140", ""), true},
		{"maven", "3.10.3", "/pw/", []string{"pwLoc140"}, "Basic " + basicOf("userLoc140", "pwLoc140"), true},
		{"gradle", "9.9.4", "/tok/", []string{"tokLoc140"}, "Basic " + basicOf("tokLoc140", ""), true},
		{"scala-cli", "1.20.0", "/tok/", []string{"tokLoc140"}, "", true},
		{"mill", "1.4.1", "/pw/", []string{"pwLoc140"}, "", true},
		// coursier does not follow it.
		{"scala-cli", "1.20.0", "/upper/", []string{"upperTok140"}, "", false},
	} {
		t.Run(tc.tool+tc.path, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			srv, sent := locationServer(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + tc.path}, "g", "a")
			got := sent()
			if tc.followed && (err != nil || len(vs) == 0 || !slices.Equal(got, []string{tc.sent})) {
				t.Errorf("versions %v, error %v, sent %q; want %q", vs, err, got, tc.sent)
			}
			if !tc.followed && (err == nil || !strings.Contains(err.Error(), "HTTP 302") || len(got) != 0) {
				t.Errorf("versions %v, error %v, sent %q; want the 302", vs, err, got)
			}
			for _, s := range tc.secrets {
				if got := redact.Text("denied for " + s); got != "denied for ***" {
					t.Errorf("%s: %q", s, got)
				}
			}
			if tc.path == "/pw/" {
				if got := redact.Text("Basic " + basicOf("userLoc140", "pwLoc140")); got != "Basic ***" {
					t.Errorf("Basic of the Location's user and password: %q", got)
				}
			}
			// Whatever went with the request the redirect led to is masked.
			for _, a := range got {
				if a != "" && redact.Text(a) != "Basic ***" {
					t.Errorf("sent %q, shown as %q", a, redact.Text(a))
				}
			}
		})
	}
}

// A Location net/http cannot parse, here one without a scheme, whose
// userinfo redactURLs does not find, and with a password too short to be
// masked as a secret, is not quoted in the error (#140).
func TestMalformedLocationNotQuoted(t *testing.T) {
	clearProxyEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "//reader:pw@bad%host/path")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	for _, tool := range []struct{ name, version string }{{"maven", "3.10.3"}, {"scala-cli", "1.20.0"}} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version})
		_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2"}, "g", "a")
		if want := "metadata request failed: failed to parse the Location header of a redirect"; err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %q", tool.name, err, want)
		}
	}
}

// coursier never sends the userinfo of a redirect's Location, neither at
// once nor after a 401 (observed with scala-cli 1.20.0 against a local
// server), so jvmup sends none for the tools that resolve with it (#140).
func TestCoursierSendsNoLocationUserinfo(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	for _, tc := range []struct{ tool, version, path string }{
		{"scala-cli", "1.20.0", "/tok/"},
		{"scala-cli", "1.20.0", "/pw/"},
		{"scala-cli", "1.20.0", "/chal/"},
		{"mill", "1.4.1", "/chal/"},
		{"sbt", "1.13.2", "/chal/"},
	} {
		t.Run(tc.tool+tc.path, func(t *testing.T) {
			srv, sent := locationServer(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + tc.path}, "g", "a")
			got := sent()
			if len(got) == 0 {
				t.Fatalf("the redirect was not followed: %v", err)
			}
			for _, a := range got {
				if a != "" {
					t.Errorf("sent %q", a)
				}
			}
			if tc.path == "/chal/" {
				if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("versions %v, error %v; want the 401", vs, err)
				}
			} else if err != nil || len(vs) == 0 {
				t.Errorf("versions %v, error %v", vs, err)
			}
		})
	}
}

// A redirect that coursier does not follow is the answer, and the error
// says why (#140).
func TestUnfollowedRedirectNote(t *testing.T) {
	clearProxyEnv(t)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := strings.TrimPrefix("http://"+r.Host, "http://")
		switch {
		case strings.HasPrefix(r.URL.Path, "/upper/"):
			http.Redirect(w, r, "HTTP://"+base+"/real/"+strings.TrimPrefix(r.URL.Path, "/upper/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/rel/"):
			http.Redirect(w, r, "/real/"+strings.TrimPrefix(r.URL.Path, "/rel/"), http.StatusFound)
		default:
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(plain.Close)
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/real/"+r.URL.Path, http.StatusMovedPermanently)
	}))
	t.Cleanup(tlsSrv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(tlsSrv.Certificate())
	upper := "HTTP://" + strings.TrimPrefix(plain.URL, "http://")
	for i, tc := range []struct{ tool, version, repo, want string }{
		{"scala-cli", "1.20.0", plain.URL + "/upper/", "metadata request returned HTTP 302 (redirect not followed: coursier follows none to a Location whose scheme is not written in lower case (HTTP://))"},
		{"mill", "1.1.10", upper + "/rel/", "metadata request returned HTTP 302 (redirect not followed: coursier follows none from a URL whose scheme is not written in lower case (HTTP://))"},
		{"sbt", "1.13.2", tlsSrv.URL + "/m2/", "metadata request returned HTTP 301 (redirect not followed: coursier follows none from https to http)"},
		{"scala-cli", "1.20.0", tlsSrv.URL + "/m2/", "metadata request returned HTTP 301 (redirect not followed: coursier follows none from https to http)"},
	} {
		t.Run(fmt.Sprint(tc.tool, i), func(t *testing.T) {
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			c.tlsConfig = &tls.Config{RootCAs: pool}
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: tc.repo}, "g", "a")
			if err == nil || err.Error() != tc.want {
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
	// The same for a POM.
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scala-cli", ToolVersion: "1.20.0"})
	_, err := c.pom(t.Context(), model.Repository{ID: "corp", URL: plain.URL + "/upper/"}, "g", "a", "1.0")
	if want := "POM request returned HTTP 302 (redirect not followed: coursier follows none to a Location whose scheme is not written in lower case (HTTP://))"; err == nil || err.Error() != want {
		t.Errorf("POM: error %v, want %q", err, want)
	}
	// A tool that follows the redirect, or one coursier follows, has no
	// note.
	for _, tc := range []struct{ tool, version, repo string }{
		{"maven", "3.10.3", plain.URL + "/upper/"},
		{"scala-cli", "1.20.0", plain.URL + "/rel/"},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
		if vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: tc.repo}, "g", "a"); err != nil || len(vs) == 0 {
			t.Errorf("%s %s: versions %v, error %v", tc.tool, tc.repo, vs, err)
		}
	}
}

func TestUnfollowedNoteOnlyForRedirects(t *testing.T) {
	u, _ := url.Parse("https://a.example/m2/x")
	for _, tc := range []struct {
		status int
		loc    string
		want   bool
	}{
		{http.StatusFound, "http://b.example/x", true},
		{http.StatusFound, "HTTPS://b.example/x", true},
		{http.StatusFound, "https://b.example/x", false},
		{http.StatusMultipleChoices, "http://b.example/x", false},
		{http.StatusFound, "", false},
		{http.StatusFound, "ftp://b.example/x", false},
		{http.StatusFound, "http://[::1", false},
		{http.StatusNotFound, "http://b.example/x", false},
	} {
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{}}
		if tc.loc != "" {
			resp.Header.Set("Location", tc.loc)
		}
		if got := unfollowedNote(resp, u, "https"); (got != "") != tc.want {
			t.Errorf("%d %q: %q", tc.status, tc.loc, got)
		}
	}
}
