package metadata

import (
	"net/http"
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

// locationChallenge returns the userinfo a redirect's Location named for
// the URL that answered resp, a response to u, and that URL, when the
// tool sends it now: resp is a 401 to a request that sent no
// Authorization, and a field of its WWW-Authenticate starts with Basic, as
// Apache HttpClient reads the challenges (httpClientChallenges; it reads
// only the first scheme of each field). A Location with a password and no
// user goes as :password (UsernamePasswordCredentials keeps the empty
// user; not measured).
func locationChallenge(w wire, resp *http.Response, u *url.URL, l *locationCreds) (server, *url.URL, bool) {
	if !w.locationAfterBasic || resp.StatusCode != http.StatusUnauthorized || resp.Request == nil || resp.Request.Header.Get("Authorization") != "" {
		return server{}, nil, false
	}
	if _, ok := httpClientChallenges(resp.Header.Values("WWW-Authenticate"))["basic"]; !ok {
		return server{}, nil, false
	}
	at := effectiveURL(resp, u)
	cred, ok := l.forURL(at)
	if ok && cred.Username == "" {
		cred.extraAuthorization = w.basicAuth("", cred.Password)
	}
	return cred, at, ok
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
			if r == utf8.RuneError && n <= 1 {
				n = malformedLength(run)
			}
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

// malformedLength is the length of the malformed UTF-8 sequence at the
// start of b that Java's UTF-8 decoder replaces with one U+FFFD: the
// lead byte and the continuation bytes that may follow it, up to the
// first that may not; an encoded surrogate (ED A0 80) whole (observed
// with java.net.URI of the JDK 21).
func malformedLength(b []byte) int {
	need, lo, hi := 0, byte(0x80), byte(0xBF)
	switch c := b[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 1
	case c == 0xE0:
		need, lo = 2, 0xA0
	case c >= 0xE1 && c <= 0xEF:
		need = 2
	case c == 0xF0:
		need, lo = 3, 0x90
	case c >= 0xF1 && c <= 0xF3:
		need = 3
	case c == 0xF4:
		need, hi = 3, 0x8F
	}
	n := 1
	for ; n <= need && n < len(b); n++ {
		if b[n] < lo || b[n] > hi {
			break
		}
		lo, hi = 0x80, 0xBF
	}
	return n
}
