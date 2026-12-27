package metadata

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// leiningenProxy is the HTTP proxy Leiningen (2.13.1) takes from
// http_proxy, and only from there: neither https_proxy nor HTTP_PROXY (on
// Unix; Windows ignores the case of variable names, in Java as in Go),
// settings.xml proxies or -Dhttp(s).proxyHost. Leiningen reads the value
// with java.net.URL, retried with "http://" in front when that fails
// (leiningen.core.utils/build-url), and keeps:
//
//   - the host and port, which defaults to 80 whatever the scheme says;
//     the proxy is always spoken to in plain HTTP;
//   - the user information as written, not percent-decoded, split at
//     every ":" (String.split): the user before the first, the password
//     up to the second; without a password maven-resolver's HttpClient
//     sends "null";
//   - the hosts that go direct, from http_no_proxy, else no_proxy split at
//     "," with "*" put before each entry, nothing trimmed
//     (leiningenNonProxy).
//
// It serves http and https repositories alike, and its credentials go in
// ISO-8859-1 in answer to a 407, on each new connection again (observed
// with Leiningen 2.13.1 through a logging proxy, every request on a
// connection of its own; leiningen.core.classpath and maven-resolver
// 1.9.25's DefaultProxySelector and HttpTransporter) (#173).
// ok is false when http_proxy is blank; err is set on the def when
// Leiningen cannot use the value, as every request then fails. warnings
// name the entries of hosts that go direct that jvmup cannot read
// (leiningenNonProxy).
func leiningenProxy(getenv func(string) string) (d proxyDef, warnings []string, ok bool) {
	v := getenv("http_proxy")
	if strings.TrimFunc(v, javaWhitespace) == "" {
		return proxyDef{}, nil, false
	}
	match, bad, unread := leiningenNonProxy(getenv)
	d = proxyDef{scheme: "http", source: "http_proxy", challenge: challengeEach, nonProxyMatch: match}
	u, good := javaURL(v)
	if !good {
		u, good = javaURL("http://" + v)
	}
	host := u.host
	port := u.port
	if port == -1 {
		port = 80
	}
	switch {
	// Leiningen stops before it resolves anything when it cannot read
	// http_proxy or a host that goes direct, whatever the repository's
	// host (observed with no_proxy naming that host): no host bypasses
	// that error.
	case bad != "":
		list := leiningenNonProxySource(getenv)
		what := strconv.Quote(redact.URL(bad)) + " in " + list
		if n, hidden := leiningenHiddenEntry(getenv, bad); hidden {
			what = "entry " + strconv.Itoa(n) + " of " + list + " (" + leiningenEntryNotShown + ")"
		}
		d.err = "Leiningen cannot read " + what + " as a regular expression, so it stops"
		d.nonProxyMatch = nil
	case !good:
		d.err = "Leiningen cannot read http_proxy as a URL, so it stops"
		d.nonProxyMatch = nil
	// A host or port it cannot connect to fails only the requests that go
	// through the proxy (observed).
	case host == "":
		d.err = "http_proxy names no host, so every request through it fails"
	// Before the port: it may be a password's first digits (#173).
	case proxyURLCut(v, host, u.port) || !namesProxyHost(host):
		d.err = "http_proxy's host is not a host name, or a /, ? or # in its user or password ends it early, as Leiningen reads the value, so every request through it fails (the value may hold a password, and is not shown)"
		host = "invalid"
	case port < 1 || port > 65535:
		d.err = "http_proxy has a port that is not between 1 and 65535, which Leiningen cannot connect to, so every request through it fails"
	}
	d.proxy = &url.URL{Scheme: "http", Host: net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(max(port, 0)))}
	if u.userinfo != nil {
		if parts := leinSplit(*u.userinfo, ":"); len(parts) > 0 {
			pass := "null"
			if len(parts) > 1 {
				pass = parts[1]
			}
			d.proxy.User = url.UserPassword(parts[0], pass)
		}
	}
	if d.nonProxyMatch != nil && len(unread) > 0 {
		var quoted []string
		why := ""
		for _, e := range unread {
			// An entry may hold a user and password, or a part of them.
			q := strconv.Quote(redact.URL(e))
			if n, hidden := leiningenHiddenEntry(getenv, e); hidden {
				q, why = strconv.Itoa(n), " ("+leiningenEntryNotShown+")"
			}
			quoted = append(quoted, q)
			warnings = append(warnings, leiningenNonProxySource(getenv)+" entry "+q+why+
				" uses regular expression syntax jvmup cannot read (Java's lookaround, backreferences, possessive quantifiers and the like): jvmup sends no host direct for it, while Leiningen may; a lookup through http_proxy that would send a plain http repository's credentials fails instead")
		}
		d.unreadNonProxy = leiningenNonProxySource(getenv) + " entry " + strings.Join(quoted, ", ") + why
	}
	return d, warnings, true
}

// leiningenNonProxy matches a repository's host against the hosts
// Leiningen sends direct: http_no_proxy when it is not empty, else
// no_proxy split at "," with "*" before each entry and the entries
// joined with "|". maven-resolver splits the list at "|", skipping empty
// entries, and matches each, case ignored, against the whole host as a
// regular expression in which "." is literal and "*" any text
// (DefaultProxySelector.NonProxyHosts in 1.9.25). Nothing is trimmed: "a,
// b" makes " b" an entry no host matches.
//
// Go's syntax stands in for Java's, which has more: Leiningen reads
// lookaround, backreferences and possessive quantifiers, and sends the
// hosts they match direct (observed with Leiningen 2.13.1). bad is the
// first entry, as written, that Java cannot read, which stops Leiningen
// (observed with "(", "{x}" and "a{"): one javaRegexRejects finds, or
// that Go finds unbalanced in its parentheses or brackets, or ending in a
// backslash (javaRegexError). Any other entry Go cannot read is in unread,
// as written, and matches no host: jvmup cannot tell which hosts Leiningen
// sends direct for it (#183).
func leiningenNonProxy(getenv func(string) string) (match func(string) bool, bad string, unread []string) {
	var entries []directEntry
	if list := getenv("http_no_proxy"); list != "" || getenv("no_proxy") == "" {
		for _, p := range strings.Split(list, "|") {
			entries = append(entries, directEntry{p, []string{p}})
		}
	} else {
		for _, e := range leinSplit(getenv("no_proxy"), ",") {
			entries = append(entries, directEntry{e, strings.Split("*"+e, "|")})
		}
	}
	return resolverNonProxy(entries)
}

// directEntry is an entry of a list of hosts that go direct, as written,
// with the parts maven-resolver reads of it.
type directEntry struct {
	written string
	parts   []string
}

// resolverNonProxy matches a host as maven-resolver matches nonProxyHosts,
// for Leiningen and for the proxies of settings.xml. bad and unread are
// those of leiningenNonProxy.
func resolverNonProxy(entries []directEntry) (match func(string) bool, bad string, unread []string) {
	var patterns []*regexp.Regexp
	for _, e := range entries {
		for _, p := range e.parts {
			if p == "" {
				continue
			}
			// The entry is read alone, and matched as Go prints what it
			// read: in a group around it "a)(b" would read, and a \Q
			// without \E would quote the group's end.
			expr := strings.NewReplacer(".", `\.`, "*", ".*").Replace(p)
			parsed, err := syntax.Parse(expr, syntax.Perl|syntax.FoldCase)
			var re *regexp.Regexp
			if err == nil {
				re, err = regexp.Compile(`^(?:` + parsed.String() + `)$`)
			}
			switch {
			case javaRegexRejects(expr):
				if bad == "" {
					bad = e.written
				}
			case err == nil:
				patterns = append(patterns, re)
			case javaRegexError(err):
				if bad == "" {
					bad = e.written
				}
			case !slices.Contains(unread, e.written):
				unread = append(unread, e.written)
			}
		}
	}
	return func(host string) bool {
		for _, re := range patterns {
			if re.MatchString(host) {
				return true
			}
		}
		return false
	}, bad, unread
}

// javaRegexError reports whether Go's error for a pattern is one
// java.util.regex.Pattern gives too: an unclosed or unmatched parenthesis,
// an unclosed bracket, or a trailing backslash. Go's other errors are
// mixed: Java reads some of those patterns and
// not others. Compared with JDK 21 on the patterns of
// TestLeiningenNonProxyJavaSyntax (#183).
func javaRegexError(err error) bool {
	var e *syntax.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case syntax.ErrMissingParen, syntax.ErrUnexpectedParen, syntax.ErrMissingBracket, syntax.ErrTrailingBackslash:
		return true
	}
	return false
}

// leiningenNonProxySource names the variable leiningenNonProxy read.
func leiningenNonProxySource(getenv func(string) string) string {
	if getenv("http_no_proxy") == "" && getenv("no_proxy") != "" {
		return "no_proxy"
	}
	return "http_no_proxy"
}

// leiningenEntryNotShown says why a message names an entry by its place.
const leiningenEntryNotShown = "not shown, as the list may hold a password"

// leiningenHiddenEntry is the place, from 1, of the entry written in the
// list leiningenNonProxy read, and whether a message names the entry by
// that place alone. It does when anything in the list, as written, may
// belong to a URL or to a user and password: the list is split at its
// separator before it is read, so an entry may be a part of a password that
// holds one, with nothing in the entry that says so (#183).
func leiningenHiddenEntry(getenv func(string) string, written string) (place int, hidden bool) {
	name, sep := leiningenNonProxySource(getenv), "|"
	if name == "no_proxy" {
		sep = ","
	}
	list := getenv(name)
	// The groups of Java's syntax that hold a colon or an equals sign.
	plain := strings.NewReplacer("(?:", "", "(?=", "", "(?<=", "").Replace(list)
	return slices.Index(strings.Split(list, sep), written) + 1, strings.ContainsAny(plain, "@%/:=")
}

// leinSplit is Java's String.split with a literal separator: the parts,
// without the empty ones at the end; s itself when sep is not in it.
func leinSplit(s, sep string) []string {
	if !strings.Contains(s, sep) {
		return []string{s}
	}
	parts := strings.Split(s, sep)
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// javaWhitespace is Character.isWhitespace, which Clojure's blank? uses:
// Unicode space separators other than the no-break ones, and \t, \n,
// \v, \f, \r and \x1c to \x1f.
func javaWhitespace(r rune) bool {
	switch r {
	case '\u00a0', '\u2007', '\u202f':
		return false
	case '\t', '\n', '\v', '\f', '\r', '\x1c', '\x1d', '\x1e', '\x1f', ' ', '\u1680', '\u2028', '\u2029', '\u205f', '\u3000':
		return true
	}
	return r >= '\u2000' && r <= '\u200a'
}

// javaURLParts are the parts of a URL java.net.URL keeps for a proxy:
// userinfo nil when there is none; port -1 when none is given.
type javaURLParts struct {
	userinfo *string
	host     string
	port     int
}

// javaURL reads s as java.net.URL(String) does (JDK 21) for the parts a
// proxy needs. ok is false where the constructor throws: no scheme, or
// one the JDK has no handler for, or a port that is not a number. Schemes
// without an authority (file, jar, mailto, jrt) give no host.
func javaURL(s string) (u javaURLParts, ok bool) {
	u.port = -1
	// The constructor drops control characters and spaces at both ends,
	// then a fragment, then "url:".
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	if len(s) >= 4 && strings.EqualFold(s[:4], "url:") {
		s = s[4:]
	}
	colon := strings.IndexAny(s, ":/")
	if colon <= 0 || s[colon] != ':' || !javaProtocol(s[:colon]) {
		return u, false
	}
	switch strings.ToLower(s[:colon]) {
	case "http", "https", "ftp":
	case "file", "jar", "mailto", "jrt":
		return u, true
	default:
		return u, false
	}
	rest := s[colon+1:]
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		rest = rest[:i]
	}
	if !strings.HasPrefix(rest, "//") {
		return u, true
	}
	authority := rest[2:]
	if i := strings.IndexByte(authority, '/'); i >= 0 {
		authority = authority[:i]
	}
	host := authority
	if at := strings.IndexByte(authority, '@'); at >= 0 {
		if at != strings.LastIndexByte(authority, '@') {
			// More than one @: not a server-based authority, no host.
			return u, true
		}
		info := authority[:at]
		u.userinfo, host = &info, authority[at+1:]
	}
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return u, false
		}
		u.host, host = host[:end+1], host[end+1:]
		if host == "" {
			return u, true
		}
		if host[0] != ':' {
			return u, false
		}
	} else if i := strings.IndexByte(host, ':'); i >= 0 {
		u.host, host = host[:i], host[i:]
	} else {
		u.host = host
		return u, true
	}
	if len(host) > 1 {
		n, err := strconv.ParseInt(host[1:], 10, 32)
		if err != nil || n < -1 {
			return u, false
		}
		u.port = int(n)
	}
	return u, true
}

// javaProtocol is URL.isValidProtocol: a letter, then letters, digits,
// ".", "+" or "-".
func javaProtocol(p string) bool {
	for i, r := range p {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !letter && (i == 0 || !(r >= '0' && r <= '9' || r == '.' || r == '+' || r == '-')) {
			return false
		}
	}
	return p != ""
}
