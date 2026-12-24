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
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// Maven's AuthCache and the repository's own credentials (observed with
// Maven 3.8.8, 3.9.11 and 3.10.3 against a logging server) (#176). Maven
// sends them after the repository's 401
// (TestLocationUserinfoAndServerCredentials); jvmup sends JVMUP_REPO_<ID>_*,
// which Maven does not know, with the first request, and cannot tell
// whether the repository would have asked: their answer fills no cache, and
// on a redirect to the same host they stay, and the userinfo answers a 401
// to them there (TestLocationUserinfoAndOtherCredentials). With
// preemptiveAuth they go at once and put the host in the cache: on a
// redirect to the same host a Location's userinfo takes their place, and a
// later Location's userinfo for that host goes with the first request, for
// the whole build in 3.9 and for that repository in 3.10. Maven 3.8 keeps
// nothing.
func TestLocationUserinfoOwnAndAuthCache(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	own, tok := basicBytes("own:ownsecret"), basicBytes("tok:pw")
	kept := []string{
		"a /r1/sh/a/maven-metadata.xml " + own, "a /auth/sh/a/maven-metadata.xml " + own,
		"a /r1/sh/b/maven-metadata.xml " + own, "a /auth/sh/b/maven-metadata.xml " + own,
		"b /rb/x/a/maven-metadata.xml " + own,
		"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
	}
	for _, tc := range []struct {
		version, config string
		want            []string
	}{
		{"3.10.3", "", kept},
		{"3.9.11", "", kept},
		{"3.8.8", "", kept},
		{"3.10.3", "-Daether.transport.http.preemptiveAuth=true", []string{
			"a /r1/sh/a/maven-metadata.xml " + own, "a /auth/sh/a/maven-metadata.xml " + tok,
			"a /r1/sh/b/maven-metadata.xml " + own, "a /auth/sh/b/maven-metadata.xml " + tok,
			"b /rb/x/a/maven-metadata.xml " + own,
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
		}},
		{"3.9.11", "-Daether.connector.http.preemptiveAuth=true", []string{
			"a /r1/sh/a/maven-metadata.xml " + own, "a /auth/sh/a/maven-metadata.xml " + tok,
			"a /r1/sh/b/maven-metadata.xml " + own, "a /auth/sh/b/maven-metadata.xml " + tok,
			"b /rb/x/a/maven-metadata.xml " + own,
			"b /auth/p/a/maven-metadata.xml " + tok,
		}},
	} {
		t.Run(tc.version+tc.config, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			for _, id := range []string{"R1", "RB"} {
				t.Setenv("JVMUP_REPO_"+id+"_USERNAME", "own")
				t.Setenv("JVMUP_REPO_"+id+"_PASSWORD", "ownsecret")
			}
			unsetRepoEnv(t, "r2")
			h.seen("")
			project := t.TempDir()
			if tc.config != "" {
				writeFile(t, project+"/.mvn/maven.config", tc.config+"\n")
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: project, Tool: "maven", ToolVersion: tc.version})
			for _, l := range []struct {
				repo            model.Repository
				group, artifact string
			}{
				{model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}, "sh", "a"},
				{model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}, "sh", "b"},
				{model.Repository{ID: "rb", URL: h.b.URL + "/rb/"}, "x", "a"},
				{model.Repository{ID: "r2", URL: h.a.URL + "/r2/"}, "p", "a"},
			} {
				if _, err := c.Versions(t.Context(), l.repo, l.group, l.artifact); err != nil && !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("%v: %v", l, err)
				}
			}
			var got []string
			for _, r := range h.seen("") {
				if !strings.HasPrefix(r, "a /r2/") {
					got = append(got, r)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("requests\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// authCacheServer logs each request as path and Authorization. Below /r/,
// group st redirects to /auth/ on the same host with userinfo stale:pw,
// group hop to /hop2/ with tok:pw and on to /hop3/ without userinfo; any
// other gets the metadata. /auth/ and /hop3/ take only the Authorization
// accept.
func authCacheServer(t *testing.T, accept string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		got = append(got, strings.TrimSpace(r.URL.Path+" "+auth))
		mu.Unlock()
		host := strings.TrimPrefix(srv.URL, "http://")
		switch {
		case strings.HasPrefix(r.URL.Path, "/r/st/"):
			w.Header().Set("Location", "http://stale:pw@"+host+"/auth/"+strings.TrimPrefix(r.URL.Path, "/r/"))
			w.WriteHeader(http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/r/hop/"):
			w.Header().Set("Location", "http://tok:pw@"+host+"/hop2/"+strings.TrimPrefix(r.URL.Path, "/r/"))
			w.WriteHeader(http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/hop2/"):
			w.Header().Set("Location", "/hop3/"+strings.TrimPrefix(r.URL.Path, "/hop2/"))
			w.WriteHeader(http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/auth/"), strings.HasPrefix(r.URL.Path, "/hop3/"):
			if auth != accept {
				w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, fixture)
		default:
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		defer func() { got = nil }()
		return got
	}
}

// A repository that never asks for its own credentials fills no cache with
// them: a later redirect to the same host whose Location has stale
// userinfo does not send that userinfo at once (observed with Maven 3.9.11
// and 3.10.3: nothing goes with the first request there; after its 401
// 3.10.3 sends the own credentials, 3.9.11 the Location's userinfo). jvmup
// sends the own credentials, here JVMUP_REPO_<ID>_*, with the first
// request, as it does to the repository (#176).
func TestLocationUserinfoOwnNotAskedFor(t *testing.T) {
	clearProxyEnv(t)
	own := basicBytes("own:ownsecret")
	for _, version := range []string{"3.9.11", "3.10.3"} {
		t.Run(version, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			t.Setenv("JVMUP_REPO_R_USERNAME", "own")
			t.Setenv("JVMUP_REPO_R_PASSWORD", "ownsecret")
			srv, seen := authCacheServer(t, own)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: version})
			repo := model.Repository{ID: "r", URL: srv.URL + "/r/"}
			for _, g := range []string{"ok", "st"} {
				if _, err := c.Versions(t.Context(), repo, g, "a"); err != nil {
					t.Errorf("%s: %v", g, err)
				}
			}
			want := []string{
				"/r/ok/a/maven-metadata.xml " + own,
				"/r/st/a/maven-metadata.xml " + own,
				"/auth/st/a/maven-metadata.xml " + own,
			}
			if got := seen(); !slices.Equal(got, want) {
				t.Errorf("requests\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// Once a Location's userinfo took the place of the repository's own
// credentials on a redirect to the same host, the next redirect there
// without userinfo sends it again, not the own credentials net/http copies
// from the first request, and a 401 there is its answer (observed with
// Maven 3.9.11 and 3.10.3) (#176).
func TestLocationUserinfoKeptAlongTheChain(t *testing.T) {
	clearProxyEnv(t)
	own, tok := basicBytes("own:ownsecret"), basicBytes("tok:pw")
	for name, accept := range map[string]string{"accepted": tok, "refused": own} {
		t.Run(name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			t.Setenv("JVMUP_REPO_R_USERNAME", "own")
			t.Setenv("JVMUP_REPO_R_PASSWORD", "ownsecret")
			srv, seen := authCacheServer(t, accept)
			project := t.TempDir()
			writeFile(t, project+"/.mvn/maven.config", "-Daether.transport.http.preemptiveAuth=true\n")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: project, Tool: "maven", ToolVersion: "3.10.3"})
			_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/r/"}, "hop", "a")
			want := []string{
				"/r/hop/a/maven-metadata.xml " + own,
				"/hop2/hop/a/maven-metadata.xml " + tok,
				"/hop3/hop/a/maven-metadata.xml " + tok,
			}
			if got := seen(); !slices.Equal(got, want) {
				t.Errorf("requests\n%q\nwant\n%q", got, want)
			}
			switch {
			case accept == tok && err != nil:
				t.Errorf("error %v", err)
			case accept == own && (err == nil || !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "the userinfo of a redirect's Location")):
				t.Errorf("error %v; want the 401 to the Location's userinfo", err)
			}
		})
	}
}

// An Authorization header the repository configures is not replaced by a
// Location's userinfo: HttpClient generates none for a request that has
// one (#176).
func TestLocationUserinfoLeavesHeaderAuthorization(t *testing.T) {
	clearProxyEnv(t)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	unsetRepoEnv(t, "r")
	srv, seen := authCacheServer(t, "Bearer t0k")
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>r</id><username>own</username><password>ownsecret</password>` +
		`<configuration><httpHeaders><property><name>Authorization</name><value>Bearer t0k</value></property></httpHeaders></configuration></server></servers></settings>`})
	project := t.TempDir()
	writeFile(t, project+"/.mvn/maven.config", "-Daether.transport.http.preemptiveAuth=true\n")
	c := NewClient(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.10.3"})
	c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/r/"}, "st", "a")
	got := seen()
	if len(got) < 2 {
		t.Fatalf("requests %q", got)
	}
	for _, r := range got {
		if !strings.HasSuffix(r, " Bearer t0k") {
			t.Errorf("request %q; want the configured Authorization", r)
		}
	}
}

// On another host than the repository's, the Location's userinfo that went
// at once to it goes again with the next redirect there without userinfo,
// where net/http sends none (#176).
func TestLocationUserinfoKeptOnAnotherHost(t *testing.T) {
	clearProxyEnv(t)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("JVMUP_REPO_R_USERNAME", "own")
	t.Setenv("JVMUP_REPO_R_PASSWORD", "ownsecret")
	own, tok := basicBytes("own:ownsecret"), basicBytes("tok:pw")
	b, seenB := authCacheServer(t, tok)
	var mu sync.Mutex
	var seenA []string
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenA = append(seenA, strings.TrimSpace(r.URL.Path+" "+r.Header.Get("Authorization")))
		mu.Unlock()
		w.Header().Set("Location", "http://tok:pw@"+strings.TrimPrefix(b.URL, "http://")+"/hop2/"+strings.TrimPrefix(r.URL.Path, "/r/"))
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(a.Close)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.11"})
	repo := model.Repository{ID: "r", URL: a.URL + "/r/"}
	for _, g := range []string{"g1", "g2"} {
		if _, err := c.Versions(t.Context(), repo, g, "a"); err != nil {
			t.Errorf("%s: %v", g, err)
		}
	}
	wantA := []string{"/r/g1/a/maven-metadata.xml " + own, "/r/g2/a/maven-metadata.xml " + own}
	wantB := []string{
		"/hop2/g1/a/maven-metadata.xml", "/hop3/g1/a/maven-metadata.xml", "/hop3/g1/a/maven-metadata.xml " + tok,
		"/hop2/g2/a/maven-metadata.xml " + tok, "/hop3/g2/a/maven-metadata.xml " + tok,
	}
	mu.Lock()
	defer mu.Unlock()
	if gotB := seenB(); !slices.Equal(seenA, wantA) || !slices.Equal(gotB, wantB) {
		t.Errorf("requests\n%q\n%q\nwant\n%q\n%q", seenA, gotB, wantA, wantB)
	}
}
