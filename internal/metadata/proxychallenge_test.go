package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// schemeProxy is a proxy that answers a request without the right Basic
// credentials (su:sp, unless reject) with 407 and challenge, after delay.
// It tunnels a CONNECT that carries them to the address asked for.
func schemeProxy(t *testing.T, challenge string, reject bool, delay time.Duration) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := ""
		if a := r.Header.Get("Proxy-Authorization"); a != "" {
			b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
			auth = " " + string(b)
		}
		target := r.URL.String()
		if r.Method == http.MethodConnect {
			target = "tunnel"
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+target+auth)
		mu.Unlock()
		time.Sleep(delay)
		if auth != " su:sp" || reject {
			w.Header().Set("Proxy-Authenticate", challenge)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		if r.Method != http.MethodConnect {
			w.Write([]byte(fixture))
			return
		}
		up, err := net.Dial("tcp", r.Host)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			up.Close()
			return
		}
		go func() { io.Copy(up, conn); up.Close() }()
		io.Copy(conn, up)
		conn.Close()
	}))
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// mavenThroughProxy is a Maven 3.10.3 client with settings.xml proxy
// credentials su:sp for p, which its native transport sends only once the
// proxy asks.
func mavenThroughProxy(t *testing.T, p *httptest.Server) *Client {
	t.Helper()
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_OPTS", "")
	pu, _ := url.Parse(p.URL)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>sp</id><protocol>http</protocol><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password><nonProxyHosts>none</nonProxyHosts></proxy><proxy><id>sps</id><protocol>https</protocol><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password><nonProxyHosts>none</nonProxyHosts></proxy></proxies></settings>`})
	return NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: t.TempDir(), Concurrency: 1})
}

// Maven's native transport (Apache HttpClient 4.5.14) answers a proxy's
// 407 with the settings.xml credentials as Basic only when the proxy
// offers Basic, keeps sending them once the proxy accepted them, and stops
// when it rejects them (AuthenticationStrategyImpl: only a Basic scheme is
// cached, on success, and removed on failure) (#44).
func TestProxyChallengeSchemes(t *testing.T) {
	const meta = "GET http://repo.example.invalid/maven/g/"
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	for _, tc := range []struct {
		name, challenge string
		reject          bool
		want            []string
		err             string
	}{
		{"Digest only", `Digest realm="p", nonce="n", qop="auth"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "asks for Digest authentication"},
		// A quoted comma does not start a challenge (#44).
		{"Digest with Basic in its realm", `Digest realm="p, Basic x", nonce="n"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "asks for Digest authentication"},
		{"Negotiate only", `Negotiate`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "asks for Negotiate authentication"},
		// A parameter named Basic is no challenge (#56).
		{"Digest with a parameter named Basic", `Digest realm="p", Basic = "x"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "asks for Digest authentication"},
		// HttpClient answers a field that starts with Basic and white
		// space, whatever follows, and nothing else (#56; observed with
		// Maven 3.10.3 through a logging proxy).
		{"Basic without the end of its quote", `Basic realm="p`, false, []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml su:sp", meta + "b/maven-metadata.xml su:sp"}, ""},
		{"Basic with a parameter twice", `Basic realm="p", realm="q"`, false, []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml su:sp", meta + "b/maven-metadata.xml su:sp"}, ""},
		{"Basic and a tab", "Basic\trealm=\"p\"", false, []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml su:sp", meta + "b/maven-metadata.xml su:sp"}, ""},
		{"Basic after a malformed Digest", `Digest realm="p" nonce="n", Basic realm="b"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "asks for Digest authentication"},
		{"Basic glued to a parameter", `Basic;realm="p"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "Basic challenge is malformed"},
		{"Basic before =", `Basic="x"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "Basic challenge is malformed"},
		// HttpClient keys each field by its text up to the first white
		// space ("negotiate,"), so it never sees this Basic challenge
		// (#56; observed with Maven 3.10.3 through a logging proxy).
		{"Negotiate or Basic", `Negotiate, Basic realm="p"`, false, []string{meta + "a/maven-metadata.xml", meta + "b/maven-metadata.xml"}, "Basic challenge is malformed or not where the build tool reads one"},
		{"rejected", `Basic realm="p"`, true, []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml su:sp", meta + "b/maven-metadata.xml", meta + "b/maven-metadata.xml su:sp"}, "HTTP 407"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, seen := schemeProxy(t, tc.challenge, tc.reject, 0)
			c := mavenThroughProxy(t, p)
			var errs []string
			for _, a := range []string{"a", "b"} {
				if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
					errs = append(errs, err.Error())
				}
			}
			if got := seen(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
			if tc.err == "" && len(errs) > 0 || tc.err != "" && (len(errs) != 2 || !strings.Contains(errs[0], tc.err)) {
				t.Errorf("errors %q, want %q", errs, tc.err)
			}
		})
	}
}

// The same through a CONNECT tunnel to an https repository.
func TestProxyChallengeSchemesConnect(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(fixture)) }))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	repo := model.Repository{ID: "corp", URL: srv.URL + "/maven"}
	for _, tc := range []struct {
		name, challenge string
		reject          bool
		want            []string
		err             string
	}{
		{"Digest only", `Digest realm="p", nonce="n"`, false, []string{"CONNECT tunnel"}, "asks for Digest authentication"},
		{"Digest with Basic in its realm", `Digest realm="p, Basic x", nonce="n"`, false, []string{"CONNECT tunnel"}, "asks for Digest authentication"},
		{"Digest with a parameter named Basic", `Digest realm="p", Basic = "x"`, false, []string{"CONNECT tunnel"}, "asks for Digest authentication"},
		{"Digest and a malformed Basic", `Digest realm="p", Basic realm="b`, false, []string{"CONNECT tunnel"}, "Basic challenge is malformed"},
		{"Basic", `Basic realm="p"`, false, []string{"CONNECT tunnel", "CONNECT tunnel su:sp"}, ""},
		{"rejected", `Basic realm="p"`, true, []string{"CONNECT tunnel", "CONNECT tunnel su:sp", "CONNECT tunnel", "CONNECT tunnel su:sp"}, "Proxy Authentication Required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, seen := schemeProxy(t, tc.challenge, tc.reject, 0)
			c := mavenThroughProxy(t, p)
			c.tlsConfig = &tls.Config{RootCAs: pool}
			var errs []string
			for _, a := range []string{"a", "b"} {
				if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
					errs = append(errs, err.Error())
				}
			}
			got := seen()
			if tc.err == "" {
				// The tunnel stays open for the second lookup.
				got = got[:min(len(got), 2)]
			} else if strings.HasPrefix(tc.name, "Digest") {
				got = got[:min(len(got), 1)]
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
			if tc.err == "" && len(errs) > 0 || tc.err != "" && (len(errs) != 2 || !strings.Contains(errs[0], tc.err)) {
				t.Errorf("errors %q, want %q", errs, tc.err)
			}
		})
	}
}

// A CONNECT that outlives its request (here, past the request's timeout)
// reports the proxy's answer without touching state the request reads:
// run with -race (#44).
func TestProxyChallengeConnectOutlivesRequest(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(fixture)) }))
	t.Cleanup(srv.Close)
	p, seen := schemeProxy(t, `Basic realm="p"`, false, 300*time.Millisecond)
	c := mavenThroughProxy(t, p)
	c.opts.Timeout = 50 * time.Millisecond
	_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/maven"}, "g", "a")
	if err == nil {
		t.Fatal("no error")
	}
	// Let the dial finish after the request gave up.
	time.Sleep(500 * time.Millisecond)
	if len(seen()) == 0 {
		t.Error("the proxy saw nothing")
	}
}

func TestChallengeSchemesQuoted(t *testing.T) {
	for _, tc := range []struct {
		h    string
		want []string
	}{
		{`Digest realm="a, Basic b", nonce="n"`, []string{"Digest"}},
		{`Digest realm="a \", Basic b", nonce="n", Basic realm="c"`, []string{"Digest", "Basic"}},
		{`Negotiate, Basic realm="x"`, []string{"Negotiate", "Basic"}},
		// A parameter whose name is a scheme is no challenge (#56).
		{`Digest realm="p", Basic = "x"`, []string{"Digest"}},
		{`NTLM, ntlm, Negotiate`, []string{"NTLM", "Negotiate"}},
	} {
		if got := schemeNames([]string{tc.h}); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.h, got, tc.want)
		}
	}
}
