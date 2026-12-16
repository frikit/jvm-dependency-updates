package metadata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRetryClock makes retries wait on a clock that only their sleeps
// move, and returns the pauses taken.
func fakeRetryClock(t *testing.T) func() []time.Duration {
	t.Helper()
	var mu sync.Mutex
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var slept []time.Duration
	oldSleep, oldNow := retrySleep, retryNow
	t.Cleanup(func() { retrySleep, retryNow = oldSleep, oldNow })
	retrySleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
		slept = append(slept, d)
		return nil
	}
	retryNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Duration(nil), slept...)
	}
}

func TestRetryPolicyFor(t *testing.T) {
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	kinds := func(p *retryPolicy) string {
		if p == nil {
			return "none"
		}
		var out []string
		for _, s := range []int{408, 429, 500, 501, 503, 522, 404, 401} {
			if k := p.kind(s); k != final {
				out = append(out, fmt.Sprintf("%d:%d", s, k))
			}
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct{ tool, version, want string }{
		{"mill", "1.0.6", "none"},
		{"mill", "1.0.0-native", "none"},
		{"mill", "1.1.0", "500:1 501:1 503:1 522:1"},
		{"mill", "1.1.6", "500:1 501:1 503:1 522:1"},
		{"mill", "1.1.7", "429:1 500:1 501:1 503:1 522:1"},
		{"mill", "1.1.10-jvm", "429:1 500:1 501:1 503:1 522:1"},
		{"mill", "1.3.0", "408:1 429:2 500:1 503:1 522:1"},
		{"mill", "1.4.1", "408:1 429:2 500:1 503:1 522:1"},
		{"mill", "", "408:1 429:2 500:1 503:1 522:1"},
		{"sbt", "1.10.0", "none"},
		{"scala-cli", "", "none"},
	} {
		if got := kinds(retryPolicyFor(tc.tool, tc.version, getenv)); got != tc.want {
			t.Errorf("%s %s: %s, want %s", tc.tool, tc.version, got, tc.want)
		}
	}
	p := retryPolicyFor("mill", "1.4.1", getenv)
	if p.delay != time.Second || p.attempts != 5 || p.maxRetryAfter != 5*time.Second || p.maxThrottle != time.Minute || p.endless {
		t.Errorf("Mill 1.4.1: %+v", p)
	}
	if p := retryPolicyFor("mill", "1.1.10", getenv); p.delay != 10*time.Millisecond || !p.retryAfter {
		t.Errorf("Mill 1.1.10: %+v", p)
	}
	if p := retryPolicyFor("mill", "1.1.0", getenv); p.delay != 10*time.Millisecond || p.retryAfter || !p.endless {
		t.Errorf("Mill 1.1.0: %+v", p)
	}
	env["CI"] = "true"
	if p := retryPolicyFor("mill", "1.4.1", getenv); p.maxRetryAfter != time.Minute || p.maxThrottle != 5*time.Minute {
		t.Errorf("CI: %+v", p)
	}
	env["COURSIER_MAX_HTTP_RETRY_AFTER"], env["COURSIER_MAX_THROTTLE_WAIT"] = "10s", "2m"
	if p := retryPolicyFor("mill", "1.4.1", getenv); p.maxRetryAfter != 10*time.Second || p.maxThrottle != 2*time.Minute {
		t.Errorf("variables: %+v", p)
	}
	env["COURSIER_MAX_HTTP_RETRY_AFTER"] = "10 seconds"
	if p := retryPolicyFor("mill", "1.4.1", getenv); p.maxRetryAfter != time.Minute {
		t.Errorf("a duration Go does not read: %+v", p)
	}
}

// retryServer answers each request to a path with the next status of
// answers (the last one repeating), a Retry-After of retryAfter[i] when
// set, and the metadata on a 200. It counts the requests per path.
func retryServer(t *testing.T, answers []int, retryAfter map[int]string) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		i := seen[r.URL.Path]
		seen[r.URL.Path]++
		mu.Unlock()
		status := answers[min(i, len(answers)-1)]
		if ra, ok := retryAfter[i]; ok {
			w.Header().Set("Retry-After", ra)
		}
		w.WriteHeader(status)
		if status == 200 {
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(s.Close)
	return s, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return seen[path]
	}
}

// A repository that answers 429 once and then 200: Mill 1.3.0 and later
// wait about a second and succeed, Mill 1.1.7 to 1.1.10 wait 10 ms, Mill
// 1.0.x fails (checked with Mill 1.0.6, 1.1.0, 1.1.10, 1.3.1 and 1.4.1
// against a server that logs each request).
func TestRetries(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("COURSIER_MAX_HTTP_RETRY_AFTER", "")
	t.Setenv("COURSIER_MAX_THROTTLE_WAIT", "")
	const path = "/org/example/lib/maven-metadata.xml"
	s1, s2, s4, s8 := time.Second, 2*time.Second, 4*time.Second, 8*time.Second
	ms := time.Millisecond
	for _, tc := range []struct {
		name       string
		version    string
		answers    []int
		retryAfter map[int]string
		requests   int
		slept      []time.Duration
		err        string
	}{
		{"429 once, Mill 1.4.1", "1.4.1", []int{429, 200}, nil, 2, []time.Duration{s1}, ""},
		{"429 once, Mill 1.3.0", "1.3.0", []int{429, 200}, nil, 2, []time.Duration{s1}, ""},
		{"429 once, Mill of no known version", "", []int{429, 200}, nil, 2, []time.Duration{s1}, ""},
		{"429 once, Mill 1.1.10", "1.1.10", []int{429, 200}, nil, 2, []time.Duration{10 * ms}, ""},
		{"429 once, Mill 1.1.0", "1.1.0", []int{429, 200}, nil, 1, nil, "metadata request returned HTTP 429"},
		{"429 once, Mill 1.0.6", "1.0.6", []int{429, 200}, nil, 1, nil, "metadata request returned HTTP 429"},
		{"408 once, Mill 1.4.1", "1.4.1", []int{408, 200}, nil, 2, []time.Duration{s1}, ""},
		{"408 once, Mill 1.1.10", "1.1.10", []int{408, 200}, nil, 1, nil, "HTTP 408"},
		{"503, Mill 1.4.1", "1.4.1", []int{503}, nil, 5, []time.Duration{s1, s2, s4, s8},
			"metadata request returned HTTP 503 (after 5 attempts, as Mill 1.4.1 makes)"},
		{"501, Mill 1.4.1", "1.4.1", []int{501}, nil, 1, nil, "HTTP 501"},
		{"503 with Retry-After, Mill 1.4.1", "1.4.1", []int{503, 503, 200}, map[int]string{0: "3", 1: "60"}, 3, []time.Duration{3 * s1, 5 * s1}, ""},
		{"503, Mill 1.1.10", "1.1.10", []int{503}, nil, 5, []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms}, "(after 5 attempts, as Mill 1.1.10 makes)"},
		{"501, Mill 1.1.10", "1.1.10", []int{501, 200}, nil, 2, []time.Duration{10 * ms}, ""},
		{"503, Mill 1.1.0", "1.1.0", []int{503}, map[int]string{0: "3"}, 5, []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms},
			"HTTP 503 (after 5 attempts; Mill 1.1.0 keeps trying)"},
		{"429 Retry-After 3, Mill 1.4.1", "1.4.1", []int{429, 200}, map[int]string{0: "3"}, 2, []time.Duration{3 * s1}, ""},
		{"429 Retry-After 3, Mill 1.1.10", "1.1.10", []int{429, 200}, map[int]string{0: "3"}, 2, []time.Duration{3 * s1}, ""},
		{"429 Retry-After 60, Mill 1.1.10", "1.1.10", []int{429, 200}, map[int]string{0: "60"}, 2, []time.Duration{5 * s1}, ""},
		{"429 Retry-After 10, Mill 1.4.1", "1.4.1", []int{429, 200}, map[int]string{0: "10"}, 1, nil,
			"HTTP 429 (the repository asked to wait 10s, longer than the 5s Mill 1.4.1 waits)"},
		// Each 429 that starts a pause doubles coursier's own.
		{"429, Mill 1.4.1", "1.4.1", []int{429}, nil, 5, []time.Duration{s1, s2, s4, s8},
			"HTTP 429 (jvmup stops retrying after 15s; Mill 1.4.1 would wait longer)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slept := fakeRetryClock(t)
			s, count := retryServer(t, tc.answers, tc.retryAfter)
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: "mill", ToolVersion: tc.version})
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

// Once a host used up a request's retries, the next request to it is sent
// once, until the host answers again.
func TestRetriesGiveUpOnAHost(t *testing.T) {
	t.Setenv("CI", "")
	slept := fakeRetryClock(t)
	var mu sync.Mutex
	status := 503
	var requests int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		w.WriteHeader(status)
		if status == 200 {
			fmt.Fprint(w, fixture)
		}
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1"})
	if _, err := c.Versions(t.Context(), repo(s.URL), "g", "a"); err == nil || requests != 5 {
		t.Fatalf("first: %v after %d requests", err, requests)
	}
	_, err := c.Versions(t.Context(), repo(s.URL), "g", "b")
	if err == nil || !strings.Contains(err.Error(), "HTTP 503 (not retried: an earlier request to this host was, without success)") || requests != 6 {
		t.Errorf("second: %v after %d requests", err, requests)
	}
	mu.Lock()
	status = 200
	mu.Unlock()
	if _, err := c.Versions(t.Context(), repo(s.URL), "g", "c"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	status = 503
	mu.Unlock()
	if _, err := c.Versions(t.Context(), repo(s.URL), "g", "d"); err == nil || requests != 12 {
		t.Errorf("after an answer, retried again: %v after %d requests", err, requests)
	}
	if n := len(slept()); n != 8 {
		t.Errorf("%d pauses, want 8", n)
	}
}

// A request to a host that holds coursier off waits for the pause first;
// a pause too long to wait for gets the request at once.
func TestRetryHoldOff(t *testing.T) {
	slept := fakeRetryClock(t)
	r := &retrier{policy: retryPolicyFor("mill", "1.4.1", func(string) string { return "" }), sleep: retrySleep, now: retryNow}
	u, _ := url.Parse("https://repo.example/m2/x")
	h := r.host(u)
	h.notBefore = retryNow().Add(3 * time.Second)
	ok := func() (*http.Response, string, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}, "", nil
	}
	if resp, _, err := r.do(t.Context(), u, ok); err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
	if got := slept(); !reflect.DeepEqual(got, []time.Duration{3 * time.Second}) {
		t.Errorf("waited %v", got)
	}
	h.notBefore, h.tooLong = retryNow().Add(30*time.Second), true
	if _, _, err := r.do(t.Context(), u, ok); err != nil || len(slept()) != 1 {
		t.Errorf("too long: %v, waited %v", err, slept())
	}
	// A later 429 joins the pause, extending it to its own Retry-After.
	h.notBefore, h.tooLong = retryNow().Add(time.Second), false
	n := 0
	limited := func() (*http.Response, string, error) {
		n++
		if n == 1 {
			// Another request started the pause meanwhile.
			h.notBefore = retryNow().Add(2 * time.Second)
			return &http.Response{StatusCode: 429, Body: http.NoBody, Header: http.Header{"Retry-After": {"4"}}}, "", nil
		}
		return ok()
	}
	if _, _, err := r.do(t.Context(), u, limited); err != nil || n != 2 {
		t.Fatal(err, n)
	}
	if got := slept()[1:]; !reflect.DeepEqual(got, []time.Duration{time.Second, 4 * time.Second}) {
		t.Errorf("joined pause: waited %v", got)
	}
	var nilRetrier *retrier
	if resp, _, _ := nilRetrier.do(t.Context(), u, ok); resp.StatusCode != 200 {
		t.Error("no retrier")
	}
}

// Waiting ends with the lookup's context.
func TestRetryCanceled(t *testing.T) {
	s, _ := retryServer(t, []int{503}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	old := retrySleep
	t.Cleanup(func() { retrySleep = old })
	retrySleep = func(ctx context.Context, d time.Duration) error {
		cancel()
		return sleepCtx(ctx, d)
	}
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1"})
	_, err := c.Versions(ctx, repo(s.URL), "g", "a")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if err := sleepCtx(t.Context(), time.Millisecond); err != nil {
		t.Error(err)
	}
}

func TestRetryAfterHeader(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", 0, false},
		{"7", 7 * time.Second, true},
		{" 0 ", 0, true},
		{"-1", 0, false},
		{now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second, true},
		{now.Add(-time.Minute).Format(http.TimeFormat), 0, false},
		{"soon", 0, false},
	} {
		resp := &http.Response{Header: http.Header{}}
		if tc.value != "" {
			resp.Header.Set("Retry-After", tc.value)
		}
		if got, ok := retryAfter(resp, now); got != tc.want || ok != tc.ok {
			t.Errorf("%q: %v %v", tc.value, got, ok)
		}
	}
}
