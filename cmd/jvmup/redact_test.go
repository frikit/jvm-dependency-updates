package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
