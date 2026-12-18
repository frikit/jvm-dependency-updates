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

// A saved model's repository that lost the credential parameters of its
// URL and has no credentials of its own, but redirects to a host the tool
// has an entry for: the tool's coursier sends that entry there, so what
// the repository lacks is missing once the entry went, and unchecked when
// none did (#80).
func TestCheckModelQueryCredentialsRedirect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{"COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "XDG_CONFIG_HOME", "LOCALAPPDATA", "NETRC",
		"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "JVMUP_REPO_QC_80_USERNAME", "JVMUP_REPO_QC_80_PASSWORD"} {
		t.Setenv(k, "")
	}
	// The target asks for u:p and lacks the dependency.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "u" || pass != "p" {
			w.Header().Set("WWW-Authenticate", `Basic realm="Corp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(origin.Close)
	// Mill's coursier picks the entry when the target asks; for a tool jvmup
	// does not know, coursier's entry for the target goes with the
	// redirected request (CheckRedirect); Maven reads none of them (#147).
	for _, tool := range []string{"mill", "example", "maven"} {
		m := `{"schemaVersion":1,"tool":"` + tool + `","modules":[{"name":"core",
	  "repositories":[{"id":"qc-80","url":"` + origin.URL + `/","queryCredentials":"access_token"}],
	  "dependencies":[{"group":"com.example","artifact":"absent","version":"1.0"}]}]}`
		path := filepath.Join(t.TempDir(), "model.json")
		if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ entry, want, why string }{
			// An entry for the target alone (with its scheme, so over HTTP).
			{target.URL + " u:p", "missing", ""},
			{"", "unchecked", ""},
			// An entry for another host: nothing went.
			{"other.example u:p", "unchecked", "repository lookup failed"},
		} {
			if tool == "maven" && tc.want == "missing" {
				tc.want, tc.why = "unchecked", "repository lookup failed"
			}
			t.Setenv("COURSIER_CREDENTIALS", tc.entry)
			var out, errOut bytes.Buffer
			run([]string{"check", "--model", path, "--format", "json"}, &out, &errOut)
			var doc struct {
				Results []struct{ Status, Reason string }
			}
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Results) != 1 {
				t.Fatalf("%s: %v: %s %s", tool, err, out.String(), errOut.String())
			}
			if st, why := doc.Results[0].Status, doc.Results[0].Reason; st != tc.want || !strings.Contains(why, tc.why) {
				t.Errorf("%s, entry %q: %s (%s)", tool, tc.entry, st, why)
			}
		}
	}
}
