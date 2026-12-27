// Package metadata reads version indexes from Maven-layout repositories.
package metadata

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

type Options struct {
	Concurrency int
	Timeout     time.Duration
	HomeDir     string // Defaults to the user's home directory.
	// Tool is the build tool the model came from; "gradle" makes Gradle
	// properties a credentials source.
	Tool string
	// ToolVersion is the build tool's version, if known; whether sbt uses
	// settings.xml mirrors and how Maven splits .mvn/maven.config depend
	// on it.
	ToolVersion string
	// ProjectDir is the build root, whose gradle.properties Gradle reads.
	ProjectDir string
	// Build is what the build tool resolved (model.Project.Build), or nil.
	// Its credentials win over every file jvmup reads itself; JVMUP_REPO_*
	// still wins over them.
	Build *model.BuildConfig
	// BazelResolver, CoursierVersion, RulesJVMExternal and JekaEngine are
	// the model's (model.Project.BazelResolver, CoursierVersion,
	// RulesJVMExternal and JekaEngine), "" when not known. Build's
	// RulesJVMExternal wins when it has one.
	BazelResolver, CoursierVersion, RulesJVMExternal, JekaEngine string
	// Stop is the model's (model.Project.Stop): why the build tool stops
	// before it resolves anything, "" when it does not. Build's Stop wins
	// when it has one. Every lookup then fails with it.
	Stop string
}

// Error describes a failed repository lookup. StatusCode is zero for local,
// configuration, transport and decoding failures. Error messages omit URLs.
type Error struct {
	StatusCode int
	// Mirror is the ID (or host) of the settings.xml mirror that was asked
	// instead of the repository; empty when no mirror applied.
	Mirror  string
	message string
	cause   error
}

func (e *Error) Error() string { return e.message }

func (e *Error) Unwrap() error { return e.cause }

type key struct {
	repo            repoID
	group, artifact string
	// declared is false for a mirror that stands in for the declared
	// repository: it has none of the declared repository's URL
	// credentials (settings.urlUserinfo).
	declared bool
	// scope is the repository's credential scope (settings.scope).
	scope credScope
	// tracked is true for a lookup that records whether its last request
	// sent credentials (Versions, #53), which a lookup that does not
	// cannot answer for.
	tracked bool
}

type lookup struct {
	done     chan struct{}
	versions []string
	err      error
	canceled bool
}

// Client shares successful lookups and bounds concurrent reads. Its zero value
// uses the default settings. A client must not be copied after first use.
type Client struct {
	opts     Options
	once     sync.Once
	settings settings
	initErr  error
	slots    chan struct{}
	http     http.Client
	mu       sync.Mutex
	lookups  map[key]*lookup
	poms     map[pomKey]*pomCall
	// wire is how the build tool encodes credentials.
	wire wire
	// h1 holds the scheme://host of repositories that answered over
	// HTTP/1.1, where the JDK's HttpClient sends header values as
	// US-ASCII.
	h1 sync.Map
	// proxyAsked holds the repository ID and proxy host pairs whose proxy
	// took the credentials it asked for (challengeOnce), each with the
	// charset they went in (a *proxyKept), in one entry so that a request
	// never sees one without the other (routing.roundTrip's settle).
	proxyAsked sync.Map
	// socksTransports holds a transport per SOCKS proxy (routing.transport).
	socksTransports sync.Map
	// basicAnswered holds the repositories (by ID and URL) whose 401 the
	// credentials held back for them answered, for a tool that keeps the
	// answer (getOnce).
	basicAnswered sync.Map
	// met holds the warnings the lookups met, once each (Warnings).
	met sync.Map
	// held404 and heldReads are what repositories answered requests
	// without credentials held for a challenge (heldAnswered).
	held404, heldReads sync.Map
	// rjeMissed holds, per repository and status, the warning for an
	// answer rules_jvm_external's maven resolver takes as not found
	// (rjeNotFound).
	rjeMissed sync.Map
	// tlsConfig, when set (by tests), replaces the default TLS settings.
	tlsConfig *tls.Config
	// useProxy sends the requests that follow a 305 (newUseProxyTransport).
	useProxy *http.Transport
	// retry repeats requests the build tool's coursier repeats; nil for
	// none.
	retry *retrier
	// retryScalafmt repeats the requests of sbt-scalafmt's
	// scalafmt-dynamic, as its own coursier does (scalafmtRetrier).
	retryScalafmt *retrier
	// bazel holds a client for each other resolver of a Bazel build whose
	// repositories use different resolvers (model.BuildConfig's
	// BazelResolvers): its repositories are looked up as their resolver
	// does, with its proxies, mirrors, credentials and encoding.
	bazel map[string]*Client
	// mixed holds the settings of each rules_jvm_external resolver, for
	// repositories that installs with different resolvers share
	// (mixedRoutes).
	mixedOnce sync.Once
	mixed     []mixedResolver
	// locKept holds the userinfo of redirects' Locations by repository
	// (repoKey), and locAccepted the scopes and hosts where one was
	// accepted, for the tools that keep them through the build
	// (locationKeep).
	locMu       sync.Mutex
	locKept     map[repoID]*locationCreds
	locAccepted map[string]bool
}

type mixedResolver struct {
	s   settings
	err error
}

func NewClient(opts Options) *Client { return &Client{opts: opts} }

// mixedRoutes says why a repository that installs with different
// resolvers share is not looked up, nil when it is: jvmup looks it up once,
// with one resolver's proxies, so only when every resolver takes the same
// route to it (the model does not say which resolvers share it).
func (c *Client) mixedRoutes(repo model.Repository) error {
	if c.opts.Tool != "bazel" || c.opts.Build == nil || c.opts.Build.BazelResolvers[repo.ID] != model.BazelMixedResolvers {
		return nil
	}
	u, err := url.Parse(repo.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return nil
	}
	c.mixedOnce.Do(func() {
		for _, r := range []string{"coursier", "maven", "gradle"} {
			opts := c.opts
			build := *opts.Build
			build.BazelResolvers = nil
			opts.Build, opts.BazelResolver = &build, r
			s, err := readSettings(opts)
			c.mixed = append(c.mixed, mixedResolver{s, err})
		}
	})
	describe := func(m mixedResolver) string {
		if m.err != nil {
			return "error"
		}
		rt, err := m.s.routeVia(u, repo)
		if err != nil {
			return "error"
		}
		host := func(d *proxyDef) string {
			if d == nil {
				return ""
			}
			return d.scheme + "://" + d.proxy.Host
		}
		return host(rt.http) + " " + host(rt.socks)
	}
	first := describe(c.mixed[0])
	for _, m := range c.mixed[1:] {
		if describe(m) != first {
			return errors.New("installs with different resolvers share this repository, and rules_jvm_external's resolvers take different proxies to it; " +
				"jvmup looks it up once, so it leaves it unchecked")
		}
	}
	return nil
}

func (c *Client) init() {
	n := c.opts.Concurrency
	if n <= 0 {
		n = 16
	}
	c.slots = make(chan struct{}, n)
	c.lookups = make(map[key]*lookup)
	var wo wireOptions
	c.http.Timeout = c.opts.Timeout
	if c.http.Timeout <= 0 {
		c.http.Timeout = 20 * time.Second
	}
	// The proxies are chosen per request, once the settings are read: the
	// route goes in the request's context, for the Proxy function (an HTTP
	// proxy) and DialContext (a SOCKS proxy).
	t := http.DefaultTransport.(*http.Transport).Clone()
	if c.tlsConfig != nil {
		t.TLSClientConfig = c.tlsConfig
	}
	t.Proxy = func(req *http.Request) (*url.URL, error) { return c.settings.proxy(req) }
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return c.settings.dial(ctx, dialer, network, addr)
	}
	// The proxy's credentials go as the build tool encodes them, never as
	// net/http would put the proxy URL's userinfo (UTF-8).
	t.GetProxyConnectHeader = func(ctx context.Context, _ *url.URL, _ string) (http.Header, error) {
		cs, _ := ctx.Value(connectKey{}).(connectState)
		if cs.mode == connectWithheld {
			return nil, nil
		}
		if v := c.proxyAuthorization(ctx, cs.utf8); v != "" {
			return http.Header{"Proxy-Authorization": {v}}, nil
		}
		return nil, nil
	}
	// It runs where the connection is dialled, which may outlive the
	// request: what it found goes back in the error, never into shared
	// state.
	t.OnProxyConnectResponse = func(ctx context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
		cs, tracked := ctx.Value(connectKey{}).(connectState)
		if tracked {
			cs.answered.Store(true)
		}
		if tracked && resp.StatusCode == http.StatusProxyAuthRequired {
			_, text, _ := strings.Cut(resp.Status, " ")
			ch := resp.Header.Values("Proxy-Authenticate")
			rt, _ := ctx.Value(routeKey{}).(route)
			w := c.requestWire(ctx).forProxy(rt.http)
			return &proxyChallengeError{text: text, challenges: ch, sent: cs.mode == connectSent, basic: w.asksForBasic(ch, false),
				utf8: w.proxyAsksUTF8(ch, false), why: w.unsentProxyScheme(ch, cs.mode == connectSent)}
		}
		if _, text, ok := strings.Cut(resp.Status, " "); tracked && resp.StatusCode != http.StatusOK && ok {
			// The proxy took the credentials and refused the tunnel: the
			// error net/http gives, marked as an answer (roundTrip).
			return &proxyRefusedError{text}
		}
		return nil
	}
	c.useProxy = newUseProxyTransport(t, c.httpProxied)
	c.http.Transport = routing{c, t}
	c.http.CheckRedirect = func(req *http.Request, via []*http.Request) (err error) {
		// coursier's requests follow their redirects one hop at a time
		// (coursierHops).
		if manual, _ := req.Context().Value(hopsKey{}).(bool); manual {
			return http.ErrUseLastResponse
		}
		// The URL the tool's client goes to (readLocation), dot segments
		// and all (#161).
		// Apache HttpClient refuses a redirect to a URI an earlier
		// redirect of the request went to (RedirectLocations; circular
		// redirects are not allowed by default): the URL first asked for
		// is not among them, so a Location that names it again is
		// followed once (observed with Maven 3.8.8 and 3.10.3 and Gradle
		// 9.9.4: two requests, then a failure).
		followed := len(via)
		if t := targetsOf(req.Context()); t != nil {
			followed = t.follow()
			to, circular := t.take(req.Response)
			if circular {
				restoreStatus(req.Response)
				return errCircularRedirect
			}
			if to != nil {
				u := *to
				req.URL = &u
			}
		}
		// net/http would send a Location's userinfo as Basic with the
		// request it leads to: getOnce sends it as the tool does
		// (locationCreds) (#151), and preemptLocation at once where the
		// tool does (#161).
		var fromLocation server
		var hasLocation bool
		if req.URL.User != nil {
			if l, ok := req.Context().Value(locationKey{}).(*locationCreds); ok && req.Response != nil {
				fromLocation, hasLocation = l.add(req.URL, req.Response.Header.Get("Location"))
			}
			req.URL.User = nil
		}
		if hasLocation {
			defer func() {
				if err == nil {
					err = c.preemptLocation(req, c.requestWire(req.Context()), fromLocation)
				}
			}()
		} else {
			defer func() {
				if err == nil {
					err = c.keepPreempted(req, c.requestWire(req.Context()))
				}
			}()
		}
		// The request's own wire: a retry may have switched it (UTF-8
		// after a challenge that asked for it).
		w := c.requestWire(req.Context())
		// Maven's native transport decides on the Location before it
		// counts the redirect (#167).
		if rc, ok := req.Context().Value(repoCtxKey{}).(model.Repository); ok {
			if err := w.resolverRedirect(req, via, c.settings.writtenUserinfo(rc)); err != nil {
				return err
			}
		}
		if w.limitsRedirects && followed > w.maxRedirects {
			restoreStatus(req.Response)
			return fmt.Errorf("too many redirects: %s follows %d at most", w.tool, w.maxRedirects)
		}
		// Ivy over the JDK counts its redirects across the 401s it
		// answers (jdkHop); other clients each request's own. The JDK's
		// HttpClient has a limit of its own (jdkClientStops), which may be
		// above jvmup's.
		if repo, _ := req.Context().Value(repoCtxKey{}).(model.Repository); !w.limitsRedirects && !w.jdkClient() && followed >= c.maxRedirects(repo) || !jdkHop(req.Context(), c.maxRedirects(repo)) {
			restoreStatus(req.Response)
			return errors.New("too many redirects")
		}
		// net/http names the URL it came from, query and all, in a Referer:
		// a token in the query would reach the next origin. The build
		// tools' Java clients send none, and neither does jvmup.
		req.Header.Del("Referer")
		first := via[0].URL
		sent, _ := req.Context().Value(sentKey{}).(server)
		if followUseProxy(req) {
			// Nor the repository's own headers (tokens), to a host the
			// answer named.
			for name := range sent.headers {
				req.Header.Del(name)
			}
			return nil
		}
		repo, _ := req.Context().Value(repoCtxKey{}).(model.Repository)
		if jdkClientStops(w, req, via) {
			restoreStatus(req.Response)
			return http.ErrUseLastResponse
		}
		// Ivy over the JDK, in Ant, Grape and sbt (whose Ivy registers no
		// URL handler of its own): HttpURLConnection follows only 300 to
		// 307, and only to the same scheme (followRedirect in JDK 21); Ivy
		// then fails on the 3xx. A 300 comes here as a 302 (RoundTrip).
		if repo.Client == model.ClientIvy {
			status := 0
			if req.Response != nil {
				status = req.Response.StatusCode
			}
			if status > 307 || !strings.EqualFold(req.URL.Scheme, via[len(via)-1].URL.Scheme) {
				restoreStatus(req.Response)
				return http.ErrUseLastResponse
			}
		}
		// The JDK's answer to a 401 (Ivy over the JDK) goes with that
		// request only: HttpURLConnection removes the Authorization it set
		// once the answer is not a 401, and resends none after a redirect
		// to the same host and port, also into the same folder, until the
		// new location answers with a 401 of its own (followRedirect0 in
		// JDK 21; observed with Ant 1.10.15 and Ivy 2.5.3) (#115).
		if answered, _ := req.Context().Value(jdkAnswerKey{}).(bool); answered && sameOrigin(req.URL, first) {
			req.Header.Del("Authorization")
			setSent(req.Context(), false)
			return nil
		}
		// A coursier Authentication (coursierRedirects) is dropped on every
		// redirect, to the same host too; other credentials stay with the
		// same host, port and scheme.
		if req.URL.Host != first.Host || req.URL.Scheme != first.Scheme || sent.coursierRedirects {
			req.Header.Del("Authorization")
			// net/http forwards other headers: a repository's own (tokens)
			// stay with its host. Maven 4's JDK transport forwards them to
			// another host but Authorization, Cookie, Origin, Referer and
			// Host (Utils.DISALLOWED_REDIRECT_HEADERS_SET in JDK 21 and
			// 25; observed with rc-5 on JDK 21) (#139); jvmup sends them
			// only to the repository (SECURITY.md).
			for name := range sent.headers {
				req.Header.Del(name)
			}
			// Coursier forwards credentials, headers included, only for
			// pass-on-redirect=true, and otherwise uses its own entry for
			// the new location, if any.
			scheme := strings.ToLower(req.URL.Scheme)
			// A tool that resolves with coursier holds that entry back
			// until the new location asks (optional = true; getOnce).
			if sent.passOnRedirect && (scheme == "https" || scheme == "http" && !sent.httpsOnly) {
				markSent(req.Context())
				return w.authorize(req, sent, c.http2(req.URL))
			} else if cc, ok := c.settings.coursierFor(req.URL, ""); ok && !c.settings.noMavenSettings(repo) && !c.settings.coursierHeld && !scopeOf(req.Context()).mixed {
				redact.Credentials(cc.Username, cc.Password)
				req.Header.Set("Authorization", w.basicAuth(cc.Username, cc.Password))
				markSent(req.Context())
			} else {
				// The redirected request goes without credentials.
				setSent(req.Context(), false)
			}
		}
		return nil
	}
	c.settings, c.initErr = readSettings(c.opts)
	// The retries follow the tool's version, and for Bazel that of
	// rules_jvm_external, which the settings read.
	home := c.opts.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	c.retry = defaultRetrier(c.opts, &c.settings, home)
	c.retryScalafmt = scalafmtRetrier(c.opts, home)
	if c.opts.Tool == "maven" {
		// Maven retries and encodes as its transport does
		// (readSettings): the resolver's options as its session has
		// them, Wagon's from the system properties.
		wo.maven, wo.mavenTransport = c.settings.mavenResolver, c.settings.mavenTransport
		c.retry = mavenRetrier(c.settings.mavenTransport, c.settings.mavenResolver, c.settings.mavenWagon)
	}
	if c.opts.Tool == "bazel" {
		wo.bazelResolver = c.opts.BazelResolver
	}
	wo.authPref = c.settings.authPref
	// JeKa's Ivy engine and rules_jvm_external's maven resolver before 7.1
	// do not read repositories with the JDK's HttpClient, which JeKa's
	// native engine (RepoClient: Redirect.NORMAL) and the resolver from 7.1
	// (HttpDownloader: Redirect.ALWAYS) read them with (#167).
	b := c.settings.bazel
	wo.otherClient = c.opts.Tool == "jeka" && c.opts.JekaEngine == "ivy" || b != nil && b.before("7.1")
	if c.opts.Tool == "bazel" && c.opts.Build != nil {
		for _, r := range c.opts.Build.BazelResolvers {
			if _, ok := c.bazel[r]; ok || r == c.opts.BazelResolver || r == model.BazelMixedResolvers {
				continue
			}
			opts := c.opts
			build := *opts.Build
			build.BazelResolvers = nil
			opts.Build, opts.BazelResolver = &build, r
			if c.bazel == nil {
				c.bazel = map[string]*Client{}
			}
			c.bazel[r] = &Client{opts: opts, tlsConfig: c.tlsConfig}
		}
	}
	c.wire = wireFor(c.opts.Tool, c.opts.ToolVersion, wo)
}

// forRepository returns the client that looks repo up: this one, or that
// of the repository's Bazel resolver.
func (c *Client) forRepository(repo model.Repository) *Client {
	if c.opts.Build == nil {
		return c
	}
	if sub, ok := c.bazel[c.opts.Build.BazelResolvers[repo.ID]]; ok {
		return sub
	}
	return c
}

// routing puts each request's route (settings.route) in its context.
type routing struct {
	c *Client
	t *http.Transport
}

func (r routing) RoundTrip(req *http.Request) (*http.Response, error) {
	l := lookupOf(req.Context())
	if l == nil {
		return r.roundTripHop(req)
	}
	// The tool's own re-sends of this request, a hop of a redirect chain
	// (sendHop). net/http sends a GET once more by itself when a reused
	// connection closes before the answer (persistConn.shouldRetryRequest);
	// that send counts as one of the tool's. Over HTTP/1.1 (http, which
	// net/http never sends over HTTP/2 here), a body net/http cannot replay
	// keeps it from sending it at all, so that a count of 0 holds too; an
	// empty body is no body on the wire: no Content-Length nor
	// Transfer-Encoding for a GET (transferWriter.probeRequestBody). Over
	// TLS the connection may be HTTP/2, where such a body would be sent as
	// a DATA frame after the headers of every GET, which no tool sends; so
	// over HTTP/2 net/http's own re-sends of a refused stream or after a
	// GOAWAY (up to 8 sends; http2 shouldRetryRequest gives them up only
	// for a body it cannot replay) are counted but not prevented (#110).
	// After an earlier request to the host used up its retries, this one
	// is sent once.
	p := l.p
	l.mu.Lock()
	if l.once {
		p = p.sentOnce()
	}
	l.mu.Unlock()
	return l.r.sendHop(req.Context(), p, l.b, func() (*http.Response, int, error) {
		// net/http's re-sends are the connections it got beyond the
		// requests jvmup gave it (a proxy's 407 makes two).
		var conns, calls atomic.Int32
		ctx := context.WithValue(req.Context(), transportCallsKey{}, &calls)
		once := req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn: func(httptrace.GotConnInfo) { conns.Add(1) },
		}))
		if strings.EqualFold(req.URL.Scheme, "http") {
			once.Body, once.GetBody, once.ContentLength = io.NopCloser(strings.NewReader("")), nil, 0
		}
		resp, err := r.roundTripHop(once)
		if resp != nil {
			// The request the tool sent, as net/http's client sees it,
			// marked when it went through the proxy with credentials.
			sent := resp.Request != nil && resp.Request.Header.Get("Proxy-Authorization") != ""
			if resp.Request = req; sent {
				resp.Request = req.WithContext(context.WithValue(req.Context(), proxyAuthSentKey{}, true))
			}
		}
		extra := max(int(conns.Load()-calls.Load()), 0)
		// The JDK's HttpClient counts every send against its attempt
		// limit (jdkExchange), net/http's own re-sends too (#153).
		if ex, ok := req.Context().Value(jdkExchangeKey{}).(*jdkExchange); ok && extra > 0 {
			ex.sent.Add(int32(extra))
		}
		return resp, 1 + extra, err
	})
}

// proxyAuthSentKey marks the context of a response's request that carried
// Proxy-Authorization.
type proxyAuthSentKey struct{}

// transportCallsKey marks a request's context with the count of the
// requests jvmup hands net/http's transport for it (routing.base).
type transportCallsKey struct{}

// base hands req to net/http's transport, counting it.
func (r routing) base(req *http.Request) (*http.Response, error) {
	if calls, ok := req.Context().Value(transportCallsKey{}).(*atomic.Int32); ok {
		calls.Add(1)
	}
	if ex, ok := req.Context().Value(jdkExchangeKey{}).(*jdkExchange); ok {
		if n := ex.sent.Add(1); int(n) > ex.limit {
			if req.Body != nil {
				req.Body.Close()
			}
			return nil, fmt.Errorf("too many retries: the JDK's HttpClient makes %d attempts for a request at most, its redirects, its answers to a 401 or a 407 and its re-sends together (jdk.httpclient.redirects.retrylimit)", ex.limit)
		}
	}
	return r.t.RoundTrip(req)
}

// jdkExchangeKey holds a *jdkExchange in a request's context: the
// attempts of one request of Maven 4's JDK transport (jdkAttempts).
type jdkExchangeKey struct{}

// jdkExchange counts the requests sent for one request of the JDK's
// HttpClient, which makes limit attempts at most (jdkAttempts).
type jdkExchange struct {
	limit int
	sent  atomic.Int32
}

// roundTripHop sends one request.
func (r routing) roundTripHop(req *http.Request) (*http.Response, error) {
	resp, err := r.roundTrip(req)
	if err == nil {
		// A Location may carry userinfo (https://token@host/...), which
		// net/http sends as Basic when it follows the redirect: masked in
		// all output, whether followed or not (#140).
		for _, loc := range resp.Header.Values("Location") {
			if _, user, pass, ok := redact.SplitUserinfo(loc); ok {
				redact.Credentials(user, pass)
			}
		}
	}
	// The JDK's HttpURLConnection, over which Ivy reads, follows a 300
	// with a Location as it follows a 302 (followRedirect in JDK 21 and
	// 25; observed with Ant 1.10.15 and Ivy 2.5.3, also for a relative
	// Location); net/http follows none. The 300 goes on as a 302 that
	// keeps its own status line, and CheckRedirect gives it back its code
	// where it stops (#54).
	if err == nil && resp.StatusCode == http.StatusMultipleChoices && resp.Header.Get("Location") != "" {
		if repo, _ := req.Context().Value(repoCtxKey{}).(model.Repository); repo.Client == model.ClientIvy {
			resp.StatusCode = http.StatusFound
		}
	}
	// And a 305 Use Proxy (asUseProxy) (#70); a repository's own
	// headers of those names never count.
	if err == nil {
		resp.Header.Del(useProxyHeader)
		resp.Header.Del(useProxyLocHeader)
		if repo, _ := req.Context().Value(repoCtxKey{}).(model.Repository); repo.Client == model.ClientIvy {
			asUseProxy(req, resp)
		}
	}
	// coursier's requests read their Location as coursier does
	// (redirectTarget): net/http, which would parse it first and fail on
	// one it cannot parse, does not see it (#151).
	if held, ok := req.Context().Value(heldLocationKey{}).(*[]string); ok && err == nil {
		*held = resp.Header.Values("Location")
		resp.Header.Del("Location")
	} else if err == nil {
		// The other requests' Location is read as the tool's client reads
		// it (#161).
		if lerr := readLocation(r.c.requestWire(req.Context()).location, req, resp); lerr != nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			return nil, lerr
		}
	}
	return resp, err
}

// errCircularRedirect is the error of a redirect to a URL that an earlier
// redirect of the request went to, which Apache HttpClient refuses
// (redirectTargets).
var errCircularRedirect = errors.New("circular redirect: the Location of a redirect names a URL an earlier redirect went to")

// heldLocationKey marks a request of coursierHops whose Location net/http
// does not see (routing.RoundTrip, sendOnce).
type heldLocationKey struct{}

// transport returns the transport for a request on route rt. A SOCKS proxy
// is dialled in DialContext, which net/http's connection pool does not
// tell apart: requests through a SOCKS proxy get a transport of their own
// per proxy, so that a connection made through one is never reused for a
// request that goes directly or through another (Grape's repositories and
// the other repositories of a scripts build may reach the same host by
// different routes) (#115).
func (r routing) transport(rt route) *http.Transport {
	if rt.socks == nil {
		return r.t
	}
	key := rt.socks.scheme + "://" + rt.socks.proxy.String()
	if t, ok := r.c.socksTransports.Load(key); ok {
		return t.(*http.Transport)
	}
	t, _ := r.c.socksTransports.LoadOrStore(key, r.t.Clone())
	return t.(*http.Transport)
}

// carriesCredentials reports whether req carries repository credentials:
// an Authorization header, or a header of the credentials it was sent
// with.
func carriesCredentials(req *http.Request) bool {
	if req.Header.Get("Authorization") != "" {
		return true
	}
	cred, _ := req.Context().Value(sentKey{}).(server)
	for name := range cred.headers {
		if req.Header.Get(name) != "" {
			return true
		}
	}
	return false
}

// restoreStatus gives a 300 that went on as a 302 its own code again.
func restoreStatus(resp *http.Response) {
	restoreUseProxy(resp)
	if resp != nil && resp.StatusCode == http.StatusFound && strings.HasPrefix(resp.Status, "300") {
		resp.StatusCode = http.StatusMultipleChoices
	}
}

func (r routing) roundTrip(req *http.Request) (*http.Response, error) {
	if resp, ok, err := r.roundTripAsWritten(req); ok {
		return resp, err
	}
	if _, ok := req.Context().Value(useProxyKey{}).(string); ok {
		return r.c.useProxy.RoundTrip(req)
	}
	if r.c.settings.proxyEnv {
		return r.base(req)
	}
	id, _ := req.Context().Value(repoIDKey{}).(string)
	repo, ok := req.Context().Value(repoCtxKey{}).(model.Repository)
	if !ok {
		repo = model.Repository{ID: id}
	}
	rt, err := r.c.settings.routeFor(req.URL, repo)
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	req = req.WithContext(context.WithValue(req.Context(), routeKey{}, rt))
	r.t = r.transport(rt)
	d := rt.http
	// A guess on the route sends no repository credentials in the clear
	// through a proxy the build tool may not use for this host (#183).
	if d != nil && d.unreadNonProxy != "" && strings.EqualFold(req.URL.Scheme, "http") && carriesCredentials(req) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, errors.New("jvmup cannot tell whether Leiningen sends " + req.URL.Hostname() + " direct or through " +
			d.source + " (" + d.unreadNonProxy + " uses regular expression syntax jvmup cannot read), so it sends this repository's credentials through no proxy")
	}
	if d == nil || d.proxy.User == nil && d.answer == nil {
		return r.base(req)
	}
	// Credentials picked by the proxy's challenge (proxyDef.answer) go
	// in d, the request's own copy, once the proxy asks.
	answers := func(challenges []string) bool {
		if d.answer != nil {
			d.proxy.User = d.answer(challenges)
		}
		return d.proxy.User != nil
	}
	// Credentials that wait for the proxy to ask (proxyChallenge) are
	// withheld from the first request, and sent when it answers 407.
	asked := id + "\x00" + d.proxy.Host
	// jdkClient says that the credentials are kept as the JDK's
	// HttpClient keeps them (settle).
	jdkClient := false
	if b := r.c.settings.bazel; b != nil && b.resolver == "maven" {
		// The JDK's HttpClient of the maven resolver, one for every
		// repository, keeps the proxy's answer per proxy and scheme
		// (AuthenticationFilter's cache in JDK 21; observed: after one
		// 407, a request to another host carried it at once), and with it
		// the charset it was sent in (observed with JDK 21 and 25: after a
		// 407 for UTF-8 to an http:// request, a CONNECT whose own 407
		// names no charset was answered in ISO-8859-1).
		jdkClient = true
		asked = strings.ToLower(req.URL.Scheme) + "\x00" + d.proxy.Host
	}
	// Gradle and the maven and gradle resolvers of rules_jvm_external
	// (wire.proxyHeld) send them as Maven's native transport does.
	// The JDK's HttpClient answers the first 407 in the charset it asks for.
	mode := d.challenge
	w := r.c.requestWire(req.Context()).forProxy(d)
	// Maven's native transport waits for the proxy's first 407, also for a
	// repository Maven 4.0.0-rc-5 reads with it while its JDK transport
	// reads the others (mavenTransport.forURL).
	if mode == preemptive && (w.proxyHeld || w.proxyOnce) {
		mode = challengeOnce
		// Gradle keeps the proxy's answer for the next request of a
		// repository only when the repository has credentials of its own:
		// it shares an HttpContext between a repository's requests then,
		// and gives each request a new one otherwise
		// (ApacheCommonsHttpClient in Gradle 9.5; observed with Gradle
		// 9.9.4 through a logging proxy, for http:// requests and CONNECT
		// tunnels: a repository without credentials, or with only a user
		// and password in its URL, was asked for the proxy's again at each
		// request; one with a username and password, or with an HTTP
		// header (which the export passes on), was not). Gradle keeps it
		// within one dependency resolution only: the next configuration it
		// resolves starts with a 407 again (observed with Gradle 8.5 and
		// 9.9.4). jvmup has no resolutions, and keeps it for the run.
		if b := r.c.settings.bazel; r.c.opts.Tool == "gradle" || b != nil && b.resolver == "gradle" {
			if has, _ := req.Context().Value(repoCredentialsKey{}).(bool); !has {
				mode = challengeEach
			}
			// Per repository: two of one name at different URLs, in
			// different projects, are two.
			if repo, ok := req.Context().Value(repoCtxKey{}).(model.Repository); ok {
				asked += "\x00" + repo.URL
			}
		}
	}
	// HttpURLConnection too, and then keeps them for the proxy, whatever
	// the repository.
	if mode == challengeJVM {
		mode, asked = challengeOnce, "\x00"+d.proxy.Host
	}
	// The charset of this request's credentials (a tool that follows the
	// proxy's challenge, wire.proxyChallenge): sent at once, the one the
	// proxy took them in (the JDK's authentication cache); in answer to a
	// 407, the one its own Basic challenge asks for, never what another
	// request met meanwhile (#127).
	kept, _ := r.c.proxyAsked.Load(asked)
	cached, _ := kept.(*proxyKept)
	utf8 := cached != nil && cached.utf8
	withhold := mode == challengeEach || mode == challengeOnce && cached == nil
	// used is the kept entry whose credentials this request sends, nil
	// once it sends them in answer to a 407 of its own.
	var used *proxyKept
	if !withhold {
		used = cached
	}
	// again reports whether credentials the proxy rejected with this 407
	// go once more, in the other charset: the JDK's HttpClient and
	// HttpURLConnection answer each 407 in the charset its own challenge
	// asks for (observed with JDK 21.0.13 and 25 through a logging proxy:
	// UTF-8 rejected, then ISO-8859-1 taken; plain for both, CONNECT for
	// HttpURLConnection). jvmup
	// does not repeat what the proxy rejected, only what changes the bytes
	// (#127): the JDK does, up to http.maxRedirects requests in all for
	// HttpURLConnection (20) and jdk.httpclient.auth.retrylimit retries for
	// HttpClient (3) (observed with JDK 21.0.13 and 25 through a rejecting
	// proxy), which a proxy that fails once in passing, or asks again in
	// another charset after the first retry, may take where jvmup's lookup
	// fails (#142).
	again := func(basic, asksUTF8 bool) bool {
		if !basic || asksUTF8 == utf8 || d.proxy.User == nil {
			return false
		}
		user := d.proxy.User.Username()
		pass, _ := d.proxy.User.Password()
		return w.proxyAuth(user, pass, true) != w.proxyAuth(user, pass, false)
	}
	// As Apache HttpClient (Maven's native transport) does, credentials
	// that wait for the proxy to ask go only in answer to a Basic
	// challenge, and the proxy is taken to want them with every request
	// once it accepted them, until it rejects them
	// (AuthenticationStrategyImpl: only a Basic scheme is cached, on
	// success, and removed on failure; httpclient 4.5.14). The JDK keeps
	// the charset the proxy took with them, and drops both once it
	// rejects them: a later challenge decides the charset again
	// (observed with JDK 21.0.13 and 25 through a logging proxy) (#127).
	// Apache HttpClient drops what it keeps for the proxy whichever
	// credentials the rejected request sent (authFailed removes the
	// proxy's entry), and so does HttpURLConnection here: a request it
	// sent kept credentials with tries the proxy's entry again, which
	// another request may have stored meanwhile, and drops that one when
	// the proxy rejects it too. The JDK's HttpClient drops only the entry
	// the rejected request sent, and keeps nothing for credentials that
	// went in answer to its own 407; it stores those it sent from its
	// cache no second time (AuthenticationFilter in JDK 21; observed with
	// JDK 21.0.13 and 25 through a logging proxy that rejects one
	// repository's request late, after another request had new credentials
	// taken: HttpClient sends those at once afterwards, HttpURLConnection
	// asks again) (#158).
	settle := func(sent, rejected bool) {
		switch {
		case !sent:
		case jdkClient && rejected:
			if used != nil {
				r.c.proxyAsked.CompareAndDelete(asked, used)
			}
		case jdkClient && used != nil:
		case rejected:
			r.c.proxyAsked.Delete(asked)
		default:
			r.c.proxyAsked.Store(asked, &proxyKept{utf8})
		}
	}
	// A tool that follows the charset of a 407 answers each 407 to
	// credentials it sent in that 407's charset (again): jvmup sends
	// them once more when that changes their bytes, and never the same
	// bytes twice in a row. (The tools' Authenticators answer every time:
	// coursier's proxy setup (2.1.25), so the JDK's HttpURLConnection
	// makes 20 requests or CONNECTs before it fails (observed with
	// scala-cli 1.20.0), and rules_jvm_external 7.2's maven resolver from
	// ~/.netrc, so the JDK's HttpClient retries 3 times. The same bytes
	// cannot change a refusing proxy's answer, and the lookup fails either
	// way; jvmup does not repeat them.)
	if strings.EqualFold(req.URL.Scheme, "https") {
		// A CONNECT tunnel: GetProxyConnectHeader sends the credentials,
		// OnProxyConnectResponse reads the challenge of a 407.
		// answered says that the proxy answered this request's CONNECT,
		// not a tunnel already open.
		answered := new(atomic.Bool)
		with := func(m connectMode) *http.Request {
			return req.WithContext(context.WithValue(req.Context(), connectKey{}, connectState{m, utf8, answered}))
		}
		var pc *proxyChallengeError
		if withhold {
			resp, err := r.base(with(connectWithheld))
			if !errors.As(err, &pc) {
				return resp, err
			}
			if !pc.basic || !answers(pc.challenges) {
				if pc.basic && d.answer != nil {
					pc.note = ivyProxyUnanswered
				}
				return nil, pc
			}
			utf8, answered = pc.utf8, new(atomic.Bool)
		}
		resp, err := r.base(with(connectSent))
		if errors.As(err, &pc) && again(pc.basic, pc.utf8) {
			// The rejected credentials are not kept while they go again.
			settle(true, true)
			utf8, answered, used = pc.utf8, new(atomic.Bool), nil
			resp, err = r.base(with(connectSent))
		}
		rejected := errors.As(err, &pc)
		// The JDK's HttpClient keeps a tunnel's credentials only once the
		// request through it got its response: not after a refused
		// CONNECT (403, 502), nor after a tunnel that closed before the
		// response (observed with JDK 21.0.13 and 25 through a logging
		// proxy) (#158).
		if jdkClient && err != nil && !rejected {
			return resp, err
		}
		// For the others a proxy that answers otherwise than 407 took the
		// credentials, also when it refuses the tunnel (HttpURLConnection
		// keeps them then too; observed with JDK 21.0.13 and 25 and a
		// 502; Apache HttpClient's isAuthenticationRequested marks them
		// taken on any answer but a 407). A tunnel already open says
		// nothing about them.
		settle(answered.Load(), rejected)
		return resp, err
	}
	// Through the proxy: the request carries the credentials, on a copy
	// so that a redirect does not take them along.
	// Gradle sends the header of an HttpHeaderAuthentication twice in the
	// request that answers the proxy's 407 (observed with Gradle 8.5 and
	// 9.9.4 through a logging proxy: X-Token: t twice in that request, once
	// in the others; its preemptive authentication adds the header to the
	// request again when Apache HttpClient sends it once more). An
	// Authorization header goes once: Apache HttpClient removes it before
	// it sends the request again (observed with the same versions).
	cred, _ := req.Context().Value(sentKey{}).(server)
	send := func(auth, answer bool) (*http.Response, error) {
		out := req.Clone(req.Context())
		if auth {
			out.Header.Set("Proxy-Authorization", r.c.proxyAuthorization(req.Context(), utf8))
		}
		if answer && cred.gradleHeader {
			for name := range cred.headers {
				if v := out.Header.Values(name); len(v) > 0 && !strings.EqualFold(name, "Authorization") {
					out.Header[http.CanonicalHeaderKey(name)] = append(slices.Clone(v), v...)
				}
			}
		}
		return r.base(out)
	}
	challenge := func(resp *http.Response) (basic, asksUTF8 bool) {
		ch := resp.Header.Values("Proxy-Authenticate")
		return w.asksForBasic(ch, resp.ProtoMajor == 2), w.proxyAsksUTF8(ch, resp.ProtoMajor == 2)
	}
	drain := func(resp *http.Response) {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
	}
	resp, err := send(!withhold, false)
	sent := !withhold
	if withhold && err == nil && resp.StatusCode == http.StatusProxyAuthRequired {
		if basic, asksUTF8 := challenge(resp); basic && answers(resp.Header.Values("Proxy-Authenticate")) {
			drain(resp)
			utf8 = asksUTF8
			resp, err = send(true, true)
			sent = true
		}
	}
	if sent && err == nil && resp.StatusCode == http.StatusProxyAuthRequired {
		if basic, asksUTF8 := challenge(resp); again(basic, asksUTF8) {
			drain(resp)
			// The rejected credentials are not kept while they go again.
			settle(true, true)
			utf8, used = asksUTF8, nil
			resp, err = send(true, true)
		}
	}
	if err == nil {
		settle(sent, resp.StatusCode == http.StatusProxyAuthRequired)
	}
	return resp, err
}

// repoCredentialsKey holds, in a request's context, whether the lookup has
// credentials for its repository (Client.getOnce), sent or held back.
type repoCredentialsKey struct{}

// proxyKept is an entry of Client.proxyAsked: the proxy took the
// credentials, in UTF-8 when utf8 is set, else in the tool's charset. Each
// store makes a new one, so that a request tells the entry it sent from
// one another request stored since (routing.roundTrip's settle).
type proxyKept struct{ utf8 bool }

// connectKey holds the connectState of a CONNECT whose proxy credentials
// follow the proxy's challenge or wait for it to ask.
type connectKey struct{}

// connectState is whether a CONNECT carries the proxy's credentials, and
// in which charset (utf8, for a tool that follows the challenge);
// OnProxyConnectResponse sets answered once the proxy answers it.
type connectState struct {
	mode     connectMode
	utf8     bool
	answered *atomic.Bool
}

type connectMode int

const (
	// connectWithheld: without the credentials.
	connectWithheld connectMode = iota + 1
	// connectSent: with them.
	connectSent
)

// proxyRefusedError is a proxy's answer other than 200 or 407 to a CONNECT
// whose credentials wait for the proxy to ask. Its message is the one
// net/http gives.
type proxyRefusedError struct{ text string }

func (e *proxyRefusedError) Error() string { return e.text }

// proxyChallengeError is a proxy's 407 to a CONNECT, with its challenges.
// Its message is the one net/http gives.
type proxyChallengeError struct {
	text       string
	challenges []string
	sent       bool
	// basic says that the challenges ask the tool for Basic
	// authentication (wire.asksForBasic), utf8 that their Basic challenge
	// asks for UTF-8 credentials and the tool follows it
	// (wire.proxyAsksUTF8).
	basic, utf8 bool
	// why says why the tool does not answer them (wire.unsentProxyScheme),
	// note why nothing answered them, if not that.
	why, note string
}

// ivyProxyUnanswered says why Ivy over HttpClient sent a proxy nothing
// (settings.ivyProxyAnswer).
const ivyProxyUnanswered = "Ivy over HttpClient answers a proxy only with its <credentials> for the proxy's host, in lower case, and the realm of its Basic challenge, and with nothing when it can answer its Digest challenge, so it sends nothing here, and neither does jvmup"

func (e *proxyChallengeError) Error() string {
	if e.note != "" {
		return e.text + " (" + e.note + ")"
	}
	if !e.basic {
		return e.text + " (" + e.why + ")"
	}
	return e.text
}

// urlConnNote says why Ivy over the JDK sends cred to a repository that
// offers Basic authentication: HttpURLConnection answers another scheme
// (urlConnChallenges).
func urlConnNote(cred server, c urlConnChallenge) string {
	name := schemeName(c.scheme)
	why := "which Ivy uses rather than Basic"
	if c.preferred {
		why = "which -Dhttp.auth.preference makes the JDK answer rather than Basic"
	}
	return fmt.Sprintf("credentials from %s not sent: the repository offers %s authentication, %s and jvmup cannot send", cred.source, name, why)
}

// schemeName writes a scheme HttpURLConnection picks (urlConnChallenge's,
// in lower case) for messages.
func schemeName(s string) string {
	switch s {
	case "digest", "negotiate", "kerberos":
		return strings.ToUpper(s[:1]) + s[1:]
	case "ntlm":
		return "NTLM"
	}
	return s
}

// unsentProxyScheme explains why jvmup did not answer a proxy's 407 whose
// challenges ask for no Basic authentication as the tool reads them
// (asksForBasic); w is forProxy's, and sent says that the request carried
// credentials, which the proxy rejected. HttpURLConnection
// (readURLConnection) answers Digest or NTLM, or the scheme
// -Dhttp.auth.preference names, rather than a Basic challenge next to it
// (urlConnChallenges) (#127).
func (w wire) unsentProxyScheme(challenges []string, sent bool) string {
	if sent {
		return "the proxy rejected the credentials sent; " + w.unsentProxyScheme(challenges, false)
	}
	names := schemeNames(challenges)
	isBasic := func(n string) bool { return strings.EqualFold(n, "Basic") }
	if w.reader == readURLConnection && slices.ContainsFunc(names, isBasic) {
		if c := urlConnChallenges(challenges, w.proxyDisabled, w.authPref); c.scheme != "" && c.hasBasic {
			why := "which the JDK answers rather than Basic"
			if c.preferred {
				why = "which -Dhttp.auth.preference makes the JDK answer rather than Basic"
			}
			return fmt.Sprintf("the proxy offers %s authentication, %s and jvmup cannot send, so neither the build tool nor jvmup answers it with Basic credentials", schemeName(c.scheme), why)
		}
	}
	switch {
	case slices.ContainsFunc(names, isBasic):
		return "the proxy's Basic challenge is malformed or not where the build tool reads one, so the build tool does not answer it, and neither does jvmup"
	case len(names) == 0:
		return "the proxy names no authentication scheme; jvmup sends only Basic credentials"
	}
	return "the proxy asks for " + strings.Join(names, " or ") + " authentication, not Basic, the only scheme jvmup answers with; the build tool does not answer it with Basic credentials either"
}

// wireKey holds the encoding of a request's credentials (Client.get) in its
// context, for the proxy's credentials.
type wireKey struct{}

// requestWire is the encoding the request in ctx uses.
func (c *Client) requestWire(ctx context.Context) wire {
	if w, ok := ctx.Value(wireKey{}).(wire); ok {
		return w
	}
	return c.wire
}

// proxyAuthorization is the Proxy-Authorization value for the HTTP proxy
// of the request in ctx, "" when it has none or no credentials; utf8 says
// that they go in UTF-8, when the tool follows the proxy's challenge.
func (c *Client) proxyAuthorization(ctx context.Context, utf8 bool) string {
	rt, ok := ctx.Value(routeKey{}).(route)
	if !ok || rt.http == nil || rt.http.proxy.User == nil {
		return ""
	}
	d := rt.http
	pass, _ := d.proxy.User.Password()
	redact.Credentials(d.proxy.User.Username(), pass)
	return c.requestWire(ctx).proxyAuth(d.proxy.User.Username(), pass, utf8)
}

// Warnings are problems with the configuration jvmup read for its lookups,
// such as an unusable coursier mirror, for the report's warnings, then
// what the lookups met that the build tool warns about (Maven's
// credentials sent to an origin not declared for them), sorted.
func (c *Client) Warnings() []string {
	c.once.Do(c.init)
	var met []string
	c.met.Range(func(k, _ any) bool {
		met = append(met, k.(string))
		return true
	})
	c.held404.Range(func(k, v any) bool {
		if _, read := c.heldReads.Load(k); !read {
			met = append(met, v.(string))
		}
		return true
	})
	c.rjeMissed.Range(func(_, v any) bool {
		met = append(met, v.(string))
		return true
	})
	slices.Sort(met)
	out := append(slices.Clone(c.settings.warnings), met...)
	for _, r := range slices.Sorted(maps.Keys(c.bazel)) {
		for _, w := range c.bazel[r].Warnings() {
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// SendsCredentials reports whether the lookups in repository repo send
// credentials, from any source jvmup reads (JVMUP_REPO_<ID>_*, settings.xml
// servers, the build's credentials, Ivy's, coursier, sbt and ~/.netrc
// entries for its host, ~/.netrc as Bazel reads it, the user information
// of its URL as the tool sends it), or those of a mirror that stands in for it, as getOnce picks them; a
// credential held back until the repository asks (a realm, Ivy's, a tool
// that resolves with coursier) counts too, and so does one for another
// host when the tool picks the credentials of each host a redirect leads
// to (coursier, Ivy over the JDK).
func (c *Client) SendsCredentials(repo model.Repository) bool {
	c.once.Do(c.init)
	repo = c.knownClient(repo)
	if c.initErr != nil {
		return false
	}
	eff, err := c.settings.effective(repo)
	if err != nil {
		return false
	}
	u, err := url.Parse(eff.URL)
	if err != nil || u.Host == "" {
		return false
	}
	declared := eff == repo
	// A mirror keeps the scope of the repository it replaces (Versions).
	sc := c.settings.scope(repo.ID)
	sc.scalafmt = eff.Client == model.ClientScalafmtDynamic
	if cred, _ := c.settings.repoCredentials(eff, sc, u, declared); cred.sends() {
		return true
	}
	// Ivy over the JDK answers a 401 with the entry for its realm, and
	// after a redirect the entry of the host that asks: an entry for any
	// host may go (#80).
	if c.ivyJDK(eff) && c.settings.ivyEntries() {
		return true
	}
	// A tool's coursier picks its entries for the URL that asks, also
	// those for a realm (autoFor), and after a redirect those of the new
	// host (coursierHops): whether one goes depends on the challenges and
	// redirects, which only the lookup sees, so an entry for any host
	// counts; a lookup that found nothing without sending any credentials
	// says so (Versions) (#80). For other tools, coursier's entries with a
	// realm answer the challenge that names it.
	if c.coursierLoop(eff) {
		if slices.ContainsFunc(c.settings.autoCredentials(sc), coursierCredential.usable) {
			return true
		}
	} else if !c.settings.noMavenSettings(eff) {
		var entries []coursierCredential
		if !sc.mixed {
			entries = c.settings.coursier
		}
		if sc.netrc == "coursier" {
			entries = append(slices.Clip(entries), c.settings.netrcCoursier...)
		}
		for _, cc := range entries {
			if (cc.realm != "" || c.settings.coursierHeld) && cc.matches(u) {
				return true
			}
		}
		// After a redirect to another host, coursier's entry without a
		// realm for the new location goes (CheckRedirect): one for any
		// host may (#80).
		if !c.settings.coursierHeld && !sc.mixed && slices.ContainsFunc(c.settings.coursier, func(cc coursierCredential) bool {
			return cc.realm == "" && cc.username != ""
		}) {
			return true
		}
	}
	w := c.wire.forRepository(eff)
	if u.User != nil {
		user, pass, ok := rawUserinfo(eff.URL)
		_, sent := w.userinfoCredentials(user, pass)
		return ok && sent
	}
	user, pass, ok := c.settings.urlUserinfo(eff, declared)
	_, sent := w.userinfoCredentials(user, pass)
	return ok && sent
}

// Versions returns nil, nil for an absent artifact and a non-nil slice for
// readable metadata, including an index that declares no versions.
func (c *Client) Versions(ctx context.Context, repo model.Repository, group, artifact string) ([]string, error) {
	c.once.Do(c.init)
	repo = c.knownClient(repo)
	if sub := c.forRepository(repo); sub != c {
		return sub.Versions(ctx, repo, group, artifact)
	}
	if c.initErr != nil {
		return nil, &Error{message: "cannot read repository settings: " + c.initErr.Error(), cause: c.initErr}
	}
	if err := c.settings.stopFor(repo.ID); err != nil {
		return nil, &Error{message: err.Error(), cause: err}
	}
	if err := c.mixedRoutes(repo); err != nil {
		return nil, &Error{message: err.Error(), cause: err}
	}
	configured := repo
	repo, err := c.settings.effective(repo)
	if err != nil {
		return nil, &Error{message: err.Error(), cause: err}
	}
	sc := c.settings.scope(configured.ID)
	ctx = context.WithValue(ctx, scopeKey{}, sc)
	// A saved model's repository whose URL lost its credential parameters
	// leaves what it lacks unchecked unless SendsCredentials finds other
	// credentials for it (extract.QueryReasons); whether those go may
	// depend on what the repository asks (a realm, a 4xx). A lookup that
	// found nothing and sent none is not taken as "not there" (#53).
	var sentAny *atomic.Bool
	if _, kept := c.settings.urlQuery(configured, true); configured.QueryCredentials != "" && !kept && c.SendsCredentials(configured) {
		sentAny = new(atomic.Bool)
		ctx = context.WithValue(ctx, sentTracker{}, sentAny)
	}
	mirror := ""
	if repo != configured {
		mirror = repo.ID
		if mirror == "" {
			if u, err := url.Parse(repo.URL); err == nil {
				mirror = u.Hostname()
			}
		}
	}
	// A mirror may stand for repositories whose installs read ~/.netrc
	// differently.
	k := key{repoKey(repo), group, artifact, repo == configured, sc, sentAny != nil}
	for {
		if err := ctx.Err(); err != nil {
			return nil, &Error{message: err.Error(), cause: err}
		}
		c.mu.Lock()
		if existing := c.lookups[k]; existing != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, &Error{message: ctx.Err().Error(), cause: ctx.Err()}
			case <-existing.done:
				// A canceled leader must not cancel callers with independent contexts.
				if existing.canceled {
					continue
				}
				return slices.Clone(existing.versions), existing.err
			}
		}
		call := &lookup{done: make(chan struct{})}
		c.lookups[k] = call
		c.mu.Unlock()
		select {
		case c.slots <- struct{}{}:
			call.versions, call.err = c.fetch(ctx, repo, repo == configured, group, artifact)
			<-c.slots
			if why := c.settings.withheldFor(configured.ID); why != "" && call.err == nil && len(call.versions) == 0 {
				call.err = &Error{message: "not found, perhaps for want of credentials: " + why}
			}
			if sentAny != nil && call.err == nil && len(call.versions) == 0 && !sentAny.Load() {
				call.err = &Error{message: "not found, perhaps for want of credentials: jvmup searched repository " + configured.ID +
					" without the credential parameters of its URL (" + configured.QueryCredentials +
					"), which a saved model does not keep, and the repository was sent no other credentials: check the build itself"}
			}
		case <-ctx.Done():
			call.err = ctx.Err()
		}
		if call.err != nil {
			var typed *Error
			if !errors.As(call.err, &typed) {
				typed = &Error{message: call.err.Error(), cause: call.err}
				call.err = typed
			}
			typed.Mirror = mirror
			if note := c.settings.unusedMirror(configured); note != "" && !strings.Contains(typed.message, note) {
				typed.message += " (" + note + ")"
			}
			call.canceled = ctx.Err() != nil
		}
		c.mu.Lock()
		if call.err != nil {
			delete(c.lookups, k)
		}
		close(call.done)
		c.mu.Unlock()
		return slices.Clone(call.versions), call.err
	}
}

// repoID identifies a repository in the per-run caches of lookups and
// POMs. The ID is part of it: two IDs on one URL may carry different
// credentials. So is the client the tool reads it with: Ivy and coursier
// may share a repository and send its credentials differently, and a
// failure of one must not stand for the other. A client jvmup does not
// know is the tool's usual one, as forRepository reads it. So is whether
// this declaration had credentials in its URL or query (another of the
// same repository may not, model.Repository's URLUserinfo and
// QueryCredentials).
type repoID struct {
	client, layout, id, scope, url string
	userinfo                       bool
	query                          string
}

func repoKey(repo model.Repository) repoID {
	client := repo.Client
	switch client {
	case model.ClientIvy, model.ClientIvyHTTPClient, model.ClientScalafmtDynamic:
	case model.ClientJBang, model.ClientKotlinScript:
		// Their JVMs may take different SOCKS proxies (#173), and JBang follows
		// fewer redirects (#181).
	default:
		client = ""
	}
	layout := repo.Layout
	if layout == "maven" {
		layout = ""
	}
	return repoID{client, layout, repo.ID, repo.Scope, strings.TrimRight(repo.URL, "/"), repo.URLUserinfo, repo.QueryCredentials}
}

// effectiveURL is the URL that gave resp, after redirects, without the
// query and fragment; u when there is none.
func effectiveURL(resp *http.Response, u *url.URL) *url.URL {
	if resp.Request == nil || resp.Request.URL == nil {
		return u
	}
	at := *resp.Request.URL
	at.User = nil
	return &at
}

// sentKey marks a request with the credentials sent with it.
type sentKey struct{}

// repoCtxKey marks a request with the repository it is for.
type repoCtxKey struct{}

// jdkAnswerKey marks the request by which Ivy over the JDK answers a 401:
// its Authorization does not follow a redirect (CheckRedirect).
type jdkAnswerKey struct{}

// ivyJDK reports whether Ant's Ivy or Groovy Grape reads repo over the
// JDK's HttpURLConnection.
func (c *Client) ivyJDK(repo model.Repository) bool {
	return repo.Client == model.ClientIvy && (c.settings.noMavenSettings(repo) || c.settings.tool == "sbt")
}

// sameOrigin reports whether a and b have the same scheme, host and port,
// the default port of the scheme included: RFC 9110's protection space of
// credentials that belong to a URL.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && urlPort(a) == urlPort(b)
}

// urlPort is the port of u, the default port of its scheme when it names
// none.
func urlPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// netrcUnboundNote explains why the ~/.netrc entry of the repository at
// u was not sent to at (netrcBound).
func (c *Client) netrcUnboundNote(u, at *url.URL) string {
	where := "its host"
	if b := c.settings.bazel; b != nil && b.resolver == "gradle" && u.Port() != "" {
		where = "its host and the port its URL names"
	}
	return fmt.Sprintf("the ~/.netrc entry for %s is not sent to %s:%s, which asked after a redirect: rules_jvm_external's resolver gives it to the repository's %s only",
		u.Hostname(), at.Hostname(), urlPort(at), strings.TrimPrefix(where, "its "))
}

// netrcBound reports whether rules_jvm_external's gradle resolver, or its
// maven resolver before 7.1, sends the ~/.netrc entry of the repository
// at u to at, which answered a request for u with a 401 after a redirect.
// They give the repository the entry of its host, and their Apache
// HttpClient 4 binds it to that host, in any scheme: Gradle on the port
// the repository's URL names, any port when it names none
// (HttpClientConfigurer.useCredentials with the URL's host and port in
// Gradle 8.13 and 9.5; observed with Gradle 9.9.4 through a logging
// server), maven-resolver 1.9 on any port (HttpTransporter's AuthScope
// with ANY_PORT in 1.9.27, which rules_jvm_external 7.0 uses). Another
// host gets nothing, also when it has an entry of its own.
func (c *Client) netrcBound(u, at *url.URL) bool {
	if !strings.EqualFold(u.Hostname(), at.Hostname()) {
		return false
	}
	if b := c.settings.bazel; b == nil || b.resolver != "gradle" || u.Port() == "" {
		return true
	}
	want, err := strconv.Atoi(u.Port())
	got, _ := strconv.Atoi(urlPort(at))
	return err == nil && want == got
}

// get requests u from repository repo, as getOnce, again for as long as
// the build tool's coursier, or Maven's transport, would when the answer
// is one worth trying again (retryPolicy). The transport repeats a single
// request of a redirect chain (sendHop), and Maven's next attempt after a
// status asks the hop that answered with it (lookupRetry.takeResume).
func (c *Client) get(ctx context.Context, repo model.Repository, declared bool, u *url.URL) (*http.Response, string, error) {
	ctx = context.WithValue(ctx, repoIDKey{}, repo.ID)
	ctx = context.WithValue(ctx, repoURLKey{}, repo.URL)
	ctx = context.WithValue(ctx, repoQueryKey{}, repo.QueryCredentials != "")
	ctx = withIvy(ctx, repo.ReadByIvy())
	r := c.retry
	if c.retryScalafmt != nil && repo.Client == model.ClientScalafmtDynamic {
		r = c.retryScalafmt
	}
	ctx = r.withLookup(ctx)
	return r.do(ctx, u, func() (*http.Response, string, error) {
		resp, hint, err := c.getOnce(ctx, repo, declared, u)
		if err != nil || resp.StatusCode != http.StatusOK {
			return resp, hint, err
		}
		// The body of a 200 is read here, so a read that fails (a
		// repository that stalls after its headers) is retried as
		// coursier retries its read timeouts (Downloader.scala v2.1.27
		// L1117-1125), not decoded half; Maven does not retry it
		// (bodyError).
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBufferedBody+1))
		if err != nil {
			resp.Body.Close()
			return nil, "", &bodyError{err}
		}
		if len(body) > maxBufferedBody {
			resp.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
			return resp, hint, nil
		}
		resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return resp, hint, nil
	})
}

// maxBufferedBody bounds the answer get reads before it returns: metadata
// and listings are far smaller; a larger one is read on as it comes.
const maxBufferedBody = 16 << 20

// getOnce requests u from repository repo with its credentials. declared is
// false when a settings.xml mirror stands in for the declared repository.
// A tool that reads repo with coursier picks its credentials at each hop of
// redirects and challenges, as coursier does (coursierHops); for other
// tools a 401 that names a Basic realm is retried once with a coursier entry
// for that realm, and build credentials with a realm or marked optional are
// held back from the first request and sent on a retry when the repository
// asks for them. hint explains a 401 or 403.
func (c *Client) getOnce(ctx context.Context, repo model.Repository, declared bool, u *url.URL) (resp *http.Response, hint string, err error) {
	ctx = context.WithValue(ctx, repoCtxKey{}, repo)
	if repo.Client == model.ClientIvy {
		ctx = withJDKHops(ctx)
	}
	w := c.wire.forRepository(repo)
	if w.refuse != nil {
		return nil, "", w.refuse
	}
	// The URL's userinfo goes as the tool sends it, never as net/http
	// would (decoded, UTF-8). The model's URLs have none
	// (extract.MoveUserinfo keeps it in the build's credentials), but a
	// repository given to Versions directly may.
	var userinfo server
	var hasUserinfo bool
	if u.User != nil {
		if user, pass, ok := rawUserinfo(repo.URL); ok {
			userinfo, hasUserinfo = w.userinfoCredentials(user, pass)
		}
		bare := *u
		bare.User = nil
		u = &bare
	} else if user, pass, ok := c.settings.urlUserinfo(repo, declared); ok {
		userinfo, hasUserinfo = w.userinfoCredentials(user, pass)
	}
	sc, ok := ctx.Value(scopeKey{}).(credScope)
	if !ok {
		sc = c.settings.scope(repo.ID)
	}
	sc.scalafmt = repo.Client == model.ClientScalafmtDynamic
	sc.urlLogin = hasUserinfo
	cred, note := c.settings.repoCredentials(repo, sc, u, declared)
	// The build tool fails every request to the repository before it sends
	// anything (model.Credential's Fails): so does jvmup.
	if cred.fails != "" {
		return nil, "", errors.New(cred.fails)
	}
	// Gradle keeps a proxy's answer for a repository with credentials of
	// its own, whether or not its URL's user and password win over them,
	// and whether or not it sends them (model.Credential's Unsent), and not
	// for one with only those (roundTrip).
	has := cred.sends() || cred.unsent
	usedUserinfo := false
	// A server's <httpHeaders> go in any case. An Authorization header among
	// them goes alone: neither the server's nor the URL's user and password
	// go, also not after a 401. Next to other headers, a server without a
	// username leaves the answer to the URL's (observed with Maven 3.8.8,
	// 3.9.0, 3.9.9, 3.9.16, 3.10.3 and 4.0.0-alpha-2 to rc-7 over Wagon and
	// the native transport, the Clojure CLI and JBang) (#233).
	serverHeaders := w.serverHeaders && len(cred.headers) > 0
	urls := !cred.sends() || w.userinfoFirst && !strings.HasPrefix(cred.source, "JVMUP_REPO_")
	if serverHeaders {
		urls = !cred.headerAuthorization() && (urls || cred.Username == "")
	}
	if cred.unsent && repo.Client == model.ClientKotlinScript {
		// Kotlin fails on such options before it sends the URL's (observed
		// with 2.5.0) (#241).
		urls = false
	}
	if hasUserinfo && urls {
		usedUserinfo = true
		// Gradle sends the URL's user and password with the first request
		// when its preemptive authentication is on, which the repository's
		// own credentials say (a BasicAuthentication in its authentication
		// { }; observed with Gradle 8.5 and 9.9.4), else after a 401 that
		// asks for Basic authentication, with a DigestAuthentication alone
		// too.
		preemptive := c.opts.Tool == "gradle" && cred.build && cred.sends() && !cred.afterBasic
		headers := cred.headers
		cred, note = userinfo, ""
		cred.afterBasic = w.userinfoAfterBasic && !preemptive
		if serverHeaders {
			// From the first request on.
			cred.headers, cred.headersFirst = headers, true
		}
	}
	// Only the tool's own credentials wait: a settings.xml server's and
	// those the build holds (Leiningen's :username and :password). jvmup's
	// other sources, which the tool never reads (JVMUP_REPO_<ID>_*, sbt
	// credentials files, coursier's), go with the first request, as for
	// every tool (repoCredentials), but a server's for a tool that does not
	// read settings.xml, which waits already (settings.unreadServer). The user and password of the URL go as
	// wire.userinfoAfterBasic says.
	if w.configuredAfterBasic && !usedUserinfo && cred.Username != "" && !cred.afterBasic && (cred.build || cred.settingsServer) && !strings.HasPrefix(cred.source, "JVMUP_REPO_") {
		cred.afterBasic, cred.headersFirst = true, true
	}
	// JVMUP_REPO_<ID>_* are jvmup's own credentials, not Maven's: they go
	// with the first request, as for every tool (repoCredentials), so a
	// repository that answers without them with no challenge still gets
	// them.
	if w.wagonAuth && cred.Username != "" && !strings.HasPrefix(cred.source, "JVMUP_REPO_") {
		// Wagon puts a server's username and password in its credentials
		// only when neither is empty (AbstractHttpClientWagon in
		// wagon-http-shared 3.5.3), and answers a 401 with them, for each
		// file: the first request goes without, the server's headers on it
		// (observed with Maven 3.8.8, 3.9.16 with
		// maven.resolver.transport=wagon, and 3.10.3 and 4.0.0-rc-7 for a
		// repository whose URL has a query; also for userinfo, and an
		// empty password is never sent) (#167).
		switch {
		case cred.Password == "":
			if note == "" {
				note = "the username from " + cred.source + " was not sent: Maven's Wagon sends a username only with a password"
			}
			cred.Username = ""
		case !cred.wagonPreemptive():
			cred.afterBasic, cred.headersFirst = true, true
		}
	}
	if w.jdkClient() {
		// One request of the JDK's HttpClient: its attempts count together
		// (jdkAttempts), afresh for each of the tool's retries.
		props := c.settings.jdkProps
		if w.maven != nil {
			props = c.settings.mavenWagon
		}
		ctx = context.WithValue(ctx, jdkExchangeKey{}, &jdkExchange{limit: jdkAttempts(props)})
	}
	if w.maven != nil && w.maven.jdk && cred.Username != "" {
		// Maven 4's JDK transport answers a 401 that asks for Basic
		// through the JDK's Authenticator, and sends the server's headers
		// from the first request, but not an Authorization header among
		// them, which the Authenticator's HttpClient leaves out (observed
		// with 4.0.0-rc-5 on JDK 21). JVMUP_REPO_<ID>_* are jvmup's own
		// and go with the first request, as for Wagon above (#181).
		if !strings.HasPrefix(cred.source, "JVMUP_REPO_") {
			cred.afterBasic, cred.headersFirst = true, true
		}
		cred.headers = maps.Clone(cred.headers)
		maps.DeleteFunc(cred.headers, func(k, _ string) bool { return strings.EqualFold(k, "Authorization") })
	}
	if cred.originWarning != "" && !cred.unread {
		c.met.Store(cred.originWarning, true)
	}
	if waits := cred; waits.unread || waits.refusal != "" {
		// cred is by then what was sent, if anything.
		defer func() {
			if err == nil && !cred.sends() {
				c.unreadAnswered(repo, waits, resp.StatusCode)
			}
		}()
	}
	if c.opts.Tool != "gradle" {
		has = cred.sends()
	}
	ctx = context.WithValue(ctx, repoCredentialsKey{}, has)
	// The pair sent, whatever its sources (JVMUP_REPO_<ID>_PASSWORD with
	// a user from settings.xml), is masked in all output, as Basic too;
	// a user without a password is masked itself (a token) (#135).
	redact.Credentials(cred.Username, cred.Password)
	if c.coursierLoop(repo) {
		var unfollowed string
		own := cred
		resp, cred, note, unfollowed, err = c.coursierHops(ctx, w, u, writtenScheme(repo.URL, u), cred, note, sc)
		if err != nil {
			return nil, "", err
		}
		switch {
		case own.unread && !cred.sends() && note == "":
			note = c.settings.unreadNote(repo, own)
		case own.refusal != "" && cred.sends():
			note = ""
		}
		u = effectiveURL(resp, u)
		resp, hint, err = c.answered(ctx, w, repo, u, resp, cred, note)
		if err == nil && hint == "" && unfollowed != "" {
			hint = " (" + unfollowed + ")"
		}
		return resp, hint, err
	}
	// Gradle shares an HttpContext between the requests to a repository
	// with credentials of its own (ApacheCommonsHttpClient, as for a
	// proxy's answer in roundTrip): once a 401 was answered with Basic
	// authentication, the next requests carry it at once, until one is
	// refused (observed with Gradle 8.5 and 9.9.4 through a logging server:
	// a username and password, or a URL's user and password next to them,
	// went with each request after the first 401; a URL's user and
	// password alone waited for a 401 at each request). The Clojure CLI
	// and JBang keep it for any credentials they hold back
	// (wire.keepsAnswer).
	var answerKey any = repoKey(repo)
	if w.answerByHost {
		answerKey = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + urlPort(u)
	}
	keepsAnswer := cred.afterBasic && (w.keepsAnswer || c.opts.Tool == "gradle" && has)
	// ownAnswers says that a redirect's Location may replace the
	// repository's own credentials (wire.locationAfterOwn), its URL's
	// userinfo and JVMUP_REPO_<ID>_* included. Gradle's preemptive
	// authentication (a BasicAuthentication) answers no 401 to them with
	// the Location's userinfo (observed with 9.9.4) (#221).
	ownAnswers := w.locationAfterOwn && cred.Username != "" && !cred.headerAuthorization() &&
		(cred.afterBasic || c.opts.Tool != "gradle" || strings.HasPrefix(cred.source, "JVMUP_REPO_"))
	_, answered := c.basicAnswered.Load(answerKey)
	if answered = answered && keepsAnswer; answered {
		cred.afterBasic = false
	}
	locations := c.locationsFor(w, repo)
	if usedUserinfo && w.locationKept == keptForRepository {
		locations = &locationCreds{kept: locations, own: originKey(u)}
	}
	ctx = context.WithValue(ctx, locationKey{}, locations)
	if w.location == locationHTTPClient {
		// One count of redirects, and one list of where they went, for the
		// lookup's request and its answers to a 401 (observed with Maven
		// 3.8.8, 3.9.11, 3.10.3 and 4.0.0-rc-7, Gradle 9.9.4 and Leiningen
		// 2.13.1; Ivy from the source of HttpClient 4.5.14) (#221).
		ctx = context.WithValue(ctx, redirectTargetsKey{}, &redirectTargets{})
	}
	c.noteOwnSent(w, repo, u, cred, locations, answered && ownAnswers)
	held := cred.held()
	if held {
		first := server{}
		if cred.headersFirst {
			first.headers = cred.headers
		}
		resp, err = c.send(ctx, w, u, first)
	} else {
		resp, err = c.send(ctx, w, u, cred)
	}
	if err != nil {
		return nil, "", err
	}
	c.noteOwnAnswered(w, repo, u, cred, resp, locations)
	// A 401 to a Location's userinfo that went in their place on a redirect
	// is not theirs (Maven 3.9.11 still sends them at once then) (#187).
	if _, _, replaced := locations.preemptedFor(resp, u); keepsAnswer && !held && !replaced && resp.StatusCode == http.StatusUnauthorized {
		c.basicAnswered.Delete(answerKey)
	}
	// The maven resolver's Authenticator (rules_jvm_external 7.1 and
	// later, its HttpDownloader on the JDK's HttpClient) answers the 401 of
	// any host with that host's ~/.netrc entry: also when the repository's
	// own host has none, as after a redirect to another host, and again for
	// each other host that asks along a redirect chain (observed with JDK
	// 21's HttpClient and that Authenticator: an entry for the redirect's
	// target alone went to it). Before 7.1 maven-resolver's own transport
	// takes the entry of the repository's host (RemoteRepositoryFactory),
	// and the gradle resolver gives Gradle that entry only
	// (GradleResolver.createRepository).
	jdkNetrc := sc.netrc == "resolver" && !sc.mixed && c.settings.bazel != nil && c.settings.bazel.resolver == "maven" && !c.settings.bazel.before("7.1")
	netrcAsked := jdkNetrc && !cred.sends() && resp.StatusCode == http.StatusUnauthorized
	// A 401 that asks for Basic authentication, to a request that sent
	// none, from the scheme, host and port a redirect's Location named
	// with userinfo: Apache HttpClient answers with that userinfo, which
	// wins over the repository's credentials for that host and port
	// (observed with Maven 3.10.3 and Gradle 9.9.4), and so on along a
	// chain of such redirects (#151).
	// The repository's own 401, before any redirect, is not a Location's to
	// answer where the repository's URL has userinfo: HttpClient puts that
	// in its credentials provider at each request (ProtocolExec; observed
	// with Gradle 9.9.4, which keeps a Location's for the repository)
	// (#221).
	redirected := effectiveURL(resp, u).String() != u.String()
	if fromLocation, at, ok := locationChallenge(w, resp, u, locations, ownAnswers && !held && redirected); ok && (redirected || !usedUserinfo) {
		if !held || usedUserinfo || !ownAnswers || !w.ownBeforeLocation || !sameOrigin(at, u) {
			return c.answerLocation(ctx, w, repo, resp, fromLocation, at, locations)
		}
		// Maven 3.10, Maven 4 from rc-7 and JBang put the repository's own
		// credentials in HttpClient's credentials provider when it is first asked for some, in place of
		// a Location's userinfo for the repository's host and port that came
		// before: the 401 gets them, below, and that userinfo never goes
		// (observed with Maven 3.10.2, 3.10.3 and 4.0.0-rc-7 and JBang
		// 0.145.0; 3.8.8, 3.9.11 and 4.0.0-rc-6 send the userinfo, and so
		// does 3.10.3 when the own ones are the URL's userinfo) (#187, #221,
		// #226).
		locations.forget(at)
	}
	// A Location's userinfo that went at once (preemptLocation): a 401
	// rejects it, and the answer is theirs whatever it is (#161).
	if fromLocation, at, ok := locations.preemptedFor(resp, u); ok {
		c.noteLocationAuth(w, repo, at, resp.StatusCode)
		return c.answered(ctx, w, repo, at, resp, fromLocation, "")
	}
	switch {
	case held && cred.ivy, c.ivyJDK(repo) && !cred.sends() && resp.StatusCode == http.StatusUnauthorized:
		// Ivy answers only a 401, through its Authenticator (the JDK) or
		// credentials provider (HttpClient), with the entry for exactly the
		// challenge's realm, in the charset the challenge asks for when the
		// JDK sends it. After a redirect, the entry is the one for the host
		// that answered with the 401, and goes there (observed with Ant
		// 1.10.18 and Ivy 2.6.0). The JDK's Authenticator answers any host
		// (IvyAuthenticator); HttpClient authenticates only a request to a
		// host with an entry (HttpClientHandler.hasCredentialsConfigured in
		// Ivy 2.5.3), which held && cred.ivy says. sbt's Ivy answers with
		// sbt's credentials, for the realm or else without one (ivyFor),
		// also per host after a redirect (observed with sbt 1.11.7) (#53).
		// The JDK answers each 401 of a redirect chain: a host after the
		// first gets its own entry (observed with sbt 1.11.7: A's entry,
		// a redirect to B, B's entry).
		w0 := w
		for hops := 0; ; hops++ {
			challenges := resp.Header.Values("WWW-Authenticate")
			// The JDK's HttpURLConnection, or Apache HttpClient, which
			// answers a field that starts with Basic however the rest is
			// written (#98).
			jdk := urlConnChallenges(challenges, nil, w.authPref)
			realm, basic := jdk.realm(), jdk.isBasic()
			hc := repo.Client == model.ClientIvyHTTPClient
			var hcChallenges map[string]httpClientChallenge
			if hc {
				// net/http drops white space at the end of a header, which
				// HttpClient keeps in a quoted realm without its end
				// (Basic realm="corp<space> asks for "corp "): jvmup cannot
				// see it, and the raw header is not available (#111;
				// observed with Ivy 2.6.0 and HttpClient 4.5.14).
				hcChallenges = httpClientChallenges(challenges)
				var b httpClientChallenge
				b, basic = hcChallenges["basic"]
				realm = b.realm()
			}
			realm = ivyRealm(realm)
			if resp.StatusCode != http.StatusUnauthorized {
				cred = server{}
				break
			}
			at := effectiveURL(resp, u)
			host := ivyHost(at, hc)
			ic, ok, realms := c.settings.ivyFor(host, realm)
			if len(realms) == 0 {
				// No entry for the host that asks: nothing to send, and
				// nothing to say unless the entries name it in another case
				// (for sbt, sbtPortNote says so).
				if hosts := c.settings.ivyEntryHosts(host); len(hosts) > 0 && c.settings.tool != "sbt" {
					note, cred = ivyHostNote(hosts, host, hc), server{}
					break
				}
				if !cred.sends() {
					break
				}
			}
			if !cred.sends() {
				cred.source = "Ivy's credentials for " + at.Hostname()
				if c.settings.tool == "sbt" {
					cred.source = "sbt's credentials for host " + at.Hostname()
				}
			}
			digestNote := fmt.Sprintf("credentials from %s not sent: the repository offers Digest authentication, which Ivy uses rather than Basic and jvmup cannot send", cred.source)
			if digest, isDigest := hcChallenges["digest"]; hc && isDigest {
				// HttpClient takes the first scheme in Digest, Basic order that
				// has an entry (AuthenticationStrategyImpl.select in HttpClient
				// 4.5) and falls back to Basic when it cannot answer Digest; a
				// Digest challenge without parameters
				// (DigestScheme.processChallenge) ends the authentication.
				_, digestEntry, _ := c.settings.ivyFor(host, ivyRealm(digest.realm()))
				if !basic || digest.empty || digestEntry && httpClientDigest(digest) {
					note, cred = digestNote, server{}
					break
				}
			} else if !hc && jdk.hasBasic && !basic && jdk.scheme != "" {
				// The JDK picks Digest, else NTLM, whatever its entries, and
				// sent nothing (observed with Ivy 2.6.0; NTLM with JDK 21.0.13
				// and 25), or the scheme -Dhttp.auth.preference names
				// (Negotiate without a Kerberos login sends nothing) (#111).
				note, cred = urlConnNote(cred, jdk), server{}
				break
			}
			if !basic || !ok {
				note = ivyNote(cred, realms, realm, basic, c.settings.tool == "sbt")
				cred = server{}
				break
			}
			if !jdkHop(ctx, c.maxRedirects(repo)) {
				// The JDK's redirect budget ran out: the 401 stays the
				// answer (#97).
				note = fmt.Sprintf("credentials from %s not sent: the JDK counts each 401 it answers as a redirect, and the redirect limit (http.maxRedirects, %d) ran out first", cred.source, c.maxRedirects(repo))
				cred = server{}
				break
			}
			cred = ic
			// Each challenge says its own charset.
			w = w0
			if utf, changed := w0.followChallenge(cred, challenges, resp.ProtoMajor == 2); changed {
				w = utf
			}
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			sendCtx := ctx
			if repo.Client == model.ClientIvy {
				sendCtx = context.WithValue(ctx, jdkAnswerKey{}, true)
			}
			if resp, err = c.send(sendCtx, w, at, cred); err != nil {
				return nil, "", err
			}
			u = at
			if repo.Client != model.ClientIvy || hops >= maxCoursierHops || resp.StatusCode != http.StatusUnauthorized {
				break
			}
			// Another URL (after a redirect, which the answer does not
			// follow) that asks again is answered again, unless the answer
			// would be the same: the same URL, its host as Ivy looks it up,
			// case and all (#111), and realm (#115).
			if effectiveURL(resp, u).String() == at.String() && ivyRealm(urlConnChallenges(resp.Header.Values("WWW-Authenticate"), nil, w.authPref).realm()) == realm {
				break
			}
			cred = server{}
		}
	case held && cred.afterBasic, netrcAsked:
		// URL userinfo for Leiningen, the Clojure CLI and JBang
		// (wire.userinfoAfterBasic), and their configured credentials
		// (wire.configuredAfterBasic), and ~/.netrc for Bazel's maven and
		// gradle resolvers go after a 401 that asks for Basic
		// authentication as the tool reads it (wire.asksForBasic), in the
		// charset it asks for when the tool follows that, to the URL that
		// answered with the 401: Apache HttpClient and the JDK's
		// HttpClient answer the request that got it. The userinfo goes
		// only to the scheme, host and port the repository names (RFC
		// 9110's protection space): after a redirect elsewhere, jvmup
		// sends nothing. From 7.1 the maven resolver answers with the
		// ~/.netrc entry of the host that asks, if it has one
		// (resolverNetrc); the gradle resolver and the maven resolver
		// before 7.1 with the entry of the repository's host, only where
		// their HTTP client binds it (netrcBound).
		w0, repoURL := w, u
		for hops := 0; ; hops++ {
			challenges := resp.Header.Values("WWW-Authenticate")
			at := effectiveURL(resp, u)
			asked := resp.StatusCode == http.StatusUnauthorized && w0.asksForBasic(challenges, resp.ProtoMajor == 2) && !(w0.prefersDigest && answersDigest(challenges))
			if cred.unread {
				asked = w0.asksForUnread(resp, cred)
			}
			if !asked {
				if hops == 0 {
					if away := elsewhereNote(cred, resp.StatusCode, at); away != "" && cred.sends() && !cred.netrcHost && !sameOrigin(at, u) {
						note = away
					} else if cred.unread {
						note = c.settings.unreadNote(repo, cred)
					} else if held && cred.sends() {
						c.heldAnswered(repo, cred, w0, resp.StatusCode)
						switch resp.StatusCode {
						case http.StatusUnauthorized:
							note = notAskedNote(cred, challenges, w0.tool)
						case http.StatusForbidden:
							note = fmt.Sprintf("credentials from %s not sent: %s sends them only after a 401 that asks for Basic authentication, and the repository answered the request without them with HTTP 403, asking for none", cred.source, w0.tool)
						}
					}
					cred = server{}
				}
				break
			}
			// The JDK, and the Apache HttpClient of the gradle resolver and
			// of the maven resolver before 7.1 where they bind the entry,
			// answer another origin's 401 after a redirect, never the same
			// origin twice.
			if hops > 0 && (sameOrigin(at, u) || hops > maxCoursierHops || !jdkNetrc && !cred.netrcHost) {
				break
			}
			if jdkNetrc && (cred.netrcHost || netrcAsked || hops > 0) {
				var ok bool
				if cred, ok = c.settings.resolverNetrc(at); !ok {
					break
				}
				redact.Credentials(cred.Username, cred.Password)
			} else if cred.netrcHost && !c.netrcBound(repoURL, at) {
				note = c.netrcUnboundNote(repoURL, at)
				cred = server{}
				break
			} else if !cred.netrcHost && !sameOrigin(at, u) {
				// Maven 4's JDK transport answers another host's 401 too
				// (its Authenticator answers any host; observed with rc-5 on
				// JDK 21) (#139), but jvmup sends a repository's credentials
				// only to the repository (SECURITY.md).
				note = elsewhereNote(cred, resp.StatusCode, at)
				cred = server{}
				break
			}
			// Each challenge says its own charset.
			w = w0
			if utf, changed := w0.followChallenge(cred, challenges, resp.ProtoMajor == 2); changed {
				w = utf
			}
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if resp, err = c.send(ctx, w, at, cred); err != nil {
				return nil, "", err
			}
			u = at
			// The credentials were accepted and a redirect led on to a 401
			// that its Location's userinfo answers (#187).
			fromLocation, to, redirected := locationChallenge(w0, resp, at, locations, ownAnswers)
			if keepsAnswer && (redirected || resp.StatusCode != http.StatusUnauthorized) {
				c.basicAnswered.Store(answerKey, true)
			}
			if redirected {
				return c.answerLocation(ctx, w0, repo, resp, fromLocation, to, locations)
			}
		}
	case held:
		// The realm as coursier reads it.
		realm, _ := coursierRealm(resp.Header.Values("WWW-Authenticate"))
		if !c.asksForCredentials(resp.StatusCode, sc) {
			cred = server{}
			break
		}
		if cred.realm != "" && cred.realm != realm {
			note = heldNote(cred, realm)
			cred = server{}
			break
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp, err = c.send(startAgain(ctx), w, u, cred); err != nil {
			return nil, "", err
		}
	case repo.Client == model.ClientIvyHTTPClient && resp.StatusCode == http.StatusUnauthorized && !cred.sends():
		// Ivy over HttpClient authenticates only a URL whose host, as
		// written, it has an entry for (hasCredentialsConfigured): say so
		// when its entries name the host in another case (#127).
		if hosts := c.settings.ivyEntryHosts(javaHost(u)); len(hosts) > 0 {
			note = fmt.Sprintf("Ivy's credentials for host %s not sent: Ivy over Apache HttpClient sends credentials only to a host it has an entry for as the repository's URL writes it, case and all, and the URL writes %s", strings.Join(hosts, ", "), javaHost(u))
		}
	case resp.StatusCode == http.StatusUnauthorized && !cred.sends() && !cred.unsent && !c.settings.noMavenSettings(repo):
		if realm, _ := coursierRealm(resp.Header.Values("WWW-Authenticate")); realm != "" && !sc.mixed {
			if rc, ok := c.settings.coursierFor(u, realm); ok {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				resp.Body.Close()
				if resp, err = c.send(startAgain(ctx), w, u, rc); err != nil {
					return nil, "", err
				}
				cred = rc
			}
		}
	}
	return c.answered(ctx, w, repo, u, resp, cred, note)
}

// answerLocation finishes getOnce for resp, a 401 from at that the userinfo
// cred of a redirect's Location answers (locationChallenge), and so on along
// a chain of such redirects.
func (c *Client) answerLocation(ctx context.Context, w wire, repo model.Repository, resp *http.Response, cred server, at *url.URL, locations *locationCreds) (_ *http.Response, hint string, err error) {
	u, next, ok := at, cred, true
	for hops := 0; ok && hops < maxCoursierHops; hops++ {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp, err = c.send(ctx, w, at, next); err != nil {
			return nil, "", err
		}
		// at answered with a 401, or else accepted them (a redirect on).
		status := resp.StatusCode
		if !sameOrigin(effectiveURL(resp, at), at) {
			status = http.StatusFound
		}
		c.noteLocationAuth(w, repo, at, status)
		u, cred = at, next
		next, at, ok = locationChallenge(w, resp, u, locations, false)
	}
	// The answer of a later host, which the Location's userinfo accepted
	// where it went never reached: not theirs (#161).
	if last := effectiveURL(resp, u); !sameOrigin(last, u) && resp.Request != nil && resp.Request.Header.Get("Authorization") == "" {
		u, cred = last, server{}
	}
	return c.answered(ctx, w, repo, u, resp, cred, "")
}

// answered finishes getOnce for the response resp to u, after cred was
// sent (none when it does not send): the JDK and sbt's Ivy are asked
// again in UTF-8 when the challenge asks for it, and hint explains a 401,
// 403 or 407.
func (c *Client) answered(ctx context.Context, w wire, repo model.Repository, u *url.URL, resp *http.Response, cred server, note string) (_ *http.Response, hint string, err error) {
	// The JDK and sbt's Ivy answer a challenge for UTF-8 with UTF-8.
	if resp.StatusCode == http.StatusUnauthorized && cred.sends() {
		// The JDK counts this 401 too against its redirect limit (#97).
		if utf, changed := w.followChallenge(cred, resp.Header.Values("WWW-Authenticate"), resp.ProtoMajor == 2); changed && jdkHop(ctx, c.maxRedirects(repo)) {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			sendCtx := ctx
			if repo.Client == model.ClientIvy {
				// This answer does not follow a redirect either (#115).
				sendCtx = context.WithValue(ctx, jdkAnswerKey{}, true)
			}
			if resp, err = c.send(startAgain(sendCtx), utf, u, cred); err != nil {
				return nil, "", err
			}
			w = utf
		}
	}
	if cred.unread && cred.sends() && cred.originWarning != "" {
		c.met.Store(cred.originWarning, true)
	}
	if note == "" && cred.sends() && !carried(resp, cred) {
		// Sent to the repository, whose redirect led elsewhere (#278).
		if at := effectiveURL(resp, u); !sameOrigin(at, u) {
			note = elsewhereNote(cred, resp.StatusCode, at)
		}
	}
	// What the tool cannot send either.
	replaced := w.replaced(cred, c.http2(u))
	hint = c.settings.authHintFor(resp.StatusCode, repo, u, cred, note)
	if why := c.settings.sbtPortNote(repo, u); why != "" && hint != "" && note == "" && !cred.sends() {
		hint = strings.TrimSuffix(hint, ")") + "; " + why + ")"
	}
	if bc, ok := c.settings.fromURL(repo); ok && hint != "" && note == "" && !cred.sends() && w.userinfo == userinfoNone && bc.Username != "" {
		hint = strings.TrimSuffix(hint, ")") + "; " + w.tool + " does not send the user and password in the repository's URL, and neither does jvmup)"
	}
	if hint != "" && note == "" && len(replaced) > 0 {
		// The build fails the same way.
		hint = strings.TrimSuffix(hint, ")") + fmt.Sprintf("; %s sends some characters of %s as '?', and so did jvmup)", c.wire.tool, strings.Join(replaced, " and "))
	}
	if resp.StatusCode == http.StatusProxyAuthRequired {
		hint = c.settings.proxyHintFor(u, repo)
		rt, _ := c.settings.routeFor(u, repo)
		if ch := resp.Header.Values("Proxy-Authenticate"); !w.forProxy(rt.http).asksForBasic(ch, resp.ProtoMajor == 2) && c.settings.withholdsProxyAuthFor(u, repo, w.proxyHeld) {
			if hint == "" {
				hint = " ()"
			}
			// The request that met the 407 carried credentials the proxy
			// rejected.
			sent := resp.Request != nil && resp.Request.Context().Value(proxyAuthSentKey{}) != nil
			hint = strings.TrimSuffix(hint, ")") + "; " + w.forProxy(rt.http).unsentProxyScheme(ch, sent) + ")"
			hint = strings.Replace(hint, "(; ", "(", 1)
		} else if rt.http != nil && rt.http.answer != nil && rt.http.answer(ch) == nil {
			if hint == "" {
				hint = " ()"
			}
			hint = strings.TrimSuffix(hint, ")") + "; " + ivyProxyUnanswered + ")"
			hint = strings.Replace(hint, "(; ", "(", 1)
		}
	}
	return resp, hint, nil
}

// elsewhereNote says why cred, a repository's login, did not go to at, which
// refused the request after a redirect from the repository; "" for another
// status.
func elsewhereNote(cred server, status int, at *url.URL) string {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return ""
	}
	return fmt.Sprintf("credentials from %s not sent: the %d came from %s after a redirect, and jvmup sends a repository's credentials only to the repository", cred.source, status, at.Host)
}

// carried reports whether the request that resp answers, the last of its
// redirects, had an Authorization header or one of cred's headers.
func carried(resp *http.Response, cred server) bool {
	if resp.Request == nil {
		return true
	}
	for name := range resp.Request.Header {
		if strings.EqualFold(name, "Authorization") {
			return true
		}
		for h := range cred.headers {
			if strings.EqualFold(name, h) {
				return true
			}
		}
	}
	return false
}

// keptOnRedirect reports whether a redirect from u to to keeps cred, as
// CheckRedirect decides: to the same host, port and scheme unless coursier
// drops them on every redirect, or when they pass on, to HTTPS (or HTTP
// when not HTTPS-only).
func keptOnRedirect(cred server, u, to *url.URL) bool {
	if strings.EqualFold(u.Host, to.Host) && strings.EqualFold(u.Scheme, to.Scheme) && !cred.coursierRedirects {
		return true
	}
	scheme := strings.ToLower(to.Scheme)
	return cred.passOnRedirect && (scheme == "https" || scheme == "http" && !cred.httpsOnly)
}

// hopsKey marks the requests of coursierHops, whose redirects net/http
// leaves to it.
type hopsKey struct{}

// knownClient returns repo with the client jvmup reads it with: one it
// does not know (a model a later jvmup wrote), or scalafmt-dynamic, jbang
// or kotlin-script for a tool whose extractor does not write it (sbt's
// alone writes the first, scripts' the others), is the tool's usual one, as wire.forRepository and repoKey read it. So such a repository
// gets the requests, redirects and credentials of one without a client,
// coursier's hops included, and shares its lookups (#151).
func (c *Client) knownClient(repo model.Repository) model.Repository {
	switch repo.Client {
	case model.ClientIvy, model.ClientIvyHTTPClient:
	case model.ClientScalafmtDynamic:
		if c.opts.Tool != "sbt" {
			repo.Client = ""
		}
	case model.ClientJBang, model.ClientKotlinScript:
		if c.opts.Tool != "scripts" {
			repo.Client = ""
		}
	default:
		repo.Client = ""
	}
	return repo
}

// coursierLoop reports whether the tool reads repository repo with
// coursier's own requests (CacheUrl): a tool that resolves with coursier,
// and sbt for a repository it does not read through Ivy, also with
// sbt-scalafmt's scalafmt-dynamic, which sends the credentials keyed to
// its repository first and picks coursier's own at each hop (#80).
func (c *Client) coursierLoop(repo model.Repository) bool {
	return (c.settings.coursierHeld || c.settings.tool == "sbt") && repo.Client == "" ||
		c.settings.tool == "sbt" && repo.Client == model.ClientScalafmtDynamic
}

// maxCoursierHops is coursier's default maxRedirections, which counts the
// requests after a redirect and those after a 4xx.
const maxCoursierHops = 20

// coursierHops requests u as coursier's CacheUrl.urlConnectionMaybePartial
// (v2.1.27, L504-581) does, one hop at a time, and returns the last
// response, the credentials sent with it (none when it went without) and
// a note on credentials held back. auth is the repository's own
// authentication; without one, the tool's first coursier credential for u
// without a realm (autoFor), held back until u asks. At each hop:
//
//   - credentials go when they are not held back and have no realm or the
//     realm of the challenge that asked;
//   - at a redirect, they go on only when they pass on (keptOnRedirect),
//     else the first credential for the new URL without a realm takes
//     their place, held back, and the realm is forgotten;
//   - at a 4xx that may ask for credentials (asksForCredentials), the
//     credentials in hand go, or else the first for the URL without a
//     realm or with the challenge's realm, unless that would send the
//     same request again.
//
// So each host of a redirect chain gets its own entry, and one realm of a
// host with several gets its own. Observed with scala-cli 1.20.0 and Mill
// 1.4.1 (COURSIER_CREDENTIALS) and sbt 1.11.7 and 2.1.3 (sbt's
// credentials) against a logging repository (#53). coursier before 2.1.26
// (oldHops) sends one more request without credentials before an entry
// it picks at a 4xx, and one when a 4xx names a realm it had not seen and
// it has nothing to send (#80). scheme is u's scheme as written (the
// repository's, writtenScheme), which coursier before 2.1.27 compares in
// the same case (coursierCredential.matchesAs); after a redirect, the
// Location's, or the same for one without a scheme (#120). A redirect
// coursier does not follow (coursierFollows, redirectTarget) is the
// answer, and unfollowed says why (unfollowedNote).
func (c *Client) coursierHops(ctx context.Context, w wire, u *url.URL, scheme string, auth server, note string, sc credScope) (resp *http.Response, sent server, noted, unfollowed string, err error) {
	// The first login a redirect to another host left behind.
	start, left := u, server{}
	defer func() {
		if err == nil && noted == "" && !sent.sends() && left.sends() && !sameOrigin(u, start) {
			noted = elsewhereNote(left, resp.StatusCode, u)
		}
	}()
	ctx = context.WithValue(ctx, hopsKey{}, true)
	old := c.settings.oldHops(sc)
	if !auth.sends() {
		auth, _ = c.settings.autoFor(u, scheme, "", sc)
	}
	realm, realmKnown := "", false
	for hops := 0; ; hops++ {
		sent = server{}
		if auth.sends() && !auth.optional && !auth.afterBasic && (auth.realm == "" || realmKnown && auth.realm == realm) {
			sent = auth
		}
		redact.Credentials(sent.Username, sent.Password)
		if resp, err = c.send(ctx, w, u, sent); err != nil {
			return nil, server{}, "", "", err
		}
		to, ok, err := redirectTarget(resp, u, scheme)
		if err != nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			return nil, server{}, "", "", err
		}
		if ok {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if hops >= maxCoursierHops {
				return nil, server{}, "", "", errors.New("too many redirects")
			}
			// java.net.URI.resolve keeps the scheme of an absolute
			// Location as written, and the base's for a relative one.
			loc, _ := coursierLocation(resp)
			if s, ok := uriScheme(loc); ok {
				scheme = s
			}
			if !auth.sends() || !keptOnRedirect(auth, u, to) {
				if !left.sends() {
					left = auth
				}
				auth, _ = c.settings.autoFor(to, scheme, "", sc)
			}
			u, realm, realmKnown = to, "", false
			continue
		}
		if !c.asksForCredentials(resp.StatusCode, sc) {
			return resp, sent, note, unfollowedNote(resp, u, scheme), nil
		}
		if auth.afterBasic && !w.asksForUnread(resp, auth) {
			// A settings.xml server's login, which coursier does not read,
			// waits for more than coursier's own (#291).
			return resp, sent, note, "", nil
		}
		asked, named := coursierRealm(resp.Header.Values("WWW-Authenticate"))
		next := auth
		next.afterBasic = false
		picked := !next.sends()
		if picked {
			next, _ = c.settings.autoFor(u, scheme, asked, sc)
		}
		// coursier before 2.1.26 holds back the entry it picks here for
		// one more request (oldHops).
		if !picked || !old {
			next.optional = false
		}
		// coursier's nothingLeftToTry: the same credentials as before, which
		// the repository has already seen with its realm.
		same := next.sends() == auth.sends() && (!auth.sends() || !auth.optional && !auth.afterBasic)
		stop := same && (!auth.sends() || !named || realmKnown && realm == asked)
		if old && same && !auth.sends() && named && (!realmKnown || realm != asked) {
			// coursier before 2.1.26 asks once more without credentials
			// when a 4xx names a realm it had not seen.
			stop = false
		}
		if !stop && hops >= maxCoursierHops {
			// coursier's maxRedirections counts these retries too.
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			return nil, server{}, "", "", errors.New("too many redirects")
		}
		if stop {
			if sent.sends() {
				return resp, sent, note, "", nil
			}
			if auth.sends() && auth.realm != "" && auth.realm != asked {
				note = heldNote(auth, asked)
			} else if !auth.sends() {
				for _, cc := range c.settings.autoCredentials(sc) {
					if cc.realm != "" && cc.realm != asked && cc.matchesAs(u, scheme) {
						note = heldNote(server{source: cc.source, realm: cc.realm}, asked)
						break
					}
				}
				if note == "" {
					note = c.settings.schemeNote(u, scheme, asked, sc)
				}
			}
			return resp, sent, note, "", nil
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		auth, realm, realmKnown = next, asked, named
	}
}

// coursierFollows reports whether coursier follows a redirect to Location
// loc from a URL whose scheme is written scheme: it compares the URL and
// the Location resolved against it (java.net.URI keeps a scheme as
// written), in the same case, with "http://" and "https://"
// (CacheUrl.redirect, the same from 2.1.0 to 2.1.27). So a Location
// written HTTP:// or HTTPS://, or any redirect from a repository written
// so, is not followed, and the 3xx is the answer (observed with scala-cli
// 1.20.0 and Mill 1.1.10 against a local server) (#135).
func coursierFollows(scheme, loc string) bool {
	to := scheme
	if s, ok := uriScheme(loc); ok {
		to = s
	}
	lower := func(s string) bool { return s == "http" || s == "https" }
	return lower(scheme) && lower(to)
}

// redirectTarget returns where resp, the answer to u (whose scheme is
// written scheme), redirects, as coursier follows it (CacheUrl.redirect,
// v2.1.27): a 301, 302, 303, 304, 307 or 308 with a Location that
// java.net.URI parses, resolved against u, that starts with http:// or
// https:// (coursierFollows; so not http:/x nor http:x, observed with
// scala-cli 1.20.0), but not from https to http, which coursier's
// FileCache does not follow (followHttpsToHttpRedirections is false; none
// of the tools sets it): the 3xx is then the answer. A Location
// java.net.URI does not parse (javaURIParses), or that names a URL Java
// cannot open (a port that is not a number), fails the download, an error
// that does not quote it (observed with scala-cli 1.20.0) (#151). The
// Location is the last field, an empty one too, resolved as java.net.URI
// resolves it (coursierResolve) (#161).
func redirectTarget(resp *http.Response, u *url.URL, scheme string) (*url.URL, bool, error) {
	loc, ok := coursierLocation(resp)
	if !ok {
		return nil, false, nil
	}
	if !javaURIParses(loc) {
		return nil, false, errLocationUnparsable
	}
	if !coursierFollows(scheme, loc) || !locationAuthority(loc) {
		return nil, false, nil
	}
	// java.net.URL takes an authority with more than one @ for one without
	// a host, where net/url takes the host after the last: coursier fails
	// to connect (observed with scala-cli 1.20.0).
	rest := loc
	if s, ok := uriScheme(loc); ok {
		rest = loc[len(s)+1:]
	}
	if authority, ok := strings.CutPrefix(rest, "//"); ok {
		if i := strings.IndexAny(authority, "/?#"); i >= 0 {
			authority = authority[:i]
		}
		if strings.Count(authority, "@") > 1 {
			return nil, false, errLocationNoHost
		}
	}
	to, err := coursierResolve(u, loc)
	if err != nil {
		return nil, false, err
	}
	if to.Scheme != "http" && to.Scheme != "https" || strings.EqualFold(u.Scheme, "https") && to.Scheme == "http" {
		return nil, false, nil
	}
	to.Fragment, to.RawFragment = "", ""
	// coursier never sends a Location's userinfo, not even after a 401
	// (observed with scala-cli 1.20.0); net/http would send it as Basic
	// (#140).
	to.User = nil
	return to, true, nil
}

// errLocationUnparsable is the error of a redirect whose Location cannot
// be followed: it does not quote the Location, whose userinfo redactURLs
// may not find (//user:pass@host) (#140).
var errLocationUnparsable = errors.New("failed to parse the Location header of a redirect")

// errLocationNoHost is the error of a redirect whose Location's authority
// has more than one @, which Java reads as no host.
var errLocationNoHost = errors.New("the Location header of a redirect names no host (more than one @ in its authority)")

// coursierLocation returns the Location of resp when coursier reads it:
// for a 301, 302, 303, 304, 307 or 308 (CacheUrl.redirectTo), the last
// field, as HttpURLConnection's getHeaderField reads it, an empty one too
// (observed with scala-cli 1.20.0: the second of two fields, and the
// directory of the URL for an empty one) (#161).
func coursierLocation(resp *http.Response) (string, bool) {
	switch resp.StatusCode {
	case 301, 302, 303, 304, 307, 308:
	default:
		return "", false
	}
	values := resp.Header.Values("Location")
	if len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

// coursierResolve is the URL coursier goes to from u at Location loc,
// which java.net.URI parses: new URI(u).resolve(loc).toASCIIString()
// (CacheUrl.redirect, v2.1.27), so `?t=x` goes to the directory of u with
// that query, an empty Location to the directory of u, and a path that
// starts with / keeps its dot segments (observed with scala-cli 1.20.0)
// (#161).
func coursierResolve(u *url.URL, loc string) (*url.URL, error) {
	to, err := url.Parse(javaASCII(javaURIResolve(u.String(), loc)))
	if err != nil {
		return nil, errLocationUnparsable
	}
	return to, nil
}

// locationAuthority reports whether Location loc, resolved, starts with
// "//" after its scheme: one with a scheme must have it as written, one
// without takes the base's (java.net.URI.resolve).
func locationAuthority(loc string) bool {
	s, ok := uriScheme(loc)
	return !ok || strings.HasPrefix(loc[len(s)+1:], "//")
}

// javaASCII is loc as java.net.URI's toASCIIString writes it: each byte
// beyond US-ASCII, a character of ISO-8859-1, percent-encoded as UTF-8.
func javaASCII(loc string) string {
	var b strings.Builder
	for i := 0; i < len(loc); i++ {
		if c := loc[i]; c < 0x80 {
			b.WriteByte(c)
		} else {
			for _, e := range []byte(string(rune(c))) {
				fmt.Fprintf(&b, "%%%02X", e)
			}
		}
	}
	return b.String()
}

// unfollowedNote explains resp, the answer to u (whose scheme is written
// scheme), when it is a redirect that coursier does not follow
// (redirectTarget), and is "" for any other answer (#140). Schemes are
// not secrets.
func unfollowedNote(resp *http.Response, u *url.URL, scheme string) string {
	loc, ok := coursierLocation(resp)
	if !ok || !javaURIParses(loc) {
		return ""
	}
	to, err := coursierResolve(u, loc)
	if err != nil || to.Scheme != "http" && to.Scheme != "https" {
		return ""
	}
	if !coursierFollows(scheme, loc) {
		if s, ok := uriScheme(loc); ok && s != "http" && s != "https" {
			return fmt.Sprintf("redirect not followed: coursier follows none to a Location whose scheme is not written in lower case (%s://)", s)
		}
		return fmt.Sprintf("redirect not followed: coursier follows none from a URL whose scheme is not written in lower case (%s://)", scheme)
	}
	if !locationAuthority(loc) {
		return fmt.Sprintf("redirect not followed: coursier follows only a Location that starts with %s://", to.Scheme)
	}
	if strings.EqualFold(u.Scheme, "https") && to.Scheme == "http" {
		return "redirect not followed: coursier follows none from https to http"
	}
	return ""
}

// heldAnswered records how repo answered a request without the
// credentials cred, which wait for a 401 that asks for Basic
// authentication: a 404 becomes a warning for the run unless the
// repository also answered such a request with a file, as it then reads
// without credentials (#167).
func (c *Client) heldAnswered(repo model.Repository, cred server, w wire, status int) {
	key := repoKey(repo)
	switch status {
	case http.StatusOK:
		c.heldReads.Store(key, true)
	case http.StatusNotFound:
		c.held404.LoadOrStore(key, fmt.Sprintf("repository %s answered HTTP 404 to requests without the credentials from %s, which %s sends only after a 401 that asks for Basic authentication, and answered no such request with a file: what it has only for those credentials is not found, by the build either", repo.ID, cred.source, w.tool))
	}
}

// sentTracker records whether the last request of a lookup sent
// credentials (markSent), the one whose answer the lookup took.
type sentTracker struct{}

// markSent records in ctx's sentTracker, if any, that credentials went.
func markSent(ctx context.Context) {
	setSent(ctx, true)
}

// setSent records in ctx's sentTracker, if any, whether the last request
// sent credentials.
func setSent(ctx context.Context, sent bool) {
	if t, ok := ctx.Value(sentTracker{}).(*atomic.Bool); ok {
		t.Store(sent)
	}
}

// send requests u with cred encoded as w says. A repository that answers
// over HTTP/1.1 where jvmup took the JDK's HttpClient to use HTTP/2 is asked
// again with the header values the JDK sends over HTTP/1.1, and from then
// on directly.
func (c *Client) send(ctx context.Context, w wire, u *url.URL, cred server) (*http.Response, error) {
	h2 := c.http2(u)
	resp, err := c.sendOnce(ctx, w, u, cred, h2)
	if err == nil && h2 && resp.ProtoMajor == 1 && w.protocolMatters(cred) {
		c.h1.Store(strings.ToLower(u.Scheme+"://"+u.Host), true)
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		return c.sendOnce(ctx, w, u, cred, false)
	}
	return resp, err
}

// http2 reports whether the JDK's HttpClient would use HTTP/2 for u, as far
// as jvmup knows: over TLS, unless the repository answered over HTTP/1.1.
func (c *Client) http2(u *url.URL) bool {
	if !http2(u) {
		return false
	}
	_, h1 := c.h1.Load(strings.ToLower(u.Scheme + "://" + u.Host))
	return !h1
}

func (c *Client) sendOnce(ctx context.Context, w wire, u *url.URL, cred server, h2 bool) (*http.Response, error) {
	ctx = context.WithValue(context.WithValue(ctx, sentKey{}, cred), wireKey{}, w)
	var held *[]string
	if manual, _ := ctx.Value(hopsKey{}).(bool); manual {
		held = new([]string)
		ctx = context.WithValue(ctx, heldLocationKey{}, held)
	} else if targetsOf(ctx) == nil {
		ctx = context.WithValue(ctx, redirectTargetsKey{}, &redirectTargets{})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("invalid request")
	}
	// The path as written, which String does not keep (#176).
	req.URL.RawPath = u.RawPath
	req.Header.Set("User-Agent", "jvmup")
	// Whatever path chose them, the credentials a request sends are masked
	// in all output: the password, or the user sent without one (#135).
	redact.Credentials(cred.Username, cred.Password)
	if err := w.authorize(req, cred, h2); err != nil {
		return nil, err
	}
	setSent(ctx, cred.sends() || cred.extraAuthorization != "" || req.Header.Get("Authorization") != "")
	if hop := lookupOf(ctx).takeResume(req); hop != nil {
		// Maven asks again the hop that answered with the status, with
		// what that request carried.
		req = hop
		setSent(ctx, req.Header.Get("Authorization") != "")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// net/http wraps errors with the requested URL (possibly containing secrets).
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		// A Location net/http cannot parse is quoted whole, userinfo and
		// all, also one without a scheme (//user:pass@host), which
		// redactURLs does not find (#140).
		if strings.HasPrefix(err.Error(), "failed to parse Location header") {
			err = errLocationUnparsable
		}
		return nil, err
	}
	if held != nil && len(*held) > 0 {
		resp.Header["Location"] = *held
	}
	return resp, nil
}

// asksForCredentials reports whether coursier answers a status by sending
// held-back credentials: any 4xx but 408 (timeout) and 429 (rate limit),
// so also the 403 or 404 of a repository that hides what it holds; the
// coursier before 2.1.26 that reads a repository of scope sc also sends
// them after a 408 or 429 (CacheUrl.is4xx; observed with Mill 1.0.0, 1.0.5
// and 1.1.0 and sbt 1.11.7 and 1.13.1, which do; Mill 1.3.1 and 1.4.1, sbt
// 1.13.2 and 2.1.3 and scala-cli 1.19.0 do not), and so does
// scalafmt-dynamic's 2.1.24 under any sbt (coursierOlder) (#104).
func (c *Client) asksForCredentials(status int, sc credScope) bool {
	retryable := status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
	return status/100 == 4 && (!retryable || c.settings.coursierOlder(sc, "2.1.26"))
}

// heldNote explains realm-bound credentials that were not sent; realms are
// not secrets.
func heldNote(cred server, realm string) string {
	asked := "named no realm"
	if realm != "" {
		asked = fmt.Sprintf("asked for realm %q", realm)
	}
	return fmt.Sprintf("credentials from %s not sent: they are for realm %q and the repository %s", cred.source, cred.realm, asked)
}

// answersDigest reports whether Apache HttpClient 4.5 answers the
// challenges with Digest rather than Basic: it takes Digest first, and
// falls back to Basic only when it cannot answer that Digest challenge; one
// it cannot read at all ends the authentication (AuthenticationStrategyImpl
// .select, DigestScheme).
func answersDigest(challenges []string) bool {
	digest, ok := httpClientChallenges(challenges)["digest"]
	return ok && (digest.empty || httpClientDigest(digest))
}

// notAskedNote explains credentials held back for a 401 that asks for
// Basic authentication (server.afterBasic) when the 401 did not: the tool
// answers a Digest challenge, which jvmup cannot send, and no other.
func notAskedNote(cred server, challenges []string, tool string) string {
	if _, digest := firstScheme(challenges, "digest"); digest {
		return fmt.Sprintf("credentials from %s not sent: the repository asks for Digest authentication, which jvmup cannot send", cred.source)
	}
	return fmt.Sprintf("credentials from %s not sent: %s sends them only after a 401 that asks for Basic authentication, and this one does not", cred.source, tool)
}

// ivyNote explains Ivy credentials that were not sent: no entry of the
// host has the challenge's realm. Realms are not secrets.
// ivyHostNote says why Ivy sends none of its entries whose hosts (hosts)
// are the host it asks for (host) in another case.
func ivyHostNote(hosts []string, host string, httpClient bool) string {
	how := "as the repository's URL writes it"
	if httpClient {
		how = "in lower case, as Apache HttpClient asks for it"
	}
	return fmt.Sprintf("Ivy's credentials for host %s not sent: Ivy looks the host up case-sensitively, %s, and asked for %s", strings.Join(hosts, ", "), how, host)
}

func ivyNote(cred server, realms []string, realm string, basic, sbt bool) string {
	quoted := make([]string, len(realms))
	for i, r := range realms {
		quoted[i] = strconv.Quote(r)
		if r == "" {
			quoted[i] = "no realm"
		}
	}
	asked := "asked for no Basic authentication"
	switch {
	case basic && realm == "":
		asked = "named no realm"
	case basic:
		asked = fmt.Sprintf("asked for realm %q", realm)
	}
	rule := "Ivy sends an entry only for exactly the realm of the challenge"
	if sbt {
		rule = "sbt's Ivy sends the entry for exactly the realm of the challenge, else the host's entry without a realm"
	}
	return fmt.Sprintf("credentials from %s not sent: %s; the entries for this host are for %s and the repository %s", cred.source, rule, strings.Join(quoted, ", "), asked)
}

func (c *Client) fetch(ctx context.Context, repo model.Repository, declared bool, group, artifact string) ([]string, error) {
	// A coordinate is a sequence of path components under the repository root.
	// Maven and Ivy with [orgPath]: group/with/slashes/artifact. Ivy:
	// dotted.group/module[/scala_x/sbt_y].
	parts := append(strings.Split(group, "."), artifact)
	ivy := repo.Ivy()
	if repo.Layout == model.LayoutIvy {
		parts = append([]string{group}, strings.Split(artifact, "/")...)
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "/\\%\x00") {
			return nil, errors.New("invalid Maven coordinate")
		}
	}
	if isFileURL(repo.URL) {
		// A transport value Maven rejects fails its build before it reads
		// any repository, a local one too (#110).
		if c.opts.Tool == "maven" && c.settings.mavenTransport.failsBuild {
			return nil, c.settings.mavenTransport.refuse
		}
		root, err := localPath(repo.URL, runtime.GOOS)
		if err != nil {
			return nil, err
		}
		return localVersions(filepath.Join(root, filepath.Join(parts...)))
	}
	u, err := url.Parse(repo.URL)
	if err != nil {
		return nil, errors.New("invalid repository URL")
	}
	if u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("expected an HTTP(S) or file repository URL")
	}
	w := c.wire.forRepository(repo)
	query := u.RawQuery
	if q, ok := c.settings.urlQuery(repo, declared); ok {
		query = q
	}
	dir := w.under(u, query, true, parts...)
	if ivy {
		return c.listVersions(ctx, repo, declared, dir)
	}
	u = w.under(u, query, false, append(parts, "maven-metadata.xml")...)
	resp, hint, err := c.get(ctx, repo, declared, u)
	if err != nil {
		message := "metadata request failed: " + redactURLs(err.Error()) + c.settings.proxyHintFor(u, repo)
		if errors.Is(err, context.DeadlineExceeded) {
			message = "metadata request timed out" + c.settings.proxyHintFor(u, repo)
		}
		if errors.Is(err, context.Canceled) {
			message = "metadata request canceled"
		}
		return nil, &Error{message: message, cause: err}
	}
	defer resp.Body.Close()
	switch c.notFoundStatus(resp.StatusCode) {
	case http.StatusNotFound:
		// Some repositories (Artifactory "open" mirrors, plain file servers)
		// publish no maven-metadata.xml; fall back to the directory listing.
		vs, err := c.listVersions(ctx, repo, declared, dir)
		// The tool's own request found nothing. A repository that shows no
		// listings, as object stores and CDNs do not, says no more (#271).
		var refused *Error
		if errors.As(err, &refused) && noListing(refused.StatusCode) {
			return nil, nil
		}
		return vs, err
	case http.StatusOK:
		vs, err := decode(resp.Body)
		if errors.Is(err, context.DeadlineExceeded) {
			err = &Error{message: "metadata request timed out" + c.settings.proxyHintFor(u, repo), cause: err}
		}
		return vs, err
	default:
		if c.rjeNotFound(repo, resp, hint) {
			return nil, nil
		}
		return nil, &Error{StatusCode: resp.StatusCode, message: fmt.Sprintf("metadata request returned HTTP %d", resp.StatusCode) + hint}
	}
}

// rjeNotFound reports whether the build takes resp, the answer of
// repository repo with hint, as "not found" where jvmup would report it,
// and then keeps a warning, once per repository and status: the
// HttpDownloader of rules_jvm_external's maven resolver from 7.1 takes an
// answer outside 200 to 299 that it does not ask again (500, 502, 503 and
// 504), such as the last 3xx of a redirect chain, a 403 or a 429, as a file
// that is not there (HttpDownloader.get returns none, and
// HttpDownloaderTransporter.classify makes that ERROR_NOT_FOUND), so its
// resolver moves on to the next repository and leaves the file out of the
// lock file (from the sources of 7.1 to 7.3; Bazel is not run here). Only
// some 401s are (rje401NotFound), and a 407 keeps its status. It holds
// only for a build jvmup reads now whose rules_jvm_external is known to be
// 7.1 or later: a model given to jvmup check --model, or a version not
// known, keeps the status, and so does a repository that installs with
// different resolvers share (#181).
func (c *Client) rjeNotFound(repo model.Repository, resp *http.Response, hint string) bool {
	status := resp.StatusCode
	b := c.settings.bazel
	if c.opts.Tool != "bazel" || !c.wire.jdkClient() || c.opts.Build == nil || b == nil || b.rje == "" || b.before("7.1") || status >= 200 && status < 300 {
		return false
	}
	switch status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusProxyAuthRequired:
		return false
	case http.StatusUnauthorized:
		if !c.rje401NotFound(resp) {
			return false
		}
	}
	if c.opts.Build.BazelResolvers[repo.ID] == model.BazelMixedResolvers {
		return false
	}
	type key struct {
		repo   repoID
		status int
	}
	c.rjeMissed.LoadOrStore(key{repoKey(repo), status}, fmt.Sprintf("repository %s answered HTTP %d%s, which rules_jvm_external's maven resolver takes as not found: it moves on to the next repository, and what this one holds is missing from the lock file too, as from jvmup's report", repo.ID, status, hint))
	return true
}

// rje401NotFound reports whether a 401 reaches rules_jvm_external's
// HttpDownloader as a 401 and not as an IOException, which it reports as
// an error. Its JDK HttpClient always has an Authenticator, and the JDK's
// AuthenticationFilter (JDK 21) then throws "WWW-Authenticate header
// missing" for a 401 without the header, returns the 401 when no
// challenge is Basic as it reads them, and otherwise asks the
// Authenticator: one that answers with no ~/.netrc entry for the host
// makes "No credentials provided", which HttpDownloader turns into a 401
// again, and credentials the repository rejects end in "too many
// authentication attempts". jvmup sends what the resolver would from
// ~/.netrc (resolverNetrc), so a 401 to a request with credentials, a
// ~/.netrc entry for the host jvmup did not send, or ~/.netrc credentials
// jvmup holds back for the build keep the status.
func (c *Client) rje401NotFound(resp *http.Response) bool {
	challenges := resp.Header.Values("WWW-Authenticate")
	if len(challenges) == 0 {
		return false
	}
	if basic, _ := jdkBasic(challenges, resp.ProtoMajor == 2); !basic {
		return true
	}
	if resp.Request == nil || resp.Request.URL == nil || resp.Request.Header.Get("Authorization") != "" {
		return false
	}
	if c.settings.withheld != "" || c.settings.withheldResolver != "" {
		return false
	}
	_, entry := c.settings.resolverNetrc(resp.Request.URL)
	return !entry
}

// maxMetadata bounds a maven-metadata.xml, far above real ones (Maven
// Central's largest are a few MiB): an answer that never ends would fill the
// memory until the timeout (#285).
const maxMetadata = 64 << 20

var errMetadataSize = fmt.Errorf("maven-metadata.xml is larger than %d MiB", maxMetadata>>20)

// metadataReader reads at most left bytes, and keeps the error that ended
// the read, which the XML decoder may report as a syntax error.
type metadataReader struct {
	r    io.Reader
	left int
	err  error
}

func (m *metadataReader) Read(p []byte) (int, error) {
	if m.left <= 0 {
		m.err = errMetadataSize
		return 0, m.err
	}
	n, err := m.r.Read(p[:min(len(p), m.left)])
	m.left -= n
	if err != nil && err != io.EOF {
		m.err = err
	}
	return n, err
}

func decode(body io.Reader) ([]string, error) {
	r := &metadataReader{r: body, left: maxMetadata}
	var doc struct {
		XMLName  xml.Name `xml:"metadata"`
		Versions []string `xml:"versioning>versions>version"`
	}
	dec := xml.NewDecoder(r)
	// Some repositories (the Gradle plugin portal) declare US-ASCII or
	// ISO-8859-1. Coordinates and versions are ASCII, so read them as is.
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "us-ascii", "ascii", "iso-8859-1", "latin1", "windows-1252", "utf8", "utf-8":
			return input, nil
		}
		return nil, fmt.Errorf("unsupported charset %q", charset)
	}
	if err := dec.Decode(&doc); err != nil {
		switch {
		case r.err == errMetadataSize:
			return nil, &Error{message: r.err.Error(), cause: r.err}
		case r.err != nil:
			return nil, &Error{message: "metadata read failed: " + redactURLs(r.err.Error()), cause: r.err}
		}
		return nil, &Error{message: "invalid Maven metadata XML", cause: err}
	}
	vs := make([]string, 0, len(doc.Versions))
	for _, v := range doc.Versions {
		if v = strings.TrimSpace(v); v != "" {
			vs = append(vs, v)
		}
	}
	return vs, nil
}

func localVersions(dir string) ([]string, error) {
	for _, name := range []string{"maven-metadata-local.xml", "maven-metadata.xml"} {
		f, err := os.Open(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return decode(f)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	vs := []string{}
	for _, f := range entries {
		if f.IsDir() && !strings.HasPrefix(f.Name(), ".") {
			vs = append(vs, f.Name())
		}
	}
	return vs, nil
}

var urlPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://\S+`)

// redactURLs drops URLs (which may embed credentials) from error text.
func redactURLs(s string) string { return urlPattern.ReplaceAllString(s, "<url>") }

// notFoundStatus is the status as the build tool reads it: JeKa takes a
// 410 (Gone) as a 404, a file that is not there (RepoClient of JeKa
// 0.11.73 to 0.11.79, from its sources) (#153).
func (c *Client) notFoundStatus(status int) int {
	if status == http.StatusGone && c.opts.Tool == "jeka" {
		return http.StatusNotFound
	}
	return status
}

// noListing reports whether a repository that has no maven-metadata.xml for
// an artifact, and answers status for its folder, shows no listings. A 429
// or a 5xx is trouble that may pass and stays an error.
func noListing(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusGone:
		return true
	}
	return false
}

// hrefPattern finds links in a repository directory listing.
var hrefPattern = regexp.MustCompile(`(?i)href="([^"]+)"`)

// listVersions lists the version directories of a module (Ivy layout, or a
// Maven layout without maven-metadata.xml) from the server's HTML directory listing (Artifactory, Nexus, nginx autoindex and
// S3-style listings all link each revision as "<revision>/").
func (c *Client) listVersions(ctx context.Context, repo model.Repository, declared bool, dir *url.URL) ([]string, error) {
	listing := *dir
	resp, hint, err := c.get(ctx, repo, declared, &listing)
	if err != nil {
		return nil, &Error{message: "listing request failed: " + redactURLs(err.Error()) + c.settings.proxyHintFor(&listing, repo), cause: err}
	}
	defer resp.Body.Close()
	switch c.notFoundStatus(resp.StatusCode) {
	case http.StatusNotFound:
		return nil, nil
	case http.StatusOK:
	default:
		// The listing is jvmup's own request, which no tool makes
		// (rjeNotFound is for the tool's): fetch decides on its status.
		return nil, &Error{StatusCode: resp.StatusCode, message: fmt.Sprintf("listing request returned HTTP %d", resp.StatusCode) + hint}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBufferedBody+1))
	if err != nil {
		return nil, &Error{message: "listing read failed", cause: err}
	}
	if len(body) > maxBufferedBody {
		// Versions after the cut would be missing without a word (#285).
		return nil, &Error{message: fmt.Sprintf("directory listing is larger than %d MiB", maxBufferedBody>>20)}
	}
	// Resolve each link against the final (post-redirect) listing URL and keep
	// only direct child directories of it, so links to sibling modules, parents
	// or other hosts can never become versions.
	base := resp.Request.URL
	basePath := strings.TrimRight(base.Path, "/") + "/"
	seen := map[string]bool{}
	var vs []string
	for _, m := range hrefPattern.FindAllSubmatch(body, -1) {
		ref, err := url.Parse(html.UnescapeString(string(m[1])))
		if err != nil {
			continue
		}
		target := base.ResolveReference(ref)
		if target.Host != base.Host || !strings.HasPrefix(target.Path, basePath) {
			continue
		}
		rest := strings.TrimPrefix(target.Path, basePath)
		name, tail, _ := strings.Cut(rest, "/")
		if tail != "" || !strings.HasSuffix(rest, "/") {
			continue // not a direct child directory
		}
		// Revisions start with a digit; this skips "scala_2.12/" and friends.
		if name == "" || name[0] < '0' || name[0] > '9' || seen[name] {
			continue
		}
		seen[name] = true
		vs = append(vs, name)
	}
	return vs, nil
}

// Relocation is the new coordinate a relocation POM points to.
type Relocation struct {
	Group    string `json:"group"`
	Artifact string `json:"artifact"`
	Version  string `json:"version"`
}

// Relocation reads the POM of group:artifact:version in a Maven-layout
// repository and returns its distributionManagement relocation, or nil when
// the POM declares none. Coordinates the relocation omits, or whose
// ${...} placeholders cannot be resolved, keep their values. Parent POMs
// are looked for in parentRepos, in order (repo first when they lack it).
// In a Maven build a POM whose parent is not a pom (mavenRejects) has no
// relocation. The POM is read once per client and shared with
// MavenPrerequisite.
func (c *Client) Relocation(ctx context.Context, repo model.Repository, group, artifact, version string, parentRepos ...model.Repository) (*Relocation, error) {
	if repo.Ivy() {
		return nil, nil
	}
	doc, err := c.pom(ctx, repo, group, artifact, version)
	if doc == nil || err != nil || doc.relocation == nil {
		return nil, err
	}
	if c.opts.Tool == "maven" && c.mavenRejects(ctx, pomAt{repo, parentRepos, group, artifact, version}, doc) {
		return nil, nil
	}
	// Placeholders are resolved as Maven does, also those mixed with text
	// (${project.version}-new): from built-in values, the POM's properties
	// and its parents'. The text around a placeholder must use only the
	// characters the field allows (${major}.${minor} is fine). An omitted
	// value, or one that cannot be resolved (Maven would keep the ${...}
	// text), keeps the original.
	ok := true
	value := func(v, original string, chars func(string) bool) string {
		v = strings.TrimSpace(v)
		for _, text := range pomProperty.Split(v, -1) {
			if text != "" && !chars(text) {
				ok = false
			}
		}
		if v == "" {
			return original
		}
		if strings.Contains(v, "${") {
			// A parent POM that cannot be read leaves the value unresolved.
			if v, _ = c.resolve(ctx, pomAt{repo, parentRepos, group, artifact, version}, doc, v); v == "" {
				return original
			}
		}
		return v
	}
	rel := &Relocation{
		Group:    value(doc.relocation.Group, group, mavenID.MatchString),
		Artifact: value(doc.relocation.Artifact, artifact, mavenID.MatchString),
		Version:  value(doc.relocation.Version, version, versionChars),
	}
	if !ok || *rel == (Relocation{group, artifact, version}) || !rel.valid() {
		return nil, nil
	}
	return rel, nil
}

// mavenID is what Maven accepts as a groupId or artifactId.
var mavenID = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)

// valid reports whether the relocation is a Maven coordinate, so that it can
// be printed in a "(moved to ...)" label: the group and artifact match
// Maven's id pattern, and the version has none of the characters Maven bans
// in a version (\/:"<>|?*) and no tab, newline or other unprintable
// character. Maven itself refuses a relocation with a control character, a
// slash, a backslash, a colon or "..".
func (r Relocation) valid() bool {
	return validID(r.Group) && validID(r.Artifact) && validVersion(r.Version)
}

func validID(s string) bool { return s != ".." && mavenID.MatchString(s) }

func validVersion(s string) bool { return s != "" && s != ".." && versionChars(s) }

// versionChars reports whether s has only characters Maven allows in a
// version.
func versionChars(s string) bool {
	for _, c := range s {
		if strings.ContainsRune(`\/:"<>|?*`, c) || !unicode.IsPrint(c) {
			return false
		}
	}
	return true
}

// scopeKey holds a request's credScope in its context: that of the
// repository the build declared, which a mirror replaces.
type scopeKey struct{}

func scopeOf(ctx context.Context) credScope {
	sc, _ := ctx.Value(scopeKey{}).(credScope)
	return sc
}

// ModuleStop says why the build tool stops before it resolves the
// dependencies of module m, "" when it does not: a stop of the whole build
// (BuildStop) stops every module, and rules_jvm_external's coursier stops
// at a ~/.netrc it cannot parse for each install that reads it, whichever
// repositories the install shares with others.
func (c *Client) ModuleStop(m model.Module) string {
	if stop := c.BuildStop(); stop != "" {
		return stop
	}
	if c.initErr != nil || c.settings.netrcStop == "" || !slices.Contains(c.settings.bazelNetrcModules, m.Name) {
		return ""
	}
	return c.settings.netrcStop
}

// BuildStop says why the build tool stops before it resolves anything, ""
// when it does not: for Bazel, Bazelisk's error, a .bazelrc Bazel stops
// at, the .netrc of its archive downloads or a lock file it refuses.
func (c *Client) BuildStop() string {
	c.once.Do(c.init)
	return c.settings.stop
}
