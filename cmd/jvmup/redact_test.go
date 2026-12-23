package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A password with an unencoded / or @ in a repository ID or URL never
// reaches the report, in any format, though net/url reads part of it as the
// host, port or path.
func TestSlashPasswordsNeverPrinted(t *testing.T) {
	e2eHome(t, nil)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(s.Close)
	type repo struct {
		ID  string `json:"id,omitempty"`
		URL string `json:"url"`
	}
	for _, repos := range [][]repo{
		{{ID: "https://u:12/Zq9a@repo.example/m2", URL: s.URL + "/"}},
		{{ID: "https://u:Zq9/b@repo.example/m2", URL: s.URL + "/"}},
		{{ID: "https://u:Zq9@c/d@repo.example/m2", URL: s.URL + "/"}},
		// net/url rejects the port "Zq9": the lookup fails before any request.
		{{URL: "http://u:Zq9/e@127.0.0.1:1/m2"}},
	} {
		m := map[string]any{"schemaVersion": 1, "tool": "test", "modules": []any{map[string]any{
			"name": "app", "repositories": repos,
			"dependencies": []any{map[string]string{"group": "org.e2e", "artifact": "lib", "version": "1.0"}},
		}}}
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "model.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		r := e2eCheck(t, path, "Zq9")
		// A URL whose host may come from the password is not searched
		// (extract.MoveUserinfo): the module's dependencies say so.
		refused := repos[0].ID == ""
		if r.Results[0].Status != "unchecked" || !refused && len(r.Errors) != 1 ||
			refused && (len(r.Errors) != 0 || !strings.Contains(r.Results[0].Reason, "did not search repository http://127.0.0.1:1/m2")) {
			t.Errorf("%+v: %+v", repos, r)
		}
	}
}

// The file-based readers refuse such a URL, whose host net/url reads from
// the password, so jvmup export never prints the password and never names a
// host the build did not declare; a warning says how to fix the URL.
func TestSlashPasswordsNotExported(t *testing.T) {
	e2eHome(t, nil)
	// "" is a URL with an @ in its path, which keeps its host.
	for _, pw := range []string{"12/Zq9a", "Zq9b/x", ""} {
		url := "https://u:" + pw + "@host.example/m2"
		if pw == "" {
			url = "https://host.example/m2@v2"
		}
		for name, files := range map[string]map[string]string{
			"amper":   {"module.yaml": "product: jvm/app\nrepositories:\n  - " + url + "\ndependencies:\n  - a:b:1\n"},
			"bld":     {"lib/bld/bld-wrapper.properties": "bld.version=2.2.0\nbld.extension=a:b:1\nbld.repositories=" + url + "\n"},
			"bleep":   {"bleep.yaml": "$version: 0.0.13\nresolvers:\n  - " + url + "\nprojects:\n  app:\n    dependencies: a:b:1\n"},
			"clojure": {"deps.edn": `{:mvn/repos {"corp" {:url "` + url + `"}} :deps {a/b {:mvn/version "1"}}}`},
			"jeka":    {"jeka.properties": "jeka.repos.download=" + url + "\n", "jeka.project.deps": "[compile]\na:b:1\n"},
			"lein":    {"project.clj": `(defproject x "1" :repositories [["corp" "` + url + `"]] :dependencies [[a/b "1"]])`},
			"jbang":   {"App.java": "//REPOS corp=" + url + "\n//DEPS a:b:1\n"},
		} {
			dir := t.TempDir()
			for f, data := range files {
				path := filepath.Join(dir, filepath.FromSlash(f))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			code := run([]string{"export", dir}, &stdout, &stderr)
			out := stdout.String() + stderr.String()
			if pw == "" {
				if code != 0 || strings.Contains(out, "is not searched") || !strings.Contains(stdout.String(), `"url": "https://host.example/m2@v2"`) {
					t.Errorf("%s %s: exit %d\n%s", name, url, code, out)
				}
				continue
			}
			// JeKa declared only this repository: Maven Central does not
			// replace it.
			if name == "jeka" && strings.Contains(stdout.String(), "repo1.maven.org") {
				t.Errorf("jeka %s: looked up at Maven Central\n%s", pw, out)
			}
			if code != 0 || strings.Contains(out, "Zq9") || strings.Contains(stdout.String(), `"url": "https://host.example`) ||
				!strings.Contains(stderr.String(), "repository https://host.example/m2 is not searched") {
				t.Errorf("%s %s: exit %d\n%s%s", name, pw, code, stdout.String(), stderr.String())
			}
		}
	}
}

// A Leiningen no-proxy entry jvmup cannot read is quoted in a warning
// with any credentials in it masked, in text and JSON output (#183).
func TestLeiningenNoProxyEntryMasked(t *testing.T) {
	e2eHome(t, nil)
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "LEIN_JVM_OPTS", "LEIN_HOME", "http_no_proxy",
		"HTTPS_PROXY", "https_proxy", "HTTP_PROXY"} {
		unsetenv(t, k)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("http_proxy", proxy.URL)
	t.Setenv("no_proxy", "http://user:Zq9pa++word@cred.example.test:3128,localhost")
	dir := t.TempDir()
	project := `(defproject app "0.1.0" :repositories ^:replace [["corp" {:url "http://repo.example.invalid/m2/"}]] :dependencies [[org.e2e/lib "1.0"]])`
	if err := os.WriteFile(filepath.Join(dir, "project.clj"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"text", "json"} {
		var stdout, stderr bytes.Buffer
		run([]string{"check", "--tool", "leiningen", "--format", format, dir}, &stdout, &stderr)
		out := stdout.String() + stderr.String()
		if strings.Contains(out, "Zq9") || strings.Contains(out, "cred.example.test") || !strings.Contains(out, "no_proxy entry 1 (not shown, as the list may hold a password)") || !strings.Contains(out, "uses regular expression syntax jvmup cannot read") {
			t.Errorf("%s:\n%s", format, out)
		}
	}
}
