package metadata

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// proxyDef is a proxy the build tool would use for repositories of one
// scheme, or (scheme "socket") the SOCKS proxy the JVM's sockets use.
type proxyDef struct {
	scheme string   // the repository scheme it serves: "http", "https" or "socket"
	proxy  *url.URL // http://[user:password@]host:port, socks4://host:port or socks5://host:port
	// nonProxy are host patterns that go direct, as http.nonProxyHosts.
	nonProxy []string
	// jdk is true for the JVM's properties, whose patterns the JDK matches
	// in its own way (jdkNonProxyHost); false for Maven's.
	jdk bool
	// err, when set, is why the JVM cannot use the proxy (a port out of
	// range): its proxy selector throws, so every request it would carry
	// fails, and jvmup's fail too.
	err    string
	source string // where it was configured, for messages
}

// socks reports whether d is a SOCKS proxy.
func (d *proxyDef) socks() bool { return strings.HasPrefix(d.proxy.Scheme, "socks") }

// bypasses reports whether host goes direct rather than through d.
func (d *proxyDef) bypasses(host string) bool {
	if d.jdk {
		return jdkNonProxyHost(d.nonProxy, host)
	}
	return nonProxyHost(d.nonProxy, host)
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

// nonProxyHost reports whether host matches one of the patterns of Maven's
// nonProxyHosts: the whole host name, case ignored, where * stands for any
// text (*.example.com, 10.*).
func nonProxyHost(patterns []string, host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	for _, p := range patterns {
		p = strings.ToLower(strings.Trim(strings.TrimSpace(p), "[]"))
		if p != "" && glob(p, host) {
			return true
		}
	}
	return false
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

// glob matches s against pattern, where * matches any text.
func glob(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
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

// addJVMProperties adds the -Dname=value (and sbt's -J-Dname=value) options
// of args to props; a later one overrides an earlier one, as in java.
func addJVMProperties(props map[string]jvmProperty, args []string, source string) {
	for _, a := range args {
		a = strings.TrimPrefix(a, "-J")
		kv, ok := strings.CutPrefix(a, "-D")
		if !ok {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		if k != "" {
			props[k] = jvmProperty{v, source}
		}
	}
}

// jvmProxyProperties returns the JVM system properties the build tool's JVM
// starts with, as far as they set proxies: JAVA_TOOL_OPTIONS for every tool,
// and the options files and variables of sbt (with its global sbtopts),
// Mill, scala-cli and Gradle (with org.gradle.jvmargs and systemProp.*
// properties).
// Maven is not here: it uses settings.xml proxies. When jvmup runs Gradle
// or sbt, the properties of its JVM replace these (buildProxyProperties).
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
		data, err := os.ReadFile(file)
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
	env("JAVA_TOOL_OPTIONS")
	switch tool {
	case "sbt":
		// sbt.bat uses conf/sbtconfig.txt only without SBT_OPTS and .sbtopts.
		_, err := os.Stat(filepath.Join(projectDir, ".sbtopts"))
		if runtime.GOOS != "windows" || getenv("SBT_OPTS") == "" && (projectDir == "" || err != nil) {
			for _, f := range globalSbtopts(home, getenv, runtime.GOOS) {
				path(f, f)
			}
		}
		file(".jvmopts")
		file(".sbtopts")
		env("JAVA_OPTS")
		env("SBT_OPTS")
	case "mill":
		file(".mill-jvm-opts")
		env("JAVA_OPTS")
	case "scala-cli":
		// The options scala-cli applies to its own JVM, as for mirrors
		// (coursierEnv).
		file(".scala-jvmopts")
		env("JDK_JAVA_OPTIONS")
		env("JAVA_OPTS")
	case "gradle":
		env("JAVA_OPTS")
		env("GRADLE_OPTS")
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
			data, err := os.ReadFile(filepath.Join(f.dir, "gradle.properties"))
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

// sbtComment is a comment after an option in an sbt options file.
var sbtComment = regexp.MustCompile(`[ \t]+#.*`)

// etcSbtopts are the machine-wide sbtopts files of the sbt launcher script:
// /etc/sbt/sbtopts, which Homebrew's sbt moves to its prefix.
var etcSbtopts = []string{"/etc/sbt/sbtopts", "/opt/homebrew/etc/sbtopts", "/usr/local/etc/sbtopts", "/home/linuxbrew/.linuxbrew/etc/sbtopts"}

// lookPath finds a command on PATH; tests replace it.
var lookPath = exec.LookPath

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
// http(s).proxyPassword to an http(s).proxyHost proxy; Mill and scala-cli
// send what coursier's proxy Authenticator gives (coursierProxyAuth). The
// JVM itself, sbt and the other tools send none, to any proxy, and no tool
// sends java.net.socks.username: the JDK offers a SOCKS5 proxy the user
// name with no password.
func jvmProxies(props map[string]jvmProperty, tool string) []proxyDef {
	var defs []proxyDef
	value := func(name string) string { return strings.TrimSpace(props[name].value) }
	version := "socks5"
	if v, ok := jvmInteger(props["socksProxyVersion"].value); ok && v == 4 {
		version = "socks4"
	}
	build := func(scheme, from string, ports []string, defaultPort int64) proxyDef {
		port, err := jvmProxyPort(props, ports, defaultPort)
		u := &url.URL{Scheme: scheme, Host: net.JoinHostPort(strings.Trim(value(from), "[]"), strconv.FormatInt(port, 10))}
		return proxyDef{proxy: u, jdk: true, err: err, source: "-D" + from + " (" + props[from].source + ")"}
	}
	for _, scheme := range []string{"https", "http"} {
		defaultPort := map[string]int64{"https": 443, "http": 80}[scheme]
		var d proxyDef
		switch {
		case value(scheme+".proxyHost") != "":
			from := scheme + ".proxyHost"
			d = build("http", from, []string{scheme + ".proxyPort", "proxyPort"}, defaultPort)
			if user := props[scheme+".proxyUser"].value; tool == "gradle" && user != "" {
				d.proxy.User = url.UserPassword(user, props[scheme+".proxyPassword"].value)
			}
			if coursierProxyTools[tool] {
				d.proxy.User = coursierProxyAuth(props, props[from].value, d.proxy.Port())
			}
		case value("proxyHost") != "":
			d = build("http", "proxyHost", []string{"proxyPort", scheme + ".proxyPort"}, defaultPort)
			if coursierProxyTools[tool] {
				d.proxy.User = coursierProxyAuth(props, props["proxyHost"].value, d.proxy.Port())
			}
		case value("socksProxyHost") != "" && tool != "gradle":
			d = build(version, "socksProxyHost", []string{"socksProxyPort"}, 1080)
		default:
			continue
		}
		d.scheme, d.nonProxy = scheme, jdkNonProxyHosts(props, "http.nonProxyHosts")
		defs = append(defs, d)
	}
	if value("socksProxyHost") != "" {
		d := build(version, "socksProxyHost", []string{"socksProxyPort"}, 1080)
		d.scheme, d.nonProxy = "socket", jdkNonProxyHosts(props, "socksNonProxyHosts")
		defs = append(defs, d)
	}
	return defs
}

// jvmProxyPort is the proxy port the JDK picks: the first of names that is
// a non-zero integer, else defaultPort. err is set for a port out of range.
func jvmProxyPort(props map[string]jvmProperty, names []string, defaultPort int64) (port int64, err string) {
	for _, name := range names {
		p := props[name]
		if n, ok := jvmInteger(p.value); ok && n != 0 {
			if n < 0 || n > 65535 {
				return n, fmt.Sprintf("-D%s=%s (%s) is out of range, so the JVM fails every request through that proxy", name, p.value, p.source)
			}
			return n, ""
		}
	}
	return defaultPort, ""
}

// buildProxyProperties are the proxy properties the exporter read inside
// the build tool's JVM, with that JVM as their source.
func buildProxyProperties(tool string, values model.JVMProperties) map[string]jvmProperty {
	source := tool + "'s JVM"
	if tool == "gradle" {
		source = "Gradle's JVM"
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

// route picks the proxies for u as the build tool's JVM would. Without an
// HTTP proxy, or under Gradle (whose HTTP client opens plain sockets) also
// with one, the connection goes through the socket's SOCKS proxy unless
// socksNonProxyHosts names its host. coursier's URLConnection connects to
// an HTTP proxy without SOCKS (checked with sbt 1.13 and a plain JVM).
func (s *settings) route(u *url.URL) (route, error) {
	var r route
	d := proxyFor(s.proxies, u, s.httpForHTTPS)
	if d != nil && d.err != "" {
		return r, errors.New(d.err)
	}
	host := u.Hostname()
	switch {
	case d != nil && d.socks():
		return route{socks: d}, nil
	case d != nil:
		r.http = d
		if !s.socksForProxy {
			return r, nil
		}
		host = d.proxy.Hostname()
	}
	for i := range s.proxies {
		sd := &s.proxies[i]
		if sd.scheme != "socket" || !sd.jdk || sd.bypasses(host) {
			continue
		}
		if sd.err != "" {
			return r, errors.New(sd.err)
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
		return http.ProxyFromEnvironment(req)
	}
	r, ok := req.Context().Value(routeKey{}).(route)
	if !ok {
		var err error
		if r, err = s.route(req.URL); err != nil {
			return nil, err
		}
	}
	if r.http != nil {
		return r.http.proxy, nil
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
		defs = append(defs, proxyDef{scheme: protocol, proxy: u, nonProxy: splitNonProxyHosts(p.NonProxyHosts), source: "settings.xml proxy " + p.ID})
	}
	return defs
}

// proxyHint says which proxy a request to u went through, or why none
// did, for connection errors and HTTP 407. It never holds a password.
func (s *settings) proxyHint(u *url.URL) string {
	if s.proxyEnv {
		if p, err := http.ProxyFromEnvironment(&http.Request{URL: u}); err == nil && p != nil {
			return " (through proxy " + p.Host + " from HTTPS_PROXY / HTTP_PROXY)"
		}
		return ""
	}
	// A route that cannot be used fails with its own message.
	r, err := s.route(u)
	switch {
	case err != nil:
		return ""
	case r.http != nil && r.socks != nil:
		return " (through proxy " + r.http.proxy.Host + " from " + r.http.source + ", reached through " + proxyName(r.socks) + ")"
	case r.http != nil:
		return " (through proxy " + r.http.proxy.Host + " from " + r.http.source + ")"
	case r.socks != nil:
		return " (through " + proxyName(r.socks) + ")"
	}
	if len(s.proxyNotes) > 0 {
		return " (no proxy: " + strings.Join(s.proxyNotes, "; ") + ")"
	}
	return ""
}

// proxyName names a SOCKS proxy and where it was set.
func proxyName(d *proxyDef) string {
	kind := "SOCKS proxy "
	if d.proxy.Scheme == "socks4" {
		kind = "SOCKS4 proxy "
	}
	return kind + d.proxy.Host + " from " + d.source
}
