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
// Text also masks the values of password-like system properties in -D
// options (-Dhttps.proxyPassword=...), which the JVM prints when it picks
// up JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS or _JAVA_OPTIONS.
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

// Text removes user information from every URL in s, for messages that
// quote build file text or a build tool's output, and masks the values of
// password-like -D options (Properties).
func Text(s string) string { return Properties(userinfo.ReplaceAllString(s, "$1")) }

// Mask replaces the value of a password-like -D option.
const Mask = "***"

// Properties masks the value of every -D option in s whose name holds
// password, passwd, passphrase, secret, token or apikey, in any case and
// with any - _ . between the words: -Dhttps.proxyPassword=*** and
// -Dgpr.token=***. An option starts at the beginning of s, after
// whitespace or after a character that is not part of a word (a quote, =,
// a bracket). Its value is read as the JVM reads JAVA_TOOL_OPTIONS: up to
// whitespace outside quotes, where a quote, single or double, runs to its
// closing quote, or to the end of the line when there is none; a value
// never runs past the end of a line. An option that a quote opened, as
// in "-Dp.password=a b", keeps that quote after the mask.
func Properties(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i+2 < len(s); i++ {
		if s[i] != '-' || s[i+1] != 'D' || i > 0 && wordByte(s[i-1]) {
			continue
		}
		var open byte
		if i > 0 && (s[i-1] == '"' || s[i-1] == '\'') {
			open = s[i-1]
		}
		eq := i + 2
		for eq < len(s) && s[eq] != '=' && !space(s[eq]) && s[eq] != '"' && s[eq] != '\'' {
			eq++
		}
		if eq == len(s) || s[eq] != '=' || !secretName(s[i+2:eq]) {
			continue
		}
		start, end := eq+1, eq+1
		quote := open
	scan:
		for ; end < len(s) && s[end] != '\n' && s[end] != '\r'; end++ {
			switch c := s[end]; {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'':
				quote = c
			case space(c):
				break scan
			}
		}
		if end == start {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(Mask)
		// The quote that opened the option, and closes it, stays.
		if open != 0 && end-1 > start && s[end-1] == open && quote == 0 {
			b.WriteByte(open)
		}
		last, i = end, end-1
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// secretName reports whether the system property name looks like it holds
// a password or a token.
func secretName(name string) bool {
	n := strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(name))
	for _, w := range []string{"password", "passwd", "passphrase", "secret", "token", "apikey"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// wordByte reports whether c can be part of a word or option name, so
// that a -D after it does not start an option.
func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c >= 0x80
}

// space reports whether c is ASCII whitespace.
func space(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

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
// password in it would move its host; URL is the URL, redacted.
type RefusedError struct{ URL string }

func (e *RefusedError) Error() string {
	return "repository " + e.URL + " is not searched: a password with an unencoded /, ?, # or @ may have changed its host; " +
		"percent-encode the URL (%2F for / and %40 for @, in a password or a path) or give the credentials as JVMUP_REPO_<ID>_USERNAME and _PASSWORD"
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
	if strings.Contains(raw, "@") && (u.Host == "" || strings.Contains(after, "@") && movedHost(u) || HasUserinfo(after)) {
		return nil, &RefusedError{URL: URL(raw)}
	}
	u.User = nil
	return u, nil
}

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
