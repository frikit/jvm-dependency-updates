package metadata

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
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
		{version: "3.9.16", props: map[string]string{"aether.connector.http.retryHandler.count": "-1"}, immediate: 0, statuses: []int{429, 503}},
		{version: "3.9.16", props: map[string]string{"aether.connector.http.retryHandler.interval": "x", "aether.connector.http.retryHandler.intervalMax": "7000"},
			immediate: 3, statuses: []int{429, 503}, waits: []string{"5s", "0snot asked again: Maven 3.9.16 waits at most 7s, not 10s", "0snot asked again: Maven 3.9.16 waits at most 7s, not 15s"}},
		{version: "3.10.3", props: map[string]string{"aether.transport.http.retryHandler.intervalMax": "7000"}, immediate: 3, statuses: []int{429, 502, 503, 504}, waits: []string{"5s", "7s", "7s"}},
		{version: "3.10.3", props: map[string]string{"aether.transport.http.retryHandler.serviceUnavailable": "408, x,500"}, immediate: 3, statuses: []int{408, 500}, waits: []string{"5s", "10s", "15s"}},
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
	u, _ := url.Parse("http://repo.example/x")
	sends := 0
	_, _, err := r.do(t.Context(), u, func() (*http.Response, string, error) {
		sends++
		c.advance(maxRetryTime)
		return nil, "", io.EOF
	})
	if sends != 1 || err == nil || !strings.HasSuffix(err.Error(), "EOF (jvmup starts none after 30s, Maven 3.10.3 would try again)") {
		t.Errorf("%d sends, %v", sends, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	sends = 0
	_, _, err = r.do(ctx, u, func() (*http.Response, string, error) {
		sends++
		if sends == 2 {
			cancel()
		}
		return nil, "", io.EOF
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
			unsetEnv(t, "JAVA_TOOL_OPTIONS", "MAVEN_ARGS", "MAVEN_OPTS")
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
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS")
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
	unsetEnv(t, "MAVEN_OPTS", "MAVEN_ARGS", "JAVA_TOOL_OPTIONS")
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
