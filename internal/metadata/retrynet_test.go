package metadata

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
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
		{"reset once, Gradle: asked once", "gradle", "9.9.4", "reset", 1, 1, nil, "metadata request failed"},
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
		{"sbt", "1.11.7", 0, "connection refused"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			slept := fakeRetryClock(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), repo("http://"+addr), "org.example", "lib")
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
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
	r := &retrier{policy: retryPolicyFor("scala-cli", "1.19.0", func(string) (string, bool) { return "", false }, nil, "", true), sleep: retrySleep, now: retryNow, jitter: retryJitter}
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
	r := &retrier{policy: retryPolicyFor("mill", "1.4.1", func(string) (string, bool) { return "", false }, nil, "", true), now: retryNow, jitter: retryJitter}
	u, _ := url.Parse("https://repo.example/m2/x")
	h := r.host(u)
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
