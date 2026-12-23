package metadata

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// retryKind is how the build tool's coursier treats an HTTP status.
type retryKind int

const (
	final     retryKind = iota // the answer
	failed                     // retried after a backoff, for a number of attempts
	throttled                  // a 429 that holds the host off (coursier 2.1.26 and later)
)

// netFailure is the kind of a request that got no answer, as the JDK
// names it to coursier.
type netFailure int

const (
	notNetwork  netFailure = iota // jvmup's own (a proxy setting, the lookup's end): never retried
	connectFail                   // ConnectException: refused, no route
	resetFail                     // the connection failed after the request went out (SocketException)
	timeoutFail                   // SocketTimeoutException
	hostFail                      // UnknownHostException
	tlsFail                       // SSLException
)

// coursierRetry is how a coursier version repeats a request (coursier's
// Downloader, Retry and HostThrottle, read at each version; checked on the
// wire where coursierFor says so).
type coursierRetry int

const (
	// csSSL: coursier 2.0.15 to 2.1.10 sends a request that failed with an
	// SSLException 3 more times at once, and nothing else again.
	csSSL coursierRetry = iota
	// csNone: coursier 2.1.13 to 2.1.24 and 2.1.25-M13 to M19 repeat
	// nothing (their exception retry never sees an exception). No tool
	// jvmup knows uses 2.1.11 or 2.1.12.
	csNone
	// csM24: coursier 2.1.25-M20 to M24 repeat a 5xx after 10 ms, twice
	// as long each time, without end (observed with Mill 1.1.0; the cache
	// module differs from M20 to M24 only in exceptions it does not see).
	csM24
	// csM25: coursier 2.1.25-M25: a 5xx, a refused or reset connection or
	// an SSLException, 5 attempts, after 10, 20, 40 and 80 ms.
	csM25
	// csM26: coursier 2.1.25-M26: as M25, and a 429; a Retry-After sets
	// the wait, up to its maximum.
	csM26
	// cs226: coursier 2.1.26 and later: a 408, 500, 502, 503, 504, 522 or
	// 524 after 1, 2, 4 and 8 s or a Retry-After; a refused or reset
	// connection, a timeout, an unknown host or an SSLException after 10,
	// 20, 40 and 80 ms; 5 attempts in all; a 429 holds the host off.
	cs226
)

// retryPolicy is how the coursier of a build tool's version repeats a
// request that a repository answered with an error worth trying again,
// or did not answer.
//
// jvmup waits at most maxRetryWait per request and starts no attempt
// after maxRetryTime; once a host's answers used up a request's retries,
// later requests to that host are sent once, so that a repository that is
// down does not hold every lookup up.
type retryPolicy struct {
	kind     func(status int) retryKind
	attempts int
	delay    time.Duration // before the second attempt after an HTTP error
	maxDelay time.Duration // 0: none
	// errKind reports whether a request that got no answer is an attempt
	// to repeat; errDelay and errMaxDelay are its backoff.
	errKind     func(f netFailure) bool
	errDelay    time.Duration
	errMaxDelay time.Duration
	multiplier  float64
	// sslRetries are the times coursier before 2.1.13 sends a request that
	// failed with an SSLException again at once.
	sslRetries int
	// resend: the JDK's HttpURLConnection, which coursier uses, sends a
	// GET once more at once when the connection fails after the request
	// went out and before an answer, a timeout excepted (observed with sbt
	// 1.11.7 and scala-cli 1.19.0).
	resend        bool
	retryAfter    bool // a Retry-After sets the delay of a failed attempt
	maxRetryAfter time.Duration
	maxThrottle   time.Duration
	throttleDelay time.Duration // coursier's own pause after a 429
	throttleMax   time.Duration
	endless       bool   // the tool tries again without end
	tool          string // "Mill 1.4.1", for messages
	// immediate are the times Maven's Apache HttpClient sends a request
	// that got no answer again at once (its retry handler's count): after
	// a connection that closed or was reset before the answer's headers
	// (immediateOn says which failures, when set); not after a refused
	// connection, an unknown host, a TLS failure or a timeout, nor once the
	// body of an answer is being read. They count again from 0 for each
	// attempt of an HTTP status. Like resend, they repeat one hop of a
	// redirect chain (sendHop).
	immediate   int
	immediateOn func(err error) bool
	// connectAgain: a refused connection is connected again once at
	// once, on each connection the tool opens, before immediate counts
	// it (the JDK's HttpClient: jdkResends).
	connectAgain bool
	// immediateNote, when set, says why a request that got no answer was
	// not sent again (a retry handler jvmup does not know).
	immediateNote string
	// oneBackoff: the waits after an HTTP status and after a failure are
	// one backoff, counted by the attempt (Gradle).
	oneBackoff bool
	// hops: an HTTP status is asked again of the hop of a redirect chain
	// that answered with it, not of the repository (Maven's HttpClient);
	// coursier starts the chain over.
	hops bool
	// refuse, when set, is why the tool refuses the repository: no request
	// is sent.
	refuse error
	// httpWait, when set, is the wait before the attempt that follows the
	// n-th (from 1) answer to retry, in place of delay and retryAfter; a
	// note that is not empty says why the tool does not retry it.
	// (with oneBackoff, the n-th attempt, counted with the failures).
	httpWait func(resp *http.Response, now time.Time, n int) (wait time.Duration, note string)
	// linear, when set, is the wait before the next attempt per attempt
	// made, after an HTTP status and after a failure alike, in place of
	// the backoffs (rules_jvm_external's HttpDownloader: 0.5, 1, 1.5 s).
	linear time.Duration
	// errAttempts, when set, bounds the attempts, counted with those of
	// HTTP statuses, after which a request that got no answer is not
	// tried again (rules_jvm_external's HttpDownloader).
	errAttempts int
	// statusAttempts, when set, bounds the attempts after an HTTP status
	// to ask again in place of attempts, by that status (JeKa: more after
	// a 429).
	statusAttempts func(status int) int
	// throttledHosts: a host whose 429s used up a request's attempts is
	// asked once after each later 429, until it answers 200, 404 or 410
	// (JeKa from 0.11.76: retrier.throttled) (#167).
	throttledHosts bool
}

// maxRetryWait bounds how long jvmup waits between the attempts of one
// request: the 1 + 2 + 4 + 8 s of coursier's HTTP retries.
const maxRetryWait = 15 * time.Second

// maxRetryTime bounds the time after which jvmup starts no further attempt
// of a request, attempts included: with the default --timeout of 20 s a
// request that timed out is tried once more, not 5 times.
const maxRetryTime = 30 * time.Second

// coursierFor returns the coursier retry behaviour of the tool's version,
// and its name for messages; ok is false for a tool that does not resolve
// with coursier. bazelRJE is the rules_jvm_external version of a Bazel
// build ("" when not known), bazelCoursier whether it resolves with
// coursier; for Bazel, toolVersion is the coursier version that replaces
// rules_jvm_external's (bazelSetup.coursier), "" for its own. coursier is
// the coursier version the build's configuration selects (Pants'
// [coursier].version, pinnedCoursier), "" for the tool's own. An unknown
// version is taken as the latest.
func coursierFor(tool, toolVersion, bazelRJE string, bazelCoursier bool, coursier string) (cs coursierRetry, name string, ok bool) {
	v := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(toolVersion), "-native"), "-jvm")
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	named := func(n string) string {
		if v != "" {
			return n + " " + v
		}
		return n
	}
	switch tool {
	case "mill":
		// Mill 1.0.x: coursier 2.1.25-M13 to M18; 1.1.0 to 1.1.6: M23 and
		// M24; 1.1.7 to 1.1.10: M26; 1.3.0 and later: 2.1.26 and later
		// (observed with Mill 1.0.6, 1.1.0, 1.1.10, 1.3.1 and 1.4.1).
		switch {
		case before("1.1.0"):
			return csNone, named("Mill"), true
		case before("1.1.7"):
			return csM24, named("Mill"), true
		case before("1.3.0"):
			return csM26, named("Mill"), true
		}
		return cs226, named("Mill"), true
	case "sbt":
		// lm-coursier: coursier 2.0.15 (sbt 1.5) to 2.1.9 up to sbt 1.10.4
		// (earlier sbt is taken to behave the same), 2.1.14 to
		// 2.1.23 from 1.10.5 to 1.13.1 (observed with 1.11.7: a 503 is not
		// retried), a coursier with 2.1.26's retries in 1.13.2
		// (lm-coursier-shaded 2.1.16; observed: a 503 is retried after a
		// second, a 429 without the credentials) (#104); sbt 2.0.0
		// 2.1.25-M25, 2.0.1 to 2.0.9 M26, 2.0.10 and later 2.1.26 and 2.1.27
		// (observed with 2.1.3: a 503 is retried after a second).
		switch {
		case before("1.10.5"):
			return csSSL, named("sbt"), true
		case before("1.13.2"):
			return csNone, named("sbt"), true
		case !strings.HasPrefix(v, "2."):
			return cs226, named("sbt"), true
		case before("2.0.0-RC1"):
			return csNone, named("sbt"), true
		case before("2.0.1"):
			return csM25, named("sbt"), true
		case before("2.0.10"):
			return csM26, named("sbt"), true
		}
		return cs226, named("sbt"), true
	case "scala-cli":
		// scala-cli's coursierDefault: 2.1.3 to 2.1.10 up to 1.5.0, 2.1.13
		// to 2.1.24 and 2.1.25-M19 from 1.5.1, M21 to M24 from 1.11.0, M25
		// in 1.14, M26 from 1.15.0, 2.1.26 from 1.18.0 and 2.1.27 in
		// 1.20.0 (observed with 1.19.0: a 503 is retried after a second, a
		// reset at once, a read timeout 5 times).
		switch {
		case before("1.5.1"):
			return csSSL, named("scala-cli"), true
		case before("1.11.0"):
			return csNone, named("scala-cli"), true
		case before("1.14.0"):
			return csM24, named("scala-cli"), true
		case before("1.15.0"):
			return csM25, named("scala-cli"), true
		case before("1.18.0"):
			return csM26, named("scala-cli"), true
		}
		return cs226, named("scala-cli"), true
	case "bleep":
		// bleep 1.0.0-RC2: coursier 2.1.26.
		return cs226, named("bleep"), true
	case "pants":
		// Pants runs coursier's launcher: [coursier].version, else its
		// default (model.Project.CoursierVersion): before 2.1.13 up to
		// Pants 2.30, 2.1.24 from 2.31.
		if coursier != "" {
			return coursierClass(coursier), named("Pants") + " with coursier " + coursier, true
		}
		if before("2.31.0") {
			return csSSL, named("Pants"), true
		}
		return csNone, named("Pants"), true
	case "bazel":
		if !bazelCoursier {
			return 0, "", false
		}
		// rules_jvm_external runs coursier's launcher 2.1.2 (5.x) and
		// 2.1.8 (6.0 to 6.6), 2.1.24 from 6.7.
		name := "rules_jvm_external"
		if bazelRJE != "" {
			name += " " + bazelRJE
		}
		if v != "" {
			return coursierClass(v), name + " with coursier " + v, true
		}
		if bazelRJE != "" && version.Compare(bazelRJE, "6.7") < 0 {
			return csSSL, name, true
		}
		return csNone, name, true
	}
	return 0, "", false
}

// coursierClass is the retry behaviour of a coursier version.
func coursierClass(v string) coursierRetry {
	switch {
	case version.Compare(v, "2.1.13") < 0:
		return csSSL
	case version.Compare(v, "2.1.25-M20") < 0:
		return csNone
	case version.Compare(v, "2.1.25-M25") < 0:
		return csM24
	case version.Compare(v, "2.1.25-M26") < 0:
		return csM25
	case version.Compare(v, "2.1.26") < 0:
		return csM26
	}
	return cs226
}

// coursierHTTPSOnly is the https-only default of coursier's credentials
// for the tool's coursier (toolCoursier): true from coursier 2.1.27 (Mill
// 1.4.0, scala-cli 1.20.0), false before; true for sbt and for a tool that
// does not resolve with coursier. coursier is the version the build
// selects, as for coursierFor. A version not known is the one toolCoursier
// and coursierFor take: the latest for Mill and scala-cli, Pants' default
// coursier for a Pants build (2.1.24 from Pants 2.31 or when the Pants
// version is not known either, 2.1.6 before), rules_jvm_external's for
// Bazel (#120).
func coursierHTTPSOnly(tool, toolVersion, coursier string) bool {
	if tool == "sbt" {
		// sbt sends none of coursier's credentials (readSettings).
		return true
	}
	v, ok := toolCoursier(tool, toolVersion, "", true, coursier)
	return !ok || !coursierBefore(v, "2.1.27")
}

// retryPolicyFor returns the policy of the tool's version; nil for none.
// props are the system properties of the JVM coursier runs in, which
// tune 2.1.25 and later.
func retryPolicyFor(tool, toolVersion string, lookupEnv func(string) (string, bool), props map[string]string, bazelRJE string, bazelCoursier bool, coursier string) *retryPolicy {
	cs, name, ok := coursierFor(tool, toolVersion, bazelRJE, bazelCoursier, coursier)
	if !ok {
		return nil
	}
	return classPolicy(cs, name, tool, lookupEnv, props)
}

// classPolicy is the retry policy of coursier retry behaviour cs, named
// name in messages, in the JVM of tool.
func classPolicy(cs coursierRetry, name, tool string, lookupEnv func(string) (string, bool), props map[string]string) *retryPolicy {
	if tool == "sbt" {
		props = sbtCoursierProperties(props)
	}
	getenv := func(k string) string {
		v, _ := lookupEnv(k)
		return v
	}
	_, ci := lookupEnv("CI")
	p := &retryPolicy{attempts: 1, delay: 10 * time.Millisecond, errDelay: 10 * time.Millisecond, multiplier: 2, resend: true, tool: name,
		maxRetryAfter: coursierDuration(getenv, props, "COURSIER_MAX_HTTP_RETRY_AFTER", "coursier.max-http-retry-after", ci, 5*time.Second, time.Minute),
		maxThrottle:   coursierDuration(getenv, props, "COURSIER_MAX_THROTTLE_WAIT", "coursier.max-throttle-wait", ci, time.Minute, 5*time.Minute),
		throttleDelay: time.Second, throttleMax: time.Minute}
	serverError := func(status int) retryKind {
		if status/100 == 5 {
			return failed
		}
		return final
	}
	p.kind = func(int) retryKind { return final }
	socket := func(f netFailure) bool { return f == connectFail || f == resetFail || f == tlsFail }
	tuned := func() {
		if n, err := strconv.Atoi(strings.TrimSpace(props["coursier.exception-retry"])); err == nil && n >= 0 {
			p.attempts = max(n, 1)
		}
		if d, ok := propDuration(props, "coursier.exception-retry-backoff-initial-delay"); ok {
			p.errDelay = d
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(props["coursier.exception-retry-backoff-multiplier"]), 64); err == nil && f > 0 {
			p.multiplier = f
		}
	}
	switch cs {
	case csSSL:
		p.sslRetries = 3
	case csNone:
	case csM24:
		p.kind, p.attempts, p.endless = serverError, 5, true
	case csM25:
		p.kind, p.attempts, p.errKind = serverError, 5, socket
		tuned()
	case csM26:
		p.attempts, p.errKind, p.retryAfter = 5, socket, true
		p.kind = func(status int) retryKind {
			if status == http.StatusTooManyRequests {
				return failed
			}
			return serverError(status)
		}
		tuned()
	case cs226:
		p.attempts, p.retryAfter, p.delay, p.maxDelay, p.errMaxDelay = 5, true, time.Second, 10*time.Minute, 20*time.Second
		p.errKind = func(f netFailure) bool { return f != notNetwork }
		p.kind = func(status int) retryKind {
			switch status {
			case http.StatusTooManyRequests:
				return throttled
			case http.StatusRequestTimeout, 500, 502, 503, 504, 522, 524:
				return failed
			}
			return final
		}
		tuned()
		for key, d := range map[string]*time.Duration{
			"coursier.exception-retry-backoff-max-delay": &p.errMaxDelay,
			"coursier.http-retry-backoff-initial-delay":  &p.delay,
			"coursier.http-retry-backoff-max-delay":      &p.maxDelay,
			"coursier.retry-throttle-initial-delay":      &p.throttleDelay,
			"coursier.retry-throttle-max-delay":          &p.throttleMax,
		} {
			if v, ok := propDuration(props, key); ok {
				*d = v
			}
		}
	}
	return p
}

// sbtShadedCoursier prefixes the system properties sbt's coursier reads:
// sbt shades coursier, and its names with it (observed with sbt 2.1.3:
// -Dcoursier.http-retry-backoff-initial-delay=3s leaves the waits at 1, 2,
// 4 and 8 s, -Dlmcoursier.internal.shaded.coursier.… makes them 3, 6, 12
// and 24 s).
const sbtShadedCoursier = "lmcoursier.internal.shaded."

// sbtCoursierProperties are the coursier properties sbt's coursier reads,
// under coursier's own names.
func sbtCoursierProperties(props map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range props {
		if rest, ok := strings.CutPrefix(k, sbtShadedCoursier); ok && strings.HasPrefix(rest, "coursier.") {
			out[rest] = v
		}
	}
	return out
}

// coursierDuration is a duration coursier reads from the environment
// variable env, else the system property prop, else its default, longer
// with CI set to anything (CacheEnv). A value that does not parse, or is
// infinite, is skipped for the next.
func coursierDuration(getenv func(string) string, props map[string]string, env, prop string, ci bool, local, ciValue time.Duration) time.Duration {
	if d, ok, inf := scalaDuration(getenv(env)); ok && !inf {
		return d
	}
	if d, ok, inf := scalaDuration(props[prop]); ok && !inf {
		return d
	}
	if ci {
		return ciValue
	}
	return local
}

// propDuration reads a duration property; an infinite value is 0 (no
// limit, for the maximum delays).
func propDuration(props map[string]string, key string) (time.Duration, bool) {
	d, ok, inf := scalaDuration(props[key])
	if inf {
		return 0, true
	}
	return d, ok
}

// scalaDurationUnits are the units of Scala's Duration(String).
var scalaDurationUnits = map[string]time.Duration{
	"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour,
	"h": time.Hour, "hour": time.Hour, "hours": time.Hour,
	"min": time.Minute, "minute": time.Minute, "minutes": time.Minute,
	"s": time.Second, "sec": time.Second, "second": time.Second, "seconds": time.Second,
	"ms": time.Millisecond, "milli": time.Millisecond, "millis": time.Millisecond, "millisecond": time.Millisecond, "milliseconds": time.Millisecond,
	"µs": time.Microsecond, "micro": time.Microsecond, "micros": time.Microsecond, "microsecond": time.Microsecond, "microseconds": time.Microsecond,
	"ns": time.Nanosecond, "nano": time.Nanosecond, "nanos": time.Nanosecond, "nanosecond": time.Nanosecond, "nanoseconds": time.Nanosecond,
}

// scalaDuration reads a duration as coursier's CacheEnv.parseDuration: only
// zeros is zero, else Scala's Duration(String): a number (decimals
// allowed), optional white space and a unit (scalaDurationUnits), or Inf,
// PlusInf, +Inf, MinusInf and -Inf, the infinite ones. A negative value
// is not taken.
func scalaDuration(s string) (d time.Duration, ok, infinite bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false, false
	}
	if strings.Trim(s, "0") == "" {
		return 0, true, false
	}
	switch s {
	case "Inf", "PlusInf", "+Inf", "MinusInf", "-Inf":
		return 0, true, true
	}
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' || s[i] == '-' || s[i] == '+') {
		i++
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0, false, false
	}
	unit, found := scalaDurationUnits[strings.TrimSpace(s[i:])]
	if !found || n < 0 || n*float64(unit) >= math.MaxInt64 {
		return 0, false, false
	}
	return time.Duration(n * float64(unit)), true, false
}

// classifyFailure names the failure of a request that got no answer as
// coursier sees it.
func classifyFailure(err error) netFailure {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var rec tls.RecordHeaderError
	var alert tls.AlertError
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var ne net.Error
	var op *net.OpError
	switch {
	case err == nil, errors.Is(err, context.Canceled):
		return notNetwork
	case errors.As(err, &dns):
		return hostFail
	case errors.As(err, &ne) && ne.Timeout():
		return timeoutFail
	case errors.As(err, &cert), errors.As(err, &rec), errors.As(err, &alert), errors.As(err, &unknownCA), errors.As(err, &hostname), errors.As(err, &invalid),
		strings.Contains(err.Error(), "tls: "):
		return tlsFail
	case errors.As(err, &op):
		for op.Op == "proxyconnect" {
			var inner *net.OpError
			if !errors.As(op.Err, &inner) {
				return connectFail
			}
			op = inner
		}
		if op.Op == "dial" {
			return connectFail
		}
		return resetFail
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return resetFail
	}
	return notNetwork
}

// retrier repeats requests as a retryPolicy says, keeping coursier's pause
// for each rate-limited host.
type retrier struct {
	policy *retryPolicy
	// forRepo, when set, is the policy for the repository with that ID
	// and URL (Maven reads its retry settings per repository ID;
	// rules_jvm_external's maven resolver names a repository by its URL).
	// query says that the repository's URL had a query, also one of
	// credential parameters only, which the model keeps apart
	// (model.Repository.QueryCredentials).
	forRepo func(id, url string, query bool) *retryPolicy
	// noIvy: a repository read through Ivy is asked once (withIvy).
	noIvy  bool
	sleep  func(ctx context.Context, d time.Duration) error
	now    func() time.Time
	jitter func(limit time.Duration) time.Duration
	mu     sync.Mutex
	hosts  map[string]*hostState
	// throttled are the hosts, by scheme://authority as written, whose
	// 429s used up a request's attempts (retryPolicy.throttledHosts).
	throttled map[string]bool
}

// hostState is coursier's HostThrottle state of a host, and whether a
// request to it used up its retries.
type hostState struct {
	notBefore time.Time
	pause     time.Duration
	tooLong   bool
	asked     time.Duration // the Retry-After of a pause that is too long
	gaveUp    bool
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// sentOnce is p for a request sent once, after an earlier one to the host
// used up its retries: no re-send at once, no connect again (#139).
func (p *retryPolicy) sentOnce() *retryPolicy {
	if p.immediate == 0 && !p.connectAgain {
		return p
	}
	one := *p
	one.immediate, one.connectAgain = 0, false
	return &one
}

// policyFor is the policy of the request whose context is ctx.
func (r *retrier) policyFor(ctx context.Context) *retryPolicy {
	if ivy, _ := ctx.Value(repoIvyKey{}).(bool); ivy && r.noIvy {
		return nil
	}
	if r.forRepo != nil {
		id, _ := ctx.Value(repoIDKey{}).(string)
		u, _ := ctx.Value(repoURLKey{}).(string)
		q, _ := ctx.Value(repoQueryKey{}).(bool)
		return r.forRepo(id, u, q)
	}
	return r.policy
}

// host is the state of u's host; scope, when not empty, keeps it apart
// per repository (Maven's retries are configured per repository ID, so
// one that gave up does not stop another on the same host).
func (r *retrier) host(p *retryPolicy, u *url.URL, scope string) *hostState {
	key := strings.ToLower(u.Scheme + "://" + u.Host)
	if scope != "" {
		key = scope + " " + key
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hosts == nil {
		r.hosts = map[string]*hostState{}
	}
	h := r.hosts[key]
	if h == nil {
		h = &hostState{pause: p.throttleDelay}
		r.hosts[key] = h
	}
	return h
}

// throttledKey is JeKa's key of a host: the scheme and the authority as
// written, userinfo and all (RepoClient.hostOf in 0.11.79).
func throttledKey(u *url.URL) string {
	auth := u.Host
	if u.User != nil {
		auth = u.User.String() + "@" + auth
	}
	return u.Scheme + "://" + auth
}

// isThrottled reports whether u's host is in throttled.
func (r *retrier) isThrottled(u *url.URL) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.throttled[throttledKey(u)]
}

// setThrottled adds u's host to throttled, or takes it out.
func (r *retrier) setThrottled(u *url.URL, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !on {
		delete(r.throttled, throttledKey(u))
		return
	}
	if r.throttled == nil {
		r.throttled = map[string]bool{}
	}
	r.throttled[throttledKey(u)] = true
}

// retryError is a request that got no answer, with why it was not tried
// again.
type retryError struct {
	err  error
	note string
}

func (e *retryError) Error() string { return e.err.Error() + e.note }
func (e *retryError) Unwrap() error { return e.err }

// backoff is the n-th (from 0) wait of a backoff from initial, multiplied
// by mult each time, up to limit (0 for none), at most the longest
// duration.
func backoff(initial time.Duration, mult float64, n int, limit time.Duration) time.Duration {
	d := float64(initial) * math.Pow(mult, float64(n))
	if limit > 0 && d > float64(limit) {
		return limit
	}
	return clampDuration(d)
}

// clampDuration converts nanoseconds to a duration, the longest one when
// they do not fit (a float conversion out of range differs between
// platforms).
func clampDuration(d float64) time.Duration {
	if d >= math.MaxInt64 || math.IsNaN(d) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(max(d, 0))
}

// budget is what is left of jvmup's bounds on one request: its waits and
// the time after which it starts no attempt.
type budget struct {
	start  time.Time
	waited time.Duration
	now    func() time.Time
}

// fits reports whether a wait of d stays within both bounds, compared with
// what is left so that no sum overflows.
func (b *budget) fits(d time.Duration) bool {
	return d >= 0 && d <= maxRetryWait-b.waited && d <= maxRetryTime-b.now().Sub(b.start)
}

// late reports whether jvmup starts no further attempt.
func (b *budget) late() bool { return b.now().Sub(b.start) >= maxRetryTime }

// holdOff waits while the host holds coursier off: the pause is read again
// after each wait, since another answer may have made it longer meanwhile.
// As in coursier, no request is sent to the host before its pause is over:
// one that asked for too long a pause, or whose pause outlasts what jvmup
// or the tool waits, fails without being sent, and so does one to a host
// that used up an earlier request's retries.
func (r *retrier) holdOff(ctx context.Context, p *retryPolicy, h *hostState, gaveUp bool, b *budget, deadline *time.Time) error {
	for {
		r.mu.Lock()
		now := r.now()
		left, tooLong, asked := h.notBefore.Sub(now), h.tooLong, h.asked
		r.mu.Unlock()
		if left <= 0 {
			return nil
		}
		if tooLong {
			return fmt.Errorf("not sent: the repository asked to wait %v, longer than the %v %s waits, and %s waits for it to pass (%v left)", asked, p.maxRetryAfter, p.tool, p.tool, left.Round(time.Second))
		}
		if deadline.IsZero() {
			*deadline = now.Add(p.maxThrottle)
		}
		wait := left + r.jitter(min(left, time.Second))
		switch {
		case gaveUp:
			return fmt.Errorf("not sent: the repository is rate limited for %v more, and an earlier request to it used up its retries", left.Round(time.Second))
		case wait > deadline.Sub(now):
			return fmt.Errorf("not sent: the repository is rate limited for %v more, longer than the %v %s waits", left.Round(time.Second), p.maxThrottle, p.tool)
		case !b.fits(wait):
			return fmt.Errorf("not sent: the repository is rate limited for %v more; jvmup waits at most %v in all for a request, %s would wait", left.Round(time.Second), maxRetryWait, p.tool)
		}
		if err := r.sleep(ctx, wait); err != nil {
			return err
		}
		b.waited += wait
	}
}

// sendOnce runs send, again at once where coursier before 2.1.13 would:
// up to 3 more times after a TLS failure, from the start of a redirect
// chain (Downloader.downloading in 2.1.9); not once jvmup starts no
// further attempt. Re-sends of one hop are sendHop's.
func (r *retrier) sendOnce(ctx context.Context, p *retryPolicy, b *budget, send func() (*http.Response, string, error)) (*http.Response, string, error) {
	resp, hint, err := send()
	for ssl := p.sslRetries; err != nil && ctx.Err() == nil && ssl > 0 && classifyFailure(err) == tlsFail && !b.late(); ssl-- {
		resp, hint, err = send()
	}
	return resp, hint, err
}

// sendHop runs send, one request of a redirect chain, again at once where
// the JDK or Maven would: once after a connection that failed after the
// request went out and before its answer (resend: the JDK's
// HttpURLConnection, under coursier), and up to the retry handler's count
// after a failure immediateOn takes (immediate: Maven's HttpClient, or the
// JDK's HttpClient); not once jvmup starts no further attempt. Both repeat
// the hop that failed (observed with sbt 1.11.7 and Maven 3.8.8 to 3.10.3
// and 4.0.0-rc-5: after a redirect to another host that closes the
// connection, that host is asked again). send returns how many times
// net/http sent the request, its own re-sends included, which count as the
// tool's.
func (r *retrier) sendHop(ctx context.Context, p *retryPolicy, b *budget, send func() (*http.Response, int, error)) (*http.Response, error) {
	resent, immediate, sends, reconnected := false, p.immediate, 0, false
	sent := func() (*http.Response, error) {
		resp, n, err := send()
		sends += n
		for ; n > 1; n-- {
			// net/http's own re-send after a reused connection closed.
			if p.resend && !resent {
				resent = true
			} else {
				immediate = max(immediate-1, 0)
			}
		}
		return resp, err
	}
	resp, err := sent()
	for err != nil && ctx.Err() == nil {
		f := classifyFailure(err)
		resend := f == resetFail && p.resend && !resent
		reconnect := f == connectFail && p.connectAgain && !reconnected
		if !resend && !reconnect && (immediate == 0 || !p.retriesAtOnce(err)) {
			break
		}
		if b.late() {
			if p.immediate > 0 {
				return resp, immediateNote(p, err, sends, fmt.Sprintf("jvmup starts none after %v, %s would try again", maxRetryTime, p.tool))
			}
			break
		}
		switch {
		case resend:
			resent = true
		case reconnect:
			reconnected = true
		default:
			// The next send opens a new connection.
			immediate--
			reconnected = false
		}
		resp, err = sent()
	}
	if ctx.Err() != nil {
		return resp, err
	}
	if err != nil && p.immediateNote != "" && classifyFailure(err) != notNetwork {
		return resp, &retryError{err, " (" + p.immediateNote + ")"}
	}
	return resp, immediateNote(p, err, sends, "")
}

// retriesAtOnce reports whether the retry handler sends a request that
// failed with err again at once: immediateOn, else a connection closed or
// reset before the answer.
func (p *retryPolicy) retriesAtOnce(err error) bool {
	if p.immediateOn != nil {
		return p.immediateOn(err)
	}
	return classifyFailure(err) == resetFail
}

// immediateNote explains a request that Maven's retry handler sent more
// than once and that still got no answer.
func immediateNote(p *retryPolicy, err error, sends int, why string) error {
	switch {
	case err == nil || p.immediate == 0 || sends < 2 && why == "":
		return err
	case why == "":
		return &retryError{err, fmt.Sprintf(" (after %d attempts, as %s makes)", sends, p.tool)}
	case sends < 2:
		return &retryError{err, " (" + why + ")"}
	}
	return &retryError{err, fmt.Sprintf(" (after %d attempts; %s)", sends, why)}
}

// bodyError is a failure to read the body of an answer whose headers came:
// Maven does not send such a request again (its HttpClient retries only
// until the headers), while coursier does.
type bodyError struct{ err error }

func (e *bodyError) Error() string { return e.err.Error() }
func (e *bodyError) Unwrap() error { return e.err }

// lookupRetry is the retry state of one request of a lookup, from the
// first attempt to the last: what the transport needs to repeat a hop
// (sendHop), and the hop to ask again in place of the repository.
type lookupRetry struct {
	r *retrier
	p *retryPolicy
	b *budget
	// resume is the hop of a redirect chain that answered with a status
	// to ask again; the next attempt sends it in place of the first
	// request of the chain, which origin names (takeResume). resumed
	// tells that the attempt under way sent such a hop, so that a status
	// it answers itself is asked there again too.
	mu      sync.Mutex
	resume  *http.Request
	origin  string
	resumed bool
	// once: an earlier request to the host used up its retries, so the
	// transport sends this one once (sendHop's immediate re-sends).
	once bool
}

// lookupRetryKey marks a request's context with its lookupRetry.
type lookupRetryKey struct{}

// withLookup returns ctx with the retry state of a new request; ctx is
// unchanged when the tool repeats nothing.
func (r *retrier) withLookup(ctx context.Context) context.Context {
	if r == nil {
		return ctx
	}
	p := r.policyFor(ctx)
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, lookupRetryKey{}, &lookupRetry{r: r, p: p, b: &budget{start: r.now(), now: r.now}})
}

// lookupOf returns the retry state of the request whose context is ctx,
// nil for none.
func lookupOf(ctx context.Context) *lookupRetry {
	l, _ := ctx.Value(lookupRetryKey{}).(*lookupRetry)
	return l
}

// priorRedirectsKey holds, in the context of a resumed hop
// (lookupRetry.takeResume), the redirects followed before it.
type priorRedirectsKey struct{}

// priorRedirects is the number of redirects followed before the request
// whose context is ctx, in earlier attempts of its chain.
func priorRedirects(ctx context.Context) int {
	n, _ := ctx.Value(priorRedirectsKey{}).(int)
	return n
}

// chainKey identifies the first request of a redirect chain: its URL and
// the authorization it carries.
func chainKey(req *http.Request) string {
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	return req.URL.String() + "\x00" + req.Header.Get("Authorization")
}

// setResume records hop, the request of a redirect chain that answered
// with a status to ask again, for the next attempt; nothing when hop is
// the lookup's own first request.
func (l *lookupRetry) setResume(hop *http.Request) {
	if l == nil || hop == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if hop.Response == nil && !l.resumed {
		return
	}
	if l.origin == "" {
		l.origin = chainKey(hop)
	}
	l.resume = hop
}

// takeResume returns, for req, the first request of a redirect chain, the
// hop to send in its place: a copy of the recorded hop in req's context,
// when it was reached from the same request; nil otherwise. The record is
// used once.
func (l *lookupRetry) takeResume(req *http.Request) *http.Request {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	hop := l.resume
	if hop == nil || l.origin != chainKey(req) {
		l.resumed = false
		l.mu.Unlock()
		return nil
	}
	l.resume, l.resumed = nil, true
	l.mu.Unlock()
	// The redirects that led to the hop still count against the tool's
	// limit: Apache HttpClient repeats a status inside the redirect it
	// follows (RedirectExec around ServiceUnavailableRetryExec) (#153).
	prior := priorRedirects(hop.Context())
	for h := hop; h.Response != nil && h.Response.Request != nil; h = h.Response.Request {
		prior++
	}
	next := hop.Clone(context.WithValue(req.Context(), priorRedirectsKey{}, prior))
	next.Response, next.Body, next.GetBody, next.ContentLength = nil, nil, nil, 0
	return next
}

// do runs send until its answer is not one to try again, the policy's
// attempts or jvmup's waits run out, or ctx ends. The note explains a last
// answer that was retried, for the error message.
func (r *retrier) do(ctx context.Context, u *url.URL, send func() (*http.Response, string, error)) (*http.Response, string, error) {
	if r == nil {
		return send()
	}
	l := lookupOf(ctx)
	p := r.policyFor(ctx)
	if l != nil {
		p = l.p
	}
	if p == nil {
		return send()
	}
	if p.refuse != nil {
		return nil, "", p.refuse
	}
	scope := ""
	if r.forRepo != nil {
		id, _ := ctx.Value(repoIDKey{}).(string)
		scope = "repository " + id
	}
	h := r.host(p, u, scope)
	r.mu.Lock()
	gaveUp := h.gaveUp
	r.mu.Unlock()
	b := &budget{start: r.now(), now: r.now}
	if l != nil {
		b = l.b
	}
	if l != nil {
		l.mu.Lock()
		l.once = gaveUp
		l.mu.Unlock()
	}
	attempt, httpFailures, netFailures, sends := 1, 0, 0, 0
	// lastHop is the request of a redirect chain that last answered with a
	// status to ask again: Maven counts the attempts of each hop apart
	// (ServiceUnavailableRetryExec runs inside RedirectExec).
	lastHop := ""
	var deadline time.Time
	giveUp := func() {
		r.mu.Lock()
		h.gaveUp = true
		r.mu.Unlock()
	}
	// The last answer, for when jvmup stops before the next attempt.
	var lastResp *http.Response
	var lastHint string
	var lastErr error
	lateNote := fmt.Sprintf(" (after %%d attempts; jvmup starts none after %v, %s would try again)", maxRetryTime, p.tool)
	for {
		if err := r.holdOff(ctx, p, h, gaveUp, b, &deadline); err != nil {
			return nil, "", err
		}
		// Counted apart from the failures: a 429 leaves attempt as it is.
		if sends > 0 && b.late() {
			if lastResp != nil && lastErr == nil && p.throttledHosts && lastResp.StatusCode == http.StatusTooManyRequests {
				// As for the note below (#181).
				r.setThrottled(u, true)
			} else {
				giveUp()
			}
			if lastErr != nil {
				return nil, "", &retryError{lastErr, fmt.Sprintf(lateNote, sends)}
			}
			return lastResp, lastHint + fmt.Sprintf(lateNote, sends), nil
		}
		sends++
		resp, hint, err := r.sendOnce(ctx, p, b, send)
		if err != nil {
			f := classifyFailure(err)
			if ctx.Err() != nil || f == notNetwork || p.errKind == nil || !p.errKind(f) {
				var hop *retryError
				if f != notNetwork && p.immediate > 0 && errors.As(err, &hop) {
					// The transport's re-sends at once were used up.
					giveUp()
				}
				return resp, hint, err
			}
			if gaveUp {
				return nil, "", &retryError{err, " (not retried: an earlier request to this host was, without success)"}
			}
			n := netFailures
			if p.oneBackoff {
				n = attempt - 1
			}
			wait := backoff(p.errDelay, p.multiplier, n, p.errMaxDelay)
			if p.linear > 0 {
				wait = clampDuration(float64(p.linear) * float64(attempt))
			}
			limit := p.attempts
			if p.errAttempts > 0 {
				limit = p.errAttempts
			}
			note := ""
			switch {
			case attempt >= limit:
				note = fmt.Sprintf(" (after %d attempts, as %s makes)", attempt, p.tool)
			case !b.fits(wait):
				note = fmt.Sprintf(" (after %d attempts; jvmup stops retrying after %v, %s would try again)", attempt, maxRetryTime, p.tool)
			}
			if note != "" {
				giveUp()
				// The note counts the tool's attempts, not the re-sends
				// at once of the last one.
				var hop *retryError
				if errors.As(err, &hop) && p.immediate > 0 {
					err = hop.err
				}
				return nil, "", &retryError{err, note}
			}
			if err := r.sleep(ctx, wait); err != nil {
				return nil, "", err
			}
			b.waited += wait
			netFailures++
			attempt++
			lastResp, lastHint, lastErr = nil, "", err
			continue
		}
		kind := p.kind(resp.StatusCode)
		if kind != throttled {
			// The host answers again: coursier's own pause starts over
			// (HostThrottle.succeeded; a Retry-After still running stays),
			// and jvmup retries it again.
			r.mu.Lock()
			h.pause, h.tooLong = p.throttleDelay, false
			if kind == final {
				h.gaveUp = false
			}
			r.mu.Unlock()
		}
		if p.throttledHosts {
			switch resp.StatusCode {
			case http.StatusOK, http.StatusNotFound, http.StatusGone:
				r.setThrottled(u, false)
			}
		}
		if kind == final {
			return resp, hint, nil
		}
		// The pause is the whole host's from the answer's headers on, as
		// coursier registers it on the response code, before the body,
		// also for a request that is not retried.
		var ra time.Duration
		if kind == throttled {
			now := r.now()
			var hasRA bool
			ra, hasRA = retryAfter(resp, now)
			r.mu.Lock()
			tooLong := hasRA && ra > p.maxRetryAfter
			if !h.notBefore.After(now) {
				ours := h.pause
				h.pause = clampDuration(float64(ours) * p.multiplier)
				if p.throttleMax > 0 {
					h.pause = min(h.pause, p.throttleMax)
				}
				h.tooLong = tooLong
				h.notBefore = now.Add(max(ra, ours))
			} else {
				h.tooLong = h.tooLong || tooLong
				if hasRA && now.Add(ra).After(h.notBefore) {
					h.notBefore = now.Add(ra)
				}
			}
			if tooLong {
				h.asked = ra
			}
			r.mu.Unlock()
		}
		if gaveUp {
			return resp, hint + " (not retried: an earlier request to this host was, without success)", nil
		}
		// Read what is left of the answer: it counts against the time
		// jvmup gives the request, and it is kept for the error. Maven
		// decides on the headers and closes the answer it asks again
		// (ServiceUnavailableRetryExec), below.
		if p.httpWait == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(body))
		}
		now := r.now()
		var wait time.Duration
		note := ""
		switch kind {
		case failed:
			if p.hops && resp.Request != nil {
				if hop := resp.Request.URL.String(); hop != lastHop {
					if lastHop != "" {
						attempt, httpFailures = 1, 0
					}
					lastHop = hop
				}
			}
			limit := p.attempts
			if p.statusAttempts != nil {
				limit = p.statusAttempts(resp.StatusCode)
			}
			if p.throttledHosts && resp.StatusCode == http.StatusTooManyRequests {
				if r.isThrottled(u) {
					note = fmt.Sprintf(" (after %d attempts; %s asks once after a 429 from a host that kept answering 429 to an earlier request in the run)", attempt, p.tool)
					if attempt == 1 {
						note = fmt.Sprintf(" (not retried: %s asks once after a 429 from a host that kept answering 429 to an earlier request in the run)", p.tool)
					}
					break
				}
			}
			if attempt >= limit {
				note = fmt.Sprintf(" (after %d attempts, as %s makes)", attempt, p.tool)
				if p.endless {
					note = fmt.Sprintf(" (after %d attempts; %s keeps trying)", attempt, p.tool)
				}
				break
			}
			if p.httpWait != nil {
				n := httpFailures + 1
				if p.oneBackoff {
					n = attempt
				}
				var why string
				if wait, why = p.httpWait(resp, now, n); why != "" {
					note = " (" + why + ")"
					if attempt > 1 {
						note = fmt.Sprintf(" (after %d attempts; %s)", attempt, why)
					}
					break
				}
			} else {
				n := httpFailures
				if p.oneBackoff {
					n = attempt - 1
				}
				wait = backoff(p.delay, p.multiplier, n, p.maxDelay)
				if p.linear > 0 {
					wait = clampDuration(float64(p.linear) * float64(attempt))
				}
				if ra, ok := retryAfter(resp, now); ok && p.retryAfter {
					wait = min(ra, p.maxRetryAfter)
				}
			}
			httpFailures++
			attempt++
		case throttled:
			r.mu.Lock()
			var tooLong bool
			wait, tooLong = h.notBefore.Sub(now), h.tooLong
			r.mu.Unlock()
			// The pause may be over once the body is read: the next
			// attempt goes at once, if jvmup still starts one (b.late).
			wait = max(wait, 0)
			wait += r.jitter(min(wait, time.Second))
			if deadline.IsZero() {
				deadline = now.Add(p.maxThrottle)
			}
			switch {
			case tooLong:
				note = fmt.Sprintf(" (the repository asked to wait %v, longer than the %v %s waits)", ra, p.maxRetryAfter, p.tool)
			case wait > deadline.Sub(now):
				note = fmt.Sprintf(" (rate limited for longer than the %v %s waits)", p.maxThrottle, p.tool)
			}
		}
		if note == "" && !b.fits(wait) {
			note = fmt.Sprintf(" (jvmup stops retrying after %v; %s would wait longer)", maxRetryWait, p.tool)
		}
		if note != "" {
			if p.throttledHosts && resp.StatusCode == http.StatusTooManyRequests {
				// Also when jvmup stops before the tool's last attempt
				// (its 15 s, where JeKa's 8 attempts wait over a minute):
				// the request failed on a 429, as JeKa's would. JeKa's own
				// state of the host takes the place of jvmup's bound: a
				// later 5xx or failure still gets its attempts (#181).
				r.setThrottled(u, true)
			} else {
				giveUp()
			}
			return resp, hint + note, nil
		}
		if p.httpWait != nil {
			resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(nil))
		}
		if kind == failed && p.hops {
			// The next attempt asks the hop that answered.
			l.setResume(resp.Request)
		}
		if err := r.sleep(ctx, wait); err != nil {
			return nil, "", err
		}
		b.waited += wait
		lastResp, lastHint, lastErr = resp, hint, nil
	}
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 {
			return 0, false
		}
		return time.Duration(min(n, 1<<30)) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil && !t.Before(now) {
		return t.Sub(now), true
	}
	return 0, false
}

// retrySleep, retryNow and retryJitter are the clock and chance of
// retries; tests replace them. coursier adds up to the smaller of the
// pause and a second, at random, to a host's pause.
var (
	retrySleep  = sleepCtx
	retryNow    = time.Now
	retryJitter = defaultJitter
)

// defaultJitter is a whole number of milliseconds from 0 to limit, at
// random.
func defaultJitter(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(limit/time.Millisecond)+1)) * time.Millisecond
}

// defaultRetrier is the retrier of a client for opts, once its settings
// are read: coursier's environment is the tool's (Pants and Bazel set
// their own), its properties those of the JVM it runs in.
// pinnedCoursier is the coursier version a Pants build runs
// (model.Project.CoursierVersion), "" when not known.
func pinnedCoursier(opts Options) string {
	if opts.Tool != "pants" {
		return ""
	}
	return opts.CoursierVersion
}

// toolCoursierVersion is the version coursierFor takes: the tool's, and
// for Bazel the coursier that replaces rules_jvm_external's, if any.
func toolCoursierVersion(opts Options, s *settings) string {
	if opts.Tool == "bazel" {
		if s.bazel == nil {
			return ""
		}
		return s.bazel.coursier
	}
	return opts.ToolVersion
}

func defaultRetrier(opts Options, s *settings, home string) *retrier {
	rje, coursier := "", true
	lookupEnv := toolEnv(opts)
	if s.bazel != nil {
		rje, coursier, lookupEnv = s.bazel.rje, s.bazel.resolver == "coursier", s.bazel.lookupEnv
	}
	props := map[string]string{}
	if opts.Build != nil && opts.Build.ProxyProperties != nil {
		for k, v := range opts.Build.ProxyProperties {
			props[k] = v
		}
	} else {
		getenv := func(k string) string {
			v, _ := lookupEnv(k)
			return v
		}
		for k, v := range jvmProxyProperties(opts.Tool, opts.ProjectDir, home, getenv) {
			props[k] = v.value
		}
	}
	for k, v := range withAppended(map[string]jvmProperty{}, opts.Build) {
		props[k] = v.value
	}
	switch opts.Tool {
	case "gradle":
		return &retrier{policy: gradleRetryPolicy(opts.ToolVersion, props), sleep: retrySleep, now: retryNow, jitter: retryJitter}
	case "leiningen", "clojure", "scripts", "ant":
		return resolverRetrier(opts.Tool)
	case "jeka":
		if opts.JekaEngine == "ivy" {
			// Apache Ivy asks once (observed with JeKa 0.11.73 and a 503:
			// one HEAD for each file) (#153).
			return nil
		}
		if s.jdkProps != nil {
			// With the JDK's conf/net.properties below them
			// (jdkClientProperties) (#181).
			props = s.jdkProps
		}
		return &retrier{policy: jekaRetryPolicy(opts.ToolVersion, props), sleep: retrySleep, now: retryNow, jitter: retryJitter}
	case "bazel":
		if s.bazel != nil && s.bazel.resolver != "coursier" {
			return bazelResolverRetrier(s.bazel)
		}
	}
	p := retryPolicyFor(opts.Tool, toolCoursierVersion(opts, s), lookupEnv, props, rje, coursier, pinnedCoursier(opts))
	if p == nil {
		return nil
	}
	return &retrier{policy: p, sleep: retrySleep, now: retryNow, jitter: retryJitter}
}

// scalafmtRetrier is the retrier of the lookups of sbt-scalafmt's
// scalafmt-dynamic in an sbt build: its own coursier (2.1.24), which
// retries no HTTP answer, whatever the sbt version (#104).
func scalafmtRetrier(opts Options, home string) *retrier {
	if opts.Tool != "sbt" {
		return nil
	}
	props := map[string]string{}
	if opts.Build != nil && opts.Build.ProxyProperties != nil {
		maps.Copy(props, opts.Build.ProxyProperties)
	} else {
		lookupEnv := toolEnv(opts)
		getenv := func(k string) string {
			v, _ := lookupEnv(k)
			return v
		}
		for k, v := range jvmProxyProperties(opts.Tool, opts.ProjectDir, home, getenv) {
			props[k] = v.value
		}
	}
	p := classPolicy(coursierClass(scalafmtCoursier), "sbt-scalafmt's scalafmt-dynamic (coursier "+scalafmtCoursier+")", "sbt", toolEnv(opts), props)
	return &retrier{policy: p, sleep: retrySleep, now: retryNow, jitter: retryJitter}
}
