package metadata

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Leiningen reads http_proxy with java.net.URL and keeps the user
// information as written, split at each ":" (observed with Leiningen
// 2.13.1 through a logging proxy) (#173).
func TestLeiningenProxyValue(t *testing.T) {
	for _, tc := range []struct {
		value, host, user, pass, noProxy string
		noUser, err                      bool
	}{
		// Not percent-decoded; the password ends at the second ":".
		{value: "http://u%40x:p%C3%A9:q@127.0.0.1:3128", host: "127.0.0.1:3128", user: "u%40x", pass: "p%C3%A9"},
		{value: "http://ué:p€@proxy.example:3128", host: "proxy.example:3128", user: "ué", pass: "p€"},
		// Without a password HttpClient sends "null".
		{value: "http://u@proxy.example:3128", host: "proxy.example:3128", user: "u", pass: "null"},
		{value: "http://u:@proxy.example:3128", host: "proxy.example:3128", user: "u", pass: "null"},
		{value: "http://:p@proxy.example:3128", host: "proxy.example:3128", user: "", pass: "p"},
		{value: "http://@proxy.example:3128", host: "proxy.example:3128", user: "", pass: "null"},
		{value: "http://:@proxy.example:3128", host: "proxy.example:3128", noUser: true},
		// No scheme: retried with http:// in front.
		{value: "127.0.0.1:3128", host: "127.0.0.1:3128", noUser: true},
		{value: "proxy.example:3128", host: "proxy.example:3128", noUser: true},
		// Port 80 whatever the scheme; a path is ignored.
		{value: "http://proxy.example", host: "proxy.example:80", noUser: true},
		{value: "https://proxy.example", host: "proxy.example:80", noUser: true},
		{value: "https://proxy.example:3128/some/path?q#f", host: "proxy.example:3128", noUser: true},
		{value: "  HTTP://Proxy.example:3128  ", host: "Proxy.example:3128", noUser: true},
		{value: "http://[::1]:3128", host: "[::1]:3128", noUser: true},
		// A port that is not a number fails, and the retry reads "http" as
		// the host.
		{value: "http://proxy.example:3128:5", host: "http:80", noUser: true},
		// socks5:// is no scheme java.net.URL knows.
		{value: "socks5://proxy.example:1080", host: "socks5:80", noUser: true},
		// Two @: no host, Leiningen stops.
		{value: "http://u:p@x@proxy.example:3128", err: true},
		{value: "http://proxy.example:99999", err: true},
		{value: "http://proxy.example:0", err: true},
		{value: "file:/tmp/x", err: true},
		// An entry that is no regular expression stops Leiningen.
		{value: "http://proxy.example:3128", noProxy: "(|repo.example.test", err: true},
	} {
		d, _, ok := leiningenProxy(func(name string) string {
			return map[string]string{"http_proxy": tc.value, "http_no_proxy": tc.noProxy}[name]
		})
		if !ok {
			t.Errorf("%q: no proxy", tc.value)
			continue
		}
		if (d.err != "") != tc.err {
			t.Errorf("%q: error %q, want one %v", tc.value, d.err, tc.err)
		}
		if tc.err {
			if tc.noProxy != "" && !strings.Contains(d.err, `"(" in http_no_proxy`) {
				t.Errorf("%q: error %q", tc.noProxy, d.err)
			}
			continue
		}
		if d.proxy.Host != tc.host || d.scheme != "http" || d.proxy.Scheme != "http" || d.challenge != challengeEach {
			t.Errorf("%q: proxy %s %s, scheme %s, challenge %v", tc.value, d.proxy.Scheme, d.proxy.Host, d.scheme, d.challenge)
		}
		if tc.noUser {
			if d.proxy.User != nil {
				t.Errorf("%q: user %v, want none", tc.value, d.proxy.User)
			}
			continue
		}
		pass, _ := d.proxy.User.Password()
		if d.proxy.User == nil || d.proxy.User.Username() != tc.user || pass != tc.pass {
			t.Errorf("%q: user %v, want %q:%q", tc.value, d.proxy.User, tc.user, tc.pass)
		}
	}
	for _, v := range []string{"", " \t", "\u2003"} {
		if _, _, ok := leiningenProxy(func(string) string { return v }); ok {
			t.Errorf("%q: want no proxy", v)
		}
	}
	// A no-break space is not blank to Clojure: it is read as a host.
	if _, _, ok := leiningenProxy(func(name string) string { return map[string]string{"http_proxy": "\u00a0"}[name] }); !ok {
		t.Error("no-break space: no proxy")
	}
}

// Leiningen's hosts that go direct: http_no_proxy, else no_proxy with "*"
// before each entry, matched as maven-resolver's DefaultProxySelector
// matches them (observed with Leiningen 2.13.1) (#173).
func TestLeiningenNonProxy(t *testing.T) {
	for _, tc := range []struct {
		httpNo, no, host string
		direct           bool
	}{
		{no: "example.test", host: "repo.example.test", direct: true},
		{no: ".example.test", host: "repo.example.test", direct: true},
		{no: ".example.test", host: "example.test"},
		{no: "other.test,example.test", host: "REPO.Example.test", direct: true},
		// Nothing is trimmed.
		{no: "foo, repo.example.test", host: "repo.example.test"},
		// An empty entry becomes "*", every host.
		{no: ",foo", host: "repo.example.test", direct: true},
		{no: "foo,,", host: "repo.example.test"},
		{httpNo: "*.EXAMPLE.test", no: "nomatch", host: "repo.example.test", direct: true},
		{httpNo: "nomatch", no: "example.test", host: "repo.example.test"},
		{httpNo: "||repo.example.test", host: "repo.example.test", direct: true},
		// "." is literal, the match is the whole host.
		{httpNo: "repo.example", host: "repoXexample"},
		{httpNo: "repo.example", host: "repo.example.test"},
		{host: "repo.example.test"},
	} {
		match, _, _ := leiningenNonProxy(func(name string) string {
			return map[string]string{"http_no_proxy": tc.httpNo, "no_proxy": tc.no}[name]
		})
		if got := match(tc.host); got != tc.direct {
			t.Errorf("http_no_proxy %q, no_proxy %q, %s: direct %v, want %v", tc.httpNo, tc.no, tc.host, got, tc.direct)
		}
	}
}

func TestJavaSplit(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", []string{""}},
		{"a", []string{"a"}},
		{"a:", []string{"a"}},
		{":", nil},
		{"::a::", []string{"", "", "a"}},
	} {
		if got := leinSplit(tc.in, ":"); !slices.Equal(got, tc.want) {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Leiningen's lookups go through http_proxy only, for http and https
// repositories, with its user information as written in ISO-8859-1 after
// each 407, through the JVM's SOCKS proxy; HTTPS_PROXY and https_proxy
// are not read, and no_proxy sends a host direct (observed with Leiningen
// 2.13.1 through a logging proxy) (#173).
func TestLeiningenHTTPProxy(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("LEIN_JVM_OPTS", "")
	t.Setenv("http_no_proxy", "")
	t.Setenv("no_proxy", "")
	p, seen := challengingProxy(t)
	pu, _ := url.Parse(p.URL)
	other, otherSeen := proxyServer(t, http.StatusOK)
	t.Setenv("HTTPS_PROXY", other.URL)
	if runtime.GOOS != "windows" {
		// One variable on Windows, where both ignore the case of names.
		t.Setenv("https_proxy", other.URL)
	}
	t.Setenv("http_proxy", "http://u%40%C3%A9:p€:x@"+pu.Host)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
	repo := model.Repository{ID: "r", URL: "http://repo.example.invalid/m2/"}
	for _, a := range []string{"a", "b"} {
		if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
			t.Fatal(err)
		}
	}
	// Each request first without, then with them, in ISO-8859-1.
	var want []string
	for _, a := range []string{"a", "b"} {
		u := "http://repo.example.invalid/m2/g/" + a + "/maven-metadata.xml"
		want = append(want, "GET "+u, "GET "+u+" u%40%C3%A9:p?")
	}
	if !slices.Equal(*seen, want) {
		t.Errorf("proxy saw %q, want %q", *seen, want)
	}
	if len(*otherSeen) != 0 {
		t.Errorf("HTTPS_PROXY saw %q", *otherSeen)
	}
	// An https repository goes through it too, with a CONNECT.
	before := len(*seen)
	c.Versions(t.Context(), model.Repository{ID: "tls", URL: "https://repo.example.invalid/m2/"}, "g", "c")
	if got := (*seen)[before:]; len(got) < 2 || !strings.HasPrefix(got[0], "CONNECT ") || strings.Contains(got[0], "u%40") || !strings.HasSuffix(got[1], "repo.example.invalid:443 u%40%C3%A9:p?") {
		t.Errorf("https repository: proxy saw %q", got)
	}
	if len(*otherSeen) != 0 {
		t.Errorf("HTTPS_PROXY saw %q", *otherSeen)
	}
	if hint := c.settings.proxyHint(&url.URL{Scheme: "http", Host: "repo.example.invalid"}, "r"); !strings.Contains(hint, "from http_proxy") || strings.Contains(hint, "p€") {
		t.Errorf("hint %q", hint)
	}
}

// http_proxy's hosts that go direct, and HTTP_PROXY alone, which
// Leiningen does not read on Unix (observed with Leiningen 2.13.1) (#173).
func TestLeiningenDirect(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, fixture) }))
	t.Cleanup(origin.Close)
	repo := model.Repository{ID: "r", URL: origin.URL + "/m2/"}
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"no_proxy", map[string]string{"http_proxy": "proxy", "no_proxy": "foo,127.0.0.1"}},
		{"http_no_proxy", map[string]string{"http_proxy": "proxy", "http_no_proxy": "127.*", "no_proxy": "foo"}},
		{"HTTP_PROXY", map[string]string{"HTTP_PROXY": "proxy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "HTTP_PROXY" && runtime.GOOS == "windows" {
				t.Skip("one variable on Windows")
			}
			clearProxyEnv(t)
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			t.Setenv("LEIN_JVM_OPTS", "")
			t.Setenv("http_no_proxy", "")
			t.Setenv("no_proxy", "")
			p, seen := proxyServer(t, http.StatusOK)
			for k, v := range tc.env {
				t.Setenv(k, strings.Replace(v, "proxy", p.URL, 1))
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
			if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
				t.Fatal(err)
			}
			if len(*seen) != 0 {
				t.Errorf("proxy saw %q", *seen)
			}
			// A variable Leiningen does not read is named in errors.
			hint := c.settings.proxyHint(&url.URL{Scheme: "http", Host: "repo.example.invalid"}, "r")
			if want := "HTTP_PROXY is set, but Leiningen takes its proxy only from http_proxy"; (tc.name == "HTTP_PROXY") != strings.Contains(hint, want) {
				t.Errorf("hint %q", hint)
			}
		})
	}
}

// With -DsocksProxyHost, the connection to http_proxy goes through SOCKS
// (observed with Leiningen 2.13.1 and LEIN_JVM_OPTS), and a value
// Leiningen cannot use fails the lookup (#173).
func TestLeiningenProxyThroughSocks(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("http_no_proxy", "")
	t.Setenv("no_proxy", "")
	p, seen := proxyServer(t, http.StatusOK)
	pu, _ := url.Parse(p.URL)
	socks, socksSeen := socksServer(t, pu.Host, "")
	sh, sp, _ := net.SplitHostPort(socks)
	t.Setenv("LEIN_JVM_OPTS", "-DsocksProxyHost="+sh+" -DsocksProxyPort="+sp+" -DsocksNonProxyHosts=")
	t.Setenv("http_proxy", p.URL)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: "http://repo.example.invalid/m2/"}, "g", "a"); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 1 || len(socksSeen()) != 1 {
		t.Errorf("proxy saw %q, SOCKS %q", *seen, socksSeen())
	}
	t.Setenv("LEIN_JVM_OPTS", "")
	t.Setenv("http_proxy", "http://u:p@x@"+pu.Host)
	c = NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
	_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: "http://repo.example.invalid/m2/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "http_proxy names no host") {
		t.Errorf("error %v", err)
	}
}

// Leiningen stops on an http_proxy or a no-proxy entry it cannot read,
// also when the repository's host goes direct, while a proxy it cannot
// connect to fails only the requests through it (observed with Leiningen
// 2.13.1 and no_proxy naming the repository's host) (#173).
func TestLeiningenStopsWhateverTheHost(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, fixture) }))
	t.Cleanup(origin.Close)
	repo := model.Repository{ID: "r", URL: origin.URL + "/m2/"}
	for _, tc := range []struct {
		proxy, httpNo, no, want string
	}{
		{proxy: "http://proxy.example:3128", httpNo: "(|127.0.0.1", want: `Leiningen cannot read "(" in http_no_proxy`},
		// The entry as written, without the "*" Leiningen puts before it.
		{proxy: "http://proxy.example:3128", no: "127.0.0.1,(", want: `Leiningen cannot read "(" in no_proxy`},
		{proxy: "http://proxy.example:3128", no: "127.0.0.1,a|(", want: `Leiningen cannot read "a|(" in no_proxy`},
		{proxy: "proxy.example:abc", no: "127.0.0.1", want: "Leiningen cannot read http_proxy as a URL"},
		// Read again as http://http://proxy.example:abc, whose host is
		// "http".
		{proxy: "http://proxy.example:abc", no: "127.0.0.1"},
		{proxy: "http://u:p@x@proxy.example:3128", no: "127.0.0.1"},
		{proxy: "file:/tmp/x", no: "127.0.0.1"},
		{proxy: "http://proxy.example:0", no: "127.0.0.1"},
	} {
		t.Run(tc.proxy+" "+tc.httpNo+tc.no, func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv("JAVA_TOOL_OPTIONS", "")
			t.Setenv("LEIN_JVM_OPTS", "")
			t.Setenv("http_no_proxy", tc.httpNo)
			t.Setenv("no_proxy", tc.no)
			t.Setenv("http_proxy", tc.proxy)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
			_, err := c.Versions(t.Context(), repo, "g", "a")
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("error %v, want the repository asked directly", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error %v, want %q", err, tc.want)
			}
		})
	}
}

// Leiningen reads Java's regular expressions: lookaround, backreferences
// and possessive quantifiers send the hosts they match direct (observed
// with Leiningen 2.13.1: "(?=repo1)repo1.maven.org", "(?!repo1)…",
// "r(e)p(o).cl\2jars.org" and "repo1.maven.or?+g" in no_proxy), and only
// a pattern Java cannot read stops it. An entry Go cannot read is
// unread unless Go's error is one Java gives too; which patterns JDK 21's
// java.util.regex reads is noted by each, with maven-resolver's rewriting
// and no_proxy's "*" applied (#183).
func TestLeiningenNonProxyJavaSyntax(t *testing.T) {
	const (
		read = iota
		stop
		unread
	)
	for _, tc := range []struct {
		entry string
		want  int
	}{
		{"repo.example.test", read},
		// Java cannot read these either: Leiningen stops.
		{"(", stop},
		{")", stop},
		{"(a", stop},
		{"a)", stop},
		{"x(y)z)", stop},
		// Read alone, not inside the group jvmup matches it in.
		{"a)(b", stop},
		{"(?:a", stop},
		{"[", stop},
		{"[a", stop},
		{"[^a", stop},
		{"[]", stop},
		{"[^]", stop},
		{"a[b", stop},
		{`\`, stop},
		{`a\`, stop},
		// Java reads these, Go does not.
		{"(?=repo1)repo1.maven.org", unread},
		{"(?!repo1)repo1.maven.org", unread},
		{"(?<=a)b", unread},
		{"(?<!a)b", unread},
		{"(?>ab)", unread},
		{`r(e)p(o).cl\2jars.org`, unread},
		{`\1`, unread},
		{`(?<n>a)\k<n>`, unread},
		{"repo1.maven.or?+g", unread},
		{"a++", unread},
		{"a{2}+", unread},
		{`\p{Lower}`, unread},
		{`\h`, unread},
		{"(?u)a", unread},
		{"x{1001}", unread},
		// Java cannot read these either: javaRegexRejects tells.
		{`\i`, stop},
		{"a{2,1}", stop},
		{"(?=a", stop},
		{"{x}", stop},
		{"a{", stop},
		{"[[a]", stop},
		{`\x4`, stop},
		// Java reads it; so does Go, which quotes the rest.
		{`\Qlocalhost`, read},
		// Java cannot read these either, but jvmup cannot tell.
		{`\p{Foo}`, unread},
		{"(?q)a", unread},
		{"[z-a]", unread},
	} {
		for _, name := range []string{"no_proxy", "http_no_proxy"} {
			if name == "no_proxy" && strings.Contains(tc.entry, ",") {
				continue // no_proxy splits it
			}
			_, bad, got := leiningenNonProxy(func(n string) string {
				if n == name {
					return tc.entry
				}
				return ""
			})
			switch {
			case tc.want == stop && (bad != tc.entry || got != nil):
				t.Errorf("%s %q: bad %q, unread %q, want it to stop Leiningen", name, tc.entry, bad, got)
			case tc.want == unread && (bad != "" || !slices.Equal(got, []string{tc.entry})):
				t.Errorf("%s %q: bad %q, unread %q, want it unread", name, tc.entry, bad, got)
			case tc.want == read && (bad != "" || got != nil):
				t.Errorf("%s %q: bad %q, unread %q, want it read", name, tc.entry, bad, got)
			}
		}
	}
}

// An entry jvmup cannot read matches no host, while the others still
// send theirs direct; one warning names each such entry and its variable:
// as written, or by its place when the list may hold a password. An entry that
// stops Leiningen fails the lookups instead, with no warning (#183).
func TestLeiningenUnreadNonProxy(t *testing.T) {
	env := map[string]string{"http_proxy": "http://proxy.example:3128", "no_proxy": "(?=repo)repo.example.test,other.test,(?=repo)repo.example.test,http://user:pa++word@cred.example.test:3128"}
	getenv := func(n string) string { return env[n] }
	d, warnings, ok := leiningenProxy(getenv)
	if !ok || d.err != "" {
		t.Fatalf("proxy %v, error %q", ok, d.err)
	}
	if d.nonProxyMatch("repo.example.test") || !d.nonProxyMatch("x.other.test") {
		t.Error("want repo.example.test through the proxy and x.other.test direct")
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "no_proxy entry 1 (not shown") || !strings.Contains(warnings[1], "no_proxy entry 4 (not shown") {
		t.Errorf("warnings %q", warnings)
	}
	if all := strings.Join(warnings, "\n") + d.unreadNonProxy; strings.Contains(all, "pa++word") || !strings.HasPrefix(d.unreadNonProxy, "no_proxy entry 1, 4 (not shown") {
		t.Errorf("warnings %q, unread %q", warnings, d.unreadNonProxy)
	}
	// A list that can hold no user and password: the entries as written.
	env["no_proxy"] = "(?=repo)repo.example.test,other.test,a++"
	if d, warnings, _ = leiningenProxy(getenv); len(warnings) != 2 || d.unreadNonProxy != `no_proxy entry "(?=repo)repo.example.test", "a++"` ||
		!strings.Contains(warnings[0], `no_proxy entry "(?=repo)repo.example.test"`) || !strings.Contains(warnings[1], `no_proxy entry "a++"`) {
		t.Errorf("warnings %q, unread %q", warnings, d.unreadNonProxy)
	}
	env["http_no_proxy"] = `\h|(`
	d, warnings, _ = leiningenProxy(getenv)
	if d.err == "" || warnings != nil {
		t.Errorf("error %q, warnings %q, want Leiningen stopped", d.err, warnings)
	}
	// Credentials in an entry that stops Leiningen are masked too.
	env["http_no_proxy"] = "http://user:pa++word@cred.example.test:3128/("
	if d, _, _ = leiningenProxy(getenv); d.err == "" || strings.Contains(d.err, "pa++word") {
		t.Errorf("error %q", d.err)
	}
}

// For a host only an unread entry may send direct, a lookup goes on
// through http_proxy without credentials, with the warning in the
// client's warnings; one that would send a plain http repository's
// credentials through it fails with the reason, and the proxy never sees
// them (#183).
func TestLeiningenUnreadNonProxyLookup(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("LEIN_JVM_OPTS", "")
	t.Setenv("http_no_proxy", "")
	var mu sync.Mutex
	var seen []string
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "" && strings.Contains(r.URL.Path, "/private/") {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(p.Close)
	t.Setenv("http_proxy", p.URL)
	t.Setenv("no_proxy", "(?=repo)repo.example.invalid")
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "u")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "secret-pw")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "leiningen"})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "open", URL: "http://repo.example.invalid/public/"}, "g", "a"); err != nil {
		t.Fatal(err)
	}
	_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://repo.example.invalid/private/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "jvmup cannot tell whether Leiningen sends repo.example.invalid direct or through http_proxy") {
		t.Errorf("error %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	// Whether the first request goes without them depends on how jvmup
	// sends these credentials; none reach the proxy.
	if len(seen) == 0 || !strings.Contains(seen[0], "/public/") || strings.Contains(strings.Join(seen, "\n"), "Basic") {
		t.Errorf("proxy saw %q, want the public lookup and no credentials", seen)
	}
	if w := strings.Join(c.Warnings(), "\n"); !strings.Contains(w, `no_proxy entry "(?=repo)repo.example.invalid" uses regular expression syntax jvmup cannot read`) {
		t.Errorf("warnings %q", w)
	}
}
