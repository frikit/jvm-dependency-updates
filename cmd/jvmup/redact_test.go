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
		if r.Results[0].Status != "unchecked" || len(r.Errors) != 1 {
			t.Errorf("%+v: %+v", repos, r)
		}
	}
}

// The file-based readers drop such a password before they parse the URL, so
// jvmup export never prints it and the repository keeps its real host.
func TestSlashPasswordsNotExported(t *testing.T) {
	e2eHome(t, nil)
	for _, pw := range []string{"12/Zq9a", "Zq9b/x"} {
		url := "https://u:" + pw + "@host.example/m2"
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
			if code != 0 || strings.Contains(stdout.String()+stderr.String(), "Zq9") ||
				!strings.Contains(stdout.String(), `"url": "https://host.example/m2"`) {
				t.Errorf("%s %s: exit %d\n%s%s", name, pw, code, stdout.String(), stderr.String())
			}
		}
	}
}
