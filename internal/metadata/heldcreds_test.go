package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// heldServer answers status to a request without credentials (401 with a
// Basic challenge for realm Realm) and the metadata to one with them. It
// records the Authorization header of each request.
func heldServer(t *testing.T, status int) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, auth)
		mu.Unlock()
		if auth == "" {
			if status == 401 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Realm"`)
			}
			w.WriteHeader(status)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// Credentials that sbt's lm-coursier and coursier itself hold back go
// without the first request and with the one after a 4xx that may ask
// for them; before coursier 2.1.26 a 408 or 429 is one, from 2.1.26 it is
// retried without them. Realm-bound ones wait for a Basic challenge for
// their realm. Observed through a logging repository with sbt 1.11.7 and
// 2.1.3 (sbt's credentials) and scala-cli 1.19.0 (COURSIER_CREDENTIALS,
// sent over HTTP: coursier 2.1.26 is not HTTPS-only by default) (#44).
func TestHeldCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	const auth = "Basic dTpw"
	sbtCred := func(realm string) []model.Credential {
		return []model.Credential{{Host: "127.0.0.1", Username: "u", Password: "p", Source: "sbt's credentials", Realm: realm, Optional: true}}
	}
	for _, tc := range []struct {
		name, tool, version string
		build               []model.Credential
		coursier            string
		status              int
		want                []string
	}{
		{"sbt 1.11.7: sent after a 408", "sbt", "1.11.7", sbtCred(""), "", 408, []string{"", auth}},
		{"sbt 1.11.7: sent after a 429", "sbt", "1.11.7", sbtCred(""), "", 429, []string{"", auth}},
		{"sbt 1.11.7: sent after a 404", "sbt", "1.11.7", sbtCred(""), "", 404, []string{"", auth}},
		{"sbt 1.11.7: a realm waits for its challenge", "sbt", "1.11.7", sbtCred("Realm"), "", 408, []string{""}},
		// coursier 2.1.23 asks once more without them when the realm is
		// new to it (#80).
		{"sbt 1.11.7: the realm's challenge", "sbt", "1.11.7", sbtCred("Realm"), "", 401, []string{"", "", auth}},
		{"sbt 1.11.7: another realm's challenge", "sbt", "1.11.7", sbtCred("Other"), "", 401, []string{"", ""}},
		{"sbt 2.1.3: the realm's challenge", "sbt", "2.1.3", sbtCred("Realm"), "", 401, []string{"", auth}},
		{"sbt 2.1.3: another realm's challenge", "sbt", "2.1.3", sbtCred("Other"), "", 401, []string{""}},
		{"sbt 2.1.3: a 408 is retried without them", "sbt", "2.1.3", sbtCred(""), "", 408, []string{"", "", "", "", ""}},
		{"sbt 2.1.3: sent after a 401", "sbt", "2.1.3", sbtCred(""), "", 401, []string{"", auth}},
		{"scala-cli 1.19.0: coursier's, after a 404", "scala-cli", "1.19.0", nil, "127.0.0.1 u:p", 404, []string{"", auth}},
		{"scala-cli 1.19.0: coursier's, a 408 is retried without them", "scala-cli", "1.19.0", nil, "127.0.0.1 u:p", 408, []string{"", "", "", "", ""}},
		{"scala-cli 1.19.0: coursier's realm, after its challenge", "scala-cli", "1.19.0", nil, "127.0.0.1(Realm) u:p", 401, []string{"", auth}},
		// The metadata, then the directory listing, both without.
		{"scala-cli 1.20.0: coursier's, HTTPS only", "scala-cli", "1.20.0", nil, "127.0.0.1 u:p", 404, []string{"", ""}},
		// bleep 1.0.0-RC1 has coursier 2.1.26.
		{"bleep: the realm's challenge", "bleep", "1.0.0-RC1", sbtCred("Realm"), "", 401, []string{"", auth}},
		{"bleep: another realm's challenge", "bleep", "1.0.0-RC1", sbtCred("Other"), "", 401, []string{"", ""}},
		{"Mill 1.4.1: another realm's challenge", "mill", "1.4.1", sbtCred("Other"), "", 401, []string{"", ""}},
		{"Mill 1.0.6: coursier's, after a 408", "mill", "1.0.6", nil, "127.0.0.1 u:p", 408, []string{"", auth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			if tc.coursier != "" {
				t.Setenv("COURSIER_CREDENTIALS", tc.coursier)
			}
			s, seen := heldServer(t, tc.status)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version,
				Build: &model.BuildConfig{Credentials: tc.build}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "org.example", "lib")
			var got []string
			for _, a := range seen() {
				if strings.Contains(a, "dTpw") {
					a = auth
				}
				got = append(got, a)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// sbt sends none of coursier's own credentials: with sbt 1.11.7 and
// 2.1.3, COURSIER_CREDENTIALS inline or as a file, and a
// credentials.properties in COURSIER_CONFIG_DIR, were not sent, over HTTP
// or after a 401 (observed against a local repository). jvmup sends what
// the tool sends, so not them, and a 401 points to sbt's credentials
// (#44).
func TestSbtIgnoresCoursierCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("sent %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="Realm"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	host := strings.TrimPrefix(srv.URL, "https://")
	for _, creds := range []string{"https://" + host + " u:p", "https://" + host + "(Realm) u:p"} {
		for _, v := range []string{"1.11.7", "2.1.3", ""} {
			t.Setenv("COURSIER_CREDENTIALS", creds)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: v})
			c.tlsConfig = &tls.Config{RootCAs: pool}
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2"}, "org.example", "lib")
			if err == nil || !strings.Contains(err.Error(), "sbt's `credentials`") || !strings.Contains(err.Error(), "COURSIER_CREDENTIALS") || !strings.Contains(err.Error(), "sbt does not send") {
				t.Errorf("sbt %s, %q: %v", v, creds, err)
			}
		}
	}
}

// Only Bazel's coursier resolver holds coursier's credentials back; its
// maven and gradle resolvers read neither coursier's mirrors nor its
// credentials the way coursier does, and keep jvmup's previous behaviour
// (#44).
func TestCoursierHeldBazelResolver(t *testing.T) {
	unsetEnv(t, "COURSIER_CREDENTIALS", "USE_BAZEL_VERSION")
	for resolver, want := range map[string]bool{"coursier": true, "maven": false, "gradle": false} {
		s, err := readSettings(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: resolver})
		if err != nil || s.coursierHeld != want {
			t.Errorf("%s: held %v, want %v (%v)", resolver, s.coursierHeld, want, err)
		}
	}
}

// Bazel's maven and gradle resolvers do not run coursier: coursier's
// credentials for a bare host keep jvmup's previous rule there (HTTPS
// only, with the first request); only the coursier resolver takes the
// https-only default of its coursier (2.1.24: any scheme) (#44).
func TestBazelResolversCoursierCredentialsOverHTTP(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	t.Setenv("COURSIER_CREDENTIALS", "127.0.0.1 u:p")
	for _, tc := range []struct {
		resolver string
		want     []string
	}{
		{"maven", []string{"", ""}},
		{"gradle", []string{"", ""}},
		{"coursier", []string{"", "Basic dTpw"}},
	} {
		t.Run(tc.resolver, func(t *testing.T) {
			fakeRetryClock(t)
			s, seen := heldServer(t, 404)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", Concurrency: 1,
				Build: &model.BuildConfig{RulesJVMExternal: "7.3"}, BazelResolver: tc.resolver})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "org.example", "lib")
			got := seen()
			if len(got) > 2 {
				got = got[:2]
			}
			for i := range got {
				if strings.Contains(got[i], "dTpw") {
					got[i] = "Basic dTpw"
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// coursier's own credentials stay held across a redirect to another host
// (an entry is picked there with optional = true) and go, after the
// target's challenge, to the target, as found for the target and its realm
// (CacheUrl.scala v2.1.27, the redirection and challenge branches) (#44).
func TestHeldCredentialsAcrossRedirect(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	const auth = "Basic dTpw"
	for _, tc := range []struct {
		name, coursier       string
		wantFrom, wantTarget []string
	}{
		{"an entry for the target", "localhost u:p", []string{""}, []string{"", auth}},
		{"an entry for the target's realm", "localhost(Realm) u:p", []string{""}, []string{"", auth}},
		{"an entry for the first host only", "127.0.0.1 u:p", []string{""}, []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			t.Setenv("COURSIER_CREDENTIALS", tc.coursier)
			target, seenTarget := heldServer(t, 401)
			targetURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
			var mu sync.Mutex
			var seenFrom []string
			from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seenFrom = append(seenFrom, r.Header.Get("Authorization"))
				mu.Unlock()
				http.Redirect(w, r, targetURL+r.URL.Path, http.StatusFound)
			}))
			t.Cleanup(from.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scala-cli", ToolVersion: "1.19.0", Concurrency: 1})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: from.URL}, "org.example", "lib")
			mu.Lock()
			gotFrom := append([]string(nil), seenFrom...)
			mu.Unlock()
			gotTarget := seenTarget()
			if !reflect.DeepEqual(gotFrom, tc.wantFrom) || !reflect.DeepEqual(gotTarget, tc.wantTarget) {
				t.Errorf("first host %q, target %q; want %q, %q", gotFrom, gotTarget, tc.wantFrom, tc.wantTarget)
			}
		})
	}
}

// A request with build credentials redirected to another host: coursier
// drops them there (no pass-on-redirect) and takes the new host's own
// entry, held back until that host asks (CacheUrl.scala v2.1.27), for
// credentials sent with the first request and for held-back ones (#44).
func TestBuildCredentialsAcrossRedirect(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	t.Setenv("COURSIER_CREDENTIALS", "localhost u:p")
	const auth, build = "Basic dTpw", "Basic YTpi"
	for _, tc := range []struct {
		name                 string
		optional             bool
		wantFrom, wantTarget []string
	}{
		{"sent with the first request", false, []string{build}, []string{"", auth}},
		{"held back", true, []string{""}, []string{"", auth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			target, seenTarget := heldServer(t, 401)
			targetURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
			var mu sync.Mutex
			var seenFrom []string
			from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seenFrom = append(seenFrom, r.Header.Get("Authorization"))
				mu.Unlock()
				http.Redirect(w, r, targetURL+r.URL.Path, http.StatusFound)
			}))
			t.Cleanup(from.Close)
			creds := []model.Credential{{RepositoryID: "corp", Username: "a", Password: "b", Source: "build", Optional: tc.optional}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scala-cli", ToolVersion: "1.19.0", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: from.URL}, "org.example", "lib")
			mu.Lock()
			gotFrom := append([]string(nil), seenFrom...)
			mu.Unlock()
			if gotTarget := seenTarget(); !reflect.DeepEqual(gotFrom, tc.wantFrom) || !reflect.DeepEqual(gotTarget, tc.wantTarget) {
				t.Errorf("first host %q, target %q; want %q, %q", gotFrom, gotTarget, tc.wantFrom, tc.wantTarget)
			}
		})
	}
}

// A Bazel model that does not say which resolver its build uses (written
// before jvmup recorded it) keeps coursier's credentials HTTPS-only; one
// that names the coursier resolver sends them over HTTP after a 401, as
// rules_jvm_external's coursier 2.1.24 does (#44). Both, read by coursier
// 2.1.24, ask once more without credentials after a 401 naming a realm
// when they have none to send (#104).
func TestBazelModelResolver(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	t.Setenv("COURSIER_CREDENTIALS", "127.0.0.1 u:p")
	for _, tc := range []struct {
		resolver string
		want     []string
	}{
		{"", []string{"", ""}},
		{"coursier", []string{"", "Basic dTpw"}},
		{"maven", []string{""}},
	} {
		t.Run(tc.resolver, func(t *testing.T) {
			fakeRetryClock(t)
			s, seen := heldServer(t, 401)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", Concurrency: 1, BazelResolver: tc.resolver})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "org.example", "lib")
			if got := seen(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}
