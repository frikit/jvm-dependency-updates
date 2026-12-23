package metadata

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The JDK's HttpURLConnection, over which Ivy reads in Ant, Grape and sbt
// (model.ClientIvy), follows a redirect chain up to http.maxRedirects (20
// unless set): the 20th redirect fails ("Server redirected too many times
// (20)"). It answers a 305 Use Proxy by sending the same request again to
// the host and port of the Location, as a proxy for that one request, and
// counts it as a redirect. Observed with JDK 21 and 25 against a logging
// server (followRedirect0 in JDK 21) (#70):
//
//   - a Location on another scheme, or none, leaves the 305 as the answer;
//     a relative one names the repository's own host;
//   - without a port, the scheme's default (HttpClient.newHttpProxy);
//   - over http the request goes to that host as it went before, with the
//     same request line and the repository's Host header: the path only,
//     or the whole URL when it went through a configured HTTP proxy (#211);
//     over https through a CONNECT tunnel to the repository;
//   - credentials the JDK's Authenticator answered a challenge with do not
//     go along (Ivy's are all such);
//   - the next redirect goes as any request does, not through that host.

// jdkMaxRedirects is the JDK's default http.maxRedirects.
const jdkMaxRedirects = 20

// jdkRedirectLimit is the http.maxRedirects of the build tool's JVM, as
// far as jvmup sees its system properties, else the JDK's default. The JDK
// reads it with Integer.getInteger, so a value Integer.decode cannot read
// is the default.
func jdkRedirectLimit(props map[string]jvmProperty) int {
	if p, ok := props["http.maxRedirects"]; ok {
		if n, ok := jvmInteger(p.value); ok {
			return int(n)
		}
	}
	return jdkMaxRedirects
}

// maxRedirects is how many requests a lookup of repo may make before a
// redirect fails: net/http's 10; for Ivy over the JDK the JDK's limit; for
// Ivy over Apache HttpClient 51, as it follows 50 redirects (observed with
// Ivy 2.6.0 over HttpClient 4.5.14 against a logging server) (#176).
func (c *Client) maxRedirects(repo model.Repository) int {
	if repo.Client == model.ClientIvy {
		if c.settings.jdkRedirects != nil {
			return *c.settings.jdkRedirects
		}
		return jdkMaxRedirects
	}
	if repo.Client == model.ClientIvyHTTPClient {
		return 51
	}
	return 10
}

// jdkHopsKey holds, in the context of one lookup by Ivy over the JDK, the
// count of the redirects it followed and the 401s it answered so far.
type jdkHopsKey struct{}

// withJDKHops gives ctx a fresh count (jdkHop).
func withJDKHops(ctx context.Context) context.Context {
	return context.WithValue(ctx, jdkHopsKey{}, new(int))
}

// jdkHop takes one step of the JDK's redirect budget, if ctx has one: it
// reports false, taking nothing, when max steps are already used up or
// this one would use the last. HttpURLConnection counts a 401 it answers
// with its Authenticator as a redirect, in one budget with the redirects
// of the same request, and stops when the count reaches http.maxRedirects:
// a redirect then fails ("Server redirected too many times"), and a 401
// stays the answer (getResponseCode gives 401). Observed with JDK 21 and
// -Dhttp.maxRedirects=3: two redirects and a 401 end at the 401 without
// credentials sent, one redirect and a 401 send them (#97).
func jdkHop(ctx context.Context, max int) bool {
	n, ok := ctx.Value(jdkHopsKey{}).(*int)
	if !ok {
		return true
	}
	if *n+1 >= max {
		return false
	}
	*n++
	return true
}

// useProxyKey holds, in the context of the request that follows a 305 Use
// Proxy, the host:port it goes to.
type useProxyKey struct{}

// Headers that carry a 305, which goes on as a 307 to the same URL
// (asUseProxy), through net/http's redirects: where the request goes, and
// the Location as the repository sent it. Never sent.
const (
	useProxyHeader    = "Jvmup-Use-Proxy"
	useProxyLocHeader = "Jvmup-Use-Proxy-Location"
)

// asUseProxy turns resp, Ivy over the JDK's answer 305 to req, into a 307
// back to req's URL that names, in useProxyHeader, the host and port the
// JDK sends the request to next; net/http then follows it as a redirect,
// counted with the others, and followUseProxy routes it.
func asUseProxy(req *http.Request, resp *http.Response) {
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusUseProxy || loc == "" {
		return
	}
	to, err := req.URL.Parse(loc)
	if err != nil || !strings.EqualFold(to.Scheme, req.URL.Scheme) || to.Hostname() == "" {
		return
	}
	port := to.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(to.Scheme, "https") {
			port = "443"
		}
	}
	resp.Header.Set(useProxyHeader, net.JoinHostPort(to.Hostname(), port))
	resp.Header.Set(useProxyLocHeader, loc)
	resp.Header.Set("Location", req.URL.String())
	resp.StatusCode = http.StatusTemporaryRedirect
}

// restoreUseProxy gives a 305 that went on as a 307 its own code and
// Location again.
func restoreUseProxy(resp *http.Response) {
	if resp == nil || resp.Header.Get(useProxyHeader) == "" {
		return
	}
	resp.StatusCode = http.StatusUseProxy
	resp.Header.Set("Location", resp.Header.Get(useProxyLocHeader))
	resp.Header.Del(useProxyHeader)
	resp.Header.Del(useProxyLocHeader)
}

// followUseProxy prepares req, net/http's next request after a 305 that
// asUseProxy turned into a 307, to go to the host the 305 named, without
// the credentials the JDK's Authenticator sent. It reports whether req
// follows such a 305.
func followUseProxy(req *http.Request) bool {
	if req.Response == nil {
		return false
	}
	addr := req.Response.Header.Get(useProxyHeader)
	if addr == "" {
		return false
	}
	// The same request line: a path the JDK requests as written stays so
	// (observed with JDK 21 and 25) (#176).
	if l, _ := req.Context().Value(locationKey{}).(*locationCreds); req.Response.Request != nil && l.written(req.Response.Request.URL) {
		u := *req.Response.Request.URL
		req.URL = &u
	}
	req.Header.Del("Authorization")
	setSent(req.Context(), false)
	*req = *req.WithContext(context.WithValue(req.Context(), useProxyKey{}, addr))
	return true
}

// newUseProxyTransport is the transport for the requests that follow a
// 305: like t, but each goes to the host the 305 named (useProxyKey) on a
// connection of its own: over http in the repository's place, or as an HTTP
// proxy, which gets the whole URL, when proxied says that the request goes
// through a configured one; over https as an HTTP proxy that gets a
// CONNECT. Either way without a proxy's credentials (observed with JDK 21
// and 25: the Proxy-Authorization of the request before is not sent).
func newUseProxyTransport(t *http.Transport, proxied func(*http.Request) bool) *http.Transport {
	u := t.Clone()
	u.DisableKeepAlives = true
	u.Proxy = func(req *http.Request) (*url.URL, error) {
		addr, _ := req.Context().Value(useProxyKey{}).(string)
		if addr == "" || !strings.EqualFold(req.URL.Scheme, "https") && !proxied(req) {
			return nil, nil
		}
		return &url.URL{Scheme: "http", Host: addr}, nil
	}
	u.GetProxyConnectHeader, u.OnProxyConnectResponse = nil, nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	u.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if to, ok := ctx.Value(useProxyKey{}).(string); ok {
			addr = to
		}
		return dialer.DialContext(ctx, network, addr)
	}
	return u
}
