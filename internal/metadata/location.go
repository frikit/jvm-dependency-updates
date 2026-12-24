package metadata

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/model"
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
// HttpURLConnection, and scala-cli 1.20.0). A lookup's own, or the
// repository's for the build when the tool keeps it there
// (locationKeep) (#161).
type locationCreds struct {
	mu sync.Mutex
	by map[string]server
	// kept, when set, is the repository's store below this lookup's own, of
	// which own, the repository's scheme, host and port, is not read:
	// Gradle with a user and password in the repository's URL, which
	// HttpClient puts there again at each request (ProtocolExec), so that
	// they answer a 401 there after a redirect without userinfo (observed
	// with 9.9.4) (#226).
	kept *locationCreds
	own  string
	// preempted holds what went at once to each scheme, host and port
	// (locationKeep's cachedForBuild and cachedForRepository).
	preempted map[string]server
	// ownFromCache is the scheme, host and port the repository's own Basic
	// credentials went to from Maven's AuthCache (noteOwnSent), if any.
	ownFromCache string
	// asWritten holds the URLs a redirect led Ivy over the JDK to whose
	// path the JDK requests as written (urlConnectionTarget), by writtenKey
	// (#176).
	asWritten map[string]bool
}

// writtenKey is u with its path and query as written.
func writtenKey(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + u.Host + u.RawPath + "?" + u.RawQuery
}

// noteWritten records to, a redirect's target, when the JDK requests its
// path as written, unlike net/url (urlConnectionTarget).
func (l *locationCreds) noteWritten(to *url.URL) {
	if l == nil || to.RawPath == "" || to.RawPath == to.EscapedPath() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.asWritten == nil {
		l.asWritten = map[string]bool{}
	}
	l.asWritten[writtenKey(to)] = true
}

// written reports whether a redirect led Ivy over the JDK to u, whose
// path it requests as written (noteWritten).
func (l *locationCreds) written(u *url.URL) bool {
	if l == nil || u.RawPath == "" || u.RawPath == u.EscapedPath() {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asWritten[writtenKey(u)]
}

// add records the userinfo of loc, the Location that led to to, if it
// has any, and returns it.
func (l *locationCreds) add(to *url.URL, loc string) (server, bool) {
	cred, ok := locationUserinfo(to, loc)
	if !ok {
		return server{}, false
	}
	if l.kept != nil {
		l.kept.add(to, loc)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.by == nil {
		l.by = map[string]server{}
	}
	l.by[originKey(to)] = cred
	return cred, true
}

// locationKeep is how long a tool keeps what a Location's userinfo gave
// beyond the lookup that met it, within one build (#161). Observed with
// Maven 3.8.8, 3.9.11 and 3.10.3 and Gradle 9.9.4 against a logging
// server, each lookup a redirect to another host with userinfo there.
type locationKeep int

const (
	// keptForLookup: nothing (Maven 3.8 over Wagon, Ivy, tools not
	// measured): each lookup waits for its own 401.
	keptForLookup locationKeep = iota
	// keptForRepository: Gradle's HttpClient keeps the userinfo in its
	// credentials provider, one per repository, for the build: any later
	// Basic 401 from that scheme, host and port to a request of the
	// repository that sent no Authorization is answered with it, a
	// redirect without userinfo or a request to the repository itself
	// included; it never goes before the 401.
	keptForRepository
	// cachedForBuild and cachedForRepository: Maven's native transport
	// caches Basic authentication for a scheme, host and port once
	// credentials there were accepted (an answer other than 401;
	// HttpClient's AuthCache), for the whole build in 3.9, and in 4 before
	// rc-6 (nativeByHost), and per repository in 3.10 and 4, which forget it
	// when they get a 401; the others do not (#221, #226). A later
	// redirect whose Location has userinfo for it sends that userinfo with
	// the first request; the userinfo itself is not kept, so a Location
	// without one gets nothing there.
	cachedForBuild
	cachedForRepository
)

// locationsFor returns the userinfo store of a lookup of repo: the
// repository's for the build when the tool keeps it there
// (keptForRepository), else the lookup's own.
func (c *Client) locationsFor(w wire, repo model.Repository) *locationCreds {
	if w.locationKept != keptForRepository {
		return &locationCreds{}
	}
	c.locMu.Lock()
	defer c.locMu.Unlock()
	if c.locKept == nil {
		c.locKept = map[repoID]*locationCreds{}
	}
	// A repository's ID is optional: its URL tells two apart (repoKey).
	k := repoKey(repo)
	l, ok := c.locKept[k]
	if !ok {
		l = &locationCreds{}
		c.locKept[k] = l
	}
	return l
}

// cacheKey is the key of u's scheme, host and port in the cache of
// accepted Location credentials (cachedForBuild, cachedForRepository), ""
// when the tool has none.
func cacheKey(w wire, repo model.Repository, u *url.URL) string {
	switch w.locationKept {
	case cachedForBuild:
		return "\x00" + originKey(u)
	case cachedForRepository:
		return fmt.Sprintf("%v\x00%s", repoKey(repo), originKey(u))
	}
	return ""
}

// noteLocationAuth records the answer to a Location's userinfo sent to u:
// accepted when it is not a 401, else forgotten, but by Maven 3.9, whose
// AuthSchemePool keeps the host for the build (observed with 3.9.11; from
// the source of resolver 1.9.24) (#221).
func (c *Client) noteLocationAuth(w wire, repo model.Repository, u *url.URL, status int) {
	k := cacheKey(w, repo, u)
	if k == "" {
		return
	}
	c.locMu.Lock()
	defer c.locMu.Unlock()
	if status == http.StatusUnauthorized {
		if w.locationKept != cachedForBuild {
			delete(c.locAccepted, k)
		}
		return
	}
	if c.locAccepted == nil {
		c.locAccepted = map[string]bool{}
	}
	c.locAccepted[k] = true
}

// preemptLocation puts the userinfo cred of a redirect's Location on req,
// the request the redirect leads to, when the tool sends it at once there
// (cachedForBuild, cachedForRepository, Wagon's usePreemptive) and req carries no Authorization
// yet, or carries the repository's own credentials that went at once from
// the cache to that host (ownFromCache): Apache HttpClient puts the
// Location's userinfo in place of them for that host, and picks
// credentials again for a request that did not answer a challenge (#176).
// An Authorization header the repository configures stays (noteOwnSent).
func (c *Client) preemptLocation(req *http.Request, w wire, cred server) error {
	repo, _ := req.Context().Value(repoCtxKey{}).(model.Repository)
	k := cacheKey(w, repo, req.URL)
	l, _ := req.Context().Value(locationKey{}).(*locationCreds)
	if req.Header.Get("Authorization") != "" && !l.ownCached(req.URL) {
		return nil
	}
	c.locMu.Lock()
	accepted := c.locAccepted[k]
	c.locMu.Unlock()
	if !accepted && !l.ownCached(req.URL) {
		return nil
	}
	cred = asLocationCredentials(w, cred)
	// Masked in all output, as sendOnce masks what it sends.
	redact.Credentials(cred.Username, cred.Password)
	if err := c.sendPreempted(req, w, cred); err != nil {
		return err
	}
	if l != nil {
		l.mu.Lock()
		if l.preempted == nil {
			l.preempted = map[string]server{}
		}
		l.preempted[originKey(req.URL)] = cred
		l.mu.Unlock()
	}
	return nil
}

// sendPreempted puts cred, a Location's userinfo, on req in place of the
// Authorization it carries.
func (c *Client) sendPreempted(req *http.Request, w wire, cred server) error {
	req.Header.Del("Authorization")
	if err := w.authorize(req, cred, c.http2(req.URL)); err != nil {
		return err
	}
	markSent(req.Context())
	return nil
}

// keepPreempted puts on req, a redirect without userinfo, the Location's
// userinfo that went at once to its scheme, host and port earlier in the
// chain (preemptLocation), in place of the repository's own credentials
// net/http copies from the first request, or of none on another host than
// the first request's: HttpClient's credentials
// provider holds that userinfo for the host now, and the AuthCache sends
// it (observed with Maven 3.9.11 and 3.10.3: own credentials, the
// Location's userinfo at once on a redirect to the same host, and again
// on the next redirect there without one) (#176).
func (c *Client) keepPreempted(req *http.Request, w wire) error {
	l, _ := req.Context().Value(locationKey{}).(*locationCreds)
	if l == nil {
		return nil
	}
	l.mu.Lock()
	cred, ok := l.preempted[originKey(req.URL)]
	l.mu.Unlock()
	if !ok {
		return nil
	}
	return c.sendPreempted(req, w, cred)
}

// noteOwnSent records, when the repository's own Basic credentials cred
// go with the first request to u (not held), that Maven's native
// transport sends them so from its AuthCache, without waiting for a 401:
// because the cache holds u's host (cachedForBuild, cachedForRepository),
// or because preemptiveAuth puts it there (observed with Maven 3.9.11 and
// 3.10.3) (#176), or because they answered an earlier 401 there (answered)
// in Maven 3.9 (observed with 3.9.11). Maven 3.10 too sends them at once
// after such a 401, but asks for each file's checksum with the userinfo of
// the Location that led to the file, and forgets the host when the
// repository refuses it; jvmup asks for no checksum, and lets them go first
// on the redirect, the userinfo after a 401 there (observed with 3.10.3)
// (#187), JVMUP_REPO_<ID>_* too (#221). An Authorization header of the
// repository's own goes in their place, and HttpClient leaves it.
func (c *Client) noteOwnSent(w wire, repo model.Repository, u *url.URL, cred server, l *locationCreds, answered bool) {
	k := cacheKey(w, repo, u)
	// Wagon with usePreemptive puts the host in the AuthCache of each
	// request (observed with Maven 3.8.8, and 3.9.11 over Wagon) (#221).
	wagon := w.wagonAuth && cred.wagonPreemptive()
	if k == "" && !wagon || cred.Username == "" || cred.held() || l == nil || cred.headerAuthorization() ||
		w.locationKept != cachedForBuild && !w.preemptiveAuth && !wagon {
		return
	}
	if w.preemptiveAuth {
		// The host goes in the cache with the request.
		c.noteLocationAuth(w, repo, u, http.StatusOK)
	}
	c.locMu.Lock()
	cached := c.locAccepted[k]
	c.locMu.Unlock()
	if cached || answered || wagon {
		l.mu.Lock()
		l.ownFromCache = originKey(u)
		l.mu.Unlock()
	}
}

// headerAuthorization reports whether c's headers set Authorization.
func (c server) headerAuthorization() bool {
	for name := range c.headers {
		if strings.EqualFold(name, "Authorization") {
			return true
		}
	}
	return false
}

// ownCached reports whether the repository's own credentials went to u's
// scheme, host and port from the AuthCache (noteOwnSent).
func (l *locationCreds) ownCached(u *url.URL) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ownFromCache != "" && l.ownFromCache == originKey(u)
}

// noteOwnAnswered records a 401 in resp, the answer to a request of u, to
// the repository's own Basic credentials cred when they went at once from
// Maven's AuthCache (noteOwnSent): Maven 3.10 forgets the host (#176), 3.9
// does not (observed with 3.9.11) (#221).
// Credentials Maven does not know (JVMUP_REPO_<ID>_*) go with the first
// request, and fill nothing: jvmup cannot tell whether the repository would
// have asked.
func (c *Client) noteOwnAnswered(w wire, repo model.Repository, u *url.URL, cred server, resp *http.Response, l *locationCreds) {
	if cred.Username == "" || cred.held() || resp == nil || !l.ownCached(u) {
		return
	}
	if at := effectiveURL(resp, u); resp.StatusCode == http.StatusUnauthorized && sameOrigin(at, u) &&
		resp.Request != nil && resp.Request.Header.Get("Authorization") != "" {
		c.noteLocationAuth(w, repo, u, http.StatusUnauthorized)
	}
}

// preemptedFor returns what went at once to the URL that answered resp,
// a response to u, and that URL, when the request sent it.
func (l *locationCreds) preemptedFor(resp *http.Response, u *url.URL) (server, *url.URL, bool) {
	if resp.Request == nil || resp.Request.Header.Get("Authorization") == "" {
		return server{}, nil, false
	}
	at := effectiveURL(resp, u)
	l.mu.Lock()
	defer l.mu.Unlock()
	cred, ok := l.preempted[originKey(at)]
	return cred, at, ok
}

// asLocationCredentials is cred, a Location's userinfo, as w sends it: a
// password without a user as :password.
func asLocationCredentials(w wire, cred server) server {
	if cred.Username == "" {
		cred.extraAuthorization = w.basicAuth("", cred.Password)
	}
	return cred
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
	if !ok && l.kept != nil && originKey(u) != l.own {
		return l.kept.forURL(u)
	}
	return cred, ok
}

// locationChallenge returns the userinfo a redirect's Location named for
// the URL that answered resp, a response to u, and that URL, when the
// tool sends it now: resp is a 401 to a request that sent no
// Authorization, and a field of its WWW-Authenticate starts with Basic, as
// Apache HttpClient reads the challenges (httpClientChallenges; it reads
// only the first scheme of each field). A Location with a password and no
// user goes as :password (UsernamePasswordCredentials keeps the empty
// user; not measured). With own, the request may have carried the
// repository's own credentials, which stayed on the redirect: the tool
// answers the 401 to them with the userinfo (wire.locationAfterOwn),
// but not one to a Location's userinfo that went at once.
func locationChallenge(w wire, resp *http.Response, u *url.URL, l *locationCreds, own bool) (server, *url.URL, bool) {
	if !w.locationAfterBasic || resp.StatusCode != http.StatusUnauthorized || resp.Request == nil {
		return server{}, nil, false
	}
	if _, _, preempted := l.preemptedFor(resp, u); resp.Request.Header.Get("Authorization") != "" && (!own || preempted) {
		return server{}, nil, false
	}
	if _, ok := httpClientChallenges(resp.Header.Values("WWW-Authenticate"))["basic"]; !ok {
		return server{}, nil, false
	}
	at := effectiveURL(resp, u)
	cred, ok := l.forURL(at)
	if !ok {
		return server{}, nil, false
	}
	return asLocationCredentials(w, cred), at, true
}

// forget drops the userinfo a Location named for u's scheme, host and port.
func (l *locationCreds) forget(u *url.URL) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.by, originKey(u))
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
