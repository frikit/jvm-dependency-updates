package metadata

import (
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

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// proxyDef is a proxy the build tool would use for repositories of one
// scheme.
type proxyDef struct {
	scheme   string   // the repository scheme it serves: "http" or "https"
	proxy    *url.URL // http://[user:password@]host:port
	nonProxy []string // host patterns that go direct, as http.nonProxyHosts
	// alsoNonProxy, when set, must name the host too for it to go direct:
	// the JDK's socket opens a SOCKS connection by socksNonProxyHosts even
	// where the URL's proxy selection said direct.
	alsoNonProxy []string
	source       string // where it was configured, for messages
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
	host := strings.ToLower(u.Hostname())
	schemes := []string{scheme}
	if httpForHTTPS && scheme == "https" {
		schemes = append(schemes, "http")
	}
	for _, s := range schemes {
		for i := range defs {
			d := &defs[i]
			direct := nonProxyHost(d.nonProxy, host) && (d.alsoNonProxy == nil || nonProxyHost(d.alsoNonProxy, host))
			if d.scheme == s && !direct {
				return d
			}
		}
	}
	return nil
}

// nonProxyHost reports whether host matches one of the patterns of
// http.nonProxyHosts or Maven's nonProxyHosts: the whole host name, case
// ignored, where * stands for any text (*.example.com, 10.*).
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
	return schemeProxyURL("http", host, port, defaultPort, user, password)
}

// schemeProxyURL builds scheme://user:password@host:port, for "http" and
// "socks5" proxies.
func schemeProxyURL(scheme, host, port, defaultPort, user, password string) (*url.URL, bool) {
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
	u := &url.URL{Scheme: scheme, Host: net.JoinHostPort(strings.Trim(host, "[]"), port)}
	if user != "" {
		u.User = url.UserPassword(user, password)
	}
	return u, true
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
// Mill and Gradle (with org.gradle.jvmargs and systemProp.* properties).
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
			values := parseProperties(string(data))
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
// ProxySelector, which Gradle and coursier use, picks them: for an https
// repository https.proxyHost, else the legacy proxyHost, else
// socksProxyHost; for an http one the same with http.proxyHost. The port is
// the matching proxyPort (for an HTTP proxy, the other prefix's when it is
// missing), else 443, 80 or 1080. Hosts in http.nonProxyHosts go direct.
// A SOCKS proxy is skipped, under Gradle (whose HTTP client leaves SOCKS to
// the socket), for hosts in socksNonProxyHosts, and elsewhere (a
// URLConnection, as in coursier) only for hosts in both lists; checked with
// Gradle 9.9 and sbt 1.9 through a logging proxy. With auth (Gradle),
// http(s).proxyUser and http(s).proxyPassword are sent to an
// http(s).proxyHost proxy too; the JVM itself does not read them, and
// coursier in sbt does not either.
func jvmProxies(props map[string]jvmProperty, tool string) []proxyDef {
	var defs []proxyDef
	value := func(name string) string { return strings.TrimSpace(props[name].value) }
	for _, scheme := range []string{"https", "http"} {
		def := map[string]string{"https": "443", "http": "80"}[scheme]
		var u *url.URL
		var ok bool
		var from string
		nonProxy := jdkNonProxyHosts(props, "http.nonProxyHosts")
		switch {
		case value(scheme+".proxyHost") != "":
			from = scheme + ".proxyHost"
			port := value(scheme + ".proxyPort")
			if port == "" {
				port = value("proxyPort")
			}
			user, password := "", ""
			if tool == "gradle" {
				user, password = props[scheme+".proxyUser"].value, props[scheme+".proxyPassword"].value
			}
			u, ok = proxyURL(value(from), port, def, user, password)
		case value("proxyHost") != "":
			from = "proxyHost"
			port := value("proxyPort")
			if port == "" {
				port = value(scheme + ".proxyPort")
			}
			u, ok = proxyURL(value(from), port, def, "", "")
		case value("socksProxyHost") != "":
			from = "socksProxyHost"
			u, ok = schemeProxyURL("socks5", value(from), value("socksProxyPort"), "1080", "", "")
		}
		if !ok {
			continue
		}
		d := proxyDef{scheme: scheme, proxy: u, nonProxy: nonProxy, source: "-D" + from + " (" + props[from].source + ")"}
		if from == "socksProxyHost" {
			socks := jdkNonProxyHosts(props, "socksNonProxyHosts")
			if tool == "gradle" {
				d.nonProxy = socks
			} else {
				d.alsoNonProxy = socks
				if d.alsoNonProxy == nil {
					d.alsoNonProxy = []string{}
				}
			}
		}
		defs = append(defs, d)
	}
	return defs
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

// proxy is the http.Transport Proxy function: the environment's proxy when
// HTTPS_PROXY or HTTP_PROXY is set, else the build tool's, if any.
func (s *settings) proxy(req *http.Request) (*url.URL, error) {
	if s.proxyEnv {
		return http.ProxyFromEnvironment(req)
	}
	if d := proxyFor(s.proxies, req.URL, s.httpForHTTPS); d != nil {
		return d.proxy, nil
	}
	return nil, nil
}

// mavenProxies are the active settings.xml proxies, in order. Maven uses
// the first whose protocol is the repository's and whose nonProxyHosts do
// not name its host, and for an https repository otherwise the first such
// http proxy (checked with Maven 3.10). A proxy with an undefined ${...}, or
// a password encrypted with settings-security.xml, is skipped with a note.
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
		if encryptedPassword.MatchString(p.Password) {
			s.proxyNotes = append(s.proxyNotes, "settings.xml proxy "+p.ID+" ignored: its password is encrypted with settings-security.xml, which jvmup cannot decrypt")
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
	if d := proxyFor(s.proxies, u, s.httpForHTTPS); d != nil {
		return " (through proxy " + d.proxy.Host + " from " + d.source + ")"
	}
	if len(s.proxyNotes) > 0 {
		return " (no proxy: " + strings.Join(s.proxyNotes, "; ") + ")"
	}
	return ""
}
