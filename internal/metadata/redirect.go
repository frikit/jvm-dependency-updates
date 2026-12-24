package metadata

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"
)

// locationReader is how a tool's HTTP client reads the Location of a
// redirect, for the requests net/http follows (coursier's are followed
// one hop at a time: redirectTarget) (#161). Observed with Maven 3.8.8 and
// 3.10.3, Gradle 9.9.4, Ivy 2.6.0 over the JDK 21 and over HttpClient
// 4.5.14, and scala-cli 1.20.0 against a logging server.
type locationReader int

const (
	// locationGo is net/http's reading, for the tools not measured (bld,
	// Amper, Buck2) and for Please, which is written in Go: the first
	// Location field, resolved as RFC 3986 says.
	locationGo locationReader = iota
	// locationHTTPClient is Apache HttpClient 4.5's (Maven's transports,
	// Gradle, the Maven resolver of other tools, Ivy over HttpClient):
	// httpClientTarget.
	locationHTTPClient
	// locationURLConnection is the JDK's HttpURLConnection's (Ivy over the
	// JDK): urlConnectionTarget.
	locationURLConnection
	// locationJDK is the JDK's HttpClient's (JeKa's native engine, the
	// maven resolver of rules_jvm_external): jdkClientTarget (#176).
	locationJDK
)

// roundTripAsWritten sends req with its path as written when a redirect
// led Ivy over the JDK to its URL (locationCreds.written), as the JDK
// requests it (urlConnectionTarget); ok is false for any other request. The
// response names req's URL. net/http writes a URL's Opaque as the request
// target: as the path, or after the scheme and host for an HTTP proxy and
// for a path that starts with //, which it would read as a host (#176).
func (r routing) roundTripAsWritten(req *http.Request) (resp *http.Response, ok bool, err error) {
	u := req.URL
	l, _ := req.Context().Value(locationKey{}).(*locationCreds)
	if u.Opaque != "" || !l.written(u) {
		return nil, false, nil
	}
	v := *u
	v.Opaque = u.RawPath
	if strings.HasPrefix(v.Opaque, "//") || strings.EqualFold(u.Scheme, "http") && r.c.httpProxied(req) {
		v.Opaque = "//" + u.Host + u.RawPath
	}
	out := req.WithContext(req.Context())
	out.URL = &v
	resp, err = r.roundTrip(out)
	if resp != nil && resp.Request != nil {
		resp.Request = resp.Request.WithContext(resp.Request.Context())
		resp.Request.URL = u
	}
	return resp, true, err
}

// httpProxied reports whether req goes through a configured HTTP proxy,
// which gets the absolute URL. So does the host that a 305 from such a
// proxy names: the JDK repeats its request line there (observed with JDK 21
// and 25 against logging servers) (#176).
func (c *Client) httpProxied(req *http.Request) bool {
	p, err := c.settings.proxy(req)
	return err == nil && p != nil && (strings.EqualFold(p.Scheme, "http") || strings.EqualFold(p.Scheme, "https"))
}

// redirectTargets holds, for each redirect of a request that net/http
// follows, the URL the tool goes to (Client.readLocation), which
// CheckRedirect puts in the next request: net/http would resolve the
// Location itself, and remove the dot segments that Java keeps. For
// Apache HttpClient it also holds each URI a redirect of the request went
// to, as HttpClient compares them (RedirectLocations), and which redirect
// goes to one of them again. written is the Location as the answer has it,
// which Maven's redirect options compare (wire.resolverRedirect).
type redirectTargets struct {
	mu       sync.Mutex
	by       map[*http.Response]*url.URL
	written  map[*http.Response]string
	seen     map[string]bool
	circular map[*http.Response]bool
	// followed counts the redirects of the request. Apache HttpClient
	// answers a 401 inside the redirect it follows (RedirectExec), so for it
	// the count, and seen, go on in the requests that answer one
	// (Client.getOnce) (#221).
	followed int
}

type redirectTargetsKey struct{}

// put records to, the URL resp redirects to, the Location it was written
// as, and for Apache HttpClient its URI as HttpClient compares it (key;
// empty for the other clients).
func (t *redirectTargets) put(resp *http.Response, to *url.URL, written, key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.by == nil {
		t.by, t.seen, t.circular = map[*http.Response]*url.URL{}, map[string]bool{}, map[*http.Response]bool{}
		t.written = map[*http.Response]string{}
	}
	t.by[resp], t.written[resp] = to, written
	if key != "" {
		t.circular[resp] = t.seen[key]
		t.seen[key] = true
	}
}

// location returns the Location of resp as written.
func (t *redirectTargets) location(resp *http.Response) string {
	if t != nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		if loc, ok := t.written[resp]; ok {
			return loc
		}
	}
	return resp.Header.Get("Location")
}

// targetsOf returns the redirects of the request whose context is ctx, nil
// for none.
func targetsOf(ctx context.Context) *redirectTargets {
	t, _ := ctx.Value(redirectTargetsKey{}).(*redirectTargets)
	return t
}

// startAgain is ctx for a request that goes to the repository's own URL once
// more: it follows the same redirects again, which are neither circular nor
// more of them (#221).
func startAgain(ctx context.Context) context.Context {
	if targetsOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, redirectTargetsKey{}, &redirectTargets{})
}

// follow counts one more redirect and returns how many there are.
func (t *redirectTargets) follow() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.followed++
	return t.followed
}

// take returns the URL resp redirects to, and whether an earlier redirect
// of the request went there (Apache HttpClient only).
func (t *redirectTargets) take(resp *http.Response) (to *url.URL, circular bool) {
	if t == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	to, circular = t.by[resp], t.circular[resp]
	delete(t.by, resp)
	delete(t.circular, resp)
	return to, circular
}

// jdkClient says that the tool reads the repository with the JDK's
// HttpClient (Maven 4's JDK transport, JeKa's native engine,
// rules_jvm_external's maven resolver from 7.1), which counts its attempts
// for each request (jdkAttempts) (#153, #167).
func (w wire) jdkClient() bool { return w.location == locationJDK }

// jdkClientStops reports whether the JDK's HttpClient, which reads the
// Location of req's redirect for w (locationJDK), gives the tool the 3xx
// instead of following it: after 4 redirects (RedirectFilter's
// DEFAULT_MAX_REDIRECTS, 5, counts the one it does not follow), or one
// less than the limit of req's exchange (jdk.httpclient.redirects.retrylimit;
// jdkAttempts) (#153), and with
// Redirect.NORMAL from https to http (RedirectFilter in JDK 21 and 25;
// observed with JeKa 0.11.79 on JDK 21: HTTP 302 at the fifth request, 7
// requests with the limit at 8, also from jeka.cmd._append; with Maven
// 4.0.0-rc-5 on JDK 21; and with an HttpClient built as
// rules_jvm_external 7.3's HttpDownloader builds it, which follows https to
// http) (#139, #167, #176).
func jdkClientStops(w wire, req *http.Request, via []*http.Request) bool {
	if !w.jdkClient() {
		return false
	}
	limit := 5
	if ex, ok := req.Context().Value(jdkExchangeKey{}).(*jdkExchange); ok {
		limit = ex.limit
	}
	return len(via) >= limit || !w.locationAlways && strings.EqualFold(via[len(via)-1].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https")
}

// followedStatus reports whether net/http follows a redirect with status.
func followedStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// readLocation reads the Location of resp, the answer to req, as the tool's
// client does (locationReader), for a redirect that net/http follows: the
// Location net/http sees is the URL the tool goes to, userinfo and all, and
// that URL itself waits in req's redirectTargets for CheckRedirect. A
// Location that Apache HttpClient refuses (java.net.URI does not parse it)
// fails the request, without quoting it (#140).
func readLocation(r locationReader, req *http.Request, resp *http.Response) error {
	values := resp.Header.Values("Location")
	if r == locationGo || len(values) == 0 || !followedStatus(resp.StatusCode) {
		return nil
	}
	var to *url.URL
	var key string
	switch r {
	case locationHTTPClient:
		// HttpClient reads the first field (getFirstHeader).
		loc := values[0]
		if !javaURIParses(loc) {
			return errLocationUnparsable
		}
		var err error
		if to, key, err = httpClientTarget(req.URL, loc); err != nil {
			return err
		}
	case locationJDK:
		// The JDK's HttpClient reads the first (RedirectFilter), which
		// java.net.URI must parse (URI.create).
		loc := values[0]
		if !javaURIParses(loc) {
			return errLocationUnparsable
		}
		var err error
		if to, err = jdkClientTarget(req.URL, loc); err != nil {
			return err
		}
		if to == nil {
			// Not followed: the 3xx is the answer.
			resp.Header.Del("Location")
			return nil
		}
	case locationURLConnection:
		// HttpURLConnection reads the last (getHeaderField), against the
		// URL as it requested it.
		l, _ := req.Context().Value(locationKey{}).(*locationCreds)
		var err error
		if to, err = urlConnectionTarget(req.URL, values[len(values)-1], l.written(req.URL)); err != nil {
			return err
		}
		l.noteWritten(to)
	}
	resp.Header["Location"] = []string{to.String()}
	if t, ok := req.Context().Value(redirectTargetsKey{}).(*redirectTargets); ok {
		t.put(resp, to, values[0], key)
	}
	return nil
}

// httpClientTarget is the URL Apache HttpClient 4.5.14 goes to from u at
// Location loc (DefaultRedirectStrategy.getLocationURI, URIUtils.resolve
// and normalizeSyntax): the header's bytes read as ISO-8859-1; an empty
// Location is u itself (which HttpClient then refuses as a circular
// redirect: circularRedirect), one that starts with ? is u with that
// query; any other is resolved as java.net.URI resolves it, and the path
// of the result is decoded, each percent escape and byte as UTF-8 (a
// malformed one becomes U+FFFD), its dot segments removed (a .. at the
// root dropped) and encoded again as UTF-8. So `?t=x` goes to
// file?t=x, `/x/../a` to /a, and é written as UTF-8 to %C3%A9, a lone
// 0xE9 to %EF%BF%BD (observed with Maven 3.8.8 and 3.10.3, Gradle 9.9.4 and
// Ivy 2.6.0 over HttpClient 4.5.14); the request then goes without its
// empty path segments (withoutEmptySegments). The userinfo and query stay as
// written, each byte beyond US-ASCII percent-encoded as UTF-8 (javaASCII).
// key is that URI with its fragment, as HttpClient compares the URIs a
// request was redirected to: userinfo and fragment count, the case of the
// scheme and host does not (java.net.URI.equals).
func httpClientTarget(u *url.URL, loc string) (to *url.URL, key string, err error) {
	base := *u
	base.User, base.Fragment, base.RawFragment = nil, "", ""
	var resolved string
	switch {
	case loc == "":
		// u itself, written as any other target, so that its key compares
		// as java.net.URI does (the host's case aside).
		resolved = base.String()
	case strings.HasPrefix(loc, "?"):
		base.RawQuery, base.ForceQuery = "", false
		resolved = base.String() + loc
	default:
		resolved = javaURIResolve(base.String(), loc)
	}
	r := splitJavaURI(resolved)
	if !r.hasAuthority || r.opaque {
		return nil, "", errLocationUnparsable
	}
	// java.net.URI takes the userinfo up to the first @, so with another
	// @ the host HttpClient connects to is the rest, a.example@host, which
	// does not resolve (observed with Maven 3.10.3 and Ivy 2.6.0 over
	// HttpClient: UnknownHostException; Maven 3.8.8 and Gradle 9.9.4 fail
	// the transfer too, with no request to host) (#161).
	if strings.Count(r.authority, "@") > 1 {
		return nil, "", errLocationNoHost
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(r.scheme))
	b.WriteString("://")
	userinfo, host, hasUser := cutUserinfo(r.authority)
	if hasUser {
		b.WriteString(javaASCII(userinfo))
		b.WriteByte('@')
	}
	b.WriteString(strings.ToLower(host))
	origin, path := b.String(), httpClientPath(r.path)
	query := ""
	if r.hasQuery {
		query = "?" + javaASCII(r.query)
	}
	// The URI keeps its empty path segments, and so does the key; the
	// request goes without them (#176).
	if to, err = url.Parse(origin + withoutEmptySegments(path) + query); err != nil {
		return nil, "", errLocationUnparsable
	}
	key = origin + path + query
	if r.hasFragment {
		key += "#" + javaASCII(r.fragment)
	}
	return to, key, nil
}

// withoutEmptySegments is path, written by httpClientPath, as Apache
// HttpClient 4.5.14 requests it: rewriteURI (NORMALIZE, on every request)
// drops each empty segment but a last one, so /a//b goes as /a/b and /a//
// as /a/ (observed with Maven 3.8.8, 3.9.11 and 3.10.3, Gradle 9.9.4 and
// Ivy 2.6.0 over HttpClient against a logging server) (#176). The path of
// a repository URL has none left: every tool, and JoinPath, collapse
// them.
func withoutEmptySegments(path string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	out := segs[:0]
	for i, s := range segs {
		if s != "" || i == len(segs)-1 {
			out = append(out, s)
		}
	}
	return "/" + strings.Join(out, "/")
}

// jdkClientTarget is the URL the JDK's HttpClient goes to from u at
// Location loc, which java.net.URI parses (RedirectFilter in JDK 21 and
// 25): loc resolved as java.net.URI resolves it (javaURIResolve), so
// `?t=x` and an empty Location go to the directory of u, dot segments of a
// path that starts with / and empty segments stay, and the fragment is
// not sent; bytes beyond US-ASCII, each read as an ISO-8859-1 character,
// go percent-encoded as UTF-8 (javaASCII), the query's too. A target with
// no host fails the request, and so does an authority with more than one
// @; one whose scheme is not http or https is not followed (nil). Observed
// with the HttpClient of the JDK 21 against a logging server (#176).
func jdkClientTarget(u *url.URL, loc string) (*url.URL, error) {
	base := *u
	base.User, base.Fragment, base.RawFragment = nil, "", ""
	r := splitJavaURI(javaURIResolve(base.String(), loc))
	if !r.hasAuthority || r.opaque {
		return nil, errLocationUnparsable
	}
	if strings.Count(r.authority, "@") > 1 {
		return nil, errLocationNoHost
	}
	if s := strings.ToLower(r.scheme); s != "http" && s != "https" {
		return nil, nil
	}
	r.fragment, r.hasFragment = "", false
	to, err := url.Parse(javaASCII(r.String()))
	if err != nil || to.Hostname() == "" {
		return nil, errLocationUnparsable
	}
	return to, nil
}

// cutUserinfo splits authority at its first @, as java.net.URI takes the
// userinfo of a server-based authority.
func cutUserinfo(authority string) (userinfo, host string, ok bool) {
	i := strings.IndexByte(authority, '@')
	if i < 0 {
		return "", authority, false
	}
	return authority[:i], authority[i+1:], true
}

// httpClientPath is path as URIUtils.normalizeSyntax writes it: split at
// each slash, each segment decoded (URLEncodedUtils.urlDecode, UTF-8), .
// segments dropped, a .. segment removing the one before it if any, and
// joined with each segment encoded again (PATHSAFE, UTF-8); an empty path
// is /.
func httpClientPath(path string) string {
	var segs []string
	if path != "" {
		segs = strings.Split(strings.TrimPrefix(path, "/"), "/")
	}
	var out []string
	for _, s := range segs {
		switch d := httpClientDecode(s); d {
		case ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	var b strings.Builder
	for _, s := range out {
		b.WriteByte('/')
		for i := 0; i < len(s); i++ {
			if c := s[i]; jUnreserved(c) || strings.IndexByte(";:@&=+$,", c) >= 0 {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "%%%02X", c)
			}
		}
	}
	return b.String()
}

// httpClientDecode decodes s as URLEncodedUtils.urlDecode does with UTF-8:
// each percent escape a byte, each other character its low byte, the
// bytes then read as UTF-8 with each malformed sequence a U+FFFD.
func httpClientDecode(s string) string {
	var raw []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			raw = append(raw, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		raw = append(raw, s[i])
	}
	var b strings.Builder
	for len(raw) > 0 {
		r, n := utf8.DecodeRune(raw)
		if r == utf8.RuneError && n <= 1 {
			n = malformedLength(raw)
		}
		b.WriteRune(r)
		raw = raw[n:]
	}
	return b.String()
}

// urlConnectionTarget is the URL the JDK's HttpURLConnection goes to from
// u at Location loc (followRedirect in JDK 21): one with a scheme as
// written, any other resolved as java.net.URL resolves it against u
// (javaURLResolve), so an empty Location is u itself, `?t=x` goes to the
// directory of u with that query, and dot segments of a path that starts
// with / stay. The JDK requests the path and query as written, a space,
// |, ", {, }, ^, `, <, >, [ and ] unescaped and a percent escape as it is,
// and each byte beyond US-ASCII, read as an ISO-8859-1 character, as the
// UTF-8 of that character, unescaped (observed with Ivy 2.6.0 over the JDK
// 21 and 25, also with -Dfile.encoding=COMPAT) (#176): the URL has them
// so in its RawPath and RawQuery, which net/url's String and EscapedPath
// write percent-encoded as UTF-8, and routing requests them as written
// (routing.roundTripAsWritten). written says that u itself is such a target, whose
// path and query the JDK resolves loc against as written.
func urlConnectionTarget(u *url.URL, loc string, written bool) (*url.URL, error) {
	base := *u
	base.User, base.Fragment, base.RawFragment = nil, "", ""
	path, query := base.EscapedPath(), base.RawQuery
	if written {
		path, query = unLatin1Chars(base.RawPath), unLatin1Chars(base.RawQuery)
	}
	resolved := loc
	if _, ok := uriScheme(loc); !ok {
		resolved = javaURLResolvePath(&base, path, query, loc)
	} else if i := strings.IndexByte(resolved, '#'); i >= 0 {
		resolved = resolved[:i]
	}
	// java.net.URL takes an authority with more than one @ for one without
	// a host, where net/url takes the host after the last (observed with
	// Ivy 2.6.0 over the JDK 21: no request reaches that host) (#161).
	if _, rest, ok := strings.Cut(resolved, "://"); ok {
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			rest = rest[:i]
		}
		if strings.Count(rest, "@") > 1 {
			return nil, errLocationNoHost
		}
	}
	to, err := url.Parse(javaASCII(resolved))
	if err != nil {
		return nil, errLocationUnparsable
	}
	if w, err := url.Parse(latin1Chars(resolved)); err == nil && w.Path == to.Path {
		to.RawPath, to.RawQuery = w.RawPath, w.RawQuery
	}
	return to, nil
}

// unLatin1Chars undoes latin1Chars: each character of s up to U+00FF
// becomes that byte; any other stays as it is.
func unLatin1Chars(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r >= utf8.RuneSelf && r <= 0xFF && n > 1 {
			b.WriteByte(byte(r))
		} else {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// javaURI holds the components of a URI that java.net.URI parses, as
// written.
type javaURI struct {
	scheme, authority, path, query, fragment string
	hasScheme, hasAuthority, hasQuery        bool
	hasFragment, opaque                      bool
}

// splitJavaURI splits s, which java.net.URI parses (javaURIParses), into
// its components as java.net.URI.Parser does; an empty authority before a
// path is none.
func splitJavaURI(s string) javaURI {
	var r javaURI
	i := strings.IndexAny(s, "/?#:")
	if i > 0 && s[i] == ':' {
		r.scheme, r.hasScheme = s[:i], true
		s = s[i+1:]
		if !strings.HasPrefix(s, "/") {
			r.opaque = true
		}
	}
	if f := strings.IndexByte(s, '#'); f >= 0 {
		r.fragment, r.hasFragment = s[f+1:], true
		s = s[:f]
	}
	if r.opaque {
		r.path = s
		return r
	}
	if rest, ok := strings.CutPrefix(s, "//"); ok {
		q := len(rest)
		if j := strings.IndexAny(rest, "/?"); j >= 0 {
			q = j
		}
		if q > 0 {
			r.authority, r.hasAuthority = rest[:q], true
		}
		s = rest[q:]
	}
	if q := strings.IndexByte(s, '?'); q >= 0 {
		r.query, r.hasQuery = s[q+1:], true
		s = s[:q]
	}
	r.path = s
	return r
}

// String puts r together again as java.net.URI's toString does.
func (r javaURI) String() string {
	var b strings.Builder
	if r.hasScheme {
		b.WriteString(r.scheme)
		b.WriteByte(':')
	}
	if r.opaque {
		b.WriteString(r.path)
	} else {
		if r.hasAuthority {
			b.WriteString("//")
			b.WriteString(r.authority)
		}
		b.WriteString(r.path)
		if r.hasQuery {
			b.WriteByte('?')
			b.WriteString(r.query)
		}
	}
	if r.hasFragment {
		b.WriteByte('#')
		b.WriteString(r.fragment)
	}
	return b.String()
}

// javaURIResolve resolves ref against base as java.net.URI's resolve does
// (RFC 2396; JDK 21 and 25): a ref with a scheme as it is, an empty one
// to the directory of base (not base itself), one that starts with ? to
// the directory of base with that query, a path that starts with / as
// written, dot segments and all, and a relative path normalized, a .. at
// the root kept (javaNormalize). Both are written as java.net.URI parses
// them (javaURIParses); so is the result. Observed with scala-cli 1.20.0
// against a logging server (#161).
func javaURIResolve(base, ref string) string {
	b, c := splitJavaURI(base), splitJavaURI(ref)
	if c.opaque || b.opaque {
		return ref
	}
	if !c.hasScheme && !c.hasAuthority && c.path == "" && c.hasFragment && !c.hasQuery {
		b.fragment, b.hasFragment = c.fragment, true
		return b.String()
	}
	if c.hasScheme {
		return ref
	}
	r := javaURI{scheme: b.scheme, hasScheme: b.hasScheme, query: c.query, hasQuery: c.hasQuery, fragment: c.fragment, hasFragment: c.hasFragment}
	switch {
	case c.hasAuthority:
		r.authority, r.hasAuthority, r.path = c.authority, true, c.path
	case strings.HasPrefix(c.path, "/"):
		r.authority, r.hasAuthority, r.path = b.authority, b.hasAuthority, c.path
	default:
		r.authority, r.hasAuthority = b.authority, b.hasAuthority
		r.path = javaResolvePath(b.path, c.path, b.hasScheme)
	}
	return r.String()
}

// javaResolvePath is java.net.URI.resolvePath: child after the last slash
// of base, normalized.
func javaResolvePath(base, child string, absolute bool) string {
	i := strings.LastIndexByte(base, '/')
	path := ""
	switch {
	case child == "":
		if i >= 0 {
			path = base[:i+1]
		}
	case i >= 0 || !absolute:
		path = base[:i+1] + child
	default:
		path = "/" + child
	}
	return javaNormalize(path)
}

// javaNormalize is java.net.URI.normalize(String), ported as written:
// redundant slashes and . segments removed, each .. removed with the
// segment before it unless that is a .. too, so a .. at the root stays; a
// trailing slash kept.
func javaNormalize(ps string) string {
	ns := javaNeedsNormalization(ps)
	if ns < 0 {
		return ps
	}
	path := []byte(ps)
	segs := make([]int, ns)
	javaSplit(path, segs)
	javaRemoveDots(path, segs)
	javaMaybeAddLeadingDot(path, segs)
	return string(path[:javaJoin(path, segs)])
}

// javaNeedsNormalization is java.net.URI.needsNormalization: -1 when ps
// is normal, else its number of segments.
func javaNeedsNormalization(ps string) int {
	normal := true
	ns := 0
	end := len(ps) - 1
	p := 0
	for p <= end && ps[p] == '/' {
		p++
	}
	if p > 1 {
		normal = false
	}
	for p <= end {
		if ps[p] == '.' && (p == end || ps[p+1] == '/' || ps[p+1] == '.' && (p+1 == end || ps[p+2] == '/')) {
			normal = false
		}
		ns++
		for p <= end {
			c := ps[p]
			p++
			if c != '/' {
				continue
			}
			for p <= end && ps[p] == '/' {
				normal = false
				p++
			}
			break
		}
	}
	if normal {
		return -1
	}
	return ns
}

// javaSplit is java.net.URI.split: slashes become 0, segs the start of
// each segment.
func javaSplit(path []byte, segs []int) {
	end := len(path) - 1
	p, i := 0, 0
	for p <= end && path[p] == '/' {
		path[p] = 0
		p++
	}
	for p <= end {
		segs[i] = p
		i++
		p++
		for p <= end {
			c := path[p]
			p++
			if c != '/' {
				continue
			}
			path[p-1] = 0
			for p <= end && path[p] == '/' {
				path[p] = 0
				p++
			}
			break
		}
	}
}

// javaJoin is java.net.URI.join: the segments not removed (-1), with the
// slashes between them, written to the start of path; it returns their
// length.
func javaJoin(path []byte, segs []int) int {
	end := len(path) - 1
	p := 0
	if path[p] == 0 {
		path[p] = '/'
		p++
	}
	for _, q := range segs {
		if q == -1 {
			continue
		}
		if p == q {
			for p <= end && path[p] != 0 {
				p++
			}
			if p <= end {
				path[p] = '/'
				p++
			}
		} else {
			for q <= end && path[q] != 0 {
				path[p] = path[q]
				p++
				q++
			}
			if q <= end {
				path[p] = '/'
				p++
			}
		}
	}
	return p
}

// javaRemoveDots is java.net.URI.removeDots.
func javaRemoveDots(path []byte, segs []int) {
	ns := len(segs)
	end := len(path) - 1
	for i := 0; i < ns; i++ {
		dots := 0
		for {
			p := segs[i]
			if p >= 0 && path[p] == '.' {
				if p == end || path[p+1] == 0 {
					dots = 1
					break
				}
				if path[p+1] == '.' && (p+1 == end || path[p+2] == 0) {
					dots = 2
					break
				}
			}
			i++
			if i >= ns {
				break
			}
		}
		if i > ns || dots == 0 {
			break
		}
		if dots == 1 {
			segs[i] = -1
			continue
		}
		j := i - 1
		for j >= 0 && segs[j] == -1 {
			j--
		}
		if j >= 0 {
			q := segs[j]
			if !(path[q] == '.' && path[q+1] == '.' && path[q+2] == 0) {
				segs[i] = -1
				segs[j] = -1
			}
		}
	}
}

// javaMaybeAddLeadingDot is java.net.URI.maybeAddLeadingDot: a relative
// path whose first segment would read as a scheme gets a . segment.
func javaMaybeAddLeadingDot(path []byte, segs []int) {
	if path[0] == 0 {
		return
	}
	ns := len(segs)
	f := 0
	for f < ns && segs[f] < 0 {
		f++
	}
	if f >= ns || f == 0 {
		return
	}
	p := segs[f]
	for p < len(path) && path[p] != ':' && path[p] != 0 {
		p++
	}
	if p >= len(path) || path[p] == 0 {
		return
	}
	path[0] = '.'
	path[1] = 0
	segs[0] = 0
}

// javaURLResolve resolves spec, a URL without a scheme, against base as
// java.net.URL(URL, String) does (URLStreamHandler.parseURL, JDK 21): an
// empty spec is base itself, query and all; one that starts with ? is the
// directory of base with that query; a path that starts with / stays as
// written; a relative path is put after the last slash of base, and only
// then are /./ and segment/../ removed, a /../ at the root kept.
func javaURLResolve(base *url.URL, spec string) string {
	return javaURLResolvePath(base, base.EscapedPath(), base.RawQuery, spec)
}

// javaURLResolvePath is javaURLResolve with path and query as the path and
// query of base.
func javaURLResolvePath(base *url.URL, path, query, spec string) string {
	spec = strings.TrimFunc(spec, func(r rune) bool { return r <= ' ' })
	if i := strings.IndexByte(spec, '#'); i >= 0 {
		spec = spec[:i]
	}
	authority := base.Host
	hasQuery := query != "" || base.ForceQuery
	assemble := func() string {
		s := base.Scheme + "://" + authority + path
		if hasQuery {
			s += "?" + query
		}
		return s
	}
	if spec == "" {
		return assemble()
	}
	query, hasQuery = "", false
	queryOnly := false
	if q := strings.IndexByte(spec, '?'); q >= 0 {
		queryOnly = q == 0
		query, hasQuery = spec[q+1:], true
		spec = spec[:q]
	}
	start, limit := 0, len(spec)
	if !strings.HasPrefix(spec, "////") && strings.HasPrefix(spec, "//") {
		start = 2
		i := strings.IndexByte(spec[start:], '/')
		if i < 0 {
			i = limit
		} else {
			i += start
		}
		authority = spec[start:i]
		start = i
		if authority != "" {
			path = ""
		}
	}
	isRelPath := false
	switch {
	case start < limit:
		specStr := spec[start:limit]
		switch {
		case spec[start] == '/':
			path = specStr
		case path != "":
			isRelPath = true
			if ind := strings.LastIndexByte(path, '/'); ind < 0 {
				path = "/" + specStr
			} else {
				path = path[:ind+1] + specStr
			}
		default:
			path = "/" + specStr
		}
	case queryOnly:
		if ind := strings.LastIndexByte(path, '/'); ind < 0 {
			path = "/"
		} else {
			path = path[:ind+1]
		}
	}
	if isRelPath {
		path = javaURLDots(path)
	}
	return assemble()
}

// javaURLDots removes the dot segments of a relative path put after its
// base, as URLStreamHandler.parseURL does (JDK 21), quirks and all.
func javaURLDots(path string) string {
	for {
		i := strings.Index(path, "/./")
		if i < 0 {
			break
		}
		path = path[:i] + path[i+2:]
	}
	for i := 0; ; {
		j := strings.Index(path[i:], "/../")
		if j < 0 {
			break
		}
		i += j
		if i > 0 {
			if limit := strings.LastIndexByte(path[:i], '/'); limit >= 0 {
				// path.indexOf("/../", limit) != 0
				if k := strings.Index(path[limit:], "/../"); k < 0 || limit+k != 0 {
					path = path[:limit] + path[i+3:]
					i = 0
					continue
				}
			}
		}
		i += 3
	}
	for strings.HasSuffix(path, "/..") {
		i := strings.Index(path, "/..")
		if i <= 0 {
			break
		}
		limit := strings.LastIndexByte(path[:i], '/')
		if limit < 0 {
			break
		}
		path = path[:limit+1]
	}
	if strings.HasPrefix(path, "./") && len(path) > 2 {
		path = path[2:]
	}
	if strings.HasSuffix(path, "/.") {
		path = path[:len(path)-1]
	}
	return path
}
