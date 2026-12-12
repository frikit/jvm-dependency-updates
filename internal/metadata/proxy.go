package metadata

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// proxyDef is a proxy the build tool would use for repositories of one
// scheme.
type proxyDef struct {
	scheme   string   // the repository scheme it serves: "http" or "https"
	proxy    *url.URL // http://[user:password@]host:port
	nonProxy []string // host patterns that go direct, as http.nonProxyHosts
	source   string   // where it was configured, for messages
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
			if d := &defs[i]; d.scheme == s && !nonProxyHost(d.nonProxy, host) {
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
// and the options files and variables of sbt, Mill and Gradle, with Gradle's
// systemProp.* properties. Maven is not here: it uses settings.xml proxies.
func jvmProxyProperties(tool, projectDir, home string, getenv func(string) string) map[string]jvmProperty {
	props := map[string]jvmProperty{}
	env := func(name string) {
		if v := getenv(name); v != "" {
			addJVMProperties(props, jvmArgs(v), name)
		}
	}
	file := func(name string) {
		if projectDir == "" {
			return
		}
		data, err := os.ReadFile(filepath.Join(projectDir, name))
		if err != nil {
			return
		}
		var args []string
		for _, line := range strings.Split(string(data), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				args = append(args, jvmArgs(line)...)
			}
		}
		addJVMProperties(props, args, name)
	}
	env("JAVA_TOOL_OPTIONS")
	switch tool {
	case "sbt":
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
		// The Gradle user home's gradle.properties wins over the project's.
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
			for k, v := range parseProperties(string(data)) {
				if name, ok := strings.CutPrefix(k, "systemProp."); ok && name != "" {
					props[name] = jvmProperty{v, f.source}
				}
			}
		}
	}
	return props
}

// jvmProxies turns JVM proxy properties into proxies: https.proxyHost for
// HTTPS repositories, http.proxyHost for HTTP ones, both skipping
// http.nonProxyHosts. With auth (Gradle), http(s).proxyUser and
// http(s).proxyPassword are sent too; the JVM itself does not read them, and
// coursier in sbt does not either.
func jvmProxies(props map[string]jvmProperty, auth bool) []proxyDef {
	var defs []proxyDef
	nonProxy := splitNonProxyHosts(props["http.nonProxyHosts"].value)
	if _, ok := props["http.nonProxyHosts"]; !ok {
		// The JDK's default.
		nonProxy = splitNonProxyHosts("localhost|127.*|[::1]|0.0.0.0|[::0]")
	}
	for _, scheme := range []string{"https", "http"} {
		host, ok := props[scheme+".proxyHost"]
		if !ok || host.value == "" {
			continue
		}
		def := map[string]string{"https": "443", "http": "80"}[scheme]
		user, password := "", ""
		if auth {
			user, password = props[scheme+".proxyUser"].value, props[scheme+".proxyPassword"].value
		}
		u, ok := proxyURL(host.value, props[scheme+".proxyPort"].value, def, user, password)
		if !ok {
			continue
		}
		defs = append(defs, proxyDef{scheme: scheme, proxy: u, nonProxy: nonProxy, source: "-D" + scheme + ".proxyHost (" + host.source + ")"})
	}
	return defs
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
