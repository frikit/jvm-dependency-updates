package metadata

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// coursierProxyTools call coursier's proxy setup (coursier.Resolve.proxySetup,
// which runs coursier.proxy.SetupProxy) when they start: Mill since 1.1.0,
// in its launcher and its daemon (Mill 1.0.6 does not; 1.3.1, 1.4.0 and
// 1.4.1 do, checked in their jars), and scala-cli (1.19.0). sbt carries the
// class in lm-coursier but never calls it (sbt 1.9.9 to 1.13.2 and 2.1.2,
// checked in their jars and with a logging proxy). jvmup does not apply it
// for bleep or Pants.
var coursierProxyTools = map[string]bool{"mill": true, "scala-cli": true}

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
//
// notes say why a file or setting was not used; they never hold a value.
func coursierProxySetup(props map[string]jvmProperty, home, projectDir string, lookupEnv func(string) (string, bool), cliConfig string) (notes []string) {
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
	if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
		// A file the tool cannot parse stops it; jvmup uses none of it.
		proxies, err := readSetupProxyFile(file)
		if err != nil {
			proxies = nil
			notes = append(notes, file+" is not valid XML, so coursier's proxy setup fails on it")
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
	if coursierAuthenticator(props) || cliConfig == "" {
		return notes
	}
	m, err := readScalaCliProxy(cliConfig, projectDir, lookupEnv)
	if err != nil {
		return append(notes, "scala-cli configuration "+cliConfig+": "+err.Error())
	}
	if m != nil {
		setCoursierProxy(props, m, "coursier, from httpProxy.address in "+cliConfig)
	}
	return notes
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

// readSetupProxyFile reads the proxies of a settings.xml as SetupProxy's SAX
// handler does: the text of each child of settings/proxies/proxy, by its
// name as written (with any prefix), untrimmed, with entities and CDATA
// decoded.
func readSetupProxyFile(file string) ([]map[string]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	d := xml.NewDecoder(f)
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
		return nil, fmt.Errorf("unsupported encoding %q", label)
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
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return proxies, nil
		}
		if err != nil {
			return proxies, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			q := qname(t.Name)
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
			if proxyD == 1 {
				value += string(t)
			}
		case xml.EndElement:
			q := qname(t.Name)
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

// readScalaCliProxy reads httpProxy.address, .user and .password from
// scala-cli's configuration, as coursier's proxySetup takes them: the
// protocol, host and port of the address (port 443 for https, else 80 by
// default), and the user and password as scala-cli secrets (value:, env:
// or file:; jvmup does not run command:). nil when there is no address.
func readScalaCliProxy(file, projectDir string, lookupEnv func(string) (string, bool)) (map[string]string, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	var doc struct {
		HTTPProxy struct {
			Address  *string `json:"address"`
			User     *string `json:"user"`
			Password *string `json:"password"`
		} `json:"httpProxy"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil, errors.New("is not valid JSON; its httpProxy is not used")
	}
	p := doc.HTTPProxy
	if p.Address == nil || *p.Address == "" {
		return nil, nil
	}
	u, err := url.Parse(*p.Address)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("httpProxy.address is not a URL")
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	m := map[string]string{"protocol": u.Scheme, "host": u.Hostname(), "port": port, "nonProxyHosts": ""}
	for key, v := range map[string]*string{"username": p.User, "password": p.Password} {
		if v == nil {
			continue
		}
		secret, err := scalaCliSecret(*v, projectDir, lookupEnv)
		if err != nil {
			return nil, errors.New("httpProxy." + strings.TrimSuffix(key, "name") + " " + err.Error())
		}
		m[key] = secret
	}
	return m, nil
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
		data, err := os.ReadFile(f)
		if err != nil {
			return "", errors.New("names a file that cannot be read")
		}
		return string(data), nil
	case strings.HasPrefix(v, "command:"):
		return "", errors.New("comes from a command, which jvmup does not run")
	}
	return "", errors.New("is not a scala-cli secret (value:, env:, file: or command:)")
}
