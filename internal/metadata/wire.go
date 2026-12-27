package metadata

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// charset is how a build tool turns the characters of credentials into the
// bytes it sends.
type charset int

const (
	// utf8Bytes sends the string as it is: UTF-8.
	utf8Bytes charset = iota
	// latin1Bytes sends ISO-8859-1: a character above U+00FF becomes '?'
	// (Java's String.getBytes and Charset.encode).
	latin1Bytes
	// asciiBytes sends US-ASCII: a character above U+007F becomes '?'.
	asciiBytes
	// httpcoreBytes is how Apache HttpCore 4.4.12 and later write a header
	// line without a charset (ByteArrayBuffer.append): U+0080 to U+009F and
	// characters above U+00FF become '?', the others their byte.
	httpcoreBytes
	// jdkBytes is how the JDK's java.net.http.HttpClient sends a header
	// value: over HTTP/1.1 a character above U+007F becomes '?' (US-ASCII),
	// over HTTP/2 it is the ISO-8859-1 byte (HPACK); a character above
	// U+00FF fails the request.
	jdkBytes
)

// wire says how a build tool encodes Basic authentication and header
// values, so that jvmup sends the bytes the build sends: a password the
// tool mangles fails in jvmup as it fails in the build. Each choice was
// observed on the wire or read in the tool's source; see
// docs/repositories-and-credentials.md.
type wire struct {
	tool          string // the tool's name, for messages
	basic, header charset
	// proxy is how the tool encodes the credentials of an HTTP proxy
	// (Proxy-Authorization).
	proxy charset
	// challenge and proxyChallenge say that Basic authentication to the
	// repository and to the proxy follows the server's challenge: sent as
	// ISO-8859-1, as UTF-8 when the 401 (407) challenge has
	// charset="UTF-8", as the JDK's Authenticator and sbt's Ivy do.
	challenge, proxyChallenge bool
	// proxyOnce says that a settings.xml proxy's credentials wait for
	// its first Basic 407 (challengeOnce): Maven's native transport.
	proxyOnce bool
	// mavenQuery is the wire of a repository whose URL Maven's transport
	// refuses (mavenTransport.forURL), nil when there is none.
	mavenQuery *wire
	// proxyHeld says that the proxy's credentials wait for a Basic 407:
	// the first request goes without them.
	proxyHeld bool
	// reader is how the tool reads the challenges of a 401 and a 407
	// (asksForBasic).
	reader challengeReader
	// proxyDisabled are the schemes HttpURLConnection does not answer the
	// proxy of a 407 with (proxyDef.disabledSchemes; forProxy).
	proxyDisabled []string
	// authPref is the scheme HttpURLConnection answers first when it is
	// offered (-Dhttp.auth.preference; jdkAuthPreference), "" for none.
	authPref string
	// userinfo is how the tool sends a user and password written into
	// the repository URL; userinfoFirst says that they win over the
	// credentials configured for the repository.
	userinfo      userinfoMode
	userinfoFirst bool
	// serverHeaders says that the <httpHeaders> of a settings.xml server
	// go with every request, also next to the URL's user and password,
	// which go when the server has no username, and never when a header is
	// Authorization (Client.getOnce): Maven, the Clojure CLI and JBang
	// (#233).
	serverHeaders bool
	// userinfoAfterBasic holds the userinfo back until a 401 with a Basic
	// challenge.
	userinfoAfterBasic bool
	// locationAfterBasic says that the userinfo of a redirect's Location
	// goes, as Apache HttpClient 4.5 sends it, only after a 401 with a
	// Basic challenge from the scheme, host and port that Location names
	// (locationUserinfo); without it, the tool never sends it.
	locationAfterBasic bool
	// locationAfterOwn says that this userinfo also goes after a 401 to the
	// repository's own credentials, which stayed on the redirect that named
	// it (Maven, Gradle, Leiningen, the Clojure CLI and JBang) (#187, #221).
	locationAfterOwn bool
	// ownBeforeLocation says that the repository's own credentials, held
	// until a 401, answer the first one after a redirect to the
	// repository's own scheme, host and port, not the userinfo of its
	// Location (Client.getOnce): Maven 3.10, Maven 4 from rc-7 and JBang
	// (#187, #226).
	ownBeforeLocation bool
	// location is how the tool's client reads a redirect's Location
	// (locationReader), and locationKept how long it keeps what a
	// Location's userinfo gave (locationKeep) (#161).
	location     locationReader
	locationKept locationKeep
	// locationAlways: the JDK's HttpClient that reads the Location
	// (locationJDK) follows it with Redirect.ALWAYS, from https to http
	// too (jdkClientStops) (#176).
	locationAlways bool
	// preemptiveAuth: Maven's native transport sends the repository's
	// credentials with the first request and puts the host in its
	// AuthCache (forRepo) (#176).
	preemptiveAuth bool
	// prefersDigest says that credentials held for a Basic 401 go as
	// Digest authentication, which jvmup cannot send, when the 401 also
	// has a Digest challenge Apache HttpClient 4.5 answers (Client.getOnce):
	// Gradle, Leiningen, the Clojure CLI and JBang.
	prefersDigest bool
	// configuredAfterBasic holds the username and password configured for
	// the repository (Leiningen's :username and :password, a settings.xml
	// server; Maven 3.9 and later: forRepo) back until a 401 that asks for
	// Basic authentication, with
	// the server's headers on the request that waits for it
	// (server.headersFirst); JVMUP_REPO_<ID>_* still go with the first
	// request (Client.getOnce).
	configuredAfterBasic bool
	// keepsAnswer says that once a 401 of the repository was answered with
	// Basic authentication, the tool sends it at once with each later
	// request to that repository, until one is refused (Client.getOnce):
	// the Clojure CLI, JBang and Maven 3.9 and later (forRepo); Gradle for
	// a repository with credentials of its own.
	keepsAnswer bool
	// answerByHost keeps that answer for every repository on the same
	// scheme, host and port (Maven 3.9, and 4 before rc-6).
	answerByHost bool
	// maven holds the resolver configuration of a Maven 3.9 or later
	// build, whose encoding depends on the repository (forRepo).
	maven *mavenWire
	// query is where the tool puts the query of a repository URL.
	query queryMode
	// maxRedirects, when limitsRedirects is set, is how many redirects the
	// tool follows for one request at most; the next fails it. Unset,
	// jvmup follows 9.
	maxRedirects    int
	limitsRedirects bool
	// wagonAuth says that the tool is Maven's Wagon, whose Apache
	// HttpClient answers a 401 that asks for Basic authentication and
	// sends no Basic authentication before it, for each file (its
	// credentials only with a username and a password), unless the
	// server's <httpConfiguration> asks for usePreemptive
	// (server.wagonPreemptive) (#167).
	wagonAuth bool
	// redirects is the redirect mode of maven-resolver's native transport
	// for the repository, noDowngrade that it does not follow a redirect
	// from https to another scheme, and refuse why it reads no repository
	// at all (resolverRedirects) (#167).
	redirects   redirectMode
	noDowngrade bool
	refuse      error
	// jbang: JBang reads the repository (model.ClientJBang), which does
	// not follow a redirect from https to another scheme (forRepository)
	// (#181).
	jbang bool
}

// redirectMode is which redirects maven-resolver follows
// (ConfigurationProperties.RedirectMode).
type redirectMode int

const (
	redirectAny redirectMode = iota
	redirectNone
	redirectSameAuthority
)

// challengeReader is how a tool reads the challenges of a 401 or a 407
// for Basic authentication.
type challengeReader int

const (
	// readStrict: the first Basic challenge, well formed, as RFC 9110
	// writes it (firstBasic).
	readStrict challengeReader = iota
	// readHTTPClient: Apache HttpClient 4.5 (Maven's native transport,
	// maven-resolver's Apache transport, Gradle): a header field whose
	// text up to its first white space is Basic, malformed or not
	// (httpClientChallenges; AuthenticationStrategyImpl.getChallenges in
	// 4.5.14). Observed with Maven 3.10.3 through a logging proxy:
	// Basic realm="p (no end quote) and a parameter twice are answered,
	// Negotiate, Basic realm="p" and Basic="x" are not.
	readHTTPClient
	// readJDK: the JDK's HttpClient (jdkBasic).
	readJDK
	// readURLConnection: the JDK's HttpURLConnection (urlConnChallenges):
	// Ivy over the JDK and coursier's proxy Authenticator.
	readURLConnection
)

// queryMode is where a tool puts the query of a repository URL
// (https://host/m2?x=1) in the URLs it asks for below that repository.
type queryMode int

const (
	// queryAfterPath keeps it at the end: https://host/m2/g/a/file?x=1.
	// Not observed with a tool; what net/url's JoinPath gives, and what
	// jvmup sends for a tool not measured.
	queryAfterPath queryMode = iota
	// queryDropped leaves it out: https://host/m2/g/a/file.
	queryDropped
	// queryBeforePath appends the path to the URL as text, so the path
	// lands in the query: https://host/m2?x=1/g/a/file.
	queryBeforePath
)

// under is the URL of parts below repository URL u, whose query is query
// (u's own or what the build wrote, model.Credential.Query), as the tool
// asks for it; dir ends it with a slash, for a directory listing.
func (w wire) under(u *url.URL, query string, dir bool, parts ...string) *url.URL {
	v := u.JoinPath(parts...)
	v.RawQuery = query
	wagon := w.query == queryBeforePath && w.tool == toolName("maven")
	if wagon && u.Fragment != "" {
		// The path goes after the fragment, which is not sent: Wagon asks
		// the repository's URL itself (observed with Maven 3.10.3) (#153).
		return &url.URL{Scheme: u.Scheme, User: u.User, Host: u.Host, Path: u.Path, RawPath: u.RawPath, RawQuery: query, ForceQuery: u.ForceQuery}
	}
	if w.query == queryBeforePath && (query != "" || wagon && u.ForceQuery) {
		// Wagon's empty query (m2?) takes the path too (#153).
		// The userinfo stays for getOnce, which sends it as the tool does.
		v = &url.URL{Scheme: u.Scheme, User: u.User, Host: u.Host, Path: u.Path, RawPath: u.RawPath}
		escaped := make([]string, len(parts))
		for i, p := range parts {
			escaped[i] = url.PathEscape(p)
		}
		v.RawQuery = query + "/" + strings.Join(escaped, "/")
		if dir {
			v.RawQuery += "/"
		}
		return v
	}
	if w.query == queryDropped {
		// An empty query (m2?) goes too.
		v.RawQuery, v.ForceQuery = "", false
	}
	if dir {
		v.Path = strings.TrimRight(v.Path, "/") + "/"
		if v.RawPath != "" {
			v.RawPath = strings.TrimRight(v.RawPath, "/") + "/"
		}
	}
	return v
}

// userinfoMode is how a tool sends the userinfo of a repository URL.
type userinfoMode int

const (
	// userinfoDecoded sends it percent-decoded, as Basic authentication
	// in the tool's charset; net/http does the same.
	userinfoDecoded userinfoMode = iota
	// userinfoRaw sends it as written, percent escapes and all.
	userinfoRaw
	// userinfoNone does not send it.
	userinfoNone
)

// wireOptions is what the build tells about its HTTP client beyond the
// tool and its version.
type wireOptions struct {
	// maven are the resolver configuration properties of a Maven build
	// (mavenResolverProperties), mavenTransport the transport they make
	// it read repositories with (mavenTransportOf).
	maven          map[string]string
	mavenTransport mavenTransport
	// bazelResolver is the resolver of a Bazel build: coursier, maven or
	// gradle.
	bazelResolver string
	// authPref is the -Dhttp.auth.preference of the JVM whose
	// HttpURLConnection reads the challenges (settings.authPref).
	authPref string
	// otherClient: JeKa resolves with its Ivy engine, or
	// rules_jvm_external's maven resolver is before 7.1, whose client is
	// not the JDK's HttpClient (#167).
	otherClient bool
}

// wireFor returns the encoding of the tool at this version ("" if not
// known). Other tools send UTF-8: coursier (sbt, Mill, scala-cli, bleep,
// Pants), bld and Amper encode Basic authentication as UTF-8, and Bazel and
// Please send the bytes of the file as they are.
func wireFor(tool, toolVersion string, o wireOptions) wire {
	w := wire{tool: toolName(tool), authPref: o.authPref}
	switch tool {
	case "gradle":
		// Apache HttpClient 4's BasicScheme with no charset: US-ASCII
		// (observed with Gradle 8.5 and 9.9.4), also for the proxy and for
		// userinfo, which wins over the repository's credentials; a
		// challenge's charset is ignored (observed with 9.9.4).
		w.basic, w.header, w.proxy = asciiBytes, httpcoreBytes, asciiBytes
		// The proxy's credentials wait for its 407, read as Apache
		// HttpClient 4.5 reads it (observed with Gradle 9.9.4 through a
		// logging proxy: the first request goes without them, Basic
		// realm="p with no end quote is answered, Negotiate, Basic realm="p"
		// in one header is not).
		w.proxyHeld, w.reader = true, readHTTPClient
		w.userinfoFirst = true
		// Apache HttpClient answers a 401 with the userinfo; Gradle's
		// preemptive authentication sends it at once only with a
		// BasicAuthentication (Client.getOnce; observed with Gradle 8.5 and
		// 9.9.4).
		w.userinfoAfterBasic = true
		// A 401 with a Basic and a Digest challenge, in either order, is
		// answered with Digest, unless HttpClient cannot answer that one
		// (no nonce: Basic then; observed with Gradle 9.9.4).
		w.prefersDigest = true
		// Gradle leaves the query out (observed with 9.9.4).
		w.query = queryDropped
		// A Location's userinfo: after a Basic 401 (observed with 9.9.4),
		// and again after any later one from that host for the
		// repository's lookups.
		w.locationAfterBasic, w.location, w.locationKept = true, locationHTTPClient, keptForRepository
		// Also after a 401 to the repository's own credentials (observed
		// with 9.9.4) (#221).
		w.locationAfterOwn = true
		// It follows 10 redirects, and fails on the eleventh (observed
		// with 9.9.4 through a logging server) (#153).
		w.maxRedirects, w.limitsRedirects = 10, true
	case "maven":
		// A Location's userinfo: after a Basic 401, over Wagon and the
		// native transport (observed with 3.8.8 and 3.10.3), and the
		// Location read by Apache HttpClient.
		w.locationAfterBasic, w.location = true, locationHTTPClient
		// After a 401 to the server's credentials on a redirect to the
		// repository's own host too: Apache HttpClient then picks from its
		// credentials provider again, where the userinfo took their place
		// (observed with 3.8.8, 3.9.11, 3.9.11 over Wagon, 3.10.2 and
		// 3.10.3) (#187), and Maven 4 over its native transport (observed
		// with 4.0.0-rc-7 and rc-6, and with rc-5, whose default is the JDK
		// transport, with maven.resolver.transport=apache) (#221, #226).
		native4 := version.Compare(toolVersion, "4.0.0-rc-6") >= 0 ||
			nativeByHost(toolVersion) && o.mavenTransport.kind == transportNative
		w.locationAfterOwn = toolVersion == "" || version.Compare(toolVersion, "4.0.0-alpha-1") < 0 || native4
		// The URL's user and password win over a settings.xml server's in
		// the native transport of Maven 3.9 (observed with 3.9.0, 3.9.9 and
		// 3.9.16) (#233) and of Maven 4 before rc-7 (observed with
		// 4.0.0-alpha-3 to rc-6, with maven.resolver.transport=apache for
		// alpha-9 to rc-5), with and without preemptiveAuth, also
		// for a mirror's URL. The server's go in 3.10 and rc-7, over Wagon
		// and the JDK transport, and in alpha-2 (observed) (#230).
		w.userinfoFirst = o.mavenTransport.kind == transportNative &&
			(resolver19(toolVersion) || nativeByHost(toolVersion) || toolVersion != "" && version.Compare(toolVersion, "4.0.0-rc-6") == 0)
		w.serverHeaders = true
		// Wagon (Maven 3.8, 3.9 with maven.resolver.transport=wagon, and
		// Maven 3.10 and 4.0.0-rc-7 for a URL their native transport
		// refuses: refusesQuery) appends the path to the URL as text;
		// Maven 3.9's own transport leaves the query out (observed with
		// 3.8.8, 3.9.9, 3.9.11, 3.9.12, 3.9.16, 3.10.2, 3.10.3 and rc-7).
		switch {
		case toolVersion != "" && version.Compare(toolVersion, "4.0.0-alpha-9") >= 0 && version.Compare(toolVersion, "4.0.0-rc-6") < 0 &&
			o.mavenTransport.kind == transportNative:
			// The native transport of Maven 4 up to rc-5 leaves it out
			// (resolver 2.0.13's UriUtils.resolve; observed with rc-5 for a
			// URL its JDK transport refuses) (#139).
			w.query = queryDropped
		case o.mavenTransport.kind == transportWagon:
			w.query = queryBeforePath
		case toolVersion == "" || version.Compare(toolVersion, "4.0.0-alpha-1") >= 0:
		case version.Compare(toolVersion, "3.9.0") < 0 || version.Compare(toolVersion, "3.10.0") >= 0:
			w.query = queryBeforePath
		default:
			w.query = queryDropped
		}
		w.basic, w.header, w.proxy = latin1Bytes, httpcoreBytes, latin1Bytes
		// Apache HttpClient follows 50 redirects for Wagon and for the
		// native transport before maven-resolver 1.9.23 (Maven 3.9.10),
		// which sets 5 (maxRedirects, forRepo); the next fails the
		// request ("Maximum redirects (50) exceeded"; observed with
		// 3.8.8, 3.9.9, 3.9.16, 3.10.3 and 4.0.0-rc-7, also with
		// maven.resolver.transport=wagon, through a logging server). The
		// JDK transport is the JDK's (jdkAttempts) (#153).
		switch o.mavenTransport.kind {
		case transportWagon:
			w.maxRedirects, w.limitsRedirects = 50, true
		case transportNative:
			w.maxRedirects, w.limitsRedirects = 5, true
			if toolVersion != "" && version.Compare(toolVersion, "3.9.10") < 0 {
				w.maxRedirects = 50
			}
		}
		if toolVersion != "" && version.Compare(toolVersion, "3.9.0") < 0 {
			// Maven 3.8 (Wagon): UTF-8 to the repository, US-ASCII to the
			// proxy, userinfo as written (observed with 3.8.8), after a 401
			// that its Apache HttpClient reads as asking for Basic.
			w.basic, w.proxy, w.userinfo = utf8Bytes, asciiBytes, userinfoRaw
			w.wagonAuth, w.reader = true, readHTTPClient
		} else {
			// Maven 3.9 and later: maven-resolver's credentialEncoding,
			// ISO-8859-1 by default (observed with 3.9.11 and 3.10.3), and
			// its options per repository (forRepo).
			w.maven = &mavenWire{version: toolVersion, props: o.maven, wagon: o.mavenTransport.kind == transportWagon,
				jdk: o.mavenTransport.kind == transportJDK}
			// Its native transport's Apache HttpClient reads the
			// challenges of a proxy that waits for them, and sends a
			// settings.xml proxy's credentials once the proxy asked.
			w.reader = readHTTPClient
			w.proxyOnce = o.mavenTransport.kind == transportNative
			// Its AuthCache sends a Location's userinfo at once where one
			// was accepted: for the whole build in 3.9, per repository in
			// 3.10 (observed with 3.9.11 and 3.10.3) and Maven 4 (observed
			// with 4.0.0-rc-7) (#221).
			switch {
			case toolVersion != "" && version.Compare(toolVersion, "3.10.0") < 0:
				w.locationKept = cachedForBuild
			case nativeByHost(toolVersion):
				if native4 {
					w.locationKept = cachedForBuild
				}
			case w.locationAfterOwn:
				w.locationKept = cachedForRepository
				// Maven 4.0.0-rc-6 (resolver 2.0.21) sends the Location's
				// userinfo, as 3.9 does (observed) (#226).
				w.ownBeforeLocation = toolVersion == "" || version.Compare(toolVersion, "4.0.0-alpha-1") < 0 || version.Compare(toolVersion, "4.0.0-rc-7") >= 0
			}
			if w.maven.jdk {
				// Maven 4's JDK transport (4.0.0-alpha-9 to rc-5): the
				// JDK's HttpClient answers a 401 and a 407 in ISO-8859-1,
				// or UTF-8 when the Basic challenge asks for it, whatever
				// credentialEncoding says, and sends a header's é as ?
				// over HTTP/1.1 (observed with rc-5 on JDK 21 through a
				// logging server and proxy).
				w.header = jdkBytes
				w.challenge, w.proxyChallenge, w.proxyHeld, w.reader = true, true, true, readJDK
				// It reads a Location itself too, and follows 4 redirects,
				// none from https to http (Redirect.NORMAL; Maven fails on
				// the 3xx it then gets: observed with rc-5 on JDK 21, a
				// chain of redirects ended at the fifth request with HTTP
				// 302) (jdkClientStops) (#139).
				w.locationAfterBasic, w.location = false, locationJDK
				// It never sends a repository URL's userinfo, also not
				// after a 401 (observed with rc-5 on JDK 21) (#139).
				w.userinfo = userinfoNone
			}
			if q := o.mavenTransport.query; q != nil {
				// A repository the transport refuses (forURL).
				o.mavenTransport = *q
				qw := wireFor(tool, toolVersion, o)
				w.mavenQuery = &qw
			}
		}
	case "sbt":
		// coursier and Ivy both leave userinfo out (observed with sbt
		// 1.11.7). Ivy (useCoursier := false) waits for the challenge and
		// answers ISO-8859-1, or UTF-8 when the challenge asks for it
		// (observed with 1.11.7): the exporter marks those repositories
		// (forRepository).
		w.userinfo = userinfoNone
		// Both append the path to the URL as text (observed with 1.9.9).
		w.query = queryBeforePath
	case "bazel":
		// Bazel and rules_jvm_external 6.7 send userinfo as written.
		w.userinfo = userinfoRaw
		switch o.bazelResolver {
		case "gradle":
			// Gradle's US-ASCII, whatever the challenge's charset (observed
			// with the gradle resolver of 7.2: é goes as ? to the
			// repository after its 401 and to the proxy after its 407).
			w.basic, w.header, w.proxy, w.proxyHeld = asciiBytes, httpcoreBytes, asciiBytes, true
			// Gradle's Apache HttpClient reads the challenges, and sends a
			// Location's userinfo as for Gradle (not measured).
			w.reader = readHTTPClient
			w.locationAfterBasic, w.location, w.locationKept = true, locationHTTPClient, keptForRepository
		case "maven":
			// The JDK's HttpClient (from 7.1): after a 401 or 407,
			// ISO-8859-1, or UTF-8 when the Basic challenge asks for it
			// (observed with 7.2).
			w.basic, w.header, w.proxy = latin1Bytes, httpcoreBytes, latin1Bytes
			w.challenge, w.proxyChallenge, w.proxyHeld, w.reader = true, true, true, readJDK
			// It reads a Location as the JDK's HttpClient does, with
			// Redirect.ALWAYS (HttpDownloader) (#176).
			w.location, w.locationAlways = locationJDK, true
			if o.otherClient {
				// maven-resolver's transport over Apache HttpClient.
				w.location, w.locationAlways = locationHTTPClient, false
			}
		default:
			// coursier's proxy Authenticator, as Mill's.
			w.proxy, w.proxyChallenge, w.reader = latin1Bytes, true, readURLConnection
		}
	case "mill", "scala-cli", "pants":
		if tool == "mill" {
			// coursier appends the path to the URL as text (observed with
			// Mill 1.4.1).
			w.query = queryBeforePath
		}
		// coursier's proxy Authenticator: the JDK's Basic authentication
		// (observed with Mill 1.4.1 and scala-cli 1.19.0). They send userinfo
		// as written: the exporters of Mill and scala-cli turn it into
		// credentials, so only a model read with --model gets here with
		// theirs. Pants gives coursier's launcher the URL as -r
		// (coursier_setup.py in 2.33.2 and 2.34.0), which reads it as
		// scala-cli's coursier does (PlatformRepositoryParser in 2.1.24)
		// (#279).
		w.proxy, w.proxyChallenge, w.reader = latin1Bytes, true, readURLConnection
		w.userinfo = userinfoRaw
	case "bleep", "amper", "bld", "buck2":
		// They leave userinfo out (#279): bleep makes coursier's repository
		// itself, with the login of its own configuration only (1.0.0-RC2);
		// the JDK's HttpClient (Amper 0.10.0) and HttpURLConnection (bld
		// 3.0.1) send none of a URL's (observed with JDK 21), and neither
		// does hyper 1.13.1 (Buck2 of 2026-12-26; observed).
		w.userinfo = userinfoNone
	case "please":
		// Go's net/http sends it with the first request, percent-decoded, in
		// UTF-8 (observed), and Please's remote_file, which maven_jar uses,
		// leaves it in the URL (17.37.1, java-rules 0.4.5) (#279).
		w.userinfo = userinfoDecoded
	case "leiningen", "clojure", "scripts":
		// maven-resolver's Apache transport (Leiningen 2.13.1, tools.deps
		// 0.33, JBang 0.145.0, Kotlin scripts): ISO-8859-1 after the 401,
		// whatever the challenge's charset (observed); userinfo decoded.
		// Leiningen's userinfo wins over the repository's :username and
		// :password, and the Clojure CLI's over a settings.xml server,
		// while JBang sends the server's (observed with Leiningen 2.13.1,
		// Clojure CLI 1.12.8.1686 and JBang 0.145.0).
		// Ivy (Groovy Grape) is the exporter's to mark (forRepository).
		// Their proxies' credentials go in ISO-8859-1 too (observed with
		// JBang 0.145.0, Kotlin 2.5.0 and the Clojure CLI 1.12.8.1686
		// through settings.xml proxies, Leiningen 2.13.1 through
		// http_proxy: € goes as ?) (#142, #158).
		w.basic, w.header, w.proxy = latin1Bytes, httpcoreBytes, latin1Bytes
		w.userinfoFirst = tool != "scripts"
		// Observed with the Clojure CLI 1.12.8.1686 and JBang 0.145.0
		// (#233).
		w.serverHeaders = tool != "leiningen"
		// The userinfo goes only after a 401 with a Basic challenge
		// (observed with the same versions): Apache HttpClient answers a
		// challenge, and the repository is asked without first.
		w.userinfoAfterBasic = true
		w.reader = readHTTPClient
		// The same Apache HttpClient as Maven's native transport: a
		// Location and its userinfo as Maven reads and sends them, within
		// the lookup, also after a 401 to the repository's own credentials
		// (observed with Leiningen 2.13.1, the Clojure CLI 1.12.8.1686 and
		// JBang 0.145.0) (#221).
		w.locationAfterBasic, w.location, w.locationAfterOwn = true, locationHTTPClient, true
		// As Gradle's, their HttpClient answers a 401 with a Basic and a
		// Digest challenge, in either order or with Digest first in one
		// field, with Digest, and with Basic when the Digest challenge has
		// no nonce (observed with Leiningen 2.13.1, Clojure CLI 1.12.8.1686
		// and JBang 0.145.0 through a logging server, for the URL's user
		// and password and for :username and :password or a settings.xml
		// server; Kotlin scripts, which use the same maven-resolver
		// transport, from its source).
		w.prefersDigest = true
		// Leiningen's :username and :password and a settings.xml server's
		// username and password wait for that 401 too, the server's
		// <httpHeaders> going with the first request; a 403, a 404 or a
		// 401 without a Basic challenge gets none of them (observed with
		// Leiningen 2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0
		// through a logging server) (#175).
		w.configuredAfterBasic = true
		// The Clojure CLI and JBang (maven-resolver's HTTP transport) keep
		// a Basic answer for the later requests to the repository, other
		// files and maven-metadata.xml alike, not for another repository
		// on the same host and port; Leiningen's Wagon asks each file
		// anew, sending it at once only for the file's checksum, which
		// jvmup does not ask for (observed with the same versions, for
		// the URL's user and password and for configured credentials).
		// Kotlin scripts 2.5.0 keep it within one resolution: each
		// @file:DependsOn waits for a 401 again (observed); jvmup cannot
		// tell their repositories from JBang's and keeps it (#175).
		w.keepsAnswer = tool != "leiningen"
		w.resolverRedirects()
	case "ant":
		// The Maven Resolver Ant Tasks: ISO-8859-1, and a Location and its
		// userinfo as Maven's Apache HttpClient reads and sends them, within
		// the lookup (not measured). Ivy's repositories are marked by the
		// exporter (forRepository).
		w.basic, w.header = latin1Bytes, httpcoreBytes
		w.locationAfterBasic, w.location = true, locationHTTPClient
		w.resolverRedirects()
	case "jeka":
		// JeKa encodes Basic authentication as UTF-8 itself (observed with
		// 0.11.79) and sends headers through the JDK's HttpClient, whose
		// reading of a Location its native engine has (#176).
		w.basic, w.header = utf8Bytes, jdkBytes
		w.location = locationJDK
		// None of a URL's userinfo (observed with 0.11.79).
		w.userinfo = userinfoNone
		if o.otherClient {
			// Its Ivy engine, over HttpURLConnection.
			w.location = locationURLConnection
		}
	}
	return w
}

// resolverRedirects sets the redirect limit of the maven-resolver these
// tools read Maven repositories with: 5, its maxRedirects by default, from
// resolver 1.9.23 (from the sources of resolver 1.9.27 and 2.0.21 to
// 2.0.27, and the versions the tools bundle: 1.9.25 for Leiningen 2.13.1,
// through pomegranate 1.3.27; 1.9.27 for the Clojure CLI 1.12.8.1686,
// through MIMA 2.4.48, and for Kotlin 2.5.0's scripting; 2.0.26 for JBang
// 0.145.0, through MIMA 3.0.3; 2.0.21 for the Resolver Ant Tasks 2.0.0).
// Observed with Leiningen 2.13.1, the Clojure CLI 1.12.8.1686, JBang
// 0.145.0 and the Resolver Ant Tasks 2.0.0 through a logging server: 5
// redirects followed, the sixth fails. Ivy's repositories keep their own
// (forRepository) (#167).
func (w *wire) resolverRedirects() {
	w.maxRedirects, w.limitsRedirects = 5, true
}

// nativeByHost reports whether the native transport of Maven v is that of
// Maven 4.0.0-alpha-9 to rc-5, which keeps the host in its AuthCache for the
// whole build, also after a 401, as Maven 3.9 does (observed with rc-5 and
// maven.resolver.transport=apache) (#226).
func nativeByHost(v string) bool {
	return v != "" && version.Compare(v, "4.0.0-alpha-9") >= 0 && version.Compare(v, "4.0.0-rc-6") < 0
}

// resolver19 reports whether Maven v reads its repositories with the native
// transport of maven-resolver 1.9: Maven 3.9, and 4.0.0-alpha-3 to alpha-8
// (resolver 1.9.4 to 1.9.27; observed with 3.9.0, 3.9.9, 3.9.11, 3.9.16,
// 4.0.0-alpha-3, alpha-5, alpha-7 and alpha-8) (#233).
func resolver19(v string) bool {
	return v != "" && (version.Compare(v, "3.9.0") >= 0 && version.Compare(v, "3.10.0") < 0 ||
		version.Compare(v, "4.0.0-alpha-3") >= 0 && version.Compare(v, "4.0.0-alpha-9") < 0)
}

// mavenWire is the configuration of maven-resolver that decides how Maven
// 3.9 and later send credentials.
type mavenWire struct {
	version string
	props   map[string]string
	// wagon: the build reads its repositories with Wagon
	// (mavenTransportOf).
	wagon bool
	// jdk: with Maven 4's JDK transport, which reads no resolver option
	// for the wire.
	jdk bool
}

// forRepo returns the encoding Maven uses for repository id (the mirror's
// ID when a mirror stands in), as its resolver configuration sets it
// (observed with Maven 3.9.11, 3.9.16, 3.10.0, 3.10.1, 3.10.2 and 3.10.3,
// and Maven 4 where a line says so):
//
//   - Wagon (maven.resolver.transport=wagon, unless Wagon cannot load:
//     mavenTransportOf) sends as Maven 3.8 does, Basic authentication
//     after the 401 (wagonAuth).
//   - credentialEncoding (aether.connector.http.* in Maven 3.9, resolver
//     1.9; aether.transport.http.* in 3.10 and 4 from alpha-9, resolver 2), for the
//     repository (with the suffix .<id>) or for all, sets the charset of
//     Basic authentication, of the proxy's credentials and of userinfo.
//   - preemptiveAuth sends Basic authentication with the first request as
//     US-ASCII, whatever credentialEncoding says, before resolver 2.0.27
//     (Maven 3.10.3), so also in Maven 4 up to rc-7, which has 2.0.23
//     (observed with the native transport of 4.0.0-alpha-9 to rc-7: é goes
//     as ?) (#230); the proxy's credentials are not affected.
func (w wire) forRepo(id string) wire {
	m := w.maven
	if m == nil {
		return w
	}
	if m.wagon {
		// Wagon keeps no Location's userinfo beyond the lookup, and sends it
		// where the repository never asked (observed with Maven 3.8.8, and
		// 3.9.11 over Wagon) (#226).
		w.basic, w.proxy, w.userinfo, w.locationKept = utf8Bytes, asciiBytes, userinfoRaw, keptForLookup
		w.ownBeforeLocation = false
		w.wagonAuth = true
		return w
	}
	if m.jdk {
		return w
	}
	prefix := "aether.transport.http."
	maven39 := m.version != "" && version.Compare(m.version, "3.10.0") < 0
	old := maven39 || resolver19(m.version)
	if old {
		prefix = "aether.connector.http."
	}
	get := func(key string) (string, bool) {
		if v, ok := m.props[key+"."+id]; ok && id != "" {
			return v, true
		}
		v, ok := m.props[key]
		return v, ok
	}
	if v, ok := get(prefix + "credentialEncoding"); ok {
		if cs, known := javaCharset(v); known {
			w.basic, w.proxy = cs, cs
		}
	}
	preemptive := false
	// Resolver 1.9.6 brought preemptiveAuth: Maven 3.9.0 (1.9.4) and
	// 4.0.0-alpha-3 ignore it, 3.9.1 (1.9.7) and alpha-5 read it (3.9.1 from
	// its resolver's version, the others observed; alpha-4 has 1.9.4) (#233).
	reads := !old || !maven39 && version.Compare(m.version, "4.0.0-alpha-5") >= 0 || maven39 && version.Compare(m.version, "3.9.1") >= 0
	if v, ok := get(prefix + "preemptiveAuth"); ok && reads && strings.EqualFold(strings.TrimSpace(v), "true") {
		preemptive = true
		// A Maven 4 after rc-7 is taken to have resolver 2.0.27 or later, as
		// 3.10.3. Maven 4.0.0-alpha-8 ignores this name (observed).
		if old || m.version != "" && (version.Compare(m.version, "3.10.3") < 0 ||
			version.Compare(m.version, "4.0.0-alpha-9") >= 0 && version.Compare(m.version, "4.0.0-rc-7") <= 0) {
			w.basic = asciiBytes
		}
	}
	// Without preemptiveAuth, the Apache HttpClient of Maven 3.9's, 3.10's
	// and 4's native transport holds a server's username and password back
	// until a 401 that asks for Basic authentication, its <httpHeaders> going with
	// the first request, answers a 401 that also offers Digest with Digest,
	// and sends nothing to a 403 or a 401 without a challenge. Once it
	// answered with Basic, it sends them at once: Maven 3.10, and 4 from
	// rc-6, to that repository, Maven 3.9, and 4 before rc-6, to every
	// repository on the same scheme, host and port, a Basic and Digest one
	// too, each with its own credentials. The user and password of the URL wait the same way. With
	// preemptiveAuth they go with the first request (observed through a
	// logging server with Maven 3.9.11 and 3.10.3 (#175), 4.0.0-rc-7 and
	// rc-6, and rc-5 with maven.resolver.transport=apache (#226), and
	// 4.0.0-alpha-3 to alpha-8, as 3.9 (#233)). Those of a Maven whose
	// version jvmup does not know go with the first request: it does not
	// know its option names either. So do those of 4.0.0-alpha-1 and
	// alpha-2, which read with Wagon and wait (observed with alpha-2).
	if !preemptive && m.version != "" &&
		(version.Compare(m.version, "4.0.0-alpha-1") < 0 || version.Compare(m.version, "4.0.0-alpha-3") >= 0) {
		w.configuredAfterBasic, w.keepsAnswer, w.prefersDigest = true, true, true
		w.userinfoAfterBasic, w.answerByHost = true, old || nativeByHost(m.version)
	}
	w.preemptiveAuth = preemptive
	// maxRedirects (aether.connector.http.maxRedirects from resolver
	// 1.9.23, Maven 3.9.10; aether.transport.apache.maxRedirects in
	// resolver 2), for the repository or for all, read as ConfigUtils
	// does: the first that Integer.parseInt reads; HttpClient takes 0 or
	// less as its own 50 (observed with 3.9.16 and 3.10.3 through a
	// logging server: 2, 7, 1 for the repository over 3 for all, 0 and -1
	// as 50, a value that is not a number as 5) (#153).
	if !maven39 || version.Compare(m.version, "3.9.10") >= 0 {
		key := "aether.transport.apache.maxRedirects"
		if maven39 {
			key = "aether.connector.http.maxRedirects"
		}
		keys := []string{key}
		if id != "" {
			keys = []string{key + "." + id, key}
		}
		for _, k := range keys {
			if n, ok := javaInteger(m.props[k]); ok {
				w.maxRedirects = n
				if n <= 0 {
					w.maxRedirects = 50
				}
				break
			}
		}
	}
	var downgrade bool
	w.redirects, downgrade, w.refuse = resolverRedirects(m.version, m.props, id)
	w.noDowngrade = !downgrade
	return w
}

// resolverRedirects returns which redirects the native transport of Maven
// v ("" if not known, taken as the latest) follows for repository id, as
// its maven-resolver reads its options (from the sources of resolver
// 1.9.22 to 1.9.27 and 2.0.13 to 2.0.27; observed with Maven 3.9.9,
// 3.9.16, 3.10.0, 3.10.1, 3.10.3 and 4.0.0-rc-7 through a logging server,
// over TLS for https):
//
//   - followRedirects, true unless set (aether.connector.http.followRedirects
//     from resolver 1.9.23, Maven 3.9.10; aether.transport.apache.followRedirects
//     in resolver 2), for the repository or for all, the first set read as
//     Boolean.parseBoolean ("TRUE" is true, "yes" false): false follows
//     none, and the 3xx fails the request;
//   - followInsecureRedirects (aether.transport.apache.followInsecureRedirects,
//     from resolver 2.0.23: Maven 4.0.0-rc-7, 3.10.0), false unless set: a
//     redirect from https to another scheme fails the request;
//   - from resolver 2.0.25 (Maven 3.10.1) aether.transport.http.redirectMode
//     (NONE, SAME_AUTHORITY or ANY, in any case) wins over followRedirects,
//     and aether.transport.http.followInsecureRedirect over the 2.0.23 name;
//     SAME_AUTHORITY follows a redirect only to the repository URL's host,
//     port and userinfo; another value reads no repository at all
//     ("Cannot access ... using the available connector factories").
//
// Resolver 1.9 and Maven before 3.9.10 follow every redirect.
func resolverRedirects(v string, props map[string]string, id string) (redirectMode, bool, error) {
	at := func(min string) bool { return v == "" || version.Compare(v, min) >= 0 }
	// get returns the first of keys that is set, each for the repository
	// first.
	get := func(keys ...string) (string, bool) {
		for _, k := range keys {
			for _, key := range []string{k + "." + id, k} {
				if key == k+"." && id == "" {
					continue
				}
				if value, ok := props[key]; ok {
					return value, true
				}
			}
		}
		return "", false
	}
	maven4 := at("4.0.0-alpha-1")
	follow := "aether.transport.apache.followRedirects"
	switch {
	case !maven4 && !at("3.9.10"):
		return redirectAny, true, nil
	case !maven4 && !at("3.10.0"):
		follow = "aether.connector.http.followRedirects"
	}
	mode := redirectAny
	if f, ok := get(follow); ok && !strings.EqualFold(f, "true") {
		mode = redirectNone
	}
	// followInsecureRedirects is new in resolver 2.0.23 (Maven 4.0.0-rc-7)
	// and 2.0.24 (Maven 3.10.0).
	if !maven4 && !at("3.10.0") || maven4 && v != "" && version.Compare(v, "4.0.0-rc-7") < 0 {
		return mode, true, nil
	}
	newNames := !maven4 && at("3.10.1") || maven4 && (v == "" || version.Compare(v, "4.0.0-rc-7") > 0)
	if !newNames {
		f, ok := get("aether.transport.apache.followInsecureRedirects")
		return mode, ok && strings.EqualFold(f, "true"), nil
	}
	f, ok := get("aether.transport.http.followInsecureRedirect", "aether.transport.apache.followInsecureRedirects")
	insecure := ok && strings.EqualFold(f, "true")
	if m, ok := get("aether.transport.http.redirectMode"); ok {
		switch strings.ToUpper(m) {
		case "NONE":
			mode = redirectNone
		case "SAME_AUTHORITY":
			mode = redirectSameAuthority
		case "ANY":
			mode = redirectAny
		default:
			return mode, insecure, errors.New("not sent: Maven reads no repository with this aether.transport.http.redirectMode, which is not NONE, SAME_AUTHORITY or ANY")
		}
	}
	return mode, insecure, nil
}

// resolverRedirect returns why Maven's native transport does not follow
// the redirect to req, the next request after via, for the repository
// whose URL is base, with the userinfo it was written with
// (redirects, noDowngrade); nil when it follows it.
// It checks the Location as written, before its count of redirects
// (ResolverRedirectStrategy.isRedirected, then RedirectExec in HttpClient
// 4.5.14) (#167).
func (w wire) resolverRedirect(req *http.Request, via []*http.Request, base *url.URL) error {
	if w.redirects == redirectAny && !w.noDowngrade {
		return nil
	}
	loc := req.URL
	if req.Response != nil {
		targets, _ := req.Context().Value(redirectTargetsKey{}).(*redirectTargets)
		if l, err := url.Parse(targets.location(req.Response)); err == nil {
			loc = l
		}
	}
	switch w.redirects {
	case redirectNone:
		return errors.New("redirect not followed: Maven follows none for this repository (its resolver's followRedirects is false or redirectMode NONE), and fails on the redirect")
	case redirectSameAuthority:
		// The Location resolved against the repository's URL, not the
		// URL that answered (ResolverRedirectStrategy in resolver 2.0.25
		// to 2.0.27).
		if base != nil && !sameAuthority(base, base.ResolveReference(loc)) {
			return errors.New("redirect not followed: Maven follows a redirect only to the repository's own host and port (redirectMode SAME_AUTHORITY)")
		}
	}
	if w.noDowngrade && loc.Scheme != "" && strings.EqualFold(via[len(via)-1].URL.Scheme, "https") && !strings.EqualFold(loc.Scheme, "https") {
		name := "Maven"
		if w.jbang {
			name = "JBang"
		}
		return errors.New("redirect not followed: " + name + " does not follow a redirect from https to " + strings.ToLower(loc.Scheme) + " unless its resolver's followInsecureRedirect is true")
	}
	return nil
}

// sameAuthority reports whether a and b have the same host, in any case,
// port (80 or 443 when it is not written) and userinfo, as
// TransporterUtils.isSameAuthority of maven-resolver 2.0.25 compares them.
func sameAuthority(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			return "443"
		case "http":
			return "80"
		}
		return ""
	}
	// URI.getUserInfo: decoded.
	info := func(u *url.URL) string {
		if u.User == nil {
			return ""
		}
		if p, ok := u.User.Password(); ok {
			return u.User.Username() + ":" + p
		}
		return u.User.Username()
	}
	return a.Hostname() != "" && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b) && strings.EqualFold(info(a), info(b))
}

// forRepository returns the encoding for repo: forRepo, and Ivy's when the
// exporter marked the repository as read through Ivy (model.Repository's
// Client), which sends no userinfo: over the JDK's Basic authentication
// ISO-8859-1, or UTF-8 when the challenge asks for it (observed with sbt
// 1.11.7, Groovy 6.0.1 and Ant 1.10.18 with Ivy 2.5.3 and 2.6.0); over
// Apache HttpClient 4 US-ASCII, whatever the challenge asks for (observed
// with Ant 1.10.18, Ivy 2.5.3 and 2.6.0 and HttpClient 4.5.14). The
// proxy's credentials go the same way, read from the proxy's challenge as
// each client reads it (Ivy 2.6.0 over JDK 21.0.13 and HttpClient 4.5.14)
// (#111). Neither sends the userinfo of a redirect's Location, not even
// after a 401 (observed with Ivy 2.6.0 over the JDK 21 and over HttpClient
// 4.5.14) (#151).
func (w wire) forRepository(repo model.Repository) wire {
	if w.mavenQuery != nil && (repo.QueryCredentials != "" || strings.ContainsAny(repo.URL, "?#")) {
		w = *w.mavenQuery
	}
	w = w.forRepo(repo.ID)
	switch repo.Client {
	// Ivy's own choice between Basic and Digest is getOnce's.
	case model.ClientIvy:
		w.basic, w.challenge, w.userinfo, w.reader, w.prefersDigest = latin1Bytes, true, userinfoNone, readURLConnection, false
		// The JDK answers the proxy the same way (#111).
		w.proxy, w.proxyChallenge = latin1Bytes, true
		w.locationAfterBasic, w.location, w.locationKept = false, locationURLConnection, keptForLookup
	case model.ClientIvyHTTPClient:
		w.basic, w.challenge, w.userinfo, w.reader, w.prefersDigest = asciiBytes, false, userinfoNone, readHTTPClient, false
		w.proxy, w.proxyChallenge = asciiBytes, false
		w.locationAfterBasic, w.location, w.locationKept = false, locationHTTPClient, keptForLookup
	case model.ClientJBang:
		// JBang 0.145.0 (maven-resolver 2.0.26, whose
		// followInsecureRedirect is false by default) does not follow a
		// redirect from https to http (observed through a logging server
		// for #167), while Kotlin scripts (resolver 1.9.27, which has no
		// such check) do (#181).
		w.noDowngrade, w.jbang = true, true
		// It answers as Maven 3.10 (observed), Kotlin scripts' resolver as
		// 3.9 (not measured) (#226).
		w.ownBeforeLocation = true
	case model.ClientKotlinScript:
		// Kotlin's scripts take only the username and the password of a
		// settings.xml server, not its <httpHeaders>, and send the URL's
		// first, as the Clojure CLI does with the same resolver (observed
		// with 2.5.0) (#240).
		w.serverHeaders, w.userinfoFirst = false, true
	}
	if repo.ReadByIvy() {
		// Ivy's credentials wait for their realm (held && cred.ivy), and
		// its redirects are its client's (Client.maxRedirects).
		w.configuredAfterBasic, w.keepsAnswer, w.limitsRedirects = false, false, false
	}
	return w
}

// javaCharset maps a Java charset name (or alias) to the charsets jvmup
// knows.
func javaCharset(name string) (charset, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "utf-8", "utf8", "unicode-1-1-utf-8":
		return utf8Bytes, true
	case "iso-8859-1", "iso8859-1", "iso8859_1", "iso_8859_1", "iso_8859-1", "8859_1", "latin1", "l1", "iso-latin-1", "ibm819", "cp819", "csisolatin1", "819", "iso-ir-100":
		return latin1Bytes, true
	case "us-ascii", "ascii", "us", "iso646-us", "ascii7", "646", "cp367", "ibm367", "csascii", "default", "iso_646.irv:1983", "ansi_x3.4-1968", "ansi_x3.4-1986", "iso_646.irv:1991", "iso-ir-6":
		return asciiBytes, true
	}
	return utf8Bytes, false
}

// errUnsendable says that the tool cannot send a header value at all.
var errUnsendable = errors.New("unsendable header")

// encode returns s as the bytes cs sends, in a Go string, and whether a
// character was replaced with '?'. http2 says the JDK's HttpClient uses
// HTTP/2. For jdkBytes, err is errUnsendable when s has a character above
// U+00FF.
func encode(s string, cs charset, http2 bool) (out string, replaced bool, err error) {
	if cs == utf8Bytes {
		return s, false, nil
	}
	var b strings.Builder
	for _, r := range s {
		// A byte that is not UTF-8 reads as U+FFFD, as it did in Java.
		var keep bool
		switch cs {
		case latin1Bytes:
			keep = r <= 0xff
		case asciiBytes:
			keep = r <= 0x7f
		case httpcoreBytes:
			keep = r <= 0x7f || r >= 0xa0 && r <= 0xff
		case jdkBytes:
			if r > 0xff {
				return "", false, errUnsendable
			}
			keep = r <= 0x7f || http2
		}
		if !keep {
			b.WriteByte('?')
			replaced = true
			continue
		}
		b.WriteByte(byte(r))
	}
	return b.String(), replaced, nil
}

// basicAuth returns the Authorization value for the username and password.
func (w wire) basicAuth(user, pass string) string { return basicValue(user, pass, w.basic) }

// proxyAuth returns the Proxy-Authorization value for the proxy's username
// and password; utf8 says that the proxy asked for UTF-8 and the tool
// follows that.
func (w wire) proxyAuth(user, pass string, utf8 bool) string {
	cs := w.proxy
	if utf8 && w.proxyChallenge {
		cs = utf8Bytes
	}
	return basicValue(user, pass, cs)
}

func basicValue(user, pass string, cs charset) string {
	raw, _, _ := encode(user+":"+pass, cs, false)
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))
}

// http2 reports whether the JDK's HttpClient would use HTTP/2 for u, which it
// asks for by default: over TLS, when the server agrees, as Go's client does;
// over plain HTTP the JDK stays on HTTP/1.1. Whether the server agrees is
// known once it answered (Client.send).
func http2(u *url.URL) bool { return strings.EqualFold(u.Scheme, "https") }

// authorize puts cred's Basic authentication and headers on req as the tool
// sends them; h2 says that the JDK's HttpClient would use HTTP/2. An
// Authorization header replaces Basic authentication; a second one
// (cred.extraAuthorization, JeKa) follows it. The error never quotes a
// value.
func (w wire) authorize(req *http.Request, cred server, h2 bool) error {
	if cred.Username != "" {
		req.Header.Set("Authorization", w.basicAuth(cred.Username, cred.Password))
	}
	for _, name := range slices.Sorted(maps.Keys(cred.headers)) {
		v, _, err := encode(cred.headers[name], w.header, h2)
		if err != nil {
			return w.unsendable(name, cred)
		}
		req.Header.Set(name, v)
	}
	if cred.extraAuthorization != "" {
		v, _, err := encode(cred.extraAuthorization, w.header, h2)
		if err != nil {
			return w.unsendable("Authorization", cred)
		}
		req.Header.Add("Authorization", v)
	}
	return nil
}

// protocolMatters reports whether cred's headers go out differently over
// HTTP/1.1 and HTTP/2.
func (w wire) protocolMatters(cred server) bool {
	if w.header != jdkBytes {
		return false
	}
	for _, v := range append(slices.Collect(maps.Values(cred.headers)), cred.extraAuthorization) {
		h1, _, _ := encode(v, w.header, false)
		h2, _, _ := encode(v, w.header, true)
		if h1 != h2 {
			return true
		}
	}
	return false
}

// followChallenge returns the wire to answer a 401 with: UTF-8 when the
// tool follows the challenge's charset (w.challenge) and the Basic
// challenge asks for it, and whether that changes the bytes of cred. h2
// says that the 401 came over HTTP/2.
func (w wire) followChallenge(cred server, challenges []string, h2 bool) (wire, bool) {
	if !w.challenge || cred.Username == "" || !w.basicUTF8(challenges, h2) {
		return w, false
	}
	u := w
	u.basic = utf8Bytes
	return u, u.basicAuth(cred.Username, cred.Password) != w.basicAuth(cred.Username, cred.Password)
}

// forProxy returns the wire for a 407 of the HTTP proxy d (nil for none),
// whose schemes the JVM may disable (proxyDef.disabledSchemes).
func (w wire) forProxy(d *proxyDef) wire {
	w.proxyDisabled = nil
	if d != nil {
		w.proxyDisabled = d.disabledSchemes
	}
	return w
}

// asksForBasic reports whether the challenges of a 401 or 407 ask the tool
// for Basic authentication, as it reads them (w.reader); h2 says that the
// answer came over HTTP/2. For a 407, w is forProxy's.
func (w wire) asksForBasic(challenges []string, h2 bool) bool {
	switch w.reader {
	case readJDK:
		ok, _ := jdkBasic(challenges, h2)
		return ok
	case readURLConnection:
		return urlConnChallenges(challenges, w.proxyDisabled, w.authPref).isBasic()
	case readHTTPClient:
		_, ok := httpClientChallenges(challenges)["basic"]
		return ok
	}
	_, ok := firstBasic(challenges)
	return ok
}

// basicUTF8 reports whether the Basic challenge asks for UTF-8 credentials
// (charset="UTF-8", RFC 7617), as the tool reads it: the charset of the
// last Basic challenge, when HttpURLConnection answers it
// (readURLConnection: Ivy, coursier's proxy Authenticator); any charset
// in the field the JDK's HttpClient answers (readJDK); otherwise the
// first Basic challenge's own parameter, its name and value in any case
// and the value quoted or not.
func (w wire) basicUTF8(challenges []string, h2 bool) bool {
	switch w.reader {
	case readJDK:
		_, utf8 := jdkBasic(challenges, h2)
		return utf8
	case readURLConnection:
		return urlConnChallenges(challenges, w.proxyDisabled, w.authPref).utf8()
	}
	c, ok := firstBasic(challenges)
	return ok && strings.EqualFold(c.Params["charset"], "UTF-8")
}

// proxyAsksUTF8 reports whether a proxy's 407 asks for UTF-8 credentials
// and the tool follows that (proxyChallenge): its Basic challenge, as the
// tool reads it, has charset="UTF-8" (basicUTF8). h2 is as for
// asksForBasic; w is forProxy's.
func (w wire) proxyAsksUTF8(challenges []string, h2 bool) bool {
	return w.proxyChallenge && w.basicUTF8(challenges, h2)
}

func (w wire) unsendable(name string, cred server) error {
	return fmt.Errorf("header %s from %s has a character above U+00FF, which %s cannot send: the build fails on it too", name, cred.source, w.tool)
}

// replaced names what the tool sends with '?' in place of some characters
// ("the username", "the password", "header <name>"); nil when nothing is
// replaced. h2 is as for authorize.
func (w wire) replaced(cred server, h2 bool) []string {
	var what []string
	if cred.Username != "" {
		if _, r, _ := encode(cred.Username, w.basic, false); r {
			what = append(what, "the username")
		}
		if _, r, _ := encode(cred.Password, w.basic, false); r {
			what = append(what, "the password")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cred.headers)) {
		if _, r, _ := encode(cred.headers[name], w.header, h2); r {
			what = append(what, "header "+name)
		}
	}
	if _, r, _ := encode(cred.extraAuthorization, w.header, h2); r {
		what = append(what, "header Authorization")
	}
	return what
}

// userinfoCredentials returns what the tool sends for the user and
// password written into a repository URL, given as written (percent
// escapes kept): nothing, the user and password percent-decoded as net/url
// decodes them, or as written.
func (w wire) userinfoCredentials(user, pass string) (server, bool) {
	switch w.userinfo {
	case userinfoNone:
		return server{}, false
	case userinfoDecoded:
		var ok bool
		if user, pass, ok = decodeUserinfo(user, pass); !ok {
			return server{}, false
		}
	}
	if user == "" && pass == "" {
		return server{}, false
	}
	return server{Username: user, Password: pass, source: "the repository URL"}, true
}

// decodeUserinfo percent-decodes a user and password written into a URL,
// as net/url does when it parses the URL; ok is false when net/url would
// not read them.
func decodeUserinfo(user, pass string) (string, string, bool) {
	u, err := url.Parse("http://" + user + ":" + pass + "@host/")
	if err != nil || u.User == nil {
		return "", "", false
	}
	p, _ := u.User.Password()
	return u.User.Username(), p, true
}

// rawUserinfo returns the user and password of URL s as written: what
// net/url takes as userinfo (the authority up to its last @), split at its
// first colon.
func rawUserinfo(s string) (user, pass string, ok bool) {
	_, user, pass, ok = redact.SplitUserinfo(s)
	return user, pass, ok
}
