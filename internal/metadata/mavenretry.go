package metadata

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// Maven's transports repeat a request in two nested loops of Apache
// HttpClient 4.5: an HTTP status of the retry strategy is asked again after
// a wait (ServiceUnavailableRetryExec), and inside each of those attempts a
// request that got no answer is sent again at once (RetryExec, the retry
// handler). What each Maven version does (from the sources of
// maven-resolver 1.9.4 to 1.9.27 and 2.0.13 to 2.0.27, Wagon 3.5.3 and
// HttpClient 4.5.14; checked against a logging server with Maven 3.8.8,
// 3.9.4, 3.9.9, 3.9.16, 3.10.0, 3.10.1, 3.10.2 and 3.10.3):
//
//   - Every transport sends a GET that got no answer (a connection closed
//     or reset before the answer's headers, also before the TLS handshake)
//     3 more times at once; not after a refused connection, an unknown
//     host, a TLS failure or a timeout, and not once the body is being
//     read. The native transport reads the count from
//     aether.connector.http.retryHandler.count (Maven 3.9.1 to 3.9.x) or
//     aether.transport.http.retryHandler.count (3.10, 4), for the
//     repository (with the suffix .<id>) or for all; Wagon from the
//     system property maven.wagon.http.retryHandler.count.
//   - The native transport of Maven 3.9.5 and later asks a 429 or 503
//     again (also 502 and 504 from 3.10.2), up to the same count, after
//     the Retry-After (seconds, or a date; at once for one that is past or
//     negative), else the interval (5 s) times the attempt: 5, 10 and 15 s.
//     A wait over intervalMax (300 s) gives up before Maven 3.10.1 and is
//     cut to it from 3.10.1. retryHandler.serviceUnavailable,
//     retryHandler.interval and retryHandler.intervalMax change them.
//     Maven 3.9.0 to 3.9.4 ask no status again.
//   - Wagon (Maven 3.8, and maven.resolver.transport=wagon) asks no status
//     again unless maven.wagon.http.serviceUnavailableRetryStrategy.class
//     is standard (408, 429, 500, 502, 503 and 504) or default (503), up to
//     ...maxRetries (5) times, ...retryInterval (1 s) apart. Wagon's own
//     wait after a 429 asks again, but its answer is lost: Maven fails
//     the transfer even when the next answer is a 200 ("transfer failed"
//     with 3.8.8, an empty file with 3.10.3), so jvmup takes the 429 as
//     the answer.
//
// Maven 4 (resolver 2.0.23 in 4.0.0-rc-7) is taken from the sources as
// 3.10.0; an unknown version as the latest.

// mavenRetrier is the retrier of a Maven build: props are the resolver's
// configuration properties (mavenResolverProperties, with those of the
// settings profiles below them), wagon the maven.wagon.* system properties
// of its JVM.
func mavenRetrier(mavenVersion string, props, wagon map[string]string) *retrier {
	return &retrier{
		policy:  mavenRetryPolicy(mavenVersion, props, wagon, ""),
		forRepo: func(id string) *retryPolicy { return mavenRetryPolicy(mavenVersion, props, wagon, id) },
		sleep:   retrySleep, now: retryNow, jitter: retryJitter,
	}
}

// mavenWagonKey selects the system properties Wagon reads.
func mavenWagonKey(k string) bool { return strings.HasPrefix(k, "maven.wagon.") }

// mavenRetryPolicy is how the Maven of that version repeats a request to the
// repository with that ID (the mirror's when a mirror stands in).
func mavenRetryPolicy(mavenVersion string, props, wagon map[string]string, id string) *retryPolicy {
	v := strings.TrimSpace(mavenVersion)
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	tool := "Maven"
	if v != "" {
		tool += " " + v
	}
	p := &retryPolicy{attempts: 1, tool: tool}
	p.kind = func(int) retryKind { return final }
	if wagonTransport(v, props["maven.resolver.transport"]) {
		p.tool += " (Wagon)"
		// Integer.getInteger: a value that is not a number is the default.
		count := func(key string, def int) int {
			if n, err := strconv.Atoi(wagon[key]); err == nil {
				return n
			}
			return def
		}
		p.immediate = max(count("maven.wagon.http.retryHandler.count", 3), 0)
		var codes map[int]bool
		switch wagon["maven.wagon.http.serviceUnavailableRetryStrategy.class"] {
		case "standard":
			codes = map[int]bool{408: true, 429: true, 500: true, 502: true, 503: true, 504: true}
		case "default":
			codes = map[int]bool{503: true}
		}
		if codes != nil {
			p.attempts = max(count("maven.wagon.http.serviceUnavailableRetryStrategy.maxRetries", 5), 0) + 1
			interval := time.Duration(max(count("maven.wagon.http.serviceUnavailableRetryStrategy.retryInterval", 1000), 0)) * time.Millisecond
			p.kind = statusKinds(codes)
			p.httpWait = func(*http.Response, time.Time, int) (time.Duration, string) { return interval, "" }
		}
		return p
	}
	// The native transport: resolver 1.9 names its options
	// aether.connector.http.*, resolver 2 (Maven 3.10 and 4)
	// aether.transport.http.*.
	prefix := "aether.transport.http.retryHandler."
	if before("3.10.0-alpha") {
		prefix = "aether.connector.http.retryHandler."
	}
	// ConfigUtils: the key for the repository, then the one for all; a
	// value that is not a number goes to the next.
	get := func(key string, parse func(string) bool) {
		for _, k := range []string{prefix + key + "." + id, prefix + key} {
			if strings.HasSuffix(k, ".") {
				continue
			}
			if s, ok := props[k]; ok && parse(s) {
				return
			}
		}
	}
	count := 3
	if !before("3.9.1") {
		// Resolver 1.9.4 (Maven 3.9.0) has no option.
		get("count", func(s string) bool {
			n, err := strconv.Atoi(s)
			if err == nil {
				count = max(n, 0)
			}
			return err == nil
		})
	}
	p.immediate = count
	if before("3.9.5") {
		return p
	}
	interval, intervalMax := 5000*time.Millisecond, 300000*time.Millisecond
	millis := func(d *time.Duration) func(string) bool {
		return func(s string) bool {
			n, err := strconv.ParseInt(s, 10, 64)
			if err == nil {
				*d = time.Duration(min(max(n, 0), math.MaxInt64/int64(time.Millisecond))) * time.Millisecond
			}
			return err == nil
		}
	}
	get("interval", millis(&interval))
	get("intervalMax", millis(&intervalMax))
	codes := "429,503"
	if !before("3.10.2") && !(v != "" && version.Compare(v, "4.0.0-alpha") >= 0) {
		codes = "429,502,503,504"
	}
	get("serviceUnavailable", func(s string) bool { codes = s; return true })
	set := map[int]bool{}
	for _, c := range strings.Split(codes, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(c)); err == nil {
			set[n] = true
		}
	}
	// Resolver 2.0.25 (Maven 3.10.1) and later cut a wait over the maximum;
	// before, and in Maven 4's resolver, the answer is not retried.
	capped := !before("3.10.1") && !(v != "" && version.Compare(v, "4.0.0-alpha") >= 0)
	p.attempts = count + 1
	p.kind = statusKinds(set)
	p.httpWait = func(resp *http.Response, now time.Time, n int) (time.Duration, string) {
		wait, ok := mavenRetryAfter(resp, now)
		if !ok {
			wait = clampDuration(float64(interval) * float64(n))
		}
		if wait > intervalMax {
			if !capped {
				return 0, fmt.Sprintf("not asked again: %s waits at most %v, not %v", p.tool, intervalMax, wait.Round(time.Millisecond))
			}
			wait = intervalMax
		}
		return wait, ""
	}
	return p
}

// statusKinds retries the statuses of codes.
func statusKinds(codes map[int]bool) func(int) retryKind {
	return func(status int) retryKind {
		if codes[status] {
			return failed
		}
		return final
	}
}

// mavenRetryAfter reads a Retry-After as maven-resolver does: a value with
// a colon is a date (at once when it is past), else a number of seconds
// (at once when it is negative); ok is false for one it cannot read, which
// leaves the interval.
func mavenRetryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	vs := resp.Header.Values("Retry-After")
	if len(vs) == 0 {
		return 0, false
	}
	v := strings.TrimSpace(vs[0])
	if strings.Contains(v, ":") {
		t, err := http.ParseTime(v)
		if err != nil {
			return 0, false
		}
		return max(t.Sub(now), 0), true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(min(max(n, 0), math.MaxInt64/int64(time.Second))) * time.Second, true
}
