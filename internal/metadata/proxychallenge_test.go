package metadata

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
		// Hijack sends the 200 before it stops the server's background
		// read, which may by then hold the first byte of the client's TLS
		// ClientHello: it is in the returned reader, not in conn. Copying
		// from conn dropped it, and the repository then saw no TLS
		// handshake (#66).
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			up.Close()
			return
		}
		go func() { io.Copy(up, brw.Reader); up.Close() }()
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
	return mavenVersionThroughProxy(t, p, "3.10.3")
}

// mavenVersionThroughProxy is mavenThroughProxy for that Maven version.
func mavenVersionThroughProxy(t *testing.T, p *httptest.Server, version string) *Client {
	t.Helper()
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_OPTS", "")
	pu, _ := url.Parse(p.URL)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>sp</id><protocol>http</protocol><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password><nonProxyHosts>none</nonProxyHosts></proxy><proxy><id>sps</id><protocol>https</protocol><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password><nonProxyHosts>none</nonProxyHosts></proxy></proxies></settings>`})
	return NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: version, ProjectDir: t.TempDir(), Concurrency: 1})
}

// Maven 4.0.0-rc-7's Apache transport keeps settings.xml proxy
// credentials for each repository apart: the first request to each goes
// without them, and once the proxy accepted them they go with the next
// requests to that repository; a proxy that rejects them sees the next
// request without them again (observed with rc-7 through a logging proxy:
// three repositories, two of them on one host, a pom and a jar each)
// (#139).
func TestProxyChallengeMaven4(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	const meta = "GET http://repo.example.invalid/"
	corp := model.Repository{ID: "corp", URL: "http://repo.example.invalid/corp"}
	other := model.Repository{ID: "other", URL: "http://repo.example.invalid/other"}
	for _, tc := range []struct {
		name   string
		reject bool
		want   []string
	}{
		{"accepted", false, []string{meta + "corp/g/a/maven-metadata.xml", meta + "corp/g/a/maven-metadata.xml su:sp", meta + "corp/g/b/maven-metadata.xml su:sp",
			meta + "other/g/a/maven-metadata.xml", meta + "other/g/a/maven-metadata.xml su:sp"}},
		{"rejected", true, []string{meta + "corp/g/a/maven-metadata.xml", meta + "corp/g/a/maven-metadata.xml su:sp", meta + "corp/g/b/maven-metadata.xml", meta + "corp/g/b/maven-metadata.xml su:sp",
			meta + "other/g/a/maven-metadata.xml", meta + "other/g/a/maven-metadata.xml su:sp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, seen := schemeProxy(t, `Basic realm="p"`, tc.reject, 0)
			c := mavenVersionThroughProxy(t, p, "4.0.0-rc-7")
			for _, l := range []struct {
				r model.Repository
				a string
			}{{corp, "a"}, {corp, "b"}, {other, "a"}} {
				_, _ = c.Versions(t.Context(), l.r, "g", l.a)
			}
			if got := seen(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// Maven's native transport (Apache HttpClient 4.5.14) answers a proxy's
// 407 with the settings.xml credentials as Basic only when the proxy
// offers Basic, keeps sending them once the proxy accepted them, and stops
// when it rejects them (AuthenticationStrategyImpl: only a Basic scheme is
// cached, on success, and removed on failure) (#44).
func TestProxyChallengeSchemes(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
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

// oneRead is a listener whose connections return the first want bytes the
// client sends in one Read, however the network splits them.
type oneRead struct {
	net.Listener
	want int
}

func (l oneRead) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &oneReadConn{Conn: c, want: l.want}, nil
}

type oneReadConn struct {
	net.Conn
	want int
}

func (c *oneReadConn) Read(b []byte) (int, error) {
	if n := c.want; n > 0 && len(b) >= n {
		c.want = 0
		return io.ReadFull(c.Conn, b[:n])
	}
	return c.Conn.Read(b)
}

// schemeProxy's tunnel carries the bytes the server read with the CONNECT
// before it was hijacked: a client that sends them early, or a ClientHello
// that races the end of the server's background read, loses none (#66).
func TestSchemeProxyForwardsBufferedBytes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- err.Error()
			return
		}
		defer c.Close()
		b, _ := io.ReadAll(io.LimitReader(c, 5))
		got <- string(b)
	}()
	auth := base64.StdEncoding.EncodeToString([]byte("su:sp"))
	msg := "CONNECT " + ln.Addr().String() + " HTTP/1.1\r\nHost: " + ln.Addr().String() + "\r\nProxy-Authorization: Basic " + auth + "\r\n\r\nhello"
	// schemeProxy's handler, served where the request and "hello" come in
	// one read: the server holds "hello" when the handler hijacks.
	p, _ := schemeProxy(t, `Basic realm="p"`, false, 0)
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ps := &http.Server{Handler: p.Config.Handler}
	go ps.Serve(oneRead{pl, len(msg)})
	t.Cleanup(func() { ps.Close() })
	c, err := net.Dial("tcp", pl.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, msg)
	select {
	case s := <-got:
		if s != "hello" {
			t.Errorf("upstream got %q, want %q", s, "hello")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upstream got nothing")
	}
}

// closingRepository is a repository that records each request as
// "<connection> <artifact>" and, with closeReused, reads the second request
// on a connection and closes the connection without an answer: to the
// client, a kept-alive connection (or the tunnel it runs in) that closes as
// it is reused. Plain, it also serves as an HTTP proxy that never asks for
// credentials.
func closingRepository(t *testing.T, tlsServer, closeReused bool) (*httptest.Server, func() []string) {
	t.Helper()
	type connKey struct{}
	var mu sync.Mutex
	var seen []string
	conns := 0
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := r.Context().Value(connKey{}).(*[2]int)
		mu.Lock()
		c[1]++
		n := c[1]
		seen = append(seen, strconv.Itoa(c[0])+" "+path.Base(path.Dir(r.URL.Path)))
		mu.Unlock()
		if closeReused && n == 2 {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		w.Write([]byte(fixture))
	}))
	s.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		mu.Lock()
		defer mu.Unlock()
		conns++
		return context.WithValue(ctx, connKey{}, &[2]int{conns, 0})
	}
	if tlsServer {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// pooledLookups looks up artifacts w0, w1, ... in repo until net/http keeps
// the connection of one for the next request (it does not when the request's
// write is slow to report, as on a busy machine), and returns the
// repository's record of them: one connection each.
func pooledLookups(t *testing.T, c *Client, repo model.Repository) []string {
	t.Helper()
	var pooled atomic.Bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{PutIdleConn: func(err error) {
		if err == nil {
			pooled.Store(true)
		}
	}})
	var want []string
	for i := 0; !pooled.Load(); i++ {
		if i == 10 {
			t.Fatal("no connection was kept for the next request")
		}
		a := "w" + strconv.Itoa(i)
		if _, err := c.Versions(ctx, repo, "g", a); err != nil {
			t.Fatal(err)
		}
		want = append(want, strconv.Itoa(i+1)+" "+a)
	}
	return want
}

// A kept-alive tunnel that closes, while idle or as it is reused, costs no
// lookup: the GET goes again on a new tunnel, whose CONNECT carries the
// proxy credentials the proxy accepted before. net/http repeats a GET that
// fails on a reused connection; so does Maven 3.10.3 (its native transport
// retries on NoHttpResponseException and sends a new CONNECT with the
// credentials; observed through a logging proxy that closes the tunnel
// while idle and as it is reused) (#66).
func TestProxyConnectTunnelClosed(t *testing.T) {
	for _, reused := range []bool{true, false} {
		name := "while idle"
		if reused {
			name = "as it is reused"
		}
		t.Run(name, func(t *testing.T) {
			srv, repoSeen := closingRepository(t, true, reused)
			pool := x509.NewCertPool()
			pool.AddCert(srv.Certificate())
			p, seen := schemeProxy(t, `Basic realm="p"`, false, 0)
			c := mavenThroughProxy(t, p)
			c.tlsConfig = &tls.Config{RootCAs: pool}
			repo := model.Repository{ID: "corp", URL: srv.URL + "/maven"}
			want := pooledLookups(t, c, repo)
			n := len(want)
			if reused {
				// The GET reaches the repository on the kept connection,
				// which closes; it goes again on a new one.
				want = append(want, strconv.Itoa(n)+" b")
			} else {
				// The repository's end closes, and with it the proxy's
				// tunnel. The client may see that before the GET, and
				// dial, or as it reuses the tunnel, and send it again: on
				// the new tunnel either way.
				srv.CloseClientConnections()
			}
			want = append(want, strconv.Itoa(n+1)+" b")
			if _, err := c.Versions(t.Context(), repo, "g", "b"); err != nil {
				t.Errorf("lookup after the tunnel closed: %v", err)
			}
			wantProxy := []string{"CONNECT tunnel"}
			for range n + 1 {
				wantProxy = append(wantProxy, "CONNECT tunnel su:sp")
			}
			if got := seen(); !reflect.DeepEqual(got, wantProxy) {
				t.Errorf("proxy saw %q, want %q", got, wantProxy)
			}
			if got := repoSeen(); !reflect.DeepEqual(got, want) {
				t.Errorf("repository saw %q, want %q", got, want)
			}
		})
	}
}

// The same through a proxy that forwards http requests and closes a
// kept-alive connection as it is reused (#66).
func TestProxyConnectionClosedAsReused(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	p, seen := closingRepository(t, false, true)
	c := mavenThroughProxy(t, p)
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	want := pooledLookups(t, c, repo)
	n := len(want)
	want = append(want, strconv.Itoa(n)+" b", strconv.Itoa(n+1)+" b")
	if _, err := c.Versions(t.Context(), repo, "g", "b"); err != nil {
		t.Errorf("lookup on the closed connection: %v", err)
	}
	if got := seen(); !reflect.DeepEqual(got, want) {
		t.Errorf("proxy saw %q, want %q", got, want)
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
	for end := time.Now().Add(20 * time.Second); len(seen()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the proxy saw nothing")
		}
	}
	// Let the dial finish after the request gave up.
	time.Sleep(500 * time.Millisecond)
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

// A repository Maven 4.0.0-rc-5 reads with its native transport, as its
// JDK transport refuses the URL's query, waits for the proxy's 407 as
// that transport does (#139).
func TestProxyChallengeMaven4QueryRepository(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	p, seen := schemeProxy(t, `Basic realm="p"`, false, 0)
	c := mavenVersionThroughProxy(t, p, "4.0.0-rc-5")
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/corp?x=1"}
	for _, a := range []string{"a", "b"} {
		_, _ = c.Versions(t.Context(), repo, "g", a)
	}
	const meta = "GET http://repo.example.invalid/corp/g/"
	if got, want := seen(), []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml su:sp", meta + "b/maven-metadata.xml su:sp"}; !reflect.DeepEqual(got, want) {
		t.Errorf("proxy saw %q, want %q", got, want)
	}
}
