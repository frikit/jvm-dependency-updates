package metadata

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode"
)

// A proxy's host is shown in messages: the hint of a failed lookup, and
// net/http's own error when it cannot resolve or reach the host. A setting
// that holds something else in its place, such as user:password@host in
// -Dhttp.proxyHost, would show it there, and ask DNS for it. No build tool
// can use such a proxy either, so the requests through it fail before they
// are sent, with a message that names the setting and leaves its value out
// (#115).

// namesProxyHost reports whether host, as a proxy's setting gives it (an
// IPv6 address with or without its brackets), can be a host: an IP address,
// or a name of letters, digits, dots, hyphens and underscores.
func namesProxyHost(host string) bool {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return host != "" && !strings.ContainsFunc(host, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != '.' && r != '-' && r != '_'
	})
}

// unusable is why no request goes through the proxy d: its own error, or a
// host that cannot be one. "" when requests may.
func (d *proxyDef) unusable() string {
	if d.err != "" {
		return d.err
	}
	// The host is what stands before the last colon, as proxyURL and
	// jvmProxy join it to the port.
	host := d.proxy.Host
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	if !namesProxyHost(host) {
		return noProxyHost(d.source)
	}
	return ""
}

// cutProxyPort stands in place of a proxy's port that is a part of a user or
// password (hideRJEProxyHost): whatever gives the proxy's host, no request
// goes through a proxy with it, and no message shows it (jvmProxyPort).
const cutProxyPort = "part of a user or password"

// noProxyHost is the message for a proxy whose host, from source, is none.
func noProxyHost(source string) string {
	return "the proxy's host from " + source + " is not a host name, so every request through it fails (its value may hold a password, and is not shown)"
}

// proxyURLCut reports whether raw, a proxy's URL that was read as host and
// port (-1 when it gives none), has its last @ anywhere but before that
// host. A /, ? or # in a user or password ends the URL's authority: what
// stands before it, the start of the user or password, is then read as the
// host, or a password's first digits as the port. It is decided from the
// value as written, as what was read of it is already cut. An @ in the
// URL's path counts too: a proxy needs no path.
func proxyURLCut(raw, host string, port int) bool {
	i := strings.LastIndexByte(raw, '@')
	if i < 0 {
		return false
	}
	rest := strings.TrimSpace(raw[i+1:])
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		rest = rest[:j]
	}
	host = strings.Trim(host, "[]")
	if strings.HasPrefix(rest, "[") {
		j := strings.IndexByte(rest, ']')
		if j < 0 {
			return true
		}
		if !strings.EqualFold(rest[1:j], host) {
			return true
		}
		rest = rest[j+1:]
	} else {
		if len(rest) < len(host) || !strings.EqualFold(rest[:len(host)], host) {
			return true
		}
		rest = rest[len(host):]
	}
	if rest == "" || rest == ":" {
		return port != -1
	}
	n, err := strconv.Atoi(strings.TrimPrefix(rest, ":"))
	return rest[0] != ':' || err != nil || n != port
}

// environmentProxy is the proxy net/http takes for req from HTTPS_PROXY or
// HTTP_PROXY (http.ProxyFromEnvironment); nil for none. Its errors name the
// variables and never show a value: one net/http cannot read, or whose host
// is not certain to be one (namesProxyHost, proxyURLCut).
func environmentProxy(req *http.Request) (*url.URL, error) {
	const names = "HTTPS_PROXY / HTTP_PROXY"
	p, err := http.ProxyFromEnvironment(req)
	if err != nil {
		return nil, errors.New("the proxy from " + names + " is not a URL jvmup can read, so every request through it fails (its value may hold a password, and is not shown)")
	}
	if p == nil {
		return nil, nil
	}
	port := -1
	if n, err := strconv.Atoi(p.Port()); err == nil {
		port = n
	}
	cut := false
	for _, k := range proxyEnvVars {
		if raw := os.Getenv(k); envProxyIs(raw, p) {
			cut = cut || proxyURLCut(raw, p.Hostname(), port)
		}
	}
	host := p.Host
	if p.Port() != "" || strings.HasSuffix(host, ":") {
		host = host[:strings.LastIndexByte(host, ':')]
	}
	if cut || !namesProxyHost(host) {
		return nil, errors.New("the proxy's host from " + names + " is not a host name, or a /, ? or # in its user or password ends it early (write them as %2F, %3F and %23), so every request through it fails (its value may hold a password, and is not shown)")
	}
	return p, nil
}

// envProxyIs reports whether net/http reads the variable's value raw as p
// (httpproxy.parseProxy: a value without a scheme is an http:// one).
func envProxyIs(raw string, p *url.URL) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if u, err = url.Parse("http://" + raw); err != nil {
			return false
		}
	}
	return u.String() == p.String()
}
