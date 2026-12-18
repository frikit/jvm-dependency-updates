package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The Authorization header the lookups send for a pair with characters
// beyond ASCII, in the charset each tool uses, is masked wherever it
// appears in output (#52).
func TestSentBasicIsMasked(t *testing.T) {
	var mu sync.Mutex
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Values("Authorization")...)
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			// Maven 3.9 and 3.10 answer it (#175), and Maven's Wagon (#167).
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, pass := range []string{"s3cret-é€", "s3cret-é\u0085x"} {
		for _, tc := range []struct {
			tool, version, client string
		}{
			{"gradle", "9.9.4", ""},
			{"maven", "3.10.3", ""},
			{"maven", "3.9.11", ""},
			{"maven", "3.8.8", ""},
			{"sbt", "1.11.7", model.ClientIvy},
			{"sbt", "1.11.7", model.ClientIvyHTTPClient},
			{"sbt", "1.11.7", ""},
			{"mill", "1.4.1", ""},
		} {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			mu.Lock()
			auth = nil
			mu.Unlock()
			cred := model.Credential{RepositoryID: "corp", Host: host, Username: "déployer", Password: pass, Source: "src"}
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/", Client: tc.client}, "g", "a")
			mu.Lock()
			if len(auth) == 0 {
				t.Errorf("%s %s client %q %q: no Authorization sent", tc.tool, tc.version, tc.client, pass)
			}
			for _, a := range auth {
				if got := redact.Values("sent " + a); got != "sent Basic ***" {
					t.Errorf("%s %s client %q %q: %q", tc.tool, tc.version, tc.client, pass, got)
				}
			}
			mu.Unlock()
		}
	}
}
