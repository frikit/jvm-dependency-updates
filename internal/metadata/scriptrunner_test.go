package metadata

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// In a scripts build, JBang's repositories take the SOCKS proxy of
// JBANG_JAVA_OPTIONS and Kotlin scripts' that of kotlinc's JAVA_OPTS, as
// each runner's JVM does, and neither takes the other's; a repository no
// runner is known for takes neither (observed with JBang 0.145.0 and
// Kotlin 2.5.0 through a logging SOCKS proxy) (#173).
func TestScriptRunnerSocksProxy(t *testing.T) {
	for _, tc := range []struct {
		variable string
		through  map[string]bool
	}{
		{"JBANG_JAVA_OPTIONS", map[string]bool{model.ClientJBang: true}},
		// Groovy's launcher reads JAVA_OPTS too.
		{"JAVA_OPTS", map[string]bool{model.ClientKotlinScript: true, model.ClientIvy: true}},
		{"JAVA_TOOL_OPTIONS", map[string]bool{model.ClientJBang: true, model.ClientKotlinScript: true, model.ClientIvy: true, "": true}},
	} {
		t.Run(tc.variable, func(t *testing.T) {
			clearProxyEnv(t)
			for _, k := range []string{"JAVA_TOOL_OPTIONS", "JBANG_JAVA_OPTIONS"} {
				t.Setenv(k, "")
			}
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, fixture) }))
			t.Cleanup(origin.Close)
			o, _ := url.Parse(origin.URL)
			socks, seen := socksServer(t, o.Host, "")
			sh, sp, _ := net.SplitHostPort(socks)
			t.Setenv(tc.variable, "-Xmx1g -DsocksProxyHost="+sh+" -DsocksProxyPort="+sp+" -DsocksNonProxyHosts=")
			options := Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scripts"}
			for _, client := range []string{model.ClientJBang, model.ClientKotlinScript, model.ClientIvy, ""} {
				// A client of its own: runners with the same SOCKS proxy
				// share a connection.
				c := NewClient(options)
				before := len(seen())
				repo := model.Repository{ID: "r", URL: origin.URL + "/m2/", Client: client}
				if _, err := c.Versions(t.Context(), repo, "g", "a"+client); err != nil {
					t.Fatalf("%q: %v", client, err)
				}
				if got := len(seen()) > before; got != tc.through[client] {
					t.Errorf("client %q: through SOCKS %v, want %v", client, got, tc.through[client])
				}
			}
			// The hint names the runner's proxy.
			c := NewClient(options)
			c.init()
			hint := c.settings.proxyHintFor(o, model.Repository{ID: "r", Client: model.ClientJBang})
			if strings.Contains(hint, "SOCKS") != tc.through[model.ClientJBang] || tc.through[model.ClientJBang] && !strings.Contains(hint, tc.variable) {
				t.Errorf("hint %q", hint)
			}
		})
	}
}

// The runners' repositories may take different SOCKS proxies, which the
// connection pool does not see: a connection one opened is not reused for
// another, and lookups of one repository are not shared between runners
// (#173).
func TestScriptRunnerConnectionsApart(t *testing.T) {
	for _, jbangFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("JBang first ", jbangFirst), func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			var mu sync.Mutex
			conns := map[string]bool{}
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				conns[r.RemoteAddr] = true
				mu.Unlock()
				fmt.Fprint(w, fixture)
			}))
			t.Cleanup(origin.Close)
			o, _ := url.Parse(origin.URL)
			socks, seen := socksServer(t, o.Host, "")
			sh, sp, _ := net.SplitHostPort(socks)
			t.Setenv("JBANG_JAVA_OPTIONS", "-DsocksProxyHost="+sh+" -DsocksProxyPort="+sp+" -DsocksNonProxyHosts=")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scripts"})
			jbang := model.Repository{ID: "central", URL: origin.URL + "/m2/", Client: model.ClientJBang}
			kotlin := model.Repository{ID: "central", URL: origin.URL + "/m2/", Client: model.ClientKotlinScript}
			order := []model.Repository{kotlin, jbang}
			if jbangFirst {
				order = []model.Repository{jbang, kotlin}
			}
			for _, repo := range order {
				if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if got := len(seen()); got != 1 {
				t.Errorf("the SOCKS proxy saw %d connections, want JBang's", got)
			}
			if len(conns) != 2 {
				t.Errorf("the repository saw connections from %d addresses, want one direct and one through SOCKS", len(conns))
			}
		})
	}
	a := model.Repository{ID: "central", URL: "https://repo.example/m2", Client: model.ClientJBang}
	b := a
	b.Client = model.ClientKotlinScript
	if repoKey(a) == repoKey(b) {
		t.Errorf("JBang and Kotlin share key %+v", repoKey(a))
	}
}

// The JVM options of JBang and Kotlin's script runner, in the order their
// JVMs read them (#173).
func TestScriptRunnerJVMProperties(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "-DsocksProxyHost=tool -Da=tool")
	t.Setenv("JDK_JAVA_OPTIONS", "-DsocksProxyHost=jdk -Db=jdk")
	t.Setenv("JBANG_JAVA_OPTIONS", "-DsocksProxyHost=jbang -Dc=jbang")
	t.Setenv("JAVA_OPTS", "-DsocksProxyHost=kotlin -Dc=kotlin")
	for runner, want := range map[string]string{"jbang": "jbang", "kotlin": "kotlin", "scripts": "jdk"} {
		props := jvmProxyProperties(runner, "", "", os.Getenv)
		if props["socksProxyHost"].value != want || props["a"].value != "tool" || props["b"].value != "jdk" {
			t.Errorf("%s: %+v", runner, props)
		}
	}
	t.Setenv("_JAVA_OPTIONS", "-DsocksProxyHost=last")
	for _, runner := range []string{"jbang", "kotlin"} {
		if got := jvmProxyProperties(runner, "", "", os.Getenv)["socksProxyHost"]; got.value != "last" || got.source != "_JAVA_OPTIONS" {
			t.Errorf("%s: %+v, want _JAVA_OPTIONS last", runner, got)
		}
	}
}
