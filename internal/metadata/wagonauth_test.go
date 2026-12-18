package metadata

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// wagonRequest is what a test server saw of one request.
type wagonRequest struct {
	path, auth, header string
}

// wagonServer asks for Basic u:p and records each request's path,
// Authorization and X-H header.
func wagonServer(t *testing.T) (*httptest.Server, func() []wagonRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []wagonRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, wagonRequest{r.URL.Path, auth, r.Header.Get("X-H")})
		mu.Unlock()
		if auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p")) {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []wagonRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]wagonRequest(nil), seen...)
	}
}

// Maven's Wagon sends a server's Basic authentication only after a 401,
// for each file, with the server's headers on the first request too,
// unless <httpConfiguration> asks for usePreemptive; and no credentials
// when the password is empty (observed with Maven 3.8.8, 3.9.16 with
// maven.resolver.transport=wagon, and 3.10.3 and 4.0.0-rc-7 for a
// repository whose URL has a query, which they read with Wagon) (#167).
func TestWagonBasicAfter401(t *testing.T) {
	isolateMaven(t)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))
	server := func(conf string) string {
		return `<settings><servers><server><id>corp</id><username>u</username><password>p</password><configuration>` + conf + `</configuration></server></servers></settings>`
	}
	header := `<httpHeaders><property><name>X-H</name><value>v</value></property></httpHeaders>`
	wagon := map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n"}
	for _, tc := range []struct {
		name, version, query, settings string
		project                        map[string]string
		preemptive                     bool
	}{
		{name: "Maven 3.8.8", version: "3.8.8", settings: server(header)},
		{name: "Maven 3.9.16 with Wagon", version: "3.9.16", settings: server(header), project: wagon},
		{name: "Maven 3.10.3, a URL with a query", version: "3.10.3", query: "?x=1", settings: server(header)},
		{name: "Maven 4.0.0-rc-7, a URL with a query", version: "4.0.0-rc-7", query: "?x=1", settings: server(header)},
		{name: "usePreemptive in <all>", version: "3.8.8", preemptive: true,
			settings: server(header + `<httpConfiguration><all><usePreemptive>true</usePreemptive></all></httpConfiguration>`)},
		{name: "usePreemptive in <get>, in any case", version: "3.9.16", project: wagon, preemptive: true,
			settings: server(header + `<httpConfiguration><get><usePreemptive> TRUE </usePreemptive></get></httpConfiguration>`)},
		{name: "usePreemptive in <get> next to <all/>", version: "3.8.8",
			settings: server(header + `<httpConfiguration><all/><get><usePreemptive>true</usePreemptive></get></httpConfiguration>`)},
		{name: "usePreemptive in <all> next to <get>", version: "3.8.8",
			settings: server(header + `<httpConfiguration><all><usePreemptive>true</usePreemptive></all><get><headers/></get></httpConfiguration>`)},
		{name: "usePreemptive for a query repository of Maven 3.10.3", version: "3.10.3", query: "?x=1", preemptive: true,
			settings: server(header + `<httpConfiguration><all><usePreemptive>true</usePreemptive></all></httpConfiguration>`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := wagonServer(t)
			home, dir := t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": tc.settings})
			writeFiles(t, dir, tc.project)
			c := NewClient(Options{HomeDir: home, ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			repo := model.Repository{ID: "corp", URL: srv.URL + "/m2/" + tc.query}
			for _, a := range []string{"a", "b"} {
				if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
					t.Fatalf("%s: %v", a, err)
				}
			}
			var want []wagonRequest
			for _, a := range []string{"a", "b"} {
				path := "/m2/g/" + a + "/maven-metadata.xml"
				if tc.query != "" {
					path = "/m2/"
				}
				if !tc.preemptive {
					want = append(want, wagonRequest{path, "", "v"})
				}
				want = append(want, wagonRequest{path, basic, "v"})
			}
			if got := seen(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("requests\n%v\nwant\n%v", got, want)
			}
		})
	}
}

// Maven's native transport takes no usePreemptive from <httpConfiguration>
// (observed with 3.10.3): it sends as it does without (#167).
func TestNativeTransportIgnoresUsePreemptive(t *testing.T) {
	isolateMaven(t)
	var runs [][]wagonRequest
	for _, conf := range []string{"", `<configuration><httpConfiguration><all><usePreemptive>true</usePreemptive></all></httpConfiguration></configuration>`} {
		srv, seen := wagonServer(t)
		home := t.TempDir()
		writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>u</username><password>p</password>` + conf + `</server></servers></settings>`})
		c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
		if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a"); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, seen())
	}
	if fmt.Sprint(runs[0]) != fmt.Sprint(runs[1]) {
		t.Errorf("requests %v, want %v", runs[1], runs[0])
	}
}

// Wagon sends no Basic authentication for a server without a password,
// where the native transport sends the username alone (observed with
// Maven 3.8.8 and 3.10.3) (#167).
func TestWagonNeedsAPassword(t *testing.T) {
	isolateMaven(t)
	for _, tc := range []struct {
		version string
		sent    bool
	}{{"3.8.8", false}, {"3.10.3", true}} {
		t.Run(tc.version, func(t *testing.T) {
			var mu sync.Mutex
			var auth []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				auth = append(auth, r.Header.Get("Authorization"))
				mu.Unlock()
				w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer srv.Close()
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>u</username></server></servers></settings>`})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
			if err == nil {
				t.Fatal("no error")
			}
			mu.Lock()
			defer mu.Unlock()
			sent := strings.Contains(strings.Join(auth, ","), "Basic")
			if sent != tc.sent {
				t.Errorf("Authorization %q, sent %v, want %v", auth, sent, tc.sent)
			}
			if !tc.sent && !strings.Contains(err.Error(), "Wagon sends a username only with a password") {
				t.Errorf("error %v", err)
			}
		})
	}
}

// Maven 3.10 and 4.0.0-rc-7 read a repository whose URL has a query with
// Wagon, which also sends the server's <httpConfiguration> headers, over
// <httpHeaders> of the same name; their native transport sends only
// <httpHeaders> to the other repositories (observed with 3.10.3 and
// rc-7) (#167).
func TestWagonHeadersForAQueryRepository(t *testing.T) {
	isolateMaven(t)
	const settingsXML = `<settings><servers><server><id>corp</id><configuration>
<httpHeaders><property><name>X-Native</name><value>n</value></property><property><name>X-Both</name><value>native</value></property></httpHeaders>
<httpConfiguration><all><headers><property><name>X-All</name><value>a</value></property><property><name>X-Both</name><value>wagon</value></property></headers></all>
<get><headers><property><name>X-Get</name><value>g</value></property></headers></get></httpConfiguration>
</configuration></server></servers></settings>`
	wagon := map[string]string{"X-Native": "n", "X-Both": "wagon", "X-All": "a", "X-Get": "g"}
	native := map[string]string{"X-Native": "n", "X-Both": "native", "X-All": "", "X-Get": ""}
	for _, tc := range []struct {
		version, query string
		want           map[string]string
	}{
		{"3.10.3", "?x=1", wagon},
		{"3.10.3", "#f", wagon},
		{"4.0.0-rc-7", "?x=1", wagon},
		{"3.10.3", "", native},
		// Maven 3.9's native transport reads the URL itself.
		{"3.9.16", "?x=1", native},
	} {
		t.Run(tc.version+tc.query, func(t *testing.T) {
			s := newHeaderServer(t, func(http.Header) bool { return true })
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": settingsXML})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/m2/" + tc.query}, "g", "a")
			reqs := s.requests()
			if len(reqs) == 0 {
				t.Fatal("no request")
			}
			for name, v := range tc.want {
				if got := reqs[0].Get(name); got != v {
					t.Errorf("%s: got %q, want %q", name, got, v)
				}
			}
		})
	}
}

// Wagon's credentials wait for a 401 that asks for Basic: a repository
// that answers the request without them with a 403, a 401 that does not
// ask for Basic, or a 401 from another origin after a redirect never gets
// them, and jvmup says so rather than "no credentials found" (observed
// with Maven 3.8.8: one request, then "authorization failed ... 403
// Forbidden"). A 404 is "not found", as for Maven, with a warning for the
// run unless the repository answered another such request with a file.
// JVMUP_REPO_<ID>_* are jvmup's own and go with the first request (#167).
func TestWagonHeldCredentialsNotAsked(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))
	settings := `<settings><servers><server><id>corp</id><username>u</username><password>p</password></server></servers></settings>`
	var mu sync.Mutex
	var auths []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/away/"):
			http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
		case r.Header.Get("Authorization") == basic, strings.HasPrefix(r.URL.Path, "/open/g/found/"):
			fmt.Fprint(w, fixture)
		case strings.HasPrefix(r.URL.Path, "/forbidden/"):
			w.WriteHeader(http.StatusForbidden)
		case strings.HasPrefix(r.URL.Path, "/bearer/"):
			w.Header().Set("WWW-Authenticate", `Bearer realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	const held = "credentials from settings.xml server corp were held back: Maven sends them only after a 401 that asks for Basic authentication, and "
	const warning = "repository corp answered HTTP 404 to requests without the credentials from settings.xml server corp, which Maven sends only after a 401 that asks for Basic authentication, and answered no such request with a file"
	for _, tc := range []struct {
		name, path string
		artifacts  []string
		env        bool
		err        string
		warning    bool
	}{
		{name: "403", path: "forbidden", artifacts: []string{"a"}, err: "HTTP 403 (" + held + "the repository answered the request without them with HTTP 403, asking for none)"},
		{name: "a 401 that does not ask for Basic", path: "bearer", artifacts: []string{"a"}, err: "HTTP 401 (credentials from settings.xml server corp not sent: Maven sends them only after a 401 that asks for Basic authentication, and this one does not)"},
		{name: "a 401 from another origin", path: "away", artifacts: []string{"a"}, err: "the 401 came from " + strings.TrimPrefix(other.URL, "http://") + " after a redirect"},
		{name: "404", path: "missing", artifacts: []string{"a"}, warning: true},
		{name: "404 from a repository that reads without credentials", path: "open", artifacts: []string{"a", "found"}},
		{name: "JVMUP_REPO_CORP_*", path: "forbidden", artifacts: []string{"a"}, env: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			auths = nil
			mu.Unlock()
			if tc.env {
				t.Setenv("JVMUP_REPO_CORP_USERNAME", "u")
				t.Setenv("JVMUP_REPO_CORP_PASSWORD", "p")
			}
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": settings})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.8.8"})
			var err error
			for _, a := range tc.artifacts {
				if _, e := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/" + tc.path + "/"}, "g", a); e != nil && err == nil {
					err = e
				}
			}
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), "no credentials found") {
				t.Errorf("error %v", err)
			}
			if got := strings.Contains(strings.Join(c.Warnings(), "\n"), warning); got != tc.warning {
				t.Errorf("warnings %q, want the held 404 one: %v", c.Warnings(), tc.warning)
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.env != slices.Contains(auths, basic) || len(auths) == 0 || tc.env != (auths[0] == basic) {
				t.Errorf("Authorization %q", auths)
			}
		})
	}
}
