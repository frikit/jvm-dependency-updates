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
	oldSleep, oldNow, oldJitter := retrySleep, retryNow, retryJitter
	t.Cleanup(func() { retrySleep, retryNow, retryJitter = oldSleep, oldNow, oldJitter })
	retryJitter = func(time.Duration) time.Duration { return 0 }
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
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	policy := func(tool, version string) *retryPolicy {
		return retryPolicyFor(tool, version, lookup, nil, "", true, "")
	}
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
		{"mill", "1.0.6", ""},
		{"mill", "1.0.0-native", ""},
		{"mill", "1.1.0", "500:1 501:1 503:1 522:1"},
		{"mill", "1.1.6", "500:1 501:1 503:1 522:1"},
		{"mill", "1.1.7", "429:1 500:1 501:1 503:1 522:1"},
		{"mill", "1.1.10-jvm", "429:1 500:1 501:1 503:1 522:1"},
		{"mill", "1.3.0", "408:1 429:2 500:1 503:1 522:1"},
		{"mill", "1.4.1", "408:1 429:2 500:1 503:1 522:1"},
		{"mill", "", "408:1 429:2 500:1 503:1 522:1"},
		{"sbt", "1.10.0", ""},
		{"sbt", "1.11.7", ""},
		// sbt 1.13.2's coursier retries as 2.1.26 does (observed: a 503
		// after a second) (#104).
		{"sbt", "1.13.1", ""},
		{"sbt", "1.13.2", "408:1 429:2 500:1 503:1 522:1"},
		{"sbt", "2.0.0-M5", ""},
		{"sbt", "2.0.0", "500:1 501:1 503:1 522:1"},
		{"sbt", "2.0.9", "429:1 500:1 501:1 503:1 522:1"},
		{"sbt", "2.1.3", "408:1 429:2 500:1 503:1 522:1"},
		{"scala-cli", "", "408:1 429:2 500:1 503:1 522:1"},
		{"scala-cli", "1.18.0", "408:1 429:2 500:1 503:1 522:1"},
		{"scala-cli", "1.17.1", "429:1 500:1 501:1 503:1 522:1"},
		{"scala-cli", "1.14.0", "500:1 501:1 503:1 522:1"},
		{"scala-cli", "1.12.5", "500:1 501:1 503:1 522:1"},
		{"scala-cli", "1.10.1", ""},
		{"scala-cli", "1.4.3", ""},
		{"bleep", "", "408:1 429:2 500:1 503:1 522:1"},
		{"pants", "", ""},
		{"bazel", "", ""},
		{"gradle", "9.9.4", "none"},
		{"maven", "3.10.3", "none"},
	} {
		if got := kinds(policy(tc.tool, tc.version)); got != tc.want {
			t.Errorf("%s %s: %s, want %s", tc.tool, tc.version, got, tc.want)
		}
	}
	p := policy("mill", "1.4.1")
	if p.delay != time.Second || p.attempts != 5 || p.maxRetryAfter != 5*time.Second || p.maxThrottle != time.Minute || p.endless {
		t.Errorf("Mill 1.4.1: %+v", p)
	}
	if p := policy("mill", "1.1.10"); p.delay != 10*time.Millisecond || !p.retryAfter {
		t.Errorf("Mill 1.1.10: %+v", p)
	}
	if p := policy("mill", "1.1.0"); p.delay != 10*time.Millisecond || p.retryAfter || !p.endless {
		t.Errorf("Mill 1.1.0: %+v", p)
	}
	env["CI"] = "true"
	if p := policy("mill", "1.4.1"); p.maxRetryAfter != time.Minute || p.maxThrottle != 5*time.Minute {
		t.Errorf("CI: %+v", p)
	}
	env["COURSIER_MAX_HTTP_RETRY_AFTER"], env["COURSIER_MAX_THROTTLE_WAIT"] = "10s", "2min"
	if p := policy("mill", "1.4.1"); p.maxRetryAfter != 10*time.Second || p.maxThrottle != 2*time.Minute {
		t.Errorf("variables: %+v", p)
	}
	// Scala's Duration syntax (#44).
	env["COURSIER_MAX_HTTP_RETRY_AFTER"] = "10 seconds"
	if p := policy("mill", "1.4.1"); p.maxRetryAfter != 10*time.Second {
		t.Errorf("10 seconds: %+v", p)
	}
	env["COURSIER_MAX_HTTP_RETRY_AFTER"] = "10"
	if p := policy("mill", "1.4.1"); p.maxRetryAfter != time.Minute {
		t.Errorf("a number without a unit is skipped: %+v", p)
	}
	// CI set to anything, even empty, counts.
	env = map[string]string{"CI": ""}
	if p := policy("mill", "1.4.1"); p.maxRetryAfter != time.Minute {
		t.Errorf("CI empty: %+v", p)
	}
}

// coursier reads its retry settings from the environment, then its JVM's
// system properties (CacheDefaults, CacheEnv; coursier 2.1.27 sources)
// (#44).
func TestRetryPolicyProperties(t *testing.T) {
	env := map[string]string{}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	props := map[string]string{
		"coursier.max-http-retry-after":                  "20s",
		"coursier.max-throttle-wait":                     "Inf",
		"coursier.exception-retry":                       "3",
		"coursier.exception-retry-backoff-initial-delay": "100ms",
		"coursier.exception-retry-backoff-multiplier":    "3",
		"coursier.exception-retry-backoff-max-delay":     "1 second",
		"coursier.http-retry-backoff-initial-delay":      "2s",
		"coursier.http-retry-backoff-max-delay":          "PlusInf",
		"coursier.retry-throttle-initial-delay":          "500 millis",
		"coursier.retry-throttle-max-delay":              "1min",
	}
	p := retryPolicyFor("mill", "1.4.1", lookup, props, "", true, "")
	type tuning struct {
		attempts                                               int
		delay, maxDelay, errDelay, errMaxDelay                 time.Duration
		multiplier                                             float64
		maxRetryAfter, maxThrottle, throttleDelay, throttleMax time.Duration
	}
	want := tuning{attempts: 3, delay: 2 * time.Second, maxDelay: 0, errDelay: 100 * time.Millisecond, errMaxDelay: time.Second, multiplier: 3,
		maxRetryAfter: 20 * time.Second, maxThrottle: time.Minute, throttleDelay: 500 * time.Millisecond, throttleMax: time.Minute}
	got := tuning{attempts: p.attempts, delay: p.delay, maxDelay: p.maxDelay, errDelay: p.errDelay, errMaxDelay: p.errMaxDelay, multiplier: p.multiplier,
		maxRetryAfter: p.maxRetryAfter, maxThrottle: p.maxThrottle, throttleDelay: p.throttleDelay, throttleMax: p.throttleMax}
	if got != want {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// The variable wins over the property.
	env["COURSIER_MAX_HTTP_RETRY_AFTER"] = "7s"
	if p := retryPolicyFor("mill", "1.4.1", lookup, props, "", true, ""); p.maxRetryAfter != 7*time.Second {
		t.Errorf("variable: %v", p.maxRetryAfter)
	}
	// sbt's shaded coursier reads them under lmcoursier.internal.shaded.
	if p := retryPolicyFor("sbt", "2.1.3", lookup, props, "", true, ""); p.attempts != 5 || p.delay != time.Second {
		t.Errorf("sbt 2.1.3 with coursier's names: %+v", p)
	}
	shaded := map[string]string{"lmcoursier.internal.shaded.coursier.http-retry-backoff-initial-delay": "3s", "coursier.exception-retry": "2"}
	if p := retryPolicyFor("sbt", "2.1.3", lookup, shaded, "", true, ""); p.attempts != 5 || p.delay != 3*time.Second {
		t.Errorf("sbt 2.1.3 with the shaded names: %+v", p)
	}
	// Coursier before 2.1.25-M25 has no such settings.
	if p := retryPolicyFor("sbt", "1.11.7", lookup, props, "", true, ""); p.attempts != 1 || p.errKind != nil {
		t.Errorf("sbt 1.11.7: %+v", p)
	}
	for _, tc := range []struct {
		in   string
		want time.Duration
		ok   bool
		inf  bool
	}{
		{"30s", 30 * time.Second, true, false}, {"1.5 minutes", 90 * time.Second, true, false}, {"000", 0, true, false},
		{"2 h", 2 * time.Hour, true, false}, {"250ms", 250 * time.Millisecond, true, false}, {"Inf", 0, true, true},
		{"-Inf", 0, true, true}, {"30", 0, false, false}, {"-1s", 0, false, false}, {"soon", 0, false, false}, {"", 0, false, false},
	} {
		d, ok, inf := scalaDuration(tc.in)
		if d != tc.want || ok != tc.ok || inf != tc.inf {
			t.Errorf("%q: %v %v %v", tc.in, d, ok, inf)
		}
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
	unsetEnv(t, "CI")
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
	unsetEnv(t, "CI")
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
	r := &retrier{policy: retryPolicyFor("mill", "1.4.1", func(string) (string, bool) { return "", false }, nil, "", true, ""), sleep: retrySleep, now: retryNow, jitter: retryJitter}
	u, _ := url.Parse("https://repo.example/m2/x")
	h := r.host(r.policy, u, "")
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
	// coursier fails a request to a host that asked for too long a pause
	// without sending it, until the pause is over (#44).
	h.notBefore, h.tooLong, h.asked = retryNow().Add(30*time.Second), true, 30*time.Second
	sent := 0
	counted := func() (*http.Response, string, error) { sent++; return ok() }
	if _, _, err := r.do(t.Context(), u, counted); err == nil || sent != 0 || len(slept()) != 1 ||
		!strings.Contains(err.Error(), "not sent: the repository asked to wait 30s, longer than the 5s Mill 1.4.1 waits") {
		t.Errorf("too long: %v, sent %d, waited %v", err, sent, slept())
	}
	h.notBefore = retryNow()
	if _, _, err := r.do(t.Context(), u, counted); err != nil || sent != 1 {
		t.Errorf("after the pause: %v, sent %d", err, sent)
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
