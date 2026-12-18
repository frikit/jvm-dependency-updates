package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Gradle fails every request to a repository with an HttpHeaderAuthentication
// and user information in its URL, or with header credentials without a
// name, before it sends anything (observed with Gradle 8.5 and 9.9.4): jvmup
// sends nothing either, and the lookup fails with the reason, unless
// JVMUP_REPO_<ID>_* gives credentials of its own (#134).
func TestGradleFailsRepository(t *testing.T) {
	var hits atomic.Int32
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		auth.Store(r.Header.Get("Authorization"))
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	const why = "Gradle fails every request to this repository: its URL has user information and its authentication { } an HttpHeaderAuthentication; remove one of them"
	build := &model.BuildConfig{Credentials: []model.Credential{
		{RepositoryID: "corp", Host: strings.TrimPrefix(srv.URL, "http://"), Fails: why, Source: "Gradle's credentials for repository corp"},
		{RepositoryID: "corp", FromURL: srv.URL + "/m2/", Username: "u", Password: "p", Source: "the repository URL"},
	}}
	repo := model.Repository{ID: "corp", URL: srv.URL + "/m2/", URLUserinfo: true}
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	client := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	_, err := client.Versions(t.Context(), repo, "g", "a")
	if err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("error %v, want %q", err, why)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests reached the repository", n)
	}
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "eu")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "ep")
	client = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	if _, err := client.Versions(t.Context(), repo, "g", "a"); err != nil {
		t.Fatalf("with JVMUP_REPO_CORP_*: %v", err)
	}
	if got, _ := auth.Load().(string); basicHex(got) != wireHex(asciiBytes, "eu", "ep") {
		t.Errorf("Authorization %q, want JVMUP_REPO_CORP_*", got)
	}
}

// Gradle sends the header of an HttpHeaderAuthentication twice in the
// request that answers an http:// proxy's 407, and once in the others; a
// header without a value goes as an empty one (observed with Gradle 8.5 and
// 9.9.4 through a logging proxy), but an Authorization header once: Apache
// HttpClient removes it before it sends the request again (#134).
func TestGradleHeaderTwiceAfterProxy407(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	for _, tc := range []struct {
		name, value string
		twice       bool
	}{{"X-Token", "t", true}, {"X-Token", "", true}, {"Authorization", "Bearer t", false}} {
		name, value := tc.name, tc.value
		t.Run(fmt.Sprintf("%s %q", name, value), func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				vals, ok := r.Header[name]
				mu.Lock()
				seen = append(seen, fmt.Sprintf("%d %q %v", len(vals), strings.Join(vals, ","), r.Header.Get("Proxy-Authorization") != ""))
				mu.Unlock()
				if !ok {
					t.Errorf("no %s header", name)
				}
				if r.Header.Get("Proxy-Authorization") == "" {
					w.Header().Set("Proxy-Authenticate", `Basic realm="p"`)
					w.WriteHeader(http.StatusProxyAuthRequired)
					return
				}
				fmt.Fprint(w, fixture)
			}))
			t.Cleanup(p.Close)
			pu, _ := url.Parse(p.URL)
			build := &model.BuildConfig{ProxyProperties: model.JVMProperties{"http.proxyHost": pu.Hostname(), "http.proxyPort": pu.Port(),
				"http.proxyUser": "pu", "http.proxyPassword": "pp", "http.nonProxyHosts": ""},
				Credentials: []model.Credential{{RepositoryID: "corp", Host: "corp.example.invalid", Headers: map[string]string{name: value},
					Source: "Gradle's credentials for repository corp"}}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Concurrency: 1, Build: build})
			repo := model.Repository{ID: "corp", URL: "http://corp.example.invalid/m2/"}
			for _, a := range []string{"x", "y"} {
				if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
					t.Fatal(err)
				}
			}
			one := fmt.Sprintf("1 %q", value)
			two := fmt.Sprintf("2 %q", value+","+value)
			if !tc.twice {
				two = one
			}
			want := []string{one + " false", two + " true", one + " true"}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(seen, want) {
				t.Errorf("proxy saw %q\nwant %q", seen, want)
			}
		})
	}
}

// Gradle and Maven read none of coursier's credentials (observed with Gradle
// 8.5 and 9.9.4, and Maven 3.8.8 and 3.10.3: COURSIER_CREDENTIALS for the
// repository's host left its 401 unanswered), nor do the other builds that
// do not resolve with coursier: jvmup sends none, and the 401 names the
// entry (#134, #147). A tool that resolves with coursier, and one jvmup
// does not know, send them.
func TestCoursierCredentialsOnlyForCoursierBuilds(t *testing.T) {
	var auth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			auth.Store(true)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	// http:// entries: plain HTTP is allowed for every build.
	t.Setenv("COURSIER_CREDENTIALS", "http://"+u.Host+" cu:cp\nhttp://"+u.Host+"(corp) cu:cp")
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	for _, tc := range []struct{ tool, name string }{
		{"gradle", "Gradle"}, {"maven", "Maven"}, {"leiningen", "Leiningen"}, {"clojure", "the Clojure CLI"},
		{"scripts", "the script runner"}, {"ant", "Ant"}, {"jeka", "JeKa"}, {"bld", "bld"}, {"amper", "Amper"},
		{"buck2", "Buck2"}, {"please", "Please"},
		{"mill", ""}, {"scala-cli", ""}, {"", ""},
	} {
		auth.Store(false)
		client := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool})
		_, err := client.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
		if tc.name == "" {
			if !auth.Load() {
				t.Errorf("%q: coursier's credentials were not sent", tc.tool)
			}
			continue
		}
		if auth.Load() {
			t.Errorf("%s: coursier's credentials were sent", tc.tool)
		}
		if err == nil || !strings.Contains(err.Error(), "the entry for "+u.Host+" in COURSIER_CREDENTIALS is not used: "+tc.name+" does not read coursier's credentials") {
			t.Errorf("%s: error %v", tc.tool, err)
		}
		if strings.Contains(err.Error(), "cp") {
			t.Errorf("%s: error shows the password: %v", tc.tool, err)
		}
	}
}

// Gradle's credentials for two repositories of one name on one host, one on
// the default port and one on another, go each to its own (#134).
func TestGradleCredentialsByRepositoryURL(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_MAVEN_USERNAME", "JVMUP_REPO_MAVEN_PASSWORD", "COURSIER_CREDENTIALS")
	var mu sync.Mutex
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got[strings.SplitN(r.URL.Path, "/", 3)[1]] = basicHex(r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	build := &model.BuildConfig{Credentials: []model.Credential{
		{RepositoryID: "maven", RepositoryURL: srv.URL + "/a", Host: host, Username: "u", Password: "p", Source: "Gradle's credentials for repository maven"},
		{RepositoryID: "maven", RepositoryURL: srv.URL + "/b", Host: host, Username: "v", Password: "q", Source: "Gradle's credentials for repository maven"},
	}}
	client := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	for _, path := range []string{"a", "b", "c"} {
		if _, err := client.Versions(t.Context(), model.Repository{ID: "maven", URL: srv.URL + "/" + path + "/"}, "g", "x"); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"a": wireHex(asciiBytes, "u", "p"), "b": wireHex(asciiBytes, "v", "q"), "c": ""}
	mu.Lock()
	defer mu.Unlock()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: Authorization %q, want %q", k, got[k], v)
		}
	}
}

// One declaration of a repository with user information in its URL and one
// without, of the same name and URL once it is taken out, are two: each gets
// the credentials Gradle resolved for it, whatever their order (#134).
func TestGradleCredentialsByURLCredentials(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_MAVEN_USERNAME", "JVMUP_REPO_MAVEN_PASSWORD", "COURSIER_CREDENTIALS")
	var hits atomic.Int32
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		auth.Store(basicHex(r.Header.Get("Authorization")))
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	fails := model.Credential{RepositoryID: "maven", RepositoryURL: srv.URL + "/m2", RepositoryURLCredentials: true, Host: host,
		Fails: "Gradle fails every request to this repository", Source: "Gradle's credentials for repository maven"}
	plain := model.Credential{RepositoryID: "maven", RepositoryURL: srv.URL + "/m2", Host: host, Username: "u", Password: "p",
		Source: "Gradle's credentials for repository maven"}
	fromURL := model.Credential{RepositoryID: "maven", FromURL: srv.URL + "/m2", Username: "x", Password: "y", Source: "the repository URL"}
	for _, order := range [][]model.Credential{{fails, plain, fromURL}, {plain, fails, fromURL}} {
		client := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: &model.BuildConfig{Credentials: order}})
		hits.Store(0)
		_, err := client.Versions(t.Context(), model.Repository{ID: "maven", URL: srv.URL + "/m2/", URLUserinfo: true}, "g", "a")
		if err == nil || !strings.Contains(err.Error(), "Gradle fails") || hits.Load() != 0 {
			t.Errorf("with user information: error %v, %d requests", err, hits.Load())
		}
		if _, err := client.Versions(t.Context(), model.Repository{ID: "maven", URL: srv.URL + "/m2/"}, "g", "b"); err != nil {
			t.Fatalf("without: %v", err)
		}
		if got, _ := auth.Load().(string); got != wireHex(asciiBytes, "u", "p") {
			t.Errorf("without user information: Authorization %q", got)
		}
	}
}
