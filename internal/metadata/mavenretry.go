package metadata

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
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
// 3.10.0; an unknown version as the latest. Maven 4.0.0-alpha-9 to rc-5
// ship maven-resolver's JDK transport too, which wins by its priority
// (mavenTransportOf).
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
		policy: mavenTransportPolicy(t, props, wagon, ""),
		forRepo: func(id, url string, query bool) *retryPolicy {
			return mavenTransportPolicy(t.forURL(url, query), props, wagon, id)
		},
		sleep: retrySleep, now: retryNow, jitter: retryJitter,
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
	// transportJDK is maven-resolver's JDK transport (mavenFactories).
	transportJDK
)

// mavenTransport is the transport the Maven of a build reads its
// repositories with. jvmup decides it once per build
// (mavenTransportOf), and for a URL the JDK transport refuses once more
// (forURL); its retries (mavenTransportPolicy), the encoding of what it
// sends (wireFor) and a settings.xml proxy's wait for a 407 follow the
// repository's, and so do a server's Wagon <httpConfiguration> headers
// (settings.wagonReads); the other headers of the servers (mavenSession)
// and the JVM's proxies (mavenJVM) follow the build's.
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
	// classes is the class path Wagon loads the classes its options name
	// from, nil when not known.
	classes *mavenClassPath
	// query, when set, is the transport for a repository whose URL has a
	// query or a fragment, which the JDK transport and the native one from
	// resolver 2.0.18 refuse (forURL, refusesQuery).
	query *mavenTransport
}

// forURL is the transport Maven reads the repository at url with (the
// mirror's URL when a mirror stands in). A transport that refuses a URL
// with a query or a fragment, also an empty one (refusesQuery), leaves
// that repository to the next transport, the others to itself (observed
// with rc-5 through mvn -X: "Using transporter ApacheTransporter" for
// http://host/m2?x=1 and http://host/m2#f (#139); with 3.10.3 and rc-7,
// WagonTransporter (#153)).
//
// query says that the URL had a query the model keeps apart: one of
// credential parameters only (model.Repository.QueryCredentials).
func (t mavenTransport) forURL(url string, query bool) mavenTransport {
	if t.query != nil && (query || strings.ContainsAny(url, "?#")) {
		return *t.query
	}
	return t
}

// mavenTransportOf is the transport of the Maven of that version (""
// if not known, taken as the latest), with the resolver configuration
// props (mavenResolverProperties, with those of the settings profiles
// below them) and the system properties wagon of its JVM (mavenWagonKey);
// classes is its class path, nil when not known (mavenWagonPolicy).
//
// Maven before 3.9 has only Wagon. Maven 3.9 and later register several
// transporter factories (mavenFactories) and read a repository with the
// first that works, in the order of their priorities (maven-resolver's
// PrioritizedComponents and DefaultTransporterProvider, from the sources
// of resolver 1.6.3, 1.9.27, 2.0.13 and 2.0.27):
//
//   - maven.resolver.transport, as it is written, raises one factory to
//     Float.MAX_VALUE through the key aether.priority.<SimpleName>: wagon
//     Wagon, native (and in Maven 4 apache) the native transport, in Maven
//     4 jdk the JDK transport; default, auto or no value raise none. Any
//     other value, also WAGON, " wagon" or an empty value, fails the build
//     before any request ("Unknown resolver transport"; observed with
//     3.9.16, 3.10.3, 4.0.0-rc-5 and rc-7). Maven before 3.9 does not read
//     it.
//   - A factory's priority is the first of aether.priority.<class name>,
//     aether.priority.<SimpleName> and the simple name without Factory that
//     Float.parseFloat reads (javaFloat), else its default. NaN turns the
//     factory off; a tie goes to the one registered first.
//     aether.priority.implicit=true orders them as registered, whatever
//     their priorities.
//   - Wagon is skipped when it cannot load (mavenWagonPolicy), and the next
//     factory reads the repository. With none left, Maven reads no
//     repository ("Cannot access ... using the registered transporter
//     factories").
//
// Observed with 3.9.16, 3.10.3, 4.0.0-rc-5 and rc-7 through mvn -X
// ("Using transporter ... with priority ..."): Wagon above the native
// transport, a key for the full class name above Maven's own MAX_VALUE
// (Infinity, or 3.5e38, which is Infinity as a float), the native
// transport turned off, both off, a tie, implicit order; and a Wagon class
// that is not found, after which 3.9 and 3.10 read with the native
// transport (also its retries, ISO-8859-1 credentials, no
// <httpConfiguration> headers, no JVM proxy and, in 3.9, no query:
// observed with 3.9.11, 3.9.16 and 3.10.3) and 4.0.0-rc-5 with the JDK
// transport. A repository whose URL has a query is then read by no
// transport in 3.10 and rc-7, as their native transport refuses it
// (refusesQuery).
func mavenTransportOf(mavenVersion string, props, wagon map[string]string, classes *mavenClassPath) mavenTransport {
	v := strings.TrimSpace(mavenVersion)
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	maven4 := v != "" && version.Compare(v, "4.0.0-alpha") >= 0
	t := mavenTransport{version: v, classes: classes}
	tool := "Maven"
	if v != "" {
		tool += " " + v
	}
	factories := mavenFactories(v)
	// The priorities Maven's session puts for maven.resolver.transport.
	config := maps.Clone(props)
	if config == nil {
		config = map[string]string{}
	}
	if value, set := props["maven.resolver.transport"]; set && !before("3.9.0") {
		raise := ""
		switch {
		case value == "default" || value == "auto":
		case value == "wagon":
			raise = "WagonTransporterFactory"
		case value == "native" || maven4 && value == "apache":
			raise = simpleName(factories[slices.IndexFunc(factories, func(f mavenFactory) bool { return f.kind == transportNative })].class)
		case maven4 && value == "jdk":
			raise = "JdkTransporterFactory"
		default:
			// The option, not its value (see mavenWagonPolicy).
			names := "wagon, native, auto or default"
			if maven4 {
				names = "wagon, apache, native, jdk, auto or default"
			}
			t.refuse = fmt.Errorf("not sent: %s fails the build, as maven.resolver.transport is not %s", tool, names)
			t.failsBuild = true
			return t
		}
		if raise != "" {
			config["aether.priority."+raise] = "3.4028235E38"
		}
	}
	implicit := strings.EqualFold(config["aether.priority.implicit"], "true")
	type ranked struct {
		mavenFactory
		priority float32
		index    int
	}
	var enabled []ranked
	var off []string
	for i, f := range factories {
		r := ranked{f, f.priority, i}
		if implicit {
			r.priority = float32(-i)
		} else {
			simple := simpleName(f.class)
			for _, k := range []string{f.class, simple, strings.TrimSuffix(simple, "Factory")} {
				if n, ok := javaFloat(config["aether.priority."+k]); ok {
					r.priority = n
					break
				}
			}
		}
		if r.priority != r.priority {
			// NaN
			off = append(off, simpleName(f.class))
			continue
		}
		enabled = append(enabled, r)
	}
	slices.SortStableFunc(enabled, func(a, b ranked) int {
		if c := javaFloatCompare(b.priority, a.priority); c != 0 {
			return c
		}
		return a.index - b.index
	})
	wagonLoads := func() error {
		pkg := "org.apache.http"
		if before("3.9.0") {
			pkg = wagonShadedHTTPClient
		}
		p := &retryPolicy{tool: tool + " (Wagon)"}
		mavenWagonPolicy(p, wagon, pkg, classes)
		return p.refuse
	}
	var wagonFails error
	for i, r := range enabled {
		if r.kind == transportWagon {
			if err := wagonLoads(); err != nil {
				wagonFails = err
				continue
			}
		}
		t.kind = r.kind
		if refusesQuery(r.kind, v) {
			// A URL the transport refuses goes to the next one.
			name := "JDK"
			if r.kind == transportNative {
				name = "native"
			}
			q := t
			q.refuse = fmt.Errorf("not sent: %s has no transport for the repository, as its %s transport refuses a URL with a query or a fragment", tool, name)
			for _, n := range enabled[i+1:] {
				if n.kind == transportWagon && wagonLoads() != nil || refusesQuery(n.kind, v) {
					continue
				}
				q.kind, q.refuse = n.kind, nil
				break
			}
			t.query = &q
		}
		return t
	}
	// Nothing is sent; the kind is the one Maven would have tried first.
	t.kind = factories[0].kind
	if len(enabled) > 0 {
		t.kind = enabled[0].kind
	}
	switch {
	case wagonFails != nil && len(off) == 0:
		t.refuse = wagonFails
	case wagonFails != nil:
		t.refuse = fmt.Errorf("%w, and aether.priority turns off %s", wagonFails, strings.Join(off, " and "))
	default:
		t.refuse = fmt.Errorf("not sent: %s has no transport for the repository, as aether.priority turns off %s", tool, strings.Join(off, " and "))
	}
	return t
}

// refusesQuery reports whether the transport kind of the Maven of version
// v ("" if not known, taken as the latest) refuses a repository URL with a
// query or a fragment, also an empty one, so that Maven reads that
// repository with the next transport (forURL): the JDK transport
// (JdkTransporter in resolver 2.0.0-alpha-3 to 2.0.13, Maven
// 4.0.0-alpha-9 to rc-5), and the native one from resolver 2.0.18
// (HttpTransporterUtils.getBaseUri: "URL must not have fragment or
// query"), which Maven 3.10 (resolver 2.0.24 and later) and Maven 4 from
// rc-6 (2.0.21) ship. Observed through mvn -X with 3.10.3 and rc-7: "did
// not provide Transporter ... URL must not have fragment or query", then
// "Using transporter WagonTransporter" for http://host/m2?x=1, m2?, m2#f
// and m2#, with maven.resolver.transport=native too; and with Wagon that
// cannot load, no transport ("Cannot access ... using the registered
// transporter factories") (#153).
func refusesQuery(kind mavenTransportKind, v string) bool {
	switch kind {
	case transportJDK:
		return true
	case transportNative:
		at := func(than string) bool { return v == "" || version.Compare(v, than) >= 0 }
		return at("3.10.0-alpha") && (!at("4.0.0-alpha") || at("4.0.0-rc-6"))
	}
	return false
}

// simpleName is the simple name of a Java class.
func simpleName(class string) string { return class[strings.LastIndex(class, ".")+1:] }

// mavenFactory is a transporter factory that Maven registers for HTTP: its
// transport, class and default priority.
type mavenFactory struct {
	kind     mavenTransportKind
	class    string
	priority float32
}

// mavenFactories are the transporter factories for HTTP of the Maven of
// that version ("" if not known, taken as the latest), in the order Maven
// registers them, which breaks ties (observed through equal priorities and
// aether.priority.implicit with 3.9.16, 3.10.3, 4.0.0-rc-5 and rc-7):
// Wagon (-1) alone before Maven 3.9; the native transport (5) then Wagon
// in 3.9, 3.10 and Maven 4 from rc-6; maven-resolver's JDK transport (10),
// Wagon, then the native transport in Maven 4.0.0-alpha-9 to rc-5, which
// ship it (rc-6 and later ship none). The native transport is
// HttpTransporterFactory in resolver 1.9 (Maven 3.9) and
// ApacheTransporterFactory in resolver 2.
func mavenFactories(v string) []mavenFactory {
	at := func(than string) bool { return v == "" || version.Compare(v, than) >= 0 }
	wagon := mavenFactory{transportWagon, "org.eclipse.aether.transport.wagon.WagonTransporterFactory", -1}
	native := mavenFactory{transportNative, "org.eclipse.aether.transport.apache.ApacheTransporterFactory", 5}
	switch {
	case !at("3.9.0"):
		return []mavenFactory{wagon}
	case !at("3.10.0-alpha"):
		native.class = "org.eclipse.aether.transport.http.HttpTransporterFactory"
	case v != "" && at("4.0.0-alpha-9") && !at("4.0.0-rc-6"):
		jdk := mavenFactory{transportJDK, "org.eclipse.aether.transport.jdk.JdkTransporterFactory", 10}
		return []mavenFactory{jdk, wagon, native}
	}
	return []mavenFactory{native, wagon}
}

// javaFloat reads a number as Float.parseFloat does: white space (any
// character up to U+0020) around it, a sign, NaN or Infinity, a decimal or
// hexadecimal (0x...p...) number with an optional f, F, d or D after it,
// rounded to a float (a value beyond its range is Infinity).
func javaFloat(s string) (float32, bool) {
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	sign, rest := "", s
	if rest != "" && (rest[0] == '+' || rest[0] == '-') {
		sign, rest = rest[:1], rest[1:]
	}
	switch rest {
	case "NaN":
		return float32(math.NaN()), true
	case "Infinity":
		if sign == "-" {
			return float32(math.Inf(-1)), true
		}
		return float32(math.Inf(1)), true
	}
	if !javaDecimalFloat.MatchString(rest) && !javaHexFloat.MatchString(rest) {
		return 0, false
	}
	rest = strings.TrimRight(rest, "fFdD")
	f, err := strconv.ParseFloat(sign+rest, 32)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return float32(f), true
}

var (
	javaDecimalFloat = regexp.MustCompile(`^([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?[fFdD]?$`)
	javaHexFloat     = regexp.MustCompile(`^0[xX]([0-9a-fA-F]+\.?[0-9a-fA-F]*|\.[0-9a-fA-F]+)[pP][+-]?[0-9]+[fFdD]?$`)
)

// javaFloatCompare orders two floats that are not NaN as Float.compare
// does: -0.0 below 0.0.
func javaFloatCompare(a, b float32) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	case a == 0 && math.Signbit(float64(a)) != math.Signbit(float64(b)):
		if math.Signbit(float64(a)) {
			return -1
		}
		return 1
	}
	return 0
}

// mavenWagonKey selects the system properties Maven's transports read
// from its JVM: Wagon's maven.wagon.*, and the JDK's
// jdk.httpclient.disableRetryConnect for the JDK transport
// (jdkNoConnectRetry).
func mavenWagonKey(k string) bool {
	return strings.HasPrefix(k, "maven.wagon.") || k == jdkDisableRetryConnect || k == jdkRetryLimit
}

// jdkDisableRetryConnect is the system property that keeps the JDK's
// HttpClient from sending a request again after a refused connection.
const jdkDisableRetryConnect = "jdk.httpclient.disableRetryConnect"

// jdkRetryLimit is the system property that sets how many attempts the
// JDK's HttpClient makes for one request (jdkAttempts).
const jdkRetryLimit = "jdk.httpclient.redirects.retrylimit"

// jdkAttempts is how many attempts the JDK's HttpClient, in a JVM with the
// system properties props, makes for one request (one send): its
// redirects, its answers to a 401 or a 407 and its re-sends (jdkResends)
// count together, and the attempt after the last fails with "Too many
// retries" without a request; it follows a redirect only while the
// redirects so far are fewer than this, one less. Both limits are
// jdk.httpclient.redirects.retrylimit, read as Integer.decode reads it
// (from the system properties, else conf/net.properties), 5 by default
// (MultiExchange.max_attempts and RedirectFilter.max_redirects in JDK 21
// and 25). Observed with Maven 4.0.0-rc-5 on JDK 21 through a logging
// server: 3 redirects then a 401 get their 5th request, with Basic; 4
// redirects then a 401 fail with "Too many retries" before a 6th; with
// the limit at 3, 1 redirect then a 401 get their 3rd, 2 fail (#153).
func jdkAttempts(props map[string]string) int {
	if n, ok := javaDecode(props[jdkRetryLimit]); ok {
		return n
	}
	return 5
}

// jdkResends sets p to the re-sends at once of the JDK's HttpClient, for
// a JVM with the system properties props (PlainHttpConnection and
// MultiExchange in JDK 21 and 25): a request is sent once more after a
// connection closed or reset before the answer or a refused one
// (ConnectionExpiredException, ConnectException), per hop, and each
// connection it opens is connected once more after it was refused, so a
// refused connection is tried 4 times (observed with JDK 21.0.13 and 25
// through the HttpClient's debug log: "Retrying connect after 1
// attempts", then "retrying ... due to: java.net.ConnectException", then
// the connect again). jdk.httpclient.disableRetryConnect (jdkNoConnectRetry)
// turns off both for a refused connection: it is tried once.
func jdkResends(p *retryPolicy, props map[string]string) {
	noConnectRetry := jdkNoConnectRetry(props)
	p.immediate = 1
	p.connectAgain = !noConnectRetry
	p.immediateOn = func(err error) bool {
		f := classifyFailure(err)
		return f == resetFail || f == connectFail && !noConnectRetry
	}
}

// jdkNoConnectRetry reports whether the JVM system properties props turn
// off the JDK HttpClient's re-send after a refused connection:
// jdk.httpclient.disableRetryConnect empty or true, in any case
// (MultiExchange.disableRetryConnect in JDK 21 and 25).
func jdkNoConnectRetry(props map[string]string) bool {
	v, ok := props[jdkDisableRetryConnect]
	return ok && (v == "" || strings.EqualFold(v, "true"))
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

// mavenWagonPolicy sets p to Wagon's retries, from its system properties
// (AbstractHttpClientWagon in Wagon 3.5.3): pkg is where the HttpClient
// classes it loads are, classes the class path it loads them from (nil
// when not known).
//
// Wagon fails to load when a class its options name cannot be loaded from
// that class path (Maven 3.9 and 3.10 then read with the next transport,
// Maven 3.8 reads no repository): the retry handler and the status
// strategy must be classes of Maven's own jars (lib, lib/ext, and the
// like: newMavenClassPath), as Wagon creates and casts them, while a
// nonRetryableClasses entry may also be a class of the JDK. Observed with
// Maven 3.9.16: a name with a slash, a class that is not there and
// java.lang.String as the handler or the strategy, and a missing class
// among nonRetryableClasses, make it read with the native transport; a
// handler class in a jar of lib/ext, and java.io.IOException,
// java.net.http.HttpTimeoutException or java.sql.SQLException among
// nonRetryableClasses, keep Wagon. The handler and the strategy must also
// be public, neither abstract nor an interface, with a public constructor
// without arguments, and of the right type (mavenClassPath.creates); a
// nonRetryableClasses entry outside Maven's jars must be a class of the
// JDK Maven runs on (its lib/modules, or the jars of Java 8's lib and
// lib/ext: jdkClasses), or, when that is not known, in a package of the
// JDK; a file that is not a class file does not load (mavenClassPath.defines) (observed with Maven 3.10.3: a class of Maven's jars
// that is not a handler, or is abstract, or is the strategy, as the
// handler, and javax.net.ssl.Missing or javax.Missing among
// nonRetryableClasses, make it read with the native transport;
// javax.net.ssl.SSLException and java.lang.String there keep Wagon).
func mavenWagonPolicy(p *retryPolicy, wagon map[string]string, pkg string, classes *mavenClassPath) {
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
	// creates reports whether Wagon can create the class as iface (the
	// handler, the strategy: mavenClassPath.creates); loads whether it can
	// load it as any class, of Maven's jars or the JDK's
	// (nonRetryableClasses). A class path jvmup does not know, or a
	// class it cannot follow, is taken as the user's.
	creates := func(name, iface string) bool {
		if !javaBinaryName(name) || wagonRelocated(name, pkg) {
			return false
		}
		ok, known := classes.creates(name, pkg+"."+iface)
		return ok || !known
	}
	loads := func(name string) bool {
		if !javaBinaryName(name) || wagonRelocated(name, pkg) {
			return false
		}
		found, known := classes.has(name)
		if found {
			return classes.defines(name)
		}
		if !known {
			return true
		}
		inJDK, jdkKnown := classes.inJDK(name)
		return inJDK || !jdkKnown && jdkPackage(name)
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
				if !loads(n) {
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
		if !creates(handler, "client.HttpRequestRetryHandler") {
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
	case !creates(s, "client.ServiceUnavailableRetryStrategy"):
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
	return mavenTransportPolicy(mavenTransportOf(mavenVersion, props, wagon, nil), props, wagon, id)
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
		mavenWagonPolicy(p, wagon, pkg, t.classes)
		return p
	}
	if t.kind == transportJDK {
		// The JDK's HttpClient sends a request again at once after a
		// connection closed, reset or refused (jdkResends), per hop; it
		// asks no status again, and the transport reads none of the retry
		// options (observed with Maven 4.0.0-rc-5 on JDK 21 and 25: 2
		// requests for a connection that is always closed, 1 for a 503).
		// The system property jdk.httpclient.disableRetryConnect turns off
		// the re-sends after a refused connection, also as a -D option of
		// .mvn/maven.config or MAVEN_ARGS, which Maven makes system
		// properties (observed with rc-5 on JDK 21 through the
		// HttpClient's debug log).
		p.tool += " (JDK transport)"
		jdkResends(p, wagon)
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
