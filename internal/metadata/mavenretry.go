package metadata

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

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
// 3.10.0; an unknown version as the latest. Maven 4.0.0-alpha-9 to rc-5
// ship maven-resolver's JDK transport too, and use it unless
// maven.resolver.transport names another (mavenJDKTransport).
//
// Every transport retries the hop of a redirect chain that failed, not the
// chain: HttpClient's RedirectExec runs the two retry loops for each hop
// (HttpClientBuilder.build in 4.5.14), and so does the JDK's HttpClient
// (checked with Maven 3.8.8, 3.9.16, 3.10.3 and 4.0.0-rc-5: after a 302
// to another host, a 503 or a closed connection there asks that host
// again, not the repository).
//
// A retry option the native transport cannot read makes Maven refuse the
// repository without a request (resolver 1.9.16 and later, Maven 3.9.5
// and later, and resolver 2): a count, interval or intervalMax below 0, or
// a serviceUnavailable entry that Integer.parseInt does not read (spaces
// are not trimmed); from resolver 1.9.13 (Maven 3.9.3) also a
// retryHandler.name other than standard or default. Maven 3.9 fails the
// build ("Internal error"), 3.10 and 4 the repository; observed with
// 3.9.9, 3.9.16, 3.10.3 and 4.0.0-rc-7. Wagon, whose options are static,
// fails to load when its retry handler or one of its non-retryable classes
// cannot be loaded (observed with 3.8.8 and 3.9.11); Maven 3.9 and 3.10
// then read with the native transport (mavenTransportOf).

// mavenRetrier is the retrier of a Maven build: t is the transport it
// reads repositories with, props the resolver's configuration properties
// (mavenResolverProperties, with those of the settings profiles below
// them), wagon the system properties of its JVM its transports read
// (mavenWagonKey).
func mavenRetrier(t mavenTransport, props, wagon map[string]string) *retrier {
	return &retrier{
		policy:  mavenTransportPolicy(t, props, wagon, ""),
		forRepo: func(id string) *retryPolicy { return mavenTransportPolicy(t, props, wagon, id) },
		sleep:   retrySleep, now: retryNow, jitter: retryJitter,
	}
}

// mavenTransportKind is the transport Maven reads repositories with.
type mavenTransportKind int

const (
	// transportNative is maven-resolver's own HTTP transport (Apache
	// HttpClient), Maven's default from 3.9.
	transportNative mavenTransportKind = iota
	// transportWagon is Wagon: Maven before 3.9, and maven.resolver.transport=wagon.
	transportWagon
	// transportJDK is maven-resolver's JDK transport (mavenJDKTransport).
	transportJDK
)

// mavenTransport is the transport the Maven of a build reads its
// repositories with. jvmup decides it once per build
// (mavenTransportOf), and its retries (mavenTransportPolicy), the
// encoding of what it sends (wireFor), the headers of the servers
// (mavenSession) and the proxies (mavenJVM) follow it.
type mavenTransport struct {
	version string // the Maven version, "" if not known
	// name, when set, names the tool in messages in place of "Maven
	// <version>" (a tool that resolves with the resolver of that Maven).
	name string
	kind mavenTransportKind
	// refuse, when set, says why Maven reads no repository: jvmup sends
	// nothing.
	refuse error
	// failsBuild is set when refuse stops the whole build, local
	// repositories too.
	failsBuild bool
}

// mavenTransportOf is the transport of the Maven of that version (""
// if not known, taken as the latest), with the resolver configuration
// props (mavenResolverProperties, with those of the settings profiles
// below them) and the maven.wagon.* system properties wagon:
//
//   - Maven before 3.9 has only Wagon. When Wagon cannot load
//     (mavenWagonPolicy), it reads no repository.
//   - Maven 3.9 and 3.10 take maven.resolver.transport as it is written:
//     wagon picks Wagon; default, auto and native, or no value, the native
//     transport; anything else, also WAGON, " wagon" or an empty value,
//     fails the build before any request ("Unknown resolver transport";
//     observed with 3.9.16 and 3.10.3). When Wagon cannot load, they read
//     with the native transport, its retries, encoding, headers and
//     proxies (observed with 3.9.11, 3.9.16 and 3.10.3: a Wagon class
//     that is not found, then the native transport's retries, ISO-8859-1
//     credentials, no <httpConfiguration> headers, no JVM proxy and, in
//     3.9, no query).
//   - Maven 4: the JDK transport where mavenJDKTransport says so, else
//     Wagon for wagon and the native transport otherwise. A Wagon that
//     cannot load leaves another transport, which jvmup has not measured:
//     it sends nothing.
func mavenTransportOf(mavenVersion string, props, wagon map[string]string) mavenTransport {
	v := strings.TrimSpace(mavenVersion)
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	maven4 := v != "" && version.Compare(v, "4.0.0-alpha") >= 0
	t := mavenTransport{version: v}
	tool := "Maven"
	if v != "" {
		tool += " " + v
	}
	value, set := props["maven.resolver.transport"]
	switch {
	case before("3.9.0"):
		t.kind = transportWagon
	case maven4:
		switch {
		case mavenJDKTransport(v, value):
			t.kind = transportJDK
		case value == "wagon":
			t.kind = transportWagon
		}
	default:
		switch {
		case value == "wagon":
			t.kind = transportWagon
		case !set, value == "default", value == "auto", value == "native":
		default:
			// The option, not its value (see mavenWagonPolicy).
			t.refuse = fmt.Errorf("not sent: %s fails the build, as maven.resolver.transport is not wagon, native, auto or default", tool)
			t.failsBuild = true
		}
	}
	if t.kind != transportWagon {
		return t
	}
	pkg := "org.apache.http"
	if before("3.9.0") {
		pkg = wagonShadedHTTPClient
	}
	p := &retryPolicy{tool: tool + " (Wagon)"}
	mavenWagonPolicy(p, wagon, pkg)
	switch {
	case p.refuse == nil:
	case before("3.9.0"):
		t.refuse = p.refuse
	case maven4:
		// jvmup would send its credentials, headers and proxies as
		// Wagon's.
		t.refuse = fmt.Errorf("%w; Maven then reads the repository with another transport, which jvmup does not follow", p.refuse)
	default:
		t.kind = transportNative
	}
	return t
}

// mavenWagonKey selects the system properties Maven's transports read
// from its JVM: Wagon's maven.wagon.*, and the JDK's
// jdk.httpclient.disableRetryConnect for the JDK transport
// (jdkNoConnectRetry).
func mavenWagonKey(k string) bool {
	return strings.HasPrefix(k, "maven.wagon.") || k == jdkDisableRetryConnect
}

// jdkDisableRetryConnect is the system property that keeps the JDK's
// HttpClient from sending a request again after a refused connection.
const jdkDisableRetryConnect = "jdk.httpclient.disableRetryConnect"

// jdkNoConnectRetry reports whether the JVM system properties props turn
// off the JDK HttpClient's re-send after a refused connection:
// jdk.httpclient.disableRetryConnect empty or true, in any case
// (MultiExchange.disableRetryConnect in JDK 21 and 25).
func jdkNoConnectRetry(props map[string]string) bool {
	v, ok := props[jdkDisableRetryConnect]
	return ok && (v == "" || strings.EqualFold(v, "true"))
}

// mavenJDKTransport reports whether the Maven of that version reads
// repositories with maven-resolver's JDK transport (the JDK's HttpClient):
// Maven 4.0.0-alpha-9 to rc-5 ship it, and pick it by its priority unless
// maven.resolver.transport names apache, native or wagon (observed with
// 4.0.0-alpha-13, rc-4 and rc-5; rc-6 and later ship none, and Maven 3
// fails on transport jdk).
func mavenJDKTransport(v, transport string) bool {
	if v == "" || version.Compare(v, "4.0.0-alpha-9") < 0 || version.Compare(v, "4.0.0-rc-6") >= 0 {
		return false
	}
	switch transport {
	case "apache", "native", "wagon":
		return false
	}
	return true
}

// httpClientNotRetried are the exceptions DefaultHttpRequestRetryHandler of
// HttpClient 4.5 does not retry: its default list, which Maven's native
// transport and Wagon's standard handler keep.
var httpClientNotRetried = []string{"java.io.InterruptedIOException", "java.net.UnknownHostException",
	"java.net.ConnectException", "java.net.NoRouteToHostException", "javax.net.ssl.SSLException"}

// httpClientException names the exception Apache HttpClient 4.5 throws
// for a request that got no answer, with its superclasses; pkg is where
// HttpClient's own classes are (Wagon in Maven 3.8 relocates them). None
// for a failure of jvmup's own.
func httpClientException(err error, pkg string) []string {
	ioe := []string{"java.io.IOException", "java.lang.Exception", "java.lang.Throwable"}
	socket := append([]string{"java.net.SocketException"}, ioe...)
	var op *net.OpError
	dial := errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
	switch classifyFailure(err) {
	case resetFail:
		// A connection reset or broken (SocketException), else closed
		// before the answer's status line (NoHttpResponseException).
		if errors.As(err, &op) && (op.Op == "read" || op.Op == "write") || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
			return socket
		}
		return append([]string{pkg + ".NoHttpResponseException"}, ioe...)
	case connectFail:
		if errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
			return append([]string{"java.net.NoRouteToHostException"}, socket...)
		}
		return append([]string{pkg + ".conn.HttpHostConnectException", "java.net.ConnectException"}, socket...)
	case timeoutFail:
		if dial {
			return append([]string{pkg + ".conn.ConnectTimeoutException", "java.io.InterruptedIOException"}, ioe...)
		}
		return append([]string{"java.net.SocketTimeoutException", "java.io.InterruptedIOException"}, ioe...)
	case hostFail:
		return append([]string{"java.net.UnknownHostException"}, ioe...)
	case tlsFail:
		return append([]string{"javax.net.ssl.SSLHandshakeException", "javax.net.ssl.SSLException"}, ioe...)
	}
	return nil
}

// httpClientRetries reports which failures DefaultHttpRequestRetryHandler
// sends again (a GET, idempotent, also once sent): those whose exception
// is none of notRetried nor a subclass of one.
func httpClientRetries(notRetried []string, pkg string) func(error) bool {
	return func(err error) bool {
		chain := httpClientException(err, pkg)
		if chain == nil {
			return false
		}
		for _, c := range chain {
			if slices.Contains(notRetried, c) {
				return false
			}
		}
		return true
	}
}

// javaInteger reads a number as Integer.parseInt: no spaces, within an int.
func javaInteger(s string) (int, bool) {
	n, err := strconv.ParseInt(s, 10, 32)
	return int(n), err == nil
}

// javaDecode reads a number as Integer.decode, which Integer.getInteger
// uses: a sign, then decimal, 0x, 0X or # hexadecimal, or 0 octal; within
// an int.
func javaDecode(s string) (int, bool) {
	neg := false
	switch {
	case strings.HasPrefix(s, "-"):
		neg, s = true, s[1:]
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	}
	base := 10
	switch {
	case strings.HasPrefix(s, "0x"), strings.HasPrefix(s, "0X"):
		base, s = 16, s[2:]
	case strings.HasPrefix(s, "#"):
		base, s = 16, s[1:]
	case strings.HasPrefix(s, "0") && len(s) > 1:
		base, s = 8, s[1:]
	}
	if s == "" || s[0] == '-' || s[0] == '+' {
		return 0, false
	}
	n, err := strconv.ParseUint(s, base, 32)
	if err != nil || !neg && n > math.MaxInt32 || neg && n > -math.MinInt32 {
		return 0, false
	}
	if neg {
		return -int(n), true
	}
	return int(n), true
}

// javaClassName reports whether a class loader may find name: not empty,
// no white space (Wagon does not trim the names it loads).
func javaClassName(name string) bool {
	return name != "" && !strings.ContainsFunc(name, unicode.IsSpace)
}

// mavenWagonPolicy sets p to Wagon's retries, from its system properties
// (AbstractHttpClientWagon in Wagon 3.5.3): pkg is where the HttpClient
// classes it loads are.
func mavenWagonPolicy(p *retryPolicy, wagon map[string]string, pkg string) {
	// Integer.getInteger: a value Integer.decode does not read is the
	// default.
	count := func(key string, def int) int {
		if n, ok := javaDecode(wagon[key]); ok {
			return n
		}
		return def
	}
	// The messages name the option, not its value, which may come from
	// anywhere (a settings profile's interpolated property).
	refuse := func(key, why string) {
		p.refuse = fmt.Errorf("not sent: %s cannot load its HTTP transport: -D%s %s", p.tool, key, why)
	}
	const handlerKey = "maven.wagon.http.retryHandler.class"
	handler, set := wagon[handlerKey]
	if !set {
		handler = "standard"
	}
	notRetried := httpClientNotRetried
	switch handler {
	case "standard":
		p.immediate = max(count("maven.wagon.http.retryHandler.count", 3), 0)
	case "default":
		p.immediate = max(count("maven.wagon.http.retryHandler.count", 3), 0)
		// Its nonRetryableClasses replace the default list; each must load.
		const key = "maven.wagon.http.retryHandler.nonRetryableClasses"
		if list := wagon[key]; list != "" {
			names := strings.Split(list, ",")
			// String.split drops the empty strings at the end.
			for len(names) > 0 && names[len(names)-1] == "" {
				names = names[:len(names)-1]
			}
			for _, n := range names {
				if !javaClassName(n) || wagonRelocated(n, pkg) {
					refuse(key, "names a class it cannot load")
					return
				}
			}
			notRetried = names
		}
	case pkg + ".impl.client.DefaultHttpRequestRetryHandler", pkg + ".impl.client.StandardHttpRequestRetryHandler":
		// Created with no arguments: 3 retries, the default list; the
		// count option is not read (observed with 3.9.11).
		p.immediate = 3
	default:
		if !javaClassName(handler) || wagonRelocated(handler, pkg) {
			refuse(handlerKey, "names a class it cannot load")
			return
		}
		// A class of the user's: jvmup cannot know what it retries; the
		// status strategy below is set apart.
		p.immediateNote = fmt.Sprintf("not sent again: %s retries with a handler class jvmup does not know (-D%s)", p.tool, handlerKey)
	}
	if p.immediateNote == "" {
		p.immediateOn = httpClientRetries(notRetried, pkg)
	}
	const strategyKey = "maven.wagon.http.serviceUnavailableRetryStrategy.class"
	var codes map[int]bool
	switch s, set := wagon[strategyKey]; {
	case !set || s == "none":
	case s == "standard":
		codes = map[int]bool{408: true, 429: true, 500: true, 502: true, 503: true, 504: true}
	case s == "default":
		codes = map[int]bool{503: true}
	case !javaClassName(s) || wagonRelocated(s, pkg):
		refuse(strategyKey, "names a class it cannot load")
		return
	}
	if codes != nil {
		// Both strategies take only a positive count and interval
		// (Args.positive), else Wagon fails to load.
		const retriesKey, intervalKey = "maven.wagon.http.serviceUnavailableRetryStrategy.maxRetries", "maven.wagon.http.serviceUnavailableRetryStrategy.retryInterval"
		retries, ms := count(retriesKey, 5), count(intervalKey, 1000)
		switch {
		case retries <= 0:
			refuse(retriesKey, "is not above 0")
			return
		case ms <= 0:
			refuse(intervalKey, "is not above 0")
			return
		}
		p.attempts = retries + 1
		interval := time.Duration(ms) * time.Millisecond
		p.kind = statusKinds(codes)
		p.httpWait = func(*http.Response, time.Time, int) (time.Duration, string) { return interval, "" }
	}
}

// wagonRelocated reports whether name is an HttpClient class under the
// package Wagon of that Maven does not load it from: Maven 3.8's Wagon
// relocates HttpClient to org.apache.maven.wagon.providers.http.httpclient
// (observed with 3.8.8: org.apache.http.NoHttpResponseException fails to
// load, the relocated name works), later ones use org.apache.http.
func wagonRelocated(name, pkg string) bool {
	other := "org.apache.http."
	if pkg == other[:len(other)-1] {
		other = wagonShadedHTTPClient + "."
	}
	return strings.HasPrefix(name, other)
}

// wagonShadedHTTPClient is where Maven 3.8's Wagon keeps HttpClient.
const wagonShadedHTTPClient = "org.apache.maven.wagon.providers.http.httpclient"

// mavenRetryPolicy is how the Maven of that version repeats a request to the
// repository with that ID (the mirror's when a mirror stands in), with the
// transport mavenTransportOf picks.
func mavenRetryPolicy(mavenVersion string, props, wagon map[string]string, id string) *retryPolicy {
	return mavenTransportPolicy(mavenTransportOf(mavenVersion, props, wagon), props, wagon, id)
}

// mavenTransportPolicy is how Maven repeats a request with transport t to
// the repository with that ID.
func mavenTransportPolicy(t mavenTransport, props, wagon map[string]string, id string) *retryPolicy {
	v := t.version
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	tool := "Maven"
	if v != "" {
		tool += " " + v
	}
	if t.name != "" {
		tool = t.name
	}
	p := &retryPolicy{attempts: 1, tool: tool, hops: true, refuse: t.refuse}
	p.kind = func(int) retryKind { return final }
	if t.refuse != nil {
		return p
	}
	if t.kind == transportWagon {
		p.tool += " (Wagon)"
		pkg := "org.apache.http"
		if before("3.9.0") {
			pkg = wagonShadedHTTPClient
		}
		mavenWagonPolicy(p, wagon, pkg)
		return p
	}
	if t.kind == transportJDK {
		// The JDK's HttpClient sends a request again once, at once, after
		// a connection closed or reset before the answer or a refused one
		// (MultiExchange in JDK 21: ConnectionExpiredException and
		// ConnectException), per hop; it asks no status again, and the
		// transport reads none of the retry options (observed with Maven
		// 4.0.0-rc-5 on JDK 21 and 25: 2 requests for a connection that
		// is always closed, 1 for a 503). The system property
		// jdk.httpclient.disableRetryConnect turns off the re-send after a
		// refused connection, also as a -D option of .mvn/maven.config or
		// MAVEN_ARGS, which Maven makes system properties (observed with
		// rc-5 on JDK 21 through the HttpClient's debug log).
		p.tool += " (JDK transport)"
		p.immediate = 1
		noConnectRetry := jdkNoConnectRetry(wagon)
		p.immediateOn = func(err error) bool {
			f := classifyFailure(err)
			return f == resetFail || f == connectFail && !noConnectRetry
		}
		return p
	}
	// The native transport: resolver 1.9 names its options
	// aether.connector.http.*, resolver 2 (Maven 3.10 and 4)
	// aether.transport.http.*, and the handler's name
	// aether.transport.apache.*.
	prefix, namePrefix := "aether.transport.http.retryHandler.", "aether.transport.apache.retryHandler."
	if before("3.10.0-alpha") {
		prefix, namePrefix = "aether.connector.http.retryHandler.", "aether.connector.http.retryHandler."
	}
	refuse := func(key, why string) *retryPolicy {
		// The option, not its value (see mavenWagonPolicy).
		p.refuse = fmt.Errorf("not sent: %s refuses the repository, as %s %s", p.tool, key, why)
		return p
	}
	// ConfigUtils: the key for the repository, then the one for all; a
	// value that is not a number goes to the next.
	keys := func(prefix, key string) []string {
		if id == "" {
			return []string{prefix + key}
		}
		return []string{prefix + key + "." + id, prefix + key}
	}
	get := func(key string, parse func(string) bool) string {
		for _, k := range keys(prefix, key) {
			if s, ok := props[k]; ok && parse(s) {
				return k
			}
		}
		return ""
	}
	if !before("3.9.3") {
		// Resolver 1.9.13 and later: standard or default, which retry a GET
		// alike.
		for _, k := range keys(namePrefix, "name") {
			if s, ok := props[k]; ok {
				if s != "standard" && s != "default" {
					return refuse(k, "is not standard or default")
				}
				break
			}
		}
	}
	// Resolver 1.9.16 (Maven 3.9.5) and later refuse a negative count,
	// interval or maximum.
	checks := !before("3.9.5")
	count, countKey := 3, ""
	if !before("3.9.1") {
		// Resolver 1.9.4 (Maven 3.9.0) has no option.
		countKey = get("count", func(s string) bool {
			n, ok := javaInteger(s)
			if ok {
				count = n
			}
			return ok
		})
	}
	if count < 0 && checks {
		return refuse(countKey, "is below 0")
	}
	count = max(count, 0)
	p.immediate = count
	p.immediateOn = httpClientRetries(httpClientNotRetried, "org.apache.http")
	if !checks {
		return p
	}
	interval, intervalMax := int64(5000), int64(300000)
	millis := func(d *int64) func(string) bool {
		return func(s string) bool {
			n, err := strconv.ParseInt(s, 10, 64)
			if err == nil {
				*d = n
			}
			return err == nil
		}
	}
	for _, o := range []struct {
		key string
		d   *int64
	}{{"interval", &interval}, {"intervalMax", &intervalMax}} {
		if k := get(o.key, millis(o.d)); *o.d < 0 {
			return refuse(k, "is below 0")
		}
	}
	codes := "429,503"
	if !before("3.10.2") && !(v != "" && version.Compare(v, "4.0.0-alpha") >= 0) {
		codes = "429,502,503,504"
	}
	codesKey := get("serviceUnavailable", func(s string) bool { codes = s; return true })
	set := map[int]bool{}
	// ConfigUtils.parseCommaSeparatedNames: blank entries are skipped, the
	// others are not trimmed.
	for _, c := range strings.Split(codes, ",") {
		if strings.TrimSpace(c) == "" {
			continue
		}
		n, ok := javaInteger(c)
		if !ok {
			return refuse(codesKey, "is not a list of HTTP statuses")
		}
		set[n] = true
	}
	// Resolver 2.0.25 (Maven 3.10.1) and later cut a wait over the maximum;
	// before, and in Maven 4's resolver, the answer is not retried.
	capped := !before("3.10.1") && !(v != "" && version.Compare(v, "4.0.0-alpha") >= 0)
	ms := func(n int64) time.Duration {
		return time.Duration(min(n, math.MaxInt64/int64(time.Millisecond))) * time.Millisecond
	}
	step, most := ms(interval), ms(intervalMax)
	p.attempts = count + 1
	p.kind = statusKinds(set)
	p.httpWait = func(resp *http.Response, now time.Time, n int) (time.Duration, string) {
		wait, ok := mavenRetryAfter(resp, now)
		if !ok {
			wait = clampDuration(float64(step) * float64(n))
		}
		if wait > most {
			if !capped {
				return 0, fmt.Sprintf("not asked again: %s waits at most %v, not %v", p.tool, most, wait.Round(time.Millisecond))
			}
			wait = most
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
