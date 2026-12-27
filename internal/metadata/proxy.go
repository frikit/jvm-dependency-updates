package metadata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// proxyDef is a proxy the build tool would use for repositories of one
// scheme, or (scheme "socket") the SOCKS proxy the JVM's sockets use.
type proxyDef struct {
	scheme string   // the repository scheme it serves: "http", "https" or "socket"
	proxy  *url.URL // http://[user:password@]host:port, socks4://host:port or socks5://host:port
	// nonProxy are host patterns that go direct, as http.nonProxyHosts.
	nonProxy []string
	// jdk is true for the JVM's properties: a "socket" proxy of them is the
	// SOCKS proxy of its sockets, one of settings.xml is not.
	jdk bool
	// nonProxyMatch, when set, decides in place of nonProxy which hosts
	// go direct (resolverNonProxy).
	nonProxyMatch func(host string) bool
	// unreadNonProxy, when set, names the hosts entries jvmup cannot
	// read, masked: a host they may send direct may not get a plain http
	// request with repository credentials through this proxy (#183).
	unreadNonProxy string
	// err, when set, is why the JVM cannot use the proxy (a port out of
	// range): its proxy selector throws, so every request it would carry
	// fails, and jvmup's fail too.
	err    string
	source string // where it was configured, for messages
	// noAuth, when set, says why the proxy's credentials are not sent,
	// for HTTP 407 errors.
	noAuth string
	// challenge says when the proxy's credentials go with a request.
	challenge proxyChallenge
	// disabledSchemes are the schemes (lower case) the JDK's
	// HttpURLConnection does not answer this proxy with
	// (jdkDisabledSchemes), for coursier's proxy Authenticator on a JVM
	// and Ivy over the JDK.
	disabledSchemes []string
	// ivyUser is what Ivy over the JDK answers this proxy with
	// (ivyProxyAuth), and ivyNoAuth why it answers nothing; the
	// repositories Ivy reads get them in place of proxy.User and noAuth
	// (settings.routeFor).
	ivyUser   *url.Userinfo
	ivyNoAuth string
	// answer, when set, gives the credentials for the challenges of the
	// proxy's 407, nil for none: Ivy over HttpClient picks its entry by
	// the challenge's realm (settings.ivyProxyAnswer).
	answer func(challenges []string) *url.Userinfo
}

// proxyChallenge says when a proxy's credentials go with a request.
type proxyChallenge int

const (
	// preemptive: with every request (Wagon), unless the tool holds them
	// back (wire.proxyHeld: Gradle, and Bazel's maven and gradle
	// resolvers).
	preemptive proxyChallenge = iota
	// challengeOnce: after the proxy answered a request without them with
	// HTTP 407, then with every later request of that repository through
	// it (Apache HttpClient's auth cache: the native transport of Maven
	// 3.9 and later for settings.xml proxy credentials; observed with
	// Maven 3.9.11 and 3.10.3 through a logging proxy).
	challengeOnce
	// challengeEach: only in answer to an HTTP 407, for each request
	// again (Maven 3.10's SystemProxyAuthenticationStrategy for the JVM's
	// -Dhttp(s).proxyUser; observed with Maven 3.10.3: a proxy that does
	// not ask never sees them).
	challengeEach
	// challengeJVM: after the proxy's first 407 that HttpURLConnection
	// answers with Basic (urlConnChallenges), in the charset that
	// challenge asks for, then with every later request through that
	// proxy, to any repository: the JVM's authentication cache, keyed by
	// the proxy's host and port, which HttpURLConnection fills once the
	// proxy took the credentials. coursier's proxy Authenticator (observed
	// with Mill 1.4.1 and scala-cli 1.20.0, and rules_jvm_external 6.7,
	// through a logging proxy; JDK 21.0.13 and 25 for a CONNECT too) (#111).
	challengeJVM
)

// socks reports whether d is a SOCKS proxy.
func (d *proxyDef) socks() bool { return strings.HasPrefix(d.proxy.Scheme, "socks") }

// bypasses reports whether host goes direct rather than through d.
func (d *proxyDef) bypasses(host string) bool {
	if d.nonProxyMatch != nil {
		return d.nonProxyMatch(host)
	}
	return jdkNonProxyHost(d.nonProxy, host)
}

// proxyEnvVars are the variables Go's http.ProxyFromEnvironment reads. When
// any is set, jvmup uses them, as it always did, and ignores the build tool's
// proxy settings.
var proxyEnvVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}

func proxyFromEnvironment(lookup func(string) (string, bool)) bool {
	for _, k := range proxyEnvVars {
		if v, ok := lookup(k); ok && v != "" {
			return true
		}
	}
	return false
}

// proxyFor returns the proxy for u, or nil to connect directly: the first
// whose scheme is u's and whose nonProxyHosts do not name u's host. With
// httpForHTTPS, as in Maven, an https URL with no https proxy uses the first
// http one; the JVM's https.proxyHost has no such fallback.
func proxyFor(defs []proxyDef, u *url.URL, httpForHTTPS bool) *proxyDef {
	scheme := strings.ToLower(u.Scheme)
	host := u.Hostname()
	schemes := []string{scheme}
	if httpForHTTPS && scheme == "https" {
		schemes = append(schemes, "http")
	}
	for _, s := range schemes {
		for i := range defs {
			d := &defs[i]
			if d.scheme == s && !d.bypasses(host) {
				return d
			}
		}
	}
	return nil
}

// jdkNonProxyHost reports whether host matches http.nonProxyHosts or
// socksNonProxyHosts as the JDK's DefaultProxySelector matches them (JDK 11
// to 25): case ignored, nothing trimmed, and * a wildcard only at the start
// or the end of a pattern (*.example.com, 10.*, *corp*); elsewhere it is a
// plain character. An IPv6 host is matched with its brackets, [::1]. There
// is no CIDR form: 169.254/16, which macOS puts there, names no host.
func jdkNonProxyHost(patterns []string, host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	for _, p := range patterns {
		p = strings.ToLower(p)
		var ok bool
		switch {
		case p == "":
			continue
		case p == "*":
			ok = true
		case len(p) > 1 && p[0] == '*' && p[len(p)-1] == '*':
			ok = strings.Contains(host, p[1:len(p)-1])
		case p[0] == '*':
			ok = strings.HasSuffix(host, p[1:])
		case p[len(p)-1] == '*':
			ok = strings.HasPrefix(host, p[:len(p)-1])
		default:
			ok = p == host
		}
		if ok {
			return true
		}
	}
	return false
}

// splitNonProxyHosts splits a nonProxyHosts value at | (Maven, like the
// JVM, does not split at commas).
func splitNonProxyHosts(s string) []string { return strings.Split(s, "|") }

// proxyURL builds http://user:password@host:port. port "" is the default.
func proxyURL(host, port, defaultPort, user, password string) (*url.URL, bool) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, false
	}
	if port = strings.TrimSpace(port); port == "" {
		port = defaultPort
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		return nil, false
	}
	u := &url.URL{Scheme: "http", Host: net.JoinHostPort(strings.Trim(host, "[]"), port)}
	if user != "" {
		u.User = url.UserPassword(user, password)
	}
	return u, true
}

// jvmInteger reads an integer system property as the JDK's NetProperties
// does, with Integer.decode: an optional sign, then decimal, 0x or # for
// hexadecimal, or a leading 0 for octal, with no white space, in the int
// range. ok is false for anything else, which the JDK replaces by its
// default.
func jvmInteger(s string) (n int64, ok bool) {
	neg := false
	if s != "" && (s[0] == '-' || s[0] == '+') {
		neg, s = s[0] == '-', s[1:]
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
	v, err := strconv.ParseUint(s, base, 32)
	if err != nil {
		return 0, false
	}
	n = int64(v)
	if neg {
		n = -n
	}
	if n > 1<<31-1 || n < -1<<31 {
		return 0, false
	}
	return n, true
}

// jvmProperty is a -D system property and where it was set.
type jvmProperty struct{ value, source string }

// jvmArgs splits JVM options as a shell would for a simple command line:
// on white space, with '...' and "..." quoting.
func jvmArgs(s string) []string {
	var out []string
	var b strings.Builder
	in, quote := false, rune(0)
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			b.WriteRune(r)
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, b.String())
	}
	return out
}

// antOptsWords splits ANT_OPTS into the words java gets: as the shell
// splits them for bin/ant's eval (#127), but on Windows, where ant.bat puts
// it on java's command line unquoted and without eval, as the java launcher
// splits its command line (windowsArgs; #142).
func antOptsWords(s, goos string) []string {
	if goos == "windows" {
		return windowsArgs(s)
	}
	return shellWords(s)
}

// groovyOptsWords splits Groovy's JAVA_OPTS into the words java gets:
// startGroovy expands it unquoted, so the shell splits it at white space
// and keeps its quotes; on Windows startGroovy.bat puts it on java's
// command line unquoted (windowsArgs) (#142).
func groovyOptsWords(s, goos string) []string {
	if goos == "windows" {
		return windowsArgs(s)
	}
	return strings.Fields(s)
}

// shellWords splits s as a POSIX shell splits the words of a command
// line: white space outside quotes ends a word, single quotes keep what is
// between them, a backslash keeps the next character (in double quotes
// only before $, `, ", \ and a newline), and a backslash before a newline
// joins the lines. Expansions ($name, $(...), globs) stay as written.
func shellWords(s string) []string {
	var out []string
	var b strings.Builder
	in, quote, escaped := false, rune(0), false
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
			if r == '\n' {
				continue
			}
			if quote == '"' && !strings.ContainsRune("$`\"\\", r) {
				b.WriteRune('\\')
			}
			b.WriteRune(r)
			in = true
		case quote == '\'' && r == '\'':
			quote = 0
		case quote == '\'':
			b.WriteRune(r)
		case r == '\\':
			escaped = true
		case quote == '"' && r == '"':
			quote = 0
		case quote == '"':
			b.WriteRune(r)
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteRune(r)
			in = true
		}
	}
	if escaped {
		b.WriteRune('\\')
		in = true
	}
	if in {
		out = append(out, b.String())
	}
	return out
}

// addJVMProperties adds the -Dname=value (and sbt's -J-Dname=value) options
// of args to props; a later one overrides an earlier one, as in java.
func addJVMProperties(props map[string]jvmProperty, args []string, source string) {
	for i, a := range args {
		a = strings.TrimPrefix(a, "-J")
		kv, ok := strings.CutPrefix(a, "-D")
		if !ok {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		// White space in a user or password written into a proxy's host
		// (user:pass word@host) cuts the value: its start is not a host to
		// show (proxyDef.unusable). An @ that starts a word is an argument
		// file (@args) (#115).
		if strings.HasSuffix(k, "roxyHost") {
			for _, word := range args[i+1:] {
				if strings.HasPrefix(word, "-") || strings.HasPrefix(word, "@") {
					break
				}
				if strings.Contains(word, "@") {
					v += word
					break
				}
			}
		}
		if k != "" {
			props[k] = jvmProperty{v, source}
			redact.Property(k, v)
		}
	}
}

// jvmProxyProperties returns the JVM system properties the build tool's JVM
// starts with, as far as they set proxies: JAVA_TOOL_OPTIONS for every tool
// that runs on a JVM, JDK_JAVA_OPTIONS and _JAVA_OPTIONS (which the JVM
// reads after its command line, so it wins; checked with JDK 21 and 25)
// for those that start it with the java launcher, and the options files
// and variables of Ant (ANT_OPTS), sbt (with its
// global sbtopts), Mill, scala-cli, Gradle (with org.gradle.jvmargs and
// systemProp.* properties) and rules_jvm_external's coursier
// (JDK_JAVA_OPTIONS and COURSIER_OPTS). Pants runs coursier's native
// launcher with an empty environment, and bleep is a native image that does
// not read JAVA_TOOL_OPTIONS (bleep 1.0.0-RC2 sources): neither has any here; Pants
// 2.34's [coursier].jvm_options come from the extractor. JBang's native
// binary reads only JBANG_JAVA_OPTIONS.
// Maven is not here: it uses settings.xml proxies (and mavenJVMProperties
// for SOCKS). When jvmup runs Gradle or sbt, the properties of its JVM
// replace these (buildProxyProperties).
func jvmProxyProperties(tool, projectDir, home string, getenv func(string) string) map[string]jvmProperty {
	props := map[string]jvmProperty{}
	env := func(name string) {
		if v := getenv(name); v != "" {
			addJVMProperties(props, jvmArgs(v), name)
		}
	}
	// path reads an options file: one or more options a line, # comments
	// (the sbt launcher also drops a # comment after white space).
	path := func(file, source string) {
		data, err := readfile.Read(file)
		if err != nil {
			return
		}
		var args []string
		for _, line := range strings.Split(string(data), "\n") {
			if tool == "sbt" {
				line = sbtComment.ReplaceAllString(line, "")
			}
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				args = append(args, jvmArgs(line)...)
			}
		}
		addJVMProperties(props, args, source)
	}
	file := func(name string) {
		if projectDir != "" {
			path(filepath.Join(projectDir, name), name)
		}
	}
	// Ant's and Groovy's launchers run rc files first, which may set the
	// JVM's variables too (launcherEnv; #142).
	if tool == "ant" || tool == "grape" {
		getenv = launcherEnv(tool, getenv, runtime.GOOS)
	}
	// Native images (bleep, scala-cli's launcher, JBang's native binary) do
	// not read JAVA_TOOL_OPTIONS (checked with scala-cli 1.19.0: a coursier
	// property in it is ignored, in JAVA_OPTS read; JBang below).
	jbang, jbangVersion := jbangJVM, ""
	if tool == "jbang" {
		jbang, jbangVersion = jbangRuntime(getenv, runtime.GOOS, runtime.GOARCH)
	}
	// When jvmup cannot tell whether JBang runs natively, the JVM's
	// sources, which include JBANG_JAVA_OPTIONS, are read (settings warns).
	native := jbang == jbangNative
	if tool != "pants" && tool != "bleep" && tool != "scala-cli" && !native {
		env("JAVA_TOOL_OPTIONS")
	}
	switch tool {
	case "ant":
		// Ant's launcher script runs java with ANT_OPTS on its command
		// line, after the java launcher's JDK_JAVA_OPTIONS: ANT_OPTS wins,
		// then JDK_JAVA_OPTIONS, then JAVA_TOOL_OPTIONS (observed with Ant
		// 1.10.15 and Ivy 2.5.3 on JDK 21: http.maxRedirects and
		// http.proxyHost) (#97). The script runs java through eval, so the
		// shell's quotes and backslashes hold a word together (antOptsWords)
		// (#127). ANT_OPTS as the files the script sources first leave it
		// (readLauncherRC) (#115).
		env("JDK_JAVA_OPTIONS")
		if v := getenv("ANT_OPTS"); v != "" {
			addJVMProperties(props, antOptsWords(v, runtime.GOOS), "ANT_OPTS")
		}
		env("_JAVA_OPTIONS")
	case "grape":
		// Groovy Grape, in the JVM the groovy launcher (startGroovy in
		// Groovy 6.0.1) starts with JAVA_OPTS on its command line, unquoted
		// (split at white space), after the java launcher's
		// JDK_JAVA_OPTIONS; the launcher sources ~/.groovy/startup first,
		// which may set JAVA_OPTS (observed with Groovy 6.0.1:
		// http.maxRedirects and http.proxyHost in JAVA_OPTS, JAVA_OPTS in
		// ~/.groovy/startup winning) (#115).
		env("JDK_JAVA_OPTIONS")
		addJVMProperties(props, groovyOptsWords(getenv("JAVA_OPTS"), runtime.GOOS), "JAVA_OPTS")
		env("_JAVA_OPTIONS")
	case "bazel":
		// coursier.bzl runs java -jar with COURSIER_OPTS split at spaces,
		// after the java launcher's JDK_JAVA_OPTIONS; the JVM reads
		// _JAVA_OPTIONS after its command line. Bazel's client keeps all
		// three in the environment it passes on, while its own server
		// ignores them (blaze.cc in 8.4.2; observed with Bazel 8.4.2 and
		// rules_jvm_external 6.7 through a logging proxy) (#158, #173).
		env("JDK_JAVA_OPTIONS")
		addJVMProperties(props, strings.Split(getenv("COURSIER_OPTS"), " "), "COURSIER_OPTS")
		env("_JAVA_OPTIONS")
	case "jeka":
		// The jeka launcher passes JEKA_OPTS to java as one argument, after
		// the java launcher's JDK_JAVA_OPTIONS (checked with JeKa 0.11.79
		// and a logging proxy: -Dhttp.proxyHost in JEKA_OPTS and
		// -Dhttp.proxyPort in JDK_JAVA_OPTIONS reach the proxy; two options
		// in JEKA_OPTS make one host name, which fails) (#153); the JVM reads
		// _JAVA_OPTIONS last (#158).
		env("JDK_JAVA_OPTIONS")
		if v := getenv("JEKA_OPTS"); v != "" {
			addJVMProperties(props, []string{v}, "JEKA_OPTS")
		}
		env("_JAVA_OPTIONS")
	case "sbt":
		// The java launcher puts JDK_JAVA_OPTIONS before the options sbt's
		// runner passes, and the JVM reads _JAVA_OPTIONS after them (#142).
		env("JDK_JAVA_OPTIONS")
		// The runner puts JAVA_OPTS with .jvmopts appended first, then the
		// -D options of .sbtopts and of the global sbtopts file, which it
		// reads in that order, then SBT_OPTS (from the scripts of 1.9.6,
		// 1.11.7 and 1.12.0, run with a java that prints its arguments).
		// sbt.bat (1.12.0) puts JAVA_OPTS and .jvmopts, then the first of
		// .sbtopts, SBT_OPTS and conf/sbtconfig.txt, then
		// JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS (below), and reads only
		// the first word of each line of .jvmopts and .sbtopts
		// (sbtBatWords), so a .sbtopts without one leaves SBT_OPTS in use
		// (from the scripts of 1.9.7, 1.10.0, 1.11.7, 1.12.0 and 2.1.3;
		// not run on Windows) (#158, #183).
		env("JAVA_OPTS")
		batFile := func(name string) bool {
			data, err := readfile.Read(filepath.Join(projectDir, name))
			if projectDir == "" || err != nil {
				return false
			}
			words := sbtBatWords(data)
			addJVMProperties(props, words, name)
			return len(words) > 0
		}
		if runtime.GOOS == "windows" {
			batFile(".jvmopts")
		} else {
			file(".jvmopts")
		}
		global := func() {
			for _, f := range globalSbtopts(home, getenv, runtime.GOOS) {
				path(f, f)
			}
		}
		switch {
		case runtime.GOOS != "windows":
			file(".sbtopts")
			global()
			env("SBT_OPTS")
		case batFile(".sbtopts"):
		case getenv("SBT_OPTS") != "":
			env("SBT_OPTS")
		default:
			global()
		}
		// The runner then puts the words of JAVA_TOOL_OPTIONS (sbt and
		// sbt.bat from 1.9.7) and JDK_JAVA_OPTIONS (from 1.12.0) on java's
		// command line again, after SBT_OPTS, so they win over it (from
		// the scripts of 1.9.6, 1.9.7, 1.11.7 and 1.12.0) (#142, #158).
		// Without the runner's version jvmup takes the latest.
		runner := sbtRunnerVersion(runtime.GOOS)
		if runner == "" || version.Compare(runner, "1.9.7") >= 0 {
			env("JAVA_TOOL_OPTIONS")
		}
		if runner == "" || version.Compare(runner, "1.12.0") >= 0 {
			env("JDK_JAVA_OPTIONS")
		}
		env("_JAVA_OPTIONS")
	case "mill":
		// Mill's launcher (1.0.6, 1.4.1) starts the JVM that resolves with
		// JDK_JAVA_OPTIONS set to JDK_JAVA_OPTIONS and JAVA_OPTS joined, and
		// mill-jvm-opts (millJVMOptions) on its command line, which wins
		// (checked with the native launcher and a logging proxy, with and
		// without the daemon). When jvmup's plugin ran, the properties of
		// that JVM are used instead (buildProxyProperties).
		env("JDK_JAVA_OPTIONS")
		env("JAVA_OPTS")
		opts, source, _ := millJVMOptions(projectDir, getenv)
		addJVMProperties(props, opts, source)
		if !millNativeLauncher(projectDir, runtime.GOOS, getenv) {
			// The JVM launcher (a mill on PATH, a -jvm version) also passes
			// the system properties its own JVM got from JAVA_TOOL_OPTIONS,
			// JDK_JAVA_OPTIONS and JAVA_OPTS (which its script puts on its
			// command line) as -D options after mill-jvm-opts, all but
			// those under java., jdk., user. and a few other prefixes
			// (ClientUtil.getUserSetProperties; checked with Homebrew's
			// Mill 1.4.1 and a logging proxy).
			launcher := map[string]jvmProperty{}
			for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "JAVA_OPTS"} {
				if v := getenv(name); v != "" {
					addJVMProperties(launcher, jvmArgs(v), name)
				}
			}
			for k, p := range launcher {
				first, _, _ := strings.Cut(k, ".")
				if !millLocalProperty[first] {
					props[k] = p
				}
			}
		}
		// The JVM that resolves reads _JAVA_OPTIONS itself, after its
		// command line (#142).
		env("_JAVA_OPTIONS")
	case "scala-cli":
		// The options scala-cli's native launcher applies to itself, also
		// for mirrors (coursierEnv), as ScalaCli.loadJavaProperties
		// (1.19.0) reads them: the lines of .scala-jvmopts that start
		// with -D, whole; the java.properties of its configuration, with
		// or without -D; then JAVA_OPTS and JDK_JAVA_OPTIONS split on
		// white space, each word with or without -D, JDK_JAVA_OPTIONS
		// last (the order of sources also checked with scala-cli 1.19.0
		// and coursier's retry delay). -D before the sub-command wins
		// too, but jvmup cannot see it.
		set := func(opts []string, source string) {
			for _, o := range opts {
				if k, v, ok := strings.Cut(strings.TrimPrefix(o, "-D"), "="); ok && k != "" {
					props[k] = jvmProperty{v, source}
				}
			}
		}
		if projectDir != "" {
			if data, err := readfile.Read(filepath.Join(projectDir, ".scala-jvmopts")); err == nil {
				var opts []string
				for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
					if strings.HasPrefix(line, "-D") {
						opts = append(opts, line)
					}
				}
				set(opts, ".scala-jvmopts")
			}
		}
		if opts, source := scalaCliJavaProperties(scalaCliConfigFile(runtime.GOOS, home, getenv)); len(opts) > 0 {
			set(opts, source)
		}
		for _, name := range []string{"JAVA_OPTS", "JDK_JAVA_OPTIONS"} {
			set(strings.Fields(getenv(name)), name)
		}
	case "leiningen", "clojure":
		// The JVM that resolves, for its SOCKS proxy: the lein script puts
		// LEIN_JVM_OPTS on its command line unquoted (2.13.1), the clojure
		// script CLJ_JVM_OPTS (1.12.8.1686), after JDK_JAVA_OPTIONS; the
		// JVM reads _JAVA_OPTIONS last (#158).
		env("JDK_JAVA_OPTIONS")
		own := "LEIN_JVM_OPTS"
		if tool == "clojure" {
			own = "CLJ_JVM_OPTS"
		}
		addJVMProperties(props, strings.Fields(getenv(own)), own)
		env("_JAVA_OPTIONS")
	case "scripts":
		// The JVMs of a scripts build's runners, for the repositories no
		// runner is known for (a model without model.ClientJBang or
		// model.ClientKotlinScript): the variables every java launcher
		// reads.
		env("JDK_JAVA_OPTIONS")
		env("_JAVA_OPTIONS")
	case "jbang", "kotlin":
		if native {
			// JBang's native binary (JBANG_USE_NATIVE=true with the binary
			// installed, readJBangRuntime) runs without a java launcher: of
			// all the JVM's variables it reads only JBANG_JAVA_OPTIONS,
			// itself, once it starts (jbangNativeOptions). A -Duser.name
			// set that way comes too late for the SOCKS user, which stays
			// the login name. Observed with JBang 0.145.0's binary for
			// macOS through logging SOCKS proxies: JAVA_TOOL_OPTIONS,
			// JDK_JAVA_OPTIONS and _JAVA_OPTIONS were not used, a word in
			// quotes was skipped and \v split words (#183).
			if jbangVersion == "" || version.Compare(jbangVersion, "0.140.0") >= 0 {
				addJVMProperties(props, jbangNativeOptions(getenv("JBANG_JAVA_OPTIONS")), "JBANG_JAVA_OPTIONS")
			}
			delete(props, "user.name")
			break
		}
		// The JVM of JBang or of Kotlin's script runner, for its SOCKS
		// proxy: the jbang script puts JBANG_JAVA_OPTIONS on java's command
		// line unquoted, kotlinc (which the kotlin and kotlinr scripts run)
		// JAVA_OPTS, both split at white space with their quotes kept,
		// after JDK_JAVA_OPTIONS; the JVM reads _JAVA_OPTIONS last. On
		// Windows jbang.cmd and kotlinc.bat put them on java's command line
		// unquoted (windowsArgs), while jbang.ps1 passes JBANG_JAVA_OPTIONS
		// as one argument. Observed with JBang 0.145.0 and Kotlin 2.5.0
		// through a logging SOCKS proxy; the Windows scripts read only
		// (#173).
		env("JDK_JAVA_OPTIONS")
		own := "JBANG_JAVA_OPTIONS"
		if tool == "kotlin" {
			own = "JAVA_OPTS"
		}
		addJVMProperties(props, groovyOptsWords(getenv(own), runtime.GOOS), own)
		env("_JAVA_OPTIONS")
	case "gradle":
		// Gradle's daemon takes -Duser.name from org.gradle.jvmargs as a
		// system property it sets, not a JVM option, so the JDK's SOCKS user
		// stays the login name (checked with Gradle 9.9.4 and a SOCKS4
		// proxy); only JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and
		// _JAVA_OPTIONS reach every JVM it starts. The JVM reads
		// _JAVA_OPTIONS after JAVA_OPTS and GRADLE_OPTS, while Gradle sets
		// org.gradle.jvmargs and systemProp.* once it runs, over all of
		// them (checked with Gradle 9.9.4, with and without a forked
		// daemon) (#142).
		env("JDK_JAVA_OPTIONS")
		start := map[string]jvmProperty{}
		for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"} {
			addJVMProperties(start, jvmArgs(getenv(name)), name)
		}
		name, hasName := start["user.name"]
		defer func() {
			delete(props, "user.name")
			if hasName {
				props["user.name"] = name
			}
		}()
		env("JAVA_OPTS")
		env("GRADLE_OPTS")
		env("_JAVA_OPTIONS")
		userHome := getenv("GRADLE_USER_HOME")
		if userHome == "" && home != "" {
			userHome = filepath.Join(home, ".gradle")
		}
		// The Gradle user home's gradle.properties wins over the project's,
		// for org.gradle.jvmargs as a whole. Gradle sets systemProp.* in the
		// running build, after the JVM started with org.gradle.jvmargs.
		var jvmargs jvmProperty
		var system []map[string]string
		var sources []string
		for _, f := range []struct{ dir, source string }{
			{projectDir, "the project's gradle.properties"},
			{userHome, "Gradle user home gradle.properties"},
		} {
			if f.dir == "" {
				continue
			}
			data, err := readfile.Read(filepath.Join(f.dir, "gradle.properties"))
			if err != nil {
				continue
			}
			values := parseProperties(javaprops.Latin1(data))
			if v, ok := values["org.gradle.jvmargs"]; ok {
				jvmargs = jvmProperty{v, "org.gradle.jvmargs in " + f.source}
			}
			system, sources = append(system, values), append(sources, f.source)
		}
		addJVMProperties(props, jvmArgs(jvmargs.value), jvmargs.source)
		for i, values := range system {
			for k, v := range values {
				if name, ok := strings.CutPrefix(k, "systemProp."); ok && name != "" {
					props[name] = jvmProperty{v, sources[i]}
				}
			}
		}
	}
	return props
}

// mavenJVMProperties are the JVM properties Maven's JVM starts with:
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS (which the java launcher puts
// before its command line), then .mvn/jvm.config and MAVEN_OPTS in
// the order the launcher puts them (addMavenJVMOptions), then
// _JAVA_OPTIONS, which the JVM reads after its command line (checked with
// Maven 3.10.3 through a logging proxy) (#142), a later one winning
// (observed with Maven 3.10.3 on JDK 21, through
// -Daether.transport.http.retryHandler.count in the others); the .mvn
// folder is the one Maven reads (mavenEnv.baseDir). Maven then sets the
// -D options of .mvn/maven.config and MAVEN_ARGS (and its command line) as
// system properties before it resolves anything, so the JDK's proxy
// settings (netPropertyKeys) and the resolver's transport settings
// (mavenTransportKeys) follow them (checked with Maven 3.8.8, 3.9.11,
// 3.10.3 and 4.0.0-rc-7 through a logging proxy); its user.name stays the
// one the JVM started with.
func mavenJVMProperties(dir string, env mavenEnv) map[string]jvmProperty {
	props := mavenStartProperties(dir, env)
	config := mavenConfigFile(dir, env)
	args := env.envArgValues(dir)
	_, from := env.envArgs(dir)
	for _, name := range slices.Concat(netPropertyKeys, mavenTransportKeys, mavenProxyAuthKeys) {
		if v, ok := defineOption(config, name); ok {
			props[name] = jvmProperty{v, ".mvn/maven.config"}
		}
		if v, ok := defineOption(args, name); ok {
			props[name] = jvmProperty{v, from}
		}
	}
	return props
}

// mavenStartProperties are the -D options Maven's JVM starts with, a later
// one winning: JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, .mvn/jvm.config,
// MAVEN_OPTS, then _JAVA_OPTIONS (mavenJVMProperties) (#142).
func mavenStartProperties(dir string, env mavenEnv) map[string]jvmProperty {
	props := map[string]jvmProperty{}
	addJVMProperties(props, jvmArgs(env.getenv("JAVA_TOOL_OPTIONS")), "JAVA_TOOL_OPTIONS")
	addJVMProperties(props, jvmArgs(env.getenv("JDK_JAVA_OPTIONS")), "JDK_JAVA_OPTIONS")
	env.addMavenJVMOptions(props, dir)
	addJVMProperties(props, jvmArgs(env.getenv("_JAVA_OPTIONS")), "_JAVA_OPTIONS")
	return props
}

// mavenResolverProperties returns the configuration properties of
// maven-resolver that change how Maven sends credentials (aether.* and
// maven.resolver.transport), as Maven puts them in its session: the system
// properties of its JVM (mavenStartProperties),
// then the -D options of .mvn/maven.config and MAVEN_ARGS, which win.
// Properties of the requested settings.xml profiles, which come below
// these, are added by the caller (resolverProfileProperties). -D options
// typed on the mvn command line are not seen.
func mavenResolverProperties(dir string, env mavenEnv) map[string]string {
	return mavenSystemProperties(dir, env, resolverKey)
}

// mavenSystemProperties are the system properties of Maven's JVM that keep
// selects, from the same places as mavenResolverProperties: the JVM's
// options, then the -D options of .mvn/maven.config and MAVEN_ARGS.
func mavenSystemProperties(dir string, env mavenEnv, keep func(string) bool) map[string]string {
	out := map[string]string{}
	for k, p := range mavenJVMProperties(dir, env) {
		if keep(k) {
			out[k] = p.value
		}
	}
	config := mavenConfigFile(dir, env)
	args := env.envArgValues(dir)
	for _, source := range [][]string{config, args} {
		for k, v := range defines(source) {
			if keep(k) {
				out[k] = v
			}
		}
	}
	return out
}

// mavenProxyAuthKeys are the JVM's proxy credentials, which Maven 3.10
// sends to a JVM proxy (mavenJVMProxyAuth), also when they are -D options
// of .mvn/maven.config or MAVEN_ARGS (observed with Maven 3.10.3).
var mavenProxyAuthKeys = []string{"http.proxyUser", "http.proxyPassword", "https.proxyUser", "https.proxyPassword"}

// mavenTransportKeys are the resolver settings that decide whether Maven
// uses the JVM's HTTP proxy properties (mavenUsesJVMProxies).
var mavenTransportKeys = []string{"maven.resolver.transport", "aether.connector.http.useSystemProperties", "aether.transport.apache.useSystemProperties"}

// mavenRepoTransportKey reports whether name is the form of a
// useSystemProperties key for one repository, <key>.<repository ID>,
// which maven-resolver reads before the key itself (ConfigUtils.getBoolean
// in HttpTransporter 1.9.24 and ApacheTransporter 2.0.23 and 2.0.27;
// checked with Maven 3.9.11 and 3.10.3: behind a settings.xml mirror the
// mirror's ID counts).
func mavenRepoTransportKey(name string) bool {
	for _, k := range mavenTransportKeys[1:] {
		if id, ok := strings.CutPrefix(name, k+"."); ok && id != "" {
			return true
		}
	}
	return false
}

// resolverFlag is a boolean resolver setting for the repository id: the
// value of key.<id> when it is set, else that of key, true only for "true"
// in any case (Boolean.parseBoolean).
func resolverFlag(props map[string]jvmProperty, key, id string) bool {
	if p, ok := props[key+"."+id]; ok && id != "" {
		return strings.EqualFold(p.value, "true")
	}
	return strings.EqualFold(props[key].value, "true")
}

// mavenUsesJVMProxies reports whether the Maven of that version, with the
// resolver settings of props, routes a repository that no settings.xml
// proxy serves through the JVM's http(s).proxyHost, as the JDK's
// ProxySelector picks it (http.nonProxyHosts included), without the
// http(s).proxyUser credentials. Its Apache HttpClient does this when it
// "uses system properties": the Wagon transport, Maven's default before
// 3.9 and -Dmaven.resolver.transport=wagon later, always; the default
// transport of Maven 3.9 with -Daether.connector.http.useSystemProperties=true,
// and that of Maven 3.10 and 4 (Apache HttpClient too; Maven 4.0.0-rc-7
// ships no JDK HttpClient transport) with
// -Daether.transport.apache.useSystemProperties=true, or the key for the
// repository id (mavenRepoTransportKey). Checked with Maven 3.8.8, 3.9.11,
// 3.10.3 and 4.0.0-rc-7 through logging proxies. An unknown version is
// taken as a current one. wagon says that Maven reads the repositories
// with Wagon (mavenTransportOf).
func mavenUsesJVMProxies(version string, wagon bool, props map[string]jvmProperty, id string) bool {
	if wagon {
		return true
	}
	major, minor := mavenMajorMinor(version)
	key := "aether.transport.apache.useSystemProperties"
	if major == 3 && minor == 9 {
		key = "aether.connector.http.useSystemProperties"
	}
	return resolverFlag(props, key, id)
}

// mavenSendsJVMProxyAuth reports whether the Maven of that version, which
// routes through the JVM's proxies (mavenUsesJVMProxies), answers a 407
// from one with the JVM's proxy credentials (mavenJVMProxyAuth): the
// native transport of Maven 3.10 (maven-resolver 2.0.24 and later,
// SystemProxyAuthenticationStrategy) does, with
// -Daether.transport.apache.useSystemProperties=true. Wagon, Maven 3.9
// and Maven 4.0.0-rc-7 (resolver 2.0.23) do not. Observed with Maven
// 3.8.8, 3.9.11, 3.10.2, 3.10.3 and 4.0.0-rc-7 through a logging proxy,
// for http and https repositories. It sends them only in answer to a 407
// (challengeEach), also to a settings.xml proxy without credentials of its
// own at that host and port. An unknown version is taken as a current one.
func mavenSendsJVMProxyAuth(version string, wagon bool, props map[string]jvmProperty, id string) bool {
	if major, minor := mavenMajorMinor(version); version != "" && (major != 3 || minor < 10) {
		return false
	}
	if wagon {
		return false
	}
	return resolverFlag(props, "aether.transport.apache.useSystemProperties", id)
}

// mavenJVM is what decides, per repository, whether Maven routes through
// the JVM's proxies and sends their credentials; wagon says that it reads
// the repositories with Wagon (mavenTransportOf).
type mavenJVM struct {
	version string
	wagon   bool
	// jdk: Maven 4's JDK transport, whose HttpClient routes through the
	// JVM's proxies (ProxySelector.getDefault()) whatever the resolver's
	// options say, and does not send their credentials (observed with
	// 4.0.0-rc-5 on JDK 21 through a logging proxy).
	jdk bool
	// native: the native transport, which sends a settings.xml proxy's
	// credentials once the proxy asked for them (challengeOnce).
	native bool
	props  map[string]jvmProperty
	// query, when set, routes a repository whose URL the transport
	// refuses, which another transport reads (mavenTransport.forURL).
	query *mavenJVM
}

// newMavenJVM is the routing of the Maven of that version for the
// repositories it reads with transport kind.
func newMavenJVM(version string, kind mavenTransportKind, props map[string]jvmProperty) *mavenJVM {
	return &mavenJVM{version: version, wagon: kind == transportWagon, jdk: kind == transportJDK, native: kind == transportNative, props: props}
}

// forRepo is the routing of a repository whose URL has a query or a
// fragment (repoHasQuery) when query is set, else m.
func (m *mavenJVM) forRepo(query bool) *mavenJVM {
	if query && m.query != nil {
		return m.query
	}
	return m
}

// mavenSettingsProxy is d, a settings.xml proxy, as the Maven transport
// that m routes for sends its credentials: the native transport answers a
// 407 with them and keeps sending them to that repository; Wagon sends
// them at once (observed with Maven 3.8.8, 3.9.11, 3.10.3 and
// 4.0.0-rc-7, and with rc-5 for a repository its native transport reads:
// a CONNECT without, then with them after the 407) (#153). The JDK
// transport's wait for the 407 is the wire's (proxyHeld), which also
// follows the charset the 407 asks for.
func (m *mavenJVM) mavenSettingsProxy(d *proxyDef) *proxyDef {
	if !m.native || d.challenge != preemptive {
		return d
	}
	c := *d
	c.challenge = challengeOnce
	return &c
}

// settingsProxy is d, a settings.xml proxy for u, as Maven 3.10 uses it
// for repository id: one without credentials of its own gets the JVM's,
// in answer to a 407, when they are for its host and port (observed with
// Maven 3.10.3 through a logging proxy).
func (m *mavenJVM) settingsProxy(d *proxyDef, u *url.URL, id string) *proxyDef {
	if m.jdk && !d.socks() && d.proxy.User != nil {
		// The JDK transport's HttpClient answers a 407 through the JDK's
		// Authenticator, which leaves out Basic where the JDK disables it:
		// for an https repository's tunnel by default.
		if name, off := basicDisabled(m.props, strings.ToLower(u.Scheme)); off {
			c, p := *d, *d.proxy
			p.User, c.proxy = nil, &p
			c.noAuth = "Maven 4's JDK transport does not send Basic credentials to it, as " + name + " disables Basic"
			return &c
		}
		return d
	}
	if d.socks() || d.proxy.User != nil || !mavenSendsJVMProxyAuth(m.version, m.wagon, m.props, id) {
		return d
	}
	auth := mavenJVMProxyAuth(m.props, strings.ToLower(u.Scheme), d.proxy)
	if auth == nil {
		return d
	}
	c, p := *d, *d.proxy
	p.User, c.proxy, c.challenge = auth, &p, challengeEach
	return &c
}

// jvmProxy is the JVM's proxy for u among defs (with the credentials
// mavenJVMProxyAuth found) as Maven uses it for repository id: none
// unless it uses the JVM's proxies for it, and without credentials unless
// it sends them, with a note when there were some.
func (m *mavenJVM) jvmProxy(defs []proxyDef, u *url.URL, id string) *proxyDef {
	if !m.jdk && !mavenUsesJVMProxies(m.version, m.wagon, m.props, id) {
		return nil
	}
	d := proxyFor(defs, u, false)
	if d == nil || mavenSendsJVMProxyAuth(m.version, m.wagon, m.props, id) {
		return d
	}
	c, p := *d, *d.proxy
	p.User, c.proxy = nil, &p
	if user, ok := m.props[d.scheme+".proxyUser"]; ok && !isNetProperty(user) {
		c.noAuth = "this Maven does not send -D" + d.scheme + ".proxyUser (" + user.source + ") to it; Maven 3.10 does, with -Daether.transport.apache.useSystemProperties=true"
	}
	return &c
}

// mavenJVMProxyAuth is what Maven 3.10 sends to the JVM's proxy p when it
// asks for credentials (HTTP 407) for a repository of scheme: the
// <scheme>.proxyUser and <scheme>.proxyPassword system properties when
// <scheme>.proxyHost names p's host (case ignored) and <scheme>.proxyPort
// its port (read with Integer.parseInt, 80 or 443 when it is not set; a
// port that is not a decimal number matches nothing), else those of the
// other prefix under the same rule. The password defaults to "". nil when
// neither matches. net.properties holds no credentials Maven reads.
func mavenJVMProxyAuth(props map[string]jvmProperty, scheme string, p *url.URL) *url.Userinfo {
	other := "https"
	if scheme == "https" {
		other = "http"
	}
	for _, prefix := range []string{scheme, other} {
		get := func(name string) (string, bool) {
			v, ok := props[prefix+".proxy"+name]
			if !ok || isNetProperty(v) {
				return "", false
			}
			return v.value, true
		}
		host, ok := get("Host")
		if !ok || !strings.EqualFold(host, p.Hostname()) {
			continue
		}
		port := int64(80)
		if prefix == "https" {
			port = 443
		}
		if v, ok := get("Port"); ok {
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil {
				continue
			}
			port = n
		}
		user, ok := get("User")
		if !ok || strconv.FormatInt(port, 10) != p.Port() {
			continue
		}
		pass, _ := get("Password")
		return url.UserPassword(user, pass)
	}
	return nil
}

// mavenMajorMinor reads the major and minor version of a Maven version
// such as 3.9.11 or 4.0.0-rc-7; 0, 0 when it is not known.
func mavenMajorMinor(version string) (major, minor int) {
	parts := strings.SplitN(strings.TrimSpace(version), ".", 3)
	if len(parts) < 2 {
		return 0, 0
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(strings.SplitN(parts[1], "-", 2)[0])
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return major, minor
}

// millLocalProperty are the first parts of the property names Mill's JVM
// launcher does not pass on (ClientUtil.getUserSetProperties, Mill 1.4.1).
var millLocalProperty = map[string]bool{"path": true, "line": true, "native": true, "sun": true, "os": true, "java": true, "file": true, "jdk": true, "user": true}

// millNativeLauncher reports whether the build runs Mill's native launcher:
// the bootstrap script ./mill (1.x) downloads it on macOS and Linux unless
// the version ends in -jvm (MILL_VERSION, else .mill-version,
// .config/mill-version, build.mill.yaml or the build file's header, as the
// script reads them). On Linux the scripts of Mill 1.1 and later fall back
// to the JVM launcher when glibc is older than the version they name
// (millNeedsGlibc). Without a ./mill, jvmup runs the mill on PATH, taken to
// be a JVM launcher, as Homebrew's is.
func millNativeLauncher(projectDir, goos string, getenv func(string) string) bool {
	if projectDir == "" || (goos != "darwin" && goos != "linux") {
		return false
	}
	script, err := readfile.Limit(filepath.Join(projectDir, "mill"), 256<<20) // may be a self-contained jar
	if err != nil {
		return false
	}
	v := strings.TrimSpace(getenv("MILL_VERSION"))
	if v == "" {
		v = pinnedMillVersion(projectDir)
	}
	if strings.HasSuffix(v, "-jvm") {
		return false
	}
	if major, _, _ := strings.Cut(v, "."); major == "0" {
		return false
	}
	if goos == "linux" {
		if major, minor, ok := millNeedsGlibc(script); ok {
			return glibcAtLeast(glibcVersion(), major, minor)
		}
	}
	return true
}

// millGlibcCheck finds the glibc version the bootstrap script's
// check_glibc_version requires (2.39 in the scripts of Mill 1.1.0 to 1.3.1,
// 2.43 in those of 1.4.x; those of 1.0.x have no check).
var millGlibcCheck = regexp.MustCompile(`required_version="([0-9]+)\.([0-9]+)"`)

// millNeedsGlibc returns the glibc version the ./mill script needs for the
// native launcher on Linux; ok is false when it checks none.
func millNeedsGlibc(script []byte) (major, minor int, ok bool) {
	if !bytes.Contains(script, []byte("check_glibc_version")) {
		return 0, 0, false
	}
	m := millGlibcCheck.FindSubmatch(script)
	if m == nil {
		return 0, 0, false
	}
	major, _ = strconv.Atoi(string(m[1]))
	minor, _ = strconv.Atoi(string(m[2]))
	return major, minor, true
}

// glibcAtLeast compares the version check_glibc_version reads with the one
// it requires; "" (not found, as with musl) is too old, as for the script.
func glibcAtLeast(found string, major, minor int) bool {
	m := lddVersion.FindStringSubmatch(found)
	if m == nil {
		return false
	}
	maj, _ := strconv.Atoi(m[1])
	mnr, _ := strconv.Atoi(m[2])
	return maj > major || maj == major && mnr >= minor
}

// lddVersion is what check_glibc_version takes from the first line of
// "ldd --version": the major.minor at its end.
var lddVersion = regexp.MustCompile(`([0-9]+)\.([0-9]+)$`)

// glibcVersion is the first line of "ldd --version" (its standard output,
// as the script reads it), read once; tests replace it.
var glibcVersion = sync.OnceValue(func() string {
	out, _ := exec.Command("ldd", "--version").Output()
	first, _, _ := strings.Cut(string(out), "\n")
	return first
})

// pinnedMillVersion is the version the bootstrap script reads from the
// build's files: the first line of .mill-version or .config/mill-version,
// else the mill-version: entry of build.mill.yaml or of the "//|" header
// of build.mill, build.mill.scala or build.sc.
func pinnedMillVersion(dir string) string {
	for _, f := range []string{".mill-version", filepath.Join(".config", "mill-version")} {
		if b, err := readfile.Read(filepath.Join(dir, f)); err == nil {
			first, _, _ := strings.Cut(strings.ReplaceAll(string(b), "\r", "\n"), "\n")
			return strings.TrimSpace(first)
		}
	}
	value := func(line string) string {
		_, v, _ := strings.Cut(line, ":")
		v, _, _ = strings.Cut(v, "#")
		return strings.TrimSpace(strings.NewReplacer(`"`, "", "'", "").Replace(v))
	}
	if b, err := readfile.Read(filepath.Join(dir, "build.mill.yaml")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "mill-version:") {
				return value(line)
			}
		}
		return ""
	}
	for _, f := range []string{"build.mill", "build.mill.scala", "build.sc"} {
		b, err := readfile.Read(filepath.Join(dir, f))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if i := strings.Index(line, "//|"); i >= 0 && strings.Contains(line[i:], "mill-version") {
				return value(line[i:])
			}
		}
		return ""
	}
	return ""
}

// sbtBatWords are the options sbt.bat takes from .jvmopts or .sbtopts:
// it reads them with a bare for /F, which takes the first word of each
// line (words end at spaces and tabs) and skips lines whose word starts
// with ";", and it skips a word that starts with "#" (from the scripts of
// 1.9.7, 1.10.0, 1.11.7, 1.12.0 and 2.1.3; not run on Windows) (#183).
func sbtBatWords(data []byte) []string {
	var words []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.FieldsFunc(strings.TrimSuffix(line, "\r"), func(r rune) bool { return r == ' ' || r == '\t' })
		if len(fields) > 0 && !strings.HasPrefix(fields[0], ";") && !strings.HasPrefix(fields[0], "#") {
			words = append(words, fields[0])
		}
	}
	return words
}

// sbtComment is a comment after an option in an sbt options file.
var sbtComment = regexp.MustCompile(`[ \t]+#.*`)

// etcSbtopts are the machine-wide sbtopts files of the sbt launcher script:
// /etc/sbt/sbtopts, which Homebrew's sbt moves to its prefix.
var etcSbtopts = []string{"/etc/sbt/sbtopts", "/opt/homebrew/etc/sbtopts", "/usr/local/etc/sbtopts", "/home/linuxbrew/.linuxbrew/etc/sbtopts"}

// lookPath finds a command on PATH; tests replace it.
var lookPath = exec.LookPath

// SbtSystemProperties returns the -D system properties the JVM that sbt's
// runner starts in projectDir has, as far as jvmup can see them, in the
// runner's order (jvmProxyProperties), for the values a build reads
// before jvmup's plugin runs.
func SbtSystemProperties(projectDir, home string) map[string]string {
	props := map[string]string{}
	for k, p := range jvmProxyProperties("sbt", projectDir, home, os.Getenv) {
		props[k] = p.value
	}
	return props
}

// sbtRunnerVersion is the version of sbt's runner script on PATH (sbt.bat
// on Windows), "" when jvmup cannot tell; tests replace it.
var sbtRunnerVersion = readSbtRunnerVersion

var (
	// sbtRunnerVersionLine is the line of a released runner script that
	// names its version: declare init_sbt_version=1.12.0 in sbt, set
	// init_sbt_version=1.12.0 in sbt.bat (a script from sbt's sources says
	// _to_be_replaced).
	sbtRunnerVersionLine = regexp.MustCompile(`(?mi)^[ \t]*(?:declare[ \t]+|set[ \t]+)?init_sbt_version=([0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.\-]*)`)
	// sbtRunnerExec is the line of a wrapper that runs another script,
	// as Homebrew's bin/sbt runs libexec/bin/sbt.
	sbtRunnerExec = regexp.MustCompile(`(?m)\bexec[ \t]+"([^"$]+)"`)
)

// readSbtRunnerVersion reads the version of the runner script that sbt on
// PATH (sbt.bat on Windows) is, from its init_sbt_version line, following
// one wrapper that execs another script by its absolute path. The runner's
// version, not the build's sbt.version, decides which variables it puts
// on java's command line (#158).
func readSbtRunnerVersion(goos string) string {
	name := "sbt"
	if goos == "windows" {
		name = "sbt.bat"
	}
	p, err := lookPath(name)
	if err != nil {
		return ""
	}
	for range 2 {
		f, err := os.Open(p)
		if err != nil {
			return ""
		}
		data, _ := io.ReadAll(io.LimitReader(f, 1<<20))
		f.Close()
		if m := sbtRunnerVersionLine.FindSubmatch(data); m != nil {
			return string(m[1])
		}
		m := sbtRunnerExec.FindSubmatch(data)
		if m == nil || !filepath.IsAbs(string(m[1])) {
			return ""
		}
		p = string(m[1])
	}
	return ""
}

// globalSbtopts returns the global options files the sbt launcher reads
// before the project's .sbtopts. The launcher script (of sbt 1.13 and 2.1) reads
// one machine file, the first that exists of $SBT_ETC_FILE,
// $XDG_CONFIG_HOME/sbt/sbtopts (~/.config/sbt/sbtopts) and /etc/sbt/sbtopts,
// and only without one its installation's conf/sbtopts. sbt.bat on Windows
// reads conf/sbtconfig.txt (when there is no SBT_OPTS and no .sbtopts,
// which jvmProxyProperties checks). The installation is $SBT_HOME, else the
// directory above the sbt on PATH.
func globalSbtopts(home string, getenv func(string) string, goos string) []string {
	exists := func(f string) bool {
		info, err := os.Stat(f)
		return err == nil && info.Mode().IsRegular()
	}
	sbtHome := getenv("SBT_HOME")
	if sbtHome == "" {
		name := "sbt"
		if goos == "windows" {
			name = "sbt.bat"
		}
		if p, err := lookPath(name); err == nil {
			if real, err := filepath.EvalSymlinks(p); err == nil {
				p = real
			}
			sbtHome = filepath.Dir(filepath.Dir(p))
		}
	}
	if goos == "windows" {
		if f := filepath.Join(sbtHome, "conf", "sbtconfig.txt"); sbtHome != "" && exists(f) {
			return []string{f}
		}
		return nil
	}
	config := getenv("XDG_CONFIG_HOME")
	if config == "" && home != "" {
		config = filepath.Join(home, ".config")
	}
	var machine []string
	if f := getenv("SBT_ETC_FILE"); f != "" {
		machine = append(machine, f)
	}
	if config != "" {
		machine = append(machine, filepath.Join(config, "sbt", "sbtopts"))
	}
	for _, f := range append(machine, etcSbtopts...) {
		if exists(f) {
			return []string{f}
		}
	}
	if f := filepath.Join(sbtHome, "conf", "sbtopts"); sbtHome != "" && exists(f) {
		return []string{f}
	}
	return nil
}

// defaultNonProxyHosts is the JDK's http.nonProxyHosts and
// socksNonProxyHosts when they are not set.
const defaultNonProxyHosts = "localhost|127.*|[::1]|0.0.0.0|[::0]"

// jdkNonProxyHosts returns the hosts the JDK connects to directly for the
// property: its value with the defaults added (since JDK 11), the defaults
// when it is not set, and none when it is set to "".
func jdkNonProxyHosts(props map[string]jvmProperty, name string) []string {
	p, ok := props[name]
	switch {
	case !ok:
		return splitNonProxyHosts(defaultNonProxyHosts)
	case p.value == "":
		return nil
	}
	return splitNonProxyHosts(p.value + "|" + defaultNonProxyHosts)
}

// jvmProxies turns JVM proxy properties into proxies, as the JDK's default
// ProxySelector, which Gradle and coursier use, picks them (read in the JDK
// 17 and 21 sources; checked with JDK 21, Gradle 9.9 and sbt 1.9 and 1.13
// through a logging proxy):
//
//   - For an https repository https.proxyHost, else the legacy proxyHost,
//     else socksProxyHost; for an http one the same with http.proxyHost.
//     Hosts in http.nonProxyHosts go direct.
//   - The port is the first of the matching proxyPort and, for an HTTP
//     proxy, the other prefix's that is a non-zero integer (an invalid one
//     counts as missing), else 443, 80 or 1080. A port out of range makes
//     the JVM fail the request, and jvmup too.
//   - A SOCKS proxy speaks SOCKS5, or SOCKS4 with socksProxyVersion=4.
//     Gradle's HTTP client leaves SOCKS to the socket, so under Gradle no
//     repository uses it this way; coursier's URLConnection does.
//
// The last def, scheme "socket", is socksProxyHost as every socket of the
// JVM uses it, for hosts not in socksNonProxyHosts: those the selector
// sends direct, and under Gradle the connection to an HTTP proxy too.
//
// Proxy credentials: Gradle sends http(s).proxyUser and
// http(s).proxyPassword to the proxy at the host and port it scopes them
// to (gradleProxyAuth); Mill and scala-cli
// send what coursier's proxy Authenticator gives (coursierProxyAuth), so do
// Pants and rules_jvm_external through coursier's launcher, as far as the
// JDK lets Basic authentication through (basicDisabled). Ivy (Ant, Groovy
// Grape, sbt's Ivy) answers with ivyUser or its own entries, for the
// repositories it reads (settings.routeFor). Maven 3.10's native
// transport sends them too, on its own path (mavenJVMProxyAuth). The JVM
// itself, sbt's coursier and the other tools send none, to any proxy, and
// no tool sends java.net.socks.username: the JDK offers a SOCKS5 proxy the
// user name with no password.
//
// The JDK takes a host as written: only an unset or empty property is
// missing, and a host with white space around it cannot be resolved, so
// every request through that proxy fails (checked with JDK 21).
func jvmProxies(props map[string]jvmProperty, tool string) []proxyDef {
	var defs []proxyDef
	set := func(name string) bool { return props[name].value != "" }
	build := func(scheme, from string, ports []string, defaultPort int64) proxyDef {
		return jvmProxy(props, scheme, from, ports, defaultPort)
	}
	version := socksVersion(props)
	for _, scheme := range []string{"https", "http"} {
		defaultPort := map[string]int64{"https": 443, "http": 80}[scheme]
		var d proxyDef
		switch {
		case set(scheme + ".proxyHost"):
			from := scheme + ".proxyHost"
			d = build("http", from, []string{scheme + ".proxyPort", "proxyPort"}, defaultPort)
			if coursierProxyTools[tool] {
				d.proxy.User, d.challenge = coursierProxyAuth(props, props[from].value, d.proxy.Port()), challengeJVM
				if d.proxy.User == nil {
					d.noAuth = coursierProxyNoAuth(props, props[from].value, d.proxy.Port())
				}
			}
		case set("proxyHost"):
			d = build("http", "proxyHost", []string{"proxyPort", scheme + ".proxyPort"}, defaultPort)
			if coursierProxyTools[tool] {
				d.proxy.User, d.challenge = coursierProxyAuth(props, props["proxyHost"].value, d.proxy.Port()), challengeJVM
				if d.proxy.User == nil {
					d.noAuth = coursierProxyNoAuth(props, props["proxyHost"].value, d.proxy.Port())
				}
			}
		case set("socksProxyHost") && tool != "gradle":
			d = build(version, "socksProxyHost", []string{"socksProxyPort"}, 1080)
		default:
			continue
		}
		if tool == "gradle" {
			d.proxy.User, d.noAuth = gradleProxyAuth(props, scheme, d.proxy)
		}
		if jdkAuthSchemeTools[tool] || ivyProxyTools[tool] {
			_, d.disabledSchemes = jdkDisabledSchemes(props, scheme)
		}
		if ivyProxyTools[tool] && d.proxy.Scheme == "http" {
			d.ivyUser, d.ivyNoAuth = ivyProxyAuth(props, scheme)
		}
		if d.proxy.User != nil && jdkAuthSchemeTools[tool] {
			if name, off := basicDisabled(props, scheme); off {
				d.proxy.User = nil
				d.noAuth = "its credentials are not sent, as -D" + name + " (" + props[name].source + ") disables Basic authentication"
			}
		}
		d.scheme, d.nonProxy = scheme, jdkNonProxyHosts(props, "http.nonProxyHosts")
		defs = append(defs, d)
	}
	if d, ok := jvmSocketProxy(props); ok {
		defs = append(defs, d)
	}
	return defs
}

// ivyProxyAuth is what Ivy's IvyAuthenticator, over the JDK, answers an
// HTTP proxy with for a repository of scheme: -Dhttp.proxyUser and
// -Dhttp.proxyPassword ("" when not set), as written, for http and https
// repositories alike, when the user is not blank (String.trim); never the
// https.* ones. The JDK then answers only a Basic challenge it does not
// disable (jdkDisabledSchemes): through a tunnel, not by default. Observed
// with Ivy 2.6.0 over JDK 21.0.13 and 25 through a logging proxy; sbt's
// Ivy 2.3.0-sbt-77cc781 reads the same properties, by its bytecode
// (#111). noAuth says why nothing is sent, for HTTP 407.
func ivyProxyAuth(props map[string]jvmProperty, scheme string) (user *url.Userinfo, noAuth string) {
	system := func(name string) (jvmProperty, bool) {
		p, ok := props[name]
		return p, ok && !isNetProperty(p)
	}
	name, ok := system("http.proxyUser")
	if !ok || strings.TrimFunc(name.value, func(r rune) bool { return r <= ' ' }) == "" {
		if p, ok := system("https.proxyUser"); ok && p.value != "" {
			return nil, "Ivy answers a proxy with -Dhttp.proxyUser only, not -Dhttps.proxyUser (" + p.source + ")"
		}
		return nil, ""
	}
	if prop, off := basicDisabled(props, scheme); off {
		if p, ok := props[prop]; ok {
			return nil, "Ivy's -Dhttp.proxyUser (" + name.source + ") is not sent, as -D" + prop + " (" + p.source + ") disables Basic authentication"
		}
		return nil, "the JDK does not send Ivy's -Dhttp.proxyUser (" + name.source + ") through a tunnel: " + prop + " disables Basic authentication by default"
	}
	pass, _ := system("http.proxyPassword")
	return url.UserPassword(name.value, pass.value), ""
}

// gradleProxyAuth is what Gradle (9.9.4) sends to the HTTP proxy p, which
// serves repositories of scheme: it scopes http.proxyUser and
// http.proxyPassword, then https.proxyUser and https.proxyPassword (which
// win for the same scope), to the host of the same prefix and its port, all
// trimmed, the port read with Integer.parseInt (80 or 443 when it is not
// set or not a decimal number; JavaSystemPropertiesProxySettings). They
// go to any proxy at that host and port, whichever property chose it,
// while the JDK reads the port its own way (jvmInteger). So -Dhttps.proxyPort
// written as 0xC38, #C38 or 06070 routes to port 3128 but scopes the
// credentials to 443, and a proxy from proxyHost and proxyPort gets the
// credentials of a prefix only at the same host and port (checked with
// Gradle 9.9.4 through a logging proxy). noAuth says why the credentials
// of scheme's own prefix are not sent, for HTTP 407.
func gradleProxyAuth(props map[string]jvmProperty, scheme string, p *url.URL) (user *url.Userinfo, noAuth string) {
	host, port := p.Hostname(), p.Port()
	// Gradle reads system properties, not net.properties.
	system := func(name string) string {
		if v := props[name]; !isNetProperty(v) {
			return v.value
		}
		return ""
	}
	for _, prefix := range []string{"http", "https"} {
		name := strings.TrimSpace(system(prefix + ".proxyUser"))
		h := strings.Trim(strings.TrimSpace(system(prefix+".proxyHost")), "[]")
		if name == "" || h == "" {
			continue
		}
		scope := gradleProxyPort(system(prefix+".proxyPort"), map[string]int64{"https": 443, "http": 80}[prefix])
		if strings.EqualFold(h, host) && strconv.FormatInt(scope, 10) == port {
			user = url.UserPassword(name, strings.TrimSpace(props[prefix+".proxyPassword"].value))
		} else if prefix == scheme && namesProxyHost(h) {
			noAuth = fmt.Sprintf("Gradle sends -D%s.proxyUser (%s) only to %s:%d, as it reads -D%s.proxyPort as a decimal number", prefix, props[prefix+".proxyUser"].source, h, scope, prefix)
		}
	}
	if user != nil {
		noAuth = ""
	}
	return user, noAuth
}

// gradleProxyPort reads a proxy port as Gradle does: trimmed, with
// Integer.parseInt, else defaultPort.
func gradleProxyPort(s string, defaultPort int64) int64 {
	if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 32); err == nil {
		return n
	}
	return defaultPort
}

// jvmSocketProxy is the SOCKS proxy every socket of the JVM uses, from
// socksProxyHost, for hosts not in socksNonProxyHosts.
func jvmSocketProxy(props map[string]jvmProperty) (proxyDef, bool) {
	if props["socksProxyHost"].value == "" {
		return proxyDef{}, false
	}
	d := jvmProxy(props, socksVersion(props), "socksProxyHost", []string{"socksProxyPort"}, 1080)
	d.scheme, d.nonProxy = "socket", jdkNonProxyHosts(props, "socksNonProxyHosts")
	return d, true
}

// socksVersion is the SOCKS version the JDK speaks first: SOCKS5, or SOCKS4
// with socksProxyVersion=4.
func socksVersion(props map[string]jvmProperty) string {
	if v, ok := jvmInteger(props["socksProxyVersion"].value); ok && v == 4 {
		return "socks4"
	}
	return "socks5"
}

// jvmProxy is the proxy the JVM property from names, as scheme (http,
// socks4 or socks5), at the first of ports that is set, else defaultPort.
// A SOCKS proxy carries the JVM's -Duser.name, when set, as its user.
func jvmProxy(props map[string]jvmProperty, scheme, from string, ports []string, defaultPort int64) proxyDef {
	port, err := jvmProxyPort(props, ports, defaultPort)
	p := props[from]
	if err == "" && strings.ContainsFunc(p.value, unicode.IsSpace) {
		err = fmt.Sprintf("-D%s (%s) has white space in its host name, which the JVM keeps, so it cannot resolve the proxy and fails every request through it", from, p.source)
	} else if !namesProxyHost(p.value) {
		// Before a port's error: the port may be a part of the same cut
		// value (hideRJEProxyHost).
		err = noProxyHost("-D" + from + " (" + p.source + ")")
	}
	u := &url.URL{Scheme: scheme, Host: net.JoinHostPort(strings.Trim(p.value, "[]"), strconv.FormatInt(port, 10))}
	if name, ok := props["user.name"]; ok && scheme != "http" {
		u.User = url.User(name.value)
	}
	return proxyDef{proxy: u, jdk: true, err: err, source: "-D" + from + " (" + p.source + ")"}
}

// jdkAuthSchemeTools are the coursier tools on a JVM, whose
// HttpURLConnection reads jdk.http.auth.*.disabledSchemes when it is first
// used: Mill (checked with 1.4.1) and rules_jvm_external's coursier.jar
// (checked with 2.1.24). The native scala-cli 1.19.0 sends Basic
// credentials whatever the property says (checked through a logging
// proxy); Pants' native coursier launcher is taken to do the same (not
// checked).
var jdkAuthSchemeTools = map[string]bool{"mill": true, "bazel": true}

// ivyProxyTools are the tools that read repositories with Ivy, whose
// IvyAuthenticator (over the JDK) answers a proxy with -Dhttp.proxyUser,
// and whose Ivy over Apache HttpClient answers it with its own entries
// (settings.routeFor).
var ivyProxyTools = map[string]bool{"ant": true, "scripts": true, "sbt": true}

// jdkAuthPrefTools are the tools whose JVM's HttpURLConnection reads
// -Dhttp.auth.preference (jdkAuthPreference): coursier's proxy
// Authenticator in Mill (checked with 1.4.1 through a logging proxy) and
// rules_jvm_external's coursier.jar, and Ivy over the JDK in Ant, Groovy
// Grape and sbt (Ivy 2.6.0 checked). The native scala-cli answers Digest
// whatever it says (checked with 1.20.0); Pants' native coursier is taken
// to do the same (not checked) (#111).
var jdkAuthPrefTools = map[string]bool{"mill": true, "ant": true, "scripts": true, "sbt": true}

// basicDisabled reports whether the JDK's HttpURLConnection refuses Basic
// authentication to an HTTP proxy for a repository of scheme
// (jdkDisabledSchemes names it). name is the property.
func basicDisabled(props map[string]jvmProperty, scheme string) (name string, off bool) {
	name, schemes := jdkDisabledSchemes(props, scheme)
	return name, slices.Contains(schemes, "basic")
}

// jdkDisabledSchemes are the authentication schemes the JDK's
// HttpURLConnection does not use with an HTTP proxy for a repository of
// scheme: for https (a CONNECT tunnel)
// jdk.http.auth.tunneling.disabledSchemes, Basic by default
// (net.properties), and for http jdk.http.auth.proxying.disabledSchemes,
// by default none. The list is read as the JDK 17, 21 and 25 read it
// (schemesListToSet): split at commas with the white space around them,
// in lower case. name is the property.
func jdkDisabledSchemes(props map[string]jvmProperty, scheme string) (name string, schemes []string) {
	name, value := "jdk.http.auth.proxying.disabledSchemes", ""
	if scheme == "https" {
		name, value = "jdk.http.auth.tunneling.disabledSchemes", "Basic"
	}
	if p, ok := props[name]; ok {
		value = p.value
	}
	if value == "" {
		return name, nil
	}
	for _, s := range schemeSeparator.Split(value, -1) {
		schemes = append(schemes, strings.ToLower(s))
	}
	// String.split drops the empty strings at the end.
	for len(schemes) > 0 && schemes[len(schemes)-1] == "" {
		schemes = schemes[:len(schemes)-1]
	}
	return name, schemes
}

// schemeSeparator is the JDK's \s*,\s*.
var schemeSeparator = regexp.MustCompile(`[ \t\n\x0B\f\r]*,[ \t\n\x0B\f\r]*`)

// jvmProxyPort is the proxy port the JDK picks: the first of names that is
// a non-zero integer, else defaultPort. err is set for a port out of range.
func jvmProxyPort(props map[string]jvmProperty, names []string, defaultPort int64) (port int64, err string) {
	for _, name := range names {
		p := props[name]
		if p.value == cutProxyPort {
			return defaultPort, "the proxy's port from -D" + name + " (" + p.source + ") is a part of a user or password with a /, ? or # in it, so jvmup sends no request through that proxy (the value is not shown)"
		}
		if n, ok := jvmInteger(p.value); ok && n != 0 {
			if n < 0 || n > 65535 {
				return n, fmt.Sprintf("-D%s=%s (%s) is out of range, so the JVM fails every request through that proxy", name, p.value, p.source)
			}
			return n, ""
		}
	}
	return defaultPort, ""
}

// netPropertyKeys are the proxy settings the JDK reads with NetProperties
// (DefaultProxySelector, SocksSocketImpl, HttpURLConnection): the system
// property, else the value in $JAVA_HOME/conf/net.properties. Gradle's
// proxy credentials and coursier's proxy setup read system properties
// only (isNetProperty).
var netPropertyKeys = []string{
	"https.proxyHost", "https.proxyPort", "http.proxyHost", "http.proxyPort", "http.nonProxyHosts",
	"proxyHost", "proxyPort", "socksProxyHost", "socksProxyPort", "socksNonProxyHosts", "socksProxyVersion",
	"jdk.http.auth.tunneling.disabledSchemes", "jdk.http.auth.proxying.disabledSchemes",
	jdkDisableRetryConnect, jdkRetryLimit,
}

// netPropertiesSuffix ends the source of a value from net.properties.
const netPropertiesSuffix = "net.properties of the JDK"

// addNetProperties adds the values of conf/net.properties in javaHome for
// the netPropertyKeys that props does not set (checked with Gradle 9.9.4
// and a copy of JDK 21 whose net.properties names a proxy).
func addNetProperties(props map[string]jvmProperty, javaHome string) {
	if javaHome == "" {
		return
	}
	file := filepath.Join(javaHome, "conf", "net.properties")
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	values := parseProperties(javaprops.Latin1(data))
	for _, k := range netPropertyKeys {
		if _, ok := props[k]; ok {
			continue
		}
		if v, ok := values[k]; ok {
			props[k] = jvmProperty{v, file + ", the " + netPropertiesSuffix}
		}
	}
}

// isNetProperty reports whether p came from net.properties rather than a
// system property.
func isNetProperty(p jvmProperty) bool { return strings.HasSuffix(p.source, netPropertiesSuffix) }

// withAppended sets in props the system properties the build tool sets
// itself once its JVM started (model.BuildConfig.AppendedProperties:
// JeKa's jeka.cmd._append), over the others, and returns props. JeKa
// sets them before it reads a repository, and its HttpClient reads them
// then: its proxy and its limits (checked with 0.11.79 and a logging
// server: -Dhttp.proxyHost and -Djdk.httpclient.redirects.retrylimit in
// jeka.cmd._append take effect) (#167).
func withAppended(props map[string]jvmProperty, b *model.BuildConfig) map[string]jvmProperty {
	if b == nil {
		return props
	}
	for k, v := range b.AppendedProperties {
		props[k] = jvmProperty{v, "jeka.cmd._append"}
	}
	return props
}

// buildProxyProperties are the proxy properties the exporter read inside
// the build tool's JVM (Gradle's, sbt's, the JVM Mill resolves in), with
// that JVM as their source; for Pants, those of its [coursier].jvm_options.
func buildProxyProperties(tool string, values model.JVMProperties) map[string]jvmProperty {
	source := tool + "'s JVM"
	switch tool {
	case "gradle":
		source = "Gradle's JVM"
	case "mill":
		source = "Mill's JVM"
	case "pants":
		// Pants passes them to coursier's launcher as -J-D options.
		source = "[coursier].jvm_options in pants.toml"
	}
	props := map[string]jvmProperty{}
	for k, v := range values {
		props[k] = jvmProperty{v, source}
	}
	return props
}

// route is how a request reaches its repository: through the HTTP proxy
// http, if set; through the SOCKS proxy socks, if set, which then carries
// the connection to the HTTP proxy or to the repository; else directly.
type route struct{ http, socks *proxyDef }

// routeKey holds a request's route in its context, for the transport's
// Proxy and DialContext functions.
type routeKey struct{}

// repoIDKey holds the ID of the repository a request is for in its context
// (Client.get), for route.
type repoIDKey struct{}

// repoURLKey marks a request's context with the URL of its repository as
// the build declares it (model.Repository.URL).
type repoURLKey struct{}

// repoQueryKey marks a request's context when its repository's URL had
// credential parameters in its query (model.Repository.QueryCredentials).
type repoQueryKey struct{}

// repoHasQuery reports whether repo's URL has a query or a fragment, also
// one of credential parameters that the model keeps apart, which some of
// Maven's transports refuse (mavenTransport.forURL).
func repoHasQuery(repo model.Repository) bool {
	return repo.QueryCredentials != "" || strings.ContainsAny(repo.URL, "?#")
}

// route picks the proxies for u as the build tool's JVM would. Without an
// HTTP proxy, or under Gradle (whose HTTP client opens plain sockets) also
// with one, the connection goes through the socket's SOCKS proxy unless
// socksNonProxyHosts names its host. coursier's URLConnection connects to
// an HTTP proxy without SOCKS (checked with sbt 1.13 and a plain JVM).
//
// repoID is the ID of the repository asked (a mirror's when one stands in),
// whose resolver settings Maven reads.
func (s *settings) route(u *url.URL, repoID string) (route, error) {
	return s.routeVia(u, model.Repository{ID: repoID})
}

// routeVia is route for repository repo, whose reader's JVM may have
// proxies of its own; routeFor adds how Ivy answers the proxy. With Ivy's
// (ivyProxies), the JDK's client reads the repository, not the tool's other
// one: an http proxy does not serve https repositories, and the connection
// to the proxy goes without SOCKS (#142). In a scripts build JBang's and
// Kotlin's runners have theirs too (runnerProxies) (#173). A repository
// whose URL has a query or a fragment, which Maven may read with another
// transport, goes as that one routes (mavenJVM.forRepo) (#153).
func (s *settings) routeVia(u *url.URL, repo model.Repository) (route, error) {
	var r route
	var m *mavenJVM
	if s.mavenJVM != nil {
		m = s.mavenJVM.forRepo(repoHasQuery(repo))
	}
	proxies, own := s.proxies, repo.ReadByIvy() && s.ivyProxies != nil
	if own {
		proxies = s.ivyProxies
	} else if p, ok := s.runnerProxies[scriptRunner(repo)]; ok && s.tool == "scripts" {
		proxies = p
	}
	d := proxyFor(proxies, u, s.httpForHTTPS && !own)
	switch {
	case d != nil && m != nil:
		d = m.settingsProxy(m.mavenSettingsProxy(d), u, repo.ID)
	case d == nil && m != nil:
		d = m.jvmProxy(s.jvmProxies, u, repo.ID)
	case d == nil:
		d = proxyFor(s.jvmProxies, u, false)
	}
	if d != nil {
		if why := d.unusable(); why != "" {
			return r, errors.New(why)
		}
	}
	host := u.Hostname()
	switch {
	case d != nil && d.socks() && s.jekaJDK:
		// JeKa's native engine: the JDK's HttpClient takes a SOCKS
		// proxy as no proxy (#153).
		return r, nil
	case d != nil && d.socks():
		return route{socks: d}, nil
	case d != nil:
		r.http = d
		if !s.socksForProxy || own {
			return r, nil
		}
		host = d.proxy.Hostname()
	}
	for i := range proxies {
		sd := &proxies[i]
		if sd.scheme != "socket" || !sd.jdk || sd.bypasses(host) {
			continue
		}
		if m != nil && m.jdk {
			// Maven's HTTP clients (Apache HttpClient in Maven 3 and 4,
			// Wagon) open plain sockets, which go through -DsocksProxyHost,
			// also to an HTTP proxy (checked with Maven 3.8.8, 3.9.11,
			// 3.10.3 and 4.0.0-rc-7, and with rc-5 for a repository its
			// native transport reads (#153)). The JDK transport's
			// HttpClient opens socket channels, which do not (observed with
			// 4.0.0-rc-5 on JDK 21).
			break
		}
		if why := sd.unusable(); why != "" {
			return r, errors.New(why)
		}
		r.socks = sd
		break
	}
	return r, nil
}

// proxy is the http.Transport Proxy function: the environment's proxy when
// HTTPS_PROXY or HTTP_PROXY is set, else the build tool's HTTP proxy, if
// any. SOCKS proxies are left to dial.
func (s *settings) proxy(req *http.Request) (*url.URL, error) {
	if s.proxyEnv {
		return environmentProxy(req)
	}
	r, ok := req.Context().Value(routeKey{}).(route)
	if !ok {
		var err error
		repo, ok := req.Context().Value(repoCtxKey{}).(model.Repository)
		if !ok {
			repo.ID, _ = req.Context().Value(repoIDKey{}).(string)
		}
		if r, err = s.routeFor(req.URL, repo); err != nil {
			return nil, err
		}
	}
	if r.http != nil {
		// Without its userinfo, which net/http would send as UTF-8: the
		// routing transport sends the credentials (Client.proxyAuthorization).
		p := *r.http.proxy
		p.User = nil
		return &p, nil
	}
	return nil, nil
}

// dial is the http.Transport DialContext function: through the SOCKS proxy
// of the request's route, if it has one, else directly.
func (s *settings) dial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	if r, ok := ctx.Value(routeKey{}).(route); ok && r.socks != nil && !s.proxyEnv {
		return dialSOCKS(ctx, d, r.socks.proxy, addr)
	}
	return d.DialContext(ctx, network, addr)
}

// mavenProxies are the active settings.xml proxies, in order. Maven uses
// the first whose protocol is the repository's and whose nonProxyHosts do
// not name its host, and for an https repository otherwise the first such
// http proxy (checked with Maven 3.10). A proxy with an undefined ${...}, or
// a password that cannot be decrypted, is skipped with a note.
func (s *settings) mavenProxies() []proxyDef {
	var defs []proxyDef
	for _, p := range s.Proxies {
		if strings.EqualFold(strings.TrimSpace(p.Active), "false") {
			continue
		}
		if p.unresolved != "" {
			s.proxyNotes = append(s.proxyNotes, "settings.xml proxy "+p.ID+" ignored: "+p.unresolved+" is not defined")
			continue
		}
		if p.undecryptable != "" {
			s.proxyNotes = append(s.proxyNotes, "settings.xml proxy "+p.ID+" ignored: "+p.undecryptable)
			continue
		}
		protocol := strings.ToLower(strings.TrimSpace(p.Protocol))
		if protocol == "" {
			protocol = "http"
		}
		u, ok := proxyURL(p.Host, p.Port, "8080", p.Username, p.Password)
		if !ok {
			continue
		}
		d := proxyDef{scheme: protocol, proxy: u, source: "settings.xml proxy " + p.ID}
		d.nonProxyMatch, d.err, d.unreadNonProxy = s.mavenNonProxy(p)
		if d.unreadNonProxy != "" {
			s.proxyNotes = append(s.proxyNotes, d.unreadNonProxy+" uses regular expression syntax jvmup cannot read, so it sends no host direct for it")
		}
		defs = append(defs, d)
	}
	return defs
}

// mavenNonProxy matches the hosts p's nonProxyHosts sends direct. Maven's
// settings reader trims the whole value alone, so an entry with a space or a
// line break next to its | names no host (called with the classes of Maven
// 3.9.16 and 3.10.3) (#280). An entry Java cannot read as a regular
// expression stops Maven: err says so.
func (s *settings) mavenNonProxy(p mavenProxy) (match func(string) bool, err, unread string) {
	written := splitNonProxyHosts(strings.TrimSpace(p.NonProxyHosts))
	entries := make([]directEntry, len(written))
	for i, e := range written {
		entries[i] = directEntry{e, []string{e}}
	}
	match, bad, more := resolverNonProxy(entries)
	place := func(e string) string {
		return fmt.Sprintf("entry %d of the nonProxyHosts of settings.xml proxy %s", slices.Index(written, e)+1, p.ID)
	}
	if bad != "" {
		return nil, toolName(s.tool) + " cannot read " + place(bad) + " as a regular expression, so it stops", ""
	}
	if len(more) > 0 {
		unread = place(more[0])
	}
	return match, "", unread
}

// proxyHint says which proxy a request to u went through, or why none
// did, for connection errors and HTTP 407. It never holds a password.
func (s *settings) proxyHint(u *url.URL, repoID string) string {
	return s.proxyHintFor(u, model.Repository{ID: repoID})
}

// proxyHintFor is proxyHint for repository repo (routeFor).
func (s *settings) proxyHintFor(u *url.URL, repo model.Repository) string {
	if s.proxyEnv {
		if p, err := environmentProxy(&http.Request{URL: u}); err == nil && p != nil {
			return " (through proxy " + p.Host + " from HTTPS_PROXY / HTTP_PROXY)"
		}
		return ""
	}
	// A route that cannot be used fails with its own message.
	r, err := s.routeFor(u, repo)
	switch {
	case err != nil:
		return ""
	case r.http != nil:
		hint := " (through proxy " + r.http.proxy.Host + " from " + r.http.source
		if r.socks != nil {
			hint += ", reached through " + proxyName(r.socks)
		}
		if r.http.noAuth != "" {
			hint += "; " + r.http.noAuth
		}
		return hint + ")"
	case r.socks != nil:
		return " (through " + proxyName(r.socks) + ")"
	}
	if len(s.proxyNotes) > 0 {
		return " (no proxy: " + strings.Join(s.proxyNotes, "; ") + ")"
	}
	return ""
}

// withholdsProxyAuth reports whether the HTTP proxy of u's route has
// credentials that wait for it to ask; held says that the tool holds every
// proxy's credentials back (wire.proxyHeld).
func (s *settings) withholdsProxyAuth(u *url.URL, repoID string, held bool) bool {
	return s.withholdsProxyAuthFor(u, model.Repository{ID: repoID}, held)
}

// withholdsProxyAuthFor is withholdsProxyAuth for repository repo, whose
// client may answer the proxy its own way (routeFor).
func (s *settings) withholdsProxyAuthFor(u *url.URL, repo model.Repository, held bool) bool {
	if s.proxyEnv {
		return false
	}
	r, err := s.routeFor(u, repo)
	return err == nil && r.http != nil && (r.http.proxy.User != nil || r.http.answer != nil) && (held || r.http.challenge != preemptive)
}

// routeFor is route for repository repo: Ivy answers the HTTP proxy its own
// way. Over the JDK with ivyUser (IvyAuthenticator), once the proxy asks
// and then for every request through it, as HttpURLConnection keeps
// credentials (challengeJVM). Over Apache HttpClient with its entry for
// the proxy's host and the realm of the 407 (ivyProxyAnswer), for each
// request again: Ivy gives each request a context of its own (observed
// with Ivy 2.6.0 and HttpClient 4.5.14 through a logging proxy) (#111).
func (s *settings) routeFor(u *url.URL, repo model.Repository) (route, error) {
	r, err := s.routeVia(u, repo)
	if err != nil || r.http == nil || !ivyProxyTools[s.tool] || !repo.ReadByIvy() {
		return r, err
	}
	d := *r.http
	p := *d.proxy
	d.proxy = &p
	switch repo.Client {
	case model.ClientIvy:
		d.proxy.User, d.noAuth, d.challenge = d.ivyUser, d.ivyNoAuth, challengeJVM
	case model.ClientIvyHTTPClient:
		d.proxy.User, d.noAuth, d.challenge, d.disabledSchemes = nil, "", challengeEach, nil
		d.answer, d.noAuth = s.ivyProxyAnswer(repo, d.proxy)
	}
	r.http = &d
	return r, nil
}

// scriptRunner names the script runner whose JVM reads repo in a scripts
// build: model.ClientJBang, model.ClientKotlinScript, model.ClientIvy for
// Groovy Grape; "" when the model does not say.
func scriptRunner(repo model.Repository) string {
	switch {
	case repo.ReadByIvy():
		return model.ClientIvy
	case repo.Client == model.ClientJBang, repo.Client == model.ClientKotlinScript:
		return repo.Client
	}
	return ""
}

// ivyProxyAnswer is how Ivy over Apache HttpClient answers the HTTP proxy
// p for repository repo (IvyCredentialsProvider in Ivy 2.6.0): only when
// Ivy has an entry for the repository's host as written
// (hasCredentialsConfigured; ivyHost), with its entry for the proxy's host
// in lower case and the realm of the proxy's Basic challenge, as
// HttpClient reads it (httpClientChallenges); with nothing when it can
// answer a Digest challenge, as for a repository. The proxy's
// -Dhttp.proxyUser is not used (observed with Ivy 2.6.0 and HttpClient
// 4.5.14 through a logging proxy, plain and CONNECT) (#111). noAuth says
// why nothing can be sent, for HTTP 407.
func (s *settings) ivyProxyAnswer(repo model.Repository, p *url.URL) (answer func([]string) *url.Userinfo, noAuth string) {
	ru, err := url.Parse(strings.TrimSpace(repo.URL))
	if err != nil {
		return nil, ""
	}
	if _, _, realms := s.ivyFor(ivyHost(ru, false), ""); len(realms) == 0 {
		return nil, "Ivy over HttpClient authenticates, to the proxy too, only requests to a host it has <credentials> for, written as the repository's URL writes it"
	}
	host := strings.ToLower(p.Hostname())
	if _, _, realms := s.ivyFor(host, ""); len(realms) == 0 {
		return nil, "Ivy over HttpClient answers a proxy only with its <credentials> for the proxy's host, in lower case, and it has none for " + host
	}
	return func(challenges []string) *url.Userinfo {
		hc := httpClientChallenges(challenges)
		b, ok := hc["basic"]
		if !ok {
			return nil
		}
		if dg, ok := hc["digest"]; ok {
			_, entry, _ := s.ivyFor(host, ivyRealm(dg.realm()))
			if dg.empty || entry && httpClientDigest(dg) {
				return nil
			}
		}
		cred, ok, _ := s.ivyFor(host, ivyRealm(b.realm()))
		if !ok {
			return nil
		}
		return url.UserPassword(cred.Username, cred.Password)
	}, ""
}

// proxyName names a SOCKS proxy and where it was set.
func proxyName(d *proxyDef) string {
	kind := "SOCKS proxy "
	if d.proxy.Scheme == "socks4" {
		kind = "SOCKS4 proxy "
	}
	return kind + d.proxy.Host + " from " + d.source
}
