package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The tools other than Maven that read repositories with the JDK's
// HttpClient follow as many redirects as its attempt limit allows: JeKa's
// native engine (Redirect.NORMAL; observed with 0.11.79 on JDK 21: HTTP
// 302 at the fifth request, 7 requests with
// jdk.httpclient.redirects.retrylimit at 8, also from jeka.cmd._append)
// and rules_jvm_external's maven resolver from 7.1 (Redirect.ALWAYS;
// observed with an HttpClient built as 7.3's HttpDownloader builds it)
// (#167).
func TestJDKClientRedirects(t *testing.T) {
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("JEKA_OPTS", "")
	jeka := func(build *model.BuildConfig) Options {
		return Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: "0.11.79", Build: build}
	}
	bazel := func(rje string) Options {
		return Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: rje}}
	}
	// The JDK JeKa runs on, whose conf/net.properties sets the limit to 3,
	// below the system properties (observed with 0.11.79: 3 requests of a
	// redirect chain) (#181).
	javaHome := t.TempDir()
	writeFiles(t, javaHome, map[string]string{"conf/net.properties": "jdk.httpclient.redirects.retrylimit=3\n"})
	for _, tc := range []struct {
		name  string
		opts  Options
		hops  int
		asked int
		err   string
	}{
		{"JeKa, 4 redirects", jeka(nil), 4, 5, ""},
		{"JeKa, 5 redirects", jeka(nil), 5, 5, "HTTP 302"},
		{"JeKa, the limit from jeka.cmd._append", jeka(&model.BuildConfig{AppendedProperties: model.JVMProperties{jdkRetryLimit: "8"}}), 6, 7, ""},
		{"JeKa, the limit from the JDK's net.properties", jeka(&model.BuildConfig{JavaHome: javaHome}), 3, 3, "HTTP 302"},
		{"JeKa, jeka.cmd._append over net.properties", jeka(&model.BuildConfig{JavaHome: javaHome, AppendedProperties: model.JVMProperties{jdkRetryLimit: "8"}}), 6, 7, ""},
		{"JeKa's Ivy engine", func() Options { o := jeka(nil); o.JekaEngine = "ivy"; return o }(), 5, 6, ""},
		// The last 3xx is "not found" to rules_jvm_external (#181).
		{"rules_jvm_external 7.3", bazel("7.3"), 5, 5, ""},
		{"rules_jvm_external 7.1", bazel("7.1"), 4, 5, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := asked.Add(1)
				if int(n) <= tc.hops {
					w.Header().Set("Location", fmt.Sprintf("/h%d%s", n, r.URL.Path))
					w.WriteHeader(http.StatusFound)
					return
				}
				fmt.Fprint(w, fixture)
			}))
			defer srv.Close()
			_, err := NewClient(tc.opts).Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
			if int(asked.Load()) != tc.asked || tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("%d requests, error %v; want %d, %q", asked.Load(), err, tc.asked, tc.err)
			}
		})
	}

	// Each of the tool's retries is a new request of the HttpClient, with
	// its own attempts: a 503, then 4 redirects (JeKa's RepoClient sends
	// the request again after a 5xx).
	t.Run("JeKa, a retry has its own attempts", func(t *testing.T) {
		var asked atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch n := asked.Add(1); {
			case n == 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case n <= 5:
				w.Header().Set("Location", fmt.Sprintf("/h%d%s", n, r.URL.Path))
				w.WriteHeader(http.StatusFound)
			default:
				fmt.Fprint(w, fixture)
			}
		}))
		defer srv.Close()
		fakeRetryClock(t)
		c := NewClient(jeka(nil))
		if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a"); err != nil || asked.Load() != 6 {
			t.Errorf("%d requests, error %v", asked.Load(), err)
		}
	})

	// From https to http: Redirect.NORMAL does not follow, ALWAYS does.
	t.Run("https to http", func(t *testing.T) {
		var asked atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); fmt.Fprint(w, fixture) }))
		defer plain.Close()
		origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
		}))
		defer origin.Close()
		for _, tc := range []struct {
			name    string
			opts    Options
			follows bool
		}{{"JeKa", jeka(nil), false}, {"rules_jvm_external 7.3", bazel("7.3"), true}} {
			asked.Store(0)
			c := NewClient(tc.opts)
			trust(c, origin)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/"}, "g", "a")
			if tc.follows != (err == nil) || tc.follows != (asked.Load() == 1) {
				t.Errorf("%s: error %v, http asked %d times", tc.name, err, asked.Load())
			}
		}
	})
}

// The -D options of jeka.cmd._append reach JeKa's proxy and its retries
// (checked with JeKa 0.11.79 and a logging proxy and server) (#167).
func TestJekaAppendedProperties(t *testing.T) {
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "-Dhttp.proxyHost=env.example.invalid")
	t.Setenv("JEKA_OPTS", "")
	p, seen := proxyServer(t, http.StatusOK)
	pu, _ := url.Parse(p.URL)
	build := &model.BuildConfig{AppendedProperties: model.JVMProperties{"http.proxyHost": pu.Hostname(), "http.proxyPort": pu.Port(),
		jdkDisableRetryConnect: "true"}}
	opts := Options{HomeDir: t.TempDir(), Tool: "jeka", ProjectDir: t.TempDir(), Build: build}
	c := NewClient(opts)
	repo := model.Repository{ID: "r", URL: "http://repo.example.invalid/maven/"}
	if vs, err := c.Versions(t.Context(), repo, "g", "a"); err != nil || len(vs) != 2 {
		t.Fatalf("versions %v, %v", vs, err)
	}
	if want := []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml"}; !reflect.DeepEqual(*seen, want) {
		t.Errorf("proxy saw %q", *seen)
	}
	if r := defaultRetrier(opts, &settings{}, ""); r.policy.connectAgain {
		t.Error("the JDK connects again")
	}
}

// Leiningen, the Clojure CLI, JBang, Kotlin scripts and the Resolver Ant
// Tasks read Maven repositories with maven-resolver 1.9.25 to 2.0.26,
// whose Apache HttpClient follows 5 redirects by default (observed with
// Leiningen 2.13.1, the Clojure CLI 1.12.8.1686, JBang 0.145.0 and the
// Resolver Ant Tasks 2.0.0); Ivy's repositories keep Ivy's (#167).
func TestResolverToolRedirects(t *testing.T) {
	for _, tc := range []struct {
		tool   string
		client string
		hops   int
		err    bool
	}{
		{"leiningen", "", 5, false},
		{"leiningen", "", 6, true},
		{"clojure", "", 6, true},
		{"scripts", "", 6, true},
		{"ant", "", 5, false},
		{"ant", "", 6, true},
		{"ant", model.ClientIvy, 6, false},
		{"scripts", model.ClientIvy, 6, false},
	} {
		var asked atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := asked.Add(1)
			if int(n) <= tc.hops {
				w.Header().Set("Location", fmt.Sprintf("/h%d%s", n, r.URL.Path))
				w.WriteHeader(http.StatusFound)
				return
			}
			fmt.Fprint(w, fixture)
		}))
		_, err := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool}).
			Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
		srv.Close()
		if tc.err != (err != nil) || tc.err && !strings.Contains(err.Error(), "too many redirects") {
			t.Errorf("%s %q, %d redirects: error %v", tc.tool, tc.client, tc.hops, err)
		}
	}
}

// The HttpDownloader of rules_jvm_external's maven resolver from 7.1 takes
// any answer outside 2xx that it does not ask again as "not found" and
// moves on to the next repository: a 401, a 403, the last 3xx; jvmup does
// the same and warns once per repository and status. A 5xx it asks again
// stays an error, as before 7.1 and for a repository installs with
// different resolvers share (from the sources of 7.1 to 7.3) (#181).
func TestRJEOtherStatusNotFound(t *testing.T) {
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	clearProxyEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch status := strings.Split(r.URL.Path, "/")[1]; status {
		case "401", "401netrc":
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "401bearer":
			w.Header().Set("WWW-Authenticate", `Bearer realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
		case "401bare":
			w.WriteHeader(http.StatusUnauthorized)
		case "redirect":
			http.Redirect(w, r, "/redirect"+r.URL.Path, http.StatusFound)
		case "listing":
			// No maven-metadata.xml, and a listing jvmup asks for itself.
			if strings.HasSuffix(r.URL.Path, ".xml") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusForbidden)
		default:
			n := 0
			fmt.Sscan(status, &n)
			w.WriteHeader(n)
		}
	}))
	defer srv.Close()
	host, _ := url.Parse(srv.URL)
	for _, tc := range []struct {
		name, rje, path string
		mixed           bool
		// netrc gives the repository's host a ~/.netrc entry the
		// resolver sends; noBuild is jvmup check --model.
		netrc, noBuild bool
		err            string
	}{
		// The JDK's AuthenticationFilter (JDK 21) asks the Authenticator,
		// which has no ~/.netrc entry: "No credentials provided", which
		// HttpDownloader takes as a 401.
		{name: "401", rje: "7.3", path: "401"},
		// It returns a 401 with no Basic challenge as is.
		{name: "401 with no Basic challenge", rje: "7.3", path: "401bearer"},
		// "WWW-Authenticate header missing" and "too many authentication
		// attempts" are IOExceptions, which the resolver reports.
		{name: "401 with no WWW-Authenticate", rje: "7.3", path: "401bare", err: "HTTP 401"},
		{name: "401 that rejects the ~/.netrc entry", rje: "7.3", path: "401netrc", netrc: true, err: "HTTP 401"},
		{name: "429", rje: "7.3", path: "429"},
		{name: "403", rje: "7.1", path: "403"},
		{name: "418", rje: "7.2", path: "418"},
		{name: "the last 3xx", rje: "7.3", path: "redirect"},
		{name: "503", rje: "7.3", path: "503", err: "HTTP 503"},
		{name: "before 7.1", rje: "7.0", path: "403", err: "HTTP 403"},
		{name: "a version not known", path: "403", err: "HTTP 403"},
		{name: "jvmup check --model", rje: "7.3", path: "403", noBuild: true, err: "HTTP 403"},
		// jvmup's own listing, after a 404 for maven-metadata.xml.
		{name: "a 403 for the listing", rje: "7.3", path: "listing", err: "listing request returned HTTP 403"},
		{name: "a repository of mixed resolvers", rje: "7.3", path: "403", mixed: true, err: "HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			build := &model.BuildConfig{RulesJVMExternal: tc.rje}
			if tc.mixed {
				build.BazelResolvers = map[string]string{"corp": model.BazelMixedResolvers}
			}
			if tc.netrc {
				writeFiles(t, home, map[string]string{".netrc": "machine " + host.Hostname() + " login nu password np\n"})
				build.BazelNetrc = map[string]string{"corp": "resolver"}
			}
			if tc.noBuild {
				build = nil
			}
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: build})
			repo := model.Repository{ID: "corp", URL: srv.URL + "/" + tc.path + "/m2/"}
			for _, a := range []string{"a", "b"} {
				vs, err := c.Versions(t.Context(), repo, "g", a)
				if tc.err == "" && (err != nil || vs != nil) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
					t.Errorf("versions %q, error %v; want %q", vs, err, tc.err)
				}
			}
			var warned []string
			for _, w := range c.Warnings() {
				if strings.Contains(w, "rules_jvm_external's maven resolver takes as not found") {
					warned = append(warned, w)
				}
			}
			if len(warned) != 0 == (tc.err != "") || len(warned) > 1 || len(warned) == 1 && !strings.HasPrefix(warned[0], "repository corp answered HTTP ") {
				t.Errorf("warnings %q", c.Warnings())
			}
		})
	}
}

// JeKa's retries read jdk.httpclient.disableRetryConnect from the JDK's
// conf/net.properties too, below the system properties (#181).
func TestJeKaNetPropertiesRetries(t *testing.T) {
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("JEKA_OPTS", "")
	javaHome := t.TempDir()
	writeFiles(t, javaHome, map[string]string{"conf/net.properties": "jdk.httpclient.disableRetryConnect=true\n"})
	for _, tc := range []struct {
		name     string
		build    *model.BuildConfig
		connects bool
	}{
		{"no JDK known", nil, true},
		{"net.properties", &model.BuildConfig{JavaHome: javaHome}, false},
		{"a system property over it", &model.BuildConfig{JavaHome: javaHome, AppendedProperties: model.JVMProperties{jdkDisableRetryConnect: "false"}}, true},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka", ToolVersion: "0.11.79", Build: tc.build})
		c.once.Do(c.init)
		if c.retry == nil || c.retry.policy.connectAgain != tc.connects {
			t.Errorf("%s: retrier %+v", tc.name, c.retry)
		}
	}
}
