package metadata

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
// also not after a redirect (observed with sbt 1.11.7 and 2.1.3) (#53).
// sbt 1.11.7's coursier 2.1.23 sends one more request without credentials
// when a 4xx names a realm it had not seen: before an entry it picks for
// that realm, and before it gives up (observed with sbt 1.13.1) (#80).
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
		want, old             []string // old: sbt 1.11.7, when it differs
		found                 bool
	}{
		{"the realm of the challenge", "{B}/s4", "", []model.Credential{sbt("localhost", "R1", "u1"), sbt("localhost", "R2", "u2")},
			[]string{"B /s4 -", "B /s4 u2"}, []string{"B /s4 -", "B /s4 -", "B /s4 u2"}, true},
		{"an entry without a realm comes before the realm's", "{B}/s3", "", []model.Credential{sbt("localhost", "R", "uR"), sbt("localhost", "", "u0")},
			[]string{"B /s3 -", "B /s3 u0"}, nil, false},
		{"each host its own entry", "{A}/s1r", "", []model.Credential{sbt("127.0.0.1", "RA", "uA"), sbt("localhost", "RB", "uB")},
			[]string{"A /s1r -", "A /s1r uA", "B /s1rb -", "B /s1rb uB"},
			[]string{"A /s1r -", "A /s1r -", "A /s1r uA", "B /s1rb -", "B /s1rb -", "B /s1rb uB"}, true},
		{"each host its own entry, without realms", "{A}/s1", "", []model.Credential{sbt("127.0.0.1", "", "uA"), sbt("localhost", "", "uB")},
			[]string{"A /s1 -", "A /s1 uA", "B /s1b -", "B /s1b uB"}, nil, true},
		{"coursier's entry for the target is not sent", "{A}/s6", "{B} uB:pB", nil,
			[]string{"A /s6 -", "B /s6b -"}, []string{"A /s6 -", "B /s6b -", "B /s6b -"}, false},
	} {
		for _, version := range []string{"1.11.7", "2.1.3"} {
			t.Run(version+": "+tc.name, func(t *testing.T) {
				fakeRetryClock(t)
				a, b, seen := hopRepos(t, hopRules)
				r := strings.NewReplacer("{A}", a, "{B}", b)
				t.Setenv("COURSIER_CREDENTIALS", r.Replace(tc.coursier))
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: version, Concurrency: 1,
					Build: &model.BuildConfig{Credentials: tc.creds}})
				vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: r.Replace(tc.start)}, "org.example", "lib")
				want := tc.want
				if version == "1.11.7" && tc.old != nil {
					want = tc.old
				}
				if got := seen(); !reflect.DeepEqual(got, want) {
					t.Errorf("requests %q, want %q", got, want)
				}
				if found := vs != nil && err == nil; found != tc.found {
					t.Errorf("found %v (%v, %v)", found, vs, err)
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

// Coursier's own entry for a host wins over an sbt credentials file in
// ~/.sbt, which scala-cli, Mill, bleep, Pants and Bazel never read: it goes
// after the 401, as without the file. The file's entry still goes where
// coursier has none it could send there (#249).
func TestCoursierEntryOverSbtFile(t *testing.T) {
	const good, realm, other = "127.0.0.1 cu:cp", "127.0.0.1(Realm) cu:cp", "127.0.0.1(Other) cu:cp"
	bazel := &model.BuildConfig{RulesJVMExternal: "6.7", BazelResolvers: map[string]string{"corp": "coursier"}, BazelNetrc: map[string]string{"corp": "coursier"}}
	mixed := &model.BuildConfig{RulesJVMExternal: "7.2", BazelResolvers: map[string]string{"corp": model.BazelMixedResolvers}}
	resolver := func(name string) *model.BuildConfig {
		return &model.BuildConfig{RulesJVMExternal: "7.2", BazelResolvers: map[string]string{"corp": name}, BazelNetrc: map[string]string{"corp": "resolver"}}
	}
	pants := t.TempDir()
	writeFiles(t, pants, map[string]string{"credentials.properties": "r.host=127.0.0.1\nr.username=cu\nr.password=cp\n"})
	for _, tc := range []struct {
		name, tool, version, client, coursier string
		build                                 *model.BuildConfig
		netrc                                 bool
		want                                  []string
	}{
		{name: "scala-cli 1.20.0", tool: "scala-cli", version: "1.20.0", coursier: "http://{host} cu:cp", want: []string{"", "cu"}},
		{name: "scala-cli 1.20.0, a realm", tool: "scala-cli", version: "1.20.0", coursier: "http://{host}(Realm) cu:cp", want: []string{"", "cu"}},
		{name: "scala-cli 1.19.0", tool: "scala-cli", version: "1.19.0", coursier: good, want: []string{"", "cu"}},
		{name: "scala-cli 1.19.0, a realm", tool: "scala-cli", version: "1.19.0", coursier: realm, want: []string{"", "cu"}},
		{name: "Mill 1.1.10", tool: "mill", version: "1.1.10", coursier: good, want: []string{"", "cu"}},
		{name: "bleep", tool: "bleep", version: "0.0.13", coursier: good, want: []string{"", "cu"}},
		// Pants gives its coursier no environment: the entry is in a file.
		{name: "Pants", tool: "pants", version: "2.31.0", build: &model.BuildConfig{ProxyProperties: model.JVMProperties{"coursier.config-dir": pants}}, want: []string{"", "cu"}},
		{name: "Bazel's coursier", tool: "bazel", version: "8.9.0", coursier: good, build: bazel, want: []string{"", "cu"}},
		{name: "~/.netrc for Bazel's coursier", tool: "bazel", version: "8.9.0", build: bazel, netrc: true, want: []string{"", "nu"}},
		{name: "~/.netrc for Bazel's maven resolver", tool: "bazel", version: "8.9.0", build: resolver("maven"), netrc: true, want: []string{"", "nu"}},
		{name: "~/.netrc for Bazel's gradle resolver", tool: "bazel", version: "8.9.0", build: resolver("gradle"), netrc: true, want: []string{"", "nu"}},
		{name: "~/.netrc not read by Bazel's coursier", tool: "bazel", version: "8.9.0", netrc: true, want: []string{"su"}},
		// Coursier sends nothing for another realm, and jvmup no other login.
		{name: "another realm", tool: "scala-cli", version: "1.19.0", coursier: other, want: []string{""}},
		// Entries coursier would not send there leave the file's.
		{name: "no entry", tool: "scala-cli", version: "1.20.0", want: []string{"su"}},
		{name: "another host", tool: "scala-cli", version: "1.20.0", coursier: "repo.example.com cu:cp", want: []string{"su"}},
		{name: "https only", tool: "scala-cli", version: "1.20.0", coursier: good, want: []string{"su"}},
		{name: "a port before coursier 2.1.27", tool: "scala-cli", version: "1.19.0", coursier: "http://{host} cu:cp", want: []string{"su"}},
		{name: "installs of different resolvers", tool: "bazel", version: "8.9.0", coursier: good, build: mixed, want: []string{"su"}},
		// Coursier does not read a repository of another client.
		{name: "a client of its own", tool: "scala-cli", version: "1.20.0", client: model.ClientIvy, coursier: "http://{host} cu:cp", want: []string{"su"}},
		// Tools without coursier keep the order they had.
		{name: "Gradle", tool: "gradle", version: "9.9.4", coursier: "http://{host} cu:cp", want: []string{"su"}},
		{name: "a tool jvmup does not know", tool: "mytool", coursier: "http://{host} cu:cp", want: []string{"cu"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearProxyEnv(t)
			unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
			unsetRepoEnv(t, "corp")
			fakeRetryClock(t)
			s, seen := heldServer(t, 401)
			if tc.coursier != "" {
				t.Setenv("COURSIER_CREDENTIALS", strings.ReplaceAll(tc.coursier, "{host}", strings.TrimPrefix(s.URL, "http://")))
			}
			home := t.TempDir()
			files := map[string]string{".sbt/.credentials": "realm=Realm\nhost=127.0.0.1\nuser=su\npassword=sp\n"}
			if tc.netrc {
				files[".netrc"] = "machine 127.0.0.1 login nu password np\n"
			}
			writeFiles(t, home, files)
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Concurrency: 1, Build: tc.build})
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL, Client: tc.client}, "org.example", "lib")
			var users []string
			for _, a := range seen() {
				data, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
				user, _, _ := strings.Cut(string(data), ":")
				users = append(users, user)
			}
			if !reflect.DeepEqual(users, tc.want) {
				t.Errorf("users %q, want %q, error %v", users, tc.want, err)
			}
		})
	}
}

// The user and password in a repository's URL win over an sbt credentials
// file in ~/.sbt for every tool but sbt; a settings.xml server of JBang's
// and JVMUP_REPO_<ID>_* still win over the URL's (#249).
func TestURLLoginOverSbtFile(t *testing.T) {
	for _, tc := range []struct {
		name, tool, version, settings, env, want string
		alone                                    string // the only variable set, JVMUP_REPO_CORP_<alone>
	}{
		// A password alone is not sent; a user alone goes, with no password,
		// as without the sbt file (#253).
		{name: "JBang, a password alone", tool: "scripts", alone: "PASSWORD", want: "uu"},
		{name: "Maven 3.10.3, a password alone", tool: "maven", version: "3.10.3", alone: "PASSWORD", want: "uu"},
		{name: "Gradle, a password alone", tool: "gradle", version: "9.9.4", alone: "PASSWORD", want: "uu"},
		{name: "scala-cli, a password alone", tool: "scala-cli", version: "1.20.0", alone: "PASSWORD", want: "uu"},
		{name: "JBang, a user alone", tool: "scripts", alone: "USERNAME", want: "x:"},
		{name: "JBang", tool: "scripts", want: "uu"},
		{name: "JBang, a server", tool: "scripts", settings: "corp", want: "mu"},
		{name: "JBang, a server for another repository", tool: "scripts", settings: "other", want: "uu"},
		{name: "JBang, variables", tool: "scripts", env: "eu", want: "eu"},
		{name: "Maven of no known version", tool: "maven", want: "uu"},
		{name: "Maven 3.8.8", tool: "maven", version: "3.8.8", want: "uu"},
		{name: "Maven 3.9.16", tool: "maven", version: "3.9.16", want: "uu"},
		{name: "Maven 3.10.3", tool: "maven", version: "3.10.3", want: "uu"},
		{name: "Leiningen", tool: "leiningen", want: "uu"},
		{name: "scala-cli", tool: "scala-cli", version: "1.20.0", want: "uu"},
		{name: "Gradle", tool: "gradle", version: "9.9.4", want: "uu"},
		{name: "Pants", tool: "pants", want: "uu"},
		{name: "Please", tool: "please", want: "uu"},
		// They send no user and password of a URL (#279).
		{name: "JeKa", tool: "jeka", want: "su"},
		{name: "bleep", tool: "bleep", want: "su"},
		{name: "Amper", tool: "amper", want: "su"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearProxyEnv(t)
			unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
			unsetRepoEnv(t, "corp")
			fakeRetryClock(t)
			if tc.env != "" {
				t.Setenv("JVMUP_REPO_CORP_USERNAME", tc.env)
				t.Setenv("JVMUP_REPO_CORP_PASSWORD", "ep")
			}
			if tc.alone != "" {
				t.Setenv("JVMUP_REPO_CORP_"+tc.alone, "x")
			}
			s, seen := heldServer(t, 401)
			home := t.TempDir()
			files := map[string]string{".sbt/.credentials": "realm=Realm\nhost=127.0.0.1\nuser=su\npassword=sp\n"}
			if tc.settings != "" {
				files[".m2/settings.xml"] = "<settings><servers><server><id>" + tc.settings + "</id><username>mu</username><password>mp</password></server></servers></settings>"
			}
			writeFiles(t, home, files)
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Concurrency: 1})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: strings.Replace(s.URL, "http://", "http://uu:up@", 1)}, "org.example", "lib")
			users := map[string]bool{}
			for _, a := range seen() {
				if a != "" {
					data, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
					user, pass, _ := strings.Cut(string(data), ":")
					if pass == "" {
						user += ":"
					}
					users[user] = true
				}
			}
			if len(vs) == 0 || !reflect.DeepEqual(users, map[string]bool{tc.want: true}) {
				t.Errorf("users %v, want %s; versions %v, error %v", users, tc.want, vs, err)
			}
		})
	}
}

// chainServer answers a request without the credential user:pass with a
// 401 carrying challenge (none when ""), and one with it with next (a
// redirect when next is a URL, the metadata when ""). It records the
// Authorization headers, decoded ("-" for none).
func chainServer(t *testing.T, user, pass, challenge string, next func() string, seen *[]string, mu *sync.Mutex) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := "-"
		if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Basic "); ok {
			d, _ := base64.StdEncoding.DecodeString(v)
			got = string(d)
		}
		mu.Lock()
		*seen = append(*seen, got)
		mu.Unlock()
		if got != user+":"+pass {
			if challenge != "" {
				w.Header().Set("WWW-Authenticate", challenge)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if to := next(); to != "" {
			http.Redirect(w, r, to+r.URL.Path, http.StatusFound)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(s.Close)
	return s
}

// sbt's Ivy answers each 401 of a redirect chain through the JDK, also one
// from the same host on another port, which gets the host's entry again,
// and each in the charset its own challenge names (#53).
func TestSbtIvyChainSameHost(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		name, challengeA, challengeB string
		want                         []string
	}{
		{"another port", `Basic realm="R"`, `Basic realm="R"`,
			[]string{"-", "u:p\xe4", "-", "u:p\xe4"}},
		{"UTF-8, then ISO-8859-1", `Basic realm="R", charset="UTF-8"`, `Basic realm="R"`,
			[]string{"-", "u:pä", "-", "u:p\xe4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			var seen []string
			b := chainServer(t, "u", "p\xe4", tc.challengeB, func() string { return "" }, &seen, &mu)
			// The UTF-8 hop accepts what it asked for.
			passA := "p\xe4"
			if strings.Contains(tc.challengeA, "UTF-8") {
				passA = "pä"
			}
			a := chainServer(t, "u", passA, tc.challengeA, func() string { return b.URL }, &seen, &mu)
			creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "u", Password: "pä", Source: "sbt's credentials for host 127.0.0.1", Optional: true}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: creds}})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL, Client: model.ClientIvy}, "org.example", "lib")
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(seen, tc.want) || vs == nil || err != nil {
				t.Errorf("requests %q (%v, %v), want %q", seen, vs, err, tc.want)
			}
		})
	}
}

// JVMUP_REPO_<ID>_USERNAME or _PASSWORD alone overrides that field of
// sbt's entry for the host, sent with the first request (#53).
func TestSbtCredentialsEnvField(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	for _, tc := range []struct{ env, value, want string }{
		{"JVMUP_REPO_CORP_PASSWORD", "envp", "u0:envp"},
		{"JVMUP_REPO_CORP_USERNAME", "envu", "envu:p0"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			unsetRepoEnv(t, "corp")
			t.Setenv(tc.env, tc.value)
			var mu sync.Mutex
			var seen []string
			s := chainServer(t, strings.Split(tc.want, ":")[0], strings.Split(tc.want, ":")[1], `Basic realm="R"`, func() string { return "" }, &seen, &mu)
			creds := []model.Credential{
				{Host: "127.0.0.1", Realm: "R", Username: "uR", Password: "pR", Source: "sbt's credentials for host 127.0.0.1", Optional: true},
				{Host: "127.0.0.1", Username: "u0", Password: "p0", Source: "sbt's credentials for host 127.0.0.1", Optional: true}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "2.1.3", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: creds}})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "org.example", "lib")
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(seen, []string{tc.want}) || vs == nil || err != nil {
				t.Errorf("requests %q (%v, %v), want %q", seen, vs, err, tc.want)
			}
		})
	}
}

// coursier follows no redirect from https to http (FileCache's
// followHttpsToHttpRedirections is false), so no credentials go there in
// clear text; it follows one from http to https (#53).
func TestRedirectTargetDowngrade(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"https://a.example/m2/x", "http://b.example/m2/x", false},
		{"https://a.example/m2/x", "HTTP://a.example/m2/x", false},
		{"http://a.example/m2/x", "https://b.example/m2/x", true},
		{"https://a.example/m2/x", "https://b.example/m2/x", true},
		{"http://a.example/m2/x", "/other/x", true},
		{"http://a.example/m2/x", "ftp://b.example/x", false},
	} {
		u, _ := url.Parse(tc.from)
		resp := &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {tc.to}}}
		if _, ok, err := redirectTarget(resp, u, u.Scheme); ok != tc.ok || err != nil {
			t.Errorf("%s -> %s: %v", tc.from, tc.to, ok)
		}
	}
	if _, ok, _ := redirectTarget(&http.Response{StatusCode: http.StatusFound, Header: http.Header{}}, &url.URL{Scheme: "http", Host: "a.example"}, "http"); ok {
		t.Error("a redirect without a Location is followed")
	}
}

// A lookup that runs out of hops just as the repository may be sent
// credentials fails, as coursier's maxRedirections counts the retries too;
// it does not take the anonymous answer as the last (#53).
func TestCoursierHopBudget(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	fakeRetryClock(t)
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscanf(r.URL.Path, "/r%d/", &n)
		if n < maxCoursierHops {
			http.Redirect(w, r, fmt.Sprintf("%s/r%d/%s", s.URL, n+1, strings.SplitN(r.URL.Path, "/", 3)[2]), http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	t.Setenv("COURSIER_CREDENTIALS", s.URL+" u:p")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1", Concurrency: 1})
	vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/r0"}, "org.example", "lib")
	if err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Errorf("got %v, %v", vs, err)
	}
}
