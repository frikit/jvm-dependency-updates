package metadata

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const useProxyMetadata = `<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`

// Ivy over the JDK follows up to http.maxRedirects redirects, 20 unless
// set: the 20th fails ("Server redirected too many times (20)"; observed
// with JDK 21 and 25, and with -Dhttp.maxRedirects=3 the 3rd). Ivy
// over Apache HttpClient follows 50 (#176), other clients keep net/http's
// 10 (#70).
func TestIvyJDKRedirectLimit(t *testing.T) {
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		client, toolOptions string
		redirects           int
		ok                  bool
	}{
		{model.ClientIvy, "", 19, true},
		{model.ClientIvy, "", 20, false},
		{model.ClientIvy, "-Dhttp.maxRedirects=3", 2, true},
		{model.ClientIvy, "-Dhttp.maxRedirects=3", 3, false},
		{model.ClientIvy, "-Dhttp.maxRedirects=0x3", 3, false},
		{model.ClientIvy, "-Dhttp.maxRedirects=three", 19, true},
		{model.ClientIvyHTTPClient, "", 50, true},
		{model.ClientIvyHTTPClient, "", 51, false},
		{"", "", 10, false},
	} {
		t.Run(fmt.Sprintf("%s %s %d", tc.client, tc.toolOptions, tc.redirects), func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.toolOptions)
			// Ant's own, read after it.
			t.Setenv("JDK_JAVA_OPTIONS", "")
			t.Setenv("ANT_OPTS", "")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("n"))
				if n < tc.redirects {
					http.Redirect(w, r, r.URL.Path+"?n="+strconv.Itoa(n+1), http.StatusFound)
					return
				}
				io.WriteString(w, useProxyMetadata)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant"})
			got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			if ok := err == nil && slices.Equal(got, []string{"1.0"}); ok != tc.ok {
				t.Errorf("versions %q, %v; want found: %v", got, err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "too many redirects") {
				t.Errorf("error %v", err)
			}
		})
	}
}

// sbt's exporter reports the http.maxRedirects of sbt's JVM with its proxy
// properties; Ivy's requests (useCoursier := false) follow it (#97).
func TestIvyJDKRedirectLimitFromSbt(t *testing.T) {
	unsetRepoEnv(t, "corp")
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	for _, tc := range []struct {
		props     model.JVMProperties
		redirects int
		ok        bool
	}{
		{model.JVMProperties{"http.maxRedirects": "3"}, 2, true},
		{model.JVMProperties{"http.maxRedirects": "3"}, 3, false},
		{model.JVMProperties{}, 19, true},
	} {
		t.Run(fmt.Sprintf("%v %d", tc.props, tc.redirects), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("n"))
				if n < tc.redirects {
					http.Redirect(w, r, r.URL.Path+"?n="+strconv.Itoa(n+1), http.StatusFound)
					return
				}
				io.WriteString(w, useProxyMetadata)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Build: &model.BuildConfig{ProxyProperties: tc.props}})
			got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			if ok := err == nil && slices.Equal(got, []string{"1.0"}); ok != tc.ok {
				t.Errorf("versions %q, %v; want found: %v", got, err, tc.ok)
			}
		})
	}
}

// Ivy over the JDK counts each 401 its Authenticator answers as a redirect,
// in one budget with the redirects before and after it: with
// -Dhttp.maxRedirects=3, one redirect and a 401 send the credentials, two
// leave the 401 as the answer and send nothing, and a redirect after the
// 401 fails (observed with JDK 21 against a logging server). HttpClient's
// redirects are its own (#97).
func TestIvyJDKRedirectBudgetCountsAuth(t *testing.T) {
	unsetRepoEnv(t, "corp")
	t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.maxRedirects=3")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("ANT_OPTS", "")
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "iu", Password: "ip", Ivy: true, Source: "ivysettings.xml"}}
	for _, tc := range []struct {
		client           string
		before, after    int // redirects before and after the 401
		ok               bool
		requests, authed int
	}{
		{model.ClientIvy, 1, 0, true, 3, 1},
		{model.ClientIvy, 2, 0, false, 3, 0},
		{model.ClientIvy, 1, 1, false, 3, 1},
		{model.ClientIvyHTTPClient, 2, 0, true, 4, 1},
	} {
		t.Run(fmt.Sprintf("%s %d+%d", tc.client, tc.before, tc.after), func(t *testing.T) {
			var mu sync.Mutex
			var requests, authed int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests++
				if r.Header.Get("Authorization") != "" {
					authed++
				}
				mu.Unlock()
				n, _ := strconv.Atoi(r.URL.Query().Get("n"))
				switch {
				case n < tc.before:
					http.Redirect(w, r, r.URL.Path+"?n="+strconv.Itoa(n+1), http.StatusFound)
				case r.Header.Get("Authorization") == "":
					w.Header().Set("WWW-Authenticate", `Basic realm="R"`)
					w.WriteHeader(http.StatusUnauthorized)
				case n < tc.before+tc.after:
					http.Redirect(w, r, r.URL.Path+"?n="+strconv.Itoa(n+1), http.StatusFound)
				default:
					io.WriteString(w, useProxyMetadata)
				}
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			if ok := err == nil && slices.Equal(got, []string{"1.0"}); ok != tc.ok {
				t.Errorf("versions %q, %v; want found: %v", got, err, tc.ok)
			}
			mu.Lock()
			defer mu.Unlock()
			if requests != tc.requests || authed != tc.authed {
				t.Errorf("%d requests, %d with credentials; want %d, %d", requests, authed, tc.requests, tc.authed)
			}
		})
	}
}

// seenRequest is what a test proxy got: the request line's method and
// target, the Host and Authorization headers.
type seenRequest struct{ method, target, host, auth string }

// useProxyHost is a server that a 305 names: it records each request and
// tunnels a CONNECT to its target; answer serves the rest.
func useProxyHost(t *testing.T, answer func(w io.Writer, r *http.Request)) (string, func() []seenRequest) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var mu sync.Mutex
	var seen []seenRequest
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				mu.Lock()
				seen = append(seen, seenRequest{r.Method, r.RequestURI, r.Host, r.Header.Get("Authorization")})
				mu.Unlock()
				if r.Method != http.MethodConnect {
					answer(conn, r)
					return
				}
				dst, err := net.Dial("tcp", r.Host)
				if err != nil {
					io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
					return
				}
				defer dst.Close()
				io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
				go io.Copy(dst, conn)
				io.Copy(conn, dst)
			}()
		}
	}()
	return l.Addr().String(), func() []seenRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]seenRequest(nil), seen...)
	}
}

func metadataAnswer(w io.Writer, _ *http.Request) {
	fmt.Fprintf(w, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(useProxyMetadata), useProxyMetadata)
}

// Ivy over the JDK answers a 305 Use Proxy by sending the same request to
// the Location's host and port, over http as to the repository (the path
// only, the repository's Host header), over https through a CONNECT
// tunnel, without the credentials its Authenticator sent; only the next
// request goes there. A Location on another scheme, or none, leaves the
// 305 as the answer, and a relative one names the repository again, up to
// the redirect limit (observed with JDK 21 and 25 against a logging
// server) (#70).
func TestIvyJDKUseProxy(t *testing.T) {
	unsetRepoEnv(t, "corp")
	const path = "/m2/g/a/maven-metadata.xml"
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "iu", Password: "ip", Ivy: true, Source: "ivysettings.xml"}}
	for _, tc := range []struct {
		name, client string
		https, auth  bool
		location     func(proxy string) string
		then         func(w io.Writer, r *http.Request)
		ok           bool
		proxied      []string // the request lines the 305's host got
		origin       int      // requests the repository got, 0 for any
	}{
		{name: "over http", client: model.ClientIvy, location: func(p string) string { return "http://" + p + "/" }, ok: true,
			proxied: []string{"GET " + path}},
		{name: "over https", client: model.ClientIvy, https: true, location: func(p string) string { return "https://" + p }, ok: true,
			proxied: []string{"CONNECT"}},
		{name: "without the Authenticator's credentials", client: model.ClientIvy, auth: true, location: func(p string) string { return "http://" + p }, ok: true,
			proxied: []string{"GET " + path}},
		{name: "another scheme", client: model.ClientIvy, location: func(p string) string { return "https://" + p }, origin: 1},
		{name: "no Location", client: model.ClientIvy, location: func(string) string { return "" }, origin: 1},
		{name: "relative", client: model.ClientIvy, location: func(string) string { return "/elsewhere" }, origin: 20},
		{name: "the next redirect goes direct", client: model.ClientIvy, location: func(p string) string { return "http://" + p },
			then: func(w io.Writer, r *http.Request) {
				io.WriteString(w, "HTTP/1.1 302 Found\r\nLocation: "+r.URL.Path+"?direct=1\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			}, ok: true, proxied: []string{"GET " + path}, origin: 2},
		{name: "not over HttpClient", client: model.ClientIvyHTTPClient, location: func(p string) string { return "http://" + p }, origin: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := tc.then
			if answer == nil {
				answer = metadataAnswer
			}
			proxy, proxied := useProxyHost(t, answer)
			var mu sync.Mutex
			var origin int
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				origin++
				n := origin
				mu.Unlock()
				switch {
				case r.URL.Path != path:
					http.NotFound(w, r)
				case r.URL.Query().Get("direct") == "1" || tc.https && n > 1:
					// Over https the tunnel reaches the repository again.
					io.WriteString(w, useProxyMetadata)
				case tc.auth && r.Header.Get("Authorization") == "":
					w.Header().Set("WWW-Authenticate", `Basic realm="R"`)
					w.WriteHeader(http.StatusUnauthorized)
				default:
					if loc := tc.location(proxy); loc != "" {
						w.Header().Set("Location", loc)
					}
					w.WriteHeader(http.StatusUseProxy)
				}
			})
			var srv *httptest.Server
			if tc.https {
				srv = httptest.NewTLSServer(h)
			} else {
				srv = httptest.NewServer(h)
			}
			t.Cleanup(srv.Close)
			opts := Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant"}
			if tc.auth {
				opts.Build = &model.BuildConfig{Credentials: creds}
			}
			c := NewClient(opts)
			trust(c, srv)
			got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			if ok := err == nil && slices.Equal(got, []string{"1.0"}); ok != tc.ok {
				t.Errorf("versions %q, %v; want found: %v", got, err, tc.ok)
			}
			var lines []string
			for _, r := range proxied() {
				line := r.method
				if r.method != http.MethodConnect {
					line += " " + r.target
					if r.host != strings.TrimPrefix(srv.URL, "http://") {
						t.Errorf("Host %q, want the repository's", r.host)
					}
				} else if r.target != strings.TrimPrefix(srv.URL, "https://") {
					t.Errorf("CONNECT %q, want the repository", r.target)
				}
				if r.auth != "" {
					t.Errorf("the 305's host got Authorization %q", r.auth)
				}
				lines = append(lines, line)
			}
			if !slices.Equal(lines, tc.proxied) {
				t.Errorf("the 305's host got %q, want %q", lines, tc.proxied)
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.origin != 0 && origin != tc.origin {
				t.Errorf("the repository got %d requests, want %d", origin, tc.origin)
			}
		})
	}
}

// The request that follows a 305 repeats the request line of the one the
// 305 answered, also when a redirect led to a path the JDK requests as
// written: the path only, or the whole URL behind a configured HTTP proxy
// (observed with JDK 21 and 25 against logging servers) (#176).
func TestIvyJDKUseProxyAsWritten(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "corp")
	named, seen := rawServer(t, nil)
	first, lines := rawServer(t, map[string]string{
		"/m2/":   "/s p|x/g/a/maven-metadata.xml",
		"/s p|x": "305 http://" + named + "/",
	})
	for _, tc := range []struct{ name, options, repo, line string }{
		{"direct", "", "http://" + first, "GET "},
		{"proxied", "-Dhttp.proxyHost={host} -Dhttp.proxyPort={port}", "http://repo.example.invalid", "GET http://repo.example.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines()
			seen()
			host, port, err := net.SplitHostPort(first)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("JAVA_TOOL_OPTIONS", strings.NewReplacer("{host}", host, "{port}", port).Replace(tc.options))
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant"})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: tc.repo + "/m2/", Client: model.ClientIvy}, "g", "a"); err != nil {
				t.Errorf("error %v", err)
			}
			const file = "/g/a/maven-metadata.xml HTTP/1.1"
			if got, want := lines(), []string{tc.line + "/m2" + file, tc.line + "/s p|x" + file}; !slices.Equal(got, want) {
				t.Errorf("the repository or the proxy got\n%q\nwant\n%q", got, want)
			}
			if got, want := seen(), []string{tc.line + "/s p|x" + file}; !slices.Equal(got, want) {
				t.Errorf("the 305's host got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// Behind a configured HTTP proxy, the host a 305 names gets the request
// line the proxy got, the whole URL, also when that host answers with
// another 305; the redirect after it goes through the configured proxy
// again. The proxy's own credentials go to the configured proxy only
// (observed with JDK 21 and 25 against logging servers) (#211).
func TestIvyJDKUseProxyBehindProxy(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "corp")
	const file = "/m2/g/a/maven-metadata.xml"
	var mu sync.Mutex
	var got []string
	serve := func(name string, answer func(r *http.Request) (status int, loc string)) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, strings.TrimSpace(name+" "+r.RequestURI+" "+r.Host+" "+r.Header.Get("Proxy-Authorization")))
			mu.Unlock()
			status, loc := answer(r)
			switch status {
			case http.StatusOK:
				io.WriteString(w, useProxyMetadata)
				return
			case http.StatusProxyAuthRequired:
				w.Header().Set("Proxy-Authenticate", `Basic realm="p"`)
			default:
				w.Header().Set("Location", loc)
			}
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	second := serve("second", func(*http.Request) (int, string) { return http.StatusFound, "/m2/plain?x=1" })
	first := serve("first", func(*http.Request) (int, string) { return http.StatusUseProxy, second + "/" })
	proxy := serve("proxy", func(r *http.Request) (int, string) {
		switch {
		case r.Header.Get("Proxy-Authorization") == "":
			return http.StatusProxyAuthRequired, ""
		case r.URL.Path == "/m2/plain":
			return http.StatusOK, ""
		}
		return http.StatusUseProxy, first
	})
	host, port, err := net.SplitHostPort(strings.TrimPrefix(proxy, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("ANT_OPTS", "")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Build: &model.BuildConfig{ProxyProperties: model.JVMProperties{
		"http.proxyHost": host, "http.proxyPort": port, "http.proxyUser": "pu", "http.proxyPassword": "pp"}}})
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid:8081/m2/", Client: model.ClientIvy}
	if vs, err := c.Versions(t.Context(), repo, "g", "a"); err != nil || !slices.Equal(vs, []string{"1.0"}) {
		t.Errorf("versions %q, %v", vs, err)
	}
	const url, at = " http://repo.example.invalid:8081", " repo.example.invalid:8081"
	auth := " " + basicBytes("pu:pp")
	want := []string{
		"proxy" + url + file + at,
		"proxy" + url + file + at + auth,
		"first" + url + file + at,
		"second" + url + file + at,
		"proxy" + url + "/m2/plain?x=1" + at + auth,
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
}

// A 305 that is not followed keeps its code and Location.
func TestRestoreUseProxy(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://repo.example/m2/x", nil)
	resp := &http.Response{StatusCode: http.StatusUseProxy, Status: "305 Use Proxy", Header: http.Header{"Location": {"http://proxy.example"}}}
	asUseProxy(req, resp)
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "http://repo.example/m2/x" || resp.Header.Get(useProxyHeader) != "proxy.example:80" {
		t.Fatalf("converted %d %q", resp.StatusCode, resp.Header)
	}
	restoreStatus(resp)
	if resp.StatusCode != http.StatusUseProxy || resp.Header.Get("Location") != "http://proxy.example" || resp.Header.Get(useProxyHeader) != "" || resp.Header.Get(useProxyLocHeader) != "" {
		t.Errorf("restored %d %q", resp.StatusCode, resp.Header)
	}
	if followUseProxy(&http.Request{Header: http.Header{}}) {
		t.Error("followed without a response")
	}
}

// Only a 305 that the repository sent to Ivy over the JDK goes elsewhere:
// a repository's own Jvmup-Use-Proxy header on another answer is ignored
// (#70).
func TestUseProxyMarkerFromRepository(t *testing.T) {
	unsetRepoEnv(t, "corp")
	for _, client := range []string{model.ClientIvy, ""} {
		t.Run(client, func(t *testing.T) {
			proxy, proxied := useProxyHost(t, metadataAnswer)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("next") == "" {
					w.Header().Set(useProxyHeader, proxy)
					w.Header().Set(useProxyLocHeader, "http://"+proxy)
					http.Redirect(w, r, r.URL.Path+"?next=1", http.StatusFound)
					return
				}
				io.WriteString(w, useProxyMetadata)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant"})
			got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: client}, "g", "a")
			if err != nil || !slices.Equal(got, []string{"1.0"}) {
				t.Errorf("versions %q, %v", got, err)
			}
			if p := proxied(); len(p) != 0 {
				t.Errorf("the named host got %+v", p)
			}
		})
	}
}

// The request after a 305 goes to a host the answer named, without the
// repository's own headers either (#70).
func TestUseProxyDropsRepositoryHeaders(t *testing.T) {
	unsetRepoEnv(t, "corp")
	var mu sync.Mutex
	var tokens []string
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			r, err := http.ReadRequest(bufio.NewReader(conn))
			if err == nil {
				mu.Lock()
				tokens = append(tokens, "proxy:"+r.Header.Get("X-Token"))
				mu.Unlock()
				metadataAnswer(conn, r)
			}
			conn.Close()
		}
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokens = append(tokens, "origin:"+r.Header.Get("X-Token"))
		mu.Unlock()
		w.Header().Set("Location", "http://"+l.Addr().String())
		w.WriteHeader(http.StatusUseProxy)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Host: host, Headers: map[string]string{"X-Token": "t0ken"}, Source: "test"}}}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Build: build})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(tokens, []string{"origin:t0ken", "proxy:"}) {
		t.Errorf("X-Token: %q", tokens)
	}
}
