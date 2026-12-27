package metadata

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A repository that has no metadata for an artifact and shows no listings
// does not have it; trouble that may pass stays an error, and so does any
// status in the Ivy layout, where the listing is the only source (#271).
func TestRefusedListing(t *testing.T) {
	for _, tc := range []struct {
		status        int
		maven, ivyErr string
	}{
		{404, "", ""},
		{400, "", "HTTP 400"},
		{401, "", "HTTP 401"},
		{403, "", "HTTP 403"},
		{405, "", "HTTP 405"},
		{410, "", "HTTP 410"},
		{429, "HTTP 429", "HTTP 429"},
		{500, "HTTP 500", "HTTP 500"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			fakeRetryClock(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/maven-metadata.xml") {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()
			for layout, want := range map[string]string{"": tc.maven, model.LayoutIvy: tc.ivyErr} {
				c := NewClient(Options{HomeDir: t.TempDir(), Tool: "mytool"})
				vs, err := c.Versions(t.Context(), model.Repository{ID: "priv", URL: srv.URL + "/m2/", Layout: layout}, "g", "a")
				if len(vs) != 0 || (err != nil) != (want != "") || err != nil && !strings.Contains(err.Error(), "listing request returned "+want) {
					t.Errorf("layout %q: got %v, %v; want %q", layout, vs, err, want)
				}
			}
		})
	}
}
