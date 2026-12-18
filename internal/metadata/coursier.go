package metadata

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
)

// coursierCredential is one entry of coursier's credentials, as sbt (1.3+),
// Mill and scala-cli read them. See coursier's DirectCredentials.
type coursierCredential struct {
	scheme, host, port string // host is lower-case, without IPv6 brackets
	username, password string
	realm              string
	httpsOnly          bool
	httpsOnlySet       bool // https-only written in the entry
	auto               bool // false: never matched by host
	passOnRedirect     bool
	source             string
	// written is the host as the entry gives it; hostOnly says that the
	// tool's coursier compares it, whole, with the URL's host (before
	// 2.1.27), so a port or a scheme in it never matches.
	written  string
	hostOnly bool
}

// coursierHost splits [scheme://]host[:port][/] as coursier does; other
// values are a bare host name.
var coursierHost = regexp.MustCompile(`^(?:([a-zA-Z][a-zA-Z0-9+.-]*)://)?(\[[^\]/]*\]|[^:/\[\]]*)(?::([0-9]+))?/?$`)

func newCoursierCredential(host, user, pass, source string) coursierCredential {
	c := coursierCredential{username: user, password: pass, httpsOnly: true, auto: true, source: source, written: host}
	if m := coursierHost.FindStringSubmatch(host); m != nil {
		c.scheme, c.host, c.port = strings.ToLower(m[1]), m[2], m[3]
	} else {
		c.host = host
	}
	c.host = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(c.host, "["), "]"))
	return c
}

// usable reports whether the credential matches some URL: one with a
// user, picked by host, whose host, compared as written (hostOnly), is a
// host name or an IPv6 address in brackets, not host:port or a URL.
func (c coursierCredential) usable() bool {
	if !c.auto || c.username == "" {
		return false
	}
	return !c.hostOnly || !strings.Contains(c.written, "/") && (!strings.Contains(c.written, ":") || strings.HasPrefix(c.written, "["))
}

func defaultPort(scheme string) string {
	switch scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// matches reports whether the credential may be sent to u: a bare host
// matches HTTPS on any port (and HTTP when https-only is false); a host with
// a scheme matches only that scheme and port, ignoring https-only. With
// hostOnly, the host as written must be the URL's host (java.net.URI's
// getHost, IPv6 in brackets), on any port, over HTTPS or, when https-only
// is false, HTTP (DirectCredentials.matches before coursier 2.1.27, from
// the bytecode of 2.1.24 to 2.1.26 and of the coursier in sbt 1.13.1 and
// 2.1.0; observed with sbt 1.13.1 and 2.1.0, which never send an entry
// for 127.0.0.1:<port>, and 1.13.2 and 2.1.1, which do) (#80).
func (c coursierCredential) matches(u *url.URL) bool {
	if !c.auto || c.username == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if c.hostOnly {
		host := u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		// That coursier compares the host as written, case included; sbt's
		// exporter gives it in lower case, so jvmup ignores case.
		return (scheme == "https" || scheme == "http" && !c.httpsOnly) && strings.EqualFold(c.written, host)
	}
	switch {
	case c.scheme != "" && scheme != c.scheme:
		return false
	case c.scheme == "" && scheme != "https" && (scheme != "http" || c.httpsOnly):
		return false
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(scheme)
	}
	want := c.port
	if want == "" {
		want = defaultPort(c.scheme)
	}
	return strings.EqualFold(u.Hostname(), c.host) && (want == "" || want == port)
}

// coursierConfigDirs returns the directories coursier reads credentials from
// (CoursierPaths.configDirectories): COURSIER_CONFIG_DIR, or the OS config
// directory of "Coursier" from directories-jvm. macOS has two.
func coursierConfigDirs(goos, home string, getenv func(string) string) []string {
	if dir := getenv("COURSIER_CONFIG_DIR"); dir != "" {
		return []string{dir}
	}
	switch goos {
	case "darwin":
		return []string{
			filepath.Join(home, "Library", "Application Support", "Coursier"),
			filepath.Join(home, "Library", "Preferences", "Coursier"),
		}
	case "windows":
		appData := getenv("APPDATA")
		if appData == "" {
			return nil
		}
		return []string{filepath.Join(appData, "Coursier", "config")}
	}
	base := getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return []string{filepath.Join(base, "coursier")}
}

// readCoursier reads COURSIER_CREDENTIALS (inline lines, or a file path or
// file: URL) or, when it is not set at all, credentials.properties and
// credentials/*.properties in the config directories. Entries that cannot be
// used are skipped and described in the returned notes, which never quote
// the content.
func readCoursier(goos, home string, lookupEnv func(string) (string, bool)) ([]coursierCredential, []string) {
	getenv := func(name string) string {
		v, _ := lookupEnv(name)
		return v
	}
	// As in coursier, COURSIER_CREDENTIALS replaces the files even when it
	// is set to an empty value.
	if value, set := lookupEnv("COURSIER_CREDENTIALS"); set {
		value = strings.TrimLeft(value, " ")
		path, isFile, err := coursierFile(value, goos)
		switch {
		case err != nil:
			return nil, []string{"COURSIER_CREDENTIALS ignored: invalid file: URL"}
		case isFile:
			creds, notes, err := readCoursierFile(path, "COURSIER_CREDENTIALS file")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				notes = append(notes, "COURSIER_CREDENTIALS file cannot be read")
			}
			return creds, notes
		}
		return parseCoursierInline(value)
	}
	dirs := coursierConfigDirs(goos, home, getenv)
	var files []string
	for _, dir := range dirs {
		files = append(files, filepath.Join(dir, "credentials.properties"))
	}
	for _, dir := range dirs {
		entries, _ := os.ReadDir(filepath.Join(dir, "credentials"))
		for _, e := range entries {
			if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".properties") {
				files = append(files, filepath.Join(dir, "credentials", e.Name()))
			}
		}
	}
	var creds []coursierCredential
	var notes []string
	for _, f := range files {
		c, n, err := readCoursierFile(f, "coursier "+filepath.Base(f))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			n = append(n, "coursier "+filepath.Base(f)+" cannot be read")
		}
		creds = append(creds, c...)
		notes = append(notes, n...)
	}
	return creds, notes
}

// coursierFile tells a file reference from inline credentials: coursier
// takes a value starting with "/" or "file:" as a file. An absolute Windows
// path (C:\...) is also taken as a file, which coursier itself would reject
// as malformed inline credentials.
func coursierFile(value, goos string) (string, bool, error) {
	if strings.HasPrefix(value, "file:") {
		path, err := localPath(value, goos)
		return path, true, err
	}
	if strings.HasPrefix(value, "/") || goos == "windows" && (hasDrive(value) || strings.HasPrefix(value, `\\`)) {
		return value, true, nil
	}
	return "", false, nil
}

func readCoursierFile(path, source string) ([]coursierCredential, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	// coursier decodes it with the platform charset, UTF-8 since JDK 18.
	creds, notes := parseCoursierProperties(javaprops.UTF8(data), source)
	return creds, notes, nil
}

// parseCoursierProperties reads <prefix>.username, .password, .host and the
// optional .realm, .https-only, .auto and .pass-on-redirect (coursier's
// FileCredentials). Entries are kept in prefix order.
func parseCoursierProperties(text, source string) ([]coursierCredential, []string) {
	props := parseProperties(text)
	var prefixes []string
	for k := range props {
		if p, ok := strings.CutSuffix(k, ".username"); ok {
			prefixes = append(prefixes, p)
		}
	}
	slices.Sort(prefixes)
	var creds []coursierCredential
	var notes []string
	for _, p := range prefixes {
		pass, hasPass := props[p+".password"]
		host, hasHost := props[p+".host"]
		if !hasPass || !hasHost {
			missing := "password"
			if !hasHost {
				missing = "host"
			}
			notes = append(notes, fmt.Sprintf("%s entry %s ignored: no %s.%s", source, p, p, missing))
			continue
		}
		c := newCoursierCredential(host, props[p+".username"], pass, source)
		c.realm = props[p+".realm"]
		ok := true
		for _, flag := range []struct {
			key   string
			field *bool
		}{{"https-only", &c.httpsOnly}, {"auto", &c.auto}, {"pass-on-redirect", &c.passOnRedirect}} {
			v, set := props[p+"."+flag.key]
			if !set {
				continue
			}
			c.httpsOnlySet = c.httpsOnlySet || flag.key == "https-only"
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true":
				*flag.field = true
			case "false":
				*flag.field = false
			default:
				notes = append(notes, fmt.Sprintf("%s entry %s ignored: %s.%s is not true or false", source, p, p, flag.key))
				ok = false
			}
			if !ok {
				break
			}
		}
		if ok {
			creds = append(creds, c)
		}
	}
	return creds, notes
}

// coursierInline is coursier's CredentialsParser line: host[(realm)] user:password,
// where host may carry a scheme and a port.
var coursierInline = regexp.MustCompile(`^((?:[a-zA-Z][a-zA-Z0-9+.-]*://)?[a-zA-Z0-9.-]*(?::[0-9]+)?)(\(.*\))?[ ]+([^ :][^:]*):(.*)$`)

// coursierOldInlineHost is the host of an inline COURSIER_CREDENTIALS line
// for coursier 2.1.24 (scalafmt-dynamic): no scheme and no port.
var coursierOldInlineHost = regexp.MustCompile(`^[a-zA-Z0-9.-]*$`)

// parseCoursierInline parses inline COURSIER_CREDENTIALS. As in coursier, one
// malformed line makes the whole value ignored.
func parseCoursierInline(value string) ([]coursierCredential, []string) {
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(value), "\n")
	var creds []coursierCredential
	n := 0
	for _, line := range lines {
		line = strings.TrimLeft(line, " ")
		if line == "" {
			continue
		}
		n++
		m := coursierInline.FindStringSubmatch(line)
		if m == nil {
			return nil, []string{fmt.Sprintf("COURSIER_CREDENTIALS ignored: entry %d is not \"host user:password\"", n)}
		}
		c := newCoursierCredential(m[1], m[3], m[4], "COURSIER_CREDENTIALS")
		if m[2] != "" {
			c.realm = m[2][1 : len(m[2])-1]
		}
		creds = append(creds, c)
	}
	return creds, nil
}
