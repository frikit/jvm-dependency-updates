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
)

// proxyStep is a proxy's answer to one request: a status and its
// Proxy-Authenticate fields (newline separated).
type proxyStep struct {
	status    int
	challenge string
}

// scriptProxy answers its requests with steps in order, the last one again
// once they run out, and records what each request carried, as wireProxy
// does. A CONNECT it lets through is refused with 403, which the build
// tools take as the proxy having taken the credentials.
func scriptProxy(t *testing.T, steps ...proxyStep) (*httptest.Server, func() []string) {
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
		case step.status != http.StatusOK:
			w.WriteHeader(step.status)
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
// HttpURLConnection and the JDK's HttpClient of JDK 21.0.13 and 25 through
// a logging proxy, plain and CONNECT (HttpURLConnection first sends the
// rejected credentials once more, which jvmup does not) (#127).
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
					p, seen := scriptProxy(t, tc.steps...)
					c := proxyCharsetClient(t, tool, p)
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
					case r.Method == http.MethodConnect:
						w.WriteHeader(http.StatusForbidden)
					default:
						fmt.Fprint(w, fixture)
					}
				}))
				t.Cleanup(p.Close)
				c := proxyCharsetClient(t, tool, p)
				done := make(chan error)
				go func() {
					_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: scheme + "://a.example.invalid/m2/"}, "g", "a")
					done <- err
				}()
				<-aSeen
				// Another repository's proxy took UTF-8 credentials meanwhile.
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: scheme + "://b.example.invalid/m2/"}, "g", "a")
				if _, ok := c.proxyUTF8.Load(c.proxyCharsetKey(scheme, strings.TrimPrefix(p.URL, "http://"))); !ok {
					t.Fatalf("the other lookup left no UTF-8 for the proxy")
				}
				close(release)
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
// ANT_OPTS. JBang and Kotlin scripts keep JAVA_TOOL_OPTIONS (#127).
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
		{"Ant: not JAVA_OPTS", "ant", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JAVA_OPTS": "-Dhttp.proxyPort=OPTS"}, "TOOL"},
		{"Grape: JDK_JAVA_OPTIONS wins", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK"}, "JDK"},
		{"Grape: JAVA_OPTS wins", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK", "JAVA_OPTS": "-Xmx1g -Dhttp.proxyPort=OPTS"}, "OPTS"},
		// startGroovy keeps the quotes: java sees no -D option.
		{"Grape: JAVA_OPTS quoted", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JAVA_OPTS": `'-Dhttp.proxyPort=OPTS'`}, "TOOL"},
		{"Grape: not ANT_OPTS", "scripts", model.ClientIvy, map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "ANT_OPTS": "-Dhttp.proxyPort=OPTS"}, "TOOL"},
		{"JBang: not JAVA_OPTS", "scripts", "", map[string]string{"JAVA_TOOL_OPTIONS": "-Dhttp.proxyPort=TOOL", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=JDK", "JAVA_OPTS": "-Dhttp.proxyPort=OPTS"}, "TOOL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://repo.example.invalid/m2/", Client: tc.client}, "g", "a"); err != nil {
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
