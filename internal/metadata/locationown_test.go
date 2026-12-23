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
