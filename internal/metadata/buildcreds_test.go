package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Credentials the build tool resolved win over the files jvmup reads, by
// repository ID for a declared repository and else by host; JVMUP_REPO_*
// still wins over them.
func TestBuildCredentials(t *testing.T) {
	s := settings{
		Servers: []server{{ID: "corp", Username: "file-user", Password: "file-pass"}},
		build: []model.Credential{
			{RepositoryID: "corp", Username: "build-user", Password: "build-pass", Source: "Gradle's credentials for repository corp"},
			{RepositoryID: "empty", Username: "", Password: "x"},
			{RepositoryID: "pinned", Host: "pinned.example", Username: "pinned-user", Password: "p"},
			{Host: "Repo.Example:8443", Username: "host-user", Password: "host-pass", Source: "sbt credentials for repo.example"},
			{Host: "other.example", Username: "other-user", Password: "other-pass"},
		},
	}
	u := func(raw string) *url.URL {
		v, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		id       string
		url      string
		declared bool
		user     string
		source   string
	}{
		{"corp", "https://corp.example/m2/", true, "build-user", "Gradle's credentials for repository corp"},
		// A mirror stands in for corp: its ID is not the repository's.
		{"corp", "https://corp.example/m2/", false, "file-user", "settings.xml server corp"},
		{"empty", "https://none.example/", true, "", ""},
		{"pinned", "https://pinned.example/m2/", true, "pinned-user", ""},
		// Same ID on another host: not sent.
		{"pinned", "https://elsewhere.example/m2/", true, "", ""},
		{"any", "https://repo.example:8443/maven/", true, "host-user", "sbt credentials for repo.example"},
		{"any", "https://OTHER.example/maven/", true, "other-user", ""},
		{"any", "https://repo.example/maven/", true, "", ""},
	} {
		t.Run(fmt.Sprintf("%s %s %v", tc.id, tc.url, tc.declared), func(t *testing.T) {
			c, _ := s.credentials(tc.id, u(tc.url), tc.declared)
			if c.Username != tc.user || c.source != tc.source {
				t.Errorf("got %q from %q, want %q from %q", c.Username, c.source, tc.user, tc.source)
			}
		})
	}
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "env-user")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "env-pass")
	if c, _ := s.credentials("corp", u("https://corp.example/m2/"), true); c.Username != "env-user" || c.Password != "env-pass" {
		t.Errorf("JVMUP_REPO_CORP_*: got %q", c.Username)
	}
}

// Build credentials never show their secrets when printed.
func TestBuildConfigHidesSecrets(t *testing.T) {
	b := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "u-secret", Password: "p-secret"}}, MavenSettings: []byte("<password>p-secret</password>")}
	for _, out := range []string{fmt.Sprint(b), fmt.Sprintf("%v %+v %#v", b, b, b), fmt.Sprintf("%v %+v %#v", b.Credentials, b.Credentials[0], b.Credentials[0])} {
		if strings.Contains(out, "secret") {
			t.Errorf("printed a secret: %s", out)
		}
	}
	p := model.Project{Build: b}
	if out := fmt.Sprintf("%+v", p); strings.Contains(out, "secret") {
		t.Errorf("project printed a secret: %s", out)
	}
}

// Headers a build gives a repository (bleep's header authentication) are
// sent to it, never to another host it redirects to, and never shown.
func TestBuildHeaders(t *testing.T) {
	const token = "h-secret-9c1d"
	var targetGot atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetGot.Store(r.Header.Get("X-Token") + r.Header.Get("Authorization"))
		fmt.Fprint(w, fixture)
	}))
	defer target.Close()
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("X-Token") != token:
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasPrefix(r.URL.Path, "/redirect/"):
			http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
		case r.Header.Get("Authorization") == "Bearer "+token:
			fmt.Fprint(w, fixture)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer start.Close()
	host := strings.TrimPrefix(start.URL, "http://")
	build := func(h map[string]string) *model.BuildConfig {
		return &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Host: host, Headers: h, Source: "bleep config.yaml authentication for corp"}}}
	}
	for _, tc := range []struct {
		name, path string
		headers    map[string]string
		env        bool
		err        string
	}{
		{"headers sent", "/", map[string]string{"X-Token": token, "Authorization": "Bearer " + token}, false, ""},
		{"rejected names the source", "/", map[string]string{"X-Token": token}, false, "credentials from bleep config.yaml authentication for corp have no access"},
		{"missing header", "/", map[string]string{"X-Other": token}, false, "credentials from bleep config.yaml authentication for corp were rejected"},
		{"not forwarded on redirect", "/redirect/", map[string]string{"X-Token": token, "Authorization": "Bearer " + token}, false, ""},
		// JVMUP_REPO_* replaces the build's Authorization header.
		{"variables win over Authorization", "/", map[string]string{"X-Token": token, "authorization": "Bearer " + token}, true, "credentials from JVMUP_REPO_CORP_PASSWORD have no access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env {
				t.Setenv("JVMUP_REPO_CORP_USERNAME", "u")
				t.Setenv("JVMUP_REPO_CORP_PASSWORD", "p")
			}
			targetGot.Store("")
			vs, err := NewClient(Options{HomeDir: t.TempDir(), Build: build(tc.headers)}).Versions(t.Context(), model.Repository{ID: "corp", URL: start.URL + tc.path}, "g", "a")
			if tc.err == "" && (err != nil || len(vs) != 2) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("got %v %v, want error %q", vs, err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), token) {
				t.Errorf("the header value is in the error: %v", err)
			}
			if got := targetGot.Load().(string); got != "" {
				t.Errorf("the redirect target got the headers (%d bytes)", len(got))
			}
		})
	}
}

// Credentials with a realm or marked optional (bleep's authentications) are
// held back from the first request, as coursier 2.1.26's CacheUrl does:
// optional ones are sent after any 4xx but 408 and 429, realm-bound ones
// only after a Basic challenge for exactly their realm. Headers wait too.
// The coursier of Mill before 1.3.0 sends optional ones after a 408 and a
// 429 as well (observed with Mill 1.0.0, 1.0.5 and 1.1.0).
func TestBuildCredentialsHeldBack(t *testing.T) {
	const token = "held-secret-51f"
	for _, tc := range []struct {
		name     string
		realm    string
		optional bool
		status   int    // the answer to a request without credentials
		asked    string // the realm of that answer's Basic challenge, if any
		env      bool
		sbt      bool // an sbt credentials file for the host
		tool     string
		version  string
		sent     []bool
		err      string
	}{
		{name: "optional after a 401", optional: true, status: 401, asked: "Corp", sent: []bool{false, true}},
		{name: "optional after a hiding 404", optional: true, status: 404, sent: []bool{false, true}},
		{name: "optional after a 403", optional: true, status: 403, sent: []bool{false, true}},
		{name: "optional not after a 429", optional: true, status: 429, sent: []bool{false}, err: "HTTP 429"},
		{name: "optional not after a 408", optional: true, status: 408, sent: []bool{false}, err: "HTTP 408"},
		{name: "Mill 1.0.5: optional after a 408", optional: true, status: 408, tool: "mill", version: "1.0.5", sent: []bool{false, true}},
		{name: "Mill 1.1.0: optional after a 429", optional: true, status: 429, tool: "mill", version: "1.1.0-native", sent: []bool{false, true}},
		{name: "Mill 1.3.0-M1: optional after a 429", optional: true, status: 429, tool: "mill", version: "1.3.0-M1", sent: []bool{false, true}},
		// Mill 1.3.0 tries a 408 and a 429 again, without the credentials
		// (retryPolicy).
		{name: "Mill 1.3.0: optional not after a 429", optional: true, status: 429, tool: "mill", version: "1.3.0", sent: []bool{false, false, false, false, false}, err: "HTTP 429"},
		{name: "Mill of no known version: optional not after a 408", optional: true, status: 408, tool: "mill", sent: []bool{false, false, false, false, false}, err: "HTTP 408 (after 5 attempts, as Mill makes)"},
		{name: "Mill 1.0.0: realm not after a 408 that names none", realm: "Corp", status: 408, tool: "mill", version: "1.0.0", sent: []bool{false}, err: "HTTP 408"},
		{name: "realm matches", realm: "Corp", status: 401, asked: "Corp", sent: []bool{false, true}},
		{name: "optional realm matches on a 403", realm: "Corp", optional: true, status: 403, asked: "Corp", sent: []bool{false, true}},
		// coursier (2.1.24 to 2.1.27, CacheUrl) asks once more now that the
		// realm is known, again without the credentials, and gives up on
		// the same answer; jvmup leaves that repeat out (#37).
		{name: "realm differs", realm: "Corp", status: 401, asked: "Other", sent: []bool{false},
			err: `credentials from bleep corp not sent: they are for realm "Corp" and the repository asked for realm "Other"`},
		{name: "realm is case-sensitive", realm: "Corp", status: 401, asked: "corp", sent: []bool{false}, err: "not sent"},
		{name: "no realm in the challenge", realm: "Corp", status: 401, sent: []bool{false},
			err: `they are for realm "Corp" and the repository named no realm`},
		{name: "variables are sent at once", realm: "Corp", status: 401, asked: "Other", env: true, sent: []bool{true}},
		// The held entry keeps the host's other credentials away.
		{name: "held entry owns the repository", realm: "Corp", status: 401, asked: "Corp", sbt: true, sent: []bool{false, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			var sent []bool
			var other int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, pass, ok := r.BasicAuth()
				mu.Lock()
				defer mu.Unlock()
				if ok && user == "sbt-user" {
					other++
				}
				good := ok && user == "u" && pass == token && r.Header.Get("X-Token") == token || ok && user == "env"
				if strings.HasSuffix(r.URL.Path, "maven-metadata.xml") {
					sent = append(sent, good)
				}
				switch {
				case good:
					fmt.Fprint(w, fixture)
				default:
					if tc.asked != "" {
						w.Header().Set("WWW-Authenticate", `Basic realm="`+tc.asked+`"`)
					}
					w.WriteHeader(tc.status)
				}
			}))
			defer srv.Close()
			home := t.TempDir()
			if tc.sbt {
				writeFile(t, filepath.Join(home, ".sbt", ".credentials"), "realm=Corp\nhost=127.0.0.1\nuser=sbt-user\npassword=x\n")
			}
			if tc.env {
				t.Setenv("JVMUP_REPO_CORP_USERNAME", "env")
				t.Setenv("JVMUP_REPO_CORP_PASSWORD", "p")
			}
			build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "u", Password: token,
				Headers: map[string]string{"X-Token": token}, Realm: tc.realm, Optional: tc.optional, Source: "bleep corp"}}}
			vs, err := NewClient(Options{HomeDir: home, Build: build, Tool: tc.tool, ToolVersion: tc.version}).Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL}, "g", "a")
			if tc.err == "" && (err != nil || len(vs) != 2) || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("got %v %v, want error %q", vs, err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), token) {
				t.Errorf("the secret is in the error: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if fmt.Sprint(sent) != fmt.Sprint(tc.sent) {
				t.Errorf("credentials sent per metadata request: %v, want %v", sent, tc.sent)
			}
			if other != 0 {
				t.Errorf("the sbt credentials were sent %d times", other)
			}
		})
	}
}

// A coursier Authentication (a Mill repository's) is dropped on every
// redirect, to the same host too, unless passOnRedirect is set and the new
// location is https://, or http:// with httpsOnly false; then the user,
// password and headers all go along. Other build credentials stay with the
// same host, port and scheme. Observed with Mill 1.0.0, 1.0.5, 1.1.0 and
// 1.4.1 against a local server; a Gradle repository's HTTP header
// credentials too, observed with Gradle 8.5 and 9.9.4 (#119).
func TestBuildCredentialsOnRedirect(t *testing.T) {
	for _, tc := range []struct {
		name              string
		gradle            bool
		coursier          bool
		pass, httpsOnly   bool
		otherHost         bool
		headerOnly        bool
		wantUser, wantHdr bool
	}{
		{name: "build credentials stay on the same host", wantUser: true, wantHdr: true},
		{name: "build credentials leave another host", otherHost: true},
		{name: "coursier: dropped on the same host", coursier: true},
		{name: "coursier: dropped on another host", coursier: true, otherHost: true},
		{name: "coursier: passed on the same host", coursier: true, pass: true, wantUser: true, wantHdr: true},
		{name: "coursier: passed to another host", coursier: true, pass: true, otherHost: true, wantUser: true, wantHdr: true},
		{name: "coursier: https only keeps them from http", coursier: true, pass: true, httpsOnly: true, otherHost: true},
		{name: "coursier: headers alone are passed, without Basic", coursier: true, pass: true, otherHost: true, headerOnly: true, wantHdr: true},
		{name: "gradle: a header stays on the same host", gradle: true, headerOnly: true, wantHdr: true},
		{name: "gradle: a header leaves another host", gradle: true, headerOnly: true, otherHost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotUser, gotHdr, gotAuth atomic.Bool
			end := func(w http.ResponseWriter, r *http.Request) {
				user, _, ok := r.BasicAuth()
				gotUser.Store(ok && user == "u")
				gotAuth.Store(r.Header.Get("Authorization") != "")
				gotHdr.Store(r.Header.Get("X-Token") == "tok")
				fmt.Fprint(w, fixture)
			}
			target := httptest.NewServer(http.HandlerFunc(end))
			defer target.Close()
			var start *httptest.Server
			start = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/end/") {
					end(w, r)
					return
				}
				base := start.URL
				if tc.otherHost {
					base = target.URL
				}
				http.Redirect(w, r, base+"/end"+r.URL.Path, http.StatusFound)
			}))
			defer start.Close()
			c := model.Credential{RepositoryID: "corp", Username: "u", Password: "p", Headers: map[string]string{"X-Token": "tok"},
				CoursierRedirects: tc.coursier, PassOnRedirect: tc.pass, HTTPSOnly: tc.httpsOnly, Source: "the build"}
			if tc.headerOnly {
				c.Username, c.Password = "", ""
			}
			build := &model.BuildConfig{Credentials: []model.Credential{c}}
			opts := Options{HomeDir: t.TempDir(), Build: build}
			if tc.gradle {
				opts.Tool, opts.ToolVersion = "gradle", "9.9.4"
			}
			vs, err := NewClient(opts).Versions(t.Context(), model.Repository{ID: "corp", URL: start.URL + "/m2"}, "g", "a")
			if err != nil || len(vs) != 2 {
				t.Fatalf("got %v, %v", vs, err)
			}
			if gotUser.Load() != tc.wantUser || gotHdr.Load() != tc.wantHdr {
				t.Errorf("after the redirect: user %v, header %v; want %v, %v", gotUser.Load(), gotHdr.Load(), tc.wantUser, tc.wantHdr)
			}
			if tc.headerOnly && gotAuth.Load() {
				t.Error("an Authorization header was sent for header-only credentials")
			}
		})
	}
}

// Gradle's HTTP header credentials go to the repository of their ID and URL
// alone, not to one of the same name on the same host and another port,
// and credentials Gradle does not send (Unsent) are never replaced by
// coursier's entry for a 401's realm (#119).
func TestGradleHeaderCredentialsBound(t *testing.T) {
	t.Setenv("COURSIER_CREDENTIALS", "")
	type seen struct{ token, auth atomic.Bool }
	serve := func(s *seen, realm bool) *httptest.Server {
		newServer := httptest.NewServer
		if realm {
			// coursier sends its entries over https only.
			newServer = httptest.NewTLSServer
		}
		srv := newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Token") != "" {
				s.token.Store(true)
			}
			if r.Header.Get("Authorization") != "" {
				s.auth.Store(true)
			}
			if realm {
				w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, fixture)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	var a, b, c seen
	srvA, srvB, srvC := serve(&a, false), serve(&b, false), serve(&c, true)
	uc, _ := url.Parse(srvC.URL)
	t.Setenv("COURSIER_CREDENTIALS", uc.Host+"(corp) cu:cp")
	build := &model.BuildConfig{Credentials: []model.Credential{
		{RepositoryID: "maven", RepositoryURL: srvA.URL + "/m2", Host: strings.TrimPrefix(srvA.URL, "http://"),
			Headers: map[string]string{"X-Token": "t"}, Source: "Gradle's credentials for repository maven"},
		{RepositoryID: "corp", RepositoryURL: srvC.URL + "/m2", Unsent: true, Source: "Gradle's credentials for repository corp"},
	}}
	client := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle", ToolVersion: "9.9.4", Build: build})
	pool := x509.NewCertPool()
	pool.AddCert(srvC.Certificate())
	client.tlsConfig = &tls.Config{RootCAs: pool}
	for _, r := range []model.Repository{{ID: "maven", URL: srvA.URL + "/m2/"}, {ID: "maven", URL: srvB.URL + "/m2/"}} {
		if _, err := client.Versions(t.Context(), r, "g", "a"); err != nil {
			t.Fatalf("%s: %v", r.URL, err)
		}
	}
	if !a.token.Load() || b.token.Load() {
		t.Errorf("header to its repository %v, to another port %v", a.token.Load(), b.token.Load())
	}
	_, err := client.Versions(t.Context(), model.Repository{ID: "corp", URL: srvC.URL + "/m2/"}, "g", "a")
	if c.auth.Load() {
		t.Error("coursier's credentials were sent for Gradle's unsent ones")
	}
	if err == nil || !strings.Contains(err.Error(), "HttpHeaderAuthentication") {
		t.Errorf("error %v", err)
	}
}
