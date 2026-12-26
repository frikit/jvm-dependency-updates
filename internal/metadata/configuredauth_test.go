package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// configuredAuthRepo answers a request with user:pass as Basic
// authentication with the fixture, unless refused, and any other with an
// answer that depends on the path's first segment: a 401 with a Basic
// challenge (basic, other), with Basic and Digest (both), Digest and Basic
// (bothd), Basic and a Digest challenge without a nonce (nononce), without
// a challenge (nochal), a 403 (forbid) or a 404 (notfound). It records each request as
// "<segment> <hex of the Basic credentials> <X-Test header>".
func configuredAuthRepo(t *testing.T, user, pass string) (*httptest.Server, func() []string, *atomic.Bool) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		segment := strings.SplitN(r.URL.Path, "/", 3)[1]
		mu.Lock()
		seen = append(seen, segment+" "+basicHex(r.Header.Get("Authorization"))+" "+r.Header.Get("X-Test"))
		mu.Unlock()
		if u, p, ok := r.BasicAuth(); ok && u == user && p == pass && !refuse.Load() {
			fmt.Fprint(w, fixture)
			return
		}
		switch segment {
		case "both":
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
			w.Header().Add("WWW-Authenticate", `Digest realm="r", nonce="n", qop="auth"`)
		case "bothd":
			w.Header().Add("WWW-Authenticate", `Digest realm="r", nonce="n", qop="auth"`)
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
		case "nononce":
			w.Header().Add("WWW-Authenticate", `Basic realm="r"`)
			w.Header().Add("WWW-Authenticate", `Digest realm="r"`)
		case "nochal":
		case "forbid":
			w.WriteHeader(http.StatusForbidden)
			return
		case "notfound":
			w.WriteHeader(http.StatusNotFound)
			return
		default:
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.Clone(seen)
		seen = nil
		return out
	}, &refuse
}

// configuredClient is a client of tool with the credentials u:p configured
// for repositories corp and other as the tool takes them: Leiningen's
// :username and :password, a settings.xml server with an <httpHeaders>
// header X-Test for the Clojure CLI and JBang.
func configuredClient(t *testing.T, tool string) *Client {
	t.Helper()
	home := t.TempDir()
	if tool == "leiningen" {
		build := &model.BuildConfig{}
		for _, id := range []string{"corp", "other"} {
			build.Credentials = append(build.Credentials, model.Credential{RepositoryID: id, Username: "u", Password: "p", Source: "project.clj :repositories " + id})
		}
		return NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool, Build: build})
	}
	var servers string
	for _, id := range []string{"corp", "other"} {
		servers += `<server><id>` + id + `</id><username>u</username><password>p</password>` +
			`<configuration><httpHeaders><property><name>X-Test</name><value>v</value></property></httpHeaders></configuration></server>`
	}
	writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + servers + "</servers></settings>"})
	return NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool})
}

// Leiningen's :username and :password, and a settings.xml server's username
// and password for the Clojure CLI and JBang, wait for a 401 that asks for
// Basic authentication, the server's headers going with the first request:
// a 401 that also offers Digest is answered with Digest, which jvmup cannot
// send, and a 403 or a 401 without a challenge gets none of them. The
// Clojure CLI and JBang then send them at once to the same repository,
// and Leiningen waits for a 401 at each file (observed with Leiningen
// 2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0 through a logging
// server). jvmup waits again after a refusal, which ends the tools'
// resolution, so what they do next is not observed (#175).
func TestConfiguredCredentialsAfterBasic401(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	srv, seen, refuse := configuredAuthRepo(t, "u", "p")
	up := wireHex(latin1Bytes, "u", "p")
	lookup := func(c *Client, segment, id, artifact string) error {
		_, err := c.Versions(t.Context(), model.Repository{ID: id, URL: srv.URL + "/" + segment + "/"}, "g", artifact)
		return err
	}
	for _, tool := range []string{"leiningen", "clojure", "scripts"} {
		t.Run(tool, func(t *testing.T) {
			header := "v"
			if tool == "leiningen" {
				header = ""
			}
			req := func(segment string, sent bool) string {
				if sent {
					return segment + " " + up + " " + header
				}
				return segment + "  " + header
			}
			keeps := tool != "leiningen"

			// After the 401, then at once for the Clojure CLI and JBang,
			// after a 401 again for Leiningen.
			c := configuredClient(t, tool)
			for _, a := range []string{"a", "b"} {
				if err := lookup(c, "basic", "corp", a); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{req("basic", false), req("basic", true), req("basic", true)}
			if !keeps {
				want = []string{req("basic", false), req("basic", true), req("basic", false), req("basic", true)}
			}
			if got := seen(); !slices.Equal(got, want) {
				t.Errorf("after a 401: %q, want %q", got, want)
			}
			// Another repository on the same host waits for its own 401.
			if err := lookup(c, "other", "other", "a"); err != nil {
				t.Fatal(err)
			}
			if got, want := seen(), []string{req("other", false), req("other", true)}; !slices.Equal(got, want) {
				t.Errorf("another repository: %q, want %q", got, want)
			}
			if keeps {
				// Refused once: the next request waits for a 401 again.
				refuse.Store(true)
				if err := lookup(c, "basic", "corp", "c"); err == nil {
					t.Error("refused: no error")
				}
				refuse.Store(false)
				if err := lookup(c, "basic", "corp", "d"); err != nil {
					t.Fatal(err)
				}
				if got, want := seen(), []string{req("basic", true), req("basic", false), req("basic", true)}; !slices.Equal(got, want) {
					t.Errorf("after a refusal: %q, want %q", got, want)
				}
			}

			// Digest wins over Basic, unless it has no nonce.
			for segment, want := range map[string][]string{
				"both":    {req("both", false)},
				"bothd":   {req("bothd", false)},
				"nononce": {req("nononce", false), req("nononce", true)},
			} {
				c := configuredClient(t, tool)
				err := lookup(c, segment, "corp", "a")
				if got := seen(); !slices.Equal(got, want) {
					t.Errorf("%s: %q, want %q", segment, got, want)
				}
				if len(want) == 1 && (err == nil || !strings.Contains(err.Error(), "asks for Digest authentication, which jvmup cannot send")) {
					t.Errorf("%s: %v", segment, err)
				}
			}

			// A 403, or a 401 that asks for nothing: never sent.
			for _, segment := range []string{"forbid", "nochal"} {
				c := configuredClient(t, tool)
				if err := lookup(c, segment, "corp", "a"); err == nil {
					t.Errorf("%s: no error", segment)
				}
				if got, want := seen(), []string{req(segment, false)}; !slices.Equal(got, want) {
					t.Errorf("%s: %q, want %q", segment, got, want)
				}
			}

			// JVMUP_REPO_<ID>_* go with the first request, the server's
			// username with them.
			t.Setenv("JVMUP_REPO_CORP_PASSWORD", "p")
			c = configuredClient(t, tool)
			if err := lookup(c, "both", "corp", "a"); err != nil {
				t.Fatal(err)
			}
			if got, want := seen(), []string{req("both", true)}; !slices.Equal(got, want) {
				t.Errorf("JVMUP_REPO_CORP_PASSWORD: %q, want %q", got, want)
			}
			unsetEnv(t, "JVMUP_REPO_CORP_PASSWORD")
		})
	}
}

// The user and password of a repository URL are kept after their 401 as
// configured credentials are: by the Clojure CLI and JBang, not by
// Leiningen (observed with Clojure CLI 1.12.8.1686, JBang 0.145.0 and
// Leiningen 2.13.1) (#175).
func TestUserinfoAnswerKept(t *testing.T) {
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	srv, seen, _ := configuredAuthRepo(t, "u", "p")
	up := wireHex(latin1Bytes, "u", "p")
	for tool, want := range map[string][]string{
		"leiningen": {"basic  ", "basic " + up + " ", "basic  ", "basic " + up + " "},
		"clojure":   {"basic  ", "basic " + up + " ", "basic " + up + " "},
		"scripts":   {"basic  ", "basic " + up + " ", "basic " + up + " "},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool})
		repo := model.Repository{ID: "corp", URL: strings.Replace(srv.URL, "://", "://u:p@", 1) + "/basic/"}
		for _, a := range []string{"a", "b"} {
			if _, err := c.Versions(t.Context(), repo, "g", a); err != nil {
				t.Fatal(err)
			}
		}
		if got := seen(); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", tool, got, want)
		}
	}
}

// Maven 3.9's, 3.10's and 4's own transport hold a settings.xml server's
// username and password back until a 401 that asks for Basic
// authentication, its <httpHeaders> on the first request, and answer a 401
// that also offers Digest with Digest; then they send them at once, Maven
// 3.10 to that repository, Maven 3.9 to every repository on the same
// host and port. preemptiveAuth sends them with the first request
// (observed with Maven 3.9.11 and 3.10.3 through a logging server) (#175),
// so also where the repository answers 404 without them (observed with
// 4.0.0-rc-7 and rc-6, which wait as 3.10, and rc-5 with its native
// transport, which waits as 3.9) (#226).
func TestMavenConfiguredCredentialsAfterBasic401(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	srv, seen, _ := configuredAuthRepo(t, "u", "p")
	up := wireHex(latin1Bytes, "u", "p")
	client := func(version, config string) *Client {
		if version == "4.0.0-rc-5" {
			config = strings.TrimSpace("-Dmaven.resolver.transport=apache\n" + config)
		}
		home, dir := t.TempDir(), t.TempDir()
		var servers string
		for _, id := range []string{"corp", "other"} {
			servers += `<server><id>` + id + `</id><username>u</username><password>p</password>` +
				`<configuration><httpHeaders><property><name>X-Test</name><value>v</value></property></httpHeaders></configuration></server>`
		}
		writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + servers + "</servers></settings>"})
		if config != "" {
			writeFiles(t, dir, map[string]string{".mvn/maven.config": config + "\n"})
		}
		return NewClient(Options{HomeDir: home, ProjectDir: dir, Tool: "maven", ToolVersion: version})
	}
	lookup := func(c *Client, segment, id, artifact string) error {
		_, err := c.Versions(t.Context(), model.Repository{ID: id, URL: srv.URL + "/" + segment + "/"}, "g", artifact)
		return err
	}
	for _, version := range []string{"3.9.11", "3.10.3", "4.0.0-rc-5", "4.0.0-rc-6", "4.0.0-rc-7"} {
		t.Run(version, func(t *testing.T) {
			c := client(version, "")
			for _, step := range []struct{ segment, id, artifact string }{{"basic", "corp", "a"}, {"basic", "corp", "b"}, {"other", "other", "a"}} {
				if err := lookup(c, step.segment, step.id, step.artifact); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{"basic  v", "basic " + up + " v", "basic " + up + " v", "other " + up + " v"}
			if version != "3.9.11" && version != "4.0.0-rc-5" {
				want = []string{"basic  v", "basic " + up + " v", "basic " + up + " v", "other  v", "other " + up + " v"}
			}
			if got := seen(); !slices.Equal(got, want) {
				t.Errorf("after a 401: %q, want %q", got, want)
			}
			// Digest wins over Basic.
			c = client(version, "")
			if err := lookup(c, "both", "corp", "a"); err == nil || !strings.Contains(err.Error(), "asks for Digest authentication") {
				t.Errorf("Basic and Digest: %v", err)
			}
			if got, want := seen(), []string{"both  v"}; !slices.Equal(got, want) {
				t.Errorf("Basic and Digest: %q, want %q", got, want)
			}
			// preemptiveAuth: with the first request.
			key := "-Daether.transport.http.preemptiveAuth=true"
			if version == "3.9.11" {
				key = "-Daether.connector.http.preemptiveAuth=true"
			}
			c = client(version, key)
			if err := lookup(c, "both", "corp", "a"); err != nil {
				t.Fatal(err)
			}
			if got, want := seen(), []string{"both " + up + " v"}; !slices.Equal(got, want) {
				t.Errorf("preemptiveAuth: %q, want %q", got, want)
			}
			// A 404 without a challenge: found with preemptiveAuth only.
			if v, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/notfound/"}, "g", "a"); err != nil || len(v) == 0 {
				t.Errorf("404, preemptiveAuth: versions %v, error %v", v, err)
			}
			seen()
			if v, _ := client(version, "").Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/notfound/"}, "g", "a"); len(v) != 0 {
				t.Errorf("404: versions %v", v)
			}
			if got := slices.Compact(seen()); !slices.Equal(got, []string{"notfound  v"}) {
				t.Errorf("404: %q, want no credentials", got)
			}
		})
	}
}

// A repository whose URL has a user and password and that has a
// settings.xml server too, itself or as a mirror: the native transport of
// Maven 3.9 and of Maven 4 before rc-7 sends the URL's, that of 3.10 and
// rc-7 and Wagon the server's, after the 401 or at once with
// preemptiveAuth, and none tries the other ones when they are refused; the
// server's <httpHeaders> go either way. Next to a server with headers but
// no username the URL's go in all of them, and an Authorization header
// goes alone. The JDK transport of rc-5 sends the server's, and never the
// URL's (all observed). JVMUP_REPO_<ID>_* win over both, a password without
// a username over none (#230, #233).
func TestMavenUserinfoAndServerCredentials(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "JVMUP_REPO_M_USERNAME", "JVMUP_REPO_M_PASSWORD")
	const apache, preemptive = "-Dmaven.resolver.transport=apache", "-Daether.transport.http.preemptiveAuth=true\n-Daether.connector.http.preemptiveAuth=true"
	const pair = "<username>own</username><password>ownpass</password>"
	const headers = "<configuration><httpHeaders><property><name>X-Test</name><value>v</value></property></httpHeaders></configuration>"
	authorization := strings.Replace(headers, "</httpHeaders>", "<property><name>authorization</name><value>"+"Basic aGRyOmhkcnBhc3M="+"</value></property></httpHeaders>", 1)
	for _, tc := range []struct {
		version, config string
		url             bool // the URL's go, not the server's
	}{
		{"3.8.8", "", false},
		{"3.9.0", "", true},
		{"3.9.16", "", true},
		{"3.9.16", "-Dmaven.resolver.transport=wagon", false},
		{"4.0.0-alpha-8", "", true},
		{"4.0.0-alpha-9", apache, true},
		{"4.0.0-rc-5", apache, true},
		{"4.0.0-rc-5", "", false},
		{"4.0.0-rc-6", "", true},
		{"4.0.0-rc-7", "", false},
		{"3.10.3", "", false},
	} {
		t.Run(strings.TrimSpace(tc.version+" "+tc.config), func(t *testing.T) {
			user, pass, other, otherPass := "own", "ownpass", "url", "urlpass"
			if tc.url {
				user, pass, other, otherPass = other, otherPass, user, pass
			}
			sent := "basic " + wireHex(latin1Bytes, user, pass) + " v"
			held := []string{"basic  v", sent}
			// find looks g:a up in the repository, or its mirror, that
			// accepts u:p only.
			find := func(t *testing.T, u, p, server, config string, mirror bool) ([]string, error) {
				t.Helper()
				srv, seen, _ := configuredAuthRepo(t, u, p)
				written := strings.Replace(srv.URL, "://", "://url:urlpass@", 1) + "/basic/"
				repo := model.Repository{ID: "corp", URL: written}
				settings := "<settings><servers><server><id>corp</id>" + server + "</server></servers></settings>"
				if mirror {
					repo.URL = "http://declared.example.invalid/m2/"
					settings = "<settings><servers><server><id>m</id>" + server + "</server></servers><mirrors><mirror><id>m</id><mirrorOf>corp</mirrorOf><url>" + written + "</url></mirror></mirrors></settings>"
				}
				home, dir := t.TempDir(), t.TempDir()
				writeFiles(t, home, map[string]string{".m2/settings.xml": settings})
				if config = strings.TrimSpace(tc.config + "\n" + config); config != "" {
					writeFiles(t, dir, map[string]string{".mvn/maven.config": config + "\n"})
				}
				_, err := NewClient(Options{HomeDir: home, ProjectDir: dir, Tool: "maven", ToolVersion: tc.version}).Versions(t.Context(), repo, "g", "a")
				return seen(), err
			}
			for _, mirror := range []bool{false, true} {
				if got, err := find(t, user, pass, pair+headers, "", mirror); err != nil || !slices.Equal(got, held) {
					t.Errorf("mirror %v: %q, want %q; error %v", mirror, got, held, err)
				}
			}
			if got, err := find(t, other, otherPass, pair+headers, "", false); err == nil || !slices.Equal(got, held) {
				t.Errorf("refused: %q, want %q; error %v", got, held, err)
			}
			jdk := tc.version == "4.0.0-rc-5" && tc.config == ""
			fromURL := []string{"basic  v", "basic " + wireHex(latin1Bytes, "url", "urlpass") + " v"}
			alone := []string{"basic " + wireHex(latin1Bytes, "hdr", "hdrpass") + " v"}
			if !jdk {
				if got, err := find(t, "url", "urlpass", headers, "", false); err != nil || !slices.Equal(got, fromURL) {
					t.Errorf("a server with headers only: %q, want %q; error %v", got, fromURL, err)
				}
				for _, server := range []string{authorization, pair + authorization} {
					if got, err := find(t, "hdr", "hdrpass", server, "", false); err != nil || !slices.Equal(got, alone) {
						t.Errorf("an Authorization header: %q, want %q; error %v", got, alone, err)
					}
					got, err := find(t, "url", "urlpass", server, "", false)
					// Sent again after the 401 next to a username, as Maven does.
					if err == nil || len(got) == 0 || !slices.Equal(slices.Compact(got), alone) || !strings.Contains(err.Error(), "credentials from settings.xml server corp were rejected") {
						t.Errorf("a refused Authorization header: %q, want %q; error %v", got, alone, err)
					}
				}
			}
			// The JDK transport, Wagon and Maven 3.9.0 ignore preemptiveAuth.
			want := []string{sent}
			if jdk || tc.version == "3.8.8" || tc.version == "3.9.0" || strings.HasSuffix(tc.config, "wagon") {
				want = held
			}
			if got, err := find(t, user, pass, pair+headers, preemptive, false); err != nil || !slices.Equal(got, want) {
				t.Errorf("preemptiveAuth: %q, want %q; error %v", got, want, err)
			}
			t.Setenv("JVMUP_REPO_CORP_PASSWORD", "envpass")
			if !jdk {
				if got, err := find(t, "url", "urlpass", headers, "", false); err != nil || !slices.Equal(got, fromURL) {
					t.Errorf("JVMUP_REPO_CORP_PASSWORD alone: %q, want %q; error %v", got, fromURL, err)
				}
			}
			// Not sent, it leaves the server's Authorization header (#240).
			if got, err := find(t, "hdr", "hdrpass", authorization, "", false); err != nil || !slices.Equal(got, alone) {
				t.Errorf("JVMUP_REPO_CORP_PASSWORD alone, an Authorization header: %q, want %q; error %v", got, alone, err)
			}
			// An empty username keeps the server's back.
			t.Setenv("JVMUP_REPO_CORP_USERNAME", "")
			if got, err := find(t, "own", "ownpass", pair+headers, "", false); err == nil || slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, wireHex(latin1Bytes, "own", "ownpass")) }) {
				t.Errorf("an empty JVMUP_REPO_CORP_USERNAME: %q, error %v", got, err)
			}
			t.Setenv("JVMUP_REPO_CORP_USERNAME", "env")
			if got, err := find(t, "env", "envpass", pair+headers, "", false); err != nil || !slices.Equal(got, []string{"basic " + wireHex(latin1Bytes, "env", "envpass") + " v"}) {
				t.Errorf("JVMUP_REPO_CORP_*: %q, error %v", got, err)
			}
		})
	}
}

// The Clojure CLI sends the user and password in a repository's URL, JBang
// those of its settings.xml server, and both the server's <httpHeaders>
// with every request; next to a server without a username the URL's go,
// and an Authorization header goes alone (observed with the Clojure CLI
// 1.12.8.1686 and JBang 0.145.0) (#233).
func TestResolverToolsUserinfoAndServerHeaders(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	const pair = "<username>own</username><password>ownpass</password>"
	const test = "<property><name>X-Test</name><value>v</value></property>"
	authorization := "<property><name>Authorization</name><value>" + "Basic aGRyOmhkcnBhc3M=" + "</value></property>"
	in := func(headers string) string {
		return "<configuration><httpHeaders>" + headers + "</httpHeaders></configuration>"
	}
	for _, tc := range []struct{ tool, name, server, user, pass string }{
		{"clojure", "a username", pair + in(test), "url", "urlpass"},
		{"scripts", "a username", pair + in(test), "own", "ownpass"},
		{"clojure", "headers only", in(test), "url", "urlpass"},
		{"scripts", "headers only", in(test), "url", "urlpass"},
		{"clojure", "an Authorization header", pair + in(test+authorization), "hdr", "hdrpass"},
		{"scripts", "an Authorization header", pair + in(test+authorization), "hdr", "hdrpass"},
	} {
		t.Run(tc.tool+" "+tc.name, func(t *testing.T) {
			srv, seen, _ := configuredAuthRepo(t, tc.user, tc.pass)
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers><server><id>corp</id>" + tc.server + "</server></servers></settings>"})
			repo := model.Repository{ID: "corp", URL: strings.Replace(srv.URL, "://", "://url:urlpass@", 1) + "/basic/"}
			_, err := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool}).Versions(t.Context(), repo, "g", "a")
			want := []string{"basic  v", "basic " + wireHex(latin1Bytes, tc.user, tc.pass) + " v"}
			if tc.user == "hdr" {
				want = want[1:]
			}
			if got := seen(); err != nil || !slices.Equal(got, want) {
				t.Errorf("%q, want %q; error %v", got, want, err)
			}
		})
	}
}

// A Kotlin script takes only the username and the password of a settings.xml
// server, whose ID is the repository's URL with / and the like as _, and
// sends the URL's user and password first (observed with 2.5.0) (#240).
func TestKotlinScriptServer(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	const pair = "<username>own</username><password>ownpass</password>"
	const headers = "<configuration><httpHeaders><property><name>X-Test</name><value>v</value></property><property><name>Authorization</name><value>" + "Basic aGRyOmhkcnBhc3M=" + "</value></property></httpHeaders></configuration>"
	for _, tc := range []struct {
		name, server string
		login        bool
		user, pass   string
	}{
		{"a username", pair, false, "own", "ownpass"},
		{"a username and headers", pair + headers, false, "own", "ownpass"},
		{"headers only", headers, false, "", ""},
		{"a username, login in the URL", pair + headers, true, "url", "urlpass"},
		{"headers only, login in the URL", headers, true, "url", "urlpass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen, _ := configuredAuthRepo(t, tc.user, tc.pass)
			repo := model.Repository{ID: strings.TrimPrefix(srv.URL, "http://"), URL: srv.URL + "/basic/", Client: model.ClientKotlinScript}
			id := strings.NewReplacer(":", "_", "/", "_").Replace(repo.URL)
			if tc.login {
				id, repo.URL = repo.ID, strings.Replace(repo.URL, "://", "://url:urlpass@", 1)
			}
			home := t.TempDir()
			// The one with Kotlin's ID, not one before it with jvmup's.
			other := "<server><id>" + repo.ID + "</id><username>other</username><password>otherpass</password></server>"
			if tc.login {
				other = ""
			}
			writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + other + "<server><id>" + id + "</id>" + tc.server + "</server></servers></settings>"})
			_, err := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "scripts"}).Versions(t.Context(), repo, "g", "a")
			want := []string{"basic  "}
			if tc.user != "" {
				want = append(want, "basic "+wireHex(latin1Bytes, tc.user, tc.pass)+" ")
			}
			if got := seen(); (err == nil) != (tc.user != "") || !slices.Equal(got, want) {
				t.Errorf("%q, want %q; error %v", got, want, err)
			}
		})
	}
}

// A maven_repository_id in the options of a Kotlin script's @file:Repository is
// the ID of its settings.xml server and mirror; the server with the ID made from
// the URL then gets no request (observed with 2.5.0) (#245).
func TestKotlinScriptRepositoryID(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	srv, seen, _ := configuredAuthRepo(t, "own", "ownpass")
	repo := model.Repository{ID: "corp", URL: srv.URL + "/basic/", Client: model.ClientKotlinScript}
	made := strings.NewReplacer(":", "_", "/", "_").Replace(repo.URL)
	server := func(id string) string {
		return "<server><id>" + id + "</id><username>own</username><password>ownpass</password></server>"
	}
	for _, tc := range []struct {
		name, settings string
		ok             bool
	}{
		{"its server", "<servers>" + server("corp") + "</servers>", true},
		{"the URL's server", "<servers>" + server(made) + "</servers>", false},
		{"its mirror", "<servers>" + server("m") + "</servers><mirrors><mirror><id>m</id><mirrorOf>corp</mirrorOf><url>" + repo.URL + "</url></mirror></mirrors>", true},
	} {
		before := len(seen())
		home := t.TempDir()
		writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings>" + tc.settings + "</settings>"})
		_, err := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "scripts"}).Versions(t.Context(), repo, "g", "a")
		want := []string{"basic  "}
		if tc.ok {
			want = append(want, "basic "+wireHex(latin1Bytes, "own", "ownpass")+" ")
		}
		if got := seen()[before:]; (err == nil) != tc.ok || !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q; error %v", tc.name, got, want, err)
		}
	}
}

// Only the tool's own credentials wait for the 401: those of an sbt
// credentials file, which Maven and Leiningen never read, go with the
// first request, so a repository that answers 404 to an anonymous request
// is still read (#175).
func TestJvmupCredentialsFirst(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD")
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if user, pass, ok := r.BasicAuth(); !ok || user != "u" || pass != "p" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, tc := range []struct{ tool, version string }{{"maven", "3.9.11"}, {"maven", "3.10.3"}, {"maven", "4.0.0-rc-7"}, {"leiningen", ""}, {"clojure", ""}, {"scripts", ""}} {
		t.Run(tc.tool+" "+tc.version, func(t *testing.T) {
			mu.Lock()
			seen = nil
			mu.Unlock()
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".sbt/.credentials": "realm=r\nhost=" + strings.Split(host, ":")[0] + "\nuser=u\npassword=p\n"})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			v, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
			if err != nil || len(v) == 0 {
				t.Fatalf("versions %v, error %v", v, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) == 0 || seen[0] == "" {
				t.Errorf("Authorization %q, want it with the first request", seen)
			}
		})
	}
}
