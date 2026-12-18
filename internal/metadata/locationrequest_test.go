package metadata

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Apache HttpClient requests a redirect's target without its empty path
// segments, a last one kept as a trailing slash, after it removed the dot
// segments (observed with Maven 3.8.8, 3.9.11 and 3.10.3, Gradle 9.9.4
// and Ivy 2.6.0 over HttpClient 4.5.14 against a logging server) (#176).
func TestHTTPClientTargetEmptySegments(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1/repo/g/a/maven-metadata.xml")
	for _, tc := range []struct{ loc, want string }{
		{"/repo//x/m.xml", "http://127.0.0.1:1/repo/x/m.xml"},
		{"/repo///x//m.xml", "http://127.0.0.1:1/repo/x/m.xml"},
		{"/repo/x//", "http://127.0.0.1:1/repo/x/"},
		{"/repo/x///", "http://127.0.0.1:1/repo/x/"},
		{"x//y", "http://127.0.0.1:1/repo/g/a/x/y"},
		{"http://127.0.0.1:2//x", "http://127.0.0.1:2/x"},
		{"/repo//x/m.xml?a//b", "http://127.0.0.1:1/repo/x/m.xml?a//b"},
		// normalizeSyntax removes dot segments with the empty ones still
		// there: a .. takes the empty segment before it.
		{"/repo/a//../m.xml", "http://127.0.0.1:1/repo/a/m.xml"},
	} {
		to, _, err := httpClientTarget(u, tc.loc)
		if err != nil || to.String() != tc.want {
			t.Errorf("%q: %v %v, want %q", tc.loc, to, err, tc.want)
		}
	}
	for in, want := range map[string]string{"/": "/", "//": "/", "/a": "/a", "/a/": "/a/", "/a//b": "/a/b", "///a": "/a"} {
		if got := withoutEmptySegments(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// The key, as HttpClient compares the targets, keeps them.
	_, k1, _ := httpClientTarget(u, "/y//z")
	_, k2, _ := httpClientTarget(u, "/y/z")
	if k1 == k2 {
		t.Errorf("/y//z and /y/z: both %q", k1)
	}
}

// A redirect to /y//z and then to /y/z requests /y/z twice, and is not
// circular: HttpClient compares the URIs with their empty segments
// (RedirectLocations) (#176).
func TestHTTPClientEmptySegmentsNotCircular(t *testing.T) {
	clearProxyEnv(t)
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.RequestURI)
		n := len(got)
		mu.Unlock()
		switch n {
		case 1:
			w.Header().Set("Location", "/y//z")
		case 2:
			w.Header().Set("Location", "/y/z")
		case 3:
			w.Header().Set("Location", "/y//z")
		default:
			w.Write([]byte(fixture))
			return
		}
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/x/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "circular redirect") {
		t.Errorf("error %v; want the third redirect, back to /y//z, circular", err)
	}
	want := []string{"/x/g/a/maven-metadata.xml", "/y/z", "/y/z"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
}

// Each client requests a Location's empty path segments as observed
// against a logging server: Apache HttpClient drops them, the JDK's
// HttpURLConnection keeps them (#176).
func TestRedirectEmptySegmentsAsTheTool(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	a, _, seen := redirectServer(t, map[string][]string{
		"es": {"/e//s//{rest}"},
		"et": {"/e//t//"},
	})
	for _, tc := range []struct {
		tool, version, client string
		want                  map[string]string
	}{
		{tool: "maven", version: "3.10.3", want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml", "et": "a /e/t/"}},
		{tool: "maven", version: "3.8.8", want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml"}},
		{tool: "gradle", version: "9.9.4", want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml"}},
		{tool: "ant", client: model.ClientIvyHTTPClient, want: map[string]string{"es": "a /e/s/g/a/maven-metadata.xml"}},
		{tool: "ant", client: model.ClientIvy, want: map[string]string{"es": "a /e//s//g/a/maven-metadata.xml", "et": "a /e//t//"}},
	} {
		for c, want := range tc.want {
			t.Run(tc.tool+tc.version+tc.client+"/"+c, func(t *testing.T) {
				seen()
				cl := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
				cl.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL + "/" + c + "/", Client: tc.client}, "g", "a")
				if got := seen(); !slices.Equal(got, []string{want}) {
					t.Errorf("requests %q, want %q", got, want)
				}
			})
		}
	}
}
