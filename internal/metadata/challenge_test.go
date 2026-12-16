package metadata

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func unsetRepoEnv(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		for _, k := range []string{envPrefix(id) + "USERNAME", envPrefix(id) + "PASSWORD"} {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
}

func hexOf(s string) string { return hex.EncodeToString([]byte(s)) }

// A WWW-Authenticate header can carry several challenges, each with its own
// parameters as tokens or quoted strings (RFC 9110, section 11.3).
func TestParseChallenges(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want []challenge
	}{
		{[]string{`Basic realm="R"`}, []challenge{{scheme: "basic", params: map[string]string{"realm": "R"}}}},
		{[]string{`Basic realm=public, Bearer realm="private"`},
			[]challenge{{scheme: "basic", params: map[string]string{"realm": "public"}}, {scheme: "bearer", params: map[string]string{"realm": "private"}}}},
		{[]string{`Newauth realm="apps", type=1, title="Login to \"apps\"", Basic realm="simple"`},
			[]challenge{{scheme: "newauth", params: map[string]string{"realm": "apps", "type": "1", "title": `Login to "apps"`}}, {scheme: "basic", params: map[string]string{"realm": "simple"}}}},
		{[]string{`Basic`, `Negotiate abc+/12==, Basic REALM = "R" , CharSet=UTF-8`},
			[]challenge{{scheme: "basic", params: map[string]string{}}, {scheme: "negotiate", token68: "abc+/12==", params: map[string]string{}},
				{scheme: "basic", params: map[string]string{"realm": "R", "charset": "UTF-8"}}}},
		{[]string{`Digest realm="R", nonce="n", qop="auth", Basic realm="R"`},
			[]challenge{{scheme: "digest", params: map[string]string{"realm": "R", "nonce": "n", "qop": "auth"}}, {scheme: "basic", params: map[string]string{"realm": "R"}}}},
		// Malformed: a quoted string without its end, a parameter twice.
		{[]string{``, `,`, `Basic realm="unterminated`}, []challenge{{scheme: "basic", params: map[string]string{"realm": "unterminated"}, malformed: true}}},
		{[]string{`Basic realm="public", REALM="private", Bearer realm=x`},
			[]challenge{{scheme: "basic", params: map[string]string{"realm": "private"}, malformed: true}, {scheme: "bearer", params: map[string]string{"realm": "x"}}}},
		// A parameter without its value is not the start of another
		// challenge: a scheme is followed by a space, a comma or the end
		// (#43).
		{[]string{`Basic realm="corp", charset=`}, []challenge{{scheme: "basic", params: map[string]string{"realm": "corp"}, malformed: true}}},
		{[]string{`Basic realm="corp", charset = , Bearer realm=x`},
			[]challenge{{scheme: "basic", params: map[string]string{"realm": "corp"}, malformed: true}, {scheme: "bearer", params: map[string]string{"realm": "x"}}}},
	} {
		if got := parseChallenges(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", tc.in, got, tc.want)
		}
	}
}

// Ivy reads the realm and charset of the Basic challenge itself, not of
// another challenge in the same header, and a realm may be a token (#43;
// observed with Ant 1.10.18 and Ivy 2.6.0, with the JDK and HttpClient
// 4.5.14: `Basic realm=public, Bearer realm="private"` got the entry for
// "public").
func TestIvyChallengeParameters(t *testing.T) {
	unsetRepoEnv(t, "corp")
	entry := func(realm, user, pass string) model.Credential {
		return model.Credential{Host: "127.0.0.1", Realm: realm, Username: user, Password: pass, Ivy: true, Source: "ivysettings.xml"}
	}
	creds := []model.Credential{entry("public", "pub", "1"), entry("private", "priv", "2"), entry("R", wireUser, wirePass)}
	for _, tc := range []struct {
		name, challenge string
		want            [][]string
	}{
		{"a token realm", `Basic realm=public, Bearer realm="private"`, [][]string{nil, {hexOf("pub:1")}}},
		{"another challenge's charset", `Basic realm="R", Newauth realm="x", charset="UTF-8"`, [][]string{nil, {wireHex(latin1Bytes, wireUser, wirePass)}}},
		{"the Basic challenge's charset", `Newauth realm="x", Basic realm="R", charset=utf-8`, [][]string{nil, {wireHex(utf8Bytes, wireUser, wirePass)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, tc.challenge)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			if got := seen(); len(got) < 2 || !reflect.DeepEqual(got[:2], tc.want) {
				t.Errorf("Authorization %q, want %q first", got, tc.want)
			}
		})
	}
}

// When the repository offers Digest as well as Basic, Ivy does not send
// Basic: HttpClient 4.5.14 answers with Digest, the JDK sends nothing
// (observed with Ant 1.10.18 and Ivy 2.6.0). jvmup, which has no Digest,
// sends nothing and says why (#43).
func TestIvyDigestPreferred(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "u", Password: "p", Ivy: true, Source: "ivysettings.xml"}}
	for _, client := range []string{model.ClientIvy, model.ClientIvyHTTPClient} {
		t.Run(client, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, `Digest realm="R", nonce="n", qop="auth", Basic realm="R"`)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: client}, "g", "a")
			if got := seen(); !reflect.DeepEqual(got, [][]string{nil}) {
				t.Errorf("Authorization %q, want none", got)
			}
			if err == nil || !strings.Contains(err.Error(), "Digest") {
				t.Errorf("error %v, want it to name Digest", err)
			}
		})
	}
}

// After a redirect, Ivy picks the entry for the host that answered with
// the 401 and sends it there; the repository that only redirected gets
// nothing (observed with Ant 1.10.18 and Ivy 2.6.0, with the JDK and
// HttpClient 4.5.14, for a redirect from 127.0.0.1 to localhost) (#43).
func TestIvyCredentialsAfterRedirect(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{
		{Host: "localhost", Realm: "R", Username: "lu", Password: "lp", Ivy: true, Source: "ivysettings.xml"},
		{Host: "127.0.0.1", Realm: "R", Username: "iu", Password: "ip", Ivy: true, Source: "ivysettings.xml"},
	}
	for _, tc := range []struct {
		name, host string
		want       [][]string
	}{
		{"to another host", "localhost", [][]string{nil, {hexOf("lu:lp")}}},
		{"to another port", "127.0.0.1", [][]string{nil, {hexOf("iu:ip")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, seenTarget := ivyRepo(t, 401, `Basic realm="R"`)
			port := target.URL[strings.LastIndex(target.URL, ":")+1:]
			var mu sync.Mutex
			var origin [][]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var got []string
				for _, v := range r.Header.Values("Authorization") {
					got = append(got, basicHex(v))
				}
				mu.Lock()
				origin = append(origin, got)
				mu.Unlock()
				http.Redirect(w, r, fmt.Sprintf("http://%s:%s%s", tc.host, port, r.URL.Path), http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			mu.Lock()
			defer mu.Unlock()
			for _, o := range origin {
				if o != nil {
					t.Errorf("the redirecting repository got Authorization %q", o)
				}
			}
			if got := seenTarget(); len(got) < 2 || !reflect.DeepEqual(got[:2], tc.want) {
				t.Errorf("target Authorization %q, want %q first", got, tc.want)
			}
		})
	}
}

// Ivy in Ant and Groovy Grape sends only its own <credentials> (and
// JVMUP_REPO_<ID>_*): not the host credentials of sbt's credentials files
// or of coursier, which jvmup reads for other tools (#43).
func TestIvyIgnoresOtherHostCredentials(t *testing.T) {
	unsetRepoEnv(t, "corp")
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".sbt/.credentials": "realm=R\nhost=127.0.0.1\nuser=sb\npassword=sp\n"})
	t.Setenv("COURSIER_CREDENTIALS", "127.0.0.1 cu:cp")
	for _, tool := range []string{"ant", "scripts"} {
		t.Run(tool, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, `Basic realm="R"`)
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			if got := seen(); len(got) == 0 || got[0] != nil || len(got) > 1 && got[1] != nil {
				t.Errorf("Authorization %q, want none", got)
			}
		})
	}
	// sbt's Ivy reads them.
	srv, seen := ivyRepo(t, 401, `Basic realm="R"`)
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7"})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
	if got := seen(); len(got) == 0 || got[0] == nil {
		t.Errorf("sbt: Authorization %q, want credentials", got)
	}
}

// Leiningen, the Clojure CLI and JBang send the user and password of a
// repository URL only after a 401 with a Basic challenge, never to a
// repository that serves the file without (#43; observed with Leiningen
// 2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0).
func TestUserinfoAfterChallenge(t *testing.T) {
	latin1 := wireHex(latin1Bytes, wireUser, wirePass)
	for _, tool := range []string{"leiningen", "clojure", "scripts"} {
		for _, tc := range []struct {
			name, challenge string
			status          int
			want            [][]string
		}{
			{"a Basic challenge", `Basic realm="r"`, 401, [][]string{nil, {latin1}}},
			{"served without", "", 404, [][]string{nil}},
			{"another scheme", `Bearer realm="r"`, 401, [][]string{nil}},
		} {
			t.Run(tool+" "+tc.name, func(t *testing.T) {
				srv, seen := ivyRepo(t, tc.status, tc.challenge)
				withUser := strings.Replace(srv.URL, "://", "://u%C3%A9:p%C3%A9%E2%82%AC@", 1) + "/m2/"
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool})
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: withUser}, "g", "a")
				if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) {
					t.Errorf("Authorization %q, want %q first", got, tc.want)
				}
			})
		}
	}
}

// The lookups are cached per repository, its client included; a client
// jvmup does not know is the tool's usual one, and cannot be mistaken for
// another repository's key (#43).
func TestRepositoryKeyIsTyped(t *testing.T) {
	a := model.Repository{ID: ":corp", URL: "https://repo.example.com/m2", Layout: "maven", Client: model.ClientIvy}
	b := model.Repository{ID: "corp", URL: "https://repo.example.com/m2", Client: "ivy:maven"}
	if repoKey(a) == repoKey(b) {
		t.Errorf("%+v and %+v share key %+v", a, b, repoKey(a))
	}
	unknown := model.Repository{ID: "corp", URL: "https://repo.example.com/m2/", Client: "something-else"}
	usual := model.Repository{ID: "corp", URL: "https://repo.example.com/m2"}
	if repoKey(unknown) != repoKey(usual) {
		t.Errorf("an unknown client %+v, want the usual %+v", repoKey(unknown), repoKey(usual))
	}
}
