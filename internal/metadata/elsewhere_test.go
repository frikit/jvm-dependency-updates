package metadata

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A 401 or 403 from another host, which a redirect of the repository led to
// and which never got the repository's login, says so: the login was not
// rejected (#278).
func TestRefusedAfterRedirect(t *testing.T) {
	isolateLogins(t)
	unsetEnv(t, "SBT_CREDENTIALS")
	variables := map[string]string{"JVMUP_REPO_CORP_USERNAME": "u", "JVMUP_REPO_CORP_PASSWORD": "s3cret-p"}
	sbtFile := map[string]string{".sbt/.credentials": "realm=r\nhost=localhost\nuser=u\npassword=s3cret-p\n"}
	serverFile := map[string]string{".m2/settings.xml": "<settings><servers>" + corpServer + "</servers></settings>"}
	for _, tc := range []struct {
		name, tool string
		env, home  map[string]string
		asks       bool // the repository asks for the login before it redirects
		status     int
		source     string
	}{
		{"variables", "gradle", variables, nil, false, 401, "JVMUP_REPO_CORP_PASSWORD"},
		{"variables, asked first", "gradle", variables, nil, true, 401, "JVMUP_REPO_CORP_PASSWORD"},
		{"variables, 403", "gradle", variables, nil, false, 403, "JVMUP_REPO_CORP_PASSWORD"},
		{"variables, Maven", "maven", variables, nil, false, 401, "JVMUP_REPO_CORP_PASSWORD"},
		{"variables, coursier", "mill", variables, nil, false, 401, "JVMUP_REPO_CORP_PASSWORD"},
		{"variables, coursier, 403", "mill", variables, nil, true, 403, "JVMUP_REPO_CORP_PASSWORD"},
		{"sbt credentials file", "sbt", nil, sbtFile, false, 401, "sbt credentials"},
		{"sbt credentials file, another tool", "gradle", nil, sbtFile, false, 401, "sbt credentials"},
		{"settings.xml, read", "maven", nil, serverFile, false, 401, "settings.xml server corp"},
		{"settings.xml, read, 403", "scripts", nil, serverFile, false, 403, "settings.xml server corp"},
		{"settings.xml, not read", "amper", nil, serverFile, false, 401, "settings.xml server corp"},
		{"settings.xml, not read, asked first", "amper", nil, serverFile, true, 401, "settings.xml server corp"},
		{"settings.xml, not read, coursier", "mill", nil, serverFile, true, 401, "settings.xml server corp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other, seen := loginServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
				w.WriteHeader(tc.status)
			})
			// Another host name, and another port.
			target := "http://127.0.0.1:" + must(url.Parse(other.URL)).Port()
			repository := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.asks && r.Header.Get("Authorization") == "" {
					w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				http.Redirect(w, r, target+r.URL.Path, http.StatusFound)
			}))
			t.Cleanup(repository.Close)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			home := t.TempDir()
			writeFiles(t, home, tc.home)
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tc.tool})
			from := "http://localhost:" + must(url.Parse(repository.URL)).Port()
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: from}, "g", "a")
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Join(seen(), "") != "" {
				t.Errorf("the other host got %q", seen())
			}
			want := " not sent: the " + map[int]string{401: "401", 403: "403"}[tc.status] + " came from " + strings.TrimPrefix(target, "http://") +
				" after a redirect, and jvmup sends a repository's credentials only to the repository"
			if msg := err.Error(); !strings.Contains(msg, "credentials from "+tc.source) || !strings.Contains(msg, want) || strings.Contains(msg, "s3cret") {
				t.Errorf("%q, want %q", msg, want)
			}
		})
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
