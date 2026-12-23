package metadata

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Apache HttpClient requests a redirect's target without its empty path
// segments, a last one kept as a trailing slash, after it removed the dot
// segments (observed with Maven 3.8.8, 3.9.11 and 3.10.3, Gradle 9.9.4
// and Ivy 2.6.0 over HttpClient 4.5.14 against a logging server) (#176).
func TestHTTPClientTargetEmptySegments(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1/repo/g/a/maven-metadata.xml")
	for _, tc := range []struct{ loc, want string }{
		{"/repo//x/m.xml", "http://127.0.0.1:1/repo/x/m.xml"},
		{"/repo///x//m.xml", "http://127.0.0.1:1/repo/x/m.xml"},
		{"/repo/x//", "http://127.0.0.1:1/repo/x/"},
		{"/repo/x///", "http://127.0.0.1:1/repo/x/"},
		{"x//y", "http://127.0.0.1:1/repo/g/a/x/y"},
		{"http://127.0.0.1:2//x", "http://127.0.0.1:2/x"},
		{"/repo//x/m.xml?a//b", "http://127.0.0.1:1/repo/x/m.xml?a//b"},
		// normalizeSyntax removes dot segments with the empty ones still
		// there: a .. takes the empty segment before it (observed with
		// Maven 3.10.3).
		{"/repo/a//../m.xml", "http://127.0.0.1:1/repo/a/m.xml"},
	} {
		to, _, err := httpClientTarget(u, tc.loc)
		if err != nil || to.String() != tc.want {
			t.Errorf("%q: %v %v, want %q", tc.loc, to, err, tc.want)
		}
	}
	for in, want := range map[string]string{"/": "/", "//": "/", "/a": "/a", "/a/": "/a/", "/a//b": "/a/b", "///a": "/a"} {
		if got := withoutEmptySegments(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// The key, as HttpClient compares the targets, keeps them.
	_, k1, _ := httpClientTarget(u, "/y//z")
	_, k2, _ := httpClientTarget(u, "/y/z")
	if k1 == k2 {
		t.Errorf("/y//z and /y/z: both %q", k1)
	}
}

// A redirect to /y//z and then to /y/z requests /y/z twice, and is not
// circular: HttpClient compares the URIs with their empty segments
// (RedirectLocations) (#176).
func TestHTTPClientEmptySegmentsNotCircular(t *testing.T) {
	clearProxyEnv(t)
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.RequestURI)
		n := len(got)
		mu.Unlock()
		switch n {
		case 1:
			w.Header().Set("Location", "/y//z")
		case 2:
			w.Header().Set("Location", "/y/z")
		case 3:
			w.Header().Set("Location", "/y//z")
		default:
			w.Write([]byte(fixture))
			return
		}
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/x/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "circular redirect") {
		t.Errorf("error %v; want the third redirect, back to /y//z, circular", err)
	}
	want := []string{"/x/g/a/maven-metadata.xml", "/y/z", "/y/z"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
}

// Each client requests a Location's empty path segments as observed
// against a logging server: Apache HttpClient drops them, the JDK's
// HttpURLConnection keeps them (#176).
func TestRedirectEmptySegmentsAsTheTool(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	a, _, seen := locationCaseServer(t, map[string][]string{
		"es": {"/e//s//{rest}"},
		"et": {"/e//t//"},
	})
	for _, tc := range []struct {
		tool, version, client string
		want                  map[string]string
	}{
		{tool: "maven", version: "3.10.3", want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml", "et": "a /e/t/"}},
		{tool: "maven", version: "3.8.8", want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml"}},
		{tool: "gradle", version: "9.9.4", want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml"}},
		{tool: "ant", client: model.ClientIvyHTTPClient, want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml"}},
		{tool: "ant", client: model.ClientIvy, want: map[string]string{"es": "a /e//s//g/a/maven-metadata.xml", "et": "a /e//t//"}},
	} {
		for c, want := range tc.want {
			t.Run(tc.tool+tc.version+tc.client+"/"+c, func(t *testing.T) {
				seen()
				cl := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
				cl.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL + "/" + c + "/", Client: tc.client}, "g", "a")
				if got := seen(); !slices.Equal(got, []string{want}) {
					t.Errorf("requests %q, want %q", got, want)
				}
			})
		}
	}
}

// Ivy over the JDK follows 19 redirects of a request and fails on the
// 20th, Ivy over Apache HttpClient 50 and fails on the 51st (observed with
// Ivy 2.6.0 over the JDK 21 and over HttpClient 4.5.14 against a logging
// server); jvmup follows 9 for the other tools here (#176).
func TestIvyRedirectLimits(t *testing.T) {
	clearProxyEnv(t)
	var mu sync.Mutex
	requests := 0
	// /<n>/... redirects n times.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		first, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		var n int
		fmt.Sscan(first, &n)
		if n > 0 {
			w.Header().Set("Location", fmt.Sprintf("/%d/%s", n-1, rest))
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Write([]byte(fixture))
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		tool, client string
		redirects    int
		ok           bool
	}{
		{"ant", model.ClientIvy, 19, true},
		{"ant", model.ClientIvy, 20, false},
		{"sbt", model.ClientIvy, 20, false},
		{"ant", model.ClientIvyHTTPClient, 50, true},
		{"ant", model.ClientIvyHTTPClient, 51, false},
		{"leiningen", model.ClientIvyHTTPClient, 50, true},
		// The JDK's HttpClient gives JeKa the fifth 3xx, which it reports
		// (#176).
		{"jeka", "", 4, true},
		{"jeka", "", 5, false},
	} {
		t.Run(fmt.Sprintf("%s%s/%d", tc.tool, tc.client, tc.redirects), func(t *testing.T) {
			mu.Lock()
			requests = 0
			mu.Unlock()
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool})
			_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: fmt.Sprintf("%s/%d/", srv.URL, tc.redirects), Client: tc.client}, "g", "a")
			if ok := err == nil; ok != tc.ok {
				t.Errorf("error %v; want it to fail: %v", err, !tc.ok)
			}
			wantErr := "too many redirects"
			if tc.tool == "jeka" {
				wantErr = "HTTP 302"
			}
			if !tc.ok && (!strings.Contains(err.Error(), wantErr) || tc.tool == "jeka" && strings.Contains(err.Error(), "too many redirects")) {
				t.Errorf("error %v; want %s", err, wantErr)
			}
			// The answer with the redirect one too many is the last.
			want := tc.redirects + 1
			if !tc.ok {
				want = tc.redirects
			}
			mu.Lock()
			defer mu.Unlock()
			if requests != want {
				t.Errorf("%d requests, want %d", requests, want)
			}
		})
	}
}

// rawServer answers on a raw connection, which net/http's server would
// refuse for a space in the request target: a target whose path starts
// with a key of locs gets a 302 to that Location ({addr} its address; a 305
// when it starts with "305 "), any other the
// fixture, or "401" a Basic 401 when it sent no Authorization. It lists
// each request line, with +auth when it sent Authorization.
func rawServer(t *testing.T, locs map[string]string) (addr string, lines func() []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var got []string
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				br := bufio.NewReader(conn)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				auth := false
				for {
					h, err := br.ReadString('\n')
					if err != nil || h == "\r\n" {
						break
					}
					auth = auth || strings.HasPrefix(strings.ToLower(h), "authorization:")
				}
				line = strings.TrimSuffix(line, "\r\n")
				mu.Lock()
				if auth {
					got = append(got, line+" +auth")
				} else {
					got = append(got, line)
				}
				mu.Unlock()
				target := strings.TrimSuffix(strings.TrimPrefix(line, "GET "), " HTTP/1.1")
				if i := strings.Index(target, "://"); i >= 0 {
					target = target[i+3:]
					target = target[strings.IndexByte(target, '/'):]
				}
				for prefix, loc := range locs {
					if loc == "401" && strings.HasPrefix(target, prefix) && !auth {
						fmt.Fprint(conn, "HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm=\"R\"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
						return
					}
					if loc != "401" && strings.HasPrefix(target, prefix) {
						loc = strings.ReplaceAll(loc, "{addr}", ln.Addr().String())
						status := "302 Found"
						if to, ok := strings.CutPrefix(loc, "305 "); ok {
							status, loc = "305 Use Proxy", to
						}
						fmt.Fprintf(conn, "HTTP/1.1 %s\r\nLocation: %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status, loc)
						return
					}
				}
				fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(fixture), fixture)
			}()
		}
	}()
	return ln.Addr().String(), func() []string {
		mu.Lock()
		defer mu.Unlock()
		defer func() { got = nil }()
		return got
	}
}

// Ivy over the JDK requests a redirect's path and query as written: a
// space and |"{}^`<>[] unescaped, a percent escape as it is, each byte
// beyond US-ASCII as the UTF-8 of its ISO-8859-1 character (observed with
// Ivy 2.6.0 over the JDK 21 and 25 against a logging server); a relative
// Location after it resolves against the path as written, and a 401 there
// is answered at the same target. Through an HTTP proxy the target is the
// absolute URL. Ivy over Apache HttpClient refuses such a Location (#176).
func TestIvyJDKRequestsAsWritten(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "r")
	addr, lines := rawServer(t, map[string]string{
		"/w/":       "/a b|\"{}^`<>[]/%41/\xe9/\xc3\xa9/g/a/maven-metadata.xml?q r|\xe9",
		"/c/":       "/s p/d/m",
		"/s p/d/m":  "n/g/a/maven-metadata.xml",
		"/plain/":   "/p/g/a/maven-metadata.xml",
		"/sl/":      "http://{addr}//x y/g/a/maven-metadata.xml",
		"/au/":      "/s p/auth/g/a/maven-metadata.xml",
		"/s p/auth": "401",
	})
	for _, tc := range []struct {
		name, client, repo string
		proxied            bool
		want               []string
	}{
		{"written", model.ClientIvy, "/w/", false, []string{
			"GET /w/g/a/maven-metadata.xml HTTP/1.1",
			"GET /a b|\"{}^`<>[]/%41/\xc3\xa9/\xc3\x83\xc2\xa9/g/a/maven-metadata.xml?q r|\xc3\xa9 HTTP/1.1",
		}},
		{"relative after it", model.ClientIvy, "/c/", false, []string{
			"GET /c/g/a/maven-metadata.xml HTTP/1.1",
			"GET /s p/d/m HTTP/1.1",
			"GET /s p/d/n/g/a/maven-metadata.xml HTTP/1.1",
		}},
		{"canonical", model.ClientIvy, "/plain/", false, []string{
			"GET /plain/g/a/maven-metadata.xml HTTP/1.1",
			"GET /p/g/a/maven-metadata.xml HTTP/1.1",
		}},
		{"two slashes", model.ClientIvy, "/sl/", false, []string{
			"GET /sl/g/a/maven-metadata.xml HTTP/1.1",
			"GET http://{addr}//x y/g/a/maven-metadata.xml HTTP/1.1",
		}},
		{"401 after it", model.ClientIvy, "/au/", false, []string{
			"GET /au/g/a/maven-metadata.xml HTTP/1.1",
			"GET /s p/auth/g/a/maven-metadata.xml HTTP/1.1",
			"GET /s p/auth/g/a/maven-metadata.xml HTTP/1.1 +auth",
		}},
		{"proxied", model.ClientIvy, "/c/", true, []string{
			"GET http://repo.example.invalid/c/g/a/maven-metadata.xml HTTP/1.1",
			"GET http://repo.example.invalid/s p/d/m HTTP/1.1",
			"GET http://repo.example.invalid/s p/d/n/g/a/maven-metadata.xml HTTP/1.1",
		}},
		{"httpclient", model.ClientIvyHTTPClient, "/c/", false, []string{
			"GET /c/g/a/maven-metadata.xml HTTP/1.1",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines()
			host := addr
			if tc.proxied {
				h, p, _ := net.SplitHostPort(addr)
				t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.proxyHost="+h+" -Dhttp.proxyPort="+p)
				host = "repo.example.invalid"
			} else {
				t.Setenv("JAVA_TOOL_OPTIONS", "")
			}
			creds := []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "lu", Password: "lp", Ivy: true, Source: "ivysettings.xml"}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: "http://" + host + tc.repo, Client: tc.client}, "g", "a")
			if tc.client == model.ClientIvy && err != nil {
				t.Errorf("error %v", err)
			}
			want := make([]string, len(tc.want))
			for i, w := range tc.want {
				want[i] = strings.ReplaceAll(w, "{addr}", addr)
			}
			if got := lines(); !slices.Equal(got, want) {
				t.Errorf("requests\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// The JDK's HttpClient resolves a Location as java.net.URI does, and
// follows only one to http or https with a host (observed with the JDK 21
// against a logging server) (#176).
func TestJDKClientTarget(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1/repo/g/a/maven-metadata.xml?q=1")
	for _, tc := range []struct{ loc, want string }{
		{"?t=x", "http://127.0.0.1:1/repo/g/a/?t=x"},
		{"", "http://127.0.0.1:1/repo/g/a/"},
		{"/x/../real/./y", "http://127.0.0.1:1/x/../real/./y"},
		{"/e//s//y", "http://127.0.0.1:1/e//s//y"},
		{"/frag#f", "http://127.0.0.1:1/frag"},
		{"HTTP://127.0.0.1:2/up", "http://127.0.0.1:2/up"},
		{"//127.0.0.1:2/net", "http://127.0.0.1:2/net"},
		{"/a/%2e%2e/b", "http://127.0.0.1:1/a/%2e%2e/b"},
		{"/\xc3\xa9/y?q\xc3\xa9", "http://127.0.0.1:1/%C3%83%C2%A9/y?q%C3%83%C2%A9"},
	} {
		to, err := jdkClientTarget(u, tc.loc)
		if err != nil || to == nil || to.String() != tc.want {
			t.Errorf("%q: %v %v, want %q", tc.loc, to, err, tc.want)
		}
	}
	if to, err := jdkClientTarget(u, "ftp://127.0.0.1:2/f"); to != nil || err != nil {
		t.Errorf("ftp: %v %v, want not followed", to, err)
	}
	if to, err := jdkClientTarget(u, "http:/x"); !errors.Is(err, errLocationUnparsable) {
		t.Errorf("no host: %v %v, want an error", to, err)
	}
	if to, err := jdkClientTarget(u, "http://u:p@a.example@127.0.0.1:2/two"); !errors.Is(err, errLocationNoHost) {
		t.Errorf("two @: %v %v, want no host", to, err)
	}
	// Not followed: the 3xx is the answer.
	clearProxyEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "ftp://127.0.0.1:2/f")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "jeka"})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/m2/"}, "g", "a"); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("error %v; want the 302", err)
	}
}

// The JDK's HttpClient follows 4 redirects, and with Redirect.NORMAL
// (JeKa) not from https to http; rules_jvm_external's maven resolver
// follows with Redirect.ALWAYS (#176).
func TestJDKClientStops(t *testing.T) {
	req := func(u string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		return r
	}
	via := func(n int, u string) []*http.Request {
		var v []*http.Request
		for range n {
			v = append(v, req(u))
		}
		return v
	}
	jeka, bazel := wireFor("jeka", "", wireOptions{}), wireFor("bazel", "", wireOptions{bazelResolver: "maven"})
	for _, tc := range []struct {
		name     string
		w        wire
		n        int
		from, to string
		want     bool
	}{
		{"jeka 4th", jeka, 4, "https://a.example/x", "https://a.example/y", false},
		{"jeka 5th", jeka, 5, "https://a.example/x", "https://a.example/y", true},
		{"jeka to http", jeka, 1, "https://a.example/x", "http://a.example/y", true},
		{"jeka http to https", jeka, 1, "http://a.example/x", "https://a.example/y", false},
		{"bazel to http", bazel, 1, "https://a.example/x", "http://a.example/y", false},
		{"bazel 5th", bazel, 5, "http://a.example/x", "http://a.example/y", true},
		{"maven", wireFor("maven", "3.9.11", wireOptions{}), 5, "https://a.example/x", "http://a.example/y", false},
	} {
		if got := jdkClientStops(tc.w, req(tc.to), via(tc.n, tc.from)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
