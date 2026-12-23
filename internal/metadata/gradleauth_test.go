package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// gradleAuthRepo answers a request without an Authorization header with a
// 401 whose challenge depends on the path (/basic/, /digest/, /nochal/),
// one with user:pass with the fixture, and another with a 401. It records
// each request's path and Authorization (hex of a Basic one).
func gradleAuthRepo(t *testing.T, user, pass string) (*httptest.Server, func() []string, *atomic.Bool) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, strings.SplitN(r.URL.Path, "/", 3)[1]+" "+basicHex(got))
		mu.Unlock()
		if u, p, ok := r.BasicAuth(); ok && u == user && p == pass && !refuse.Load() {
			fmt.Fprint(w, fixture)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/both/"):
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
			w.Header().Add("WWW-Authenticate", `Digest realm="r", nonce="n", qop="auth"`)
		case strings.HasPrefix(r.URL.Path, "/bothd/"):
			w.Header().Add("WWW-Authenticate", `Digest realm="r", nonce="n", qop="auth"`)
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
		case strings.HasPrefix(r.URL.Path, "/nononce/"):
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
			w.Header().Add("WWW-Authenticate", `Digest realm="r"`)
		case strings.HasPrefix(r.URL.Path, "/digest/"):
			w.Header().Set("WWW-Authenticate", `Digest realm="r", nonce="n", qop="auth"`)
		case strings.HasPrefix(r.URL.Path, "/nochal/"):
		default:
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.Clone(seen)
		seen = nil
		return out
	}, &refuse
}

// Gradle sends a repository's username and password after a 401 that asks
// for Basic authentication unless its authentication { } has a
// BasicAuthentication, and with each later request to the repository once
// one was answered, until one is refused; a URL's user and password alone
// after a 401 at each request (observed with Gradle 8.5 and 9.9.4 through a
// logging server) (#147).
func TestGradleCredentialsAfterBasic401(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	srv, seen, refuse := gradleAuthRepo(t, "u", "p")
	up := wireHex(asciiBytes, "u", "p")
	own := func(afterBasic bool) *model.BuildConfig {
		return &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "u", Password: "p",
			AfterBasic: afterBasic, Source: "Gradle's credentials for repository corp"}}}
	}
	lookup := func(c *Client, repo model.Repository, artifact string) error {
		_, err := c.Versions(t.Context(), repo, "g", artifact)
		return err
	}
	repo := model.Repository{ID: "corp", URL: srv.URL + "/basic/"}

	// After the 401, then at once.
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: own(true)})
	for _, a := range []string{"a", "b"} {
		if err := lookup(c, repo, a); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := seen(), []string{"basic ", "basic " + up, "basic " + up}; !slices.Equal(got, want) {
		t.Errorf("after a 401: %q, want %q", got, want)
	}
	// Refused once: the next request waits for a 401 again.
	refuse.Store(true)
	if err := lookup(c, repo, "c"); err == nil || !strings.Contains(err.Error(), "were rejected") {
		t.Errorf("refused: %v", err)
	}
	refuse.Store(false)
	if err := lookup(c, repo, "d"); err != nil {
		t.Fatal(err)
	}
	if got, want := seen(), []string{"basic " + up, "basic ", "basic " + up}; !slices.Equal(got, want) {
		t.Errorf("after a refusal: %q, want %q", got, want)
	}

	// A BasicAuthentication: at once.
	c = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: own(false)})
	if err := lookup(c, repo, "a"); err != nil {
		t.Fatal(err)
	}
	if got, want := seen(), []string{"basic " + up}; !slices.Equal(got, want) {
		t.Errorf("BasicAuthentication: %q, want %q", got, want)
	}

	// A URL's user and password alone: after a 401, each time.
	withURL := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", FromURL: srv.URL + "/basic/", Username: "u", Password: "p", Source: "the repository URL"}}}
	c = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: withURL})
	userinfo := model.Repository{ID: "corp", URL: srv.URL + "/basic/", URLUserinfo: true}
	for _, a := range []string{"a", "b"} {
		if err := lookup(c, userinfo, a); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := seen(), []string{"basic ", "basic " + up, "basic ", "basic " + up}; !slices.Equal(got, want) {
		t.Errorf("userinfo: %q, want %q", got, want)
	}

	// A 401 with a Basic and a Digest challenge, in either order: Gradle
	// answers with Digest, unless it cannot answer that one (no nonce)
	// (observed with Gradle 9.9.4).
	for path, want := range map[string][]string{
		"both":    {"both "},
		"bothd":   {"bothd "},
		"nononce": {"nononce ", "nononce " + up},
	} {
		c = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: own(true)})
		err := lookup(c, model.Repository{ID: "corp", URL: srv.URL + "/" + path + "/"}, "a")
		if got := seen(); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
		if len(want) == 1 && (err == nil || !strings.Contains(err.Error(), "asks for Digest authentication, which jvmup cannot send")) {
			t.Errorf("%s: %v", path, err)
		}
	}

	// The answer is kept per declaration: the repository declared with
	// user information in its URL, at the same ID and URL, waits for its
	// own 401.
	both := &model.BuildConfig{Credentials: []model.Credential{
		{RepositoryID: "corp", Username: "u", Password: "p", AfterBasic: true, Source: "Gradle's credentials for repository corp"},
		{RepositoryID: "corp", FromURL: srv.URL + "/basic/", Username: "u", Password: "p", Source: "the repository URL"}}}
	c = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: both})
	if err := lookup(c, repo, "a"); err != nil {
		t.Fatal(err)
	}
	if err := lookup(c, userinfo, "b"); err != nil {
		t.Fatal(err)
	}
	if got, want := seen(), []string{"basic ", "basic " + up, "basic ", "basic " + up}; !slices.Equal(got, want) {
		t.Errorf("two declarations: %q, want %q", got, want)
	}

	// A 401 that asks for Digest, or for nothing: Gradle answers the first
	// with Digest authentication, which jvmup cannot send, and not the
	// second.
	c = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: own(true)})
	for path, want := range map[string]string{
		"digest": "credentials from Gradle's credentials for repository corp not sent: the repository asks for Digest authentication, which jvmup cannot send",
		"nochal": "credentials from Gradle's credentials for repository corp not sent: Gradle sends them only after a 401 that asks for Basic authentication, and this one does not",
	} {
		err := lookup(c, model.Repository{ID: "corp", URL: srv.URL + "/" + path + "/"}, "a")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
		if got := seen(); !slices.Equal(got, []string{path + " "}) {
			t.Errorf("%s: %q", path, got)
		}
	}
}

// A 401 after a redirect to another port goes unanswered: Gradle binds the
// credentials to the repository's host and port (observed with Gradle 8.5
// and 9.9.4) (#147).
func TestGradleCredentialsAfterBasic401Redirect(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	target, seen, _ := gradleAuthRepo(t, "u", "p")
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/basic"+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(start.Close)
	build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "u", Password: "p",
		AfterBasic: true, Source: "Gradle's credentials for repository corp"}}}
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: start.URL + "/m2/"}, "g", "a"); err == nil {
		t.Fatal("lookup succeeded")
	}
	if got := seen(); !slices.Equal(got, []string{"basic "}) {
		t.Errorf("the other port got %q", got)
	}
}

// Gradle sends a username and password with a DigestAuthentication alone
// only as Digest authentication: jvmup sends nothing, and the 401 says why
// (#147).
func TestGradleDigestOnlyCredentials(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	srv, seen, _ := gradleAuthRepo(t, "u", "p")
	build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Unsent: true, DigestOnly: true,
		Source: "Gradle's credentials for repository corp"}}}
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/basic/"}, "g", "a")
	const want = "Gradle's credentials for repository corp go only as Digest authentication, which jvmup cannot send: the repository's authentication { } has a DigestAuthentication and no BasicAuthentication; add basic(BasicAuthentication), or set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error %v, want %q", err, want)
	}
	if got := seen(); !slices.Equal(got, []string{"basic "}) {
		t.Errorf("requests %q", got)
	}

	// JVMUP_REPO_<ID>_USERNAME or …PASSWORD alone completes the build's
	// username and password, sent at once.
	build.Credentials[0].Username, build.Credentials[0].Password = "u", "p"
	for _, v := range []struct{ name, value string }{{"JVMUP_REPO_CORP_USERNAME", "u"}, {"JVMUP_REPO_CORP_PASSWORD", "p"}} {
		t.Run(v.name, func(t *testing.T) {
			t.Setenv(v.name, v.value)
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/basic/"}, "g", "a"); err != nil {
				t.Fatal(err)
			}
			if got, want := seen(), []string{"basic " + wireHex(asciiBytes, "u", "p")}; !slices.Equal(got, want) {
				t.Errorf("requests %q, want %q", got, want)
			}
		})
	}
	// Without them, the username and password are not sent.
	c = NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/basic/"}, "g", "a"); err == nil {
		t.Error("lookup succeeded")
	}
	if got := seen(); !slices.Equal(got, []string{"basic "}) {
		t.Errorf("requests %q", got)
	}
}
