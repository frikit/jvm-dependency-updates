package metadata

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	type pm = map[string]string
	ch := func(scheme string, params pm) Challenge {
		if params == nil {
			params = pm{}
		}
		return Challenge{Scheme: scheme, Params: params}
	}
	bad := func(c Challenge) Challenge { c.Malformed = true; return c }
	for _, tc := range []struct {
		in   []string
		want []Challenge
	}{
		{[]string{`Basic realm="R"`}, []Challenge{ch("basic", pm{"realm": "R"})}},
		{[]string{`Basic realm=public, Bearer realm="private"`},
			[]Challenge{ch("basic", pm{"realm": "public"}), ch("bearer", pm{"realm": "private"})}},
		{[]string{`Newauth realm="apps", type=1, title="Login to \"apps\"", Basic realm="simple"`},
			[]Challenge{ch("newauth", pm{"realm": "apps", "type": "1", "title": `Login to "apps"`}), ch("basic", pm{"realm": "simple"})}},
		{[]string{`Basic`, `Negotiate abc+/12==, Basic REALM = "R" , CharSet=UTF-8`},
			[]Challenge{ch("basic", nil), {Scheme: "negotiate", Token68: "abc+/12==", Params: pm{}},
				ch("basic", pm{"realm": "R", "charset": "UTF-8"})}},
		{[]string{`Digest realm="R", nonce="n", qop="auth", Basic realm="R"`},
			[]Challenge{ch("digest", pm{"realm": "R", "nonce": "n", "qop": "auth"}), ch("basic", pm{"realm": "R"})}},
		{[]string{`Basic, , Bearer`}, []Challenge{ch("basic", nil), ch("bearer", nil)}},
		// Malformed: a quoted string without its end, a parameter twice, a
		// parameter without its value, bytes after a value; the rest of
		// the field is not read (#43).
		{[]string{``, `,`, `Basic realm="unterminated`}, []Challenge{bad(ch("basic", nil))}},
		{[]string{`Basic realm="public", REALM="private", Bearer realm=x`},
			[]Challenge{bad(ch("basic", pm{"realm": "private"})), ch("bearer", pm{"realm": "x"})}},
		{[]string{`Basic realm="corp", charset=`}, []Challenge{bad(ch("basic", pm{"realm": "corp"}))}},
		{[]string{`Basic realm="corp", charset = , Basic realm=x`}, []Challenge{bad(ch("basic", pm{"realm": "corp"}))}},
		{[]string{`Basic realm="corp"junk`, `Bearer realm=x`}, []Challenge{bad(ch("basic", pm{"realm": "corp"})), ch("bearer", pm{"realm": "x"})}},
		{[]string{`Basic realm="corp" junk, Basic realm=x`}, []Challenge{bad(ch("basic", pm{"realm": "corp"}))}},
		{[]string{`Basic realm=corp;x`}, []Challenge{bad(ch("basic", pm{"realm": "corp"}))}},
		{[]string{`Basic	realm=corp`}, []Challenge{bad(ch("basic", nil))}},
		// After a comma, neither a parameter nor a challenge.
		{[]string{`Basic realm="corp", "junk"`, `Bearer realm=x`}, []Challenge{bad(ch("basic", pm{"realm": "corp"})), ch("bearer", pm{"realm": "x"})}},
		{[]string{`Basic realm="corp", =x`}, []Challenge{bad(ch("basic", pm{"realm": "corp"}))}},
		{[]string{`Basic, "junk"`}, []Challenge{bad(ch("basic", nil))}},
	} {
		if got := ParseChallenges(tc.in); !reflect.DeepEqual(got, tc.want) {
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
// repository URL only after a 401 with a Basic Challenge, never to a
// repository that serves the file without (#43; observed with Leiningen
// 2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0), and as Digest
// authentication when the 401 offers Digest too (#162).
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
			// Apache HttpClient 4.5 reads the field that starts with Basic,
			// malformed or not, and no Basic after another scheme in its
			// field (#56; observed with Maven 3.10.3's HttpClient).
			{"Basic without the end of its quote", `Basic realm="r`, 401, [][]string{nil, {latin1}}},
			{"Basic after another scheme", `Negotiate, Basic realm="r"`, 401, [][]string{nil}},
			// A Basic and a Digest challenge, in either order: answered
			// with Digest, which jvmup cannot send; with Basic when the
			// Digest challenge has no nonce (#162; observed with Leiningen
			// 2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0).
			{"Basic and Digest", "Basic realm=\"r\"\nDigest realm=\"r\", nonce=\"n\", qop=\"auth\"", 401, [][]string{nil}},
			{"Digest and Basic", "Digest realm=\"r\", nonce=\"n\", qop=\"auth\"\nBasic realm=\"r\"", 401, [][]string{nil}},
			{"Digest without a nonce", "Basic realm=\"r\"\nDigest realm=\"r\"", 401, [][]string{nil, {latin1}}},
		} {
			t.Run(tool+" "+tc.name, func(t *testing.T) {
				srv, seen := ivyRepo(t, tc.status, tc.challenge)
				withUser := strings.Replace(srv.URL, "://", "://u%C3%A9:p%C3%A9%E2%82%AC@", 1) + "/m2/"
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool})
				_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: withUser}, "g", "a")
				if strings.HasPrefix(tc.name, "Basic and") || strings.HasPrefix(tc.name, "Digest and") {
					if err == nil || !strings.Contains(err.Error(), "not sent: the repository asks for Digest authentication, which jvmup cannot send") {
						t.Errorf("error %v, want that Digest was asked for", err)
					}
				}
				// Nothing sent means nothing sent later either.
				got := seen()
				sentLater := len(tc.want) == 1 && len(got) > 1 && got[1] != nil
				if len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) || sentLater {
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

// HttpClient 4.5 reads the parameters after a challenge's scheme as
// HttpCore 4.4's header elements: each realm is what AuthScope carried for
// that WWW-Authenticate field with HttpClient 4.5.14 and HttpCore 4.4.16
// on JDK 21.0.13, none for null (#98).
func TestHTTPClientParams(t *testing.T) {
	const none = "<null>"
	for _, tc := range []struct {
		field, realm string
		empty        bool
	}{
		{`Basic realm="p`, "p", false},
		{`Basic realm="p", realm="q"`, "q", false},
		{`Basic realm="p" realm="q"`, "p realm=q", false},
		{`Basic realm=a  b ; charset=x`, "a b", false},
		{`Basic realm=a  b ; charset=x, realm`, none, false},
		{`Basic  realm = "x" `, "x", false},
		{`Basic realm="a\"b\c\d"`, `a"b\c\d`, false},
		{`Basic ;realm=x`, none, true},
		{`Basic foo, realm=x;y=z`, "x", false},
		{`Basic realm="x"y, foo`, "xy", false},
		{`Basic realm=""`, "", false},
		{`Basic REALM=Up, Realm=Down`, "Down", false},
		{`Basic realm="a, b"`, "a, b", false},
		{"Basic\trealm=t", "t", false},
		{`Basic realm=x=y`, "x=y", false},
		{`Basic realm`, none, false},
		{`Basic =x`, none, false},
		{`Basic`, none, true},
		{`Basic ,`, none, true},
		{"Basic realm=\"\xc3\xa9\"", "\u00c3\u00a9", false},
		{`Basic realm="a\`, "a", false},
	} {
		c, ok := httpClientChallenges([]string{tc.field})["basic"]
		if !ok {
			t.Errorf("%q: no Basic challenge", tc.field)
			continue
		}
		realm, named := c.params["realm"]
		if !named {
			realm = none
		} else {
			realm = headerChars(realm)
		}
		if realm != tc.realm || c.empty != tc.empty {
			t.Errorf("%q: realm %q empty %v, want %q %v", tc.field, realm, c.empty, tc.realm, tc.empty)
		}
	}
	// The key is the text up to the first white space.
	for _, field := range []string{`Basic,realm="x"`, `Basic="x"`, `Basic;realm=x`} {
		if _, ok := httpClientChallenges([]string{field})["basic"]; ok {
			t.Errorf("%q: read as a Basic challenge", field)
		}
	}
}

// ivyRealm keys a realm as Ivy's Credentials.buildKey does: blank (Java's
// trim) is none, anything else is kept as written (#98).
func TestIvyRealm(t *testing.T) {
	for in, want := range map[string]string{"": "", " ": "", "\t\x00 ": "", " R ": " R ", "\u00a0": "\u00a0", "R": "R"} {
		if got := ivyRealm(in); got != want {
			t.Errorf("ivyRealm(%q) = %q, want %q", in, got, want)
		}
	}
}

// The JDK splits jdk.http.auth.*.disabledSchemes at commas and the white
// space around them, drops the empty strings at the end and lower-cases
// each (schemesListToSet in JDK 21 and 25): " digest" keeps its space and
// disables nothing (observed with JDK 21.0.13 and 25) (#98).
func TestJDKDisabledSchemes(t *testing.T) {
	for _, tc := range []struct {
		scheme, value string
		set           bool
		want          []string
	}{
		{"https", "", false, []string{"basic"}},
		{"http", "", false, nil},
		{"https", "", true, nil},
		{"http", "NTLM , Digest ,", true, []string{"ntlm", "digest"}},
		{"http", " digest ,", true, []string{" digest"}},
		{"http", ",Digest", true, []string{"", "digest"}},
		{"http", ",,", true, nil},
	} {
		props := map[string]jvmProperty{}
		name, _ := jdkDisabledSchemes(props, tc.scheme)
		if tc.set {
			props[name] = jvmProperty{tc.value, "test"}
		}
		if _, got := jdkDisabledSchemes(props, tc.scheme); !slices.Equal(got, tc.want) {
			t.Errorf("%s %q: %q, want %q", tc.scheme, tc.value, got, tc.want)
		}
	}
}

// Ivy over the JDK answers a 401 for that request only: after a redirect
// to the same host, also into the same folder, HttpURLConnection sends no
// Authorization until the new location answers with a 401, which it
// answers again; HttpClient 4.5.14 keeps answering the host (observed with
// Ant 1.10.15 and Ivy 2.5.3) (#115).
func TestIvyJDKAnswerOnSameHostRedirect(t *testing.T) {
	isolateAnt(t)
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "u", Password: "p", Ivy: true, Source: "ivysettings.xml"}}
	for _, tc := range []struct {
		name, to string
		// asks is whether the new location asks for credentials.
		asks bool
		want []string
	}{
		{"another folder that asks", "/b/", true, []string{"/a/ -", "/a/ auth", "/b/ -", "/b/ auth"}},
		{"another folder that does not ask", "/b/", false, []string{"/a/ -", "/a/ auth", "/b/ -"}},
		{"a folder below", "/a/moved/", true, []string{"/a/ -", "/a/ auth", "/a/moved/ -", "/a/moved/ auth"}},
	} {
		for _, client := range []string{model.ClientIvy, model.ClientIvyHTTPClient} {
			t.Run(tc.name+" "+client, func(t *testing.T) {
				var mu sync.Mutex
				var log []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					where := "/a/"
					if strings.HasPrefix(r.URL.Path, tc.to) {
						where = tc.to
					}
					auth := "-"
					if r.Header.Get("Authorization") != "" {
						auth = "auth"
					}
					mu.Lock()
					log = append(log, where+" "+auth)
					mu.Unlock()
					if auth == "-" && (where == "/a/" || tc.asks) {
						w.Header().Set("WWW-Authenticate", `Basic realm="R"`)
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					if where == "/a/" {
						http.Redirect(w, r, tc.to+strings.TrimPrefix(r.URL.Path, "/a/"), http.StatusFound)
						return
					}
					io.WriteString(w, useProxyMetadata)
				}))
				t.Cleanup(srv.Close)
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
				got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/a/", Client: client}, "g", "a")
				if err != nil || !slices.Equal(got, []string{"1.0"}) {
					t.Errorf("versions %q, %v", got, err)
				}
				want := tc.want
				if client == model.ClientIvyHTTPClient {
					// HttpClient keeps answering the host it authenticated.
					want = []string{"/a/ -", "/a/ auth", tc.to + " auth"}
				}
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(log, want) {
					t.Errorf("requests %q, want %q", log, want)
				}
			})
		}
	}
}

// isolateAnt keeps the developer's Ant settings out of a test: no JVM
// options in the environment, no rc files (#115).
func isolateAnt(t *testing.T) {
	t.Helper()
	unsetRepoEnv(t, "corp")
	home := t.TempDir()
	for _, k := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "ANT_OPTS", "ANT_ARGS", "HOMEDRIVE", "HOMEPATH"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ANT_HOME", filepath.Join(home, "ant"))
	conf := antSystemConf
	antSystemConf = filepath.Join(home, "ant.conf")
	t.Cleanup(func() { antSystemConf = conf })
}

// The JDK's answer in UTF-8, after a challenge that asks for it, does not
// follow a redirect either (#115).
func TestIvyJDKUTF8AnswerOnSameHostRedirect(t *testing.T) {
	isolateAnt(t)
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "u", Password: "pä", Ivy: true, Source: "ivysettings.xml"}}
	utf8 := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:pä"))
	var mu sync.Mutex
	var log []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		where := "/a/"
		if strings.HasPrefix(r.URL.Path, "/b/") {
			where = "/b/"
		}
		mu.Lock()
		log = append(log, where+" "+map[bool]string{true: "auth", false: "-"}[auth != ""])
		mu.Unlock()
		switch {
		case where == "/b/":
			io.WriteString(w, useProxyMetadata)
		case auth == "":
			w.Header().Set("WWW-Authenticate", `Basic realm="R"`)
			w.WriteHeader(http.StatusUnauthorized)
		case auth != utf8:
			w.Header().Set("WWW-Authenticate", `Basic realm="R", charset="UTF-8"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.Redirect(w, r, "/b/"+strings.TrimPrefix(r.URL.Path, "/a/"), http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
	got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/a/", Client: model.ClientIvy}, "g", "a")
	if err != nil || !slices.Equal(got, []string{"1.0"}) {
		t.Errorf("versions %q, %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"/a/ -", "/a/ auth", "/a/ auth", "/b/ -"}; !slices.Equal(log, want) {
		t.Errorf("requests %q, want %q", log, want)
	}
}

// The 401 of the new location costs one more step of the JDK's redirect
// budget: with http.maxRedirects=3 (a 401, a redirect, a 401) it stays
// unanswered, with 4 it is answered (observed with Ant 1.10.15, Ivy 2.5.3
// and ANT_OPTS) (#115).
func TestIvyJDKAnswerAfterRedirectBudget(t *testing.T) {
	isolateAnt(t)
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "u", Password: "p", Ivy: true, Source: "ivysettings.xml"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="R"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/a/"); ok {
			http.Redirect(w, r, "/b/"+rest, http.StatusFound)
			return
		}
		io.WriteString(w, useProxyMetadata)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		max string
		ok  bool
	}{{"3", false}, {"4", true}} {
		t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.maxRedirects="+tc.max)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
		got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/a/", Client: model.ClientIvy}, "g", "a")
		if ok := err == nil && slices.Equal(got, []string{"1.0"}); ok != tc.ok {
			t.Errorf("http.maxRedirects=%s: versions %q, %v; want found: %v", tc.max, got, err, tc.ok)
		}
	}
}
