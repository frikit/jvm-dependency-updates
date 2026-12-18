package metadata

import (
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// locationKey marks the requests of a lookup with the userinfo of the
// Locations its redirects named (locationCreds).
type locationKey struct{}

// locationCreds holds the userinfo of each redirect's Location in a
// lookup, by the scheme, host and port that Location names. net/http
// would send it as Basic authentication with the request the redirect
// leads to; no build tool's client does (#151). Apache HttpClient 4.5
// puts it in its credentials provider for that host and port
// (ProtocolExec) and sends it only when a 401 there asks for Basic
// authentication (observed with Maven 3.8.8 and 3.10.3 and Gradle 9.9.4):
// wire.locationAfterBasic. The JDK's clients, Ivy and coursier never
// send it (observed with Ivy 2.6.0, the JDK 21's HttpClient and
// HttpURLConnection, and scala-cli 1.20.0).
type locationCreds struct {
	mu sync.Mutex
	by map[string]server
}

// add records the userinfo of loc, the Location that led to to, if it
// has any.
func (l *locationCreds) add(to *url.URL, loc string) {
	cred, ok := locationUserinfo(to, loc)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.by == nil {
		l.by = map[string]server{}
	}
	l.by[originKey(to)] = cred
}

// forURL returns the userinfo a Location named for u's scheme, host and
// port.
func (l *locationCreds) forURL(u *url.URL) (server, bool) {
	if l == nil {
		return server{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cred, ok := l.by[originKey(u)]
	return cred, ok
}

// originKey is u's scheme, host and port, the default port of the scheme
// included, in lower case.
func originKey(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// locationUserinfo returns the user and password that Apache HttpClient
// 4.5 takes from the userinfo of Location loc, which net/url parsed into
// to: java.net.URI's getUserInfo, which reads each byte of the header as a
// character (ISO-8859-1) and decodes percent escapes as UTF-8
// (javaURIDecode), split at its first colon, with the password null when
// there is none (UsernamePasswordCredentials), which BasicScheme sends as
// "null" (observed with Maven 3.8.8 and 3.10.3 and Gradle 9.9.4: tok@
// goes as tok:null, u%40x as u@x in the tool's charset).
func locationUserinfo(to *url.URL, loc string) (server, bool) {
	if to.User == nil {
		return server{}, false
	}
	info := to.User.String()
	if bare, user, pass, ok := redact.SplitUserinfo(loc); ok {
		info = user
		// SplitUserinfo cuts at the first colon, if there is one.
		if len(loc)-len(bare)-1 > len(user) {
			info += ":" + pass
		}
	}
	user, pass, colon := strings.Cut(javaURIDecode(info), ":")
	if user == "" && pass == "" {
		return server{}, false
	}
	if !colon {
		// The user alone is the secret (a token), sent as user:null
		// (redact.Credentials).
		redact.Credentials(user, "")
		pass = "null"
	}
	return server{Username: user, Password: pass, source: "the userinfo of a redirect's Location"}, true
}

// javaURIDecode decodes s, a part of a URL in an HTTP header, as Java reads
// it: each byte a character (ISO-8859-1, as HttpURLConnection and Apache
// HttpCore read header fields) and each run of percent escapes as UTF-8,
// a malformed sequence as U+FFFD (java.net.URI.decode).
func javaURIDecode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' || i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2]) {
			b.WriteRune(rune(s[i]))
			i++
			continue
		}
		var run []byte
		for i+2 < len(s) && s[i] == '%' && isHex(s[i+1]) && isHex(s[i+2]) {
			run = append(run, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 3
		}
		for len(run) > 0 {
			r, n := utf8.DecodeRune(run)
			b.WriteRune(r)
			run = run[n:]
		}
	}
	return b.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	}
	return c - 'a' + 10
}
