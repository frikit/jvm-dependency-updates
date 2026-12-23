package metadata

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// actionServer answers the requests to a path in turn as actions says,
// then with the metadata: "close" closes the connection without an answer,
// "reset" resets it, "trunc" sends the headers of a 200 and part of its
// body, a status ("503") answers with it, and "503:7" adds Retry-After: 7.
// It counts the requests per path.
func actionServer(t *testing.T, actions []string) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := seen[r.URL.Path]
		seen[r.URL.Path]++
		mu.Unlock()
		if i >= len(actions) {
			fmt.Fprint(w, fixture)
			return
		}
		switch a := actions[i]; a {
		case "close", "reset", "trunc":
			c, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			if a == "reset" {
				if tc, ok := c.(*net.TCPConn); ok {
					tc.SetLinger(0)
				}
			}
			if a == "trunc" {
				fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(fixture), fixture[:10])
				buf.Flush()
			}
			c.Close()
		default:
			status, after, _ := strings.Cut(a, ":")
			if after != "" {
				w.Header().Set("Retry-After", after)
			}
			var code int
			fmt.Sscan(status, &code)
			w.WriteHeader(code)
		}
	}))
	t.Cleanup(s.Close)
	return s, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[path]
	}
}

// Maven repeats requests as its transport does (#78), checked against a
// server that logs each request with Maven 3.8.8, 3.9.4, 3.9.9, 3.9.16,
// 3.10.0, 3.10.1, 3.10.2 and 3.10.3: a request that gets no answer is sent
// 3 more times at once (each attempt of a status again); the native
// transport of 3.9.5 and later asks a 429 or 503 (3.10.2 and later also a
// 502 or 504) again after 5, 10 and 15 s or the Retry-After; Wagon asks no
// status again by default, and the 429 its own wait repeats is lost.
func TestMavenRetries(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	s := time.Second
	close4 := []string{"close", "close", "close", "close"}
	for _, tc := range []struct {
		name, version string
		files         map[string]string
		actions       []string
		requests      int
		slept         []time.Duration
		err           string
	}{
		{name: "closed 3 times", version: "3.10.3", actions: close4[:3], requests: 4},
		{name: "closed 4 times", version: "3.10.3", actions: close4, requests: 4, err: "(after 4 attempts, as Maven 3.10.3 makes)"},
		{name: "reset twice", version: "3.10.3", actions: []string{"reset", "reset"}, requests: 3},
		{name: "a 503, then closed 3 times", version: "3.10.3", actions: []string{"503", "close", "close", "close"}, requests: 5, slept: []time.Duration{5 * s}},
		{name: "502 and 504 from 3.10.2", version: "3.10.2", actions: []string{"502", "504"}, requests: 3, slept: []time.Duration{5 * s, 10 * s}},
		{name: "503 always", version: "3.10.3", actions: []string{"503", "503", "503", "503"}, requests: 3, slept: []time.Duration{5 * s, 10 * s},
			err: "HTTP 503 (jvmup stops retrying after 15s; Maven 3.10.3 would wait longer)"},
		{name: "a 500 is the answer", version: "3.10.3", actions: []string{"500"}, requests: 1, err: "HTTP 500"},
		{name: "a body cut short is not sent again", version: "3.10.3", actions: []string{"trunc"}, requests: 1, err: "unexpected EOF"},
		{name: "502 before 3.10.2", version: "3.10.1", actions: []string{"502"}, requests: 1, err: "HTTP 502"},
		{name: "429 after its Retry-After", version: "3.9.16", actions: []string{"429:2"}, requests: 2, slept: []time.Duration{2 * s}},
		{name: "a Retry-After that is past", version: "3.10.3", actions: []string{"503:-1"}, requests: 2, slept: []time.Duration{0}},
		{name: "no status before 3.9.5", version: "3.9.4", actions: []string{"503"}, requests: 1, err: "HTTP 503"},
		{name: "closed 3 times, 3.9.4", version: "3.9.4", actions: close4[:3], requests: 4},
		{name: "over intervalMax, resolver 1.9", version: "3.9.16", actions: []string{"503:3"}, requests: 1,
			files: map[string]string{".mvn/maven.config": "-Daether.connector.http.retryHandler.intervalMax=2000\n"},
			err:   "HTTP 503 (not asked again: Maven 3.9.16 waits at most 2s, not 3s)"},
		{name: "over intervalMax, 3.10.0", version: "3.10.0", actions: []string{"503:3"}, requests: 1,
			files: map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.intervalMax=2000\n"}, err: "not asked again"},
		{name: "over intervalMax cut from 3.10.1", version: "3.10.1", actions: []string{"503:3"}, requests: 2, slept: []time.Duration{2 * s},
			files: map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.intervalMax=2000\n"}},
		{name: "interval and statuses", version: "3.10.3", actions: []string{"500", "500"}, requests: 3, slept: []time.Duration{s, 2 * s},
			files: map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.interval=1000\n-Daether.transport.http.retryHandler.serviceUnavailable=500,503\n"}},
		{name: "count for the repository wins", version: "3.10.3", actions: close4, requests: 2, err: "(after 2 attempts, as Maven 3.10.3 makes)",
			files: map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.count=5\n-Daether.transport.http.retryHandler.count.central=1\n"}},
		{name: "count 0", version: "3.9.16", actions: close4, requests: 1, err: "metadata request failed",
			files: map[string]string{".mvn/maven.config": "-Daether.connector.http.retryHandler.count=0\n"}},
		{name: "3.10 ignores the 3.9 name", version: "3.10.3", actions: close4[:3], requests: 4,
			files: map[string]string{".mvn/maven.config": "-Daether.connector.http.retryHandler.count=0\n"}},
		{name: "Wagon: closed 3 times", version: "3.8.8", actions: close4[:3], requests: 4},
		{name: "Wagon: count", version: "3.8.8", actions: close4, requests: 2,
			files: map[string]string{".mvn/jvm.config": "-Dmaven.wagon.http.retryHandler.count=1\n"}, err: "(after 2 attempts, as Maven 3.8.8 (Wagon) makes)"},
		{name: "Wagon: a 429 is the answer", version: "3.8.8", actions: []string{"429"}, requests: 1, err: "HTTP 429"},
		{name: "Wagon: no status by default", version: "3.10.3", actions: []string{"503"}, requests: 1, err: "HTTP 503",
			files: map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n"}},
		{name: "Wagon: standard strategy", version: "3.8.8", actions: []string{"502", "429"}, requests: 3, slept: []time.Duration{s, s},
			files: map[string]string{".mvn/jvm.config": "-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=standard\n"}},
		{name: "Wagon: default strategy", version: "3.8.8", actions: []string{"503", "502"}, requests: 2, slept: []time.Duration{300 * time.Millisecond}, err: "HTTP 502",
			files: map[string]string{".mvn/jvm.config": "-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=default -Dmaven.wagon.http.serviceUnavailableRetryStrategy.retryInterval=300\n"}},
		{name: "Maven 4: 502 is the answer", version: "4.0.0-rc-7", actions: []string{"502"}, requests: 1, err: "HTTP 502"},
		{name: "unknown version: the latest", version: "", actions: []string{"502"}, requests: 2, slept: []time.Duration{5 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			srv, count := actionServer(t, tc.actions)
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && (err != nil || len(vs) != 2) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v %v, want error %q", vs, err, tc.err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
			if got := slept(); !reflect.DeepEqual(got, tc.slept) {
				t.Errorf("waited %v, want %v", got, tc.slept)
			}
		})
	}
}

// Maven reads a Retry-After as a date when it has a colon, else as
// seconds; one it cannot read leaves the interval.
func TestMavenRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", 0, false},
		{"7", 7 * time.Second, true},
		{"+7", 7 * time.Second, true},
		{"-3", 0, true},
		{"1.5", 0, false},
		{"Tue, 01 Dec 2026 00:00:09 GMT", 9 * time.Second, true},
		{"Mon, 30 Nov 2026 23:00:00 GMT", 0, true},
		{"Tuesday, 01-Dec-26 00:00:04 GMT", 4 * time.Second, true},
		{"soon: maybe", 0, false},
		{"99999999999999999999", 0, false},
	} {
		resp := &http.Response{Header: http.Header{}}
		if tc.value != "" {
			resp.Header.Set("Retry-After", tc.value)
		}
		got, ok := mavenRetryAfter(resp, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%q: got %v %v, want %v %v", tc.value, got, ok, tc.want, tc.ok)
		}
	}
}

// The policy of each Maven version and option, as mavenRetryPolicy reads
// them.
func TestMavenRetryPolicy(t *testing.T) {
	statuses := func(p *retryPolicy) []int {
		var out []int
		for _, s := range []int{408, 429, 500, 502, 503, 504} {
			if p.kind(s) == failed {
				out = append(out, s)
			}
		}
		return out
	}
	waits := func(p *retryPolicy) []string {
		var out []string
		for n := 1; n < p.attempts; n++ {
			w, note := p.httpWait(&http.Response{Header: http.Header{}}, time.Time{}, n)
			out = append(out, fmt.Sprint(w)+note)
		}
		return out
	}
	for _, tc := range []struct {
		version   string
		props     map[string]string
		wagon     map[string]string
		id        string
		immediate int
		statuses  []int
		waits     []string
	}{
		{version: "3.9.0", props: map[string]string{"aether.connector.http.retryHandler.count": "1"}, immediate: 3},
		{version: "3.9.1", props: map[string]string{"aether.connector.http.retryHandler.count": "1"}, immediate: 1},
		{version: "3.9.16", props: map[string]string{"aether.connector.http.retryHandler.count": " 1"}, immediate: 3, statuses: []int{429, 503}, waits: []string{"5s", "10s", "15s"}},
		{version: "3.9.4", props: map[string]string{"aether.connector.http.retryHandler.count": "-1"}, immediate: 0},
		{version: "3.9.16", props: map[string]string{"aether.connector.http.retryHandler.interval": "x", "aether.connector.http.retryHandler.intervalMax": "7000"},
			immediate: 3, statuses: []int{429, 503}, waits: []string{"5s", "0snot asked again: Maven 3.9.16 waits at most 7s, not 10s", "0snot asked again: Maven 3.9.16 waits at most 7s, not 15s"}},
		{version: "3.10.3", props: map[string]string{"aether.transport.http.retryHandler.intervalMax": "7000"}, immediate: 3, statuses: []int{429, 502, 503, 504}, waits: []string{"5s", "7s", "7s"}},
		{version: "3.10.3", props: map[string]string{"aether.transport.http.retryHandler.serviceUnavailable": "408,, ,500"}, immediate: 3, statuses: []int{408, 500}, waits: []string{"5s", "10s", "15s"}},
		{version: "3.10.3", id: "corp", props: map[string]string{"aether.transport.http.retryHandler.count.corp": "x", "aether.transport.http.retryHandler.count": "1"}, immediate: 1, statuses: []int{429, 502, 503, 504}, waits: []string{"5s"}},
		{version: "3.10.3", id: "corp", props: map[string]string{"aether.transport.http.retryHandler.count.other": "0"}, immediate: 3, statuses: []int{429, 502, 503, 504}, waits: []string{"5s", "10s", "15s"}},
		{version: "4.0.0-rc-7", immediate: 3, statuses: []int{429, 503}, waits: []string{"5s", "10s", "15s"}},
		{version: "3.8.8", wagon: map[string]string{"maven.wagon.http.retryHandler.count": "x"}, immediate: 3},
		{version: "3.8.8", wagon: map[string]string{"maven.wagon.http.serviceUnavailableRetryStrategy.class": "standard", "maven.wagon.http.serviceUnavailableRetryStrategy.maxRetries": "2"},
			immediate: 3, statuses: []int{408, 429, 500, 502, 503, 504}, waits: []string{"1s", "1s"}},
		{version: "3.8.8", wagon: map[string]string{"maven.wagon.http.serviceUnavailableRetryStrategy.class": "com.example.Custom"}, immediate: 3},
		{version: "3.9.16", props: map[string]string{"maven.resolver.transport": "wagon", "aether.connector.http.retryHandler.count": "0"}, immediate: 3},
	} {
		p := mavenRetryPolicy(tc.version, tc.props, tc.wagon, tc.id)
		var w []string
		if p.httpWait != nil {
			w = waits(p)
		}
		if p.immediate != tc.immediate || !reflect.DeepEqual(statuses(p), tc.statuses) || !reflect.DeepEqual(w, tc.waits) {
			t.Errorf("%s %v %v: got %d %v %v, want %d %v %v", tc.version, tc.props, tc.wagon, p.immediate, statuses(p), w, tc.immediate, tc.statuses, tc.waits)
		}
	}
}

// Maven's immediate tries stop once jvmup starts no further attempt, and
// the error says so; a canceled request gets no note.
func TestMavenRetryTimeBudget(t *testing.T) {
	c := &testClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	r := &retrier{policy: mavenRetryPolicy("3.10.3", nil, nil, ""), sleep: c.Sleep, now: c.Now, jitter: func(time.Duration) time.Duration { return 0 }}
	b := &budget{start: c.Now(), now: c.Now}
	sends := 0
	_, err := r.sendHop(t.Context(), r.policy, b, func() (*http.Response, int, error) {
		sends++
		c.advance(maxRetryTime)
		return nil, 1, io.EOF
	})
	if sends != 1 || err == nil || !strings.HasSuffix(err.Error(), "EOF (jvmup starts none after 30s, Maven 3.10.3 would try again)") {
		t.Errorf("%d sends, %v", sends, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	sends = 0
	b = &budget{start: c.Now(), now: c.Now}
	_, err = r.sendHop(ctx, r.policy, b, func() (*http.Response, int, error) {
		sends++
		if sends == 2 {
			cancel()
		}
		return nil, 1, io.EOF
	})
	if sends != 2 || err != io.EOF {
		t.Errorf("%d sends, %v", sends, err)
	}
}

// The issue's case: an https repository behind a CONNECT proxy that closes
// the connection on the first GET of a fresh tunnel. Maven opens a new
// tunnel and asks again (observed with Maven 3.10.3); with
// retryHandler.count=0 it fails after one request (#78).
func TestMavenRetryThroughTunnel(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		gets         int
		err          string
	}{
		{"a new tunnel", "", 2, ""},
		{"count 0", "-Daether.transport.http.retryHandler.count=0\n", 1, "metadata request failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			gets := 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				gets++
				first := gets == 1
				mu.Unlock()
				if first {
					c, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						c.Close()
					}
					return
				}
				fmt.Fprint(w, fixture)
			}))
			t.Cleanup(srv.Close)
			pool := x509.NewCertPool()
			pool.AddCert(srv.Certificate())
			p, seen := schemeProxy(t, `Basic realm="p"`, false, 0)
			clearProxyEnv(t)
			unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_ARGS", "MAVEN_OPTS")
			t.Setenv("MAVEN_SKIP_RC", "1")
			pu, _ := url.Parse(p.URL)
			home, dir := t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>sps</id><protocol>https</protocol><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password><nonProxyHosts>none</nonProxyHosts></proxy></proxies></settings>`})
			writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.config})
			c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: dir, Concurrency: 1})
			c.tlsConfig = &tls.Config{RootCAs: pool}
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/maven"}, "g", "a")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			tunnels := 0
			for _, s := range seen() {
				if s == "CONNECT tunnel su:sp" {
					tunnels++
				}
			}
			if gets != tc.gets || tunnels != tc.gets {
				t.Errorf("%d requests through %d tunnels (%v), want %d", gets, tunnels, seen(), tc.gets)
			}
		})
	}
}

// Maven decides on a status from its headers and closes the answer: a body
// that stalls does not hold the retry up (#78).
func TestMavenRetryDoesNotReadTheBody(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	slept := fakeRetryClock(t)
	done := make(chan struct{})
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if !first {
			fmt.Fprint(w, fixture)
			return
		}
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(503)
		w.Write([]byte("down"))
		w.(http.Flusher).Flush()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(func() { close(done); srv.Close() })
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	start := time.Now()
	vs, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
	if err != nil || len(vs) != 2 || n != 2 || time.Since(start) > 5*time.Second {
		t.Errorf("got %v %v after %d requests and %v", vs, err, n, time.Since(start))
	}
	if got := slept(); !reflect.DeepEqual(got, []time.Duration{time.Second}) {
		t.Errorf("waited %v", got)
	}
}

// One repository that used up its retries does not stop another one on
// the same host, whose options differ (#78).
func TestMavenRetryPerRepository(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	fakeRetryClock(t)
	srv, count := actionServer(t, []string{"503"})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.count.a=0\n"})
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: "3.10.3"})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "a", URL: srv.URL + "/a"}, "org.example", "lib"); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Errorf("a: %v", err)
	}
	vs, err := c.Versions(t.Context(), model.Repository{ID: "b", URL: srv.URL + "/b"}, "org.example", "lib")
	if err != nil || len(vs) != 2 {
		t.Errorf("b: %v %v", vs, err)
	}
	if a, b := count("/a/org/example/lib/maven-metadata.xml"), count("/b/org/example/lib/maven-metadata.xml"); a != 1 || b != 2 {
		t.Errorf("%d and %d requests, want 1 and 2", a, b)
	}
}

// redirectServer answers every request with a 302 to the same path on to,
// and counts the requests per path.
func redirectServer(t *testing.T, to string) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path]++
		mu.Unlock()
		http.Redirect(w, r, to+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(s.Close)
	return s, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[path]
	}
}

// After a redirect, Maven asks again the host that failed, not the
// repository: HttpClient's RedirectExec runs both retry loops for each hop,
// and the JDK's HttpURLConnection under coursier re-sends the hop too,
// while coursier's own retries start the chain over (observed with Maven
// 3.8.8, 3.9.16, 3.10.3 and 4.0.0-rc-5, and scala-cli 1.20.0, through a
// 302 to another port that answers a 503 or closes the connection) (#93).
func TestRetryRedirectHop(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "CI")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	s := time.Second
	for _, tc := range []struct {
		name, tool, version string
		actions             []string
		first, hop          int
		slept               []time.Duration
	}{
		{"Maven: closed", "maven", "3.10.3", []string{"close"}, 1, 2, nil},
		{"Maven: 503", "maven", "3.10.3", []string{"503"}, 1, 2, []time.Duration{5 * s}},
		{"Maven: 503, then closed", "maven", "3.10.3", []string{"503", "close"}, 1, 3, []time.Duration{5 * s}},
		{"Maven: 503 twice", "maven", "3.10.3", []string{"503", "503"}, 1, 3, []time.Duration{5 * s, 10 * s}},
		{"Maven 3.9: 503", "maven", "3.9.16", []string{"503"}, 1, 2, []time.Duration{5 * s}},
		{"Wagon: closed", "maven", "3.8.8", []string{"close"}, 1, 2, nil},
		{"Maven 4, JDK transport: closed", "maven", "4.0.0-rc-5", []string{"close"}, 1, 2, nil},
		{"coursier: reset", "scala-cli", "1.20.0", []string{"reset"}, 1, 2, nil},
		{"coursier: 503", "scala-cli", "1.20.0", []string{"503"}, 2, 2, []time.Duration{s}},
		{"sbt 1.11.7: reset", "sbt", "1.11.7", []string{"reset"}, 1, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			hop, hopCount := actionServer(t, tc.actions)
			first, firstCount := redirectServer(t, hop.URL)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), repo(first.URL), "org.example", "lib")
			if err != nil || len(vs) != 2 {
				t.Errorf("got %v %v", vs, err)
			}
			if a, b := firstCount(path), hopCount(path); a != tc.first || b != tc.hop {
				t.Errorf("%d requests to the repository and %d to the hop, want %d and %d", a, b, tc.first, tc.hop)
			}
			if got := slept(); !reflect.DeepEqual(got, tc.slept) {
				t.Errorf("waited %v, want %v", got, tc.slept)
			}
		})
	}
}

// Maven refuses a repository whose retry options its native transport
// cannot read, before any request: a count, interval or intervalMax below
// 0 or a serviceUnavailable entry Integer.parseInt does not read (resolver
// 1.9.16 and later, Maven 3.9.5 and later), a retryHandler.name other than
// standard or default (resolver 1.9.13 and later, Maven 3.9.3 and later);
// Wagon fails to load when a class it is told to load cannot be (observed
// with Maven 3.8.8, 3.9.9, 3.9.11, 3.9.16, 3.10.3 and 4.0.0-rc-7) (#93).
func TestMavenRetryOptionsRefused(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	cfg := func(lines ...string) map[string]string {
		return map[string]string{".mvn/maven.config": strings.Join(lines, "\n") + "\n"}
	}
	jvm := func(opts string) map[string]string { return map[string]string{".mvn/jvm.config": opts + "\n"} }
	// JAVA_TOOL_OPTIONS of a case: the JVM groups its quotes, where the mvn
	// script of Maven 3 splits .mvn/jvm.config at each space (#188).
	toolOptions := map[string]string{
		"Wagon: a class with a space": `"-Dmaven.wagon.http.retryHandler.nonRetryableClasses=java.net.UnknownHostException, java.io.IOException" -Dmaven.wagon.http.retryHandler.class=default`,
	}
	for _, tc := range []struct {
		name, version string
		files         map[string]string
		requests      int
		err           string
	}{
		{"statuses with a space", "3.10.3", cfg("-Daether.transport.http.retryHandler.serviceUnavailable=429, 503"), 0,
			"not sent: Maven 3.10.3 refuses the repository, as aether.transport.http.retryHandler.serviceUnavailable is not a list of HTTP statuses"},
		{"statuses for the repository", "3.10.3", cfg("-Daether.transport.http.retryHandler.serviceUnavailable.central=x"), 0, "serviceUnavailable.central is"},
		{"count below 0", "3.10.3", cfg("-Daether.transport.http.retryHandler.count=-1"), 0, "retryHandler.count is below 0"},
		{"count for the repository wins", "3.10.3", cfg("-Daether.transport.http.retryHandler.count=-1", "-Daether.transport.http.retryHandler.count.central=2"), 1, ""},
		{"interval below 0, 3.9", "3.9.16", cfg("-Daether.connector.http.retryHandler.interval=-5"), 0, "aether.connector.http.retryHandler.interval is below 0"},
		{"intervalMax below 0, Maven 4", "4.0.0-rc-7", cfg("-Daether.transport.http.retryHandler.intervalMax=-1"), 0, "intervalMax is below 0"},
		{"handler name", "3.10.3", cfg("-Daether.transport.apache.retryHandler.name=bogus"), 0, "aether.transport.apache.retryHandler.name is not standard or default"},
		{"handler name, 3.9", "3.9.9", cfg("-Daether.connector.http.retryHandler.name=bogus"), 0, "aether.connector.http.retryHandler.name"},
		{"no check before 3.9.5", "3.9.4", cfg("-Daether.connector.http.retryHandler.count=-1"), 1, ""},
		{"no name before 3.9.3", "3.9.2", cfg("-Daether.connector.http.retryHandler.name=bogus"), 1, ""},
		{"the JDK transport reads none", "4.0.0-rc-5", cfg("-Daether.transport.http.retryHandler.interval=-5"), 1, ""},
		{"Wagon: a handler it cannot load", "3.8.8", jvm("-Dmaven.wagon.http.retryHandler.class=org.apache.http.impl.client.StandardHttpRequestRetryHandler"), 0,
			"not sent: Maven 3.8.8 (Wagon) cannot load its HTTP transport: -Dmaven.wagon.http.retryHandler.class names a class it cannot load"},
		{"Wagon: a class with a space", "3.8.8", nil, 0,
			"retryHandler.nonRetryableClasses names a class it cannot load"},
		{"Wagon: a class under the relocated package", "3.8.8", jvm("-Dmaven.wagon.http.retryHandler.class=default -Dmaven.wagon.http.retryHandler.nonRetryableClasses=org.apache.http.NoHttpResponseException"), 0, "cannot load"},
		{"Wagon 3.9 cannot load: the native transport reads them", "3.9.11", map[string]string{
			".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n-Daether.connector.http.retryHandler.count=-1\n",
			".mvn/jvm.config":   "-Dmaven.wagon.http.retryHandler.class=default -Dmaven.wagon.http.retryHandler.nonRetryableClasses=org.apache.maven.wagon.providers.http.httpclient.NoHttpResponseException\n"}, 0,
			"not sent: Maven 3.9.11 refuses the repository, as aether.connector.http.retryHandler.count is below 0"},
		// Maven 3.9 and 3.10 take maven.resolver.transport as written, and
		// fail the build on any other value (observed with 3.9.16 and
		// 3.10.3) (#110).
		{"transport in capitals", "3.10.3", cfg("-Dmaven.resolver.transport=WAGON"), 0,
			"not sent: Maven 3.10.3 fails the build, as maven.resolver.transport is not wagon, native, auto or default"},
		{"transport with a space", "3.9.16", cfg("-Dmaven.resolver.transport= wagon"), 0, "maven.resolver.transport is not wagon"},
		{"empty transport", "3.9.16", cfg("-Dmaven.resolver.transport="), 0, "maven.resolver.transport is not wagon"},
		{"transport auto", "3.9.16", cfg("-Dmaven.resolver.transport=auto"), 1, ""},
		{"transport default", "3.10.3", cfg("-Dmaven.resolver.transport=default"), 1, ""},
		{"Wagon: an empty strategy", "3.8.8", jvm("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class="), 0, "serviceUnavailableRetryStrategy.class names a class"},
		{"Wagon: no retries for the strategy", "3.8.8", jvm("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=standard -Dmaven.wagon.http.serviceUnavailableRetryStrategy.maxRetries=0"), 0,
			"-Dmaven.wagon.http.serviceUnavailableRetryStrategy.maxRetries is not above 0"},
		{"Wagon: no interval for the strategy", "3.8.8", jvm("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=default -Dmaven.wagon.http.serviceUnavailableRetryStrategy.retryInterval=-1"), 0,
			"retryInterval is not above 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", toolOptions[tc.name])
			fakeRetryClock(t)
			srv, count := actionServer(t, nil)
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// Wagon's retry handler: maven.wagon.http.retryHandler.class=default reads
// nonRetryableClasses, which replace HttpClient's list and match
// subclasses; a known HttpClient handler class is created with no
// arguments (3 retries, the count not read); a class jvmup does not know
// is sent once (observed with Maven 3.8.8 and 3.9.11: a connection closed
// before the answer is NoHttpResponseException, a reset SocketException;
// Maven 3.8's Wagon relocates HttpClient) (#93).
func TestMavenWagonRetryHandler(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	close5 := []string{"close", "close", "close", "close", "close"}
	reset5 := []string{"reset", "reset", "reset", "reset", "reset"}
	wagon39 := func(opts string) map[string]string {
		return map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n", ".mvn/jvm.config": opts + "\n"}
	}
	jvm := func(opts string) map[string]string { return map[string]string{".mvn/jvm.config": opts + "\n"} }
	const def = "-Dmaven.wagon.http.retryHandler.class=default -Dmaven.wagon.http.retryHandler.nonRetryableClasses="
	for _, tc := range []struct {
		name, version string
		files         map[string]string
		actions       []string
		requests      int
		err           string
	}{
		{"IOException", "3.8.8", jvm(def + "java.io.IOException"), close5, 1, "metadata request failed"},
		{"another exception", "3.8.8", jvm(def + "java.net.UnknownHostException"), close5, 4, "(after 4 attempts, as Maven 3.8.8 (Wagon) makes)"},
		{"relocated in 3.8", "3.8.8", jvm(def + "org.apache.maven.wagon.providers.http.httpclient.NoHttpResponseException"), close5, 1, "metadata request failed"},
		{"a closed connection", "3.9.11", wagon39(def + "org.apache.http.NoHttpResponseException"), close5, 1, "metadata request failed"},
		{"a reset is a SocketException", "3.9.11", wagon39(def + "org.apache.http.NoHttpResponseException"), reset5, 4, "(after 4 attempts"},
		{"SocketException, trailing comma", "3.9.11", wagon39(def + "java.net.SocketException,"), reset5, 1, "metadata request failed"},
		{"the list without default", "3.9.11", wagon39("-Dmaven.wagon.http.retryHandler.nonRetryableClasses=java.io.IOException"), close5, 4, "(after 4 attempts"},
		{"a known handler class", "3.9.11", wagon39("-Dmaven.wagon.http.retryHandler.class=org.apache.http.impl.client.StandardHttpRequestRetryHandler -Dmaven.wagon.http.retryHandler.count=1"), close5, 4, "(after 4 attempts"},
		// From Maven 3.9 the native transport reads the repository then
		// (observed with 3.9.11, 3.9.16 and 3.10.3) (#110); Maven 4 is not
		// measured.
		{"Wagon 3.10 cannot load: the native transport", "3.10.3", wagon39("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class="), []string{"503:0", "503:0", "503:0", "503:0", "503:0"}, 4,
			"HTTP 503 (after 4 attempts, as Maven 3.10.3 makes)"},
		{"Wagon 3.9 cannot load: the native transport", "3.9.16", wagon39("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class="), close5, 4, "(after 4 attempts, as Maven 3.9.16 makes)"},
		// Maven 4 reads with the next transport by priority (observed
		// with rc-5 and rc-7) (#125).
		{"Wagon of Maven 4 cannot load: the native transport", "4.0.0-rc-7", wagon39("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class="), close5, 4, "(after 4 attempts, as Maven 4.0.0-rc-7 makes)"},
		{"Wagon of Maven 4.0.0-rc-5 cannot load: the JDK transport", "4.0.0-rc-5", wagon39("-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class="), close5, 2, "(after 2 attempts, as Maven 4.0.0-rc-5 (JDK transport) makes)"},
		{"a class jvmup does not know", "3.8.8", jvm("-Dmaven.wagon.http.retryHandler.class=com.example.Retry"), close5, 1,
			"(not sent again: Maven 3.8.8 (Wagon) retries with a handler class jvmup does not know (-Dmaven.wagon.http.retryHandler.class))"},
		{"a class jvmup does not know, and the default strategy", "3.8.8", jvm("-Dmaven.wagon.http.retryHandler.class=com.example.Retry -Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=default -Dmaven.wagon.http.serviceUnavailableRetryStrategy.retryInterval=1"), []string{"503"}, 2, ""},
		{"a count as Integer.decode reads it", "3.8.8", jvm("-Dmaven.wagon.http.retryHandler.count=0x1"), close5, 2, "(after 2 attempts"},
		{"an octal count", "3.8.8", jvm("-Dmaven.wagon.http.retryHandler.count=010"), close5[:4], 5, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			srv, count := actionServer(t, tc.actions)
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// Maven 4.0.0-alpha-9 to rc-5 read repositories with maven-resolver's JDK
// transport unless maven.resolver.transport names another: the JDK's
// HttpClient sends a request again once after a connection closed before
// the answer, and asks no status again (observed with 4.0.0-alpha-13,
// rc-4 and rc-5 on JDK 21 and 25) (#93).
func TestMavenJDKTransportRetries(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	close5 := []string{"close", "close", "close", "close", "close"}
	for _, tc := range []struct {
		name, version, transport string
		actions                  []string
		requests                 int
		err                      string
	}{
		{"closed", "4.0.0-rc-5", "", close5, 2, "(after 2 attempts, as Maven 4.0.0-rc-5 (JDK transport) makes)"},
		{"closed once", "4.0.0-rc-5", "", close5[:1], 2, ""},
		{"a 503 is the answer", "4.0.0-rc-5", "", []string{"503"}, 1, "HTTP 503"},
		{"transport jdk", "4.0.0-alpha-13", "jdk", close5, 2, "(after 2 attempts"},
		{"transport apache", "4.0.0-rc-5", "apache", close5, 4, "(after 4 attempts, as Maven 4.0.0-rc-5 makes)"},
		{"rc-6 ships none", "4.0.0-rc-6", "", close5, 4, "(after 4 attempts"},
		{"alpha-8 ships none", "4.0.0-alpha-8", "", close5, 4, "(after 4 attempts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			srv, count := actionServer(t, tc.actions)
			dir := t.TempDir()
			if tc.transport != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=" + tc.transport + "\n"})
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, want error %q", err, tc.err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
	// A refused connection is tried 4 times: connected again once on each
	// of two connections (observed with JDK 21 and 25) (#139).
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	fakeRetryClock(t)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5"})
	if _, err := c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib"); err == nil || !strings.Contains(err.Error(), "(after 4 attempts") {
		t.Errorf("refused: %v", err)
	}
	// jdk.httpclient.disableRetryConnect, empty or true, turns that off,
	// from the JVM's options and from Maven's -D options alike; a closed
	// connection is still sent again (observed with rc-5 on JDK 21) (#125).
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
		want  string // in the error; "" for a single attempt
	}{
		{"JAVA_TOOL_OPTIONS", nil, map[string]string{"JAVA_TOOL_OPTIONS": "-Djdk.httpclient.disableRetryConnect"}, ""},
		{"maven.config", map[string]string{".mvn/maven.config": "-Djdk.httpclient.disableRetryConnect=TRUE\n"}, nil, ""},
		{"MAVEN_ARGS", nil, map[string]string{"MAVEN_ARGS": "-Djdk.httpclient.disableRetryConnect=true"}, ""},
		{"false", map[string]string{".mvn/jvm.config": "-Djdk.httpclient.disableRetryConnect=false\n"}, nil, "(after 4 attempts"},
		{"a settings profile is no system property", map[string]string{"home/.m2/settings.xml": `<settings><profiles><profile><id>p</id><properties>
<jdk.httpclient.disableRetryConnect>true</jdk.httpclient.disableRetryConnect></properties></profile></profiles>
<activeProfiles><activeProfile>p</activeProfile></activeProfiles></settings>`}, nil, "(after 4 attempts"},
	} {
		t.Run("refused, "+tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			fakeRetryClock(t)
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			c := NewClient(Options{HomeDir: filepath.Join(dir, "home"), ProjectDir: dir, Tool: "maven", ToolVersion: "4.0.0-rc-5"})
			// One attempt names no count.
			_, err := c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib")
			if err == nil || tc.want == "" && strings.Contains(err.Error(), "(after") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	// The JDK's conf/net.properties sets it when no system property does.
	for _, tc := range []struct {
		name, opts, want string
	}{
		{"net.properties", "", ""},
		{"a system property wins over net.properties", "-Djdk.httpclient.disableRetryConnect=false", "(after 4 attempts"},
	} {
		t.Run("refused, "+tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			fakeRetryClock(t)
			javaHome := t.TempDir()
			writeFiles(t, javaHome, map[string]string{"conf/net.properties": "jdk.httpclient.disableRetryConnect=true\n"})
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5",
				Build: &model.BuildConfig{ProxyProperties: map[string]string{"java.home": javaHome}}})
			_, err := c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib")
			if err == nil || tc.want == "" && strings.Contains(err.Error(), "(after") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("closed, disableRetryConnect", func(t *testing.T) {
		fakeRetryClock(t)
		srv, count := actionServer(t, close5)
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Djdk.httpclient.disableRetryConnect=true\n"})
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: "4.0.0-rc-5"})
		if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "lib"); err == nil || count(path) != 2 {
			t.Errorf("got %v after %d requests, want 2", err, count(path))
		}
	})
}

// net/http sends a GET once more by itself when a reused connection closes
// before the answer; that send is the tool's, so that Maven with a count
// of 0 asks once (#93).
func TestNoResendOnAReusedConnection(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "CI")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	for _, tc := range []struct {
		name, tool, version, config string
		requests                    int
		ok                          bool
	}{
		{"Maven, count 0", "maven", "3.10.3", "-Daether.transport.http.retryHandler.count=0\n", 1, false},
		{"Maven", "maven", "3.10.3", "", 2, true},
		{"sbt 1.11.7: the JDK's one re-send", "sbt", "1.11.7", "", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			served := map[string]int{}
			seen := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := r.Header["Content-Length"]; ok || len(r.TransferEncoding) > 0 {
					t.Errorf("a GET with a body: %v %v", r.Header, r.TransferEncoding)
				}
				mu.Lock()
				served[r.RemoteAddr]++
				seen[r.URL.Path]++
				again := served[r.RemoteAddr] > 1
				mu.Unlock()
				if again {
					// The connection is reused: close it unanswered.
					c, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						c.Close()
					}
					return
				}
				fmt.Fprint(w, fixture)
			}))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.config})
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: tc.tool, ToolVersion: tc.version, Concurrency: 1})
			if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "a"); err != nil {
				t.Fatal(err)
			}
			_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "b")
			if (err == nil) != tc.ok {
				t.Errorf("error %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if n := seen["/org/example/b/maven-metadata.xml"]; n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// Maven's JVM takes JDK_JAVA_OPTIONS after JAVA_TOOL_OPTIONS and before
// .mvn/jvm.config and MAVEN_OPTS (observed with Maven 3.10.3 on JDK 21,
// through a retry count set in each) (#93).
func TestMavenJDKJavaOptions(t *testing.T) {
	const key = "aether.transport.http.retryHandler.count"
	for _, tc := range []struct {
		name   string
		env    map[string]string
		config string
		want   string
		source string
	}{
		{"alone", map[string]string{"JDK_JAVA_OPTIONS": "-D" + key + "=0"}, "", "0", "JDK_JAVA_OPTIONS"},
		{"over JAVA_TOOL_OPTIONS", map[string]string{"JAVA_TOOL_OPTIONS": "-D" + key + "=0", "JDK_JAVA_OPTIONS": "-D" + key + "=1"}, "", "1", "JDK_JAVA_OPTIONS"},
		{"under MAVEN_OPTS", map[string]string{"JDK_JAVA_OPTIONS": "-D" + key + "=0", "MAVEN_OPTS": "-D" + key + "=2"}, "", "2", "MAVEN_OPTS"},
		{"under jvm.config", map[string]string{"JDK_JAVA_OPTIONS": "-D" + key + "=0"}, "-D" + key + "=1", "1", ".mvn/jvm.config"},
	} {
		dir := t.TempDir()
		if tc.config != "" {
			writeFiles(t, dir, map[string]string{".mvn/jvm.config": tc.config})
		}
		env := mavenEnv{goos: "linux", version: "3.10.3", getenv: func(k string) string { return tc.env[k] }}
		if p := mavenJVMProperties(dir, env)[key]; p.value != tc.want || p.source != tc.source {
			t.Errorf("%s: got %v, want %s from %s", tc.name, p, tc.want, tc.source)
		}
		if got := mavenResolverProperties(dir, env)[key]; got != tc.want {
			t.Errorf("%s: resolver property %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The java launcher of Java 8 ignores JDK_JAVA_OPTIONS: on it, Maven's
// retries, proxies and transport take nothing from there (observed with
// Zulu 8u514 and Maven 3.9.16: a retry count of 0 there leaves 4 requests
// for a closed connection; in JAVA_TOOL_OPTIONS, or on JDK 21, 1). The
// Java version is what mvn -v said, else the release file of the JDK
// (#110).
func TestMavenJDKJavaOptionsOnJava8(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	t.Setenv("JDK_JAVA_OPTIONS", "-Daether.connector.http.retryHandler.count=0")
	const path = "/org/example/lib/maven-metadata.xml"
	close5 := []string{"close", "close", "close", "close", "close"}
	jdk := func(version string, jre bool) string {
		home := t.TempDir()
		writeFiles(t, home, map[string]string{"release": "JAVA_VERSION=\"" + version + "\"\nIMPLEMENTOR=\"Example\"\n"})
		if jre {
			return filepath.Join(home, "jre")
		}
		return home
	}
	for _, tc := range []struct {
		name     string
		build    *model.BuildConfig
		requests int
	}{
		{"Java 8, from mvn -v", &model.BuildConfig{MavenJavaVersion: "1.8.0_514"}, 4},
		{"Java 21, from mvn -v", &model.BuildConfig{MavenJavaVersion: "21.0.13.1"}, 1},
		{"Java 8, from its release file", &model.BuildConfig{ProxyProperties: model.JVMProperties{"java.home": jdk("1.8.0_514", true)}}, 4},
		{"Java 11, from its release file", &model.BuildConfig{ProxyProperties: model.JVMProperties{"java.home": jdk("11.0.25", false)}}, 1},
		{"mvn -v wins", &model.BuildConfig{MavenJavaVersion: "17.0.2", ProxyProperties: model.JVMProperties{"java.home": jdk("1.8.0_514", false)}}, 1},
		{"unknown: as a current Java", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			srv, count := actionServer(t, close5)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.16", Build: tc.build})
			c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
	t.Run("JAVA_TOOL_OPTIONS still counts", func(t *testing.T) {
		fakeRetryClock(t)
		t.Setenv("JAVA_TOOL_OPTIONS", "-Daether.connector.http.retryHandler.count=0")
		srv, count := actionServer(t, close5)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.16", Build: &model.BuildConfig{MavenJavaVersion: "1.8.0_514"}})
		c.Versions(t.Context(), repo(srv.URL), "org.example", "lib")
		if n := count(path); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
	t.Run("the transport", func(t *testing.T) {
		t.Setenv("JDK_JAVA_OPTIONS", "-Dmaven.resolver.transport=wagon")
		s, err := readSettings(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.16", Build: &model.BuildConfig{MavenJavaVersion: "1.8.0_514"}})
		if err != nil || s.mavenTransport.kind != transportNative {
			t.Errorf("transport %d (%v), want the native one", s.mavenTransport.kind, err)
		}
	})
}

// Over TLS, where the connection may be HTTP/2, net/http's own re-send on a
// reused connection is counted as one of Maven's (#93).
func TestResendOnAReusedTLSConnectionCounts(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	fakeRetryClock(t)
	var mu sync.Mutex
	n := 0
	seen := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		seen[r.URL.Path]++
		first := n == 1
		mu.Unlock()
		if !first {
			// Every request after the first: closed unanswered, so the
			// reused connection fails and so does every new one.
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				c.Close()
			}
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.count=1\n"})
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: "3.10.3", Concurrency: 1})
	c.tlsConfig = &tls.Config{RootCAs: pool}
	if _, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "a"); err != nil {
		t.Fatal(err)
	}
	_, err := c.Versions(t.Context(), repo(srv.URL), "org.example", "b")
	if err == nil || !strings.Contains(err.Error(), "(after 2 attempts, as Maven 3.10.3 makes)") {
		t.Errorf("error %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := seen["/org/example/b/maven-metadata.xml"]; got != 2 {
		t.Errorf("%d requests, want 2", got)
	}
}

// A proxy's 407 makes two requests for one send of the tool's: neither is
// a re-send of net/http's, so Maven's count is left whole (#93).
func TestProxyChallengeIsNoResend(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_ARGS", "MAVEN_OPTS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	fakeRetryClock(t)
	var mu sync.Mutex
	var seen []string
	authorized := 0
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth := r.Header.Get("Proxy-Authorization") != ""
		seen = append(seen, fmt.Sprintf("%s auth=%v", r.URL.Path, auth))
		if auth {
			authorized++
		}
		n := authorized
		mu.Unlock()
		switch {
		case !auth:
			w.Header().Set("Proxy-Authenticate", `Basic realm="p"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
		case n == 1:
			// The first request with credentials: closed unanswered.
			if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
		default:
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(p.Close)
	pu, _ := url.Parse(p.URL)
	home, dir := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>sp</id><protocol>http</protocol><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password></proxy></proxies></settings>`})
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.count=1\n"})
	c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: dir, Concurrency: 1})
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
		mu.Lock()
		defer mu.Unlock()
		t.Errorf("%v; proxy saw %q", err, seen)
	}
}

// Maven counts a status's attempts per hop: with a count of 1, a 503 from
// the repository and then a 503 from the host it redirects to are each
// asked once more (ServiceUnavailableRetryExec inside RedirectExec) (#93).
func TestMavenStatusAttemptsPerHop(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	fakeRetryClock(t)
	const path = "/org/example/lib/maven-metadata.xml"
	hop, hopCount := actionServer(t, []string{"503"})
	var mu sync.Mutex
	first := 0
	repoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		first++
		n := first
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, hop.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(repoSrv.Close)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Daether.transport.http.retryHandler.count=1\n"})
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: "maven", ToolVersion: "3.10.3"})
	if _, err := c.Versions(t.Context(), repo(repoSrv.URL), "org.example", "lib"); err != nil {
		t.Error(err)
	}
	if n := hopCount(path); first != 2 || n != 2 {
		t.Errorf("%d requests to the repository, %d to the hop; want 2 and 2", first, n)
	}
}

// Once a request's re-sends at once are used up, the next requests to that
// repository are sent once, until it answers (#93).
func TestMavenResendsGiveUp(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	clearProxyEnv(t)
	fakeRetryClock(t)
	srv, count := actionServer(t, []string{"close", "close", "close", "close", "close"})
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3", Concurrency: 1})
	r := repo(srv.URL)
	if _, err := c.Versions(t.Context(), r, "org.example", "lib"); err == nil || !strings.Contains(err.Error(), "(after 4 attempts") {
		t.Errorf("first: %v", err)
	}
	if _, err := c.Versions(t.Context(), r, "org.example", "lib"); err == nil {
		t.Error("second: no error")
	}
	if n := count("/org/example/lib/maven-metadata.xml"); n != 5 {
		t.Errorf("%d requests, want 4 and then 1", n)
	}
}

// A transport value Maven rejects fails its build before it reads a local
// repository too (#110).
func TestMavenRejectedTransportLocalRepository(t *testing.T) {
	unsetEnv(t, "MAVEN_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	t.Setenv("MAVEN_SKIP_RC", "1")
	local := t.TempDir()
	writeFiles(t, local, map[string]string{"org/example/lib/1.0/lib-1.0.pom": "<project/>"})
	u := (&url.URL{Scheme: "file", Path: filepath.ToSlash(local)}).String()
	if runtime.GOOS == "windows" {
		u = "file:///" + filepath.ToSlash(local)
	}
	for _, tc := range []struct{ args, err string }{
		{"-Dmaven.resolver.transport=WAGON", "not sent: Maven 3.9.16 fails the build"},
		{"-Dmaven.resolver.transport=wagon", ""},
	} {
		t.Run(tc.args, func(t *testing.T) {
			t.Setenv("MAVEN_ARGS", tc.args)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.16"})
			got, err := c.Versions(t.Context(), model.Repository{ID: "local", URL: u}, "org.example", "lib")
			if tc.err == "" && (err != nil || len(got) != 1) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got %v, %v; want error %q", got, err, tc.err)
			}
		})
	}
}

// One transport per Maven build, which the retries, the encoding, the
// session and the proxies follow: Maven 3.9 and 3.10 take
// maven.resolver.transport as written and fail the build on another value,
// and read with the native transport when Wagon cannot load (observed with
// 3.9.11, 3.9.16 and 3.10.3) (#110).
// Maven 3.9 and later pick the transporter factory of the highest
// priority, aether.priority.<class>, <SimpleName> or the name without
// Factory, the first Float.parseFloat reads; maven.resolver.transport
// raises one simple name to Float.MAX_VALUE; NaN turns a factory off; a
// tie or aether.priority.implicit goes by the order of registration
// (observed with mvn -X on 3.9.16, 3.10.3, 4.0.0-rc-5 and rc-7) (#125).
func TestMavenTransportPriorities(t *testing.T) {
	const (
		wagonKey  = "aether.priority.WagonTransporterFactory"
		wagonFQCN = "aether.priority.org.eclipse.aether.transport.wagon.WagonTransporterFactory"
	)
	broken := map[string]string{"maven.wagon.http.retryHandler.class": "org/example/Handler"}
	for _, tc := range []struct {
		name, version string
		props, wagon  map[string]string
		kind          mavenTransportKind
		refuse        string
	}{
		{"Wagon above", "3.9.16", map[string]string{wagonKey: "1000"}, nil, transportWagon, ""},
		{"Wagon above, 3.10", "3.10.3", map[string]string{wagonKey: "1000"}, nil, transportWagon, ""},
		{"Wagon above, unknown version", "", map[string]string{wagonKey: "1e3f"}, nil, transportWagon, ""},
		{"a tie goes to the native transport", "3.10.3", map[string]string{wagonKey: "5"}, nil, transportNative, ""},
		{"the name without Factory", "3.9.16", map[string]string{"aether.priority.WagonTransporter": "6"}, nil, transportWagon, ""},
		{"the class name", "3.9.16", map[string]string{wagonFQCN: "6"}, nil, transportWagon, ""},
		{"a value it cannot read leaves the next key", "3.10.3", map[string]string{wagonKey: "x", "aether.priority.WagonTransporter": "7"}, nil, transportWagon, ""},
		{"the class name wins", "3.10.3", map[string]string{wagonFQCN: "-7", wagonKey: "7"}, nil, transportNative, ""},
		{"auto keeps the priorities", "3.10.3", map[string]string{"maven.resolver.transport": "auto", wagonKey: "6"}, nil, transportWagon, ""},
		{"native, and Wagon at Infinity", "3.9.16", map[string]string{"maven.resolver.transport": "native", wagonKey: "Infinity"}, nil, transportWagon, ""},
		{"native, and Wagon beyond a float", "3.10.3", map[string]string{"maven.resolver.transport": "native", wagonFQCN: "3.5e38"}, nil, transportWagon, ""},
		{"native, and Wagon at MAX_VALUE: a tie", "3.10.3", map[string]string{"maven.resolver.transport": "native", wagonKey: "3.4028235E38"}, nil, transportNative, ""},
		{"wagon, and the native class at Infinity", "3.9.16", map[string]string{"maven.resolver.transport": "wagon",
			"aether.priority.org.eclipse.aether.transport.http.HttpTransporterFactory": "Infinity"}, nil, transportNative, ""},
		{"3.10 reads the Apache class", "3.10.3", map[string]string{"maven.resolver.transport": "wagon",
			"aether.priority.org.eclipse.aether.transport.http.HttpTransporterFactory": "Infinity"}, nil, transportWagon, ""},
		{"the native transport off", "3.9.16", map[string]string{"aether.priority.HttpTransporterFactory": "NaN"}, nil, transportWagon, ""},
		{"the native transport below Wagon", "3.10.3", map[string]string{"aether.priority.ApacheTransporter": "-2"}, nil, transportWagon, ""},
		{"both off", "3.10.3", map[string]string{"aether.priority.ApacheTransporterFactory": "NaN", wagonKey: "NaN"}, nil, transportNative,
			"not sent: Maven 3.10.3 has no transport for the repository, as aether.priority turns off ApacheTransporterFactory and WagonTransporterFactory"},
		{"Wagon off, 3.8", "3.8.8", map[string]string{wagonKey: " NaN "}, nil, transportWagon, "turns off WagonTransporterFactory"},
		{"the native transport off, Wagon cannot load", "3.10.3", map[string]string{"aether.priority.ApacheTransporterFactory": "NaN"}, broken, transportWagon,
			"not sent: Maven 3.10.3 (Wagon) cannot load its HTTP transport: -Dmaven.wagon.http.retryHandler.class names a class it cannot load, and aether.priority turns off ApacheTransporterFactory"},
		{"implicit order", "3.10.3", map[string]string{"aether.priority.implicit": "TRUE", wagonKey: "1000"}, nil, transportNative, ""},
		{"implicit order ignores NaN", "3.9.16", map[string]string{"aether.priority.implicit": "true", "aether.priority.HttpTransporterFactory": "NaN"}, nil, transportNative, ""},
		{"rc-5: the JDK transport", "4.0.0-rc-5", nil, nil, transportJDK, ""},
		{"rc-5: a tie with the JDK transport", "4.0.0-rc-5", map[string]string{"aether.priority.ApacheTransporterFactory": "10"}, nil, transportJDK, ""},
		{"rc-5: JDK off", "4.0.0-rc-5", map[string]string{"aether.priority.JdkTransporterFactory": "NaN"}, nil, transportNative, ""},
		{"rc-5: JDK off, Wagon ties", "4.0.0-rc-5", map[string]string{"aether.priority.JdkTransporterFactory": "NaN", wagonKey: "5"}, nil, transportWagon, ""},
		{"rc-5: apache, and JDK at Infinity", "4.0.0-rc-5", map[string]string{"maven.resolver.transport": "apache", "aether.priority.JdkTransporterFactory": "Infinity"}, nil, transportJDK, ""},
		{"rc-5: implicit", "4.0.0-rc-5", map[string]string{"aether.priority.implicit": "true", "aether.priority.JdkTransporterFactory": "NaN"}, nil, transportJDK, ""},
		{"rc-5: Wagon cannot load, JDK off", "4.0.0-rc-5", map[string]string{"maven.resolver.transport": "wagon", "aether.priority.JdkTransporterFactory": "NaN"}, broken, transportNative, ""},
		{"rc-7: a tie goes to the native transport", "4.0.0-rc-7", map[string]string{wagonKey: "5"}, nil, transportNative, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mavenTransportOf(tc.version, tc.props, tc.wagon, nil)
			if got.kind != tc.kind {
				t.Errorf("kind %d, want %d", got.kind, tc.kind)
			}
			if tc.refuse == "" && got.refuse != nil || tc.refuse != "" && (got.refuse == nil || got.refuse.Error() != tc.refuse && !strings.Contains(got.refuse.Error(), tc.refuse)) {
				t.Errorf("refuse %v, want %q", got.refuse, tc.refuse)
			}
			if got.failsBuild {
				t.Error("fails the build")
			}
		})
	}
}

// Float.parseFloat: white space around, a sign, NaN, Infinity, decimal and
// hexadecimal numbers with an f or d after them, rounded to a float.
func TestJavaFloat(t *testing.T) {
	inf := float32(math.Inf(1))
	for in, want := range map[string]float32{
		"5": 5, " 1000 ": 1000, "\t-1\n": -1, "+2.5": 2.5, "1e3f": 1000, "1E3D": 1000, ".5": 0.5, "5.": 5,
		"0x1p3": 8, "0X.8P1f": 1, "Infinity": inf, "+Infinity": inf, "-Infinity": -inf, "3.5e38": inf,
		"3.4028235E38": math.MaxFloat32, "1e-50": 0,
	} {
		if got, ok := javaFloat(in); !ok || got != want {
			t.Errorf("%q: %v %v, want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"NaN", "-NaN", " NaN"} {
		if got, ok := javaFloat(in); !ok || got == got {
			t.Errorf("%q: %v %v, want NaN", in, got, ok)
		}
	}
	for _, in := range []string{"", "x", "inf", "nan", "INFINITY", "1_000", "0x1", "1e", "e3", "1f2", "1.0.0", "--1", "0x1p3x"} {
		if got, ok := javaFloat(in); ok {
			t.Errorf("%q: %v, want none", in, got)
		}
	}
	negZero := float32(math.Copysign(0, -1))
	if javaFloatCompare(negZero, 0) != -1 || javaFloatCompare(0, negZero) != 1 || javaFloatCompare(1, 1) != 0 || javaFloatCompare(inf, math.MaxFloat32) != 1 {
		t.Error("compare")
	}
}

func TestMavenTransportOf(t *testing.T) {
	broken := map[string]string{"maven.wagon.http.serviceUnavailableRetryStrategy.class": ""}
	for _, tc := range []struct {
		version, transport string // transport "-" for none
		wagon              map[string]string
		kind               mavenTransportKind
		refuse             string
	}{
		{"3.10.3", "-", nil, transportNative, ""},
		{"3.10.3", "wagon", nil, transportWagon, ""},
		{"3.10.3", "native", nil, transportNative, ""},
		{"3.9.16", "auto", nil, transportNative, ""},
		{"3.9.16", "default", nil, transportNative, ""},
		{"3.10.3", "WAGON", nil, transportNative, "Maven 3.10.3 fails the build, as maven.resolver.transport is not"},
		{"3.9.16", " wagon", nil, transportNative, "maven.resolver.transport is not"},
		{"3.9.16", "", nil, transportNative, "maven.resolver.transport is not"},
		{"", "jdk", nil, transportNative, "maven.resolver.transport is not"},
		{"3.10.3", "wagon", broken, transportNative, ""},
		{"3.9.0", "wagon", broken, transportNative, ""},
		{"3.8.8", "-", nil, transportWagon, ""},
		{"3.8.8", "native", nil, transportWagon, ""},
		{"3.8.8", "-", broken, transportWagon, "Maven 3.8.8 (Wagon) cannot load its HTTP transport"},
		{"4.0.0-rc-5", "-", nil, transportJDK, ""},
		{"4.0.0-rc-5", "wagon", nil, transportWagon, ""},
		{"4.0.0-rc-7", "-", nil, transportNative, ""},
		{"4.0.0-rc-7", "wagon", broken, transportNative, ""},
		{"4.0.0-rc-5", "wagon", broken, transportJDK, ""},
		// Maven 4 fails on a value it does not know too (observed with
		// rc-5 and rc-7), and rc-7 has no JDK transport for jdk (#125).
		{"4.0.0-rc-7", "bogus", nil, transportNative, "Maven 4.0.0-rc-7 fails the build, as maven.resolver.transport is not wagon, apache, native, jdk, auto or default"},
		{"4.0.0-rc-5", "WAGON", nil, transportNative, "maven.resolver.transport is not"},
		{"4.0.0-rc-7", "jdk", nil, transportNative, ""},
		{"4.0.0-rc-5", "jdk", nil, transportJDK, ""},
		{"4.0.0-rc-5", "apache", nil, transportNative, ""},
		{"4.0.0-rc-5", "native", nil, transportNative, ""},
		{"3.10.3", "apache", nil, transportNative, "maven.resolver.transport is not wagon, native, auto or default"},
	} {
		props := map[string]string{}
		if tc.transport != "-" {
			props["maven.resolver.transport"] = tc.transport
		}
		got := mavenTransportOf(tc.version, props, tc.wagon, nil)
		name := tc.version + " " + tc.transport
		if got.kind != tc.kind {
			t.Errorf("%s: kind %d, want %d", name, got.kind, tc.kind)
		}
		if tc.refuse == "" && got.refuse != nil || tc.refuse != "" && (got.refuse == nil || !strings.Contains(got.refuse.Error(), tc.refuse)) {
			t.Errorf("%s: refuse %v, want %q", name, got.refuse, tc.refuse)
		}
	}
}

// Maven 4.0.0-rc-5's JDK transport refuses a repository URL with a query
// or a fragment, and Maven reads that repository with the next transport:
// the native one, or Wagon when the native one is off, or none (observed
// with rc-5 through mvn -X) (#139).
func TestMavenTransportForURL(t *testing.T) {
	broken := map[string]string{"maven.wagon.http.serviceUnavailableRetryStrategy.class": ""}
	for _, tc := range []struct {
		name, version, url string
		props, wagon       map[string]string
		kind               mavenTransportKind
		refuse             string
	}{
		{"plain", "4.0.0-rc-5", "https://repo.example/m2", nil, nil, transportJDK, ""},
		{"a query", "4.0.0-rc-5", "https://repo.example/m2?x=1", nil, nil, transportNative, ""},
		{"an empty query", "4.0.0-rc-5", "https://repo.example/m2?", nil, nil, transportNative, ""},
		{"a fragment", "4.0.0-rc-5", "https://repo.example/m2#f", nil, nil, transportNative, ""},
		{"an empty fragment", "4.0.0-rc-5", "https://repo.example/m2#", nil, nil, transportNative, ""},
		{"jdk asked for", "4.0.0-rc-5", "https://repo.example/m2?x=1", map[string]string{"maven.resolver.transport": "jdk"}, nil, transportNative, ""},
		{"native off", "4.0.0-rc-5", "https://repo.example/m2?x=1", map[string]string{"aether.priority.ApacheTransporterFactory": "NaN"}, nil, transportWagon, ""},
		{"native off, Wagon cannot load", "4.0.0-rc-5", "https://repo.example/m2?x=1", map[string]string{"aether.priority.ApacheTransporterFactory": "NaN"}, broken, transportJDK,
			"Maven 4.0.0-rc-5 has no transport for the repository, as its JDK transport refuses a URL with a query or a fragment"},
		{"Wagon first", "4.0.0-rc-5", "https://repo.example/m2?x=1", map[string]string{"maven.resolver.transport": "wagon"}, nil, transportWagon, ""},
		// From resolver 2.0.18 the native transport refuses it too, and
		// Wagon reads it (observed with 3.10.3 and rc-7 through mvn -X)
		// (#153).
		{"rc-7", "4.0.0-rc-7", "https://repo.example/m2?x=1", nil, nil, transportWagon, ""},
		{"rc-7 plain", "4.0.0-rc-7", "https://repo.example/m2", nil, nil, transportNative, ""},
		{"rc-6", "4.0.0-rc-6", "https://repo.example/m2#f", nil, nil, transportWagon, ""},
		{"3.10", "3.10.3", "https://repo.example/m2?x=1", nil, nil, transportWagon, ""},
		{"3.10.0", "3.10.0", "https://repo.example/m2?", nil, nil, transportWagon, ""},
		{"3.10 plain", "3.10.3", "https://repo.example/m2", nil, nil, transportNative, ""},
		{"a version not known", "", "https://repo.example/m2?x=1", nil, nil, transportWagon, ""},
		{"3.10 native asked for", "3.10.3", "https://repo.example/m2?x=1", map[string]string{"maven.resolver.transport": "native"}, nil, transportWagon, ""},
		{"3.10, Wagon cannot load", "3.10.3", "https://repo.example/m2?x=1", nil, broken, transportNative,
			"Maven 3.10.3 has no transport for the repository, as its native transport refuses a URL with a query or a fragment"},
		{"rc-7, Wagon off", "4.0.0-rc-7", "https://repo.example/m2?x=1", map[string]string{"aether.priority.WagonTransporterFactory": "NaN"}, nil, transportNative,
			"Maven 4.0.0-rc-7 has no transport for the repository, as its native transport refuses a URL with a query or a fragment"},
		{"3.9 keeps the native one", "3.9.16", "https://repo.example/m2?x=1", nil, nil, transportNative, ""},
		{"Maven 4 before rc-5 keeps the native one", "4.0.0-alpha-8", "https://repo.example/m2?x=1", nil, nil, transportNative, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mavenTransportOf(tc.version, tc.props, tc.wagon, nil).forURL(tc.url, false)
			if got.kind != tc.kind {
				t.Errorf("kind %d, want %d", got.kind, tc.kind)
			}
			if tc.refuse == "" && got.refuse != nil || tc.refuse != "" && (got.refuse == nil || !strings.Contains(got.refuse.Error(), tc.refuse)) {
				t.Errorf("refuse %v, want %q", got.refuse, tc.refuse)
			}
		})
	}
}

// One rc-5 build reads a repository with a query with the native
// transport (Basic in the first request, the query left out, its retries)
// and the others with the JDK transport (Basic after a 401), also through
// a mirror: the URL Maven reads is the mirror's (observed with rc-5
// through a logging server: http://host/m2?x=1 read as /m2/g/a/..., Basic
// with each request after the 401 of Maven's own .meta/prefixes.txt)
// (#139).
func TestMavenTransportPerRepository(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("cu:cp"))
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, r.URL.RequestURI()+" "+auth)
		mu.Unlock()
		if auth == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.Path, "/busy/") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name, url, mirror string
		want              []string
	}{
		{"plain", srv.URL + "/m2/", "", []string{"/m2/g/a/maven-metadata.xml ", "/m2/g/a/maven-metadata.xml " + basic}},
		{"a query", srv.URL + "/m2?x=1", "", []string{"/m2/g/a/maven-metadata.xml " + basic}},
		{"an empty query", srv.URL + "/m2?", "", []string{"/m2/g/a/maven-metadata.xml " + basic}},
		{"a mirror with a query", srv.URL + "/m2/", srv.URL + "/mirror?x=1", []string{"/mirror/g/a/maven-metadata.xml " + basic}},
		{"a plain mirror", srv.URL + "/m2?x=1", srv.URL + "/mirror/", []string{"/mirror/g/a/maven-metadata.xml ", "/mirror/g/a/maven-metadata.xml " + basic}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			seen = nil
			mu.Unlock()
			home := t.TempDir()
			settings := `<settings><servers><server><id>corp</id><username>cu</username><password>cp</password></server>` +
				`<server><id>m</id><username>cu</username><password>cp</password></server></servers>`
			if tc.mirror != "" {
				settings += `<mirrors><mirror><id>m</id><mirrorOf>corp</mirrorOf><url>` + strings.ReplaceAll(tc.mirror, "&", "&amp;") + `</url></mirror></mirrors>`
			}
			writeFiles(t, home, map[string]string{".m2/settings.xml": settings + `</settings>`})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5"})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: tc.url}, "g", "a"); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(seen, tc.want) {
				t.Errorf("the server saw %q, want %q", seen, tc.want)
			}
		})
	}
	// The retries follow the transport: the JDK transport asks a 503
	// once, the native one again.
	pol := mavenRetrier(mavenTransportOf("4.0.0-rc-5", nil, nil, nil), nil, nil)
	again := func(p *retryPolicy) bool { return p.kind(http.StatusServiceUnavailable) != final }
	if jdk, native := pol.forRepo("corp", srv.URL+"/m2/", false), pol.forRepo("corp", srv.URL+"/m2?x=1", false); again(jdk) || !again(native) {
		t.Errorf("a 503 asked again: JDK %v, native %v", again(jdk), again(native))
	}
}

// A URL whose query is credential parameters only keeps them apart
// (model.Repository.QueryCredentials, extract.MoveUserinfo); Maven 4.0.0-rc-5
// still reads it with the native transport, which leaves the query out,
// for metadata and POMs alike (#139).
func TestMavenTransportQueryCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	unsetRepoEnv(t, "qc")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("cu:cp"))
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, r.URL.RequestURI()+" "+auth)
		mu.Unlock()
		if auth == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".pom") {
			fmt.Fprint(w, `<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>a</artifactId><version>1</version></project>`)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>qc</id><username>cu</username><password>cp</password></server></servers></settings>`})
	repo := model.Repository{ID: "qc", URL: srv.URL + "/m2", QueryCredentials: "access_token"}
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5",
		Build: &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "qc", FromURL: srv.URL + "/m2", Query: "access_token=t"}}}})
	if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
		t.Error(err)
	}
	if _, err := c.MavenPrerequisite(t.Context(), repo, "g", "a", "1"); err != nil {
		t.Error(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"/m2/g/a/maven-metadata.xml " + basic, "/m2/g/a/1/a-1.pom " + basic}; !slices.Equal(seen, want) {
		t.Errorf("the server saw %q, want %q", seen, want)
	}
	pol := mavenRetrier(mavenTransportOf("4.0.0-rc-5", nil, nil, nil), nil, nil)
	if p := pol.forRepo("qc", repo.URL, true); p.kind(http.StatusServiceUnavailable) == final {
		t.Error("the JDK transport's retries for a URL with credential parameters")
	}
}

// Maven 3.10 and 4.0.0-rc-7 read a repository whose URL has a query with
// Wagon, as their native transport refuses it: the query before the path,
// Basic as UTF-8, and Wagon's retries (observed with 3.10.3 and rc-7
// through mvn -X and a logging server: "/m2?x=1/com/example/...", Basic
// dTpww6Q= for u:pä); the other repositories of the build keep the native
// transport (#153).
func TestMavenNativeRefusesQuery(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	utf8Basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:pä"))
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, r.URL.RequestURI()+" "+auth)
		mu.Unlock()
		if auth == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	for _, v := range []string{"3.10.3", "4.0.0-rc-7"} {
		t.Run(v, func(t *testing.T) {
			mu.Lock()
			seen = nil
			mu.Unlock()
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>q</id><username>u</username><password>pä</password></server></servers></settings>`})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: v})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "q", URL: srv.URL + "/m2?x=1"}, "g", "a"); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			// Wagon's first request of a file goes without credentials;
			// jvmup sends them at once, as for any Wagon build.
			if want := "/m2?x=1/g/a/maven-metadata.xml " + utf8Basic; len(seen) == 0 || seen[len(seen)-1] != want {
				t.Errorf("the server saw %q, want it to end with %q", seen, want)
			}
			// Wagon asks no status again; the native transport asks a 503
			// again.
			pol := mavenRetrier(mavenTransportOf(v, nil, nil, nil), nil, nil)
			again := func(p *retryPolicy) bool { return p.kind(http.StatusServiceUnavailable) != final }
			if native, wagon := pol.forRepo("q", srv.URL+"/m2", false), pol.forRepo("q", srv.URL+"/m2?x=1", false); !again(native) || again(wagon) {
				t.Errorf("a 503 asked again: native %v, Wagon %v", again(native), again(wagon))
			}
		})
	}
}
