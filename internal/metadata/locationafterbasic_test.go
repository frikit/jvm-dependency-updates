package metadata

import (
	"encoding/base64"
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

// basicBytes is the Basic authentication header of the exact bytes s.
func basicBytes(s string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(s))
}

// afterBasicServers are two repositories: a redirects each of its paths
// below to a Location with userinfo, b and a answer /auth/ with a 401
// that asks for Basic authentication and /bearer/ with one that asks for
// Bearer, unless the request has an Authorization; sent lists the
// Authorization of each request that was not redirected, by host.
func afterBasicServers(t *testing.T) (a, b *httptest.Server, sent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	var aHost, bHost string
	handler := func(w http.ResponseWriter, r *http.Request) {
		for prefix, loc := range map[string]string{
			"/tok/":    "http://tok151x@" + aHost + "/auth/",
			"/pw/":     "http://user151:pass151x@" + aHost + "/auth/",
			"/esc/":    "http://u%40x151:p%C3%A9151x@" + aHost + "/auth/",
			"/other/":  "http://tok151x@" + bHost + "/auth/",
			"/bearer/": "http://tok151x@" + aHost + "/ask-bearer/",
			"/open/":   "http://tok151x@" + aHost + "/real/",
		} {
			if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok && r.Host == aHost {
				w.Header()["Location"] = []string{loc + rest}
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		auth := r.Header.Get("Authorization")
		mu.Lock()
		name := "a"
		if r.Host == bHost {
			name = "b"
		}
		got = append(got, name+" "+auth)
		mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/auth/") && auth == "":
			w.Header().Set("WWW-Authenticate", `Basic realm="r151"`)
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasPrefix(r.URL.Path, "/ask-bearer/") && auth == "":
			w.Header().Set("WWW-Authenticate", `Bearer realm="r151"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			fmt.Fprint(w, fixture)
		}
	}
	a = httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(a.Close)
	b = httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(b.Close)
	aHost, bHost = strings.TrimPrefix(a.URL, "http://"), strings.TrimPrefix(b.URL, "http://")
	return a, b, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// The userinfo of a redirect's Location goes only after a 401 that asks
// for Basic authentication, from the host and port the Location names, as
// Apache HttpClient decodes it (java.net.URI: the header's bytes as
// ISO-8859-1, percent escapes as UTF-8), with null for a missing password,
// in the tool's charset: observed with Maven 3.8.8 and 3.10.3 and Gradle
// 9.9.4 against a logging server. Ivy, the JDK's clients and tools not
// measured on other clients never send it (#151).
func TestLocationUserinfoAfterBasic(t *testing.T) {
	clearProxyEnv(t)
	for _, tc := range []struct {
		tool, version, path string
		client              string
		// sent is the Authorization of each request that was not
		// redirected; ok says the lookup succeeds.
		sent []string
		ok   bool
	}{
		{tool: "maven", version: "3.10.3", path: "/tok/", sent: []string{"a ", "a " + basicBytes("tok151x:null")}, ok: true},
		{tool: "maven", version: "3.8.8", path: "/tok/", sent: []string{"a ", "a " + basicBytes("tok151x:null")}, ok: true},
		{tool: "gradle", version: "9.9.4", path: "/tok/", sent: []string{"a ", "a " + basicBytes("tok151x:null")}, ok: true},
		{tool: "maven", version: "3.10.3", path: "/pw/", sent: []string{"a ", "a " + basicBytes("user151:pass151x")}, ok: true},
		// Percent escapes decoded, é in the tool's charset: ISO-8859-1,
		// UTF-8 (Wagon), US-ASCII (Gradle).
		{tool: "maven", version: "3.10.3", path: "/esc/", sent: []string{"a ", "a " + basicBytes("u@x151:p\xe9151x")}, ok: true},
		{tool: "maven", version: "3.8.8", path: "/esc/", sent: []string{"a ", "a " + basicBytes("u@x151:p\xc3\xa9151x")}, ok: true},
		{tool: "gradle", version: "9.9.4", path: "/esc/", sent: []string{"a ", "a " + basicBytes("u@x151:p?151x")}, ok: true},
		// To the host the Location names.
		{tool: "maven", version: "3.10.3", path: "/other/", sent: []string{"b ", "b " + basicBytes("tok151x:null")}, ok: true},
		// Not without a 401, nor after one that asks for another scheme.
		{tool: "maven", version: "3.10.3", path: "/open/", sent: []string{"a "}, ok: true},
		{tool: "maven", version: "3.10.3", path: "/bearer/", sent: []string{"a "}},
		// The same Apache HttpClient, not measured.
		{tool: "leiningen", path: "/tok/", sent: []string{"a ", "a " + basicBytes("tok151x:null")}, ok: true},
		// Ivy over the JDK and over HttpClient, the JDK's HttpClient
		// (JeKa), and a tool not measured: never.
		{tool: "ant", path: "/tok/", client: model.ClientIvy, sent: []string{"a "}},
		{tool: "ant", path: "/tok/", client: model.ClientIvyHTTPClient, sent: []string{"a "}},
		{tool: "scripts", path: "/tok/", client: model.ClientIvyHTTPClient, sent: []string{"a "}},
		{tool: "jeka", path: "/tok/", sent: []string{"a "}},
		{tool: "bld", path: "/tok/", sent: []string{"a "}},
	} {
		t.Run(tc.tool+tc.version+tc.client+tc.path, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			a, _, sent := afterBasicServers(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL + tc.path, Client: tc.client}, "g", "a")
			got := sent()
			if !slices.Equal(got, tc.sent) {
				t.Errorf("sent %q, want %q", got, tc.sent)
			}
			if tc.ok && (err != nil || len(vs) == 0) {
				t.Errorf("versions %v, error %v", vs, err)
			}
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), "HTTP 401")) {
				t.Errorf("versions %v, error %v; want the 401", vs, err)
			}
			for _, s := range got {
				if _, auth, _ := strings.Cut(s, " "); auth != "" && redact.Text(auth) != "Basic ***" {
					t.Errorf("sent %q, shown as %q", auth, redact.Text(auth))
				}
			}
		})
	}
}

// The repository's own credentials go on to its host, the same host and
// port as the Location's, and the Location's userinfo waits for a 401 there
// (observed with Maven 3.10.3 and Gradle 9.9.4); to another host they do
// not go, and the Location's answers its 401.
func TestLocationUserinfoAndRepositoryCredentials(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "repoUser")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "repoPass151")
	repo := basicBytes("repoUser:repoPass151")
	for _, tc := range []struct {
		tool, version, path string
		sent                []string
	}{
		{"maven", "3.10.3", "/tok/", []string{"a " + repo}},
		{"gradle", "9.9.4", "/tok/", []string{"a " + repo}},
		{"maven", "3.10.3", "/other/", []string{"b ", "b " + basicBytes("tok151x:null")}},
		{"gradle", "9.9.4", "/other/", []string{"b ", "b " + basicBytes("tok151x:null")}},
	} {
		t.Run(tc.tool+tc.path, func(t *testing.T) {
			a, _, sent := afterBasicServers(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL + tc.path}, "g", "a")
			if got := sent(); !slices.Equal(got, tc.sent) || err != nil || len(vs) == 0 {
				t.Errorf("sent %q, versions %v, error %v; want %q", got, vs, err, tc.sent)
			}
		})
	}
}

func TestLocationUserinfoDecoding(t *testing.T) {
	for _, tc := range []struct {
		loc, user, pass string
		ok              bool
	}{
		{"http://tok@h/x", "tok", "null", true},
		{"http://tok:@h/x", "tok", "", true},
		{"http://u:p:q@h/x", "u", "p:q", true},
		// Decoded, then split.
		{"http://u%3Ax:p@h/x", "u", "x:p", true},
		{"http://u:%C3%A9@h/x", "u", "é", true},
		// A malformed sequence is U+FFFD.
		{"http://u:%C3@h/x", "u", "\ufffd", true},
		{"//tok@h/x", "tok", "null", true},
		{"http://h/x", "", "", false},
	} {
		to, err := url.Parse(tc.loc)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := locationUserinfo(to, tc.loc)
		if ok != tc.ok || got.Username != tc.user || got.Password != tc.pass {
			t.Errorf("%q: %q %q %v", tc.loc, got.Username, got.Password, ok)
		}
	}
}
