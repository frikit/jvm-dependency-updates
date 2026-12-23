package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The redirect options of maven-resolver's native transport, as each
// Maven reads them (observed with Maven 3.9.9, 3.9.16, 3.10.0, 3.10.1,
// 3.10.3 and 4.0.0-rc-7 through a logging server) (#167).
func TestResolverRedirectOptions(t *testing.T) {
	isolateMaven(t)
	// target answers; other is another port of the same host.
	var targetAsked, otherAsked atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/hop/") {
			http.Redirect(w, r, strings.TrimPrefix(r.URL.Path, "/hop"), http.StatusFound)
			return
		}
		targetAsked.Add(1)
		fmt.Fprint(w, fixture)
	}))
	defer target.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherAsked.Add(1)
		fmt.Fprint(w, fixture)
	}))
	defer other.Close()
	for _, tc := range []struct {
		name, version, opts string
		// elsewhere redirects to the other server, else to the same one.
		elsewhere bool
		// query: the repository's URL has a query.
		query bool
		err   string
	}{
		{name: "redirectMode NONE", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=NONE", err: "Maven follows none"},
		{name: "redirectMode none, for the repository", version: "3.10.1", opts: "-Daether.transport.http.redirectMode.corp=none -Daether.transport.http.redirectMode=ANY", err: "Maven follows none"},
		{name: "redirectMode for another repository", version: "3.10.3", opts: "-Daether.transport.http.redirectMode.other=NONE"},
		{name: "redirectMode is new in 3.10.1", version: "3.10.0", opts: "-Daether.transport.http.redirectMode=NONE"},
		{name: "redirectMode is new after rc-7", version: "4.0.0-rc-7", opts: "-Daether.transport.http.redirectMode=NONE"},
		{name: "redirectMode SAME_AUTHORITY to the same host and port", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=same_authority"},
		{name: "redirectMode SAME_AUTHORITY to another port", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=SAME_AUTHORITY", elsewhere: true, err: "only to the repository's own host and port"},
		{name: "redirectMode ANY", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=ANY", elsewhere: true},
		{name: "an unknown redirectMode reads nothing", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=bogus", err: "with this aether.transport.http.redirectMode, which is not NONE, SAME_AUTHORITY or ANY"},
		{name: "followRedirects false", version: "3.10.3", opts: "-Daether.transport.apache.followRedirects=FALSE", err: "Maven follows none"},
		{name: "followRedirects yes is false", version: "3.10.3", opts: "-Daether.transport.apache.followRedirects.corp=yes -Daether.transport.apache.followRedirects=true", err: "Maven follows none"},
		{name: "redirectMode wins over followRedirects", version: "3.10.3", opts: "-Daether.transport.apache.followRedirects=false -Daether.transport.http.redirectMode=ANY"},
		{name: "followRedirects in 3.10.0", version: "3.10.0", opts: "-Daether.transport.apache.followRedirects=false", err: "Maven follows none"},
		{name: "followRedirects in rc-7", version: "4.0.0-rc-7", opts: "-Daether.transport.apache.followRedirects=false", err: "Maven follows none"},
		{name: "followRedirects in rc-5's Apache transport", version: "4.0.0-rc-5", opts: "-Daether.transport.apache.followRedirects=false -Dmaven.resolver.transport=apache", err: "Maven follows none"},
		{name: "followRedirects in 3.9.16", version: "3.9.16", opts: "-Daether.connector.http.followRedirects=false", err: "Maven follows none"},
		{name: "3.9.16 reads no 3.10 name", version: "3.9.16", opts: "-Daether.transport.apache.followRedirects=false"},
		{name: "followRedirects is new in 3.9.10", version: "3.9.9", opts: "-Daether.connector.http.followRedirects=false"},
		{name: "Wagon follows", version: "3.9.16", opts: "-Daether.connector.http.followRedirects=false -Dmaven.resolver.transport=wagon"},
		// A repository URL with a query is read with Wagon (#153).
		{name: "Wagon reads a query", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=NONE", query: true},
		{name: "Wagon reads a query, an unknown redirectMode", version: "3.10.3", opts: "-Daether.transport.http.redirectMode=bogus", query: true},
		// rc-5's JDK transport reads none of them.
		{name: "the JDK transport follows", version: "4.0.0-rc-5", opts: "-Daether.transport.apache.followRedirects=false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targetAsked.Store(0)
			otherAsked.Store(0)
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mvn/maven.config": strings.ReplaceAll(tc.opts, " ", "\n") + "\n"})
			repo := target.URL + "/hop/m2/"
			if tc.elsewhere {
				repo = target.URL + "/away/m2/"
			}
			srv := target
			if tc.elsewhere {
				// The repository redirects to the other server.
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
				}))
				defer srv.Close()
				repo = srv.URL + "/m2/"
			}
			if tc.query {
				repo += "?x=1"
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repo}, "g", "a")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("error %v, want %q", err, tc.err)
			}
			asked := targetAsked.Load() + otherAsked.Load()
			if tc.err == "" && asked != 1 || tc.err != "" && asked != 0 {
				t.Errorf("the redirect target was asked %d times", asked)
			}
		})
	}
}

// A redirect from https to http: maven-resolver 2.0.23 and later refuse it
// unless followInsecureRedirect(s) (observed over TLS with Maven 3.10.0,
// 3.10.3 and 4.0.0-rc-7; 3.9.16 follows it) (#167).
func TestResolverInsecureRedirects(t *testing.T) {
	isolateMaven(t)
	var asked atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); fmt.Fprint(w, fixture) }))
	defer plain.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	defer origin.Close()
	for _, tc := range []struct {
		version, opts string
		follows       bool
		query         string
	}{
		// Wagon reads a repository URL with a query, and follows.
		{"3.10.3", "", true, "?x=1"},
		{"3.10.3", "", false, ""},
		{"3.10.3", "-Daether.transport.http.followInsecureRedirect=true", true, ""},
		{"3.10.3", "-Daether.transport.apache.followInsecureRedirects=true", true, ""},
		{"3.10.3", "-Daether.transport.http.followInsecureRedirect.corp=false -Daether.transport.apache.followInsecureRedirects=true", false, ""},
		{"3.10.0", "", false, ""},
		{"3.10.0", "-Daether.transport.apache.followInsecureRedirects.corp=true", true, ""},
		{"3.10.0", "-Daether.transport.http.followInsecureRedirect=true", false, ""},
		{"4.0.0-rc-7", "", false, ""},
		{"3.9.16", "", true, ""},
		{"", "", false, ""},
	} {
		t.Run(tc.version+" "+tc.opts+tc.query, func(t *testing.T) {
			asked.Store(0)
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mvn/maven.config": strings.ReplaceAll(tc.opts, " ", "\n") + "\n"})
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			trust(c, origin)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/" + tc.query}, "g", "a")
			if tc.follows != (err == nil) || tc.follows != (asked.Load() == 1) {
				t.Errorf("error %v, http asked %d times", err, asked.Load())
			}
			if !tc.follows && err != nil && !strings.Contains(err.Error(), "from https to http") {
				t.Errorf("error %v", err)
			}
		})
	}
}

// JBang (maven-resolver 2.0.26) does not follow a redirect from https to
// http (observed with JBang 0.145.0 for #167), while Kotlin scripts
// (resolver 1.9.27) do; the scripts exporter marks JBang's repositories
// (#181).
func TestJBangInsecureRedirects(t *testing.T) {
	var asked atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); fmt.Fprint(w, fixture) }))
	defer plain.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	defer origin.Close()
	for _, client := range []string{"", model.ClientJBang} {
		asked.Store(0)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scripts"})
		trust(c, origin)
		_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/", Client: client}, "g", "a")
		follows := client == ""
		if follows != (err == nil) || follows != (asked.Load() == 1) {
			t.Errorf("client %q: error %v, http asked %d times", client, err, asked.Load())
		}
		if !follows && (err == nil || !strings.Contains(err.Error(), "JBang does not follow a redirect from https to http")) {
			t.Errorf("client %q: error %v", client, err)
		}
	}
}

func TestSameAuthority(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"https://Repo.Example/m2", "https://repo.example:443/x", true},
		{"http://repo.example/m2", "http://repo.example:80/x", true},
		{"http://repo.example/m2", "https://repo.example/x", false},
		{"https://repo.example:8443/m2", "https://repo.example:8444/m2", false},
		{"https://u:p@repo.example/m2", "https://repo.example/m2", false},
		{"https://u:p@repo.example/m2", "https://U:P@repo.example/x", true},
		{"https://repo.example/m2", "https://cdn.example/m2", false},
	} {
		a, _ := url.Parse(tc.a)
		b, _ := url.Parse(tc.b)
		if got := sameAuthority(a, b); got != tc.same {
			t.Errorf("%s %s: %v", tc.a, tc.b, got)
		}
	}
}

// redirectMode=SAME_AUTHORITY compares the userinfo the repository's URL
// was written with, which the exporter moved to the build's credentials:
// an absolute Location to the same host and port without it is refused, a
// relative one keeps it (observed with Maven 3.10.3 through a logging
// server) (#167).
func TestSameAuthorityWithWrittenUserinfo(t *testing.T) {
	isolateMaven(t)
	var asked atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/abs/"):
			http.Redirect(w, r, srv.URL+"/x/"+strings.TrimPrefix(r.URL.Path, "/abs/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/rel/"):
			http.Redirect(w, r, "/x/"+strings.TrimPrefix(r.URL.Path, "/rel/"), http.StatusFound)
		default:
			asked.Add(1)
			fmt.Fprint(w, fixture)
		}
	}))
	defer srv.Close()
	for _, tc := range []struct {
		path    string
		follows bool
	}{{"abs", false}, {"rel", true}} {
		asked.Store(0)
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Daether.transport.http.redirectMode=SAME_AUTHORITY\n"})
		repoURL := srv.URL + "/" + tc.path + "/m2/"
		build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "u", Password: "p%40", FromURL: repoURL, Source: "the repository URL"}}}
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: "3.10.3", Build: build})
		_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repoURL, URLUserinfo: true}, "g", "a")
		if tc.follows != (err == nil) || tc.follows != (asked.Load() == 1) {
			t.Errorf("%s: error %v, target asked %d times", tc.path, err, asked.Load())
		}
		if !tc.follows && (err == nil || !strings.Contains(err.Error(), "SAME_AUTHORITY")) {
			t.Errorf("%s: error %v", tc.path, err)
		}
	}
}
