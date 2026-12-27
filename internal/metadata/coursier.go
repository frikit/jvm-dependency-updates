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
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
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
	// optional: held back until the repository asks (coursier's default);
	// false sends it with the first request (optional in scala-cli's
	// configuration; observed with scala-cli 1.20.0) (#120).
	optional bool
	source   string
	// written is the host as the entry gives it; hostOnly says that the
	// tool's coursier compares it, whole, with the URL's host (before
	// 2.1.27), so a port or a scheme in it never matches.
	written  string
	hostOnly bool
	// exact says that the tool's coursier reads the entry, which compares
	// the host name in the same case (every coursier version; observed
	// with Mill 1.1.10 and 1.4.1, and sbt 1.13.1 and 1.13.2), where jvmup's
	// own use of the entries ignores case (#104).
	exact bool
}

// coursierHost splits [scheme://]host[:port][/] as coursier does; other
// values are a bare host name.
var coursierHost = regexp.MustCompile(`^(?:([a-zA-Z][a-zA-Z0-9+.-]*)://)?(\[[^\]/]*\]|[^:/\[\]]*)(?::([0-9]+))?/?$`)

func newCoursierCredential(host, user, pass, source string) coursierCredential {
	c := coursierCredential{username: user, password: pass, httpsOnly: true, auto: true, optional: true, source: source, written: host}
	if m := coursierHost.FindStringSubmatch(host); m != nil {
		c.scheme, c.port = strings.ToLower(m[1]), m[3]
	}
	c.host = strings.ToLower(c.name())
	return c
}

// name is the host name of the entry as written, without IPv6 brackets.
func (c coursierCredential) name() string {
	name := c.written
	if m := coursierHost.FindStringSubmatch(c.written); m != nil {
		name = m[2]
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, "["), "]")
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
// for 127.0.0.1:<port>, and 1.13.2 and 2.1.1, which do) (#80). With exact,
// the host name is compared in the same case, as coursier does (#104).
// The URL's scheme is taken in lower case: see matchesAs.
func (c coursierCredential) matches(u *url.URL) bool {
	return c.matchesAs(u, u.Scheme)
}

// matchesAs is matches for u whose scheme is written scheme: with
// hostOnly, it must be "https", or "http" when https-only is false, in
// the same case, as java.net.URI's getScheme keeps it (DirectCredentials
// before 2.1.27, from the bytecode of 2.1.24 and 2.1.26; observed with
// sbt 1.9.9, which sends no credentials to a resolver written
// HTTP://127.0.0.1:<port>/, and 1.13.2, which does) (#120); 2.1.27 takes it
// in lower case.
func (c coursierCredential) matchesAs(u *url.URL, written string) bool {
	if !c.auto || c.username == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if c.hostOnly {
		scheme = written
		host := u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		same := strings.EqualFold(c.written, host)
		if c.exact {
			same = c.written == host
		}
		return (scheme == "https" || scheme == "http" && !c.httpsOnly) && same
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
	same := strings.EqualFold(u.Hostname(), c.host)
	if c.exact {
		same = u.Hostname() == c.name()
	}
	return same && (want == "" || want == port)
}

// schemeOf matches the scheme of a URI reference (RFC 3986).
var schemeOf = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*):`)

// uriScheme is the scheme of URI reference ref as written, as
// java.net.URI's getScheme keeps it; ok is false for a relative reference.
func uriScheme(ref string) (string, bool) {
	m := schemeOf.FindStringSubmatch(ref)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// writtenScheme is the scheme of raw, the URL u was parsed from, as
// written: url.Parse takes it in lower case. A raw that is not u's URL
// gives u's.
func writtenScheme(raw string, u *url.URL) string {
	if s, ok := uriScheme(strings.TrimSpace(raw)); ok && strings.EqualFold(s, u.Scheme) {
		return s
	}
	return u.Scheme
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
	var listNotes []string
	for _, dir := range dirs {
		// coursier (2.1.27) takes a folder it cannot list as one without
		// files, and so does jvmup, with a note: the files it holds may
		// have been meant for this lookup.
		folder := filepath.Join(dir, "credentials")
		entries, err := os.ReadDir(folder)
		if err != nil {
			// Not the entries of a listing that failed part way.
			entries = nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			const note = "coursier credentials folder cannot be read"
			if st, statErr := os.Stat(folder); (statErr != nil || st.IsDir()) && !slices.Contains(listNotes, note) {
				listNotes = append(listNotes, note)
			}
		}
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
	return creds, append(notes, listNotes...)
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
	data, err := readfile.Read(path)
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
// for coursier before 2.1.27 (CredentialsParser): no scheme and no port.
var coursierOldInlineHost = regexp.MustCompile(`^[a-zA-Z0-9.-]*$`)

// oldInline applies the grammar of inline COURSIER_CREDENTIALS of coursier
// before 2.1.27, whose host has no scheme and no port: one line with
// either makes it ignore the whole value (CredentialsParser from 2.0.16 to
// 2.1.26; observed with Mill 1.1.10 and sbt-scalafmt 2.5.6) (#80, #104).
// The entries of such a value are returned as dropped, with a note.
func oldInline(creds []coursierCredential) (kept, dropped []coursierCredential, note string) {
	inline := func(cc coursierCredential) bool { return cc.source == "COURSIER_CREDENTIALS" }
	if !slices.ContainsFunc(creds, func(cc coursierCredential) bool {
		return inline(cc) && !coursierOldInlineHost.MatchString(cc.written)
	}) {
		return creds, nil, ""
	}
	for _, cc := range creds {
		if inline(cc) {
			dropped = append(dropped, cc)
		} else {
			kept = append(kept, cc)
		}
	}
	return kept, dropped, "COURSIER_CREDENTIALS ignored: an entry has a scheme or a port, which coursier before 2.1.27 does not read"
}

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
