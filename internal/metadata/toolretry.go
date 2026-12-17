package metadata

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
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
	return &retrier{policy: policy(""), forRepo: policy, noIvy: true,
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
