package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// closingTLSRepo is an https repository that closes the connection after
// each answer, so that each request through a proxy opens a CONNECT
// tunnel of its own; its pool trusts it.
func closingTLSRepo(t *testing.T) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

// Gradle holds the proxy's credentials back until the proxy answers 407,
// and keeps the proxy's answer for the next requests of a repository with
// credentials of its own (a username and password, or an HTTP header), but
// not for one without, or with only a user and password in its URL: each
// of their requests waits for a 407 of its own (observed with Gradle 9.9.4
// through a logging proxy, for http:// requests and CONNECT tunnels)
// (#105). Gradle's export passes a repository's HTTP header credentials on,
// and marks those Gradle holds without sending them (Unsent: no
// HttpHeaderAuthentication), for which it keeps the proxy's answer too
// (observed with Gradle 9.9.4) (#119).
func TestGradleProxyAnswerKept(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	creds := []model.Credential{
		{RepositoryID: "a", Username: "ru", Password: "rp", Source: "Gradle's credentials for repository a"},
		{RepositoryID: "d", Headers: map[string]string{"X-Token": "t"}, Source: "Gradle's credentials for repository d"},
		{RepositoryID: "e", Unsent: true, Source: "Gradle's credentials for repository e"},
	}
	ids := []string{"a", "b", "c", "d", "e"}
	t.Run("http", func(t *testing.T) {
		ascii := wireHex(asciiBytes, "pu", "pp")
		p, seen := wireProxy(t, `Basic realm="p"`, ascii)
		pu, _ := url.Parse(p.URL)
		build := &model.BuildConfig{ProxyProperties: model.JVMProperties{"http.proxyHost": pu.Hostname(), "http.proxyPort": pu.Port(),
			"http.proxyUser": "pu", "http.proxyPassword": "pp", "http.nonProxyHosts": ""},
			Credentials: append(slices.Clone(creds), model.Credential{RepositoryID: "c", FromURL: "http://c.example.invalid/m2/", Username: "ru", Password: "rp", Source: "the URL"})}
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Concurrency: 1, Build: build})
		for _, id := range ids {
			repo := model.Repository{ID: id, URL: "http://" + id + ".example.invalid/m2/", URLUserinfo: id == "c"}
			for _, a := range []string{"x", "y"} {
				if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
					t.Errorf("%s: %v", id, err)
				}
			}
		}
		want := []string{"", ascii, ascii, "", ascii, "", ascii, "", ascii, "", ascii, "", ascii, ascii, "", ascii, ascii}
		if got := seen(); !slices.Equal(got, want) {
			t.Errorf("proxy saw %q\nwant %q", got, want)
		}
	})
	// Two repositories of one name at different URLs (in two projects)
	// are two.
	t.Run("one name, two URLs", func(t *testing.T) {
		ascii := wireHex(asciiBytes, "pu", "pp")
		p, seen := wireProxy(t, `Basic realm="p"`, ascii)
		pu, _ := url.Parse(p.URL)
		build := &model.BuildConfig{ProxyProperties: model.JVMProperties{"http.proxyHost": pu.Hostname(), "http.proxyPort": pu.Port(),
			"http.proxyUser": "pu", "http.proxyPassword": "pp", "http.nonProxyHosts": ""},
			Credentials: []model.Credential{{RepositoryID: "maven", Username: "ru", Password: "rp", Source: "Gradle's credentials for repository maven"}}}
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Concurrency: 1, Build: build})
		for i, h := range []string{"e", "f", "e"} {
			if _, err := c.Versions(t.Context(), model.Repository{ID: "maven", URL: "http://" + h + ".example.invalid/m2/"}, "g", fmt.Sprint("x", i)); err != nil {
				t.Errorf("%s: %v", h, err)
			}
		}
		if got, want := seen(), []string{"", ascii, "", ascii, ascii}; !slices.Equal(got, want) {
			t.Errorf("proxy saw %q\nwant %q", got, want)
		}
	})
	t.Run("CONNECT", func(t *testing.T) {
		srv, pool := closingTLSRepo(t)
		p, seen := schemeProxy(t, `Basic realm="p"`, false, 0)
		pu, _ := url.Parse(p.URL)
		build := &model.BuildConfig{ProxyProperties: model.JVMProperties{"https.proxyHost": pu.Hostname(), "https.proxyPort": pu.Port(),
			"https.proxyUser": "su", "https.proxyPassword": "sp", "http.nonProxyHosts": ""},
			Credentials: append(slices.Clone(creds), model.Credential{RepositoryID: "c", FromURL: srv.URL + "/c/", Username: "ru", Password: "rp", Source: "the URL"})}
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Concurrency: 1, Build: build})
		c.tlsConfig = &tls.Config{RootCAs: pool}
		for _, id := range ids {
			repo := model.Repository{ID: id, URL: srv.URL + "/" + id + "/", URLUserinfo: id == "c"}
			for _, a := range []string{"x", "y"} {
				if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
					t.Errorf("%s: %v", id, err)
				}
			}
		}
		const none, sent = "CONNECT tunnel", "CONNECT tunnel su:sp"
		want := []string{none, sent, sent, none, sent, none, sent, none, sent, none, sent, none, sent, sent, none, sent, sent}
		if got := seen(); !slices.Equal(got, want) {
			t.Errorf("proxy saw %q\nwant %q", got, want)
		}
	})
}

// phaseProxy is a proxy for the proxy credentials pu:pé whose answer
// depends on its phase:
//
//	u: 407 asking for UTF-8 until they come as UTF-8
//	n: 407 naming no charset until they come as ISO-8859-1
//	f: 407 asking for UTF-8 without them, 403 with any
//	x: 407 asking for UTF-8, always
//	v: 407 asking for UTF-8, or naming no charset to UTF-8
//
// It answers an http:// request it accepts with metadata, and tunnels a
// CONNECT it accepts to the address asked for.
type phaseProxy struct {
	*httptest.Server
	mu    sync.Mutex
	phase string
	seen  []string
}

func newPhaseProxy(t *testing.T) *phaseProxy {
	t.Helper()
	utf8, latin1 := wireHex(utf8Bytes, "pu", "pé"), wireHex(latin1Bytes, "pu", "pé")
	p := &phaseProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := basicHex(r.Header.Get("Proxy-Authorization"))
		label := map[string]string{"": "none", utf8: "utf8", latin1: "latin1"}[got]
		p.mu.Lock()
		phase := p.phase
		if r.Method == http.MethodConnect {
			p.seen = append(p.seen, "CONNECT "+label)
		} else {
			p.seen = append(p.seen, label)
		}
		p.mu.Unlock()
		challenge := `Basic realm="p", charset="UTF-8"`
		ok := false
		switch phase {
		case "u":
			ok = label == "utf8"
		case "n":
			ok, challenge = label == "latin1", `Basic realm="p"`
		case "v":
			if label == "utf8" {
				challenge = `Basic realm="p"`
			}
		case "f":
			if label != "none" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		if !ok {
			w.Header().Set("Proxy-Authenticate", challenge)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		if r.Method != http.MethodConnect {
			fmt.Fprint(w, fixture)
			return
		}
		up, err := net.Dial("tcp", r.Host)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			up.Close()
			return
		}
		go func() { io.Copy(up, brw.Reader); up.Close() }()
		io.Copy(conn, up)
		conn.Close()
	}))
	t.Cleanup(p.Close)
	return p
}

// to sets the phase and forgets what the proxy saw.
func (p *phaseProxy) to(phase string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phase, p.seen = phase, nil
}

func (p *phaseProxy) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

// The JDK answers each 407 in the charset that 407 asks for, and keeps
// that charset for the next requests through the proxy until another 407:
// after a 407 for UTF-8 was answered, a 407 that names no charset is
// answered in ISO-8859-1, and a later 407 for UTF-8 in UTF-8 again. It
// stops at a 403 after one answer (observed with JDK 21 and 25,
// HttpURLConnection and HttpClient, through a logging proxy). jvmup
// follows that for the tools that answer through the JDK: Mill, whose
// coursier waits for the 407 too (#111), and Bazel's maven resolver, whose
// HttpClient waits for the 407. It never sends the same credentials twice
// in a row (#105).
func TestProxyCharsetEach407(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	srv, pool := closingTLSRepo(t)
	for _, tc := range []struct {
		name, tool, scheme string
		// The proxy's log for the phases u, n and u, then f and x with a new
		// client each, then v and n with a new one.
		want [][]string
	}{
		{"Mill", "mill", "http", [][]string{{"none", "utf8"}, {"utf8", "latin1"}, {"latin1", "utf8"}, {"none", "utf8"}, {"none", "utf8"},
			{"none", "utf8", "latin1"}, {"none", "latin1"}}},
		{"Mill CONNECT", "mill", "https", [][]string{{"CONNECT none", "CONNECT utf8"}, {"CONNECT utf8", "CONNECT latin1"}, {"CONNECT latin1", "CONNECT utf8"},
			{"CONNECT none", "CONNECT utf8"}, {"CONNECT none", "CONNECT utf8"}, {"CONNECT none", "CONNECT utf8", "CONNECT latin1"}, {"CONNECT none", "CONNECT latin1"}}},
		{"Bazel maven resolver", "bazel", "http", [][]string{{"none", "utf8"}, {"utf8", "latin1"}, {"latin1", "utf8"}, {"none", "utf8"}, {"none", "utf8"},
			{"none", "utf8", "latin1"}, {"none", "latin1"}}},
		{"Bazel maven resolver CONNECT", "bazel", "https", [][]string{{"CONNECT none", "CONNECT utf8"}, {"CONNECT utf8", "CONNECT latin1"}, {"CONNECT latin1", "CONNECT utf8"},
			{"CONNECT none", "CONNECT utf8"}, {"CONNECT none", "CONNECT utf8"}, {"CONNECT none", "CONNECT utf8", "CONNECT latin1"}, {"CONNECT none", "CONNECT latin1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPhaseProxy(t)
			pu, _ := url.Parse(p.URL)
			client := func() *Client {
				home := t.TempDir()
				opts := Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool, Concurrency: 1}
				if tc.tool == "bazel" {
					writeFiles(t, home, map[string]string{".netrc": "machine " + pu.Hostname() + " login pu password pé\n"})
					t.Setenv("JDK_JAVA_OPTIONS", strings.NewReplacer("HOST", pu.Hostname(), "PORT", pu.Port()).Replace(
						"-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttps.proxyHost=HOST -Dhttps.proxyPort=PORT -Dhttp.nonProxyHosts= -Djdk.http.auth.tunneling.disabledSchemes="))
					opts.BazelResolver, opts.Build = "maven", &model.BuildConfig{RulesJVMExternal: "7.2"}
				} else {
					props := model.JVMProperties{"http.nonProxyHosts": "", "http.proxyProtocol": "http"}
					for _, s := range []string{"http", "https"} {
						props[s+".proxyHost"], props[s+".proxyPort"] = pu.Hostname(), pu.Port()
						props[s+".proxyUser"], props[s+".proxyPassword"] = "pu", "pé"
					}
					opts.Build = &model.BuildConfig{ProxyProperties: props}
				}
				c := NewClient(opts)
				c.tlsConfig = &tls.Config{RootCAs: pool}
				return c
			}
			repo := func(id string) model.Repository {
				if tc.scheme == "https" {
					return model.Repository{ID: id, URL: srv.URL + "/" + id + "/"}
				}
				return model.Repository{ID: id, URL: "http://" + id + ".example.invalid/m2/"}
			}
			c := client()
			for i, phase := range []string{"u", "n", "u", "f", "x", "v", "n"} {
				if i >= 3 && i <= 5 {
					c = client()
				}
				p.to(phase)
				_, err := c.Versions(t.Context(), repo(fmt.Sprint("r", i)), "g", "a")
				// The 403 of an HTTP proxy is the answer
				// rules_jvm_external's maven resolver takes as "not found",
				// with a warning (#181); a 403 to CONNECT fails it.
				missed := phase == "f" && tc.tool == "bazel" && tc.scheme == "http"
				if missed && !strings.Contains(strings.Join(c.Warnings(), "\n"), "answered HTTP 403") {
					t.Errorf("warnings %q, want the 403", c.Warnings())
				}
				if (err == nil) != (i < 3 || i == 6 || missed) {
					t.Errorf("phase %d (%s): error %v", i, phase, err)
				}
				if got := p.got(); !slices.Equal(got, tc.want[i]) {
					t.Errorf("phase %d (%s): proxy saw %q, want %q", i, phase, got, tc.want[i])
				}
			}
		})
	}
}
