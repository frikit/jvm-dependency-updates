package metadata

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// unreadTools are the build tools that do not read settings.xml servers,
// and one jvmup does not know.
var unreadTools = []string{"amper", "bazel", "bld", "bleep", "buck2", "gradle", "jeka", "leiningen", "mill", "pants", "please", "sbt", "scala-cli", "other"}

// isolateLogins leaves out the machine's own logins, proxies and settings.
func isolateLogins(t *testing.T) {
	t.Helper()
	isolateMaven(t)
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS", "COURSIER_MIRRORS", "NETRC")
	unsetRepoEnv(t, "corp")
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
	fakeRetryClock(t)
}

// loginServer answers each request with answer and logs what its
// Authorization and X-Token headers were.
func loginServer(t *testing.T, answer http.HandlerFunc) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization")+r.Header.Get("X-Token"))
		mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// asks answers a request without a login with status and challenge, and one
// with a login with the metadata.
func asks(status int, challenge string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization")+r.Header.Get("X-Token") != "" {
			w.Write([]byte(fixture))
			return
		}
		if challenge != "" {
			w.Header().Set("WWW-Authenticate", challenge)
		}
		w.WriteHeader(status)
	}
}

const (
	corpServer  = `<server><id>corp</id><username>u</username><password>s3cret-p</password></server>`
	corpLogin   = "Basic dTpzM2NyZXQtcA=="
	corpHeaders = `<server><id>corp</id><configuration><httpHeaders><property><name>X-Token</name><value>s3cret-t</value></property></httpHeaders></configuration></server>`
)

// A settings.xml server's login waits for a 401 that asks for Basic
// authentication when the build tool does not read that file; otherwise the
// error or a warning says why it did not go (#291).
func TestUnreadServerWaits(t *testing.T) {
	isolateLogins(t)
	const vars = "set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD"
	// A 404 is asked again as a directory listing.
	for _, tool := range unreadTools {
		for _, tc := range []struct {
			name, server string
			answer       http.HandlerFunc
			want         []string
			err, warning string
		}{
			{"no login asked", corpServer, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(fixture)) }, []string{""}, "", ""},
			{"Basic", corpServer, asks(401, `Basic realm="r"`), []string{"", corpLogin}, "", "jvmup sent its login to http://"},
			{"Basic without a realm", corpServer, asks(401, `Basic`), []string{"", corpLogin}, "", "jvmup sent its login to http://"},
			{"Bearer", corpServer, asks(401, `Bearer`), []string{""}, vars, ""},
			{"403", corpServer, asks(403, ``), []string{""}, vars, ""},
			{"404", corpServer, asks(404, ``), []string{"", ""}, "", vars},
			{"headers", corpHeaders, asks(401, `Bearer`), []string{"", "s3cret-t"}, "", "jvmup sent its login to http://"},
			{"headers, 404", corpHeaders, asks(404, ``), []string{"", ""}, "", vars},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				s, seen := loginServer(t, tc.answer)
				home := t.TempDir()
				writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + tc.server + "</servers></settings>"})
				c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool})
				_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/m2"}, "g", "a")
				if got := seen(); !slices.Equal(got, tc.want) {
					t.Errorf("sent %q, want %q", got, tc.want)
				}
				if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
					t.Errorf("err %v, want %q", err, tc.err)
				}
				got := strings.Join(c.Warnings(), "\n")
				if (tc.warning == "") != !strings.Contains(got, "server corp") || !strings.Contains(got, tc.warning) {
					t.Errorf("warnings %q, want %q", got, tc.warning)
				}
				if err != nil {
					got += err.Error()
				}
				if strings.Contains(got, "s3cret") {
					t.Errorf("a secret in %q", got)
				}
			})
		}
	}
}

// The tools that read the file keep their own rule.
func TestReadServerKeepsRule(t *testing.T) {
	isolateLogins(t)
	for tool, want := range map[string][]string{"maven": {corpLogin}, "ant": {corpLogin}, "scripts": {"", corpLogin}} {
		s, seen := loginServer(t, asks(401, `Basic realm="r"`))
		home := t.TempDir()
		writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + corpServer + "</servers></settings>"})
		if _, err := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool}).Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL + "/m2"}, "g", "a"); err != nil {
			t.Error(tool, err)
		}
		if got := seen(); !slices.Equal(got, want) {
			t.Errorf("%s: sent %q, want %q", tool, got, want)
		}
	}
}

// Such a login never goes over plain HTTP to another machine, nor to an
// origin the settings do not declare for its ID when they declare one, as
// Maven Central is for central (#291).
func TestUnreadServerRefused(t *testing.T) {
	isolateLogins(t)
	server := func(id, rest string) string {
		return "<server><id>" + id + "</id><username>u</username><password>s3cret-p</password>" + rest + "</server>"
	}
	origins := "<repositoryOrigins><repositoryOrigin>https://repo.example</repositoryOrigin></repositoryOrigins>"
	scope := func(v string) string {
		return "<profiles><profile><id>p</id><properties><maven.repository.credentialScope>" + v + "</maven.repository.credentialScope></properties></profile></profiles><activeProfiles><activeProfile>p</activeProfile></activeProfiles>"
	}
	for _, tc := range []struct {
		name, id, url, server, rest, refused string
	}{
		{"https", "corp", "https://repo.example/m2", server("corp", ""), "", ""},
		{"plain HTTP", "corp", "http://repo.example/m2", server("corp", ""), "", "to http://repo.example over plain HTTP"},
		{"plain HTTP, declared", "corp", "http://repo.example/m2", server("corp", ""), "<mirrors><mirror><id>corp</id><mirrorOf>x</mirrorOf><url>http://repo.example/m2</url></mirror></mirrors>", "over plain HTTP"},
		{"this machine", "corp", "http://localhost:8081/m2", server("corp", ""), "", ""},
		{"this machine, IPv6", "corp", "http://[::1]:8081/m2", server("corp", ""), "", ""},
		{"declared", "corp", "https://repo.example/other", server("corp", origins), "", ""},
		{"declared elsewhere", "corp", "https://other.example/m2", server("corp", origins), "", "as the origins declared for this ID are https://repo.example"},
		{"another port", "corp", "https://repo.example:8443/m2", server("corp", origins), "", "as the origins declared"},
		{"central", "central", "https://other.example/m2", server("central", ""), "", "as the origins declared for this ID are https://repo.maven.apache.org"},
		{"strict", "corp", "https://repo.example/m2", server("corp", ""), scope("strict"), "with maven.repository.credentialScope=strict"},
		{"id", "corp", "https://other.example/m2", server("corp", origins), scope("id"), ""},
		{"headers", "corp", "http://repo.example/m2", corpHeaders, "", "over plain HTTP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + tc.server + "</servers>" + tc.rest + "</settings>"})
			// A file of the project widens nothing.
			writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dmaven.repository.credentialScope=id\n"})
			u, _ := url.Parse(tc.url)
			s, err := readSettings(Options{HomeDir: home, ProjectDir: dir, Tool: "gradle"})
			if err != nil {
				t.Fatal(err)
			}
			c, note := s.credentials(tc.id, u, true)
			if tc.refused == "" {
				if !c.sends() || !c.held() || note != "" {
					t.Errorf("sends %v, held %v, note %q", c.sends(), c.held(), note)
				}
				return
			}
			want := "set JVMUP_REPO_" + strings.ToUpper(tc.id) + "_USERNAME and"
			if c.sends() || c.Password != "" || !strings.Contains(note, tc.refused) || !strings.Contains(note, want) || strings.Contains(note, "s3cret") {
				t.Errorf("sends %v, note %q, want %q and %q", c.sends(), note, tc.refused, want)
			}
			// One variable alone gets nothing of the server.
			t.Setenv("JVMUP_REPO_"+strings.ToUpper(tc.id)+"_USERNAME", "env")
			if c, _ := s.credentials(tc.id, u, true); c.Username != "env" || c.Password != "" || len(c.headers) > 0 {
				t.Errorf("with a user name alone: %q, password %v, headers %d", c.Username, c.Password != "", len(c.headers))
			}
		})
	}
}

// A refused login is named where the repository asks for one, or hides what
// it has.
func TestUnreadServerRefusedSaysWhy(t *testing.T) {
	isolateLogins(t)
	settings := "<settings><servers>" + strings.Replace(corpServer, "</server>", "<repositoryOrigins><repositoryOrigin>https://repo.example</repositoryOrigin></repositoryOrigins></server>", 1) + "</servers></settings>"
	for _, tool := range []string{"amper", "mill"} {
		for _, status := range []int{401, 404} {
			s, seen := loginServer(t, asks(status, `Basic realm="r"`))
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": settings})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "g", "a")
			got := strings.Join(c.Warnings(), "\n")
			if err != nil {
				got += err.Error()
			}
			if want := "as the origins declared for this ID are https://repo.example; set JVMUP_REPO_CORP_USERNAME"; !strings.Contains(got, want) || strings.Contains(got, "s3cret") {
				t.Errorf("%s %d: %q", tool, status, got)
			}
			if got := seen(); strings.Join(got, "") != "" {
				t.Errorf("%s %d: sent %q", tool, status, got)
			}
		}
	}
}

// JVMUP_REPO_<ID>_* go with the first request, both of them; one alone
// completes the server's login, which waits. A login of the tool's own is
// never replaced.
func TestUnreadServerAndOtherSources(t *testing.T) {
	isolateLogins(t)
	for _, tc := range []struct {
		name, tool string
		env        map[string]string
		server     string
		want       []string
	}{
		{"both variables", "gradle", map[string]string{"JVMUP_REPO_CORP_USERNAME": "e", "JVMUP_REPO_CORP_PASSWORD": "s3cret-e"}, corpServer, []string{"Basic ZTpzM2NyZXQtZQ=="}},
		{"both variables, headers", "gradle", map[string]string{"JVMUP_REPO_CORP_USERNAME": "e", "JVMUP_REPO_CORP_PASSWORD": "s3cret-e"}, corpHeaders, []string{"Basic ZTpzM2NyZXQtZQ=="}},
		{"user name alone", "gradle", map[string]string{"JVMUP_REPO_CORP_USERNAME": "e"}, corpServer, []string{"", "Basic ZTpzM2NyZXQtcA=="}},
		{"user name alone, coursier", "mill", map[string]string{"JVMUP_REPO_CORP_USERNAME": "e"}, corpServer, []string{"", "Basic ZTpzM2NyZXQtcA=="}},
		{"coursier's entry", "scala-cli", map[string]string{"COURSIER_CREDENTIALS": "127.0.0.1 c:s3cret-c"}, corpServer, []string{"", "Basic YzpzM2NyZXQtYw=="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, seen := loginServer(t, asks(401, `Basic realm="r"`))
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><servers>" + tc.server + "</servers></settings>"})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: map[string]string{"scala-cli": "1.19.0"}[tc.tool]})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "g", "a"); err != nil {
				t.Error(err)
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
}
