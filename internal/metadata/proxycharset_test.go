package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// proxyStep is a proxy's answer to one request: a status and its
// Proxy-Authenticate fields (newline separated); status 0 closes the
// connection without an answer, tunnelClosed answers a CONNECT with 200
// and then closes the tunnel.
type proxyStep struct {
	status    int
	challenge string
}

// tunnelClosed is the proxyStep status of a tunnel that closes once open.
const tunnelClosed = -1

// scriptProxy answers its requests with steps in order, the last one again
// once they run out, and records what each request carried, as wireProxy
// does. A CONNECT it lets through is refused with 403, which the build
// tools take as the proxy having taken the credentials.
func scriptProxy(t *testing.T, steps ...proxyStep) (*httptest.Server, func() []string) {
	t.Helper()
	return scriptProxyTo(t, nil, steps...)
}

// tunnelBackend is a repository behind a proxy, over TLS, that serves the
// fixture at every path, and the TLS settings a client trusts it with
// whatever host the client asked the proxy for.
func tunnelBackend(t *testing.T) (*httptest.Server, *tls.Config) {
	t.Helper()
	// Each response closes its connection, so that each request opens a
	// tunnel of its own.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, &tls.Config{RootCAs: pool, ServerName: "example.com"}
}

// tunnelTo answers a CONNECT with 200 and joins it to backend.
func tunnelTo(w http.ResponseWriter, backend *httptest.Server) {
	up, err := net.Dial("tcp", backend.Listener.Addr().String())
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
}

// scriptProxyTo is scriptProxy that, with a backend, tunnels a CONNECT it
// lets through to it.
func scriptProxyTo(t *testing.T, backend *httptest.Server, steps ...proxyStep) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := basicHex(r.Header.Get("Proxy-Authorization"))
		mu.Lock()
		step := steps[min(len(seen), len(steps)-1)]
		if r.Method == http.MethodConnect {
			got = "CONNECT " + got
		}
		seen = append(seen, got)
		mu.Unlock()
		for c := range strings.SplitSeq(step.challenge, "\n") {
			if c != "" {
				w.Header().Add("Proxy-Authenticate", c)
			}
		}
		switch {
		case step.status == 0:
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				conn.Close()
			}
		case step.status == tunnelClosed:
			w.WriteHeader(http.StatusOK)
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				conn.Close()
			}
		case step.status != http.StatusOK:
			w.WriteHeader(step.status)
		case r.Method == http.MethodConnect && backend != nil:
			tunnelTo(w, backend)
		case r.Method == http.MethodConnect:
			w.WriteHeader(http.StatusForbidden)
		default:
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// charsetProxy is the proxy of the tests that run for coursier
// (HttpURLConnection, "mill") and rules_jvm_external's maven resolver
// (the JDK's HttpClient, "bazel"): the latter keeps a tunnel's credentials
// only once a request through it got its response, so its tunnels lead
// to a repository (#158).
func charsetProxy(t *testing.T, tool, scheme string, steps ...proxyStep) (*httptest.Server, func() []string, *tls.Config) {
	t.Helper()
	if tool != "bazel" || scheme != "https" {
		p, seen := scriptProxy(t, steps...)
		return p, seen, nil
	}
	backend, cfg := tunnelBackend(t)
	p, seen := scriptProxyTo(t, backend, steps...)
	return p, seen, cfg
}

// proxyCharsetClient is a client of tool ("mill" for coursier's proxy
// Authenticator over HttpURLConnection, "bazel" for the maven resolver of
// rules_jvm_external over the JDK's HttpClient) whose HTTP proxy p asks
// for wireUser and wirePass, Basic allowed through a tunnel.
func proxyCharsetClient(t *testing.T, tool string, p *httptest.Server) *Client {
	t.Helper()
	pu, _ := url.Parse(p.URL)
	home := t.TempDir()
	if tool == "bazel" {
		writeFiles(t, home, map[string]string{".netrc": "machine " + pu.Hostname() + " login " + wireUser + " password " + wirePass + "\n"})
		t.Setenv("JDK_JAVA_OPTIONS", "-Dhttp.proxyHost="+pu.Hostname()+" -Dhttp.proxyPort="+pu.Port()+" -Dhttps.proxyHost="+pu.Hostname()+" -Dhttps.proxyPort="+pu.Port()+
			" -Dhttp.nonProxyHosts= -Djdk.http.auth.tunneling.disabledSchemes=")
		return NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2"}})
	}
	props := model.JVMProperties{"http.nonProxyHosts": "", "http.proxyProtocol": "http", "jdk.http.auth.tunneling.disabledSchemes": ""}
	for _, s := range []string{"http", "https"} {
		props[s+".proxyHost"], props[s+".proxyPort"] = pu.Hostname(), pu.Port()
		props[s+".proxyUser"], props[s+".proxyPassword"] = wireUser, wirePass
	}
	return NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool, Build: &model.BuildConfig{ProxyProperties: props}})
}

// The JDK keeps the charset a proxy took its credentials in, and drops it
// with them once the proxy rejects them: the answer to that 407, and to a
// later one, goes in the charset its own challenge asks for. Observed with
// HttpURLConnection of JDK 21.0.13 and 25 through a logging proxy, plain
// and CONNECT, and with the JDK's HttpClient plain (HttpURLConnection first
// sends the rejected credentials once more, which jvmup does not) (#127).
func TestProxyCharsetAfterRejection(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	const utf8Challenge, plain = `Basic realm="p", charset="UTF-8"`, `Basic realm="p"`
	latin1, utf8 := wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass)
	ask := func(ch string) proxyStep { return proxyStep{http.StatusProxyAuthRequired, ch} }
	ok := proxyStep{status: http.StatusOK}
	for _, tc := range []struct {
		name  string
		steps []proxyStep
		want  []string
	}{
		// UTF-8 taken; then rejected with a challenge without a charset,
		// and ISO-8859-1 taken, which every later request then carries.
		{"rejected, then taken in ISO-8859-1", []proxyStep{ask(utf8Challenge), ok, ask(plain), ok}, []string{"", utf8, utf8, latin1, latin1}},
		// Rejected for good: the next lookup goes without credentials, and
		// answers the proxy's new challenge, without a charset, in
		// ISO-8859-1.
		{"a later challenge decides again", []proxyStep{ask(utf8Challenge), ok, ask(plain), ask(plain), ask(plain), ok}, []string{"", utf8, utf8, latin1, "", latin1}},
		// The other way round.
		{"rejected, then taken in UTF-8", []proxyStep{ask(plain), ok, ask(utf8Challenge), ok}, []string{"", latin1, latin1, utf8, utf8}},
		// The same charset again changes nothing: no second try.
		{"rejected in the same charset", []proxyStep{ask(plain), ok, ask(plain), ask(plain), ok}, []string{"", latin1, latin1, "", latin1}},
	} {
		for _, tool := range []string{"mill", "bazel"} {
			for _, scheme := range []string{"http", "https"} {
				t.Run(tc.name+" "+tool+" "+scheme, func(t *testing.T) {
					p, seen, cfg := charsetProxy(t, tool, scheme, tc.steps...)
					c := proxyCharsetClient(t, tool, p)
					c.tlsConfig = cfg
					repo := model.Repository{ID: "corp", URL: scheme + "://repo.example.invalid/m2/"}
					for _, a := range []string{"a", "b", "c"} {
						c.Versions(t.Context(), repo, "g", a)
					}
					want := tc.want
					if scheme == "https" {
						want = nil
						for _, w := range tc.want {
							want = append(want, "CONNECT "+w)
						}
					}
					if got := seen(); !slices.Equal(got, want) {
						t.Errorf("proxy saw %q, want %q", got, want)
					}
				})
			}
		}
	}
}

// Credentials the proxy rejected are not kept while they go again in the
// other charset: when that try fails too (the proxy hangs up, also on the
// connection net/http opens to try again), the next lookup goes without
// them (#127).
func TestProxyCharsetRetryFails(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	ok := proxyStep{status: http.StatusOK}
	steps := []proxyStep{{http.StatusProxyAuthRequired, `Basic realm="p", charset="UTF-8"`}, ok, {http.StatusProxyAuthRequired, `Basic realm="p"`}}
	for _, tool := range []string{"mill", "bazel"} {
		for _, scheme := range []string{"http", "https"} {
			t.Run(tool+" "+scheme, func(t *testing.T) {
				// Past the steps the proxy hangs up, until the last lookup,
				// whose requests it records and refuses.
				var mu sync.Mutex
				n, last := 0, false
				var auth []string
				p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					step := proxyStep{}
					if n < len(steps) {
						step = steps[n]
					}
					n++
					if last {
						auth = append(auth, r.Header.Get("Proxy-Authorization"))
						step = proxyStep{status: http.StatusForbidden}
					}
					mu.Unlock()
					switch {
					case step.status == 0:
						if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
							conn.Close()
						}
					case step.status != http.StatusOK:
						w.Header().Set("Proxy-Authenticate", step.challenge)
						w.WriteHeader(step.status)
					case r.Method == http.MethodConnect:
						w.WriteHeader(http.StatusForbidden)
					default:
						fmt.Fprint(w, fixture)
					}
				}))
				t.Cleanup(p.Close)
				c := proxyCharsetClient(t, tool, p)
				repo := model.Repository{ID: "corp", URL: scheme + "://repo.example.invalid/m2/"}
				c.Versions(t.Context(), repo, "g", "a")
				if _, err := c.Versions(t.Context(), repo, "g", "b"); err == nil {
					t.Fatal("the lookup whose second try failed succeeded")
				}
				mu.Lock()
				last = true
				mu.Unlock()
				c.Versions(t.Context(), repo, "g", "c")
				mu.Lock()
				defer mu.Unlock()
				if len(auth) == 0 || auth[0] != "" {
					t.Errorf("the next lookup carried %q first, want no credentials", auth)
				}
			})
		}
	}
}

// Each request answers its own 407: a proxy that asked another request
// for UTF-8 meanwhile does not make jvmup answer this one, whose challenge
// is Digest only, nor send it again in UTF-8 (#127).
func TestProxyCharsetNotFromAnotherRequest(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	utf8 := wireHex(utf8Bytes, wireUser, wirePass)
	for _, tool := range []string{"mill", "bazel"} {
		for _, scheme := range []string{"http", "https"} {
			t.Run(tool+" "+scheme, func(t *testing.T) {
				aSeen, release := make(chan struct{}), make(chan struct{})
				var once sync.Once
				var mu sync.Mutex
				var aAuth []string
				var backend *httptest.Server
				var cfg *tls.Config
				if tool == "bazel" {
					backend, cfg = tunnelBackend(t)
				}
				p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got := basicHex(r.Header.Get("Proxy-Authorization"))
					host := r.Host
					if r.Method != http.MethodConnect {
						host = r.URL.Host
					}
					if strings.HasPrefix(host, "a.") {
						mu.Lock()
						aAuth = append(aAuth, got)
						mu.Unlock()
						once.Do(func() { close(aSeen) })
						<-release
						w.Header().Set("Proxy-Authenticate", `Digest realm="p", nonce="n"`)
						w.WriteHeader(http.StatusProxyAuthRequired)
						return
					}
					switch {
					case got != utf8:
						w.Header().Set("Proxy-Authenticate", `Basic realm="p", charset="UTF-8"`)
						w.WriteHeader(http.StatusProxyAuthRequired)
					case r.Method == http.MethodConnect && backend != nil:
						tunnelTo(w, backend)
					case r.Method == http.MethodConnect:
						w.WriteHeader(http.StatusForbidden)
					default:
						fmt.Fprint(w, fixture)
					}
				}))
				// The proxy's handler waits for release, which every way out
				// of the test closes, before p.Close.
				var releaseOnce sync.Once
				free := func() { releaseOnce.Do(func() { close(release) }) }
				t.Cleanup(p.Close)
				t.Cleanup(free)
				c := proxyCharsetClient(t, tool, p)
				c.tlsConfig = cfg
				done := make(chan error, 1)
				go func() {
					_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: scheme + "://a.example.invalid/m2/"}, "g", "a")
					done <- err
				}()
				select {
				case <-aSeen:
				case err := <-done:
					t.Fatalf("the lookup through the Digest-only proxy ended first: %v", err)
				case <-time.After(10 * time.Second):
					t.Fatal("the lookup through the Digest-only proxy did not reach it")
				}
				// Another repository's proxy took UTF-8 credentials meanwhile.
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: scheme + "://b.example.invalid/m2/"}, "g", "a")
				kept := false
				c.proxyAsked.Range(func(_, v any) bool { kept = kept || v.(*proxyKept).utf8; return true })
				if !kept {
					t.Fatalf("the other lookup left no UTF-8 for the proxy")
				}
				free()
				err := <-done
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(aAuth, []string{""}) {
					t.Errorf("the Digest-only proxy saw %q, want one request without credentials", aAuth)
				}
				if err == nil || !strings.Contains(err.Error(), "Digest") {
					t.Errorf("error %v, want the proxy's Digest challenge named", err)
				}
			})
		}
	}
}

// A 407 jvmup does not answer names the scheme the build tool answers in
// place of Basic: HttpURLConnection answers Digest or NTLM next to Basic,
// or the scheme -Dhttp.auth.preference names (#127; the choice observed
// with JDK 21.0.13 and 25, #98 and #111).
func TestProxySchemeNamed(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	const basic = `Basic realm="p"`
	for _, tc := range []struct {
		name, challenge string
		jvm             model.JVMProperties
		want            string
	}{
		{"Digest and Basic", `Digest realm="d", nonce="n"` + "\n" + basic, nil, "the proxy offers Digest authentication, which the JDK answers rather than Basic and jvmup cannot send"},
		{"NTLM and Basic", "NTLM\n" + basic, nil, "the proxy offers NTLM authentication, which the JDK answers rather than Basic"},
		{"Negotiate preferred", "Negotiate\n" + basic, model.JVMProperties{"http.auth.preference": "spnego"}, "the proxy offers Negotiate authentication, which -Dhttp.auth.preference makes the JDK answer rather than Basic"},
		{"Digest only", `Digest realm="d", nonce="n"`, nil, "the proxy asks for Digest authentication, not Basic"},
		// A field without a scheme makes the JDK fail on the challenges.
		{"a field the JDK fails on", basic + "\n" + `realm="x"`, nil, "Basic challenge is malformed or not where the build tool reads one"},
	} {
		for _, scheme := range []string{"http", "https"} {
			t.Run(tc.name+" "+scheme, func(t *testing.T) {
				p, seen := scriptProxy(t, proxyStep{http.StatusProxyAuthRequired, tc.challenge})
				c := proxyCharsetClient(t, "mill", p)
				for k, v := range tc.jvm {
					c.opts.Build.ProxyProperties[k] = v
				}
				_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: scheme + "://repo.example.invalid/m2/"}, "g", "a")
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error %v, want it to say %q", err, tc.want)
				}
				if got := seen(); len(got) != 1 || strings.TrimPrefix(got[0], "CONNECT ") != "" {
					t.Errorf("proxy saw %q, want one request without credentials", got)
				}
			})
		}
	}
}

// Ant takes JVM options from JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and then
// ANT_OPTS, which its launcher runs through eval (quotes hold a word
// together), for every repository it reads; Groovy from JAVA_TOOL_OPTIONS,
// JDK_JAVA_OPTIONS and then JAVA_OPTS, split at white space, for Grape's.
// A later one wins. Checked with Ant 1.10.15 and Groovy 6.0.1 on JDK
// 21.0.13 through logging proxies; Ant ignores JAVA_OPTS and Groovy
// ANT_OPTS (#127). JBang and Kotlin scripts use none of them (#142).
func TestAntAndGroovyProxyOptions(t *testing.T) {
	ok := proxyStep{status: http.StatusOK}
	for _, tc := range []struct {
		name, tool, client string
		env                map[string]string // values with TOOL, JDK and OPTS, the ports of three proxies
		want               string            // the proxy that sees the request
	}{
		{"Ant: JAVA_TOOL_OPTIONS", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL"}, "TOOL"},
		{"Ant: JDK_JAVA_OPTIONS wins", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK"}, "JDK"},
		{"Ant: ANT_OPTS wins", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK", "ANT_OPTS": "-Dhttp.proxyPort=OPTS"}, "OPTS"},
		{"Ant: ANT_OPTS quoted", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "ANT_OPTS": `'-Dhttp.proxyPort=OPTS'`}, "OPTS"},
		{"Ant: ANT_OPTS for the Maven tasks too", "ant", "", map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "ANT_OPTS": "-Dhttp.proxyPort=OPTS"}, "OPTS"},
		// eval reads a backslash as the shell does: here it holds the
		// space, so the port is part of -Dx's value.
		{"Ant: ANT_OPTS backslash", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "ANT_OPTS": `-Dx=a\ -Dhttp.proxyPort=OPTS`}, "TOOL"},
		{"Ant: ANT_OPTS escaped bar", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "ANT_OPTS": `-Dhttp.proxyPort=OPTS -Dhttp.nonProxyHosts=other.example\|repo.example.invalid`}, ""},
		{"Ant: not JAVA_OPTS", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JAVA_OPTS": "-Dhttp.proxyPort=OPTS"}, "TOOL"},
		{"Grape: JDK_JAVA_OPTIONS wins", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK"}, "JDK"},
		{"Grape: JAVA_OPTS wins", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK", "JAVA_OPTS": "-Xmx1g -Dhttp.proxyPort=OPTS"}, "OPTS"},
		// startGroovy keeps the quotes: java sees no -D option.
		{"Grape: JAVA_OPTS quoted", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JAVA_OPTS": `'-Dhttp.proxyPort=OPTS'`}, "TOOL"},
		{"Grape: not ANT_OPTS", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "ANT_OPTS": "-Dhttp.proxyPort=OPTS"}, "TOOL"},
		// JBang and Kotlin scripts use no JVM HTTP proxy, whatever sets it
		// (#142).
		{"JBang and Kotlin: no JVM proxy", "scripts", "", map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK", "JAVA_OPTS": "-Dhttp.proxyPort=OPTS", "JBANG_JAVA_OPTIONS": "-Dhttp.proxyHost=127.0.0.1 -Dhttp.proxyPort=OPTS"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(tc.env["ANT_OPTS"], `\'`) {
				t.Skip("ant.bat runs java without eval: a backslash and a single quote stay")
			}
			clearProxyEnv(t)
			ports := map[string]string{}
			seen := map[string]func() []string{}
			for _, name := range []string{"TOOL", "JDK", "OPTS"} {
				p, s := scriptProxy(t, ok)
				u, _ := url.Parse(p.URL)
				ports[name], seen[name] = u.Port(), s
			}
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			fix := strings.NewReplacer("TOOL", ports["TOOL"], "JDK", ports["JDK"], "OPTS", ports["OPTS"]).Replace
			for k, v := range tc.env {
				if k == "JAVA_TOOL_OPTIONS" {
					v = "-Dhttp.proxyHost=127.0.0.1 -Dhttp.nonProxyHosts= " + v
				}
				t.Setenv(k, fix(v))
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool})
			// Without a proxy (want "") the lookup goes direct, and fails.
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://repo.example.invalid/m2/", Client: tc.client}, "g", "a"); (err != nil) != (tc.want == "") {
				t.Fatal(err)
			}
			for name, s := range seen {
				if got := len(s()); (name == tc.want) != (got > 0) {
					t.Errorf("proxy %s saw %d requests, want the request at %s", name, got, tc.want)
				}
			}
		})
	}
}

// JBang and Kotlin scripts read their repositories through the settings.xml
// proxies, as Maven's native transport does: the credentials after the
// proxy's first 407 and then at once, an http proxy for https
// repositories too. Grape's repositories do not use them. Observed with
// JBang 0.145.0 and Kotlin 2.5.0 through a logging proxy (#142).
func TestScriptsSettingsProxies(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	p, seen := scriptProxy(t, proxyStep{http.StatusProxyAuthRequired, `Basic realm="p"`}, proxyStep{status: http.StatusOK})
	pu, _ := url.Parse(p.URL)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><proxies><proxy><id>corp</id><host>" + pu.Hostname() + "</host><port>" + pu.Port() +
		"</port><username>ué</username><password>pé€</password></proxy></proxies></settings>"})
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "scripts"})
	// ISO-8859-1, as maven-resolver's Apache transport sends them (€ goes
	// as ?; observed with JBang 0.145.0 and Kotlin 2.5.0).
	cred := hex.EncodeToString([]byte("u\xe9:p\xe9?"))
	for i, want := range [][]string{{"", cred}, {cred}} {
		if _, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: "http://repo.example.invalid/m2/"}, "g", fmt.Sprint("a", i)); err != nil {
			t.Fatal(err)
		}
		if got := seen(); !slices.Equal(got[len(got)-len(want):], want) {
			t.Errorf("lookup %d: proxy saw %q, want %q last", i, got, want)
		}
	}
	// An https repository goes through the http proxy, with a CONNECT.
	before := len(seen())
	c.Versions(t.Context(), model.Repository{ID: "tls", URL: "https://repo.example.invalid/m2/"}, "g", "a")
	if got := seen()[before:]; len(got) == 0 || !strings.HasPrefix(got[0], "CONNECT ") {
		t.Errorf("https repository: proxy saw %q, want a CONNECT", got)
	}
	// Grape's own repositories do not take it.
	before = len(seen())
	if _, err := c.Versions(t.Context(), model.Repository{ID: "grape", URL: "http://repo.example.invalid/m2/", Client: model.ClientIvy}, "g", "a"); err == nil {
		t.Error("Grape's repository: lookup went through the settings.xml proxy")
	}
	if got := seen()[before:]; len(got) != 0 {
		t.Errorf("Grape's repository: proxy saw %q, want nothing", got)
	}
}

// The Clojure CLI reads its repositories through the settings.xml proxies
// as JBang does, in ISO-8859-1 after the proxy's first 407, and ignores the
// JVM's -Dhttp(s).proxyHost; Leiningen uses neither (observed with the
// Clojure CLI 1.12.8.1686 and Leiningen 2.13.1 through a logging proxy)
// (#158).
func TestClojureProxies(t *testing.T) {
	for _, tc := range []struct {
		tool, settings, jto string
		want                []string
	}{
		{tool: "clojure", settings: "proxy", want: []string{"", hex.EncodeToString([]byte("u\xe9:p\xe9?"))}},
		{tool: "clojure", jto: "proxy"},
		{tool: "leiningen", settings: "proxy"},
		{tool: "leiningen", jto: "proxy"},
	} {
		t.Run(tc.tool+" "+tc.settings+tc.jto, func(t *testing.T) {
			clearProxyEnv(t)
			p, seen := scriptProxy(t, proxyStep{http.StatusProxyAuthRequired, `Basic realm="p"`}, proxyStep{status: http.StatusOK})
			pu, _ := url.Parse(p.URL)
			home := t.TempDir()
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			if tc.jto != "" {
				t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.proxyHost="+pu.Hostname()+" -Dhttp.proxyPort="+pu.Port()+" -Dhttp.nonProxyHosts=")
			}
			if tc.settings != "" {
				writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><proxies><proxy><id>corp</id><host>" + pu.Hostname() + "</host><port>" + pu.Port() +
					"</port><username>ué</username><password>pé€</password></proxy></proxies></settings>"})
			}
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool})
			_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: "http://repo.example.invalid/m2/"}, "g", "a")
			if (err != nil) != (tc.want == nil) {
				t.Fatalf("lookup: %v", err)
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// Leiningen's and the Clojure CLI's lookups go through the SOCKS proxy their
// scripts' options name (LEIN_JVM_OPTS, CLJ_JVM_OPTS), as their JVMs do
// (observed through a logging SOCKS proxy) (#158).
func TestClojureSocksProxy(t *testing.T) {
	for tool, name := range map[string]string{"leiningen": "LEIN_JVM_OPTS", "clojure": "CLJ_JVM_OPTS"} {
		t.Run(tool, func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, fixture) }))
			t.Cleanup(origin.Close)
			o, _ := url.Parse(origin.URL)
			socks, seen := socksServer(t, o.Host, "")
			sh, sp, _ := net.SplitHostPort(socks)
			t.Setenv(name, "-Xmx1g -DsocksProxyHost="+sh+" -DsocksProxyPort="+sp+" -DsocksNonProxyHosts=")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: origin.URL + "/m2/"}, "g", "a"); err != nil {
				t.Fatal(err)
			}
			if got := len(seen()); got != 1 {
				t.Errorf("the SOCKS proxy saw %d connections, want 1", got)
			}
		})
	}
}

// ANT_OPTS words as the shell splits them for Ant's eval, on Unix (#127).
func TestShellWords(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"  -Da=1\t-Db=2\n", []string{"-Da=1", "-Db=2"}},
		{`-Da='x y' -Db="x y"`, []string{"-Da=x y", "-Db=x y"}},
		{`-Da=x\ y`, []string{"-Da=x y"}},
		{`-Da=x\|y -Db="x\|y" -Dc='x\|y'`, []string{"-Da=x|y", `-Db=x\|y`, `-Dc=x\|y`}},
		{`-Da="\$x\"\\"`, []string{`-Da=$x"\`}},
		{"-Da=x\\\n-Db", []string{"-Da=x-Db"}},
		{`'' -Da`, []string{"", "-Da"}},
		{`-Da=x\`, []string{`-Da=x\`}},
	} {
		if got := antOptsWords(tc.in, "linux"); !slices.Equal(got, tc.want) {
			t.Errorf("antOptsWords(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// ant.bat has no eval: a backslash stays, in a Windows path too.
	if got, want := antOptsWords(`-Djava.io.tmpdir=C:\tmp\ -Dhttp.proxyHost=p`, "windows"), []string{`-Djava.io.tmpdir=C:\tmp\`, "-Dhttp.proxyHost=p"}; !slices.Equal(got, want) {
		t.Errorf("on Windows: %q, want %q", got, want)
	}
}

// Grape's repositories may take a SOCKS proxy that JBang's do not
// (settings.ivyProxies), which net/http's connection pool does not see: a
// connection one opened is not reused for the other, either way round
// (#127).
func TestGrapeConnectionsApart(t *testing.T) {
	for _, grapeFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("Grape first ", grapeFirst), func(t *testing.T) {
			clearProxyEnv(t)
			var mu sync.Mutex
			conns := map[string]bool{}
			origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				conns[r.RemoteAddr] = true
				mu.Unlock()
				fmt.Fprint(w, fixture)
			}))
			origin.Start()
			t.Cleanup(origin.Close)
			o, _ := url.Parse(origin.URL)
			socks, seen := socksServer(t, o.Host, "")
			sh, sp, _ := net.SplitHostPort(socks)
			t.Setenv("JAVA_OPTS", "-DsocksProxyHost="+sh+" -DsocksProxyPort="+sp+" -DsocksNonProxyHosts=")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scripts"})
			grape := model.Repository{ID: "grape", URL: origin.URL + "/m2/", Client: model.ClientIvy}
			jbang := model.Repository{ID: "jbang", URL: origin.URL + "/m2/"}
			order := []model.Repository{jbang, grape}
			if grapeFirst {
				order = []model.Repository{grape, jbang}
			}
			for _, repo := range order {
				if _, err := c.Versions(t.Context(), repo, "g", repo.ID); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if got := len(seen()); got != 1 {
				t.Errorf("the SOCKS proxy saw %d connections, want Grape's", got)
			}
			if len(conns) != 2 {
				t.Errorf("the repository saw connections from %d addresses, want one direct and one through SOCKS", len(conns))
			}
		})
	}
}

// Credentials the JDK kept for the proxy and the proxy then rejected,
// offering Digest next to Basic: the error says so, and names Digest,
// which the JDK answers next (#127).
func TestProxySchemeNamedAfterRejection(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			p, seen := scriptProxy(t, proxyStep{http.StatusProxyAuthRequired, `Basic realm="p"`}, proxyStep{status: http.StatusOK},
				proxyStep{http.StatusProxyAuthRequired, `Digest realm="d", nonce="n"` + "\n" + `Basic realm="p"`})
			c := proxyCharsetClient(t, "mill", p)
			repo := model.Repository{ID: "corp", URL: scheme + "://repo.example.invalid/m2/"}
			c.Versions(t.Context(), repo, "g", "a")
			_, err := c.Versions(t.Context(), repo, "g", "b")
			const want = "the proxy rejected the credentials sent; the proxy offers Digest authentication, which the JDK answers rather than Basic"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v, want it to say %q", err, want)
			}
			if got := seen(); len(got) != 3 {
				t.Errorf("proxy saw %q, want three requests", got)
			}
		})
	}
}

// A lookup over a tunnel already open sends no CONNECT and says nothing
// about the proxy's credentials: it does not keep them for the proxy
// again when another request had them rejected meanwhile (#127).
func TestProxyTunnelReuseKeepsNothing(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	var c *Client
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/b") {
			// Another request had the credentials rejected.
			c.proxyAsked.Clear()
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	p, pseen := schemeProxy(t, `Basic realm="p"`, false, 0)
	pu, _ := url.Parse(p.URL)
	props := model.JVMProperties{"http.nonProxyHosts": "", "http.proxyProtocol": "http", "jdk.http.auth.tunneling.disabledSchemes": ""}
	for _, s := range []string{"http", "https"} {
		props[s+".proxyHost"], props[s+".proxyPort"] = pu.Hostname(), pu.Port()
		props[s+".proxyUser"], props[s+".proxyPassword"] = "su", "sp"
	}
	c = NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", Build: &model.BuildConfig{ProxyProperties: props}})
	c.tlsConfig = &tls.Config{RootCAs: pool}
	repo := model.Repository{ID: "corp", URL: srv.URL + "/m2/"}
	if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
		t.Fatal(err, pseen())
	}
	kept := func() bool {
		n := 0
		c.proxyAsked.Range(func(_, _ any) bool { n++; return true })
		return n > 0
	}
	if !kept() {
		t.Fatal("the proxy's credentials were not kept")
	}
	for i := range 5 {
		if !kept() {
			t.Fatal("the proxy's credentials were not kept")
		}
		var reused atomic.Bool
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused.Store(i.Reused) }})
		if _, err := c.Versions(ctx, repo, "g", fmt.Sprint("b", i)); err != nil {
			t.Fatal(err)
		}
		if reused.Load() {
			if kept() {
				t.Error("a lookup over a tunnel already open kept the proxy's credentials")
			}
			return
		}
		// A new tunnel: its CONNECT carried the credentials, which the
		// proxy took.
		c.Versions(t.Context(), repo, "g", fmt.Sprint("a", i))
	}
	t.Skip("net/http kept no tunnel for the next lookup")
}

// coursier's Authenticator answers with -Dhttps.proxyUser only when
// -Dhttps.proxyProtocol is http, the protocol the JDK asks it for: with
// only https.proxyHost, https.proxyPort, https.proxyUser and
// https.proxyPassword, Mill answers a CONNECT's 407 with nothing, and
// jvmup too, saying why (checked with Mill 1.4.1 through a logging proxy,
// Basic allowed through a tunnel) (#142).
func TestCoursierHTTPSProxyUser(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	for _, protocol := range []string{"", "https", "Zq9secret", "http"} {
		t.Run("protocol "+protocol, func(t *testing.T) {
			p, seen := scriptProxy(t, proxyStep{http.StatusProxyAuthRequired, `Basic realm="p"`}, proxyStep{status: http.StatusOK})
			pu, _ := url.Parse(p.URL)
			props := model.JVMProperties{"https.proxyHost": pu.Hostname(), "https.proxyPort": pu.Port(), "https.proxyUser": "u", "https.proxyPassword": "p", "jdk.http.auth.tunneling.disabledSchemes": ""}
			if protocol != "" {
				props["https.proxyProtocol"] = protocol
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", Build: &model.BuildConfig{ProxyProperties: props}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "https://repo.example.invalid/m2/"}, "g", "a")
			got := seen()
			if protocol == "http" {
				if len(got) != 2 || got[1] != "CONNECT "+hex.EncodeToString([]byte("u:p")) {
					t.Errorf("proxy saw %q, want the credentials after the 407", got)
				}
				return
			}
			want := "only when -Dhttps.proxyProtocol is http"
			if err == nil || !strings.Contains(err.Error(), want) || len(got) != 1 || got[0] != "CONNECT " {
				t.Errorf("error %v, proxy saw %q; want one CONNECT without credentials and an error that says %q", err, got, want)
			}
			// The property's value is not shown.
			if err != nil && strings.Contains(err.Error(), "Zq9secret") {
				t.Errorf("error %v", err)
			}
		})
	}
}

// rules_jvm_external's maven resolver looks everything up with one
// HttpClient of the JDK (HttpDownloader in 7.2), which keeps the
// credentials a proxy took for the client, apart for plain requests and
// for tunnels: a later request of the same kind through that proxy sends
// them at once, for another repository too (observed with JDK 21.0.13 and
// 25 through a logging proxy that tunnels) (#142). It keeps a tunnel's
// only once a request through it got its response: not after a refused
// CONNECT (403, 502) or a tunnel that closed (observed the same way)
// (#158).
func TestBazelMavenProxyCache(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	latin1 := wireHex(latin1Bytes, wireUser, wirePass)
	ask, ok := proxyStep{http.StatusProxyAuthRequired, `Basic realm="p"`}, proxyStep{status: http.StatusOK}
	refused := func(status int) proxyStep { return proxyStep{status: status} }
	for _, tc := range []struct {
		name    string
		schemes []string
		steps   []proxyStep // the proxy's answers, in order
		want    []string
	}{
		{"plain", []string{"http", "http"}, []proxyStep{ask, ok}, []string{"", latin1, latin1}},
		{"tunnel", []string{"https", "https"}, []proxyStep{ask, ok}, []string{"CONNECT ", "CONNECT " + latin1, "CONNECT " + latin1}},
		// What one kind took does not go with the other at once.
		{"plain, tunnel, plain", []string{"http", "https", "http"}, []proxyStep{ask, ok, ask, ok}, []string{"", latin1, "CONNECT ", "CONNECT " + latin1, latin1}},
		{"tunnel, plain, tunnel", []string{"https", "http", "https"}, []proxyStep{ask, ok, ask, ok}, []string{"CONNECT ", "CONNECT " + latin1, "", latin1, "CONNECT " + latin1}},
		// A refused CONNECT keeps nothing: the next tunnel asks again.
		{"403", []string{"https", "https"}, []proxyStep{ask, refused(http.StatusForbidden), ask, ok}, []string{"CONNECT ", "CONNECT " + latin1, "CONNECT ", "CONNECT " + latin1}},
		{"502", []string{"https", "https"}, []proxyStep{ask, refused(http.StatusBadGateway), ask, ok}, []string{"CONNECT ", "CONNECT " + latin1, "CONNECT ", "CONNECT " + latin1}},
		// Nor does a tunnel that closes before the response: the
		// resolver's own retry of that lookup (#110) asks again, and what
		// its tunnel took the next lookup sends at once.
		{"closed", []string{"https", "https"}, []proxyStep{ask, refused(tunnelClosed), ask, ok}, []string{"CONNECT ", "CONNECT " + latin1, "CONNECT ", "CONNECT " + latin1, "CONNECT " + latin1}},
		// A refused plain request is a response: kept.
		{"plain 403", []string{"http", "http"}, []proxyStep{ask, refused(http.StatusForbidden)}, []string{"", latin1, latin1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, cfg := tunnelBackend(t)
			p, seen := scriptProxyTo(t, backend, tc.steps...)
			c := proxyCharsetClient(t, "bazel", p)
			c.tlsConfig = cfg
			for i, scheme := range tc.schemes {
				id := fmt.Sprintf("r%d", i)
				c.Versions(t.Context(), model.Repository{ID: id, URL: scheme + "://" + id + ".example.invalid/m2/"}, "g", "a")
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// A proxy that rejects, late, the kept credentials one request sent drops
// only those from the JDK's HttpClient: credentials another request had
// taken meanwhile, in another charset, stay and go at once with the next
// request (rules_jvm_external's maven resolver). HttpURLConnection
// (coursier) tries the proxy's entry again with the rejected request, so
// the proxy rejects the new credentials too and the next request asks
// again; jvmup drops them at once. Observed with JDK 21.0.13 and 25
// through a logging proxy that holds one repository's request until
// another request had new credentials taken (#158).
func TestProxyLateRejectionKeepsAnotherRequests(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	latin1, utf8 := wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass)
	for _, tc := range []struct {
		tool, scheme string
		want         string // what the next request carries first
	}{
		{"bazel", "http", utf8},
		{"bazel", "https", "CONNECT " + utf8},
		{"mill", "http", ""},
		{"mill", "https", "CONNECT "},
	} {
		t.Run(tc.tool+" "+tc.scheme, func(t *testing.T) {
			aSeen, release := make(chan struct{}), make(chan struct{})
			var aOnce, releaseOnce sync.Once
			free := func() { releaseOnce.Do(func() { close(release) }) }
			var held atomic.Bool
			var mu sync.Mutex
			var cSeen []string
			var backend *httptest.Server
			var cfg *tls.Config
			if tc.scheme == "https" {
				backend, cfg = tunnelBackend(t)
			}
			ask := func(w http.ResponseWriter, challenge string) {
				w.Header().Set("Proxy-Authenticate", challenge)
				w.WriteHeader(http.StatusProxyAuthRequired)
			}
			p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got := basicHex(r.Header.Get("Proxy-Authorization"))
				host := r.Host
				if r.Method != http.MethodConnect {
					host = r.URL.Host
				}
				if strings.HasPrefix(host, "c.") {
					mu.Lock()
					cSeen = append(cSeen, got)
					mu.Unlock()
				}
				switch {
				case got == "":
					ask(w, `Basic realm="p"`)
					return
				case strings.HasPrefix(host, "a."):
					held.Store(true)
					aOnce.Do(func() { close(aSeen) })
					<-release
					ask(w, `Basic realm="p"`)
					return
				case strings.HasPrefix(host, "b.") && held.Load() && got == latin1:
					// The kept credentials, rejected: the proxy asks for UTF-8.
					ask(w, `Basic realm="p", charset="UTF-8"`)
					return
				}
				switch {
				case r.Method == http.MethodConnect && backend != nil:
					tunnelTo(w, backend)
				default:
					fmt.Fprint(w, fixture)
				}
			}))
			t.Cleanup(p.Close)
			t.Cleanup(free)
			c := proxyCharsetClient(t, tc.tool, p)
			c.tlsConfig = cfg
			repo := func(host string) model.Repository {
				return model.Repository{ID: "corp", URL: tc.scheme + "://" + host + ".example.invalid/m2/"}
			}
			// The proxy takes ISO-8859-1 credentials.
			if _, err := c.Versions(t.Context(), repo("b"), "g", "first"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := c.Versions(t.Context(), repo("a"), "g", "a")
				done <- err
			}()
			select {
			case <-aSeen:
			case err := <-done:
				t.Fatalf("the held lookup ended first: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("the held lookup did not reach the proxy")
			}
			// Meanwhile the proxy rejects them for another lookup, which
			// has UTF-8 ones taken.
			if _, err := c.Versions(t.Context(), repo("b"), "g", "second"); err != nil {
				t.Fatal(err)
			}
			free()
			if err := <-done; err == nil {
				t.Fatal("the held lookup passed, want the proxy's 407")
			}
			c.Versions(t.Context(), repo("c"), "g", "c")
			mu.Lock()
			defer mu.Unlock()
			want := strings.TrimPrefix(tc.want, "CONNECT ")
			if len(cSeen) == 0 || cSeen[0] != want {
				t.Errorf("the next lookup carried %q first, want %q", cSeen, want)
			}
		})
	}
}
