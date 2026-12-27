package metadata

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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

// endless serves head, then line again and again, up to size bytes.
type endless struct {
	head, line string
	left       int
}

func (e *endless) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && e.left > 0 {
		if e.head == "" {
			e.head = e.line
		}
		c := copy(p[n:min(len(p), n+e.left)], e.head)
		e.head, e.left, n = e.head[c:], e.left-c, n+c
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// An answer without end is cut with an error that says so (#285).
func TestMetadataSizeLimit(t *testing.T) {
	_, err := decode(&endless{head: "<metadata><versioning><versions>", line: "<version>1.0.0-" + strings.Repeat("x", 4000) + "</version>", left: maxMetadata + 1<<20})
	if err == nil || err.Error() != "maven-metadata.xml is larger than 64 MiB" {
		t.Errorf("got %v", err)
	}
}

// A listing over 4 MiB is read whole; one over the limit is an error, not a
// part of its versions (#285).
func TestLargeListing(t *testing.T) {
	fakeRetryClock(t)
	for size, want := range map[int]string{5 << 20: "", maxBufferedBody + 1: "directory listing is larger than 16 MiB"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/maven-metadata.xml") {
				http.NotFound(w, r)
				return
			}
			io.Copy(w, &endless{head: `<a href="1.0/">`, line: strings.Repeat(" ", 1023) + "\n", left: size})
			io.WriteString(w, `<a href="9.9.9/">`)
		}))
		vs, err := NewClient(Options{HomeDir: t.TempDir(), Tool: "mytool"}).Versions(t.Context(), model.Repository{ID: "big", URL: srv.URL + "/m2/"}, "g", "a")
		srv.Close()
		if want == "" && (err != nil || !slices.Equal(vs, []string{"1.0", "9.9.9"})) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%d bytes: got %v, %v; want %q", size, vs, err, want)
		}
	}
}

// The timeout that ends a large answer is named, not taken for bad XML.
func TestMetadataReadTimeout(t *testing.T) {
	fakeRetryClock(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(w, &endless{head: "<metadata><!--", line: "x", left: maxBufferedBody + 1<<20})
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err := NewClient(Options{HomeDir: t.TempDir(), Tool: "mytool"}).Versions(ctx, model.Repository{ID: "slow", URL: srv.URL + "/m2/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "metadata request timed out") {
		t.Errorf("got %v", err)
	}
}
