package metadata

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// failingServer answers each request to a path: the first fail of them
// fail as mode says ("reset": the connection is reset before an answer,
// "hang": no answer for hang, "503"), the others with the metadata. It
// counts the requests per path.
func failingServer(t *testing.T, mode string, fail int, hang time.Duration) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	done := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := seen[r.URL.Path]
		seen[r.URL.Path]++
		mu.Unlock()
		if i < fail {
			switch mode {
			case "reset":
				c, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				if tc, ok := c.(*net.TCPConn); ok {
					tc.SetLinger(0)
				}
				c.Close()
				return
			case "hang":
				select {
				case <-time.After(hang):
				case <-done:
				}
				return
			case "503":
				w.WriteHeader(503)
				return
			}
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(func() { close(done); s.Close() })
	return s, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[path]
	}
}

// Requests that get no answer, as the coursier of each tool repeats them
// (#44): the JDK sends a GET once more at once when the connection fails
// after it went out (observed with sbt 1.11.7 and scala-cli 1.19.0 against
// a server that resets the connection), coursier 2.1.26 and later (sbt
// 2.0.10 and later, scala-cli 1.19.0, Mill 1.3.0 and later) try 5 times
// after 10, 20, 40 and 80 ms (observed with scala-cli 1.19.0: 10 requests
// for a connection that is always reset, 5 for a read that always times
// out), coursier before 2.1.25 not at all (observed with sbt 1.11.7).
func TestRetriesNetworkFailures(t *testing.T) {
	unsetEnv(t, "CI", "COURSIER_MAX_HTTP_RETRY_AFTER", "COURSIER_MAX_THROTTLE_WAIT")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	ms := time.Millisecond
	backoff := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms}
	for _, tc := range []struct {
		name, tool, version, mode string
		fail                      int
		requests                  int
		slept                     []time.Duration
		err                       string
	}{
		{"reset once, sbt 1.11.7", "sbt", "1.11.7", "reset", 1, 2, nil, ""},
		{"reset twice, sbt 1.11.7", "sbt", "1.11.7", "reset", 2, 2, nil, "metadata request failed"},
		{"503 once, sbt 1.11.7", "sbt", "1.11.7", "503", 1, 1, nil, "HTTP 503"},
		{"503 once, sbt 2.1.3", "sbt", "2.1.3", "503", 1, 2, []time.Duration{time.Second}, ""},
		{"reset always, sbt 2.1.3", "sbt", "2.1.3", "reset", 99, 10, backoff, "(after 5 attempts, as sbt 2.1.3 makes)"},
		{"reset 3 times, scala-cli 1.19.0", "scala-cli", "1.19.0", "reset", 3, 4, backoff[:1], ""},
		{"reset always, sbt 2.0.5 (coursier 2.1.25-M26)", "sbt", "2.0.5", "reset", 99, 10, backoff, "(after 5 attempts, as sbt 2.0.5 makes)"},
		{"reset always, Mill 1.0.6", "mill", "1.0.6", "reset", 99, 2, nil, "metadata request failed"},
		{"reset once, Bazel", "bazel", "", "reset", 1, 2, nil, ""},
		{"reset once, Pants", "pants", "", "reset", 1, 2, nil, ""},
		{"reset once, Gradle 9.9.4: its HttpClient's re-send", "gradle", "9.9.4", "reset", 1, 2, nil, ""},
		{"reset always, Gradle 9.9.4", "gradle", "9.9.4", "reset", 99, 12, []time.Duration{time.Second, 2 * time.Second}, "(after 3 attempts, as Gradle 9.9.4 makes)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			s, count := failingServer(t, tc.mode, tc.fail, 0)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), repo(s.URL), "org.example", "lib")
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

// A read that times out is tried again by coursier 2.1.26 and later, not
// by the JDK (observed with scala-cli 1.19.0 and COURSIER_READ_TIMEOUT)
// (#44).
func TestRetriesTimeout(t *testing.T) {
	unsetEnv(t, "CI")
	clearProxyEnv(t)
	const path = "/org/example/lib/maven-metadata.xml"
	for _, tc := range []struct {
		tool, version string
		requests      int
		ok            bool
	}{
		{"scala-cli", "1.19.0", 2, true},
		{"sbt", "1.11.7", 1, false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			fakeRetryClock(t)
			s, count := failingServer(t, "hang", 1, 5*time.Second)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Timeout: 200 * time.Millisecond})
			_, err := c.Versions(t.Context(), repo(s.URL), "org.example", "lib")
			if (err == nil) != tc.ok {
				t.Errorf("error %v", err)
			}
			if n := count(path); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

// A refused connection is retried by coursier 2.1.26 and later, an
// unknown host too; a proxy setting jvmup cannot use never is.
func TestRetriesRefused(t *testing.T) {
	unsetEnv(t, "CI")
	clearProxyEnv(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	for _, tc := range []struct {
		tool, version string
		slept         int
		err           string
	}{
		{"scala-cli", "1.19.0", 4, "(after 5 attempts, as scala-cli 1.19.0 makes)"},
		// One attempt: the refused dial itself ("connection refused",
		// "actively refused" on Windows), found as an error, not a text.
		{"sbt", "1.11.7", 0, ""},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			slept := fakeRetryClock(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib")
			if err == nil || !strings.Contains(err.Error(), tc.err) || classifyFailure(err) != connectFail {
				t.Errorf("error %v, want %q and a refused dial", err, tc.err)
			}
			if n := len(slept()); n != tc.slept {
				t.Errorf("%d waits, want %d", n, tc.slept)
			}
		})
	}
	for _, tc := range []struct {
		err  error
		want netFailure
	}{
		{&net.DNSError{Err: "no such host", Name: "repo.example"}, hostFail},
		{&net.OpError{Op: "dial", Err: errors.New("connection refused")}, connectFail},
		{&net.OpError{Op: "proxyconnect", Err: &net.OpError{Op: "dial", Err: errors.New("refused")}}, connectFail},
		{&net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, resetFail},
		{errors.New("tls: handshake failure"), tlsFail},
		{timeoutError{}, timeoutFail},
		{errors.New("-Dhttps.proxyPort (MAVEN_OPTS) is out of range"), notNetwork},
	} {
		if got := classifyFailure(tc.err); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.err, got, tc.want)
		}
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// jvmup starts no attempt after maxRetryTime: requests that time out are
// tried twice at the default --timeout of 20 s, not 5 times.
func TestRetryTimeBudget(t *testing.T) {
	slept := fakeRetryClock(t)
	r := &retrier{policy: retryPolicyFor("scala-cli", "1.19.0", func(string) (string, bool) { return "", false }, nil, "", true, ""), sleep: retrySleep, now: retryNow, jitter: retryJitter}
	u, _ := url.Parse("https://repo.example/m2/x")
	sent := 0
	timesOut := func() (*http.Response, string, error) {
		sent++
		retrySleep(t.Context(), 20*time.Second) // the attempt's own time
		return nil, "", timeoutError{}
	}
	_, _, err := r.do(t.Context(), u, timesOut)
	if err == nil || sent != 2 || !strings.Contains(err.Error(), "(after 2 attempts; jvmup stops retrying after 30s, scala-cli 1.19.0 would try again)") {
		t.Errorf("%v after %d requests, waited %v", err, sent, slept())
	}
}

// A request that waits for a host's pause reads it again when it wakes:
// another answer may have made it longer meanwhile (#44).
func TestRetryHoldOffExtended(t *testing.T) {
	slept := fakeRetryClock(t)
	r := &retrier{policy: retryPolicyFor("mill", "1.4.1", func(string) (string, bool) { return "", false }, nil, "", true, ""), now: retryNow, jitter: retryJitter}
	u, _ := url.Parse("https://repo.example/m2/x")
	h := r.host(r.policy, u, "")
	start := retryNow()
	h.notBefore = start.Add(time.Second)
	first := true
	r.sleep = func(ctx context.Context, d time.Duration) error {
		if first {
			first = false
			// Another lookup's 429 extends the pause to 5 s meanwhile.
			r.mu.Lock()
			h.notBefore = start.Add(5 * time.Second)
			r.mu.Unlock()
		}
		return retrySleep(ctx, d)
	}
	var sentAt time.Time
	ok := func() (*http.Response, string, error) {
		sentAt = retryNow()
		return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}, "", nil
	}
	if _, _, err := r.do(t.Context(), u, ok); err != nil {
		t.Fatal(err)
	}
	if sentAt.Before(start.Add(5 * time.Second)) {
		t.Errorf("sent %v into the pause of 5s; waited %v", sentAt.Sub(start), slept())
	}
	if got := slept(); !reflect.DeepEqual(got, []time.Duration{time.Second, 4 * time.Second}) {
		t.Errorf("waited %v", got)
	}
}

// coursier adds up to the smaller of the pause and a second, at random,
// to a host's pause (Retry.scala, coursier 2.1.26 and 2.1.27) (#44).
func TestRetryJitter(t *testing.T) {
	unsetEnv(t, "CI", "COURSIER_MAX_HTTP_RETRY_AFTER", "COURSIER_MAX_THROTTLE_WAIT")
	slept := fakeRetryClock(t)
	var limits []time.Duration
	retryJitter = func(limit time.Duration) time.Duration {
		limits = append(limits, limit)
		return limit / 2
	}
	s, _ := retryServer(t, []int{429, 200}, map[int]string{0: "3"})
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1"})
	if _, err := c.Versions(t.Context(), repo(s.URL), "org.example", "lib"); err != nil {
		t.Fatal(err)
	}
	if got := slept(); !reflect.DeepEqual(got, []time.Duration{3*time.Second + 500*time.Millisecond}) || !reflect.DeepEqual(limits, []time.Duration{time.Second}) {
		t.Errorf("waited %v, jitter limits %v", got, limits)
	}
	for range 100 {
		if j := defaultJitter(1500 * time.Millisecond); j < 0 || j > 1500*time.Millisecond {
			t.Fatalf("jitter %v", j)
		}
	}
	if defaultJitter(0) != 0 {
		t.Error("no jitter for no pause")
	}
}

// testClock is a clock that sleeps and runs by hand.
type testClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
func (c *testClock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.slept = append(c.slept, d)
	return nil
}

func testRetrier(t *testing.T, tool, version string, props map[string]string) (*retrier, *testClock) {
	t.Helper()
	c := &testClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	p := retryPolicyFor(tool, version, func(string) (string, bool) { return "", false }, props, "", true, "")
	return &retrier{policy: p, sleep: c.Sleep, now: c.Now, jitter: func(time.Duration) time.Duration { return 0 }}, c
}

// A backoff that saturates (no maximum, a huge multiplier) is compared with
// what is left of jvmup's bounds, so no sum overflows into a wait of
// centuries (#44).
func TestRetrySaturatedBackoff(t *testing.T) {
	r, c := testRetrier(t, "scala-cli", "1.19.0", map[string]string{
		"coursier.exception-retry-backoff-max-delay":  "Inf",
		"coursier.exception-retry-backoff-multiplier": "1e20",
	})
	u, _ := url.Parse("https://repo.example/m2/x")
	refused := func() (*http.Response, string, error) {
		return nil, "", &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	}
	_, _, err := r.do(t.Context(), u, refused)
	var total time.Duration
	for _, d := range c.slept {
		if d < 0 || d > maxRetryWait {
			t.Fatalf("waited %v", c.slept)
		}
		total += d
	}
	if err == nil || !strings.Contains(err.Error(), "jvmup stops retrying") || total > maxRetryWait {
		t.Errorf("%v after waiting %v", err, c.slept)
	}
	if got := clampDuration(1e300); got != time.Duration(math.MaxInt64) {
		t.Errorf("clamp %v", got)
	}
	if got := clampDuration(-5); got != 0 {
		t.Errorf("clamp %v", got)
	}
}

// No attempt starts after maxRetryTime, also when reading the answer or an
// immediate resend takes the time (#44).
func TestRetryNoAttemptAfterDeadline(t *testing.T) {
	u, _ := url.Parse("https://repo.example/m2/x")
	t.Run("slow answer", func(t *testing.T) {
		r, c := testRetrier(t, "scala-cli", "1.19.0", nil)
		sent := 0
		// A 503 at 22 s whose body takes 7 s to read: the 2 s wait would
		// end past 30 s.
		slow := func() (*http.Response, string, error) {
			sent++
			if sent == 1 {
				c.advance(21 * time.Second)
				return &http.Response{StatusCode: 503, Header: http.Header{}, Body: http.NoBody}, "", nil
			}
			return &http.Response{StatusCode: 503, Header: http.Header{}, Body: &clockBody{c: c, d: 7 * time.Second}}, "", nil
		}
		resp, hint, err := r.do(t.Context(), u, slow)
		if err != nil || resp == nil || resp.StatusCode != 503 || sent != 2 || !strings.Contains(hint, "jvmup stops retrying") {
			t.Errorf("%v %q %v after %d requests, slept %v", resp, hint, err, sent, c.slept)
		}
	})
	// A 429 at 26 s that asks for 4 s: the wait ends at 30 s, when jvmup
	// starts no further attempt, though no failure was counted.
	t.Run("after a 429", func(t *testing.T) {
		r, c := testRetrier(t, "mill", "1.4.1", nil)
		sent := 0
		throttled := func() (*http.Response, string, error) {
			sent++
			c.advance(26 * time.Second)
			return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"4"}}, Body: http.NoBody}, "", nil
		}
		resp, hint, err := r.do(t.Context(), u, throttled)
		if err != nil || resp == nil || resp.StatusCode != 429 || sent != 1 || !strings.Contains(hint, "after 1 attempts; jvmup starts none after 30s") {
			t.Errorf("%v %q %v after %d requests, slept %v", resp, hint, err, sent, c.slept)
		}
	})
	t.Run("resend", func(t *testing.T) {
		r, c := testRetrier(t, "scala-cli", "1.19.0", nil)
		sent := 0
		reset := func() (*http.Response, string, error) {
			sent++
			c.advance(31 * time.Second)
			return nil, "", &net.OpError{Op: "read", Err: errors.New("connection reset by peer")}
		}
		if _, _, err := r.do(t.Context(), u, reset); err == nil || sent != 1 {
			t.Errorf("%v after %d requests", err, sent)
		}
	})
}

// clockBody is a 503 body whose reading takes d.
type clockBody struct {
	c    *testClock
	d    time.Duration
	done bool
}

func (b *clockBody) Read(p []byte) (int, error) {
	if !b.done {
		b.done = true
		b.c.advance(b.d)
	}
	return 0, io.EOF
}
func (b *clockBody) Close() error { return nil }

// No request goes to a host while its pause runs, also once another answer
// cleared the Retry-After it was too long for, or a request to it used up
// its retries: it fails without being sent when jvmup would wait longer
// than it does, as coursier's HostThrottle and Retry (2.1.27) fail it when
// past their budget (#44).
func TestRetryNoRequestDuringPause(t *testing.T) {
	u, _ := url.Parse("https://repo.example/m2/x")
	for _, tc := range []struct {
		name   string
		gaveUp bool
		left   time.Duration
		sent   int
		err    string
	}{
		{"pause longer than jvmup waits", false, 60 * time.Second, 0, "not sent: the repository is rate limited for 1m0s more; jvmup waits at most 15s"},
		{"host that used up its retries", true, 3 * time.Second, 0, "used up its retries"},
		{"short pause is waited for", false, 3 * time.Second, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, c := testRetrier(t, "mill", "1.4.1", nil)
			h := r.host(r.policy, u, "")
			h.notBefore, h.gaveUp = c.Now().Add(tc.left), tc.gaveUp
			sent := 0
			ok := func() (*http.Response, string, error) {
				sent++
				if c.Now().Before(h.notBefore) {
					t.Errorf("sent during the pause")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody}, "", nil
			}
			_, _, err := r.do(t.Context(), u, ok)
			if sent != tc.sent || (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%v after %d requests", err, sent)
			}
		})
	}
}

// The pause a 429 asks for holds the host off from the answer's headers
// on, while its body is still read, as coursier's Downloader registers it
// on the response code (v2.1.27) (#44).
func TestRetryPauseBeforeBody(t *testing.T) {
	u, _ := url.Parse("https://repo.example/m2/x")
	r, c := testRetrier(t, "mill", "1.4.1", nil)
	h := r.host(r.policy, u, "")
	var held []bool
	sent := 0
	send := func() (*http.Response, string, error) {
		sent++
		if sent > 1 {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody}, "", nil
		}
		body := &hookBody{read: func() {
			r.mu.Lock()
			held = append(held, h.notBefore.After(c.Now()))
			r.mu.Unlock()
		}}
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"2"}}, Body: body}, "", nil
	}
	if resp, _, err := r.do(t.Context(), u, send); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	if len(held) == 0 || !held[0] {
		t.Errorf("host held off while the body was read: %v", held)
	}
}

// hookBody runs read on its first Read.
type hookBody struct {
	read func()
	done bool
}

func (b *hookBody) Read(p []byte) (int, error) {
	if !b.done {
		b.done = true
		b.read()
	}
	return 0, io.EOF
}
func (b *hookBody) Close() error { return nil }

// A Pants build's [coursier].version decides the retries and the
// https-only default, not its Pants version alone: Pants 2.31 runs
// coursier 2.1.24 by default, and v2.1.27 when the build selects it (#44).
func TestPantsCoursierVersionPolicy(t *testing.T) {
	none := func(string) (string, bool) { return "", false }
	for _, tc := range []struct {
		coursier  string
		throttled bool
		https     bool
		releases  bool
	}{
		// Not known (a model written before it was recorded): Pants 2.31's
		// default, 2.1.24, as for the retries and the hops (#120).
		{"", false, false, true},
		{"2.1.24", false, false, true},
		{"2.1.27", true, true, false},
		{"2.1.6", false, false, true},
	} {
		opts := Options{Tool: "pants", ToolVersion: "2.31.0", CoursierVersion: tc.coursier}
		p := retryPolicyFor("pants", "2.31.0", none, nil, "", true, pinnedCoursier(opts))
		if got := p.kind(429) == throttled; got != tc.throttled {
			t.Errorf("%q: 429 throttled %v", tc.coursier, got)
		}
		if got := coursierHTTPSOnly("pants", "2.31.0", pinnedCoursier(opts)); got != tc.https {
			t.Errorf("%q: https-only %v", tc.coursier, got)
		}
		if v, _ := toolCoursier("pants", "2.31.0", "", true, pinnedCoursier(opts)); coursierBefore(v, "2.1.26") != tc.releases {
			t.Errorf("%q: releases on 408 %v", tc.coursier, !tc.releases)
		}
	}
	if _, name, _ := coursierFor("pants", "2.31.0", "", true, "2.1.27"); name != "Pants 2.31.0 with coursier 2.1.27" {
		t.Errorf("name %q", name)
	}
	// Without the coursier version, and with or without the Pants one,
	// the https-only default, the retries and the credentials' version
	// all take Pants' default coursier, which is older than 2.1.27 at every
	// Pants release (#120).
	for _, pants := range []string{"", "2.5.0", "2.17.0", "2.30.0", "2.31.0", "2.34.0"} {
		v, ok := toolCoursier("pants", pants, "", true, "")
		cs, _, _ := coursierFor("pants", pants, "", true, "")
		if !ok || !coursierBefore(v, "2.1.27") || coursierHTTPSOnly("pants", pants, "") ||
			coursierBefore(v, "2.1.13") != (cs == csSSL) {
			t.Errorf("Pants %q without a coursier version: coursier %q, retry class %v, https-only %v", pants, v, cs, coursierHTTPSOnly("pants", pants, ""))
		}
	}
}

// A 429 holds the host off also when an earlier request to it gave up: the
// lookup is not retried, but its Retry-After still holds every later
// request back, as coursier registers it on the response code (#44).
func TestRetryPauseAfterGaveUp(t *testing.T) {
	u, _ := url.Parse("https://repo.example/m2/x")
	r, c := testRetrier(t, "mill", "1.4.1", nil)
	h := r.host(r.policy, u, "")
	h.gaveUp = true
	send := func() (*http.Response, string, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"5"}}, Body: http.NoBody}, "", nil
	}
	resp, hint, err := r.do(t.Context(), u, send)
	if err != nil || resp.StatusCode != 429 || !strings.Contains(hint, "not retried") {
		t.Fatalf("%v %q %v", resp, hint, err)
	}
	if want := c.Now().Add(5 * time.Second); h.notBefore.Before(want) {
		t.Errorf("host held off until %v, want %v", h.notBefore, want)
	}
}

// A 429 whose body takes longer to read than its Retry-After: the pause is
// over, and the request goes again at once rather than failing on a
// negative wait (#44).
func TestRetryPauseOverWhileBodyRead(t *testing.T) {
	u, _ := url.Parse("https://repo.example/m2/x")
	r, c := testRetrier(t, "mill", "1.4.1", nil)
	sent := 0
	send := func() (*http.Response, string, error) {
		sent++
		if sent > 1 {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody}, "", nil
		}
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"2"}}, Body: &hookBody{read: func() { c.advance(3 * time.Second) }}}, "", nil
	}
	if resp, hint, err := r.do(t.Context(), u, send); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %q %v", resp, hint, err)
	}
}

// A repository that answers 200 and then stalls in the body: coursier's
// read timeout is retried within its policy (Downloader.scala v2.1.27
// L1117-1125), so the metadata of the next attempt is read, not the half
// of the first reported as invalid XML; a directory listing too (#44).
func TestRetriesBodyStall(t *testing.T) {
	unsetEnv(t, "CI")
	clearProxyEnv(t)
	for _, tc := range []struct {
		name, path string
		requests   int
		ok         bool
	}{
		{"metadata, scala-cli 1.19.0", "/org/example/lib/maven-metadata.xml", 2, true},
		{"directory listing, scala-cli 1.19.0", "/org/example/lib/", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var n atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					http.NotFound(w, r)
					return
				}
				body := fixture
				if strings.HasSuffix(tc.path, "/") {
					body = `<a href="../">../</a><a href="1.0.0/">1.0.0/</a>`
				}
				if n.Add(1) == 1 {
					w.Header().Set("Content-Length", fmt.Sprint(len(body)))
					w.WriteHeader(http.StatusOK)
					w.Write([]byte(body[:10]))
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-time.After(5 * time.Second):
					}
					return
				}
				fmt.Fprint(w, body)
			}))
			t.Cleanup(s.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scala-cli", ToolVersion: "1.19.0", Timeout: 300 * time.Millisecond})
			_, err := c.Versions(t.Context(), repo(s.URL), "org.example", "lib")
			if (err == nil) != tc.ok || int(n.Load()) != tc.requests {
				t.Errorf("%d requests, error %v", n.Load(), err)
			}
		})
	}
}

// The JDK's HttpClient connects once more on each connection it opens
// after a refused connection, and sends the request once more on a new
// connection after a refused, closed or reset one: a refused connection
// is tried 4 times, 1 with jdk.httpclient.disableRetryConnect (observed
// with JDK 21 and 25 through the HttpClient's debug log) (#139).
func TestJDKResends(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	reset := io.EOF
	if classifyFailure(refused) != connectFail || classifyFailure(reset) != resetFail {
		t.Fatal("the failures are not what the test needs")
	}
	for _, tc := range []struct {
		name     string
		props    map[string]string
		failures []error // the answers to each send; nil after them
		sends    int
		ok       bool
	}{
		{"refused", nil, []error{refused, refused, refused, refused, refused}, 4, false},
		{"refused, then connected", nil, []error{refused, refused, refused}, 4, true},
		{"refused, retry turned off", map[string]string{jdkDisableRetryConnect: "true"}, []error{refused, refused}, 1, false},
		{"reset", nil, []error{reset, reset, reset}, 2, false},
		{"reset, then refused", nil, []error{reset, refused, refused, refused}, 3, false},
		{"refused, reset, then refused", nil, []error{refused, reset, refused, refused, refused}, 4, false},
		{"reset, retry turned off", map[string]string{jdkDisableRetryConnect: ""}, []error{reset, reset}, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &retryPolicy{attempts: 1, tool: "the JDK"}
			p.kind = func(int) retryKind { return final }
			jdkResends(p, tc.props)
			c := &testClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
			r := &retrier{policy: p, sleep: c.Sleep, now: c.Now, jitter: func(time.Duration) time.Duration { return 0 }}
			sends := 0
			_, err := r.sendHop(t.Context(), p, &budget{start: c.Now(), now: c.Now}, func() (*http.Response, int, error) {
				sends++
				if sends <= len(tc.failures) {
					return nil, 1, tc.failures[sends-1]
				}
				return &http.Response{StatusCode: 200}, 1, nil
			})
			if sends != tc.sends || (err == nil) != tc.ok {
				t.Errorf("%d sends, %v; want %d sends, ok %v", sends, err, tc.sends, tc.ok)
			}
		})
	}
}

// After a host used up its retries, the next request there is sent once:
// neither sent again at once nor connected again (#139).
func TestSentOnce(t *testing.T) {
	p := &retryPolicy{attempts: 1}
	jdkResends(p, nil)
	one := p.sentOnce()
	if one.immediate != 0 || one.connectAgain || p.immediate != 1 || !p.connectAgain {
		t.Errorf("sent once %+v, policy %+v", one, p)
	}
	if plain := (&retryPolicy{attempts: 1}); plain.sentOnce() != plain {
		t.Error("a policy without re-sends is copied")
	}
}
