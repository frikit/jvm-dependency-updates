package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// challengeRepo answers a request without Authorization, or without
// accept when that is given, with a Basic challenge and records the Authorization of every request for the metadata of
// org.e2e:lib, "" for none.
func challengeRepo(t *testing.T, challenge, accept string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		got := header
		if auth, ok := strings.CutPrefix(header, "Basic "); ok {
			b, _ := base64.StdEncoding.DecodeString(auth)
			got = hex.EncodeToString(b)
		}
		if strings.HasSuffix(r.URL.Path, "/org/e2e/lib/maven-metadata.xml") {
			mu.Lock()
			seen = append(seen, got)
			mu.Unlock()
		}
		if header == "" || accept != "" && got != accept {
			w.Header().Set("WWW-Authenticate", challenge)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The way the build tool reads a repository (Groovy Grape's and sbt's Ivy)
// survives jvmup export and check --model as the model's "client": a model
// saved and checked later sends credentials as the tool does (#43).
func TestRepositoryClientRoundTrip(t *testing.T) {
	home := e2eHome(t, nil)
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		unsetenv(t, k)
	}
	srv, seen := challengeRepo(t, `Basic realm="r", charset="UTF-8"`, hex.EncodeToString([]byte("ué:pé€")))
	// Grape's settings name only the test repository, so nothing else is asked.
	writeHomeFiles(t, home, map[string]string{".groovy/grapeConfig.xml": `<ivysettings><resolvers><chain name="downloadGrapes">
<ibiblio name="corp" m2compatible="true" root="` + srv.URL + `/m2/"/></chain></resolvers></ivysettings>`})
	dir := writeProject(t, map[string]string{"app.groovy": "@Grab('org.e2e:lib:1.0')\nimport x\n"})
	r := cli(t, "export", dir)
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	var exported struct {
		Modules []struct {
			Repositories []map[string]any
		}
	}
	if err := json.Unmarshal([]byte(r.stdout), &exported); err != nil {
		t.Fatal(err)
	}
	if repos := exported.Modules[0].Repositories; len(repos) != 1 || repos[0]["client"] != "ivy" {
		t.Fatalf("repositories %v, want one with client ivy", repos)
	}
	model := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(model, []byte(r.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "ué")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "pé€")
	latin1, utf8 := hex.EncodeToString([]byte("u\xe9:p\xe9?")), hex.EncodeToString([]byte("ué:pé€"))
	// Ivy answers a challenge for UTF-8 with UTF-8.
	cli(t, "check", "--model", model, "--format", "json")
	if got, want := seen(), []string{latin1, utf8}; !reflect.DeepEqual(got, want) {
		t.Errorf("Ivy: Authorization %q, want %q", got, want)
	}
	// Without the field, the scripts' other runners (JBang) do not.
	stripped := strings.ReplaceAll(r.stdout, `"client": "ivy",`, "")
	stripped = strings.ReplaceAll(stripped, `,
          "client": "ivy"`, "")
	if strings.Contains(stripped, `"client"`) {
		t.Fatalf("client not removed from\n%s", stripped)
	}
	if err := os.WriteFile(model, []byte(stripped), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(seen())
	cli(t, "check", "--model", model, "--format", "json")
	if got, want := seen()[before:], []string{latin1}; !reflect.DeepEqual(got, want) {
		t.Errorf("without client: Authorization %q, want %q", got, want)
	}
}

// Leiningen, the Clojure CLI and JBang send the user and password written
// into a repository URL, percent-decoded, as ISO-8859-1, after a Basic
// challenge to a first request without them (observed with Leiningen
// 2.13.1, Clojure CLI 1.12.8.1686 and JBang 0.145.0); jvmup export shows
// none of it. The Clojure CLI refuses an http: repository unless
// CLOJURE_CLI_ALLOW_HTTP_REPO is set, and asks it nothing (#43).
func TestBuildFileUserinfo(t *testing.T) {
	e2eHome(t, nil)
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "LEIN_HOME", "CLJ_CONFIG", "CLOJURE_CLI_ALLOW_HTTP_REPO"} {
		unsetenv(t, k)
	}
	srv, seen := challengeRepo(t, `Basic realm="r"`, "")
	withUser := strings.Replace(srv.URL, "://", "://u%C3%A9:p%C3%A9%E2%82%AC@", 1) + "/m2/"
	latin1 := hex.EncodeToString([]byte("u\xe9:p\xe9?"))
	for _, tc := range []struct {
		tool  string
		files map[string]string
	}{
		{"leiningen", map[string]string{"project.clj": `(defproject app "0.1.0"
  :repositories ^:replace [["corp" {:url "` + withUser + `"}]]
  :dependencies [[org.e2e/lib "1.0"]])`}},
		{"clojure", map[string]string{"deps.edn": `{:deps {org.e2e/lib {:mvn/version "1.0"}}
 :mvn/repos {"central" nil "clojars" nil "corp" {:url "` + withUser + `"}}}`}},
		{"scripts", map[string]string{"app.java": "//REPOS corp=" + withUser + "\n//DEPS org.e2e:lib:1.0\nclass app {}\n"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			dir := writeProject(t, tc.files)
			if tc.tool == "clojure" {
				before := len(seen())
				r := cli(t, "check", "--tool", tc.tool, dir, "--format", "json")
				if got := seen()[before:]; len(got) != 0 || !strings.Contains(r.stdout+r.stderr, "CLOJURE_CLI_ALLOW_HTTP_REPO") {
					t.Errorf("http repository asked: Authorization %q\n%s%s", got, r.stdout, r.stderr)
				}
				// A model with the repository, its userinfo still in the
				// URL, is refused the same way.
				model := filepath.Join(t.TempDir(), "model.json")
				data := `{"schemaVersion": 1, "tool": "clojure", "modules": [{"name": "app", "dependencies": [{"group": "org.e2e", "artifact": "lib", "version": "1.0"}],
  "repositories": [{"id": "corp", "url": "` + withUser + `"}, {"id": "central", "url": "` + srv.URL + `/central/"}]}]}`
				if err := os.WriteFile(model, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				before = len(seen())
				r = cli(t, "check", "--model", model, "--format", "json")
				if got := seen()[before:]; len(got) != 0 || !strings.Contains(r.stdout+r.stderr, "CLOJURE_CLI_ALLOW_HTTP_REPO") {
					t.Errorf("check --model asked: Authorization %q\n%s%s", got, r.stdout, r.stderr)
				}
				// The same with the http repository among the plugin
				// repositories only, which a build dependency is looked up
				// in (#43).
				data = `{"schemaVersion": 1, "tool": "clojure", "modules": [{"name": "app", "dependencies": [{"group": "org.e2e", "artifact": "lib", "version": "1.0", "kind": "build"}],
  "repositories": [{"id": "central", "url": "https://central.invalid/m2/"}], "pluginRepositories": [{"id": "corp", "url": "` + withUser + `"}]}]}`
				if err := os.WriteFile(model, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				before = len(seen())
				r = cli(t, "check", "--model", model, "--format", "json")
				if got := seen()[before:]; len(got) != 0 || !strings.Contains(r.stdout+r.stderr, "CLOJURE_CLI_ALLOW_HTTP_REPO") {
					t.Errorf("check --model with an http plugin repository asked: Authorization %q\n%s%s", got, r.stdout, r.stderr)
				}
				t.Setenv("CLOJURE_CLI_ALLOW_HTTP_REPO", "true")
			}
			r := cli(t, "export", "--tool", tc.tool, dir)
			if r.code != 0 {
				t.Fatalf("exit %d\n%s", r.code, r.stderr)
			}
			if redact.HasUserinfo(r.stdout+r.stderr) || strings.Contains(r.stdout+r.stderr, "%C3") {
				t.Errorf("export shows the userinfo:\n%s%s", r.stdout, r.stderr)
			}
			before := len(seen())
			r = cli(t, "check", "--tool", tc.tool, dir, "--format", "json")
			if strings.Contains(r.stdout+r.stderr, "%C3") {
				t.Errorf("check shows the userinfo:\n%s%s", r.stdout, r.stderr)
			}
			if got, want := seen()[before:], []string{"", latin1}; !reflect.DeepEqual(got, want) {
				t.Errorf("Authorization %q, want %q\n%s%s", got, want, r.stdout, r.stderr)
			}
		})
	}
}
