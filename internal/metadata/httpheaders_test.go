package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// headerServer is a repository that records the headers of each request and
// answers 401 unless check accepts them, with the challenge when one is set
// (setChallenge).
type headerServer struct {
	*httptest.Server
	mu        sync.Mutex
	seen      []http.Header
	challenge string
}

// setChallenge makes the server's 401 carry challenge as its
// WWW-Authenticate header.
func (h *headerServer) setChallenge(challenge string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.challenge = challenge
}

func newHeaderServer(t *testing.T, check func(http.Header) bool) *headerServer {
	t.Helper()
	// Maven 3.9 and 3.10 send a server's username and password after a 401
	// that asks for Basic authentication (#175).
	h := &headerServer{challenge: `Basic realm="r"`}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen = append(h.seen, r.Header.Clone())
		challenge := h.challenge
		h.mu.Unlock()
		if !check(r.Header) {
			if challenge != "" {
				w.Header().Set("WWW-Authenticate", challenge)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *headerServer) requests() []http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen
}

// The <httpHeaders> of a settings.xml server go with each request to its
// repository, as Maven 3.8.8 and 3.10.3 send them: names and values
// trimmed, ${env.X} expanded, the last of two equal names, and each value
// encoded as Maven's HTTP client encodes it (#20).
func TestSettingsHTTPHeaders(t *testing.T) {
	isolateMaven(t)
	t.Setenv("JVMUP_TEST_HDR", "envval")
	const server = `<server><id>corp</id><configuration><httpHeaders>
<property><name>Private-Token</name><value>tok-s3cret</value></property>
<property><name> X-Spaced </name><value>  spaced value  </value></property>
<property><name>X-Env</name><value>pre-${env.JVMUP_TEST_HDR}-post</value></property>
<property><name>X-Dup</name><value>first</value></property>
<property><name>X-Dup</name><value>second</value></property>
<property><name>X-Latin</name><value>é€&#x85;</value></property>
</httpHeaders></configuration></server>`
	want := map[string]string{
		"Private-Token": "tok-s3cret", "X-Spaced": "spaced value", "X-Env": "pre-envval-post",
		"X-Dup": "second", "X-Latin": "\xe9??",
	}
	for _, tc := range []struct {
		name      string
		files     map[string]string
		effective string
	}{
		{name: "settings.xml", files: map[string]string{".m2/settings.xml": "<settings><servers>" + server + "</servers></settings>"}},
		// help:effective-settings prints the configuration as Maven read it.
		{name: "effective settings", effective: `<?xml version="1.0" encoding="UTF-8"?>
<settings xmlns="http://maven.apache.org/SETTINGS/1.2.0"><servers>` + server + `</servers></settings>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHeaderServer(t, func(h http.Header) bool { return h.Get("Private-Token") == "tok-s3cret" })
			home := t.TempDir()
			writeFiles(t, home, tc.files)
			opts := Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: t.TempDir()}
			if tc.effective != "" {
				opts.Build = &model.BuildConfig{MavenSettings: []byte(tc.effective)}
			}
			vs, err := NewClient(opts).Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "g", "a")
			if err != nil || len(vs) != 2 {
				t.Fatal(vs, err)
			}
			got := s.requests()[0]
			for name, v := range want {
				if got.Get(name) != v {
					t.Errorf("%s: got %q, want %q", name, got.Get(name), v)
				}
			}
			if got.Get("Authorization") != "" {
				t.Errorf("Authorization %q", got.Get("Authorization"))
			}
		})
	}
}

// An Authorization header replaces Basic authentication, as in Maven; a
// header value with an undefined ${env.X} is sent as written, with the
// username and password, as Maven 3.8.8 and 3.10.3 send it (#23), while
// one in a header name, which no HTTP client can send, makes jvmup ignore
// the server entry, as for a username; headers never go to another repository, to a
// mirrored repository's ID or across a redirect to another host; an
// encrypted value is sent as written, as Maven sends it; JVMUP_REPO_*
// replaces an Authorization header. No value appears in errors.
func TestSettingsHTTPHeaderRules(t *testing.T) {
	isolateMaven(t)
	unsetenv(t, "JVMUP_TEST_UNSET")
	other := newHeaderServer(t, func(http.Header) bool { return true })
	settingsWith := func(servers, mirrors string) string {
		return "<settings><servers>" + servers + "</servers><mirrors>" + mirrors + "</mirrors></settings>"
	}
	header := func(id, name, value string, extra string) string {
		return "<server><id>" + id + "</id>" + extra + "<configuration><httpHeaders><property><name>" + name + "</name><value>" + value + "</value></property></httpHeaders></configuration></server>"
	}
	for _, tc := range []struct {
		name     string
		settings func(url string) string
		repoID   string
		redirect bool
		env      map[string]string
		want     map[string]string // headers of the first request; "" = absent
		err      string
	}{
		{
			name: "Authorization header replaces Basic",
			settings: func(string) string {
				return settingsWith(header("corp", "Authorization", "Bearer s3cret-a", "<username>u</username><password>s3cret-p</password>"), "")
			},
			repoID: "corp", want: map[string]string{"Authorization": "Bearer s3cret-a"},
		},
		{
			name: "header and Basic",
			settings: func(string) string {
				return settingsWith(header("corp", "Private-Token", "s3cret-t", "<username>u</username><password>s3cret-p</password>"), "")
			},
			// Maven 3.10 holds the username and password back until a 401
			// that asks for Basic authentication, which the header spares
			// (#175).
			repoID: "corp", want: map[string]string{"Private-Token": "s3cret-t", "Authorization": ""},
		},
		{
			name: "undefined variable",
			settings: func(string) string {
				return settingsWith(header("corp", "Private-Token", "pre-${env.JVMUP_TEST_UNSET}", "<username>u</username><password>s3cret-p</password>"), "")
			},
			repoID: "corp", want: map[string]string{"Private-Token": "pre-${env.JVMUP_TEST_UNSET}", "Authorization": ""},
		},
		{
			name: "undefined variable, rejected",
			settings: func(string) string {
				return settingsWith(header("corp", "Private-Token", "${env.JVMUP_TEST_UNSET}", ""), "")
			},
			repoID: "corp", want: map[string]string{"Private-Token": "${env.JVMUP_TEST_UNSET}"},
			err: "metadata request returned HTTP 401 (settings.xml server corp: ${env.JVMUP_TEST_UNSET} in a header value is not defined, so the value was sent as written, as Maven sends it)",
		},
		{
			name: "undefined variable in a name",
			settings: func(string) string {
				return settingsWith(header("corp", "X-${env.JVMUP_TEST_UNSET}", "s3cret-t", ""), "")
			},
			repoID: "corp", want: map[string]string{"Private-Token": ""},
			err: "metadata request returned HTTP 401 (settings.xml server corp ignored: ${env.JVMUP_TEST_UNSET} is not defined)",
		},
		{
			name:     "another repository",
			settings: func(string) string { return settingsWith(header("other", "Private-Token", "s3cret-t", ""), "") },
			repoID:   "corp", want: map[string]string{"Private-Token": ""},
			err: "metadata request returned HTTP 401 (no credentials found; set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD)",
		},
		{
			name: "mirror",
			settings: func(url string) string {
				return settingsWith(header("corp", "X-Corp", "s3cret-c", "")+header("mir", "Private-Token", "s3cret-t", ""),
					"<mirror><id>mir</id><mirrorOf>corp</mirrorOf><url>"+url+"</url></mirror>")
			},
			repoID: "corp", want: map[string]string{"Private-Token": "s3cret-t", "X-Corp": ""},
		},
		{
			name:     "encrypted value",
			settings: func(string) string { return settingsWith(header("corp", "Private-Token", testSecretEncrypted, ""), "") },
			repoID:   "corp", want: map[string]string{"Private-Token": testSecretEncrypted},
			err: "metadata request returned HTTP 401 (credentials from settings.xml server corp were rejected)",
		},
		{
			name:     "JVMUP_REPO_* replaces an Authorization header",
			settings: func(string) string { return settingsWith(header("corp", "Authorization", "Bearer s3cret-a", ""), "") },
			repoID:   "corp", env: map[string]string{"JVMUP_REPO_CORP_USERNAME": "u", "JVMUP_REPO_CORP_PASSWORD": "s3cret-p"},
			want: map[string]string{"Authorization": "Basic dTpzM2NyZXQtcA=="},
		},
		{
			name:     "redirect to another host",
			settings: func(string) string { return settingsWith(header("corp", "Private-Token", "s3cret-t", ""), "") },
			repoID:   "corp", redirect: true, want: map[string]string{"Private-Token": ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			s := newHeaderServer(t, func(h http.Header) bool {
				return h.Get("Private-Token") == "s3cret-t" || strings.HasPrefix(h.Get("Authorization"), "B")
			})
			url := s.URL
			if tc.redirect {
				// The repository sends every request on to the other host.
				r := httptest.NewServer(http.RedirectHandler(other.URL+"/m2", http.StatusFound))
				t.Cleanup(r.Close)
				s.seen, url = nil, r.URL
			}
			home := t.TempDir()
			writeFile(t, filepath.Join(home, ".m2", "settings.xml"), tc.settings(s.URL))
			opts := Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: t.TempDir()}
			_, err := NewClient(opts).Versions(t.Context(), model.Repository{ID: tc.repoID, URL: url}, "g", "a")
			if (err == nil) != (tc.err == "") || err != nil && err.Error() != tc.err {
				t.Fatalf("error %v, want %q", err, tc.err)
			}
			if err != nil && strings.Contains(err.Error(), "s3cret") {
				t.Errorf("secret in error %q", err)
			}
			reqs := s.requests()
			if tc.redirect {
				reqs = other.requests()
				other.seen = nil
			}
			if len(reqs) == 0 {
				t.Fatal("no request")
			}
			for name, v := range tc.want {
				if got := reqs[0].Get(name); got != v {
					t.Errorf("%s: got %q, want %q", name, got, v)
				}
			}
		})
	}
}

// Header values are secrets: neither notes, warnings nor %v of the
// settings show them.
func TestSettingsHTTPHeadersNotShown(t *testing.T) {
	isolateMaven(t)
	unsetenv(t, "JVMUP_TEST_UNSET")
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".m2", "settings.xml"), `<settings><servers>
<server><id>a</id><configuration><httpHeaders><property><name>Private-Token</name><value>s3cret-t</value></property></httpHeaders></configuration></server>
<server><id>b</id><configuration><httpHeaders><property><name>X</name><value>s3cret-u${env.JVMUP_TEST_UNSET}</value></property></httpHeaders></configuration></server>
</servers></settings>`)
	s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse("https://repo.example/m2")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.credentials("a", u, true)
	_, note := s.credentials("b", u, true)
	all := fmt.Sprintf("%v %+v %#v %v %+v %#v %s %s %v %v", s.Servers, s.Servers, s.Servers, a, a, a, note, s.authHint(401, "a", u, a, ""), s.notes, s.warnings)
	if a.headers["Private-Token"] != "s3cret-t" || !strings.Contains(note, "${env.JVMUP_TEST_UNSET}") {
		t.Fatalf("server a %v, note %q", a.headers != nil, note)
	}
	if strings.Contains(all, "s3cret") {
		t.Errorf("secret shown: %s", all)
	}
}
