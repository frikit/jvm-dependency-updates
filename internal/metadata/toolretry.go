package metadata

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// Gradle repeats a repository request in ErrorHandlingModuleComponentRepository
// (Gradle 9.9.4): org.gradle.internal.repository.max.tentatives attempts in
// all (3), after org.gradle.internal.repository.initial.backoff ms (1000),
// twice as long each time, both read with Integer.getInteger; when the
// failure is a SocketException (a refused or reset connection),
// SocketTimeoutException, NoHttpResponseException or
// ConnectionClosedException, or one of them causes it, or an HTTP 5xx, 408
// or 429 (NetworkingIssueVerifier). A Retry-After is not read. Each
// attempt starts the redirect chain over, and its Apache HttpClient sends
// a request that got no answer 3 more times at once, per hop. Observed
// with Gradle 9.9.4 against a server that logs each request: a connection
// that is always closed or reset is asked 12 times, after 1 and 2 s; a
// 503, 502, 500, 429 or 408 3 times; a 400, 401, 403 or 404 once;
// max.tentatives 1 asks a closed connection 4 times, 0 sends nothing.

// gradleRetryKeys are the system properties that tune Gradle's retries.
const (
	gradleTentatives = "org.gradle.internal.repository.max.tentatives"
	gradleBackoff    = "org.gradle.internal.repository.initial.backoff"
)

// gradleRetryPolicy is how Gradle repeats a repository request; props are
// the system properties of the JVM it resolves in.
func gradleRetryPolicy(toolVersion string, props map[string]string) *retryPolicy {
	tool := "Gradle"
	if v := strings.TrimSpace(toolVersion); v != "" {
		tool += " " + v
	}
	return gradleNamedPolicy(tool, props)
}

// gradleNamedPolicy is gradleRetryPolicy for the Gradle that tool names in
// messages.
func gradleNamedPolicy(tool string, props map[string]string) *retryPolicy {
	attempts, backoffMS := 3, 1000
	if n, ok := javaDecode(props[gradleTentatives]); ok {
		attempts = n
	}
	if n, ok := javaDecode(props[gradleBackoff]); ok {
		backoffMS = n
	}
	d := time.Duration(backoffMS) * time.Millisecond
	p := &retryPolicy{attempts: attempts, delay: d, errDelay: d, multiplier: 2, oneBackoff: true, tool: tool}
	if attempts <= 0 {
		p.refuse = fmt.Errorf("not sent: %s sends no request, as %s is not above 0", tool, gradleTentatives)
		return p
	}
	if backoffMS < 0 {
		// Thread.sleep refuses a negative wait: the lookup fails after its
		// first attempt.
		p.attempts, p.delay, p.errDelay = 1, 0, 0
	}
	p.kind = func(status int) retryKind {
		if status/100 == 5 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
			return failed
		}
		return final
	}
	p.errKind = func(f netFailure) bool { return f == connectFail || f == resetFail || f == timeoutFail }
	p.immediate = 3
	p.immediateOn = httpClientRetries(httpClientNotRetried, "org.apache.http")
	return p
}

// resolverRetrier is the retrier of a build that resolves with
// maven-resolver's Apache transport outside Maven, with its defaults: the
// handler's 3 re-sends at once, per hop, and the statuses of that resolver
// version asked again of the hop that answered (observed with Leiningen
// 2.13.1, whose resolver 1.9 asks a 429 or 503 again, and JBang 0.145.0,
// whose resolver says Maven 3.10.2 and asks a 429, 502, 503 or 504
// again), after the Retry-After or, without one, 5, 10 and 15 s (observed
// with both against a server that sends none). Repositories read through
// Ivy are asked once.
func resolverRetrier(tool string) *retrier {
	// The Maven version whose resolver behaves alike.
	like, name := "3.9.16", toolName(tool)
	switch tool {
	case "scripts":
		// JBang; Kotlin scripts are taken as the same.
		like = "3.10.2"
	case "ant":
		// The Maven Resolver Ant Tasks 2.0.0: resolver 2.0, as Maven
		// 3.10.0 (from its sources).
		like, name = "3.10.0", "the Maven Resolver Ant Tasks"
	}
	policy := func(id string) *retryPolicy {
		p := mavenRetryPolicy(like, nil, nil, id)
		p.tool = name
		return p
	}
	return &retrier{policy: policy(""), forRepo: func(id, _ string, _ bool) *retryPolicy { return policy(id) }, noIvy: true,
		sleep: retrySleep, now: retryNow, jitter: retryJitter}
}

// repoIvyKey marks a request's context when its repository is read
// through Ivy.
type repoIvyKey struct{}

// withIvy marks ctx when the repository is read through Ivy.
func withIvy(ctx context.Context, ivy bool) context.Context {
	if !ivy {
		return ctx
	}
	return context.WithValue(ctx, repoIvyKey{}, true)
}

// bazelResolverRetrier is the retrier of a Bazel build whose
// rules_jvm_external resolver is maven or gradle (from the sources of
// rules_jvm_external 6.1 to 7.3; an unknown version is taken as the
// latest):
//
//   - the maven resolver before 7.1 reads repositories with
//     maven-resolver's native transport (resolver 1.9.18 in 6.1 to 1.9.27
//     in 7.0), whose retry options come from the system properties of the
//     pin's JVM (its session's configuration is System.getProperties()):
//     as Maven 3.9.6 does. rules_jvm_external names each repository by its
//     URL as the build writes it (RemoteRepositoryFactory.createFor and
//     ResolutionRequest.addRepository: URI.create(url).toString()), so an
//     option for one repository ends with that URL
//     (...retryHandler.count.https://repo.example/maven2/);
//   - from 7.1 it reads them through its HttpDownloader (rjeDownloaderPolicy);
//   - the gradle resolver runs Gradle (8.13 in 6.8 to 7.0, 9.5.0 from
//     7.1) through the tooling API, with Gradle's retries and the Java
//     properties of the pin's JVM, which also give its proxies
//     (bazelProxies).
func bazelResolverRetrier(b *bazelSetup) *retrier {
	name := "rules_jvm_external"
	if b.rje != "" {
		name += " " + b.rje
	}
	props := map[string]string{}
	for k, p := range b.pinProperties() {
		props[k] = p.value
	}
	var p *retryPolicy
	var forRepo func(id, url string, query bool) *retryPolicy
	switch {
	case b.resolver == "gradle":
		gradle := "9.5.0"
		if b.before("7.1") {
			gradle = "8.13"
		}
		p = gradleNamedPolicy(name+"'s gradle resolver (Gradle "+gradle+")", props)
	case b.before("7.1"):
		t := mavenTransport{version: "3.9.6", name: name + "'s maven resolver"}
		p = mavenTransportPolicy(t, props, nil, "")
		forRepo = func(_, url string, _ bool) *retryPolicy { return mavenTransportPolicy(t, props, nil, url) }
	default:
		p = rjeDownloaderPolicy(name+"'s maven resolver", props)
	}
	return &retrier{policy: p, forRepo: forRepo, sleep: retrySleep, now: retryNow, jitter: retryJitter}
}

// rjeDownloaderPolicy is how the HttpDownloader of rules_jvm_external 7.1
// and later (the maven resolver's transport) repeats a request, from its
// sources (6.1 to 7.3 alike; with 7.2 and Bazel 8.9.0, 8 answers of 503
// were asked again after 0.5, 1, 1.5 ... 4 s): an HTTP 500, 502, 503 or 504
// again without end, a failure without an answer (an IOException) until 4 attempts in
// all, counted together; before each attempt it waits 0.5 s times the
// attempts made, and it reads no Retry-After. A refused connection or an
// unknown host (ConnectException) is not tried again; it calls that "not
// found", while jvmup keeps it an error. Each attempt starts at the
// repository's URL, and below it the JDK's HttpClient sends a hop again
// at once after a connection closed, reset or refused (jdkResends, with
// the system properties of the pin JVM).
func rjeDownloaderPolicy(tool string, props map[string]string) *retryPolicy {
	p := &retryPolicy{attempts: math.MaxInt32, errAttempts: 4, linear: 500 * time.Millisecond, endless: true, tool: tool}
	p.kind = func(status int) retryKind {
		switch status {
		case 500, 502, 503, 504:
			return failed
		}
		return final
	}
	p.errKind = func(f netFailure) bool { return f == resetFail || f == timeoutFail || f == tlsFail }
	jdkResends(p, props)
	return p
}

// jekaRetryPolicy is how JeKa of that version (jeka.version; "" when not
// known, taken as 0.11.79) repeats a repository request (RepoClient.download,
// from the sources of 0.11.73 to 0.11.79): a failure without an answer (an
// IOException, but not an unknown host) or an HTTP 5xx until 5 attempts in
// all, a 429 until 8, counted together; before each attempt it waits 0.5 s,
// twice as long each time, or after a 429 the Retry-After in seconds when
// that is longer (a date is not read). JeKa 0.11.73 and 0.11.74 make 3
// attempts for each of them, a 429 too, and do not read Retry-After (#153).
// A 404 or 410 is not found (Client.notFoundStatus), any other status an
// error. Each attempt starts at the repository's URL, and below it the
// JDK's HttpClient sends again at once (jdkResends, with the system
// properties of its JVM).
func jekaRetryPolicy(jekaVersion string, props map[string]string) *retryPolicy {
	const first = 500 * time.Millisecond
	p := &retryPolicy{attempts: 5, errDelay: first, multiplier: 2, oneBackoff: true, tool: "JeKa"}
	older := jekaVersion != "" && version.Compare(jekaVersion, "0.11.75") < 0
	if older {
		p.attempts = 3
	}
	p.kind = func(status int) retryKind {
		if status == http.StatusTooManyRequests || status >= 500 {
			return failed
		}
		return final
	}
	if !older {
		p.statusAttempts = func(status int) int {
			if status == http.StatusTooManyRequests {
				return 8
			}
			return 5
		}
	}
	p.errKind = func(f netFailure) bool { return f != notNetwork && f != hostFail }
	p.httpWait = func(resp *http.Response, _ time.Time, n int) (time.Duration, string) {
		wait := backoff(first, 2, n-1, 0)
		if resp.StatusCode == http.StatusTooManyRequests && !older {
			// parseRetryAfter: Long.parseLong of the trimmed value, taken
			// when above 0.
			v := strings.TrimFunc(resp.Header.Get("Retry-After"), func(r rune) bool { return r <= ' ' })
			if s, err := strconv.ParseInt(v, 10, 64); err == nil && s > 0 {
				wait = max(wait, time.Duration(min(s, math.MaxInt64/int64(time.Second)))*time.Second)
			}
		}
		return wait, ""
	}
	// From 0.11.76 a host whose 429s used up the 8 attempts of a request
	// gets one attempt for each later 429 in the run, until it answers
	// 200, 404 or 410; a 5xx and a failure still get 5 (THROTTLED_HOSTS of
	// RepoClient in 0.11.76 to 0.11.79; 0.11.75 has none) (#167).
	p.throttledHosts = jekaVersion == "" || version.Compare(jekaVersion, "0.11.76") >= 0
	jdkResends(p, props)
	return p
}
