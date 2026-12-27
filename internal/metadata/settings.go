package metadata

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/netrc"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

type server struct {
	ID       string `xml:"id"`
	Username string `xml:"username"`
	Password string `xml:"password"`
	// HTTPHeaders are the <configuration><httpHeaders> of a settings.xml
	// server, which Maven sends with each request to the repository with
	// this ID; expand turns them into headers.
	HTTPHeaders []headerProperty `xml:"configuration>httpHeaders>property"`
	// WagonAll and WagonGet are Wagon's legacy <httpConfiguration> for
	// all requests and for GET requests, which only the Wagon transport
	// reads (see mavenSession and wagonPreemptive).
	WagonAll *wagonMethod `xml:"configuration>httpConfiguration>all"`
	WagonGet *wagonMethod `xml:"configuration>httpConfiguration>get"`
	// RepositoryOrigins are the origins Maven 3.10 binds the server's
	// credentials to, besides those of its repositories and mirrors.
	RepositoryOrigins []string `xml:"repositoryOrigins>repositoryOrigin"`
	// unresolved is the first ${...} expression that could not be expanded
	// in the ID, username, password or a header name: the entry is ignored.
	unresolved string
	// literal is the first ${...} expression that could not be expanded in
	// a header value: Maven sends the value as written, and so does jvmup.
	literal string
	// wagonHeaders are WagonAll with WagonGet over them; wagonUnresolved
	// and wagonLiteral are unresolved for their names and literal for
	// their values, which count only when Wagon sends them.
	wagonHeaders                  map[string]string
	wagonUnresolved, wagonLiteral string
	// withheld says why the username and password are not sent while the
	// headers are: the password cannot be decrypted.
	withheld string
	// source names where the credentials came from, for error messages.
	source string
	// originWarning is the warning Maven logs when it sends these
	// credentials (originWarning of settings).
	originWarning string
	// file names the settings file of a settings.xml server, when it is not
	// ~/.m2/settings.xml.
	file string
	// passOnRedirect and httpsOnly are coursier's options of the same names.
	passOnRedirect, httpsOnly bool
	// coursierRedirects drops the credentials on every redirect, as coursier
	// does with an Authentication (model.Credential's CoursierRedirects).
	coursierRedirects bool
	// headers are sent with each request to the repository's host; an
	// Authorization header replaces Basic authentication. Values are secrets.
	headers map[string]string
	// extraAuthorization is model.Credential's ExtraAuthorization.
	extraAuthorization string
	// realm and optional hold build credentials back until the repository
	// asks for them (model.Credential's Realm and Optional).
	realm    string
	optional bool
	// unsent and digestOnly are model.Credential's Unsent and DigestOnly;
	// digestUser and digestPassword the username and password of
	// digestOnly credentials, which go only with JVMUP_REPO_<ID>_*.
	unsent, digestOnly         bool
	digestUser, digestPassword string
	// build marks the credentials the build tool resolved for the
	// repository (model.Project's Build), Gradle's username and password
	// among them.
	build bool
	// fails is model.Credential's Fails: the lookup fails with it, and
	// nothing is sent.
	fails string
	// gradleHeader marks the headers of Gradle's HttpHeaderAuthentication,
	// which Gradle sends twice in the request that answers a proxy's 407
	// (routing.roundTrip).
	gradleHeader bool
	// ivy marks Ivy's <credentials> (model.Credential's Ivy): held back
	// until a 401 whose Basic challenge names a realm that one of the
	// host's entries has (settings.ivyFor).
	ivy bool
	// afterBasic holds credentials back until a 401 asks for Basic
	// authentication as the tool reads it (wire.asksForBasic), on any
	// realm: the userinfo of maven-resolver's tools and of Gradle,
	// Gradle's username and password without a BasicAuthentication
	// (model.Credential's AfterBasic), and ~/.netrc for Bazel's maven and
	// gradle resolvers (the JDK's HttpClient, Gradle), and the configured
	// credentials of Leiningen, the Clojure CLI and JBang
	// (wire.configuredAfterBasic) and of Maven 4's JDK transport.
	afterBasic bool
	// headersFirst sends the headers on the request that waits for the
	// 401 (wire.configuredAfterBasic, Maven 4's JDK transport).
	headersFirst bool
	// settingsServer marks a settings.xml server's credentials, which
	// Maven, the Clojure CLI and JBang read themselves; with build, it
	// tells the tool's own credentials from jvmup's other sources (sbt
	// credentials files, coursier's, JVMUP_REPO_<ID>_*), which go with the
	// first request (wire.configuredAfterBasic).
	settingsServer bool
	// netrcHost marks the ~/.netrc entry of a Bazel resolver: after a
	// redirect, the entry of the host that asks answers for the maven
	// resolver from 7.1, this one only where it is bound for the others
	// (Client.netrcBound).
	netrcHost bool
	// unread marks the login of a settings.xml server for a tool that does
	// not read that file (settings.unreadServer): held back, its headers
	// too, until the repository asks for a login.
	unread bool
	// refusal is why such a login is not sent at all, on a server that
	// sends nothing (settings.unreadRefusal).
	refusal string
}

// String and GoString leave the secrets out of %v.
func (c server) String() string   { return "server{" + c.ID + " " + c.source + "}" }
func (c server) GoString() string { return c.String() }

type headerProperty struct {
	Name  string `xml:"name"`
	Value string `xml:"value"`
}

// wagonMethod is an <all> or <get> of Wagon's <httpConfiguration>.
type wagonMethod struct {
	Headers       []headerProperty `xml:"headers>property"`
	UsePreemptive string           `xml:"usePreemptive"`
}

func (m *wagonMethod) headers() []headerProperty {
	if m == nil {
		return nil
	}
	return m.Headers
}

// wagonPreemptive reports whether Wagon sends the server's Basic
// authentication with the first request to the repository, before a 401
// (usePreemptive). Wagon reads it from <get> merged over <all>
// (HttpConfiguration.getMethodConfiguration and ConfigurationUtils.merge
// in wagon-http-shared 3.5.3), and the merge keeps it only when one of
// the two is there: with both, even an empty <all/>, it is off (observed
// with Maven 3.8.8: usePreemptive in <all> or in <get> alone sends Basic
// first, true in any case; <all/> or <all> with headers next to <get>
// with usePreemptive, or <all> with it next to a <get>, does not) (#167).
func (c server) wagonPreemptive() bool {
	var m *wagonMethod
	switch {
	case c.WagonAll != nil && c.WagonGet != nil:
		return false
	case c.WagonAll != nil:
		m = c.WagonAll
	case c.WagonGet != nil:
		m = c.WagonGet
	default:
		return false
	}
	return strings.EqualFold(strings.TrimSpace(m.UsePreemptive), "true")
}

// expand expands ${env.X} and ${user.home} in a settings.xml server as
// Maven does, recording the first expression it could not expand, and sets
// its headers from <httpHeaders>. Maven trims names and values (its XML
// reader trims text) and keeps the last of two equal names; it sends an
// encrypted {...} value as written, decrypting only the password, and a
// value with an undefined expression as written too (observed with Maven
// 3.8.8 and 3.10.3). It would send such a name as written as well, which
// is no HTTP header name: jvmup ignores that entry.
func (c *server) expand(home string) {
	c.unresolved = interpolate(home, &c.ID, &c.Username, &c.Password)
	var names, values []*string
	for _, list := range [][]headerProperty{c.HTTPHeaders, c.WagonAll.headers(), c.WagonGet.headers()} {
		for i := range list {
			names, values = append(names, &list[i].Name), append(values, &list[i].Value)
		}
	}
	n := len(c.HTTPHeaders)
	if u := interpolate(home, names[:n]...); c.unresolved == "" {
		c.unresolved = u
	}
	c.wagonUnresolved = interpolate(home, names[n:]...)
	c.literal = interpolate(home, values[:n]...)
	c.wagonLiteral = interpolate(home, values[n:]...)
	for i := range c.RepositoryOrigins {
		interpolate(home, &c.RepositoryOrigins[i])
	}
	c.headers = headerMap(c.HTTPHeaders)
	c.wagonHeaders = headerMap(c.WagonAll.headers())
	if get := headerMap(c.WagonGet.headers()); get != nil {
		if c.wagonHeaders == nil {
			c.wagonHeaders = map[string]string{}
		}
		maps.Copy(c.wagonHeaders, get)
	}
}

// headerMap returns the headers of a list of properties, nil if none:
// names and values trimmed, the last of two equal names.
func headerMap(list []headerProperty) map[string]string {
	var headers map[string]string
	for _, h := range list {
		name := strings.TrimFunc(h.Name, javaSpace)
		if name == "" {
			continue
		}
		if headers == nil {
			headers = map[string]string{}
		}
		headers[name] = strings.TrimFunc(h.Value, javaSpace)
	}
	return headers
}

// javaSpace is what Java's String.trim removes.
func javaSpace(r rune) bool { return r <= ' ' }

// sends reports whether a request carries these credentials.
func (c server) sends() bool { return c.Username != "" || len(c.headers) > 0 }

// held reports whether the credentials wait for the repository to ask.
func (c server) held() bool {
	return c.sends() && (c.realm != "" || c.optional || c.ivy || c.afterBasic)
}

// resolverNetrc is the ~/.netrc entry of u's host that Bazel's maven and
// gradle resolvers send after a 401 asking for Basic authentication:
// their Authenticator looks it up by the host that asks
// (getRequestingHost in rules_jvm_external 7.2's HttpDownloader).
func (s *settings) resolverNetrc(u *url.URL) (server, bool) {
	e, ok := s.netrcResolver[u.Hostname()]
	if !ok {
		return server{}, false
	}
	return server{Username: s.netrcUser(e), Password: e.Password, source: "~/.netrc", afterBasic: true, netrcHost: true}, true
}

// mavenProxy is a settings.xml <proxy>.
type mavenProxy struct {
	ID            string `xml:"id"`
	Active        string `xml:"active"`   // "false" disables it; default true
	Protocol      string `xml:"protocol"` // default http
	Host          string `xml:"host"`
	Port          string `xml:"port"`
	Username      string `xml:"username"`
	Password      string `xml:"password"`
	NonProxyHosts string `xml:"nonProxyHosts"`
	unresolved    string
	// undecryptable says why an encrypted password cannot be decrypted.
	undecryptable string
}

type mirror struct {
	ID              string `xml:"id"`
	URL             string `xml:"url"`
	MirrorOf        string `xml:"mirrorOf"`
	MirrorOfLayouts string `xml:"mirrorOfLayouts"`
	Blocked         string `xml:"blocked"`
	unresolved      string
}

var expression = regexp.MustCompile(`\$\{([^{}]*)\}`)

// interpolate expands ${env.NAME} and ${user.home} in the fields as Maven
// does when it reads settings.xml, and returns the first expression it could
// not expand. Unexpanded expressions are left in place.
func interpolate(home string, fields ...*string) string {
	var unresolved string
	for _, f := range fields {
		*f = expression.ReplaceAllStringFunc(*f, func(m string) string {
			name := m[2 : len(m)-1]
			if v, ok := property(name, home); ok {
				return v
			}
			if unresolved == "" {
				unresolved = m
			}
			return m
		})
	}
	return unresolved
}

func property(name, home string) (string, bool) {
	if env, ok := strings.CutPrefix(name, "env."); ok {
		return os.LookupEnv(env)
	}
	if name == "user.home" {
		return home, true
	}
	return "", false
}

type settings struct {
	Servers        []server          `xml:"servers>server"`
	Mirrors        []mirror          `xml:"mirrors>mirror"`
	Proxies        []mavenProxy      `xml:"proxies>proxy"`
	Profiles       []settingsProfile `xml:"profiles>profile"`
	ActiveProfiles []string          `xml:"activeProfiles>activeProfile"`
	// credentialScope is maven.repository.credentialScope of a Maven that
	// scopes server credentials to origins (Maven 3.10), else "";
	// origins are the origins declared per server ID (mavenSession).
	credentialScope string
	// ignoresBlocked: the tool uses a mirror that is <blocked> (blocked).
	ignoresBlocked bool
	// mavenResolver are the resolver configuration properties of a Maven
	// build (those of the requested settings profiles, then
	// mavenResolverProperties), mavenWagon the system properties of its
	// JVM its transports read (mavenWagonKey), and mavenTransport the transport they make
	// it read repositories with (mavenTransportOf).
	mavenResolver  map[string]string
	mavenWagon     map[string]string
	mavenTransport mavenTransport
	origins        map[string][]string
	// pomProperties are the system properties a Maven build fills a
	// dependency POM's placeholders from (mavenPOMProperties).
	pomProperties map[string]string
	// pomDefines names every -D option of a Maven build's JVM options,
	// .mvn/maven.config and MAVEN_ARGS, pomUserDefines those of the last
	// two (Maven's user properties), whatever their values (mavenPOMDefines).
	pomDefines, pomUserDefines map[string]bool
	// pomEnv names the environment variables of a Maven build that Maven
	// before 3.10 fills an unprefixed ${version} and its like from
	// (mavenPOMEnv).
	pomEnv map[string]bool
	// pomLookupEnv is the environment of a Maven build, for env.* in a
	// dependency POM's profile activation, telling a variable set empty
	// from one not set, maybe when an rc file may change it
	// (mavenEnv.jvmEnv); nil on Windows, where Maven
	// keeps the names in upper case, and for other builds.
	pomLookupEnv func(string) (string, tri)
	// pinPOMProperties and pinPOMDefines are pomProperties and pomDefines
	// for Bazel's maven resolver: those of the pin's JVM
	// (bazelSetup.pinPOMProperties).
	pinPOMProperties map[string]string
	pinPOMDefines    map[string]bool
	// repositoryOrigins is true when that Maven reads a server's
	// <repositoryOrigins> (Maven 3.10, not 4.0.0-rc-7).
	repositoryOrigins bool
	hosts             map[string]server
	// hostsExact holds the same entries by host as the file gives it,
	// which sbt compares in the same case (hostFile).
	hostsExact map[string]server
	// coursierHeld: the tool's coursier sends coursier's credentials only
	// after a 4xx (CacheUrl's autoCredentials), not with the first request.
	coursierHeld bool
	// unusedCoursier are coursier's credentials, which sbt and the builds
	// that do not resolve with coursier do not send: only for the hint of
	// a 401 or 403.
	unusedCoursier []coursierCredential
	// sbtAuto are sbt's credentials (sbtHostCredential) as sbt's coursier
	// holds them: coursier DirectCredentials for HTTP and HTTPS, held back
	// until a repository asks and picked by URL and realm at each hop
	// (CoursierInputsTasks.credentialsTask in sbt 1.11.7 and 2.1.3).
	sbtAuto []coursierCredential
	// scalafmtAuto are coursier's own credentials as the coursier of
	// sbt-scalafmt's scalafmt-dynamic (before sbt-scalafmt 2.6) picks
	// them at each hop: coursier-interface 1.0.28 (coursier 2.1.24), which
	// compares their host as written and sends them over HTTP unless they
	// say https-only (observed with sbt-scalafmt 2.5.6 and
	// COURSIER_CREDENTIALS and credentials.properties) (#80).
	scalafmtAuto []coursierCredential
	// scalafmtNotes explain coursier's entries that scalafmt-dynamic's
	// coursier skips, for its 401s and 403s (authHint).
	scalafmtNotes []string
	// coursierTool: the tool resolves with coursier, of version
	// coursierVersion ("" for the latest) (toolCoursier); for Bazel, the
	// coursier resolver's (#104).
	coursierTool    bool
	coursierVersion string
	// ignoredCoursier are the entries of an inline COURSIER_CREDENTIALS
	// value that the tool's coursier ignores whole (oldInline): never
	// sent, their secrets masked.
	ignoredCoursier []coursierCredential
	// coursier holds coursier's credentials, in coursier's order.
	coursier []coursierCredential
	// gradle holds the Gradle properties of a Gradle build; nil otherwise.
	gradle map[string]gradleProperty
	// notes explain credentials that were skipped; they are added to 401
	// and 403 errors when no credentials were sent.
	notes []string
	// build holds the credentials the build tool resolved.
	build []model.Credential
	// coursierMirrors are coursier's mirrors, for builds that resolve with
	// coursier; they come before settings.xml mirrors, as in coursier.
	coursierMirrors []coursierMirror
	// warnings are configuration problems worth a report warning.
	warnings []string
	// bazelNetrc says which repositories of a Bazel build read ~/.netrc,
	// and how (model.BuildConfig.BazelNetrc); netrcCoursier are the
	// credentials rules_jvm_external's coursier resolver makes of it,
	// netrcResolver the machine entries its maven and gradle resolvers
	// read, and netrcAccount says that the user is the entry's account when
	// it has one (the maven resolver from 7.1).
	bazelNetrc    map[string]string
	netrcCoursier []coursierCredential
	// netrcStop says why rules_jvm_external's coursier stops at ~/.netrc:
	// the lookups of the repositories that read it fail.
	netrcStop string
	// stop says why the build tool stops before it resolves anything
	// (model.BuildConfig.Stop, or Bazel's own: Bazelisk, the .bazelrc
	// files, the archive downloads' .netrc), "" when it does not: every
	// lookup fails with it.
	stop string
	// bazelNetrcModules are the modules whose coursier reads ~/.netrc
	// (model.BuildConfig), which netrcStop leaves unchecked; bazelMixed
	// the repositories whose installs use different resolvers, which get
	// no resolver's own credentials.
	bazelNetrcModules []string
	bazelMixed        map[string]bool
	netrcResolver     map[string]netrc.Entry
	netrcAccount      bool
	// withheld says why jvmup cannot tell the repository environment of
	// a Bazel build, withheldResolver the user.home of its maven and
	// gradle resolvers: credentials from there are not sent, and a miss
	// is unchecked (withheldFor).
	withheld, withheldResolver string
	// proxyEnv is true when HTTPS_PROXY or HTTP_PROXY is set: Go's
	// environment proxy is used instead of proxies, the build tool's.
	// Bazel and Leiningen builds read the variables their own way and
	// clear it (bazelProxies, leiningenProxy).
	proxyEnv bool
	proxies  []proxyDef
	// ivyProxies, when not nil, take the place of proxies for the
	// repositories read through Ivy: Groovy Grape's, whose JVM
	// starts with JAVA_OPTS, while the scripts tool's others run elsewhere
	// (route) (#115).
	ivyProxies []proxyDef
	// runnerProxies are, in a scripts build, the proxies of the JVMs of
	// JBang and of Kotlin's script runner, by their client
	// (model.ClientJBang, model.ClientKotlinScript), for their
	// repositories (routeFor) (#173).
	runnerProxies map[string][]proxyDef
	// jvmProxies are Maven's JVM proxies, for repositories that no
	// settings.xml proxy serves (mavenUsesJVMProxies); mavenJVM decides
	// for which, and whether they get credentials.
	jvmProxies []proxyDef
	mavenJVM   *mavenJVM
	// proxyNotes explain proxies that were skipped, for connection errors.
	proxyNotes []string
	// httpForHTTPS lets an http proxy serve https repositories, as Maven
	// does.
	httpForHTTPS bool
	// socksForProxy sends the connection to an HTTP proxy through the
	// socket's SOCKS proxy, as Gradle's HTTP client does.
	socksForProxy bool
	// jdkRedirects is the http.maxRedirects of the tool's JVM, nil when
	// jvmup did not read its properties (jdkRedirectLimit).
	jdkRedirects *int
	// authPref is the -Dhttp.auth.preference (jdkAuthPreference) of the
	// JVM whose HttpURLConnection reads challenges: Ivy's (Ant, Groovy
	// Grape, sbt) and that of coursier's proxy Authenticator on a JVM
	// (Mill, Bazel); "" for the others.
	authPref string
	// mirrorMode is how the build tool applies settings.xml mirrors;
	// tool names it in messages.
	mirrorMode mirrorMode
	tool       string
	// jekaJDK: JeKa's native engine, whose JDK HttpClient does not take
	// the JVM's SOCKS proxy, as Maven's JDK transport does not (observed
	// with 4.0.0-rc-5); its Ivy engine, over HttpURLConnection, takes it
	// (#153).
	jekaJDK bool
	// jdkProps are the system properties of the JVM whose JDK HttpClient
	// reads a non-Maven build's repositories (JeKa's native engine,
	// rules_jvm_external's maven resolver from 7.1): its limits
	// (jdkAttempts) (#167).
	jdkProps map[string]string
	// bazel is how a Bazel build resolves; nil for other tools.
	bazel *bazelSetup
}

func readSettings(opts Options) (s settings, err error) {
	// Whatever was read, its secrets are masked in all output.
	defer func() { s.registerSecrets() }()
	// A saved model (jvmup check --model) has no Build, only its own stop.
	// The stop needs nothing else, not even a home directory.
	stop := opts.Stop
	if opts.Build != nil && opts.Build.Stop != "" {
		stop = opts.Build.Stop
	}
	if opts.Tool == "bazel" {
		// Bazelisk logs its fallback warning, and stops, before Bazel
		// reads the .bazelrc files or the lock file whose stop a saved
		// model keeps: its own stop comes first, and needs no home
		// folder either, whose absence leaves out only ~/.bazeliskrc
		// (#106).
		home := opts.HomeDir
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if _, bazelisk, warning := bazelVersion(opts.ProjectDir, home, os.LookupEnv); bazelisk != "" {
			if warning != "" {
				s.warnings = append(s.warnings, warning)
			}
			stop = bazelisk
		} else if stop != "" {
			// Then Bazel's client reads the .bazelrc files (blaze.cc
			// ParseOptionsOrDie, before it starts the server that reads
			// the lock file): their stop comes before the lock file's,
			// and without a home folder ~/.bazelrc is left out (#118).
			b := newBazelSetup(opts, home)
			s.warnings = append(s.warnings, b.warnings...)
			stop = cmp.Or(b.stop, stop)
		}
	}
	if stop != "" {
		s.stop = stop
		return s, errors.New(stop)
	}
	home := opts.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return s, err
		}
	}
	// Unusable coursier or Gradle credentials never fail a lookup by
	// themselves: they are skipped, and a 401 or 403 says why.
	if opts.Build != nil {
		s.build = opts.Build.Credentials
	}
	lookupEnv := toolEnv(opts)
	if opts.Tool == "bazel" {
		s.bazel = newBazelSetup(opts, home)
		s.warnings = append(s.warnings, s.bazel.warnings...)
		// The archive downloads come after the .bazelrc files and the
		// lock file, whose stop returned above (#118).
		stop := s.bazel.stop
		if stop == "" {
			stop = s.bazel.archiveNetrcStop()
		}
		if stop != "" {
			s.stop = stop
			return s, errors.New(stop)
		}
		lookupEnv = s.bazel.lookupEnv
		s.pinPOMProperties, s.pinPOMDefines = s.bazel.pinPOMProperties()
	}
	getenv := func(name string) string {
		v, _ := lookupEnv(name)
		return v
	}
	s.coursier, s.notes = readCoursier(runtime.GOOS, home, lookupEnv)
	if s.bazel != nil {
		s.coursierVersion, s.coursierTool = toolCoursier(opts.Tool, s.bazel.coursier, s.bazel.rje, s.bazel.resolver == "coursier", "")
	} else {
		s.coursierVersion, s.coursierTool = toolCoursier(opts.Tool, opts.ToolVersion, "", true, pinnedCoursier(opts))
	}
	// The repositories.credentials of scala-cli's configuration come
	// before the others, for the tools whose coursier reads them
	// (readScalaCliCredentials) (#120).
	if coursierTools[opts.Tool] && (s.bazel == nil || s.bazel.resolver == "coursier") && s.readsScalaCliCredentials() {
		cget := getenv
		if s.bazel != nil {
			cget = s.bazel.coursierGetenv
		}
		file := s.scalaCliConfig(opts.Tool, opts.ProjectDir, home, cget)
		cli, dropped, notes, warning := readScalaCliCredentials(file, opts.ProjectDir, lookupEnv)
		s.coursier = append(cli, s.coursier...)
		s.ignoredCoursier = append(s.ignoredCoursier, dropped...)
		s.notes = append(notes, s.notes...)
		// sbt reads none of them: only scalafmt-dynamic's coursier would
		// stop, and its 401s say so (scalafmtNotes).
		if warning != "" && opts.Tool != "sbt" {
			s.warnings = append(s.warnings, warning)
		}
		if warning != "" {
			s.notes = append(s.notes, warning)
		}
	}
	// An entry that does not say https-only takes the default of the
	// tool's coursier: HTTPS only from 2.1.27, any scheme before
	// (DirectCredentials.defaultHttpsOnly; observed with scala-cli 1.19.0,
	// which sends them over HTTP, and Mill 1.4.1, which does not).
	// Builds that do not resolve with coursier (Bazel's maven and gradle
	// resolvers, Gradle, Maven, ...) keep jvmup's rule: HTTPS only.
	s.coursierHeld = coursierTools[opts.Tool] && opts.Tool != "sbt" && (s.bazel == nil || s.bazel.resolver == "coursier")
	httpsOnly := true
	// A Bazel model that does not say which resolver keeps HTTPS only.
	if s.coursierHeld && (s.bazel == nil || s.bazel.resolverKnown) {
		httpsOnly = coursierHTTPSOnly(opts.Tool, toolCoursierVersion(opts, &s), pinnedCoursier(opts))
	}
	for i := range s.coursier {
		if !s.coursier[i].httpsOnlySet {
			s.coursier[i].httpsOnly = httpsOnly
		}
	}
	// The tool's coursier compares an entry's host in the same case and,
	// before 2.1.27, as written, with no port or scheme, and reads no
	// inline line with either (toolCoursier; observed with Mill 1.1.10 and
	// 1.4.1) (#104). A Bazel model that does not say which resolver is
	// taken as coursier's here too, only its https-only default stays.
	if s.coursierHeld {
		old := s.coursierOlder(credScope{}, "2.1.27")
		if old {
			var note string
			var ignored []coursierCredential
			s.coursier, ignored, note = oldInline(s.coursier)
			s.ignoredCoursier = append(s.ignoredCoursier, ignored...)
			if note != "" {
				s.notes = append(s.notes, note)
			}
		}
		for i := range s.coursier {
			s.coursier[i].exact, s.coursier[i].hostOnly = true, old
		}
	}
	if opts.Tool == "sbt" {
		// sbt sends none of coursier's own credentials (sbt 1.11.7 and
		// 2.1.3: COURSIER_CREDENTIALS inline or as a file, and
		// credentials.properties in COURSIER_CONFIG_DIR, observed against
		// a local repository), so jvmup does not either; a 401 names them
		// (authHint).
		// Their notes go to scalafmt-dynamic's 401s only.
		s.unusedCoursier, s.coursier, s.scalafmtNotes, s.notes = s.coursier, nil, s.notes, nil
		// scalafmt-dynamic's coursier (2.1.24) reads an inline host of
		// letters, digits, dots and hyphens only: one line with a scheme
		// or a port makes it ignore the whole value (checked with
		// sbt-scalafmt 2.5.6) (#80).
		kept, _, note := oldInline(s.unusedCoursier)
		if note != "" {
			s.scalafmtNotes = append(s.scalafmtNotes, note)
		}
		for _, cc := range kept {
			cc.hostOnly, cc.exact = true, true
			if !cc.httpsOnlySet {
				cc.httpsOnly = false
			}
			s.scalafmtAuto = append(s.scalafmtAuto, cc)
		}
		// sbt's coursier before 2.1.27 compares an entry's host, as
		// written, with the URL's: one for host:port never goes; every
		// one compares it in the same case, as the export keeps it (#104).
		hostOnly := s.coursierOlder(credScope{}, "2.1.27")
		for _, bc := range s.build {
			if sbtHostCredential(bc) {
				cc := newCoursierCredential(bc.Host, bc.Username, bc.Password, bc.Source)
				cc.realm, cc.httpsOnly, cc.httpsOnlySet, cc.hostOnly, cc.exact = bc.Realm, false, true, hostOnly, true
				s.sbtAuto = append(s.sbtAuto, cc)
			}
		}
	}
	if noCoursierCredentials[opts.Tool] {
		s.unusedCoursier, s.coursier, s.notes = s.coursier, nil, nil
	}
	// rules_jvm_external's coursier reads coursier's mirror files (checked
	// with 4.5, 5.3 and 6.7, which run coursier 2.0.16, 2.1.2 and 2.1.24)
	// and, from coursier 2.1 (rules_jvm_external 5.0), scala-cli's
	// repositories.mirrors (checked with 5.3 and 6.7); its maven and
	// gradle resolvers read neither.
	if coursierTools[opts.Tool] && (s.bazel == nil || s.bazel.resolver == "coursier") {
		var w []string
		if s.bazel != nil {
			getenv = s.bazel.coursierGetenv
		}
		env := coursierEnv(opts.Tool, opts.ProjectDir, home, getenv)
		s.coursierMirrors, w = readCoursierMirrors(runtime.GOOS, home, env)
		s.warnings = append(s.warnings, w...)
		if s.bazel == nil || !s.bazel.before("5.0") {
			cli, w := readScalaCliMirrors(s.scalaCliConfig(opts.Tool, opts.ProjectDir, home, getenv))
			s.coursierMirrors = append(s.coursierMirrors, cli...)
			s.warnings = append(s.warnings, w...)
		}
	}
	if s.bazel != nil && s.bazel.resolver != "coursier" {
		// The maven and gradle resolvers read no coursier credentials;
		// rules_jvm_external's coursier sends them over http too before
		// 2.1.27 (above; observed with 6.7: COURSIER_CREDENTIALS after an
		// http repository's 401).
		s.coursier = nil
	}
	if s.bazel != nil {
		s.readBazelNetrc(opts, home)
		if len(s.bazel.uncertain) > 0 {
			s.withheld = strings.Join(s.bazel.uncertain, "; ") +
				"; jvmup sends no ~/.netrc or coursier credentials for this build, and a dependency not found is unchecked"
			s.registerHeldSecrets()
			s.coursier, s.netrcCoursier, s.netrcResolver = nil, nil, nil
			s.warnings = append(s.warnings, s.withheld)
			s.notes = append(s.notes, s.withheld)
		}
	}
	if opts.Tool == "gradle" {
		var notes []string
		s.gradle, notes = readGradleProperties(opts.ProjectDir, home, os.Getenv, os.Environ())
		s.notes = append(s.notes, notes...)
	}
	mavenEnv := defaultMavenEnv.forBuild(opts.ProjectDir, launcherOf(opts))
	mavenEnv.version = opts.ToolVersion
	s.warnings = append(s.warnings, optionFileWarnings(opts.Tool, opts.ProjectDir, os.Getenv, mavenEnv)...)
	files := mavenSettingsFiles(opts.Tool == "maven", opts.ProjectDir, home, mavenEnv)
	s.warnings = append(s.warnings, files.warnings...)
	// The global settings are those of the Maven that ran the build, which
	// --command may name, unless -gs names a file.
	if opts.Tool == "maven" && opts.Build != nil && opts.Build.MavenHome != "" && files.globalFrom == "" {
		files.global = ""
		if conf := filepath.Join(opts.Build.MavenHome, "conf", "settings.xml"); isFile(conf) {
			files.global = conf
		}
	}
	// Maven's effective settings, when the export asked Maven for them,
	// replace the files: they hold whatever Maven was given, also through
	// ~/.mavenrc, a wrapper or Maven 4's project settings.
	var effective []byte
	if opts.Build != nil {
		effective = opts.Build.MavenSettings
	}
	eff, effOK := readEffectiveSettings(effective, home, files)
	if files.unreadable == "" && !effOK && opts.Tool == "maven" && files.global == "" && mavenHomeOf(opts) == "" {
		// The wrapper's global settings were looked for and not found.
		if w := wrapperUnlistedWarning(opts.ProjectDir, home, mavenEnv); w != "" {
			s.warnings = append(s.warnings, w)
		}
	}
	switch {
	case effOK:
		// Maven ran, and read what its effective settings hold.
		s.Servers, s.Mirrors, s.Proxies, s.Profiles, s.ActiveProfiles = eff.Servers, eff.Mirrors, eff.Proxies, eff.Profiles, eff.ActiveProfiles
	case files.unreadable != "":
		// Maven stops on its .mvn/maven.config before it reads any
		// settings: jvmup reads none either, and sends none of their
		// credentials (optionFileWarnings names the file) (#179).
	default:
		if err := s.readMavenFiles(files, home); err != nil {
			return s, err
		}
	}
	if opts.Tool == "maven" {
		// The properties of the requested settings profiles come below
		// the system properties and -D options. One transport for the
		// build: the retries, the encoding, the session and the proxies
		// follow it.
		s.mavenResolver = s.resolverProfileProperties(opts.ProjectDir, mavenEnv)
		maps.Copy(s.mavenResolver, mavenResolverProperties(opts.ProjectDir, mavenEnv))
		s.mavenWagon = mavenSystemProperties(opts.ProjectDir, mavenEnv, mavenWagonKey)
		// The JDK's HttpClient reads jdk.httpclient.disableRetryConnect and
		// jdk.httpclient.redirects.retrylimit from the JDK's
		// conf/net.properties when no system property sets them
		// (NetProperties).
		if opts.Build != nil {
			net := map[string]jvmProperty{}
			addNetProperties(net, opts.Build.ProxyProperties["java.home"])
			for _, k := range []string{jdkDisableRetryConnect, jdkRetryLimit} {
				v, ok := net[k]
				if _, set := s.mavenWagon[k]; set || !ok {
					continue
				}
				if s.mavenWagon == nil {
					s.mavenWagon = map[string]string{}
				}
				s.mavenWagon[k] = v.value
			}
		}
		// Wagon loads the classes its options name from Maven's own
		// class path, whose ~/.m2/ext is that of its JVM's user.home.
		jvm := map[string]string{}
		for k, p := range mavenJVMProperties(opts.ProjectDir, mavenEnv) {
			jvm[k] = p.value
		}
		userHome := home
		if h := jvm["user.home"]; h != "" {
			userHome = h
		}
		javaHome := ""
		if opts.Build != nil {
			javaHome = opts.Build.ProxyProperties["java.home"]
		}
		s.mavenTransport = mavenTransportOf(opts.ToolVersion, s.mavenResolver, s.mavenWagon, newMavenClassPath(mavenClassHome(opts, home, mavenEnv), userHome, javaHome, jvm))
		s.mavenSession(opts.ProjectDir, mavenEnv)
		s.pomProperties = mavenPOMProperties(opts, mavenEnv)
		s.pomDefines, s.pomUserDefines = mavenPOMDefines(opts, mavenEnv)
		s.pomEnv = mavenPOMEnv(opts, mavenEnv)
		if mavenEnv.goos != "windows" {
			s.pomLookupEnv = mavenEnv.jvmEnv
		}
		rc := readMavenrcOf(os.LookupEnv, runtime.GOOS, mavenLauncher(opts.ProjectDir, launcherOf(opts), defaultMavenEnv))
		s.warnings = append(s.warnings, rc.warnings...)
		// An rc file jvmup cannot follow may set any credential scope:
		// the safe side for credentials is strict (markUnknown).
		if rc.unknown != "" && s.credentialScope != "" {
			s.credentialScope = scopeStrict
		}
	} else if !readsServers(opts.Tool) {
		s.bindServers()
	}
	s.decryptPasswords(&mavenMaster{file: mavenSecurityFile(opts.Tool == "maven", opts.ProjectDir, home, mavenEnv), dir: opts.ProjectDir})
	s.tool = opts.Tool
	s.jekaJDK = opts.Tool == "jeka" && opts.JekaEngine != "ivy"
	s.mirrorMode = settingsMirrorMode(opts.Tool, opts.ToolVersion, os.Getenv)
	s.ignoresBlocked = opts.Tool == "ant" || opts.Tool == "maven" && opts.ToolVersion != "" && version.Compare(opts.ToolVersion, "3.8.1") < 0
	if s.mirrorMode == coursierMirrors {
		s.coursierSettingsMirrors(home)
	}
	s.proxyEnv = proxyFromEnvironment(os.LookupEnv)
	if err := s.readProxies(opts, home); err != nil {
		return s, err
	}
	s.jdkProps = jdkClientProperties(opts, home, s.bazel)
	dir := filepath.Join(home, ".sbt")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.hosts = make(map[string]server)
	s.hostsExact = make(map[string]server)
	for _, f := range entries {
		if f.IsDir() || !strings.Contains(f.Name(), "credentials") {
			continue
		}
		host, cred, err := readProperties(filepath.Join(dir, f.Name()))
		if err != nil {
			return s, err
		}
		if host != "" {
			cred.source = "sbt credentials file " + f.Name()
			s.hosts[strings.ToLower(host)] = cred
			s.hostsExact[host] = cred
		}
	}
	return s, nil
}

// readMavenFiles reads the user and global settings files.
func (s *settings) readMavenFiles(files mavenFiles, home string) error {
	user, err := readMavenSettings(files.user, home, !files.userDefault)
	if err != nil {
		return err
	}
	if !files.userDefault {
		for i := range user.Servers {
			user.Servers[i].file = files.user
		}
	}
	s.Servers, s.Mirrors, s.Proxies, s.Profiles, s.ActiveProfiles = user.Servers, user.Mirrors, user.Proxies, user.Profiles, user.ActiveProfiles
	if files.global != "" {
		global, err := readMavenSettings(files.global, home, false)
		if err != nil {
			return err
		}
		// As in Maven, the user settings win; global entries with the same
		// ID are dropped.
		for _, v := range global.Servers {
			if !slices.ContainsFunc(s.Servers, func(u server) bool { return u.ID == v.ID }) {
				v.file = files.global
				s.Servers = append(s.Servers, v)
			}
		}
		for _, m := range global.Mirrors {
			if !slices.ContainsFunc(s.Mirrors, func(u mirror) bool { return u.ID == m.ID }) {
				s.Mirrors = append(s.Mirrors, m)
			}
		}
		for _, m := range global.Proxies {
			if !slices.ContainsFunc(s.Proxies, func(u mavenProxy) bool { return u.ID == m.ID }) {
				s.Proxies = append(s.Proxies, m)
			}
		}
		for _, p := range global.Profiles {
			if !slices.ContainsFunc(s.Profiles, func(u settingsProfile) bool { return u.ID == p.ID }) {
				s.Profiles = append(s.Profiles, p)
			}
		}
		for _, id := range global.ActiveProfiles {
			if !slices.Contains(s.ActiveProfiles, id) {
				s.ActiveProfiles = append(s.ActiveProfiles, id)
			}
		}
	}
	return nil
}

// effectiveSource names Maven's effective settings in messages.
const effectiveSource = "Maven's effective settings"

// readEffectiveSettings reads the servers and mirrors of Maven's effective
// settings (help:effective-settings). ok is false when there are none to
// read or they are not a settings document: the caller reads the files.
// A server is attributed to the user or global settings file when that file
// has the same entry, so that messages can name it.
func readEffectiveSettings(data []byte, home string, files mavenFiles) (s settings, ok bool) {
	if len(data) == 0 {
		return s, false
	}
	var doc struct {
		XMLName        xml.Name
		Servers        []server          `xml:"servers>server"`
		Mirrors        []mirror          `xml:"mirrors>mirror"`
		Proxies        []mavenProxy      `xml:"proxies>proxy"`
		Profiles       []settingsProfile `xml:"profiles>profile"`
		ActiveProfiles []string          `xml:"activeProfiles>activeProfile"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil || doc.XMLName.Local != "settings" {
		return s, false
	}
	s.Servers, s.Mirrors, s.Proxies, s.Profiles, s.ActiveProfiles = doc.Servers, doc.Mirrors, doc.Proxies, doc.Profiles, doc.ActiveProfiles
	s.interpolateProfiles(home)
	// Maven has expanded what it could; an expression left in place was
	// not defined, and interpolate reports it as before.
	for i := range s.Servers {
		s.Servers[i].expand(home)
	}
	for i := range s.Mirrors {
		m := &s.Mirrors[i]
		m.unresolved = interpolate(home, &m.ID, &m.URL, &m.MirrorOf)
	}
	s.interpolateProxies(home)
	var known []server
	for _, f := range []string{files.user, files.global} {
		if f == "" {
			continue
		}
		if fs, err := readMavenSettings(f, home, false); err == nil {
			for _, v := range fs.Servers {
				v.file = f
				known = append(known, v)
			}
		}
	}
	for i := range s.Servers {
		v := &s.Servers[i]
		v.file = effectiveSource
		if k := slices.IndexFunc(known, func(k server) bool {
			return k.ID == v.ID && k.Username == v.Username && k.Password == v.Password
		}); k >= 0 {
			v.file += ", from " + known[k].file
		}
	}
	return s, true
}

// decryptPasswords decrypts the server and proxy passwords encrypted with
// settings-security.xml, as Maven does before it uses them. Maven sends
// the text as written when it cannot decrypt it, with the server's headers
// (observed with Maven 3.8.8 and 3.10.3); jvmup does too for a braced
// value that is not plexus-cipher's output, and never for real ciphertext:
// such a server keeps only its headers, or is dropped when it has none,
// with a note for 401 and 403 errors, and such a proxy is marked for
// mavenProxies to skip. Notes name the server and the file, never a
// password.
func (s *settings) decryptPasswords(master *mavenMaster) {
	kept := s.Servers[:0]
	for _, v := range s.Servers {
		if v.unresolved == "" {
			plain, encrypted, problem := master.decrypt(v.Password)
			if encrypted && problem != "" {
				where := ""
				if v.file != "" {
					where = " (" + v.file + ")"
				}
				why := "its password is encrypted and cannot be decrypted: " + problem
				if len(v.headers) == 0 {
					s.notes = append(s.notes, "settings.xml server "+v.ID+where+" skipped: "+why)
					continue
				}
				v.Username, v.Password = "", ""
				v.withheld = "settings.xml server " + v.ID + where + " sent its headers only: " + why
				kept = append(kept, v)
				continue
			}
			v.Username, v.Password = strings.TrimSpace(v.Username), plain
		}
		kept = append(kept, v)
	}
	s.Servers = kept
	for i := range s.Proxies {
		p := &s.Proxies[i]
		if p.unresolved != "" {
			continue
		}
		plain, encrypted, problem := master.decrypt(p.Password)
		if !encrypted || problem == "" {
			p.Password = plain
		} else {
			p.undecryptable = "its password is encrypted and cannot be decrypted: " + problem
		}
	}
}

// readMavenSettings reads one settings.xml and expands ${env.X} and
// ${user.home}. A missing file is empty unless required (named with -s).
func readMavenSettings(file, home string, required bool) (settings, error) {
	var s settings
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) && !required {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("Maven settings %s: %w", file, err)
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.CharsetReader = knownCharset
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("invalid Maven settings %s", file)
	}
	for i := range s.Servers {
		s.Servers[i].expand(home)
	}
	for i := range s.Mirrors {
		m := &s.Mirrors[i]
		m.unresolved = interpolate(home, &m.ID, &m.URL, &m.MirrorOf)
	}
	s.interpolateProxies(home)
	s.interpolateProfiles(home)
	return s, nil
}

func (s *settings) interpolateProfiles(home string) {
	for i := range s.Profiles {
		s.Profiles[i].interpolate(home)
	}
	for i := range s.ActiveProfiles {
		interpolate(home, &s.ActiveProfiles[i])
	}
}

// readProperties reads an sbt credentials file as sbt's
// Credentials.loadCredentials does: a java.util.Properties file whose values
// sbt trims, with the first of several key names that is set.
func readProperties(path string) (string, server, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", server{}, err
	}
	// sbt loads it from an InputStream (IO.load): ISO-8859-1.
	props := javaprops.Map(javaprops.Latin1(data))
	get := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := props[k]; ok {
				// Java's String.trim: every character up to the space.
				return strings.TrimFunc(v, func(r rune) bool { return r <= ' ' })
			}
		}
		return ""
	}
	c := server{Username: get("user", "user.name", "username"), Password: get("password", "pwd", "pass", "passwd")}
	return get("host", "hostname"), c, nil
}

// mirrorMatches reports whether Maven takes m for repo, but for an exact ID,
// which goes first (mirrored): DefaultMirrorSelector of maven-resolver, read
// and called with its versions 1.9 and 2.0 (#280).
func mirrorMatches(m mirror, repo model.Repository) bool {
	return m.servesDefaultLayout() && mirrorOfMatches(m.MirrorOf, repo)
}

func mirrorOfMatches(pattern string, repo model.Repository) bool {
	scheme, host := "", ""
	if u, err := url.Parse(repo.URL); err == nil {
		scheme, host = strings.ToLower(u.Scheme), u.Hostname()
	}
	external := host != "" && host != "localhost" && host != "127.0.0.1" && scheme != "file"
	match := false
	for _, entry := range strings.Split(pattern, ",") {
		switch entry = strings.TrimSpace(entry); {
		case entry == "":
		case entry == repo.ID:
			return true
		case entry == "!"+repo.ID:
			return false
		case entry == "*",
			entry == "external:*" && external,
			entry == "external:http:*" && external && (scheme == "http" || scheme == "dav" || scheme == "dav+http"):
			match = true
		}
	}
	return match
}

// servesDefaultLayout reports whether mirrorOfLayouts admits the default
// layout, the one of every Maven repository jvmup reads. Maven trims the
// entries of mirrorOf, not these.
func (m mirror) servesDefaultLayout() bool {
	layouts := strings.TrimSpace(m.MirrorOfLayouts)
	if layouts == "" {
		return true
	}
	match := false
	for _, layout := range strings.Split(layouts, ",") {
		switch layout {
		case "!default":
			return false
		case "default":
			return true
		case "*":
			match = true
		}
	}
	return match
}

// blocked reports whether the tool refuses the repositories m stands in for
// (Maven's own settings.xml blocks external http:// ones so). The resolver
// Ant tasks do not read <blocked> (their sources), nor does Maven before
// 3.8.1, which brought it; JBang and the Clojure CLI do, through MIMA.
func (s *settings) blocked(m mirror) bool {
	return !s.ignoresBlocked && strings.EqualFold(strings.TrimSpace(m.Blocked), "true")
}

// effective returns the repository that serves r: its mirror, if any. A
// mirror whose settings could not be expanded is an error; looking in r
// instead would bypass the mirror. The tool reads a mirror as it reads r
// (model.Repository's Client).
func (s *settings) effective(r model.Repository) (model.Repository, error) {
	m, err := s.mirrored(r)
	m.Client = r.Client
	return m, err
}

func (s *settings) mirrored(r model.Repository) (model.Repository, error) {
	if s.noMavenSettings(r) {
		return r, nil
	}
	for _, m := range s.coursierMirrors {
		if mr, ok := m.replace(r, s.writtenURL(r)); ok {
			return mr, nil
		}
	}
	// Maven mirrors only replace Maven-layout repositories.
	if r.Ivy() || s.mirrorMode == noMirrors && !wrapperCheck(r) {
		return r, nil
	}
	use := func(m mirror) (model.Repository, error) {
		if m.unresolved != "" {
			return r, fmt.Errorf("settings.xml mirror %s: %s is not defined", m.ID, m.unresolved)
		}
		if s.blocked(m) {
			return r, fmt.Errorf("settings.xml mirror %s blocks this repository", m.ID)
		}
		return model.Repository{ID: m.ID, URL: m.URL}, nil
	}
	if s.mirrorMode == coursierMirrors && !wrapperCheck(r) {
		// Coursier compares the URL as written, its query included.
		root := r.URL
		if written := s.writtenURL(r); written != "" {
			root = written
		}
		for _, m := range s.Mirrors {
			if coursierMirrorOf(m.MirrorOf, root) {
				return use(m)
			}
		}
		return r, nil
	}
	// Maven gives an exact repository ID precedence over the first wildcard.
	for _, m := range s.Mirrors {
		if r.ID != "" && strings.TrimSpace(m.MirrorOf) == r.ID && m.servesDefaultLayout() {
			return use(m)
		}
	}
	for _, m := range s.Mirrors {
		if mirrorMatches(m, r) {
			return use(m)
		}
	}
	return r, nil
}

// wrapperCheck reports whether r is the repository jvmup checks the Gradle
// wrapper version in. That lookup is jvmup's own, not the build tool's, so
// Maven's mirror rule applies to it for every build, which lets a
// settings.xml mirror stand in for repo.gradle.org behind a firewall.
func wrapperCheck(r model.Repository) bool {
	return r.ID == "gradle-releases" && strings.TrimSuffix(r.URL, "/") == "https://repo.gradle.org/gradle/libs-releases"
}

// coursierSettingsMirrors replaces the mirrors with those of the one
// settings.xml coursier reads, keeping those coursier can use. A file
// that cannot be read gives a warning, as coursier ignores it.
func (s *settings) coursierSettingsMirrors(home string) {
	file := coursierSettingsFile(home, os.Getenv)
	s.Mirrors = nil
	if file == "" {
		return
	}
	cs, err := readMavenSettings(file, home, false)
	if err != nil {
		s.warnings = append(s.warnings, "settings.xml mirrors of "+file+" not used: the file cannot be read")
		return
	}
	for _, m := range cs.Mirrors {
		if m.usedByCoursier() {
			s.Mirrors = append(s.Mirrors, m)
		}
	}
}

// unusedMirror names the settings.xml mirror that Maven's rule would apply
// to r when the build tool does not use settings.xml mirrors, for errors:
// people who relied on it learn why the repository itself was asked.
func (s *settings) unusedMirror(r model.Repository) string {
	ivy := s.noMavenSettings(r)
	if s.mirrorMode != noMirrors && !ivy || r.Ivy() || wrapperCheck(r) {
		return ""
	}
	who := toolName(s.tool)
	if ivy {
		who = ivyName(s.tool)
	}
	for _, m := range s.Mirrors {
		if m.unresolved == "" && mirrorMatches(m, r) {
			return "settings.xml mirror " + m.ID + " not used: " + who + " does not read settings.xml mirrors"
		}
	}
	return ""
}

// noMavenSettings reports whether the build tool reads repository r
// without Maven's settings.xml, which jvmup reads for the tool's other
// repositories: Ivy in Ant and Groovy Grape scripts reads neither its
// mirrors nor its servers (observed with Ant 1.10.18 and Ivy 2.5.3 and
// 2.6.0, and Groovy 6.0.1), while the Resolver Ant tasks and JBang do.
func (s *settings) noMavenSettings(r model.Repository) bool {
	return r.ReadByIvy() && (s.tool == "ant" || s.tool == "scripts")
}

// ivyName names the Ivy of a tool in messages.
func ivyName(tool string) string {
	if tool == "scripts" {
		return "Groovy Grape"
	}
	return "Ivy"
}

// noCoursierCredentials are the build tools that read none of coursier's
// credentials: Gradle and Maven (observed with Gradle 8.5 and 9.9.4, and
// Maven 3.8.8 and 3.10.3: with COURSIER_CREDENTIALS naming the
// repository's host, its 401 went unanswered), and the others that do not
// resolve with coursier but with maven-resolver, Ivy or a client of their
// own (read in their sources, not observed). jvmup does not send them
// either; a 401 names them (authHint). The tools that resolve with
// coursier read them (coursierTools; sbt sends none of them and has its
// own rule), and so does jvmup for a model of a tool it does not know.
var noCoursierCredentials = map[string]bool{
	"maven": true, "gradle": true, "leiningen": true, "clojure": true, "scripts": true, "ant": true,
	"jeka": true, "bld": true, "amper": true, "buck2": true, "please": true,
}

// credentials returns the credentials for repository id at u; a later
// source overrides an earlier one: sbt credentials files and coursier
// credentials (by host), settings.xml servers (by ID), Gradle properties (by
// ID, for repositories a Gradle build declared) and JVMUP_REPO_<ID>_*. The
// note explains a settings.xml server entry that was ignored.
func (s *settings) credentials(id string, u *url.URL, declared bool) (server, string) {
	return s.repoCredentials(model.Repository{ID: id}, s.scope(id), u, declared)
}

// credScope is what a Bazel repository's installs read besides the
// repository's own credentials: how they read ~/.netrc ("coursier",
// "resolver" or ""), and whether their resolvers differ (mixed), when no
// resolver's own credentials apply. A mirror keeps the scope of the
// repository it replaces.
type credScope struct {
	netrc string
	mixed bool
	// scalafmt: a repository of sbt-scalafmt's scalafmt-dynamic, whose
	// coursier picks coursier's own credentials (scalafmtAuto).
	scalafmt bool
	// urlLogin: the tool sends the user and password in the repository's
	// URL, if no other login goes (Client.getOnce sets it) (#253).
	urlLogin bool
}

func (s *settings) scope(id string) credScope {
	return credScope{netrc: s.bazelNetrc[id], mixed: s.bazelMixed[id]}
}

// repoCredentials is credentials for repository repo with scope sc: Ivy's
// <credentials> go only to repositories read through Ivy, and a repository
// that Ivy reads in an Ant or script build gets no settings.xml server
// (noMavenSettings).
func (s *settings) repoCredentials(repo model.Repository, sc credScope, u *url.URL, declared bool) (server, string) {
	id := repo.ID
	netrcMode := sc.netrc
	var c server
	// Ivy in Ant and Groovy Grape reads none of the host credentials jvmup
	// reads for other tools (sbt's and coursier's) nor settings.xml: only
	// its <credentials>, and JVMUP_REPO_<ID>_* (#43).
	ivyOnly := s.noMavenSettings(repo)
	// sbt-scalafmt's scalafmt-dynamic reads coursier's credentials and the
	// project's own (model.ClientScalafmtDynamic), none of the others.
	scalafmt := repo.Client == model.ClientScalafmtDynamic
	// ~/.netrc (Bazel's maven and gradle resolvers), matched by host name,
	// comes first: every other source but the sbt files overrides it.
	if netrcMode == "resolver" && !ivyOnly && !scalafmt {
		if e, ok := s.resolverNetrc(u); ok {
			c = e
		}
	}
	// sbt's Ivy, and its coursier before 2.1.27, never match an entry for
	// host:port, from a credentials file too (sbtHostMatches) (#80).
	portAware := s.tool != "sbt" || !s.sbtHostOnly() && !repo.ReadByIvy()
	// Of the tools, only sbt reads ~/.sbt: a login of the tool's own for u,
	// the URL's, a ~/.netrc entry above or an entry of its coursier, which coursierHops
	// sends once u asks (to a repository without a client, coursierLoop), is
	// not replaced by one from there (#249), nor by half of one, with a
	// JVMUP_REPO_<ID>_* variable for the other half (#253).
	sbtFiles := !ivyOnly && !scalafmt && !c.sends() && (s.tool == "sbt" || !sc.urlLogin) &&
		(repo.Client != "" || !s.coursierHasEntry(sc, u, writtenScheme(repo.URL, u)))
	if hc, ok := s.hostFile(u.Host); ok && portAware && sbtFiles {
		c = hc
	} else if hc, ok := s.hostFile(u.Hostname()); ok && sbtFiles {
		c = hc
	}
	// sbt hands them to its coursier, which before 2.1.27 sends none to a
	// URL whose scheme is not written in lower case (observed with sbt
	// 1.9.9) (#120).
	fileNote := ""
	if written := writtenScheme(repo.URL, u); c.sends() && s.sbtHostOnly() && !repo.ReadByIvy() && !scalafmt && written != strings.ToLower(written) {
		fileNote = fmt.Sprintf("credentials from %s not sent: %s", c.source, lowerSchemeWhy(strings.ToLower(written)))
		c = server{}
	}
	// Realm-bound coursier entries wait for a challenge naming the realm;
	// a tool that resolves with coursier holds them all back
	// (autoFor), and so the ~/.netrc entries rules_jvm_external's
	// coursier takes after coursier's own (observed with 6.7).
	if cc, ok := s.coursierFor(u, ""); ok && !ivyOnly && !s.coursierHeld && !sc.mixed {
		c = cc
	} else if netrcMode == "coursier" && !s.coursierHeld {
		for _, cc := range s.netrcCoursier {
			if cc.matchesAs(u, writtenScheme(repo.URL, u)) {
				c = server{Username: cc.username, Password: cc.password, source: cc.source}
				break
			}
		}
	}
	note := fileNote
	// withheld is true when the settings.xml server's username and
	// password are held back (note says why).
	withheld := false
	serverID, kotlinScript := id, repo.Client == model.ClientKotlinScript
	if kotlinScript && declared && (id == extract.HostID(u) || id == model.MavenCentral.ID) {
		// Without a maven_repository_id in the script, which goes as the ID (#245).
		if k := kotlinRepositoryID(repo.URL); slices.ContainsFunc(s.Servers, func(v server) bool { return v.ID == k }) {
			serverID = k
		}
	}
	refusal := ""
	for _, v := range s.Servers {
		if v.ID == serverID && !readsServers(s.tool) && !scalafmt && s.ownLogin(c, sc, u, writtenScheme(repo.URL, u)) {
			break
		}
		if v.ID == serverID && !ivyOnly && !scalafmt {
			if kotlinScript {
				// Its resolver takes only the username and the password of a
				// server (observed with 2.5.0) (#240).
				if v.headers = nil; v.Username == "" {
					continue
				}
			}
			if s.wagonReads(repo) {
				v = v.withWagon()
			}
			// An unexpanded ${env.X} is never sent: the entry is ignored.
			if v.unresolved != "" {
				note = fmt.Sprintf("settings.xml server %s ignored: %s is not defined", serverID, v.unresolved)
				if v.file != "" {
					note = fmt.Sprintf("settings.xml server %s (%s) ignored: %s is not defined", serverID, v.file, v.unresolved)
				}
			} else if !readsServers(s.tool) {
				if refusal = s.unreadRefusal(v, u); refusal == "" {
					c = s.unreadServer(v, u)
					note, withheld = v.withheld, v.withheld != ""
				}
			} else {
				c = v
				c.settingsServer = true
				c.source = "settings.xml server " + serverID
				if v.file != "" {
					c.source += " (" + v.file + ")"
				}
				switch why := s.originRefusal(v, u); {
				case v.withheld != "":
					note, withheld = v.withheld, true
				case why != "":
					// Maven 3.10 still sends the headers.
					c.Username, c.Password = "", ""
					note, withheld = why, true
				case v.literal != "" && len(c.headers) > 0:
					note = c.source + ": " + v.literal + " in a header value is not defined, so the value was sent as written, as Maven sends it"
				}
				if !withheld {
					c.originWarning = s.originWarning(v, u)
				}
			}
			break
		}
	}
	// sbt's own credentials for the host win over the sources above, as
	// the build's credentials do; sbt's coursier and Ivy pick one of them at
	// each request (autoFor, ivyFor), so none of those goes in its place
	// (#53).
	// JVMUP_REPO_<ID>_USERNAME or _PASSWORD alone overrides that field of
	// the host's entry without a realm, else of its first, sent with the
	// first request as before.
	if s.tool == "sbt" && !scalafmt {
		var picked *model.Credential
		for i, bc := range s.build {
			if sbtHostCredential(bc) && s.sbtHostMatches(bc, repo, u) &&
				(picked == nil || picked.Realm != "" && bc.Realm == "") {
				picked = &s.build[i]
			}
		}
		if picked != nil {
			c, note, withheld, refusal = server{}, "", false, ""
			_, envUser := os.LookupEnv(envPrefix(id) + "USERNAME")
			_, envPass := os.LookupEnv(envPrefix(id) + "PASSWORD")
			if envUser || envPass {
				c = fromBuild(*picked)
			}
		}
	}
	if bc, ok := s.buildCredential(repo, u, declared, ivyOnly); ok {
		c = bc
	} else if s.gradle != nil && declared && gradleIdentity(id) {
		user, hasUser := s.gradle[id+"Username"]
		pass, hasPass := s.gradle[id+"Password"]
		// Empty placeholders never replace credentials from another source.
		if hasUser && hasPass && user.value != "" {
			// Without the repository's authentication { }, as Gradle
			// sends them with none: after a 401 that asks for Basic
			// authentication (#147).
			c = server{Username: user.value, Password: pass.value, source: "Gradle properties " + id + "Username and " + id + "Password", afterBasic: true}
		}
	}
	if refusal != "" && note == "" && !c.sends() {
		c.refusal, note, withheld = refusal, refusal, true
	}
	prefix := envPrefix(id)
	_, hasUser := os.LookupEnv(prefix + "USERNAME")
	_, hasPass := os.LookupEnv(prefix + "PASSWORD")
	if c.unread && hasUser && hasPass {
		// Nothing of the server goes with them; one alone completes its
		// login, which waits as before.
		c = server{}
	}
	if hasPass && !hasUser && len(c.headers) > 0 && c.Username == "" && c.digestUser == "" {
		// A password without a username is not sent, and takes no header
		// away (#240).
		return c, note
	}
	if (hasUser || hasPass) && withheld {
		// The variables are sent in place of what was held back.
		note = ""
	}
	if hasUser || hasPass {
		// The variables win over a build's Authorization header, and are
		// sent with the first request.
		if c.digestOnly {
			c.Username, c.Password, c.unsent, c.digestOnly = c.digestUser, c.digestPassword, false, false
		}
		c.realm, c.optional, c.coursierRedirects, c.ivy, c.afterBasic, c.netrcHost, c.fails = "", false, false, false, c.unread, false, ""
		c.refusal = ""
		c.build, c.settingsServer = false, false
		c.headers = maps.Clone(c.headers)
		maps.DeleteFunc(c.headers, func(name, _ string) bool { return strings.EqualFold(name, "Authorization") })
		c.extraAuthorization = ""
	}
	if hasUser || hasPass {
		c.originWarning = ""
	}
	if user, ok := os.LookupEnv(prefix + "USERNAME"); ok {
		c.Username = user
		c.source = prefix + "USERNAME"
		c.passOnRedirect = false
	}
	if pass, ok := os.LookupEnv(prefix + "PASSWORD"); ok {
		c.Password = pass
		c.source = prefix + "PASSWORD"
		c.passOnRedirect = false
	}
	return c, note
}

// kotlinForbidden are the characters Kotlin's script resolver replaces in a
// repository's URL to make its ID.
var kotlinForbidden = strings.NewReplacer("/", "_", `\`, "_", ":", "_", "<", "_", ">", "_", `"`, "_", "|", "_", "?", "_", "*", "_")

// kotlinRepositoryID is the ID that a Kotlin script's repository at raw has for
// a settings.xml server (MavenDependenciesResolver, observed with 2.5.0). That
// of a URL with a user and password holds them, and does not matter: they win
// over the server's (#240).
func kotlinRepositoryID(raw string) string { return kotlinForbidden.Replace(raw) }

// buildCredential returns the credentials the build tool resolved for the
// repository: by its ID when it was declared (not a mirror) and, if the entry
// names a host, is on that host; else by host. Ivy's entries count only for
// a repository read through Ivy (ivy); which of a host's entries is sent is
// decided by the challenge (ivyFor). An entry for a client (model.
// Credential's Client) goes only to repositories of that client, and a
// repository of sbt-scalafmt's scalafmt-dynamic gets only those.
// An entry keyed to a repository ID goes only to the repository of that
// ID and scope (model.Repository's Scope), and of that URL when it names
// one. Entries without a username or a header are ignored, unless Unsent
// or Fails.
func (s *settings) buildCredential(repo model.Repository, u *url.URL, declared, ivyOnly bool) (server, bool) {
	id, scope, ivy, client := repo.ID, repo.Scope, repo.ReadByIvy(), repo.Client
	var byHost *model.Credential
	for i, bc := range s.build {
		// The user information of a URL goes as the tool sends it
		// (urlUserinfo), never as the build's credentials.
		if bc.Empty() && !bc.Unsent && bc.Fails == "" || bc.FromURL != "" || bc.Ivy && !ivy || ivyOnly && !bc.Ivy {
			continue
		}
		// sbt's own are picked at each request, by URL and realm, by its
		// coursier (autoFor) or Ivy (ivyFor).
		if s.tool == "sbt" && sbtHostCredential(bc) {
			continue
		}
		if bc.Client != "" && bc.Client != client || client == model.ClientScalafmtDynamic && bc.Client != client {
			continue
		}
		sameHost := strings.EqualFold(bc.Host, u.Host) || strings.EqualFold(bc.Host, u.Hostname())
		if bc.Ivy {
			// Ivy keeps the hosts it has entries for as written and looks a
			// URL's host up in them, case and all
			// (CredentialsStore.hasCredentials), before Ivy over HttpClient
			// authenticates (#111).
			sameHost = bc.Host == javaHost(u)
		}
		if bc.RepositoryID != "" {
			// An ID-keyed entry that names a host is only sent there.
			sameURL := bc.RepositoryURL == "" || strings.TrimRight(bc.RepositoryURL, "/") == strings.TrimRight(strings.TrimSpace(repo.URL), "/")
			// One declaration of the repository with credentials in its URL
			// and one without are two (model.Credential's
			// RepositoryURLCredentials): Gradle's credentials go to the one
			// they were resolved for.
			urlCreds := repo.URLUserinfo || repo.QueryCredentials != ""
			if bc.RepositoryURL != "" && (bc.RepositoryURLCredentials && !urlCreds || s.tool == "gradle" && bc.RepositoryURLCredentials != urlCreds) {
				sameURL = false
			}
			if declared && id != "" && bc.RepositoryID == id && bc.RepositoryScope == scope && sameURL && (bc.Host == "" || sameHost) {
				c := fromBuild(bc)
				c.gradleHeader = s.tool == "gradle" && len(c.headers) > 0
				return c, true
			}
			continue
		}
		if byHost == nil && sameHost {
			byHost = &s.build[i]
		}
	}
	if byHost != nil {
		return fromBuild(*byHost), true
	}
	return server{}, false
}

// urlUserinfo returns the user and password, as written, that the build
// wrote into the URL of repository r (model.Credential.FromURL), when r
// was declared, not a mirror standing in for it.
func (s *settings) urlUserinfo(r model.Repository, declared bool) (user, pass string, ok bool) {
	if !declared {
		return "", "", false
	}
	if bc, ok := s.fromURL(r); ok && (bc.Username != "" || bc.Password != "") {
		return bc.Username, bc.Password, true
	}
	return "", "", false
}

// writtenUserinfo is the URL of repository r with the userinfo it was
// written with, which the exporter moved to the build's credentials
// (fromURL), decoded as java.net.URI decodes it; nil when the URL does not
// parse. Maven's redirectMode SAME_AUTHORITY compares it (#167).
func (s *settings) writtenUserinfo(r model.Repository) *url.URL {
	u, err := url.Parse(strings.TrimSpace(r.URL))
	if err != nil {
		return nil
	}
	if bc, ok := s.fromURL(r); ok && u.User == nil && (bc.Username != "" || bc.Password != "") {
		dec := func(v string) string {
			if d, err := url.PathUnescape(v); err == nil {
				return d
			}
			return v
		}
		u.User = url.User(dec(bc.Username))
		if bc.Password != "" {
			u.User = url.UserPassword(dec(bc.Username), dec(bc.Password))
		}
	}
	return u
}

// urlQuery returns the query, as written, of the URL of repository r,
// whose credential parameters the model's URL lost
// (model.Credential.Query), when r was declared, not a mirror standing in
// for it.
func (s *settings) urlQuery(r model.Repository, declared bool) (string, bool) {
	if !declared {
		return "", false
	}
	if bc, ok := s.fromURL(r); ok && bc.Query != "" {
		return bc.Query, true
	}
	return "", false
}

// writtenURL is the URL of repository r as the build wrote it, with the
// credential parameters of its query (model.Credential.Query) back in, or
// "" when it had none.
func (s *settings) writtenURL(r model.Repository) string {
	bc, ok := s.fromURL(r)
	if !ok || bc.Query == "" {
		return ""
	}
	u := strings.TrimSpace(r.URL)
	head, fragment, hasFragment := strings.Cut(u, "#")
	head, _, _ = strings.Cut(head, "?")
	written := head + "?" + bc.Query
	if hasFragment {
		written += "#" + fragment
	}
	return written
}

// fromURL returns the credential taken from the URL of repository r, when
// this declaration of it had one (another of the same repository may not).
func (s *settings) fromURL(r model.Repository) (model.Credential, bool) {
	if !r.URLUserinfo && r.QueryCredentials == "" {
		return model.Credential{}, false
	}
	for _, bc := range s.build {
		if bc.FromURL != "" && bc.RepositoryID == r.ID && strings.TrimRight(bc.FromURL, "/") == strings.TrimRight(strings.TrimSpace(r.URL), "/") {
			return bc, true
		}
	}
	return model.Credential{}, false
}

func fromBuild(bc model.Credential) server {
	c := server{Username: bc.Username, Password: bc.Password, headers: bc.Headers, extraAuthorization: bc.ExtraAuthorization,
		source: bc.Source, realm: bc.Realm, optional: bc.Optional, ivy: bc.Ivy,
		coursierRedirects: bc.CoursierRedirects, passOnRedirect: bc.PassOnRedirect, httpsOnly: bc.HTTPSOnly, unsent: bc.Unsent,
		digestOnly: bc.Unsent && bc.DigestOnly, afterBasic: bc.AfterBasic, fails: bc.Fails, build: true}
	if c.digestOnly {
		// Not sent, but kept for JVMUP_REPO_<ID>_USERNAME or …PASSWORD
		// alone to complete.
		c.digestUser, c.digestPassword, c.Username, c.Password = c.Username, c.Password, "", ""
	}
	return c
}

// ivyFor returns the Ivy entry for host (on any port) whose realm is
// exactly realm (ivyRealm), "" for a challenge that names none, as Ivy's
// CredentialsStore looks up realm@host; the last of equal entries wins.
// sbt's Ivy (useCoursier := false) holds sbt's credentials and, without an
// entry for the realm, answers with the host's entry without a realm
// (IvyAuthenticator in sbt's Ivy 2.3.0-sbt-77cc781; observed with sbt
// 1.11.7: an entry without a realm answered a challenge for realm R, one
// for realm R a challenge without a realm did not) (#53). The realms of
// the host's entries are returned for messages.
//
// The store is a HashMap keyed by the host as the entry writes it, so
// host must be the one Ivy asks for, case and all (ivyHost): the URL's
// host as written over the JDK, in lower case over HttpClient (observed
// with Ivy 2.6.0 over JDK 21.0.13 and over HttpClient 4.5.14; sbt's Ivy
// 2.3.0-sbt-77cc781 keys its store the same way, by its bytecode) (#111).
func (s *settings) ivyFor(host, realm string) (cred server, ok bool, realms []string) {
	var fallback server
	var hasFallback bool
	for _, bc := range s.build {
		// Ivy and sbt's Ivy compare the host in the same case (#104, #111).
		if s.tool == "sbt" && !sbtHostCredential(bc) || s.tool != "sbt" && !bc.Ivy || bc.Empty() || bc.Host != host {
			continue
		}
		if !slices.Contains(realms, bc.Realm) {
			realms = append(realms, bc.Realm)
		}
		if ivyRealm(bc.Realm) == realm {
			cred, ok = fromBuild(bc), true
		}
		if ivyRealm(bc.Realm) == "" && s.tool == "sbt" {
			fallback, hasFallback = fromBuild(bc), true
		}
	}
	if !ok && hasFallback {
		return fallback, true, realms
	}
	return cred, ok, realms
}

// ivyEntries reports whether Ivy over the JDK has an entry for some host
// (ivyFor): sbt's credentials for sbt, Ivy's <credentials> otherwise.
func (s *settings) ivyEntries() bool {
	return slices.ContainsFunc(s.build, func(bc model.Credential) bool {
		return (s.tool == "sbt" && sbtHostCredential(bc) || s.tool != "sbt" && bc.Ivy) && !bc.Empty()
	})
}

// hostFile returns the entry of an sbt credentials file in ~/.sbt for
// host: in the same case for sbt, which compares it so (sbtHostMatches),
// else in any case.
func (s *settings) hostFile(host string) (server, bool) {
	if s.tool == "sbt" {
		hc, ok := s.hostsExact[host]
		return hc, ok
	}
	hc, ok := s.hosts[strings.ToLower(host)]
	return hc, ok
}

// sbtHostOnly reports whether sbt's coursier compares the host of its
// credentials, as written, with the URL's (before 2.1.27,
// coursierCredential.hostOnly).
func (s *settings) sbtHostOnly() bool {
	return s.tool == "sbt" && s.coursierOlder(credScope{}, "2.1.27")
}

// sbtHostMatches reports whether sbt's credential bc is for u's host as
// sbt reads repo: by host name, and also as host:port for sbt's coursier
// from 2.1.27 (sbtHostOnly); sbt's Ivy never takes host:port (ivyFor;
// observed with sbt 1.11.7 and 1.13.2) (#80). Both compare the host in the
// same case (observed with sbt 1.13.1 and 1.13.2) (#104).
func (s *settings) sbtHostMatches(bc model.Credential, repo model.Repository, u *url.URL) bool {
	return bc.Host == u.Hostname() || !s.sbtHostOnly() && !repo.ReadByIvy() && bc.Host == u.Host
}

// sbtPortNote explains sbt's credentials for u's host that sbt does not
// send to repository repo: ones that name a port, as its Ivy, and its
// coursier before 2.1.27, match credentials by host name alone (#80), and
// ones for the host in another case (#104). scalafmt-dynamic reads none of
// them.
func (s *settings) sbtPortNote(repo model.Repository, u *url.URL) string {
	if s.tool != "sbt" || u == nil || repo.Client == model.ClientScalafmtDynamic {
		return ""
	}
	reader := "sbt's coursier"
	if repo.ReadByIvy() {
		reader = "sbt's Ivy"
	}
	for _, bc := range s.build {
		if !sbtHostCredential(bc) || s.sbtHostMatches(bc, repo, u) {
			continue
		}
		host, port, err := net.SplitHostPort(bc.Host)
		if err != nil {
			host, port = bc.Host, ""
		}
		switch {
		case port != "" && (s.sbtHostOnly() || repo.ReadByIvy()) && host == u.Hostname():
			return fmt.Sprintf("%s (%s) not sent: %s matches credentials by host name alone, without a port; write the host as %s", bc.Host, bc.Source, reader, u.Hostname())
		case strings.EqualFold(bc.Host, u.Hostname()) || strings.EqualFold(bc.Host, u.Host) && !s.sbtHostOnly() && !repo.ReadByIvy():
			return fmt.Sprintf("%s (%s) not sent: %s compares the host in the same case; write it as in the repository's URL", bc.Host, bc.Source, reader)
		}
	}
	// An entry of a credentials file of ~/.sbt for the host in another
	// case (hostFile).
	for _, h := range slices.Sorted(maps.Keys(s.hostsExact)) {
		if _, ok := s.hostFile(u.Hostname()); ok {
			break
		}
		if strings.EqualFold(h, u.Hostname()) {
			return fmt.Sprintf("%s (%s) not sent: sbt compares the host in the same case; write it as in the repository's URL", h, s.hostsExact[h].source)
		}
	}
	return ""
}

// ivyEntryHosts returns the hosts of Ivy's entries (as ivyFor picks them)
// that are host in another case, for messages.
func (s *settings) ivyEntryHosts(host string) []string {
	var out []string
	for _, bc := range s.build {
		if s.tool == "sbt" && !sbtHostCredential(bc) || s.tool != "sbt" && !bc.Ivy || bc.Empty() {
			continue
		}
		if bc.Host != host && strings.EqualFold(bc.Host, host) && !slices.Contains(out, bc.Host) {
			out = append(out, bc.Host)
		}
	}
	return out
}

// ivyHost is the host Ivy looks u's credentials up by: java.net.URL's
// getHost (javaHost), which the JDK's Authenticator is asked with, or over
// Apache HttpClient that host in lower case, as AuthScope keeps it.
func ivyHost(u *url.URL, httpClient bool) string {
	if httpClient {
		return strings.ToLower(javaHost(u))
	}
	return javaHost(u)
}

// javaHost is java.net.URL's getHost: the host as written, an IPv6 address
// in brackets.
func javaHost(u *url.URL) string {
	h := u.Hostname()
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}

// ivyRealm is the realm as Ivy's credentials key (Credentials.buildKey)
// holds it, of an entry or of a challenge: none ("") when it is empty or
// only white space (String.trim: U+0000 to U+0020), else as written, so
// realm="" and realm=" " ask for the entry without a realm, and an entry
// for realm " " is one without a realm (checked with Ivy 2.6.0 over the
// JDK and HttpClient 4.5.14, and in Ivy 2.3.0-sbt-77cc781) (#98).
func ivyRealm(r string) string {
	if strings.TrimFunc(r, func(c rune) bool { return c <= ' ' }) == "" {
		return ""
	}
	return r
}

// sbtHostCredential reports whether bc is one of sbt's credentials
// (sbt's allCredentials, keyed by host and realm), not one keyed to a
// repository or written into a URL.
func sbtHostCredential(bc model.Credential) bool {
	return bc.RepositoryID == "" && bc.FromURL == "" && !bc.Ivy && bc.Client == "" && bc.Username != ""
}

// autoCredentials are the credentials the tool's coursier picks by URL
// and realm (CacheUrl's autoCredentials) for a repository of scope sc:
// coursier's own for scalafmt-dynamic (scalafmtAuto); sbt's own for sbt;
// coursier's, and after them the ~/.netrc entries of rules_jvm_external's
// coursier (observed with 6.7), for a tool that resolves with coursier.
func (s *settings) autoCredentials(sc credScope) []coursierCredential {
	if sc.scalafmt {
		return s.scalafmtAuto
	}
	if s.tool == "sbt" {
		return s.sbtAuto
	}
	var entries []coursierCredential
	if !sc.mixed {
		entries = s.coursier
	}
	if sc.netrc == "coursier" {
		entries = append(slices.Clip(entries), s.netrcCoursier...)
	}
	return entries
}

// coursierHasEntry reports whether the tool resolves with coursier, outside
// sbt, and its coursier has an entry for u in scope sc (autoCredentials), for
// any realm: an entry whose realm u does not name is not sent, and nothing
// goes in its place, as in the build (#249).
func (s *settings) coursierHasEntry(sc credScope, u *url.URL, scheme string) bool {
	return s.coursierHeld && slices.ContainsFunc(s.autoCredentials(sc), func(cc coursierCredential) bool {
		return cc.matchesAs(u, scheme)
	})
}

// oldHops reports whether the coursier that reads a repository of scope
// sc is older than 2.1.26, whose CacheUrl keeps an entry it picks at a
// 4xx held back (DirectCredentials.authentication, optional) and asks
// again without credentials when a 4xx names a realm it had not seen
// (authRealm), so a lookup sends one more request without them:
// scalafmt-dynamic's (observed with sbt-scalafmt 2.5.6), and sbt's before
// sbt 2.0.10 and 1.13.2 (from the bytecode of coursier 2.1.24 to
// 2.1.25-M26, of 2.1.26, which takes the entry as not optional, and of the
// coursier in sbt 1.13.1; observed with sbt 1.13.1 and 2.0.9, and 1.13.2
// and 2.1.0, against a logging repository) (#80); and the tool's coursier
// before 2.1.26 for the other tools (observed with Mill 1.1.10 and 1.4.1)
// (#104).
func (s *settings) oldHops(sc credScope) bool {
	return s.coursierOlder(sc, "2.1.26")
}

// readsScalaCliCredentials reports whether the tool's coursier reads the
// repositories.credentials of scala-cli's configuration: coursier
// 2.1.0-RC1 and later (from the bytecode of coursier-cache 2.1.0-M7 and
// 2.1.0-RC1), so not Pants' default before Pants 2.18 nor
// rules_jvm_external before 5.0; for sbt, scalafmt-dynamic's (2.1.24), as
// sbt sends none of coursier's own (observed with sbt 1.9.9) (#120).
func (s *settings) readsScalaCliCredentials() bool {
	switch {
	case s.tool == "sbt":
		return true
	case s.bazel != nil && s.bazel.coursier != "":
		return !coursierBefore(s.bazel.coursier, "2.1.0-RC1")
	case s.bazel != nil:
		return !s.bazel.before("5.0")
	}
	return s.coursierTool && !coursierBefore(s.coursierVersion, "2.1.0-RC1")
}

// coursierOlder reports whether the coursier that reads a repository of
// scope sc is older than version than: scalafmt-dynamic's (2.1.24), or
// the tool's when it resolves with coursier (toolCoursier) (#104).
func (s *settings) coursierOlder(sc credScope, than string) bool {
	if sc.scalafmt {
		return coursierBefore(scalafmtCoursier, than)
	}
	return s.coursierTool && coursierBefore(s.coursierVersion, than)
}

// autoFor returns the first of the tool's coursier credentials
// (autoCredentials) that coursier's DirectCredentials.autoMatches(u,
// realm) takes: one for u without a realm or, when the challenge names a
// realm, with that realm. Coursier holds it back until the repository
// asks (optional, the default of DirectCredentials) and drops it at any
// redirect unless it passes on. scheme is u's scheme as written
// (coursierCredential.matchesAs).
func (s *settings) autoFor(u *url.URL, scheme, realm string, sc credScope) (server, bool) {
	for _, cc := range s.autoCredentials(sc) {
		if (cc.realm == "" || cc.realm == realm) && cc.matchesAs(u, scheme) {
			return server{Username: cc.username, Password: cc.password, source: cc.source, realm: cc.realm, optional: cc.optional,
				coursierRedirects: true, passOnRedirect: cc.passOnRedirect, httpsOnly: cc.httpsOnly}, true
		}
	}
	return server{}, false
}

// lowerSchemeWhy says why coursier before 2.1.27 sends no credentials to
// a URL whose scheme is not written in lower case (#120).
func lowerSchemeWhy(lower string) string {
	return "coursier before 2.1.27 sends credentials only to a URL whose scheme is written http or https, in lower case; write the repository's URL with " + lower + "://"
}

// schemeNote explains an entry of the tool's coursier (autoCredentials)
// for u, with no realm or the challenge's, that is not sent only because
// u's scheme is not written in lower case, which coursier before 2.1.27
// compares as written (coursierCredential.matchesAs) (#120); "" for none.
func (s *settings) schemeNote(u *url.URL, scheme, realm string, sc credScope) string {
	lower := strings.ToLower(scheme)
	if scheme == lower {
		return ""
	}
	for _, cc := range s.autoCredentials(sc) {
		if (cc.realm == "" || cc.realm == realm) && cc.hostOnly && cc.matchesAs(u, lower) {
			return fmt.Sprintf("credentials from %s not sent: %s", cc.source, lowerSchemeWhy(lower))
		}
	}
	return ""
}

// coursierFor returns the first coursier credential for u with this realm
// ("" for entries without a realm).
func (s *settings) coursierFor(u *url.URL, realm string) (server, bool) {
	for _, cc := range s.coursier {
		if cc.realm == realm && cc.matches(u) {
			return server{Username: cc.username, Password: cc.password, source: cc.source,
				passOnRedirect: cc.passOnRedirect, httpsOnly: cc.httpsOnly}, true
		}
	}
	return server{}, false
}

// envPrefix is JVMUP_REPO_<ID>_ for repository id.
func envPrefix(id string) string { return extract.EnvPrefix(id) }

// authHintFor is authHint for repository repo: a repository of
// sbt-scalafmt's scalafmt-dynamic reads coursier's own credentials, as
// its coursier (2.1.24) matches them, and none of sbt's (#104).
func (s *settings) authHintFor(status int, repo model.Repository, u *url.URL, sent server, note string) string {
	if s.tool != "sbt" || repo.Client != model.ClientScalafmtDynamic || note != "" || sent.sends() ||
		status != http.StatusUnauthorized && status != http.StatusForbidden {
		return s.authHint(status, repo.ID, u, sent, note)
	}
	parts := slices.Clone(s.scalafmtNotes)
	hint := "no credentials found; scalafmt-dynamic reads coursier's credentials (COURSIER_CREDENTIALS or credentials.properties, and scala-cli's repositories.credentials), not sbt's"
	if repo.ID != "" {
		hint += "; or set " + envPrefix(repo.ID) + "USERNAME and " + envPrefix(repo.ID) + "PASSWORD"
	}
	parts = append(parts, hint)
	// An entry that coursier 2.1.27 would send there: one with a scheme or
	// a port, or for the host in another case.
	kept, _, _ := oldInline(s.unusedCoursier)
	for _, cc := range kept {
		if !cc.httpsOnlySet {
			cc.httpsOnly = false
		}
		if u != nil && cc.matches(u) && !slices.ContainsFunc(s.scalafmtAuto, func(a coursierCredential) bool { return a.matches(u) }) {
			parts = append(parts, "the entry for "+cc.written+" in "+cc.source+" is not used: scalafmt-dynamic's coursier (2.1.24) compares the host as written, with no scheme or port, in the same case")
			break
		}
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// authHint explains a 401 or 403: which credentials were sent, or why none
// were and how to provide them. It never contains a secret.
func (s *settings) authHint(status int, id string, u *url.URL, sent server, note string) string {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return ""
	}
	if note != "" {
		return " (" + note + ")"
	}
	if sent.sends() {
		if status == http.StatusForbidden {
			return " (credentials from " + sent.source + " have no access)"
		}
		return " (credentials from " + sent.source + " were rejected)"
	}
	parts := slices.Clone(s.notes)
	if sent.unsent && s.tool == "scripts" {
		// The options of a Kotlin script's @file:Repository, whose source
		// says why they give no login (#241).
		return " (" + strings.Join(append(parts, sent.source+"; set "+envPrefix(id)+"USERNAME and "+envPrefix(id)+"PASSWORD"), "; ") + ")"
	}
	if sent.unsent {
		// Gradle holds the repository's HTTP header credentials but sends
		// nothing (model.Credential's Unsent), or its username and password
		// only as Digest authentication (DigestOnly).
		hint := sent.source + " are an HTTP header that Gradle does not send without authentication { header(HttpHeaderAuthentication) }"
		if sent.digestOnly {
			hint = sent.source + " go only as Digest authentication, which jvmup cannot send: the repository's authentication { } has a DigestAuthentication and no BasicAuthentication"
			if id != "" {
				hint += "; add basic(BasicAuthentication), or set " + envPrefix(id) + "USERNAME and " + envPrefix(id) + "PASSWORD"
			}
			return " (" + strings.Join(append(parts, hint), "; ") + ")"
		}
		if id != "" {
			hint += "; add it, or set " + envPrefix(id) + "USERNAME and " + envPrefix(id) + "PASSWORD"
		}
		return " (" + strings.Join(append(parts, hint), "; ") + ")"
	}
	if s.tool == "sbt" {
		hint := "no credentials found; add them to sbt's `credentials` (credentials += Credentials(realm, host, user, password))"
		if id != "" {
			hint += ", or set " + envPrefix(id) + "USERNAME and " + envPrefix(id) + "PASSWORD"
		}
		parts = append(parts, hint)
	} else if id != "" {
		hint := "no credentials found; set " + envPrefix(id) + "USERNAME and " + envPrefix(id) + "PASSWORD"
		if s.gradle != nil && gradleIdentity(id) {
			hint += ", or the Gradle properties " + id + "Username and " + id + "Password"
		}
		if s.bazel != nil && u != nil {
			switch {
			case s.bazelNetrc[id] != "":
				hint += ", or a machine " + u.Hostname() + " entry in ~/.netrc"
			case !s.bazel.before("4.5"):
				hint += ", or a machine " + u.Hostname() + " entry in ~/.netrc with use_credentials_from_home_netrc_file = True"
			}
		}
		parts = append(parts, hint)
	}
	for _, cc := range s.unusedCoursier {
		if u != nil && cc.matches(u) {
			why := "sbt does not send coursier's credentials"
			if s.tool != "sbt" {
				why = toolName(s.tool) + " does not read coursier's credentials"
			}
			parts = append(parts, "the entry for "+u.Host+" in "+cc.source+" is not used: "+why)
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

func (s *settings) interpolateProxies(home string) {
	for i := range s.Proxies {
		p := &s.Proxies[i]
		p.unresolved = interpolate(home, &p.ID, &p.Active, &p.Protocol, &p.Host, &p.Port, &p.Username, &p.Password, &p.NonProxyHosts)
	}
}

// readProxies sets the proxies the build tool would use (see proxy.go).
// It fails where the build tool fails when it starts: on a file coursier's
// proxy setup cannot read.
func (s *settings) readProxies(opts Options, home string) error {
	if opts.Tool == "maven" {
		s.proxies, s.httpForHTTPS = s.mavenProxies(), true
		env := defaultMavenEnv.forBuild(opts.ProjectDir, launcherOf(opts))
		env.version = opts.ToolVersion
		props := mavenJVMProperties(opts.ProjectDir, env)
		if opts.Build != nil {
			addNetProperties(props, opts.Build.ProxyProperties["java.home"])
		}
		// The transport settings of the requested settings profiles come
		// below the system properties and -D options. Those for one
		// repository (mavenRepoTransportKey) are taken in the order
		// maven-resolver reads its configuration.
		profile := s.resolverProfileProperties(opts.ProjectDir, env)
		for k, v := range profile {
			if _, set := props[k]; !set && slices.Contains(mavenTransportKeys, k) {
				props[k] = jvmProperty{v, "settings.xml profile"}
			}
		}
		maps.Copy(profile, mavenResolverProperties(opts.ProjectDir, env))
		for k, v := range profile {
			if mavenRepoTransportKey(k) {
				props[k] = jvmProperty{v, "resolver configuration"}
			}
		}
		// Maven's JVM proxies serve the repositories no settings.xml proxy
		// serves, when it uses system properties for them (mavenJVM);
		// SOCKS is left to the socket.
		s.mavenJVM = newMavenJVM(opts.ToolVersion, s.mavenTransport.kind, props)
		if q := s.mavenTransport.query; q != nil {
			// A repository the transport refuses is read by another, which
			// routes it as that transport does (mavenTransport.forURL).
			s.mavenJVM.query = newMavenJVM(opts.ToolVersion, q.kind, props)
		}
		for _, d := range jvmProxies(props, "") {
			if d.scheme == "socket" || d.socks() {
				continue
			}
			d.proxy.User, d.challenge = mavenJVMProxyAuth(props, d.scheme, d.proxy), challengeEach
			s.jvmProxies = append(s.jvmProxies, d)
		}
		// The native transport's wait for a settings.xml proxy's 407, and
		// the JDK transport's own way past -DsocksProxyHost, are taken per
		// repository (route, mavenJVM).
		if d, ok := jvmSocketProxy(props); ok {
			s.proxies = append(s.proxies, d)
		}
		s.socksForProxy = true
		return nil
	}
	if s.bazel != nil {
		return s.bazelProxies(opts, home)
	}
	// The properties the build tool's JVM had, when its exporter read
	// them, cover every place it takes them from; else they are read from
	// the files and variables jvmup knows.
	props := jvmProxyProperties(opts.Tool, opts.ProjectDir, home, os.Getenv)
	if opts.Build != nil && opts.Build.ProxyProperties != nil {
		props = buildProxyProperties(opts.Tool, opts.Build.ProxyProperties)
		// The JDK reads the proxy settings it does not find in the system
		// properties from net.properties of the JVM's java.home.
		if home, ok := props["java.home"]; ok {
			delete(props, "java.home")
			addNetProperties(props, home.value)
		}
		if opts.Tool == "gradle" {
			// The JDK's SOCKS user is the user.name Gradle's daemon started
			// with, which only JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and
			// _JAVA_OPTIONS set: Gradle sets the exporter's value (from
			// GRADLE_OPTS, org.gradle.jvmargs or systemProp.user.name)
			// after the JVM started (checked with Gradle 9.9.4 and a SOCKS
			// proxy) (#142).
			delete(props, "user.name")
			if p, ok := jvmProxyProperties("gradle", "", "", func(name string) string {
				switch name {
				case "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS":
					return os.Getenv(name)
				}
				return ""
			})["user.name"]; ok {
				props["user.name"] = p
			}
		}
	}
	props = withAppended(props, opts.Build)
	if opts.Build != nil && opts.Build.ProxyProperties == nil {
		// The JDK JeKa runs on, as its launcher picks it (#181).
		addNetProperties(props, opts.Build.JavaHome)
	}
	// What the launchers' rc files set that jvmup cannot read (#142).
	switch opts.Tool {
	case "ant":
		s.warnings = append(s.warnings, readLauncherRC("ant", os.Getenv, runtime.GOOS).warnings...)
	case "scripts":
		s.warnings = append(s.warnings, readLauncherRC("grape", os.Getenv, runtime.GOOS).warnings...)
	}
	limit := jdkRedirectLimit(props)
	if jdkAuthPrefTools[opts.Tool] {
		s.authPref = jdkAuthPreference(props)
	}
	if opts.Tool == "scripts" {
		// Only Groovy Grape's repositories are read through Ivy over the
		// JDK, in the JVM the groovy launcher starts (#115).
		grape := jvmProxyProperties("grape", opts.ProjectDir, home, os.Getenv)
		limit = jdkRedirectLimit(grape)
		s.authPref = jdkAuthPreference(grape)
		if !s.proxyEnv {
			// Not nil, also when JAVA_OPTS clears a proxy JAVA_TOOL_OPTIONS
			// set: Grape then goes directly.
			s.ivyProxies = append([]proxyDef{}, jvmProxies(grape, opts.Tool)...)
		}
	}
	s.jdkRedirects = &limit
	tool := opts.Tool
	lookupEnv, getenv := os.LookupEnv, os.Getenv
	switch tool {
	case "pants":
		lookupEnv = toolEnv(opts)
		getenv = func(name string) string {
			v, _ := lookupEnv(name)
			return v
		}
	}
	switch {
	case !coursierProxyTools[tool]:
	case runsCoursierProxySetup(tool, opts.ToolVersion):
		cli := s.scalaCliConfig(tool, opts.ProjectDir, home, getenv)
		notes, err := coursierProxySetup(props, home, opts.ProjectDir, lookupEnv, cli)
		if err != nil {
			return fmt.Errorf("%s stops when it starts: %w", setupToolName(tool), err)
		}
		s.proxyNotes = append(s.proxyNotes, notes...)
	default:
		// Without the setup there is no Authenticator either.
		tool = ""
	}
	if !s.proxyEnv {
		s.proxies = jvmProxies(props, tool)
	}
	s.socksForProxy = opts.Tool == "gradle"
	switch opts.Tool {
	case "scripts", "clojure":
		// JBang (0.145.0, MIMA 3.0.3), Kotlin scripts (2.5.0) and the
		// Clojure CLI (1.12.8.1686, tools.deps 0.33 over MIMA) resolve
		// with maven-resolver over Apache HttpClient, through the
		// settings.xml proxies, as Maven's native transport does: the
		// credentials after the proxy's first 407, an http proxy for https
		// repositories too. None uses the JVM's -Dhttp(s).proxyHost, from
		// JAVA_TOOL_OPTIONS or from their launchers' JBANG_JAVA_OPTIONS
		// and JAVA_OPTS (observed through a logging proxy) (#142, #158).
		// Their plain sockets take the JVM's -DsocksProxyHost, as Maven's
		// do, also to a settings.xml proxy (observed with JBang 0.145.0,
		// Kotlin 2.5.0 and the Clojure CLI 1.12.8.1686 through a logging
		// SOCKS proxy) (#158). Grape's repositories keep the JVM's proxies
		// (ivyProxies).
		// Each runner's JVM takes it from its own options too, so the
		// repositories of JBang and of Kotlin scripts get theirs
		// (runnerProxies); props serve a model that does not say which
		// runner reads a repository (#173).
		s.proxies, s.httpForHTTPS, s.socksForProxy = nil, true, true
		if !s.proxyEnv {
			settings := s.mavenProxies()
			for i := range settings {
				settings[i].challenge = challengeOnce
			}
			withSocket := func(props map[string]jvmProperty) []proxyDef {
				defs := slices.Clone(settings)
				if d, ok := jvmSocketProxy(props); ok {
					defs = append(defs, d)
				}
				return defs
			}
			s.proxies = withSocket(props)
			if opts.Tool == "scripts" {
				s.runnerProxies = map[string][]proxyDef{}
				for client, runner := range map[string]string{model.ClientJBang: "jbang", model.ClientKotlinScript: "kotlin"} {
					s.runnerProxies[client] = withSocket(jvmProxyProperties(runner, opts.ProjectDir, home, os.Getenv))
				}
				if run, _ := jbangRuntime(os.Getenv, runtime.GOOS, runtime.GOARCH); run == jbangUnknown {
					s.warnings = append(s.warnings, "JBANG_USE_NATIVE is true, but jvmup cannot tell whether JBang runs its native binary: the jbang on PATH, if any, has neither the binary nor jbang.jar beside it (a version manager's shim, say). "+
						"JBang's repositories take the SOCKS proxy of the JVM's options (JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, JBANG_JAVA_OPTIONS, _JAVA_OPTIONS), while the native binary reads only JBANG_JAVA_OPTIONS")
				}
			}
		}
	case "leiningen":
		// Leiningen (2.13.1) takes its HTTP proxy only from http_proxy,
		// read its own way (leiningenProxy), for http and https
		// repositories: neither settings.xml proxies, the JVM's
		// -Dhttp(s).proxyHost nor the other variables of jvmup's
		// environment proxy (observed through a logging proxy) (#158,
		// #173). Its plain sockets take the JVM's -DsocksProxyHost, as
		// maven-resolver's do, also to that proxy (observed with a logging
		// SOCKS proxy) (#158, #173).
		s.proxyEnv = false
		s.proxies, s.socksForProxy, s.httpForHTTPS = nil, true, true
		if d, w, ok := leiningenProxy(os.Getenv); ok {
			s.proxies = append(s.proxies, d)
			s.warnings = append(s.warnings, w...)
		} else {
			// On Windows these name http_proxy's variable, or its https twin.
			for _, name := range []string{"https_proxy", "HTTPS_PROXY", "HTTP_PROXY"} {
				if os.Getenv(name) != "" {
					s.proxyNotes = append(s.proxyNotes, name+" is set, but Leiningen takes its proxy only from http_proxy")
					break
				}
			}
		}
		if d, ok := jvmSocketProxy(props); ok {
			s.proxies = append(s.proxies, d)
		}
	}
	return nil
}

// jdkClientProperties are the system properties of the JVM whose JDK
// HttpClient reads the build's repositories, for the tools other than
// Maven that use one (wire.jdkClient): JeKa's native engine, and
// rules_jvm_external's maven resolver from 7.1 (pinProperties); nil for
// the others (#167).
func jdkClientProperties(opts Options, home string, b *bazelSetup) map[string]string {
	var props map[string]jvmProperty
	switch {
	case opts.Tool == "jeka" && opts.JekaEngine != "ivy":
		props = jvmProxyProperties("jeka", opts.ProjectDir, home, os.Getenv)
		if opts.Build != nil && opts.Build.ProxyProperties != nil {
			props = buildProxyProperties("jeka", opts.Build.ProxyProperties)
		}
		props = withAppended(props, opts.Build)
		// Below them, the JDK's conf/net.properties: its
		// jdk.httpclient.redirects.retrylimit and
		// jdk.httpclient.disableRetryConnect (#181).
		if opts.Build != nil {
			addNetProperties(props, opts.Build.JavaHome)
		}
	case b != nil && b.resolver == "maven" && !b.before("7.1"):
		props = b.pinProperties()
	default:
		return nil
	}
	out := map[string]string{}
	for k, v := range props {
		out[k] = v.value
	}
	return out
}

// toolEnv is the environment coursier sees: Pants (2.34) runs its native
// coursier with an empty environment (its local executor clears it, and
// the Process sets only coursier's cache folders), so of the variables
// coursier reads only the Java properties of [coursier].jvm_options stand
// in (coursierProperties: coursier.mirrors, coursier.config-dir,
// scala-cli.config ...). Every other tool sees jvmup's environment.
func toolEnv(opts Options) func(string) (string, bool) {
	if opts.Tool != "pants" {
		return os.LookupEnv
	}
	var props model.JVMProperties
	if opts.Build != nil {
		props = opts.Build.ProxyProperties
	}
	return func(name string) (string, bool) {
		if p, ok := coursierProperties[name]; ok {
			if v := props[p]; v != "" {
				return v, true
			}
		}
		return "", false
	}
}

// setupToolName is how messages name a build tool that runs coursier's
// proxy setup.
func setupToolName(tool string) string {
	switch tool {
	case "mill":
		return "Mill"
	case "pants":
		return "Pants' coursier"
	case "bazel":
		return "rules_jvm_external's coursier"
	}
	return tool
}

// withheldFor says why a miss in repository id is unchecked: jvmup held
// back credentials the build may send there. "" when it did not.
func (s *settings) withheldFor(id string) string {
	switch {
	case s.withheld != "":
		return s.withheld
	case s.withheldResolver != "" && s.bazelNetrc[id] == "resolver":
		return s.withheldResolver
	}
	return ""
}

// stopFor returns why the lookups of repository id fail before they start,
// nil when they do not: ~/.netrc stops rules_jvm_external's coursier for
// the installs that read it.
func (s *settings) stopFor(id string) error {
	if s.netrcStop != "" && s.bazelNetrc[id] == "coursier" {
		return errors.New(s.netrcStop)
	}
	return nil
}
