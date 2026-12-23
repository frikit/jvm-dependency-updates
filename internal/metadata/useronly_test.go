package metadata

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// basicOf is the Basic authentication value of user and pass, UTF-8.
func basicOf(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
}

// wantMasked fails the test unless each token, and the Basic
// authentication of it as a user without a password, is masked.
func wantMasked(t *testing.T, tokens ...string) {
	t.Helper()
	for _, tok := range tokens {
		if got := redact.Text("denied for " + tok); got != "denied for ***" {
			t.Errorf("%s: %q", tok, got)
		}
		if got := redact.Text("Authorization: Basic " + basicOf(tok, "")); got != "Authorization: Basic ***" {
			t.Errorf("Basic of %s: %q", tok, got)
		}
	}
}

// A user without a password is a token given as the user: every source of
// credentials that a build reads masks it in all output, as Basic too,
// before the build tool runs (#135).
func TestUserWithoutPasswordIsSecret(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	home, project, cfg := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{
		".m2/settings.xml": `<settings><servers><server><id>corp</id><username>serverTok135</username></server></servers>
<proxies><proxy><id>p</id><host>proxy.example</host><port>3128</port><username>proxyTok135</username></proxy></proxies></settings>`,
		".netrc":   "machine repo.example login netrcTok135\n",
		"cli.json": `{"repositories":{"credentials":[{"host":"repo.example","user":"value:cliTok135","password":"value:"}]}}`,
	})
	writeFiles(t, cfg, map[string]string{"credentials.properties": "corp.host=repo.example\ncorp.username=propsTok135\ncorp.password=\n"})
	t.Setenv("COURSIER_CONFIG_DIR", cfg)
	t.Setenv("COURSIER_CREDENTIALS", "repo.example inlineTok135:")
	t.Setenv("SCALA_CLI_CONFIG", filepath.Join(home, "cli.json"))
	// Read by jvmup alone, and by Go for the proxy, before any lookup.
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "envTok135")
	unsetEnv(t, "JVMUP_REPO_CORP_PASSWORD", "http_proxy", "https_proxy", "HTTP_PROXY")
	t.Setenv("HTTPS_PROXY", "proxyEnvTok135@proxy.example:3128")
	build := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "b", Username: "buildTok135"}}}
	for _, o := range []Options{
		{Tool: "maven", ToolVersion: "3.10.3"},
		{Tool: "mill", ToolVersion: "1.4.1"},
		{Tool: "bazel"},
		{Tool: "gradle", Build: build},
	} {
		o.HomeDir, o.ProjectDir = home, project
		RegisterSecrets(o)
	}
	// coursier reads its credentials files only without
	// COURSIER_CREDENTIALS.
	unsetEnv(t, "COURSIER_CREDENTIALS")
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "mill", ToolVersion: "1.4.1"})
	wantMasked(t, "serverTok135", "proxyTok135", "netrcTok135", "cliTok135", "propsTok135", "inlineTok135", "buildTok135", "envTok135", "proxyEnvTok135")
	// A user with a password is not a secret.
	redact.ForgetSecrets()
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "envPw135")
	unsetEnv(t, "HTTPS_PROXY")
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>plainUser135</username><password>serverPw135</password></server></servers></settings>`})
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.10.3"})
	if got := redact.Text("plainUser135 serverPw135 envTok135"); got != "plainUser135 *** envTok135" {
		t.Errorf("%q", got)
	}
}

// The user a lookup sends without a password is masked in all output, as
// the Basic authentication it went as, whichever source gave it, also one
// RegisterSecrets never read (JVMUP_REPO_<ID>_USERNAME alone) (#135).
func TestSentUserWithoutPasswordIsMasked(t *testing.T) {
	var mu sync.Mutex
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := r.Header.Get("Authorization")
		if a == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		auth = append(auth, a)
		mu.Unlock()
		fmt.Fprint(w, fixture)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, tc := range []struct {
		name, tool, version, token string
		files                      map[string]string
		env                        map[string]string
		build                      []model.Credential
	}{
		{name: "settings.xml server", tool: "maven", version: "3.10.3", token: "serverTok135",
			files: map[string]string{"home/.m2/settings.xml": `<settings><servers><server><id>corp</id><username>serverTok135</username></server></servers></settings>`}},
		{name: "JVMUP_REPO_CORP_USERNAME alone", tool: "maven", version: "3.10.3", token: "envTok135",
			env: map[string]string{"JVMUP_REPO_CORP_USERNAME": "envTok135"}},
		{name: "inline host user:", tool: "mill", version: "1.4.1", token: "inlineTok135",
			env: map[string]string{"COURSIER_CREDENTIALS": srv.URL + " inlineTok135:"}},
		{name: "empty .password", tool: "mill", version: "1.4.1", token: "propsTok135",
			files: map[string]string{"cfg/credentials.properties": "corp.host=" + srv.URL + "\ncorp.username=propsTok135\ncorp.password=\n"}},
		{name: `scala-cli password "value:"`, tool: "scala-cli", version: "1.20.0", token: "cliTok135",
			files: map[string]string{"home/cli.json": `{"repositories":{"credentials":[{"host":"` + srv.URL + `","user":"value:cliTok135","password":"value:"}]}}`},
			env:   map[string]string{"SCALA_CLI_CONFIG": "{dir}/home/cli.json"}},
		{name: "build credential", tool: "gradle", version: "9.9.4", token: "buildTok135",
			build: []model.Credential{{RepositoryID: "corp", Host: host, Username: "buildTok135", Source: "src"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			mu.Lock()
			auth = nil
			mu.Unlock()
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			t.Setenv("COURSIER_CONFIG_DIR", filepath.Join(dir, "cfg"))
			t.Setenv("SCALA_CLI_CONFIG", filepath.Join(dir, "absent.json"))
			unsetEnv(t, "COURSIER_CREDENTIALS", "JVMUP_REPO_CORP_USERNAME")
			for k, v := range tc.env {
				t.Setenv(k, strings.ReplaceAll(v, "{dir}", dir))
			}
			c := NewClient(Options{HomeDir: filepath.Join(dir, "home"), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version,
				Build: &model.BuildConfig{Credentials: tc.build}})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/"}, "g", "a"); err != nil {
				t.Fatalf("lookup: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"Basic " + basicOf(tc.token, "")}; strings.Join(auth, ",") != strings.Join(want, ",") {
				t.Fatalf("sent %q, want %q", auth, want)
			}
			wantMasked(t, tc.token)
		})
	}
}
