package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// ownHosts are a repository's host a, another port b and an https port s,
// each logging every request as its name, path and whose credentials it
// had. /ask/ takes only the repository's own credentials, /open/ asks for
// none; both redirect by the group. /auth-own/ and /auth-tok/ take only
// those credentials, /hop/ redirects to /auth-tok/.
type ownHosts struct {
	a, s *httptest.Server
	mu   sync.Mutex
	got  []string
}

func newOwnHosts(t *testing.T) *ownHosts {
	t.Helper()
	h := &ownHosts{}
	names := map[string]string{"": "-", basicBytes("own:ownsecret"): "own", basicBytes("tok:pw"): "tok", basicBytes("stale:pw"): "stale"}
	var to map[string]string
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			who := names[r.Header.Get("Authorization")]
			mode, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
			group, _, _ := strings.Cut(rest, "/")
			host := name
			if strings.HasPrefix(r.Host, "localhost") {
				host = "localhost"
			}
			h.mu.Lock()
			h.got = append(h.got, host+" /"+mode+"/"+group+" "+who)
			h.mu.Unlock()
			loc, redirects := to[strings.TrimRight(group, "0123456789")]
			switch {
			case mode == "ask" && who != "own", mode == "auth-own" && who != "own", mode == "auth-tok" && who != "tok":
				w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
				w.WriteHeader(http.StatusUnauthorized)
			case mode == "hop":
				w.Header().Set("Location", "/auth-tok/"+rest)
				w.WriteHeader(http.StatusFound)
			case (mode == "ask" || mode == "open") && redirects:
				w.Header().Set("Location", loc+rest)
				w.WriteHeader(http.StatusFound)
			default:
				fmt.Fprint(w, fixture)
			}
		})
	}
	h.a = httptest.NewServer(handler("a"))
	b := httptest.NewServer(handler("b"))
	h.s = httptest.NewTLSServer(handler("s"))
	for _, srv := range []*httptest.Server{h.a, b, h.s} {
		t.Cleanup(srv.Close)
	}
	u, err := url.Parse(h.a.URL)
	if err != nil {
		t.Fatal(err)
	}
	at := func(srv *httptest.Server, user string) string {
		return strings.Replace(srv.URL, "://", "://"+user+"@", 1)
	}
	to = map[string]string{
		"loc":        at(h.a, "tok:pw") + "/auth-tok/",
		"free":       at(h.a, "tok:pw") + "/any/",
		"chain":      at(h.a, "tok:pw") + "/hop/",
		"stale":      at(h.a, "stale:pw") + "/auth-own/",
		"staletok":   at(h.a, "stale:pw") + "/auth-tok/",
		"plain":      h.a.URL + "/auth-own/",
		"other":      at(b, "tok:pw") + "/auth-tok/",
		"otherstale": at(b, "stale:pw") + "/auth-own/",
		"otherplain": b.URL + "/auth-own/",
		"tls":        at(h.s, "tok:pw") + "/auth-tok/",
		"tlsstale":   at(h.s, "stale:pw") + "/auth-own/",
		"name":       "http://tok:pw@localhost:" + u.Port() + "/auth-tok/",
		"namestale":  "http://stale:pw@localhost:" + u.Port() + "/auth-own/",
	}
	return h
}

// A repository's own credentials from settings.xml and the userinfo of a
// redirect's Location, each lookup's requests in order (observed with Maven
// 3.8.8, 3.9.11, 3.10.2 and 3.10.3, and with 3.9.11 over Wagon, against
// logging servers, unless a comment here says otherwise) (#187). The repository's own credentials reach its own scheme,
// host and port only.
func TestLocationUserinfoAndServerCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "r")
	type lookup struct {
		path string // mode/group
		want string
		ok   bool
	}
	// The own credentials that answered the repository's 401 stay on a
	// redirect to the same host, and the userinfo answers the 401 to them
	// there.
	first := func(group string) lookup {
		return lookup{"ask/" + group, "a /ask/" + group + " -, a /ask/" + group + " own, a /auth-tok/" + group + " own, a /auth-tok/" + group + " tok", true}
	}
	elsewhere := []lookup{
		// Another port, another host name, https: the userinfo answers the
		// 401 there, and never the repository's own credentials.
		{"open/otherstale", "a /open/otherstale -, b /auth-own/otherstale -, b /auth-own/otherstale stale", false},
		{"open/tlsstale", "a /open/tlsstale -, s /auth-own/tlsstale -, s /auth-own/tlsstale stale", false},
		{"open/namestale", "a /open/namestale -, localhost /auth-own/namestale -, localhost /auth-own/namestale stale", false},
		{"ask/tls", "a /ask/tls -, a /ask/tls own, s /auth-tok/tls -, s /auth-tok/tls tok", true},
	}
	for _, tc := range []struct {
		name, version, config string
		lookups               []lookup
	}{
		{"3.8.8", "3.8.8", "", []lookup{
			first("loc"), first("loc2"),
			{"ask/stale", "a /ask/stale -, a /ask/stale own, a /auth-own/stale own", true},
			{"ask/chain", "a /ask/chain -, a /ask/chain own, a /hop/chain own, a /auth-tok/chain own, a /auth-tok/chain tok", true},
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale stale", false},
		}},
		{"3.9.11 over Wagon", "3.9.11", "-Dmaven.resolver.transport=wagon", []lookup{first("loc"), first("loc2")}},
		// Maven 3.9 sends the own credentials at once from then on, and the
		// userinfo at once in their place.
		{"3.9.11", "3.9.11", "", []lookup{
			first("loc"),
			{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 tok", true},
			{"ask/free", "a /ask/free own, a /any/free tok", true},
			{"ask/chain", "a /ask/chain own, a /hop/chain tok, a /auth-tok/chain tok", true},
			{"ask/plain", "a /ask/plain own, a /auth-own/plain own", true},
			{"ask/stale", "a /ask/stale own, a /auth-own/stale stale", false},
			{"ask/loc3", "a /ask/loc3 own, a /auth-tok/loc3 tok", true},
		}},
		{"3.9.11 own accepted", "3.9.11", "", []lookup{
			{"ask/stale", "a /ask/stale -, a /ask/stale own, a /auth-own/stale own", true}}},
		{"3.9.11 both refused", "3.9.11", "", []lookup{
			{"ask/staletok", "a /ask/staletok -, a /ask/staletok own, a /auth-tok/staletok own, a /auth-tok/staletok stale", false}}},
		// A repository that never asks: the userinfo answers the redirect's
		// 401 in 3.9, the own credentials in 3.10, the other ones never.
		{"3.9.11 not asked", "3.9.11", "", []lookup{
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale stale", false},
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true}}},
		{"3.10.3 not asked", "3.10.3", "", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc own", false},
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale own", true}}},
		// Over Wagon the userinfo answers it, as in 3.8 (#226).
		{"3.9.11 over Wagon not asked", "3.9.11", "-Dmaven.resolver.transport=wagon", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true},
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale stale", false}}},
		{"3.10.3 over Wagon not asked", "3.10.3", "-Dmaven.resolver.transport=wagon", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true},
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale stale", false}}},
		{"4.0.0-rc-7 over Wagon not asked", "4.0.0-rc-7", "-Dmaven.resolver.transport=wagon", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true},
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale stale", false}}},
		// Maven 3.10 sends the userinfo at once where the cache holds the
		// host, but forgets the host at each file's checksum, which jvmup
		// does not ask for; jvmup sends the own credentials first.
		{"3.10.3", "3.10.3", "", []lookup{
			first("loc"),
			{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 own, a /auth-tok/loc2 tok", true},
			{"ask/chain", "a /ask/chain -, a /ask/chain own, a /hop/chain own, a /auth-tok/chain own, a /auth-tok/chain tok", true},
			{"ask/stale", "a /ask/stale own, a /auth-own/stale own", true},
		}},
		{"3.10.2", "3.10.2", "", []lookup{
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale own", true}, first("loc")}},
		// Maven 4's native transport as 3.10, but rc-6 sends the userinfo
		// where the repository never asked, and rc-5's, not its default, as
		// 3.9 (observed) (#226).
		{"4.0.0-rc-7", "4.0.0-rc-7", "", []lookup{
			first("loc"),
			{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 own, a /auth-tok/loc2 tok", true}}},
		{"4.0.0-rc-7 not asked", "4.0.0-rc-7", "", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc own", false},
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale own", true}}},
		{"4.0.0-rc-6 not asked", "4.0.0-rc-6", "", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true}}},
		{"4.0.0-rc-5 native", "4.0.0-rc-5", "-Dmaven.resolver.transport=apache", []lookup{
			first("loc"),
			{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 tok", true}}},
		{"4.0.0-rc-5 native not asked", "4.0.0-rc-5", "-Dmaven.resolver.transport=apache", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true}}},
		{"4.0.0-rc-7 elsewhere", "4.0.0-rc-7", "", elsewhere},
		{"4.0.0-rc-5 native elsewhere", "4.0.0-rc-5", "-Dmaven.resolver.transport=apache", elsewhere},
		{"3.8.8 elsewhere", "3.8.8", "", elsewhere},
		{"3.9.11 elsewhere", "3.9.11", "", elsewhere},
		{"3.10.3 elsewhere", "3.10.3", "", elsewhere},
		{"3.10.3 another port", "3.10.3", "", []lookup{
			{"ask/other", "a /ask/other -, a /ask/other own, b /auth-tok/other -, b /auth-tok/other tok", true}}},
		// Maven 3.9 sends the own credentials to another port of the same
		// host too; jvmup does not.
		{"3.9.11 another port", "3.9.11", "", []lookup{
			{"ask/other", "a /ask/other -, a /ask/other own, b /auth-tok/other -, b /auth-tok/other tok", true},
			{"ask/otherplain", "a /ask/otherplain own, b /auth-own/otherplain -", false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			h := newOwnHosts(t)
			home, project := t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>r</id><username>own</username><password>ownsecret</password></server></servers></settings>`})
			if tc.config != "" {
				writeFile(t, project+"/.mvn/maven.config", tc.config+"\n")
			}
			c := NewClient(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: tc.version})
			trust(c, h.s)
			for _, l := range tc.lookups {
				mode, group, _ := strings.Cut(l.path, "/")
				h.got = nil
				// One repository ID, whose own URL differs by mode only.
				_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: h.a.URL + "/" + mode + "/"}, group, "p")
				h.mu.Lock()
				got := slices.Clone(h.got)
				h.mu.Unlock()
				if want := strings.Split(l.want, ", "); !slices.Equal(got, want) {
					t.Errorf("%s: requests\n%q\nwant\n%q", l.path, got, want)
				}
				if (err == nil) != l.ok || err != nil && !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("%s: error %v, want found: %v", l.path, err, l.ok)
				}
			}
		})
	}
}

// The other tools over Apache HttpClient whose configured credentials wait
// for the repository's 401: a Location's userinfo for another port answers
// the 401 there, and the repository's own credentials do not go there
// (#187).
func TestLocationUserinfoAfterHeldCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "r")
	for _, tool := range []string{"clojure", "leiningen", "gradle"} {
		t.Run(tool, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			h := newOwnHosts(t)
			home := t.TempDir()
			opts := Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool}
			if tool == "clojure" {
				writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>r</id><username>own</username><password>ownsecret</password></server></servers></settings>`})
			} else {
				opts.Build = &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "r", Host: strings.TrimPrefix(h.a.URL, "http://"), Username: "own", Password: "ownsecret", Source: "test", AfterBasic: true}}}
			}
			c := NewClient(opts)
			if _, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: h.a.URL + "/ask/"}, "other", "p"); err != nil {
				t.Errorf("error %v", err)
			}
			want := []string{"a /ask/other -", "a /ask/other own", "b /auth-tok/other -", "b /auth-tok/other tok"}
			if !slices.Equal(h.got, want) {
				t.Errorf("requests\n%q\nwant\n%q", h.got, want)
			}
		})
	}
}

// The userinfo of a redirect's Location next to credentials other than a
// settings.xml server's that Maven 3 holds back, and the other tools over
// Apache HttpClient, each lookup's requests in order (observed with Maven
// 3.8.8, 3.9.11, also over Wagon, 3.10.3 and 4.0.0-rc-7, Gradle 9.9.4,
// Leiningen 2.13.1, the Clojure CLI 1.12.8.1686 and JBang 0.145.0 against
// logging servers, unless a comment here says otherwise) (#221).
func TestLocationUserinfoAndOtherCredentials(t *testing.T) {
	clearProxyEnv(t)
	const pair = `<server><id>r</id><username>own</username><password>ownsecret</password>`
	type lookup struct {
		path string // mode/group
		want string
		ok   bool
	}
	// The own credentials wait for the repository's 401, or go at once, and
	// stay on a redirect to the same host, where the userinfo answers the
	// 401 to them.
	held := func(group string) lookup {
		return lookup{"ask/" + group, "a /ask/" + group + " -, a /ask/" + group + " own, a /auth-tok/" + group + " own, a /auth-tok/" + group + " tok", true}
	}
	first := func(group string) lookup {
		return lookup{"ask/" + group, "a /ask/" + group + " own, a /auth-tok/" + group + " own, a /auth-tok/" + group + " tok", true}
	}
	notAsked := []lookup{
		{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc tok", true},
		{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale stale", false},
	}
	// Wagon's usePreemptive: the userinfo goes at once in place of the own
	// credentials, also with the next redirect there, and waits for the 401
	// of another port.
	preemptive := []lookup{
		{"ask/loc", "a /ask/loc own, a /auth-tok/loc tok", true},
		{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 tok", true},
		{"ask/chain", "a /ask/chain own, a /hop/chain tok, a /auth-tok/chain tok", true},
		{"ask/plain", "a /ask/plain own, a /auth-own/plain own", true},
		{"ask/stale", "a /ask/stale own, a /auth-own/stale stale", false},
		{"ask/other", "a /ask/other own, b /auth-tok/other -, b /auth-tok/other tok", true},
	}
	// A 401 to userinfo that went at once: Maven 3.9 keeps the host, Maven
	// 3.10 and 4 forget it.
	none := func(last string) []lookup {
		return []lookup{
			{"open/other", "a /open/other -, b /auth-tok/other -, b /auth-tok/other tok", true},
			{"open/other2", "a /open/other2 -, b /auth-tok/other2 tok", true},
			{"open/otherstale", "a /open/otherstale -, b /auth-own/otherstale stale", false},
			{"open/other3", "a /open/other3 -, " + last + "b /auth-tok/other3 tok", true},
		}
	}
	// JVMUP_REPO_<ID>_* go with the first request for every tool.
	env := []lookup{first("loc"), first("loc2"),
		{"ask/stale", "a /ask/stale own, a /auth-own/stale own", true},
		{"ask/staletok", "a /ask/staletok own, a /auth-tok/staletok own, a /auth-tok/staletok stale", false},
		{"ask/other", "a /ask/other own, b /auth-tok/other -, b /auth-tok/other tok", true},
		{"ask/otherplain", "a /ask/otherplain own, b /auth-own/otherplain -", false}}
	for _, tc := range []struct {
		name, tool, version, config string
		// creds is where the own credentials are: env, server, wagon (a
		// server with usePreemptive), url, build or basic (Gradle's with a
		// BasicAuthentication).
		creds   string
		lookups []lookup
	}{
		{"3.8.8 env", "maven", "3.8.8", "", "env", env},
		// Once the userinfo was accepted, Maven 3.9's cache holds the host,
		// and it goes at once in place of the own ones, a stale one too, as
		// for a server's.
		{"3.9.11 env", "maven", "3.9.11", "", "env", []lookup{first("loc"),
			{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 tok", true},
			{"ask/stale", "a /ask/stale own, a /auth-own/stale stale", false}}},
		{"3.9.11 env refused", "maven", "3.9.11", "", "env", env[2:]},
		{"3.10.3 env", "maven", "3.10.3", "", "env", env},
		{"gradle env", "gradle", "9.9.4", "", "env", env[:4]},
		{"clojure env", "clojure", "", "", "env", env},
		{"3.8.8 usePreemptive", "maven", "3.8.8", "", "wagon", preemptive},
		{"3.9.11 over Wagon usePreemptive", "maven", "3.9.11", "-Dmaven.resolver.transport=wagon", "wagon", preemptive},
		{"3.9.11 none", "maven", "3.9.11", "", "", none("")},
		{"3.10.3 none", "maven", "3.10.3", "", "", none("b /auth-tok/other3 -, ")},
		{"4.0.0-rc-7 none", "maven", "4.0.0-rc-7", "", "", none("b /auth-tok/other3 -, ")},
		{"3.8.8 url", "maven", "3.8.8", "", "url", append([]lookup{held("loc"), held("loc2")}, notAsked...)},
		{"3.9.11 url", "maven", "3.9.11", "", "url", []lookup{held("loc"),
			{"ask/loc2", "a /ask/loc2 own, a /auth-tok/loc2 tok", true},
			{"ask/stale", "a /ask/stale own, a /auth-own/stale stale", false}}},
		// Maven 3.10 sends the userinfo at once here; jvmup lets the own
		// ones go first, as for a server's.
		{"3.10.3 url", "maven", "3.10.3", "", "url", []lookup{held("loc"), first("loc2")}},
		// Alone: the next lookup of these gets the userinfo at once.
		{"3.10.3 url not asked", "maven", "3.10.3", "", "url", notAsked[:1]},
		{"4.0.0-rc-7 env", "maven", "4.0.0-rc-7", "", "env", env},
		{"4.0.0-rc-7 url", "maven", "4.0.0-rc-7", "", "url", []lookup{held("loc"), first("loc2")}},
		{"leiningen", "leiningen", "", "", "build", []lookup{held("loc"), held("loc2")}},
		{"leiningen url", "leiningen", "", "", "url", append([]lookup{held("loc"), held("loc2")}, notAsked...)},
		// The Clojure CLI sends the userinfo at once on the second lookup's
		// redirect; jvmup lets the own ones go first.
		{"clojure", "clojure", "", "", "server", []lookup{held("loc"), first("loc2")}},
		{"clojure url", "clojure", "", "", "url", []lookup{held("loc"), first("loc2")}},
		{"jbang", "scripts", "", "", "server", []lookup{held("loc")}},
		// The server's credentials answer the first 401 after a redirect of
		// a repository that never asks, as in Maven 3.10 (observed with
		// 0.145.0 where the target takes them; the refusal as in 3.10); for Kotlin scripts, over resolver 1.9, the userinfo, as
		// in Maven 3.9 (not measured) (#226).
		{"jbang not asked", "scripts", "", "", "server", []lookup{
			{"open/loc", "a /open/loc -, a /auth-tok/loc -, a /auth-tok/loc own", false}}},
		{"jbang not asked, stale", "scripts", "", "", "server", []lookup{
			{"open/stale", "a /open/stale -, a /auth-own/stale -, a /auth-own/stale own", true}}},
		{"kotlin not asked", "scripts", "", "", "server", notAsked[:1]},
		// Gradle sends the userinfo at once to the repository itself on the
		// second lookup, if it comes after the first, and fails on its 401;
		// jvmup sends the own ones.
		{"gradle", "gradle", "9.9.4", "", "build", []lookup{held("loc"), first("loc2")}},
		// The Location's userinfo, which Gradle keeps for the repository,
		// does not answer the repository's own 401 in place of its URL's.
		{"gradle url", "gradle", "9.9.4", "", "url", append([]lookup{held("loc"), held("loc2")}, notAsked...)},
		// The URL's own also answer a 401 there after a later redirect
		// without userinfo, while the Location's stays for another port
		// (the redirect without userinfo observed with 9.9.4, the chain and
		// the other port as for #161) (#226).
		{"gradle url, then no userinfo", "gradle", "9.9.4", "", "url", []lookup{
			notAsked[0],
			{"open/plain", "a /open/plain -, a /auth-own/plain -, a /auth-own/plain own", true},
			{"open/chain", "a /open/chain -, a /hop/chain -, a /auth-tok/chain -, a /auth-tok/chain tok", true},
			{"open/other", "a /open/other -, b /auth-tok/other -, b /auth-tok/other tok", true},
			{"open/otherplain", "a /open/otherplain -, b /auth-own/otherplain -, b /auth-own/otherplain tok", false}}},
		{"gradle BasicAuthentication", "gradle", "9.9.4", "", "basic", []lookup{
			{"ask/loc", "a /ask/loc own, a /auth-tok/loc own", false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			unsetRepoEnv(t, "r")
			h := newOwnHosts(t)
			home, project := t.TempDir(), t.TempDir()
			opts := Options{HomeDir: home, ProjectDir: project, Tool: tc.tool, ToolVersion: tc.version}
			base := h.a.URL
			switch tc.creds {
			case "env":
				t.Setenv("JVMUP_REPO_R_USERNAME", "own")
				t.Setenv("JVMUP_REPO_R_PASSWORD", "ownsecret")
			case "server":
				writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers>` + pair + `</server></servers></settings>`})
			case "wagon":
				writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers>` + pair +
					`<configuration><httpConfiguration><all><usePreemptive>true</usePreemptive></all></httpConfiguration></configuration></server></servers></settings>`})
			case "url":
				base = strings.Replace(base, "://", "://own:ownsecret@", 1)
			case "build", "basic":
				opts.Build = &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "r", Host: strings.TrimPrefix(h.a.URL, "http://"), Username: "own", Password: "ownsecret", Source: "test", AfterBasic: tc.creds == "build"}}}
			}
			if tc.config != "" {
				writeFile(t, project+"/.mvn/maven.config", tc.config+"\n")
			}
			c := NewClient(opts)
			client := ""
			if strings.HasPrefix(tc.name, "jbang") {
				client = model.ClientJBang
			}
			for _, l := range tc.lookups {
				mode, group, _ := strings.Cut(l.path, "/")
				h.mu.Lock()
				h.got = nil
				h.mu.Unlock()
				_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: base + "/" + mode + "/", Client: client}, group, "p")
				h.mu.Lock()
				got := slices.Clone(h.got)
				h.mu.Unlock()
				if want := strings.Split(l.want, ", "); !slices.Equal(got, want) {
					t.Errorf("%s: requests\n%q\nwant\n%q", l.path, got, want)
				}
				if (err == nil) != l.ok || err != nil && !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("%s: error %v, want found: %v", l.path, err, l.ok)
				}
			}
		})
	}
}

// Apache HttpClient answers a 401 inside the redirect it follows: the
// redirects before and after it count together, and so does where they went
// (observed with Maven 3.8.8, 3.9.11, 3.10.3 and 4.0.0-rc-7, Gradle 9.9.4
// and Leiningen 2.13.1 against a logging server; a circular redirect with
// Maven 3.8.8 and 3.10.3) (#221).
func TestRedirectCountAcrossUnauthorized(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "r")
	for _, tc := range []struct {
		tool, version string
		before, after int // redirects before and after the 401
		loop          bool
		requests      int
		err           string
	}{
		{"maven", "3.9.11", 3, 2, false, 7, ""},
		{"maven", "3.9.11", 3, 3, false, 7, "too many redirects"},
		{"maven", "3.10.3", 3, 2, false, 7, ""},
		{"maven", "3.10.3", 3, 3, false, 7, "too many redirects"},
		{"maven", "4.0.0-rc-7", 3, 3, false, 7, "too many redirects"},
		{"maven", "3.8.8", 25, 25, false, 52, ""},
		{"maven", "3.8.8", 25, 26, false, 52, "too many redirects"},
		{"gradle", "9.9.4", 5, 5, false, 12, ""},
		{"gradle", "9.9.4", 5, 6, false, 12, "too many redirects"},
		{"leiningen", "", 3, 3, false, 7, "too many redirects"},
		{"maven", "3.8.8", 1, 1, true, 3, "circular redirect"},
		{"maven", "3.10.3", 1, 1, true, 3, "circular redirect"},
	} {
		t.Run(fmt.Sprintf("%s %s %d+%d loop %v", tc.tool, tc.version, tc.before, tc.after, tc.loop), func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			var mu sync.Mutex
			n := 0
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				n++
				mu.Unlock()
				step := 0
				fmt.Sscanf(r.URL.Path, "/s%d/", &step)
				if step >= tc.before && r.Header.Get("Authorization") != basicBytes("tok:pw") {
					w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if step == tc.before+tc.after {
					fmt.Fprint(w, fixture)
					return
				}
				next := step + 1
				if tc.loop && step == tc.before {
					next = step
				}
				w.Header().Set("Location", fmt.Sprintf("%s/s%d/x", strings.Replace(srv.URL, "://", "://tok:pw@", 1), next))
				w.WriteHeader(http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/repo/"}, "g", "a")
			if (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			if n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// A request that starts again at the repository's URL, in UTF-8 as the
// challenge asks, follows the redirect again: that is no circular one (#221).
func TestRedirectAgainInUTF8(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "r")
	t.Setenv("JVMUP_REPO_R_USERNAME", "ownér")
	t.Setenv("JVMUP_REPO_R_PASSWORD", "pässword")
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path[:3])
		mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/r/"):
			w.Header().Set("Location", "/t/x")
			w.WriteHeader(http.StatusFound)
		case r.Header.Get("Authorization") != basicBytes("ownér:pässword"):
			w.Header().Set("WWW-Authenticate", `Basic realm="r", charset="UTF-8"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven",
		Build: &model.BuildConfig{RulesJVMExternal: "7.0"}})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/r/"}, "g", "a"); err != nil {
		t.Error(err)
	}
	if got := strings.Join(paths, " "); got != "/r/ /t/ /r/ /t/" {
		t.Errorf("requests %s", got)
	}
}
