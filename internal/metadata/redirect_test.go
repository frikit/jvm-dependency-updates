package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// redirector is a repository that redirects every request to target (a
// URL prefix), and records the Authorization headers it gets.
func redirector(t *testing.T, tlsServer bool, target func() string) (*httptest.Server, func() [][]string) {
	var mu sync.Mutex
	var seen [][]string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got []string
		for _, v := range r.Header.Values("Authorization") {
			got = append(got, basicHex(v))
		}
		mu.Lock()
		seen = append(seen, got)
		mu.Unlock()
		http.Redirect(w, r, target()+r.URL.Path, http.StatusFound)
	})
	var s *httptest.Server
	if tlsServer {
		s = httptest.NewTLSServer(h)
	} else {
		s = httptest.NewServer(h)
	}
	t.Cleanup(s.Close)
	return s, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), seen...)
	}
}

// trust makes c accept srv's test certificate.
func trust(c *Client, srv *httptest.Server) {
	c.tlsConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
}

func portOf(s *httptest.Server) string { return s.URL[strings.LastIndex(s.URL, ":")+1:] }

// The user and password of a repository URL belong to its protection
// space: its scheme, host and port. After a redirect to another port, or
// from HTTPS to HTTP, a challenge from the same host name gets nothing
// (RFC 9110, section 11.5) (#43).
func TestUserinfoBoundToOrigin(t *testing.T) {
	for _, tool := range []string{"leiningen", "clojure", "scripts"} {
		for _, https := range []bool{false, true} {
			name := tool + " to another port"
			if https {
				name = tool + " from HTTPS to HTTP"
			}
			t.Run(name, func(t *testing.T) {
				target, seen := ivyRepo(t, 401, `Basic realm="r"`)
				origin, _ := redirector(t, https, func() string { return "http://127.0.0.1:" + portOf(target) })
				withUser := strings.Replace(origin.URL, "://", "://u:p@", 1) + "/m2/"
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool})
				if https {
					trust(c, origin)
				}
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: withUser}, "g", "a")
				if got := seen(); !reflect.DeepEqual(got, [][]string{nil}) {
					t.Errorf("the other origin got Authorization %q, want none", got)
				}
			})
		}
	}
}

// The JDK follows a redirect only to the same scheme
// (HttpURLConnection.followRedirect0 in JDK 21): Ivy over the JDK stops at
// a redirect from HTTPS to HTTP, while Apache HttpClient follows it and
// answers the challenge there (#43).
func TestIvyRedirectToHTTP(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "iu", Password: "ip", Ivy: true, Source: "ivysettings.xml"}}
	for _, tc := range []struct {
		client string
		want   [][]string
	}{
		{model.ClientIvy, nil},
		{model.ClientIvyHTTPClient, [][]string{nil, {hexOf("iu:ip")}}},
	} {
		t.Run(tc.client, func(t *testing.T) {
			target, seen := ivyRepo(t, 401, `Basic realm="R"`)
			origin, _ := redirector(t, true, func() string { return "http://127.0.0.1:" + portOf(target) })
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			trust(c, origin)
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/", Client: tc.client}, "g", "a")
			if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) || tc.want == nil && got != nil {
				t.Errorf("the HTTP target got Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// Ivy reads repositories over the JDK's HttpURLConnection also in sbt
// (librarymanagement-ivy 1.11.6 registers no URL handler of its own), and
// the JDK follows only 300 to 307 (followRedirect in JDK 21): sbt 1.11.7
// with useCoursier := false followed a 302 and stopped at a 308. So a 308
// target gets no request, and from sbt's Ivy no redirect to another scheme
// either (#43).
func TestIvyJDKRedirects(t *testing.T) {
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		tool, client string
		status       int
		https        bool
		asked        bool
	}{
		{"ant", model.ClientIvy, http.StatusPermanentRedirect, false, false},
		{"sbt", model.ClientIvy, http.StatusPermanentRedirect, false, false},
		{"sbt", model.ClientIvy, http.StatusFound, false, true},
		{"sbt", model.ClientIvy, http.StatusFound, true, false},
		{"ant", model.ClientIvyHTTPClient, http.StatusPermanentRedirect, false, true},
		{"sbt", "", http.StatusPermanentRedirect, false, true},
		// The JDK follows a 300 with a Location as a 302; Apache HttpClient
		// and coursier do not (#54).
		{"ant", model.ClientIvy, http.StatusMultipleChoices, false, true},
		{"sbt", model.ClientIvy, http.StatusMultipleChoices, false, true},
		{"ant", model.ClientIvy, http.StatusMultipleChoices, true, false},
		{"ant", model.ClientIvyHTTPClient, http.StatusMultipleChoices, false, false},
		{"sbt", "", http.StatusMultipleChoices, false, false},
	} {
		t.Run(fmt.Sprintf("%s %s %d https=%v", tc.tool, tc.client, tc.status, tc.https), func(t *testing.T) {
			target, seen := ivyRepo(t, 404, "")
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "http://127.0.0.1:"+portOf(target)+r.URL.Path)
				w.WriteHeader(tc.status)
			})
			var origin *httptest.Server
			if tc.https {
				origin = httptest.NewTLSServer(h)
			} else {
				origin = httptest.NewServer(h)
			}
			t.Cleanup(origin.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: "1.11.7"})
			trust(c, origin)
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/", Client: tc.client}, "g", "a")
			if asked := len(seen()) > 0; asked != tc.asked {
				t.Errorf("the target was asked: %v, want %v", asked, tc.asked)
			}
		})
	}
}

// After a redirect, a repository Ant's Ivy or Grape reads gets only Ivy's
// own credentials, never coursier's for the new host (#43).
func TestIvyRedirectIgnoresCoursierCredentials(t *testing.T) {
	unsetRepoEnv(t, "corp")
	file := filepath.Join(t.TempDir(), "credentials.properties")
	writeFile(t, file, "r.host=localhost\nr.username=cu\nr.password=cp\nr.https-only=false\n")
	t.Setenv("COURSIER_CREDENTIALS", file)
	for _, tc := range []struct {
		tool, version, client string
		want                  [][]string
	}{
		{"ant", "", model.ClientIvy, [][]string{nil}},
		{"scripts", "", model.ClientIvy, [][]string{nil}},
		// sbt sends none of coursier's own credentials, also not to the
		// target of a redirect that asks for them (#44; observed with sbt
		// 1.11.7 and 2.1.3 and COURSIER_CREDENTIALS against a logging
		// repository, #53).
		{"sbt", "1.11.7", "", [][]string{nil}},
		{"sbt", "2.1.3", "", [][]string{nil}},
		// scala-cli's coursier sends its entry for the new host once that
		// host asks (coursier's redirect handling, entries held back)
		// (#44).
		{"scala-cli", "1.19.0", "", [][]string{nil, {hexOf("cu:cp")}}},
	} {
		t.Run(tc.tool+" "+tc.version, func(t *testing.T) {
			target, seen := ivyRepo(t, 401, `Basic realm="R"`)
			origin, _ := redirector(t, false, func() string { return "http://localhost:" + portOf(target) })
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/", Client: tc.client}, "g", "a")
			if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) {
				t.Errorf("the target got Authorization %q, want %q first", got, tc.want)
			}
		})
	}
}

// Ivy over the JDK answers every 401 through its Authenticator with the
// entry for the host that asks (IvyAuthenticator in Ivy 2.5.3), also after
// a redirect from a host without any. Ivy over HttpClient enables
// authentication only for a request to a host that has an entry
// (HttpClientHandler.hasCredentialsConfigured) (#43).
func TestIvyAnonymousRedirector(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{{Host: "localhost", Realm: "R", Username: "lu", Password: "lp", Ivy: true, Source: "ivysettings.xml"}}
	for _, tc := range []struct {
		client string
		want   [][]string
	}{
		{model.ClientIvy, [][]string{nil, {hexOf("lu:lp")}}},
		{model.ClientIvyHTTPClient, [][]string{nil}},
	} {
		t.Run(tc.client, func(t *testing.T) {
			target, seen := ivyRepo(t, 401, `Basic realm="R"`)
			origin, _ := redirector(t, false, func() string { return "http://localhost:" + portOf(target) })
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/", Client: tc.client}, "g", "a")
			if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) || len(tc.want) == 1 && len(got) > 1 && got[1] != nil {
				t.Errorf("the target got Authorization %q, want %q first", got, tc.want)
			}
		})
	}
}

// HttpClient takes the first scheme, in Ivy's order Digest, Basic, for
// which its credentials provider has an entry
// (AuthenticationStrategyImpl.select in HttpClient 4.5): a Digest challenge
// for a realm without an entry leaves Basic, in a header field of its own
// (httpClientChallenges). The JDK picks Digest whatever the entries, and
// sends nothing without one (#43).
func TestIvyDigestOtherRealm(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "corp", Username: "u", Password: "p", Ivy: true, Source: "ivysettings.xml"}}
	// HttpClient falls back to Basic, also with an entry for Digest's realm,
	// when it cannot answer the Digest challenge: a qop without auth for a
	// GET, an algorithm Java has no digest for, no realm or nonce
	// (DigestScheme.authenticate and createDigest, HttpAuthenticator.
	// generateAuthResponse in HttpClient 4.5). It reads only the challenge
	// that starts each header field, the last field per scheme winning, so
	// a Basic after Digest in one field is not there to fall back to
	// (AuthenticationStrategyImpl.getChallenges); a Digest field without
	// parameters fails the whole challenge (#43). A newline separates the
	// fields.
	both := append(slices.Clone(creds), model.Credential{Host: "127.0.0.1", Realm: "d", Username: "du", Password: "dp", Ivy: true, Source: "ivysettings.xml"})
	for _, tc := range []struct {
		challenge string
		basic     bool
	}{
		{`Digest realm="d", nonce="n", qop="auth-int", Basic realm="corp"`, false},
		{"Digest realm=\"d\", nonce=\"n\", qop=\"auth-int\"\nBasic realm=\"corp\"", true},
		{"Digest realm=\"d\", nonce=\"n\", algorithm=SHA-512-256\nBasic realm=\"corp\"", true},
		{"Digest realm=\"d\"\nBasic realm=\"corp\"", true},
		{"Digest nonce=\"n\"\nBasic realm=\"corp\"", true},
		{"Digest realm=\"d\", nonce=\"n\"\nBasic realm=\"corp\"", false},
		{"Digest realm=\"d\", nonce=\"n\", qop=\"auth-int,auth\"\nBasic realm=\"corp\"", false},
		{"Digest realm=\"d\", nonce=\"n\", algorithm=MD5-sess\nBasic realm=\"corp\"", false},
		{"Digest\nBasic realm=\"corp\"", false},
		{"Basic realm=\"nope\"\nBasic realm=\"corp\"", true},
		{`Basic realm="corp", Digest realm="d", nonce="n"`, true},
	} {
		t.Run(tc.challenge, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, tc.challenge)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: both}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvyHTTPClient}, "g", "a")
			got := seen()
			if sent := len(got) > 1 && reflect.DeepEqual(got[1], []string{hexOf("u:p")}); sent != tc.basic {
				t.Errorf("Authorization %q, Basic sent %v, want %v", got, sent, tc.basic)
			}
		})
	}
	for _, tc := range []struct {
		client string
		want   [][]string
	}{
		{model.ClientIvy, [][]string{nil}},
		{model.ClientIvyHTTPClient, [][]string{nil, {hexOf("u:p")}}},
	} {
		t.Run(tc.client, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, "Digest realm=\"other\", nonce=\"n\"\nBasic realm=\"corp\"")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) || len(tc.want) == 1 && len(got) > 1 && got[1] != nil {
				t.Errorf("Authorization %q, want %q first", got, tc.want)
			}
		})
	}
}

// Ivy over the JDK reads a challenge as HttpURLConnection does
// (urlConnChallenges), not as RFC 9110 writes it: a parameter twice gives
// the first, a quoted string without its end runs to the end of the
// field, and bytes after a value start another challenge. So these get
// the entry for their realm (#43, #74; observed with Groovy 6.0.1's Ivy
// and with an Authenticator on JDK 21.0.13 and 25 through a logging
// repository).
func TestMalformedChallenge(t *testing.T) {
	unsetRepoEnv(t, "corp")
	entry := func(realm, user string) model.Credential {
		return model.Credential{Host: "127.0.0.1", Realm: realm, Username: user, Password: "p", Ivy: true, Source: "ivysettings.xml"}
	}
	creds := []model.Credential{entry("public", "pub"), entry("private", "priv"), entry("unterminated", "un"), entry("corp", "corp")}
	for challenge, want := range map[string]string{`Basic realm="public", REALM="private"`: "pub", `Basic realm="unterminated`: "un", `Basic realm="corp", charset=`: "corp",
		`Basic realm="corp"junk`: "corp", `Basic realm="corp", "junk"`: "corp"} {
		t.Run(challenge, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, challenge)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			if got := seen(); len(got) < 2 || !reflect.DeepEqual(got[:2], [][]string{nil, {hexOf(want + ":p")}}) {
				t.Errorf("Authorization %q, want none, then %s's", got, want)
			}
		})
	}
}

// A repository declared with user information in its URL and a mirror with
// the same ID and URL are two lookups: the mirror does not send it, and
// neither reuses the other's answer, in either order (#43).
func TestUserinfoLookupNotSharedWithMirror(t *testing.T) {
	unsetRepoEnv(t, "corp")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`)
	}))
	t.Cleanup(srv.Close)
	// Declared with the userinfo the credential came from (#46).
	direct := model.Repository{ID: "corp", URL: srv.URL + "/m2/", URLUserinfo: true}
	mirrored := model.Repository{ID: "other", URL: "https://other.example.com/m2/"}
	for _, order := range []string{"direct first", "mirror first"} {
		t.Run(order, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, filepath.Join(home, ".m2", "settings.xml"), `<settings><mirrors><mirror><id>corp</id><mirrorOf>other</mirrorOf><url>`+srv.URL+`/m2/</url></mirror></mirrors></settings>`)
			build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", FromURL: srv.URL + "/m2", Username: "u", Password: "p", Source: "the URL"}}}
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "scripts", Build: build})
			check := func(repo model.Repository, want bool) {
				v, err := c.Versions(t.Context(), repo, "g", "a")
				if got := len(v) == 1 && err == nil; got != want {
					t.Errorf("%s: versions %q, error %v", repo.ID, v, err)
				}
			}
			if order == "direct first" {
				check(direct, true)
				check(mirrored, false)
			} else {
				check(mirrored, false)
				check(direct, true)
			}
		})
	}
}

// A 300 with a Location, which Ivy over the JDK follows, gives the
// versions at the new location; one that is not followed (another scheme,
// no Location, Apache HttpClient) is reported as the 300 it was (#54;
// observed with Ant 1.10.15 and Ivy 2.5.3 on JDK 21, also for a relative
// Location; with HttpClient 4.5.14 Ivy stopped at the 300).
func TestIvyMultipleChoices(t *testing.T) {
	unsetRepoEnv(t, "corp")
	const metadata = `<metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`
	for _, tc := range []struct {
		name, client, location string
		want                   []string
	}{
		{"relative Location", model.ClientIvy, "/target", []string{"1.0", "2.0"}},
		{"another scheme", model.ClientIvy, "https://127.0.0.1:1/target", nil},
		{"no Location", model.ClientIvy, "", nil},
		{"Apache HttpClient", model.ClientIvyHTTPClient, "/target", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if rest, ok := strings.CutPrefix(r.URL.Path, "/target/"); ok && strings.HasSuffix(rest, "maven-metadata.xml") {
					fmt.Fprint(w, metadata)
					return
				}
				if tc.location != "" {
					w.Header().Set("Location", tc.location+strings.TrimPrefix(r.URL.Path, "/m2"))
				}
				w.WriteHeader(http.StatusMultipleChoices)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant"})
			got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			if tc.want != nil {
				if err != nil || !reflect.DeepEqual(got, tc.want) {
					t.Errorf("versions %q, %v; want %q", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "300") || strings.Contains(err.Error(), "302") {
				t.Errorf("versions %q, error %v; want the 300", got, err)
			}
		})
	}
}

// Maven 4's JDK transport follows a redirect to another host with the
// server's headers but Authorization, Cookie, Origin, Referer and Host,
// and its Authenticator answers the new host's 401 with the repository's
// credentials; jvmup sends neither there, as it sends a repository's
// credentials only to the repository (SECURITY.md). It follows 4
// redirects, none from https to http, and fails on the 3xx it then gets,
// and so does jvmup (observed with 4.0.0-rc-5 on JDK 21 through a logging
// server: a redirect from 127.0.0.1 to localhost, and a chain of
// redirects; RedirectFilter in JDK 21 and 25) (#139).
func TestMavenJDKTransportRedirects(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	unsetRepoEnv(t, "corp")
	type hit struct{ auth, token, cookie string }
	var mu sync.Mutex
	var seen []hit
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := hit{r.Header.Get("Authorization"), r.Header.Get("X-Token"), r.Header.Get("Cookie")}
		mu.Lock()
		seen = append(seen, h)
		mu.Unlock()
		if h.auth == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(target.Close)
	client := func(version string, env bool) *Client {
		cred := model.Credential{RepositoryID: "corp", Host: "127.0.0.1", Source: "src", Username: "cu", Password: "cp",
			Headers: map[string]string{"X-Token": "t1", "Cookie": "c=1"}}
		if env {
			// JVMUP_REPO_* over the build's user and password.
			cred.Username, cred.Password = "x", "y"
			t.Setenv("JVMUP_REPO_CORP_USERNAME", "cu")
			t.Setenv("JVMUP_REPO_CORP_PASSWORD", "cp")
		}
		return NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: version,
			Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
	}
	for _, tc := range []struct {
		version string
		env     bool
	}{
		{"4.0.0-rc-5", false},
		{"4.0.0-rc-5", true},
		{"4.0.0-rc-7", false},
	} {
		t.Run(fmt.Sprintf("another host %s env=%v", tc.version, tc.env), func(t *testing.T) {
			want := []hit{{"", "", ""}}
			mu.Lock()
			seen = nil
			mu.Unlock()
			origin, _ := redirector(t, false, func() string { return "http://localhost:" + portOf(target) })
			_, err := client(tc.version, tc.env).Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/"}, "g", "a")
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(seen, want) {
				t.Errorf("the target saw %q, want %q", seen, want)
			}
			if err == nil {
				t.Error("the target's 401 was answered")
			}
		})
	}

	// It sends no userinfo of the repository's URL, to its own host or
	// after a redirect (observed with rc-5 on JDK 21) (#139).
	t.Run("userinfo", func(t *testing.T) {
		mu.Lock()
		seen = nil
		mu.Unlock()
		origin, _ := redirector(t, false, func() string { return "http://localhost:" + portOf(target) })
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5"})
		u := strings.Replace(origin.URL, "http://", "http://uu:up@", 1)
		_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: u + "/m2/"}, "g", "a")
		_, err2 := c.Versions(t.Context(), model.Repository{ID: "same", URL: strings.Replace(target.URL, "http://", "http://uu:up@", 1) + "/m2/"}, "g", "b")
		mu.Lock()
		defer mu.Unlock()
		if want := []hit{{}, {}}; !reflect.DeepEqual(seen, want) || err == nil || err2 == nil {
			t.Errorf("the target saw %q, want %q; errors %v, %v", seen, want, err, err2)
		}
	})

	t.Run("a chain of redirects", func(t *testing.T) {
		for _, tc := range []struct {
			version string
			hops    int
			asked   int
			err     string
		}{
			{"4.0.0-rc-5", 4, 5, ""},
			{"4.0.0-rc-5", 5, 5, "HTTP 302"},
			{"4.0.0-rc-7", 5, 6, ""},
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
			_, err := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version}).
				Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
			srv.Close()
			if int(asked.Load()) != tc.asked || tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("%s, %d redirects: %d requests, error %v; want %d, %q", tc.version, tc.hops, asked.Load(), err, tc.asked, tc.err)
			}
		}
	})

	t.Run("https to http", func(t *testing.T) {
		// rc-7's Apache transport (resolver 2.0.23) refuses it too, unless
		// followInsecureRedirects (#167).
		for _, tc := range []struct {
			version string
			asked   bool
		}{{"4.0.0-rc-5", false}, {"4.0.0-rc-7", false}} {
			var asked atomic.Bool
			plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Store(true); fmt.Fprint(w, fixture) }))
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
			}))
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version})
			trust(c, origin)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: origin.URL + "/m2/"}, "g", "a")
			origin.Close()
			plain.Close()
			if asked.Load() != tc.asked || (err == nil) != tc.asked {
				t.Errorf("%s: http asked %v, error %v", tc.version, asked.Load(), err)
			}
		}
	})
}
