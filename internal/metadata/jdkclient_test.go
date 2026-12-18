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
		{"JeKa's Ivy engine", func() Options { o := jeka(nil); o.JekaEngine = "ivy"; return o }(), 5, 6, ""},
		{"rules_jvm_external 7.3", bazel("7.3"), 5, 5, "HTTP 302"},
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
