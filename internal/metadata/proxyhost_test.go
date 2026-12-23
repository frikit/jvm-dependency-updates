package metadata

import (
	"net/http"
	"net/url"
	"testing"
)

// What a proxy's host may be: any name a build may use, but nothing with a
// character that ends or starts another part of a URL (#115).
func TestNamesProxyHost(t *testing.T) {
	for _, h := range []string{"proxy", "proxy.example", "proxy.example.", "proxy_1.corp-a.example", "127.0.0.1", "::1", "[::1]", "fe80::1%en0", "[fe80::1%en0]", "bücher.example"} {
		if !namesProxyHost(h) {
			t.Errorf("%q is a host", h)
		}
	}
	for _, h := range []string{"", "[]", "user@proxy.example", "user:pass", "proxy.example:3128", "http://proxy.example", "a/b", "a?b", "a#b", "a%40b", "a b", "[a:b]"} {
		if namesProxyHost(h) {
			t.Errorf("%q is no host", h)
		}
	}
}

// The host and port are those after the last @ of the value as written, or
// parts of the user or password (#115).
func TestProxyURLCut(t *testing.T) {
	for _, tc := range []struct {
		raw, host string
		port      int
		want      bool
	}{
		{"http://proxy.example:3128", "proxy.example", 3128, false},
		{"http://u:p@proxy.example:3128", "proxy.example", 3128, false},
		{"http://u:p@PROXY.example:03128/", "proxy.example", 3128, false},
		{" http://u:p@proxy.example ", "proxy.example", -1, false},
		{"http://u:p@proxy.example:", "proxy.example", -1, false},
		{"http://u:p@[::1]:3128/x", "::1", 3128, false},
		{"http://u:p@[::1]", "[::1]", -1, false},
		{"http://token/x@proxy.example:3128", "token", -1, true},
		{"http://prox/x@proxy.example:3128", "prox", -1, true},
		{"http://u:123/x@proxy.example:3128", "u", 123, true},
		{"http://proxy.example:123/x@proxy.example:3128", "proxy.example", 123, true},
		{"http://proxy.example/x@proxy.example:3128", "proxy.example", -1, true},
		{"http://a@token/x@proxy.example:3128", "token", -1, true},
		{"http://token/x@[::1", "token", -1, true},
		{"http://token/x@[::1]:1", "token", -1, true},
	} {
		if got := proxyURLCut(tc.raw, tc.host, tc.port); got != tc.want {
			t.Errorf("%q read as %s, %d: cut %v, want %v", tc.raw, tc.host, tc.port, got, tc.want)
		}
	}
}

// A variable is the one net/http read when both give the same URL.
func TestEnvProxyIs(t *testing.T) {
	p, _ := url.Parse("http://u:p@proxy.example:3128")
	for raw, want := range map[string]bool{"u:p@proxy.example:3128": true, "http://u:p@proxy.example:3128": true, "http://proxy.example:3128": false, "": false, "http://%zz": false} {
		if got := envProxyIs(raw, p); got != want {
			t.Errorf("%q: %v", raw, got)
		}
	}
}

// A usable proxy goes on as before.
func TestProxyHostUsable(t *testing.T) {
	clearProxyEnv(t)
	for _, h := range []string{"proxy.example", "[::1]", "::1"} {
		s := settings{proxies: jvmProxies(map[string]jvmProperty{"http.proxyHost": {h, "X"}, "http.proxyPort": {"3128", "X"}}, "sbt")}
		req, _ := http.NewRequest(http.MethodGet, "http://repo.example/m2/", nil)
		if p, err := s.proxy(req); err != nil || p == nil || p.Port() != "3128" {
			t.Errorf("%s: proxy %v, error %v", h, p, err)
		}
	}
}
