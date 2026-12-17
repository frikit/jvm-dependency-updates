// Package redact removes user information (credentials) from URLs before
// they reach a report, a message or the model.
//
// A password written into a URL without percent-encoding may contain /, ?,
// # or @. net/url, like Maven and Gradle, then ends the authority early and
// reads the rest of the password as host or path, so removing the parsed
// userinfo is not enough: https://user:pa/ss@host keeps "pa/ss". Here
// everything between "://" and the last @ of the URL is user information.
// An @ in a path or query is therefore read as the end of userinfo too, in
// text shown to the user: hiding too much is safe there.
//
// Text also masks credential parameters of a URL's query
// (?access_token=...) and the values of password-like system properties in
// -D options (-Dhttps.proxyPassword=...), which the JVM prints when it
// picks up JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS or _JAVA_OPTIONS. Writer
// does it to a build tool's output as it is written.
//
// Repository, for URLs that are looked up, keeps the host net/url reads
// and refuses a URL whose host a password would give.
package redact

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// userinfo matches a scheme and everything up to the last @ before the URL
// ends at whitespace, a double quote, a backquote or an angle bracket:
// characters that userinfo never holds unescaped. A single quote does not
// end it: RFC 3986 allows ' in userinfo (with ! $ & ( ) * + , ; =), so a
// single-quoted URL followed at once by text with an @ is hidden up to
// that @.
var userinfo = regexp.MustCompile("([A-Za-z][A-Za-z0-9+.-]*://)[^\\s\"`<>]*@")

// whole matches the userinfo of a string that is one URL: its schemes (none
// for a scheme-relative //user@host, several for mvn:https://), and
// everything up to its last @, whatever the characters between. It is not
// applied to text: there // also starts Bazel labels such as
// //app:lib,@maven//:guava.
var whole = regexp.MustCompile(`(?s)^((?:[A-Za-z][A-Za-z0-9+.-]*:)*//).*@`)

// HasUserinfo reports whether text s holds a URL with user information, as
// Text reads it.
func HasUserinfo(s string) bool { return userinfo.MatchString(s) }

// URLHasUserinfo reports whether the URL s has user information, as URL
// reads it.
func URLHasUserinfo(s string) bool { return userinfo.MatchString(s) || whole.MatchString(s) }

// URL returns the URL raw without user information: everything between
// its leading "//" and its last @ goes, and so does the userinfo of any URL
// it quotes. net/url then finds no userinfo in it: it reads one only after
// a leading "//".
func URL(raw string) string { return Text(whole.ReplaceAllString(raw, "$1")) }

// SplitUserinfo splits the URL raw into the URL without its user
// information and the user and password as written, percent escapes kept:
// what net/url takes as user information (the authority, which follows
// the scheme's "//" and ends at the first /, ? or #, up to its last @),
// split at its first colon. ok is false when raw has none; bare is then
// raw.
func SplitUserinfo(raw string) (bare, user, pass string, ok bool) {
	start := authorityStart(raw)
	if start < 0 {
		return raw, "", "", false
	}
	authority := raw[start:]
	if j := strings.IndexAny(authority, "/?#"); j >= 0 {
		authority = authority[:j]
	}
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return raw, "", "", false
	}
	user, pass, _ = strings.Cut(authority[:at], ":")
	return raw[:start] + raw[start+at+1:], user, pass, true
}

// authorityStart is where the authority of URL s starts, as net/url reads
// it: after "//" that follows the scheme and its colon, or that starts a
// URL without a scheme; -1 when it has none.
func authorityStart(s string) int {
	rest := 0
scheme:
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
		case '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.':
			if i == 0 {
				break scheme
			}
		case c == ':':
			if i > 0 {
				rest = i + 1
			}
			break scheme
		default:
			break scheme
		}
	}
	if !strings.HasPrefix(s[rest:], "//") {
		return -1
	}
	return rest + 2
}

// RefusedError reports a repository URL that is not searched because a
// password in it would move its host, or because a URL in its path or query
// (Nested) has user information; URL is the URL, redacted.
type RefusedError struct {
	URL    string
	Nested bool
}

func (e *RefusedError) Error() string {
	if e.Nested {
		return "repository " + e.URL + " is not searched: a URL in its path or query has user information; " +
			"percent-encode that URL (%3A for :, %2F for / and %40 for @) or give the credentials as JVMUP_REPO_<ID>_USERNAME and _PASSWORD"
	}
	return "repository " + e.URL + " is not searched: a password with an unencoded /, ?, # or @ may have changed its host; " +
		"percent-encode the URL (%2F for / and %40 for @, in a password or a path) or give the credentials as JVMUP_REPO_<ID>_USERNAME and _PASSWORD"
}

// RepositoryURL is u, which Repository read from raw, as a string with
// raw's scheme as written: url.Parse takes the scheme in lower case, and
// coursier before 2.1.27 sends no credentials to a URL whose scheme is not
// written in lower case, so the lookups need it as the build writes it
// (#120).
func RepositoryURL(raw string, u *url.URL) string {
	s := u.String()
	raw = strings.TrimSpace(raw)
	if i := strings.IndexByte(raw, ':'); i > 0 && strings.EqualFold(raw[:i], u.Scheme) && strings.HasPrefix(s, u.Scheme+":") {
		return raw[:i] + s[len(u.Scheme):]
	}
	return s
}

// Repository parses raw, a repository URL read from a build, for lookups.
// It returns the URL as net/url reads it, host included, without user
// information: https://host/path@v2 keeps host. A URL with an @ that
// net/url cannot parse, or reads without a host, or whose host a password
// with an unencoded /, ? or # may have given (see movedHost), gives a
// *RefusedError: the repository must be left out, not looked up elsewhere.
// So does one that quotes a URL with userinfo after its host.
// Any other parse error is returned without the URL.
func Repository(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		if strings.Contains(raw, "@") {
			return nil, &RefusedError{URL: URL(raw)}
		}
		return nil, errors.New("invalid URL")
	}
	after := afterAuthority(raw)
	if !strings.Contains(raw, "@") {
		u.User = nil
		return u, nil
	}
	if u.Host == "" || strings.Contains(after, "@") && movedHost(u) {
		return nil, &RefusedError{URL: URL(raw)}
	}
	if nestedUserinfo(after) {
		// The host stands, as for https://host/path@v2: the message names
		// the repository as declared, without the userinfo of the URL in
		// it, not the host of that URL. An @ left in its path is written
		// %40, so that the message reads no userinfo there.
		shown := Text(raw[:len(raw)-len(after)]) + strings.ReplaceAll(Text(after), "@", "%40")
		if URLHasUserinfo(shown) {
			shown = URL(raw)
		}
		return nil, &RefusedError{URL: shown, Nested: true}
	}
	u.User = nil
	return u, nil
}

// nestedUserinfo reports whether s, the path, query or fragment of a
// repository URL, quotes a URL that may have userinfo. Each quoted URL is
// read on its own, up to the next one: it may have userinfo when an @
// follows it there, unless an apostrophe opened it and closes it after a
// host name with a dot, and a port maybe, and then a path, query or
// fragment, with no @ between:
// https://h/m2?next='https://download.example:8443/m2'&to=ops@example.com
// is searched.
func nestedUserinfo(s string) bool {
	ms := nestedScheme.FindAllStringIndex(s, -1)
	for i, m := range ms {
		end := len(s)
		if i+1 < len(ms) {
			end = ms[i+1][0]
		}
		rest := s[m[1]:end]
		if !strings.Contains(rest, "@") {
			continue
		}
		if m[0] == 0 || s[m[0]-1] != '\'' {
			return true
		}
		q := strings.IndexByte(rest, '\'')
		if q < 0 || strings.Contains(rest[:q], "@") {
			return true
		}
		auth := strings.IndexAny(rest[:q], "/?#")
		if auth < 0 || !dottedHost.MatchString(rest[:auth]) {
			return true
		}
	}
	return false
}

// nestedScheme starts a URL quoted in another.
var nestedScheme = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://`)

// dottedHost is a host name with a dot, and a port maybe.
var dottedHost = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+(:[0-9]+)?$`)

// movedHost reports whether the host of u, whose path, query or fragment
// holds an @, may have come from a password: net/url found userinfo before
// it, or it has a port (even an empty one), as the "user" and "12" of
// https://user:12/pass@host do, or it is neither a host name nor an IP
// address.
func movedHost(u *url.URL) bool {
	// The colon of a port, outside the brackets of an IPv6 address.
	rest := u.Host
	if strings.HasPrefix(rest, "[") {
		_, rest, _ = strings.Cut(rest, "]")
	}
	if u.User != nil || strings.Contains(rest, ":") {
		return true
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil {
		return false
	}
	return slices.Contains(strings.Split(strings.TrimSuffix(host, "."), "."), "") || strings.IndexFunc(host, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
	}) >= 0
}

// afterAuthority is what follows the authority of the URL raw: its path,
// query and fragment; all of raw when it has no authority.
func afterAuthority(raw string) string {
	i := strings.Index(raw, "//")
	if i < 0 {
		return raw
	}
	rest := raw[i+2:]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		return rest[i:]
	}
	return ""
}

// Refused reports whether err is a *RefusedError.
func Refused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}
