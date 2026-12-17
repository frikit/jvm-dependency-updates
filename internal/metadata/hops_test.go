package metadata

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// hopRule answers the requests under a path prefix: without one of users
// a 401 with a Basic challenge for realm (none when ""), then a 302 to
// redirect (with "{A}" and "{B}" for the two hosts) and the rest of the
// path, else the metadata.
type hopRule struct {
	users           []string
	realm, redirect string
}

// hopRepos serves rules on two hosts, A (127.0.0.1) and B (localhost on
// another port), and records each request as "A /path user" or
// "B /path -" for one without credentials.
func hopRepos(t *testing.T, rules map[string]hopRule) (a, b string, seen func() []string) {
	t.Helper()
	var mu sync.Mutex
	var log []string
	var aURL, bURL string
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			who := "-"
			if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Basic "); ok {
				d, _ := base64.StdEncoding.DecodeString(v)
				who, _, _ = strings.Cut(string(d), ":")
			}
			prefix, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
			mu.Lock()
			log = append(log, name+" /"+prefix+" "+who)
			mu.Unlock()
			rule := rules[prefix]
			if len(rule.users) > 0 {
				ok := false
				for _, u := range rule.users {
					user, pass, _ := strings.Cut(u, ":")
					gu, gp, has := r.BasicAuth()
					ok = ok || has && gu == user && gp == pass
				}
				if !ok {
					challenge := "Basic"
					if rule.realm != "" {
						challenge += ` realm="` + rule.realm + `"`
					}
					w.Header().Set("WWW-Authenticate", challenge)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			if rule.redirect != "" {
				to := strings.NewReplacer("{A}", aURL, "{B}", bURL).Replace(rule.redirect)
				http.Redirect(w, r, to+strings.TrimPrefix(r.URL.Path, "/"+prefix), http.StatusFound)
				return
			}
			fmt.Fprint(w, fixture)
		})
	}
	sa := httptest.NewServer(handler("A"))
	t.Cleanup(sa.Close)
	sb := httptest.NewServer(handler("B"))
	t.Cleanup(sb.Close)
	aURL, bURL = sa.URL, strings.Replace(sb.URL, "127.0.0.1", "localhost", 1)
	return aURL, bURL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), log...)
	}
}

// The redirect and realm scenarios observed against a logging repository
// with two hosts (#53).
var hopRules = map[string]hopRule{
	// A asks for uA, then redirects to B, which asks for uB in realm RB.
	"s1": {users: []string{"uA:pA"}, redirect: "{B}/s1b"}, "s1b": {users: []string{"uB:pB"}, realm: "RB"},
	// A asks for uA in realm RA and redirects to B (realm RB).
	"s1r": {users: []string{"uA:pA"}, realm: "RA", redirect: "{B}/s1rb"}, "s1rb": {users: []string{"uB:pB"}, realm: "RB"},
	// A redirects to itself, both asking for uA.
	"s2": {users: []string{"uA:pA"}, redirect: "{A}/s2x"}, "s2x": {users: []string{"uA:pA"}},
	"s2r": {users: []string{"uA:pA"}, realm: "R", redirect: "{A}/s2rx"}, "s2rx": {users: []string{"uA:pA"}, realm: "R"},
	// B asks for uR in realm R.
	"s3": {users: []string{"uR:pR"}, realm: "R"},
	// B asks for u2 in realm R2.
	"s4": {users: []string{"u2:p2"}, realm: "R2"},
	// A redirects to B, which asks for uB and redirects back to A, which
	// asks for uA in realm RA.
	"s5": {redirect: "{B}/s5b"}, "s5b": {users: []string{"uB:pB"}, redirect: "{A}/s5c"}, "s5c": {users: []string{"uA:pA"}, realm: "RA"},
	// A redirects to B, which asks for uB in realm RB.
	"s6": {redirect: "{B}/s6b"}, "s6b": {users: []string{"uB:pB"}, realm: "RB"},
	// B asks for u0 in realm R.
	"s7": {users: []string{"u0:p0"}, realm: "R"},
	// B asks for uR without naming a realm.
	"s8": {users: []string{"uR:pR"}},
}

// A tool that resolves with coursier picks its credentials at each hop,
// as coursier's CacheUrl does (v2.1.27): at a redirect, the first entry
// for the new URL without a realm, held back until that URL asks; at a 4xx,
// the entry in hand, or else the first for the URL without a realm or with
// the challenge's realm. An entry without a realm for a host is taken
// before those with one (observed with scala-cli 1.20.0 and Mill 1.4.1
// and COURSIER_CREDENTIALS) (#53).
func TestCoursierHops(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		name, start, creds string
		want               []string
	}{
		{"each host its own entry", "{A}/s1", "{A} uA:pA\n{B} uB:pB",
			[]string{"A /s1 -", "A /s1 uA", "B /s1b -", "B /s1b uB"}},
		{"the same host after a redirect: picked again, held back", "{A}/s2", "{A} uA:pA",
			[]string{"A /s2 -", "A /s2 uA", "A /s2x -", "A /s2x uA"}},
		{"the same host after a redirect: a realm's entry waits for its challenge", "{A}/s2r", "{A}(R) uA:pA",
			[]string{"A /s2r -", "A /s2r uA", "A /s2rx -", "A /s2rx uA"}},
		{"an entry without a realm comes before the realm's", "{B}/s3", "{B}(R) uR:pR\n{B} u0:p0",
			[]string{"B /s3 -", "B /s3 u0"}},
		{"the realm of the challenge", "{B}/s4", "{B}(R1) u1:p1\n{B}(R2) u2:p2",
			[]string{"B /s4 -", "B /s4 u2"}},
		{"a chain of redirects", "{A}/s5", "{B} uB:pB\n{A}(RA) uA:pA",
			[]string{"A /s5 -", "B /s5b -", "B /s5b uB", "A /s5c -", "A /s5c uA"}},
		{"no entry for the target", "{A}/s6", "{A} uA:pA",
			[]string{"A /s6 -", "B /s6b -"}},
	} {
		for _, tool := range []struct{ name, version string }{{"scala-cli", "1.20.0"}, {"mill", "1.4.1"}} {
			t.Run(tool.name+": "+tc.name, func(t *testing.T) {
				fakeRetryClock(t)
				a, b, seen := hopRepos(t, hopRules)
				r := strings.NewReplacer("{A}", a, "{B}", b)
				t.Setenv("COURSIER_CREDENTIALS", r.Replace(tc.creds))
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version, Concurrency: 1})
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: r.Replace(tc.start)}, "org.example", "lib")
				if got := seen(); !reflect.DeepEqual(got[:min(len(got), len(tc.want))], tc.want) {
					t.Errorf("requests %q, want %q first", got, tc.want)
				}
			})
		}
	}
}

// sbt's credentials are coursier's autoCredentials in sbt's coursier
// (CoursierInputsTasks.credentialsTask): picked by URL and realm at each
// hop, one per host and realm, and coursier's own entries are never sent,
// also not after a redirect (observed with sbt 1.11.7 and 2.1.3; sbt
// 1.11.7's coursier 2.1.23 sends one more request without credentials
// before them) (#53).
func TestSbtCoursierHops(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	sbt := func(host, realm, user string) model.Credential {
		return model.Credential{Host: host, Realm: realm, Username: user, Password: strings.Replace(user, "u", "p", 1),
			Source: "sbt's credentials for host " + host, Optional: true}
	}
	for _, tc := range []struct {
		name, start, coursier string
		creds                 []model.Credential
		want                  []string
	}{
		{"the realm of the challenge", "{B}/s4", "", []model.Credential{sbt("localhost", "R1", "u1"), sbt("localhost", "R2", "u2")},
			[]string{"B /s4 -", "B /s4 u2"}},
		{"an entry without a realm comes before the realm's", "{B}/s3", "", []model.Credential{sbt("localhost", "R", "uR"), sbt("localhost", "", "u0")},
			[]string{"B /s3 -", "B /s3 u0"}},
		{"each host its own entry", "{A}/s1r", "", []model.Credential{sbt("127.0.0.1", "RA", "uA"), sbt("localhost", "RB", "uB")},
			[]string{"A /s1r -", "A /s1r uA", "B /s1rb -", "B /s1rb uB"}},
		{"each host its own entry, without realms", "{A}/s1", "", []model.Credential{sbt("127.0.0.1", "", "uA"), sbt("localhost", "", "uB")},
			[]string{"A /s1 -", "A /s1 uA", "B /s1b -", "B /s1b uB"}},
		{"coursier's entry for the target is not sent", "{A}/s6", "{B} uB:pB", nil,
			[]string{"A /s6 -", "B /s6b -"}},
	} {
		for _, version := range []string{"1.11.7", "2.1.3"} {
			t.Run(version+": "+tc.name, func(t *testing.T) {
				fakeRetryClock(t)
				a, b, seen := hopRepos(t, hopRules)
				r := strings.NewReplacer("{A}", a, "{B}", b)
				t.Setenv("COURSIER_CREDENTIALS", r.Replace(tc.coursier))
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: version, Concurrency: 1,
					Build: &model.BuildConfig{Credentials: tc.creds}})
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: r.Replace(tc.start)}, "org.example", "lib")
				if got := seen(); !reflect.DeepEqual(got[:min(len(got), len(tc.want))], tc.want) {
					t.Errorf("requests %q, want %q first", got, tc.want)
				}
			})
		}
	}
}

// sbt's Ivy (useCoursier := false) answers a 401 through the JDK's
// Authenticator with sbt's entry for the host that asks and exactly the
// challenge's realm, else the host's entry without a realm; an entry for a
// realm answers no challenge without one (observed with sbt 1.11.7) (#53).
func TestSbtIvyRealms(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	sbt := func(host, realm, user string) model.Credential {
		return model.Credential{Host: host, Realm: realm, Username: user, Password: strings.Replace(user, "u", "p", 1),
			Source: "sbt's credentials for host " + host, Optional: true}
	}
	for _, tc := range []struct {
		name, start string
		creds       []model.Credential
		want        []string
	}{
		{"the realm of the challenge", "{B}/s4", []model.Credential{sbt("localhost", "R1", "u1"), sbt("localhost", "R2", "u2")},
			[]string{"B /s4 -", "B /s4 u2"}},
		{"the realm's entry before the one without", "{B}/s3", []model.Credential{sbt("localhost", "R", "uR"), sbt("localhost", "", "u0")},
			[]string{"B /s3 -", "B /s3 uR"}},
		{"the entry without a realm for another realm", "{B}/s7", []model.Credential{sbt("localhost", "", "u0")},
			[]string{"B /s7 -", "B /s7 u0"}},
		{"a realm's entry for a challenge without one", "{B}/s8", []model.Credential{sbt("localhost", "R", "uR")},
			[]string{"B /s8 -"}},
		{"each host its own entry", "{A}/s1r", []model.Credential{sbt("127.0.0.1", "RA", "uA"), sbt("localhost", "RB", "uB")},
			[]string{"A /s1r -", "A /s1r uA", "B /s1rb -", "B /s1rb uB"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, seen := hopRepos(t, hopRules)
			r := strings.NewReplacer("{A}", a, "{B}", b)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: tc.creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: r.Replace(tc.start), Client: model.ClientIvy}, "org.example", "lib")
			if got := seen(); !reflect.DeepEqual(got[:min(len(got), len(tc.want))], tc.want) || len(got) > len(tc.want) && strings.HasSuffix(tc.want[len(tc.want)-1], " -") && !strings.HasSuffix(got[len(tc.want)], " -") {
				t.Errorf("requests %q, want %q first", got, tc.want)
			}
		})
	}
}

// sbt's own credentials for a host win over an sbt credentials file in
// ~/.sbt that jvmup reads for it, as before: they are held back and picked
// at each request, and the file's entry is not sent in their place (#53).
func TestSbtCredentialsOverHomeFile(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	for _, client := range []string{"", model.ClientIvy} {
		t.Run("client "+client, func(t *testing.T) {
			_, b, seen := hopRepos(t, hopRules)
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".sbt/.credentials": "host=localhost\nuser=uF\npassword=pF\n"})
			creds := []model.Credential{{Host: "localhost", Realm: "R2", Username: "u2", Password: "p2", Source: "sbt's credentials for host localhost", Optional: true}}
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "2.1.3", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: b + "/s4", Client: client}, "org.example", "lib")
			if got, want := seen(), []string{"B /s4 -", "B /s4 u2"}; !reflect.DeepEqual(got, want) {
				t.Errorf("requests %q, want %q", got, want)
			}
		})
	}
}
