package metadata

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// coursierProxyTools call coursier's proxy setup (coursier.Resolve.proxySetup,
// which runs coursier.proxy.SetupProxy) when they start: Mill since 1.1.0,
// in its launcher and its daemon (Mill 1.0.6 does not; 1.3.1, 1.4.0 and
// 1.4.1 do, checked in their jars), scala-cli (1.19.0), and the coursier
// command-line launcher (since 2.1.0-RC1, in its main) that Pants runs (the
// native cs 2.1.6 or 2.1.24) and rules_jvm_external 5.0 to 7.x run (its
// default resolver: the coursier.jar of 2.1.8 or 2.1.24 in 6.x and 7.x,
// checked in their sources and the 2.1.24 jar; 5.x pins 2.1.0-RC6 or 2.1.2). sbt carries the class in lm-coursier but
// never calls it (sbt 1.9.9 to 1.13.2 and 2.1.2, checked in their jars and
// with a logging proxy), and bleep uses coursier as a library without it
// (1.0.0-M16, coursier 2.1.26: no call in its sources).
var coursierProxyTools = map[string]bool{"mill": true, "scala-cli": true, "pants": true, "bazel": true}

// runsCoursierProxySetup reports whether the tool at this version runs
// coursier's proxy setup; an unknown Mill version is taken as a current one.
func runsCoursierProxySetup(tool, toolVersion string) bool {
	if tool == "mill" && toolVersion != "" {
		return version.Compare(toolVersion, "1.1.0") >= 0
	}
	return coursierProxyTools[tool]
}

// coursierProxySetup does to props, the JVM properties the tool starts
// with, what coursier's proxy setup does to its system properties (checked
// with Mill 1.4.1 and scala-cli 1.19.0 through a logging proxy):
//
//   - It reads one settings.xml, in the first of $CS_MAVEN_HOME,
//     $MAVEN_HOME, -Dcs.maven.home and -Dmaven.home that is set, else
//     ~/.m2; with none there it reads nothing. It neither merges nor
//     interpolates ${...}, nor decrypts passwords.
//   - Each active proxy with a host, in order, sets http.proxyHost and
//     https.proxyHost, their ports, users and passwords, http.nonProxyHosts
//     and http(s).proxyProtocol (its protocol, default https) to what it
//     declares, over -D options; a later proxy wins, and keeps what an
//     earlier one set and it does not.
//   - When no proxy has a user (setupAuthenticator would not install an
//     Authenticator), the proxy of scala-cli's configuration
//     (httpProxy.address, .user, .password) is applied the same way, with an
//     empty http.nonProxyHosts.
//   - With proxy credentials it removes Basic from
//     jdk.http.auth.tunneling.disabledSchemes, unless that is set, so the
//     JDK sends them on CONNECT tunnels too (coursier 2.1.27, which Mill
//     1.4.1 uses: setupTunnelingProp; checked with Mill 1.4.1).
//
// err is set when the setup throws, which stops Mill and scala-cli when
// they start (checked with both): a settings.xml that is not XML, a
// scala-cli configuration that is not JSON or has an unusable httpProxy.
// It names the file, never a value. notes say why a setting jvmup cannot
// use was skipped.
func coursierProxySetup(props map[string]jvmProperty, home, projectDir string, lookupEnv func(string) (string, bool), cliConfig string) (notes []string, err error) {
	dir, ok := "", false
	for _, k := range []string{"CS_MAVEN_HOME", "MAVEN_HOME"} {
		if dir, ok = lookupEnv(k); ok {
			break
		}
	}
	for _, k := range []string{"cs.maven.home", "maven.home"} {
		if !ok {
			var p jvmProperty
			p, ok = props[k]
			dir = p.value
		}
	}
	if !ok {
		dir = filepath.Join(home, ".m2")
	}
	if !filepath.IsAbs(dir) && projectDir != "" {
		dir = filepath.Join(projectDir, dir)
	}
	file := filepath.Join(dir, "settings.xml")
	if info, statErr := os.Stat(file); statErr == nil && info.Mode().IsRegular() {
		// The parser's message is not shown: it could quote a password.
		proxies, err := readSetupProxyFile(file)
		switch {
		case errors.Is(err, errEncoding):
			// Java reads it; jvmup cannot.
			proxies = nil
			notes = append(notes, file+" is in an encoding jvmup does not read, so its proxies are not used")
		case err != nil:
			return nil, fmt.Errorf("%s, which coursier's proxy setup reads, is not valid XML or cannot be read", file)
		}
		for _, m := range proxies {
			if active, ok := m["active"]; ok && !strings.EqualFold(active, "true") {
				continue
			}
			if _, ok := m["host"]; !ok {
				continue
			}
			source := "coursier, from " + file
			if id := m["id"]; id != "" {
				source = "coursier, from proxy " + id + " in " + file
			}
			setCoursierProxy(props, m, source)
		}
	}
	if !coursierAuthenticator(props) && cliConfig != "" {
		m, skip, err := readScalaCliProxy(cliConfig, projectDir, lookupEnv)
		switch {
		case err != nil:
			return nil, fmt.Errorf("scala-cli configuration %s, which coursier's proxy setup reads: %w", cliConfig, err)
		case skip != "":
			notes = append(notes, "scala-cli configuration "+cliConfig+": "+skip)
		case m != nil:
			setCoursierProxy(props, m, "coursier, from httpProxy.address in "+cliConfig)
		}
	}
	if coursierAuthenticator(props) {
		allowBasicTunnelling(props, "coursier's proxy setup")
	}
	return notes, nil
}

// allowBasicTunnelling is SetupProxy.setupTunnelingProp: unless
// jdk.http.auth.tunneling.disabledSchemes is set, it becomes the JDK's
// default (Basic) without Basic.
func allowBasicTunnelling(props map[string]jvmProperty, source string) {
	const name = "jdk.http.auth.tunneling.disabledSchemes"
	if p, ok := props[name]; !ok || isNetProperty(p) {
		props[name] = jvmProperty{"", source}
	}
}

// setCoursierProxy is SetupProxy.setProxyProperties: m holds the proxy's
// protocol, host, port, username, password and nonProxyHosts, each only if
// given.
func setCoursierProxy(props map[string]jvmProperty, m map[string]string, source string) {
	set := func(key, value string) {
		props["http."+key] = jvmProperty{value, source}
		props["https."+key] = jvmProperty{value, source}
	}
	protocol, ok := m["protocol"]
	if !ok {
		protocol = "https"
	}
	if _, ok := m["username"]; ok {
		allowBasicTunnelling(props, source)
	}
	set("proxyProtocol", protocol)
	set("proxyHost", m["host"])
	for key, prop := range map[string]string{"port": "proxyPort", "username": "proxyUser", "password": "proxyPassword"} {
		if v, ok := m[key]; ok {
			set(prop, v)
		}
	}
	if v, ok := m["nonProxyHosts"]; ok {
		props["http.nonProxyHosts"] = jvmProperty{v, source}
	}
}

// errEncoding is a settings.xml encoding Java reads and jvmup does not.
var errEncoding = errors.New("unsupported encoding")

// readSetupProxyFile reads the proxies of a settings.xml as SetupProxy's SAX
// handler does: the text of each child of settings/proxies/proxy, by its
// name as written (with any prefix), untrimmed, with entities and CDATA
// decoded.
func readSetupProxyFile(file string) ([]map[string]string, error) {
	data, err := readfile.Read(file)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, []byte("\xfe\xff")) || bytes.HasPrefix(data, []byte("\xff\xfe")) {
		return nil, errEncoding // UTF-16
	}
	// Java's parser skips a UTF-8 byte order mark.
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	d.Strict = true
	// Java's parser also reads settings files in ISO-8859-1.
	d.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		switch strings.ToLower(label) {
		case "utf-8", "utf8", "us-ascii", "ascii":
			return r, nil
		case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "l1":
			data, err := io.ReadAll(r)
			var b strings.Builder
			for _, c := range data {
				b.WriteRune(rune(c))
			}
			return strings.NewReader(b.String()), err
		}
		return nil, errEncoding
	}
	settingsD, proxiesD, proxyD := -1, -1, -1
	var key, value string
	var proxies []map[string]string
	cur := map[string]string{}
	qname := func(n xml.Name) string {
		if n.Space != "" {
			return n.Space + ":" + n.Local
		}
		return n.Local
	}
	// RawToken does not check that elements nest, as Java's parser does.
	var open []string
	root := false
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if !root || len(open) > 0 {
				return proxies, errors.New("unexpected end of the file")
			}
			return proxies, nil
		}
		if err != nil {
			return proxies, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			q := qname(t.Name)
			if root && len(open) == 0 {
				return proxies, errors.New("more than one root element")
			}
			open, root = append(open, q), true
			switch {
			case settingsD < 0:
				if q == "settings" {
					settingsD = 0
				}
			case settingsD == 0 && proxiesD < 0:
				if q == "proxies" {
					proxiesD = 0
				}
				settingsD++
			case proxiesD == 0 && proxyD < 0:
				if q == "proxy" {
					proxyD = 0
				}
				proxiesD++
				settingsD++
			default:
				if proxyD == 0 {
					key, value = q, ""
				}
				if proxyD >= 0 {
					proxyD++
				}
				if proxiesD >= 0 {
					proxiesD++
				}
				settingsD++
			}
		case xml.CharData:
			if len(open) == 0 && strings.TrimLeft(string(t), " \t\r\n") != "" {
				return proxies, errors.New("text outside the root element")
			}
			if proxyD == 1 {
				value += string(t)
			}
		case xml.EndElement:
			q := qname(t.Name)
			if len(open) == 0 || open[len(open)-1] != q {
				return proxies, errors.New("mismatched end tag")
			}
			open = open[:len(open)-1]
			if proxyD == 1 {
				cur[key] = value
				key, value = "", ""
			}
			if proxiesD == 1 {
				proxies = append(proxies, cur)
				cur = map[string]string{}
			}
			if proxyD == 0 && q == "proxy" {
				proxyD = -1
			} else if proxyD > 0 {
				proxyD--
			}
			if proxiesD == 0 && q == "proxies" {
				proxiesD = -1
			} else if proxiesD > 0 {
				proxiesD--
			}
			if settingsD == 0 && q == "settings" {
				settingsD = -1
			} else if settingsD > 0 {
				settingsD--
			}
		}
	}
}

// coursierAuthenticator reports whether SetupProxy.setupAuthenticator
// installs its Authenticator: when http.proxyHost and http.proxyUser, or
// https.proxyHost and https.proxyUser, are set.
func coursierAuthenticator(props map[string]jvmProperty) bool {
	has := func(k string) bool { _, ok := props[k]; return ok }
	return has("http.proxyHost") && has("http.proxyUser") || has("https.proxyHost") && has("https.proxyUser")
}

// coursierProxyAuth is what coursier's Authenticator answers when an HTTP
// proxy host:port asks for credentials. The JDK asks it for the protocol
// "http", so it gives http.proxyUser and http.proxyPassword when
// http.proxyProtocol (default http) is "http" and the proxy is
// http.proxyHost at http.proxyPort (default 80), else the https ones on the
// same terms (https.proxyProtocol defaults to https, so they need a
// settings.xml proxy with protocol http). Checked with Mill 1.4.1: a
// settings.xml proxy without protocol gets no credentials.
func coursierProxyAuth(props map[string]jvmProperty, host, port string) *url.Userinfo {
	if !coursierAuthenticator(props) {
		return nil
	}
	for _, scheme := range []string{"http", "https"} {
		protocol, defaultPort := scheme, map[string]string{"http": "80", "https": "443"}[scheme]
		if p, ok := props[scheme+".proxyProtocol"]; ok {
			protocol = p.value
		}
		proxyPort := defaultPort
		if p, ok := props[scheme+".proxyPort"]; ok {
			proxyPort = p.value
		}
		user, ok := props[scheme+".proxyUser"]
		h, hok := props[scheme+".proxyHost"]
		if protocol == "http" && ok && hok && h.value == host && proxyPort == port {
			return url.UserPassword(user.value, props[scheme+".proxyPassword"].value)
		}
	}
	return nil
}

// coursierProxyNoAuth says why coursier's Authenticator answers the HTTP
// proxy host:port with nothing although a -D<scheme>.proxyUser names it:
// its <scheme>.proxyProtocol is not http, the protocol the JDK asks for
// (https.proxyProtocol defaults to https). "" when there is no such user.
// Checked with Mill 1.4.1 through a logging proxy: with only
// https.proxyHost, https.proxyPort, https.proxyUser and https.proxyPassword
// it answers a CONNECT's 407 with nothing, with https.proxyProtocol=http
// with the credentials (#142).
func coursierProxyNoAuth(props map[string]jvmProperty, host, port string) string {
	if !coursierAuthenticator(props) {
		return ""
	}
	for _, scheme := range []string{"http", "https"} {
		user, ok := props[scheme+".proxyUser"]
		h, hok := props[scheme+".proxyHost"]
		proxyPort := map[string]string{"http": "80", "https": "443"}[scheme]
		if p, ok := props[scheme+".proxyPort"]; ok {
			proxyPort = p.value
		}
		if !ok || !hok || h.value != host || proxyPort != port {
			continue
		}
		protocol, set := props[scheme+".proxyProtocol"]
		if set && protocol.value == "http" {
			continue
		}
		is := "is something else"
		if !set {
			is = "defaults to " + scheme
		}
		return "coursier's proxy Authenticator answers with -D" + scheme + ".proxyUser (" + user.source + ") only when -D" + scheme + ".proxyProtocol is http, the protocol the JDK asks it for, and it " + is
	}
	return ""
}

// readScalaCliProxy reads httpProxy.address, .user and .password from
// scala-cli's configuration, as coursier's proxySetup takes them: the
// protocol, host and port of the address (port 443 for https, else 80 by
// default), and the user and password as scala-cli secrets (value:, env:
// or file:). m is nil when there is no address. err is set where coursier
// throws (a file that is not JSON, a secret without a known prefix, and
// with an address, an address without a scheme and host or a secret that
// cannot be read); skip says why jvmup does not use a proxy coursier would
// (it does not run command: secrets).
func readScalaCliProxy(file, projectDir string, lookupEnv func(string) (string, bool)) (m map[string]string, skip string, err error) {
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", errors.New("it cannot be read")
	}
	var doc struct {
		HTTPProxy struct {
			Address  *string `json:"address"`
			User     *string `json:"user"`
			Password *string `json:"password"`
		} `json:"httpProxy"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil, "", errors.New("it is not valid JSON")
	}
	p := doc.HTTPProxy
	secrets := map[string]*string{"username": p.User, "password": p.Password}
	for _, key := range []string{"username", "password"} {
		if v := secrets[key]; v != nil && !scalaCliSecretPrefix(*v) {
			return nil, "", errors.New("httpProxy." + strings.TrimSuffix(key, "name") + " is not a scala-cli secret (value:, env:, file: or command:)")
		}
	}
	if p.Address == nil || *p.Address == "" {
		return nil, "", nil
	}
	// java.net.URI: without a host, or without a scheme and a port,
	// SetupProxy throws; without a scheme the protocol is https.
	u, err := url.Parse(*p.Address)
	if err != nil || u.Hostname() == "" || u.Scheme == "" && u.Port() == "" {
		return nil, "", errors.New("httpProxy.address is not a URL with a host, and a scheme or a port")
	}
	port, written := u.Port(), -1
	if n, err := strconv.Atoi(port); err == nil {
		written = n
	}
	if proxyURLCut(*p.Address, u.Hostname(), written) {
		return nil, "", errors.New("httpProxy.address has a /, ? or # in its user or password, which ends its host early; write them as %2F, %3F and %23, or give httpProxy.user and httpProxy.password")
	}
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	m = map[string]string{"host": u.Hostname(), "port": port, "nonProxyHosts": ""}
	if u.Scheme != "" {
		m["protocol"] = u.Scheme
	}
	for _, key := range []string{"username", "password"} {
		v := secrets[key]
		if v == nil {
			continue
		}
		name := "httpProxy." + strings.TrimSuffix(key, "name")
		if strings.HasPrefix(*v, "command:") {
			return nil, name + " comes from a command, which jvmup does not run, so its proxy is not used", nil
		}
		secret, err := scalaCliSecret(*v, projectDir, lookupEnv)
		if err != nil {
			return nil, "", errors.New(name + " " + err.Error())
		}
		m[key] = secret
	}
	return m, "", nil
}

// scalaCliSecretPrefix reports whether v is a scala-cli secret
// (PasswordOption.parse).
func scalaCliSecretPrefix(v string) bool {
	for _, p := range []string{"value:", "env:", "file:", "command:"} {
		if strings.HasPrefix(v, p) {
			return true
		}
	}
	return false
}

// scalaCliSecret reads a scala-cli secret (PasswordOption).
func scalaCliSecret(v, projectDir string, lookupEnv func(string) (string, bool)) (string, error) {
	switch {
	case strings.HasPrefix(v, "value:"):
		return v[len("value:"):], nil
	case strings.HasPrefix(v, "env:"):
		if s, ok := lookupEnv(v[len("env:"):]); ok {
			return s, nil
		}
		return "", errors.New("names an environment variable that is not set")
	case strings.HasPrefix(v, "file:"):
		f := v[len("file:"):]
		if !filepath.IsAbs(f) && projectDir != "" {
			f = filepath.Join(projectDir, f)
		}
		data, err := readfile.Read(f)
		if err != nil {
			return "", errors.New("names a file that cannot be read")
		}
		return string(data), nil
	case strings.HasPrefix(v, "command:"):
		return "", errors.New("comes from a command, which jvmup does not run")
	}
	return "", errors.New("is not a scala-cli secret (value:, env:, file: or command:)")
}
