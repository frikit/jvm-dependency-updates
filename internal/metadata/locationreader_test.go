package metadata

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// javaResolveGolden is what the JDK 21 (and 25, the same) gave for each
// base and reference: new URI(base).resolve(ref) and, for a reference
// without a scheme, new URL(new URL(base), ref) (#161).
var javaResolveGolden = []struct{ base, ref, uri, url string }{
	{"http://h:1/g/a/maven-metadata.xml", "?t=x", "http://h:1/g/a/?t=x", "http://h:1/g/a/?t=x"},
	{"http://h:1/g/a/maven-metadata.xml", "", "http://h:1/g/a/", "http://h:1/g/a/maven-metadata.xml"},
	{"http://h:1/g/a/maven-metadata.xml", "x", "http://h:1/g/a/x", "http://h:1/g/a/x"},
	{"http://h:1/g/a/maven-metadata.xml", "./x", "http://h:1/g/a/x", "http://h:1/g/a/x"},
	{"http://h:1/g/a/maven-metadata.xml", "../x", "http://h:1/g/x", "http://h:1/g/x"},
	{"http://h:1/g/a/maven-metadata.xml", "../../x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1/g/a/maven-metadata.xml", "../../../../x", "http://h:1/../../x", "http://h:1/../../x"},
	{"http://h:1/g/a/maven-metadata.xml", "/a/../b", "http://h:1/a/../b", "http://h:1/a/../b"},
	{"http://h:1/g/a/maven-metadata.xml", "/../b", "http://h:1/../b", "http://h:1/../b"},
	{"http://h:1/g/a/maven-metadata.xml", "/./b", "http://h:1/./b", "http://h:1/./b"},
	{"http://h:1/g/a/maven-metadata.xml", "http://h2/a/./b/../c", "http://h2/a/./b/../c", "http://h2/a/./b/../c"},
	{"http://h:1/g/a/maven-metadata.xml", "http://h2", "http://h2", "http://h2"},
	{"http://h:1/g/a/maven-metadata.xml", "http://h2?x", "http://h2?x", "http://h2?x"},
	{"http://h:1/g/a/maven-metadata.xml", "//h2/a/../b", "http://h2/a/../b", "http://h2/a/../b"},
	{"http://h:1/g/a/maven-metadata.xml", "a/./b/../c", "http://h:1/g/a/a/c", "http://h:1/g/a/a/c"},
	{"http://h:1/g/a/maven-metadata.xml", ".", "http://h:1/g/a/", "http://h:1/g/a/"},
	{"http://h:1/g/a/maven-metadata.xml", "..", "http://h:1/g/", "http://h:1/g/"},
	{"http://h:1/g/a/maven-metadata.xml", "./", "http://h:1/g/a/", "http://h:1/g/a/"},
	{"http://h:1/g/a/maven-metadata.xml", "../", "http://h:1/g/", "http://h:1/g/"},
	{"http://h:1/g/a/maven-metadata.xml", "#f", "http://h:1/g/a/maven-metadata.xml#f", "http://h:1/g/a/maven-metadata.xml#f"},
	{"http://h:1/g/a/maven-metadata.xml", "?t=x#f", "http://h:1/g/a/?t=x#f", "http://h:1/g/a/?t=x#f"},
	{"http://h:1/g/a/maven-metadata.xml", ";p", "http://h:1/g/a/;p", "http://h:1/g/a/;p"},
	{"http://h:1/g/a/maven-metadata.xml", "x?y#z", "http://h:1/g/a/x?y#z", "http://h:1/g/a/x?y#z"},
	{"http://h:1/g/a/maven-metadata.xml", "/a//b/../c", "http://h:1/a//b/../c", "http://h:1/a//b/../c"},
	{"http://h:1/g/a/maven-metadata.xml", "a:b", "a:b", "ERR MalformedURLException"},
	{"http://h:1/g/a/maven-metadata.xml", "http:x", "http:x", "http://h:1/g/a/x"},
	{"http://h:1/g/a/maven-metadata.xml", "http:/x", "http:/x", "http://h:1/x"},
	{"http://h:1/g/a/maven-metadata.xml", "HTTP://h2/x", "HTTP://h2/x", "http://h2/x"},
	{"http://h:1/g/a/maven-metadata.xml", "g;x?y", "http://h:1/g/a/g;x?y", "http://h:1/g/a/g;x?y"},
	{"http://h:1/g/a/maven-metadata.xml", "..x/y", "http://h:1/g/a/..x/y", "http://h:1/g/a/..x/y"},
	{"http://h:1/g/a/maven-metadata.xml", "x/..", "http://h:1/g/a/", "http://h:1/g/a/"},
	{"http://h:1/g/a/maven-metadata.xml", "x/.", "http://h:1/g/a/x/", "http://h:1/g/a/x/"},
	{"http://h:1/g/a/maven-metadata.xml", "/a/b/..", "http://h:1/a/b/..", "http://h:1/a/b/.."},
	{"http://h:1/g/a/maven-metadata.xml", "%2e%2e/x", "http://h:1/g/a/%2e%2e/x", "http://h:1/g/a/%2e%2e/x"},
	{"http://h:1/g/a/maven-metadata.xml", "/./../x", "http://h:1/./../x", "http://h:1/./../x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "?t=x", "http://h:1/g/a/?t=x", "http://h:1/g/a/?t=x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "", "http://h:1/g/a/", "http://h:1/g/a/maven-metadata.xml?q=1"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "x", "http://h:1/g/a/x", "http://h:1/g/a/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "./x", "http://h:1/g/a/x", "http://h:1/g/a/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "../x", "http://h:1/g/x", "http://h:1/g/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "../../x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "../../../../x", "http://h:1/../../x", "http://h:1/../../x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "/a/../b", "http://h:1/a/../b", "http://h:1/a/../b"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "/../b", "http://h:1/../b", "http://h:1/../b"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "/./b", "http://h:1/./b", "http://h:1/./b"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "http://h2/a/./b/../c", "http://h2/a/./b/../c", "http://h2/a/./b/../c"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "http://h2", "http://h2", "http://h2"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "http://h2?x", "http://h2?x", "http://h2?x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "//h2/a/../b", "http://h2/a/../b", "http://h2/a/../b"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "a/./b/../c", "http://h:1/g/a/a/c", "http://h:1/g/a/a/c"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", ".", "http://h:1/g/a/", "http://h:1/g/a/"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "..", "http://h:1/g/", "http://h:1/g/"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "./", "http://h:1/g/a/", "http://h:1/g/a/"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "../", "http://h:1/g/", "http://h:1/g/"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "#f", "http://h:1/g/a/maven-metadata.xml?q=1#f", "http://h:1/g/a/maven-metadata.xml?q=1#f"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "?t=x#f", "http://h:1/g/a/?t=x#f", "http://h:1/g/a/?t=x#f"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", ";p", "http://h:1/g/a/;p", "http://h:1/g/a/;p"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "x?y#z", "http://h:1/g/a/x?y#z", "http://h:1/g/a/x?y#z"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "/a//b/../c", "http://h:1/a//b/../c", "http://h:1/a//b/../c"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "a:b", "a:b", "ERR MalformedURLException"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "http:x", "http:x", "http://h:1/g/a/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "http:/x", "http:/x", "http://h:1/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "HTTP://h2/x", "HTTP://h2/x", "http://h2/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "g;x?y", "http://h:1/g/a/g;x?y", "http://h:1/g/a/g;x?y"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "..x/y", "http://h:1/g/a/..x/y", "http://h:1/g/a/..x/y"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "x/..", "http://h:1/g/a/", "http://h:1/g/a/"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "x/.", "http://h:1/g/a/x/", "http://h:1/g/a/x/"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "/a/b/..", "http://h:1/a/b/..", "http://h:1/a/b/.."},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "%2e%2e/x", "http://h:1/g/a/%2e%2e/x", "http://h:1/g/a/%2e%2e/x"},
	{"http://h:1/g/a/maven-metadata.xml?q=1", "/./../x", "http://h:1/./../x", "http://h:1/./../x"},
	{"http://h:1", "?t=x", "http://h:1?t=x", "http://h:1/?t=x"},
	{"http://h:1", "", "http://h:1", "http://h:1"},
	{"http://h:1", "x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1", "./x", "http://h:1/x", "http://h:1/./x"},
	{"http://h:1", "../x", "http://h:1/../x", "http://h:1/../x"},
	{"http://h:1", "../../x", "http://h:1/../../x", "http://h:1/../../x"},
	{"http://h:1", "../../../../x", "http://h:1/../../../../x", "http://h:1/../../../../x"},
	{"http://h:1", "/a/../b", "http://h:1/a/../b", "http://h:1/a/../b"},
	{"http://h:1", "/../b", "http://h:1/../b", "http://h:1/../b"},
	{"http://h:1", "/./b", "http://h:1/./b", "http://h:1/./b"},
	{"http://h:1", "http://h2/a/./b/../c", "http://h2/a/./b/../c", "http://h2/a/./b/../c"},
	{"http://h:1", "http://h2", "http://h2", "http://h2"},
	{"http://h:1", "http://h2?x", "http://h2?x", "http://h2?x"},
	{"http://h:1", "//h2/a/../b", "http://h2/a/../b", "http://h2/a/../b"},
	{"http://h:1", "a/./b/../c", "http://h:1/a/c", "http://h:1/a/./b/../c"},
	{"http://h:1", ".", "http://h:1/", "http://h:1/."},
	{"http://h:1", "..", "http://h:1/..", "http://h:1/.."},
	{"http://h:1", "./", "http://h:1/", "http://h:1/./"},
	{"http://h:1", "../", "http://h:1/../", "http://h:1/../"},
	{"http://h:1", "#f", "http://h:1#f", "http://h:1#f"},
	{"http://h:1", "?t=x#f", "http://h:1?t=x#f", "http://h:1/?t=x#f"},
	{"http://h:1", ";p", "http://h:1/;p", "http://h:1/;p"},
	{"http://h:1", "x?y#z", "http://h:1/x?y#z", "http://h:1/x?y#z"},
	{"http://h:1", "/a//b/../c", "http://h:1/a//b/../c", "http://h:1/a//b/../c"},
	{"http://h:1", "a:b", "a:b", "ERR MalformedURLException"},
	{"http://h:1", "http:x", "http:x", "http:x"},
	{"http://h:1", "http:/x", "http:/x", "http:/x"},
	{"http://h:1", "HTTP://h2/x", "HTTP://h2/x", "http://h2/x"},
	{"http://h:1", "g;x?y", "http://h:1/g;x?y", "http://h:1/g;x?y"},
	{"http://h:1", "..x/y", "http://h:1/..x/y", "http://h:1/..x/y"},
	{"http://h:1", "x/..", "http://h:1/", "http://h:1/x/.."},
	{"http://h:1", "x/.", "http://h:1/x/", "http://h:1/x/."},
	{"http://h:1", "/a/b/..", "http://h:1/a/b/..", "http://h:1/a/b/.."},
	{"http://h:1", "%2e%2e/x", "http://h:1/%2e%2e/x", "http://h:1/%2e%2e/x"},
	{"http://h:1", "/./../x", "http://h:1/./../x", "http://h:1/./../x"},
	{"http://h:1/", "?t=x", "http://h:1/?t=x", "http://h:1/?t=x"},
	{"http://h:1/", "", "http://h:1/", "http://h:1/"},
	{"http://h:1/", "x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1/", "./x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1/", "../x", "http://h:1/../x", "http://h:1/../x"},
	{"http://h:1/", "../../x", "http://h:1/../../x", "http://h:1/../../x"},
	{"http://h:1/", "../../../../x", "http://h:1/../../../../x", "http://h:1/../../x"},
	{"http://h:1/", "/a/../b", "http://h:1/a/../b", "http://h:1/a/../b"},
	{"http://h:1/", "/../b", "http://h:1/../b", "http://h:1/../b"},
	{"http://h:1/", "/./b", "http://h:1/./b", "http://h:1/./b"},
	{"http://h:1/", "http://h2/a/./b/../c", "http://h2/a/./b/../c", "http://h2/a/./b/../c"},
	{"http://h:1/", "http://h2", "http://h2", "http://h2"},
	{"http://h:1/", "http://h2?x", "http://h2?x", "http://h2?x"},
	{"http://h:1/", "//h2/a/../b", "http://h2/a/../b", "http://h2/a/../b"},
	{"http://h:1/", "a/./b/../c", "http://h:1/a/c", "http://h:1/a/c"},
	{"http://h:1/", ".", "http://h:1/", "http://h:1/"},
	{"http://h:1/", "..", "http://h:1/..", "http://h:1/.."},
	{"http://h:1/", "./", "http://h:1/", "http://h:1/"},
	{"http://h:1/", "../", "http://h:1/../", "http://h:1/../"},
	{"http://h:1/", "#f", "http://h:1/#f", "http://h:1/#f"},
	{"http://h:1/", "?t=x#f", "http://h:1/?t=x#f", "http://h:1/?t=x#f"},
	{"http://h:1/", ";p", "http://h:1/;p", "http://h:1/;p"},
	{"http://h:1/", "x?y#z", "http://h:1/x?y#z", "http://h:1/x?y#z"},
	{"http://h:1/", "/a//b/../c", "http://h:1/a//b/../c", "http://h:1/a//b/../c"},
	{"http://h:1/", "a:b", "a:b", "ERR MalformedURLException"},
	{"http://h:1/", "http:x", "http:x", "http://h:1/x"},
	{"http://h:1/", "http:/x", "http:/x", "http://h:1/x"},
	{"http://h:1/", "HTTP://h2/x", "HTTP://h2/x", "http://h2/x"},
	{"http://h:1/", "g;x?y", "http://h:1/g;x?y", "http://h:1/g;x?y"},
	{"http://h:1/", "..x/y", "http://h:1/..x/y", "http://h:1/..x/y"},
	{"http://h:1/", "x/..", "http://h:1/", "http://h:1/"},
	{"http://h:1/", "x/.", "http://h:1/x/", "http://h:1/x/"},
	{"http://h:1/", "/a/b/..", "http://h:1/a/b/..", "http://h:1/a/b/.."},
	{"http://h:1/", "%2e%2e/x", "http://h:1/%2e%2e/x", "http://h:1/%2e%2e/x"},
	{"http://h:1/", "/./../x", "http://h:1/./../x", "http://h:1/./../x"},
	{"http://h:1/a", "?t=x", "http://h:1/?t=x", "http://h:1/?t=x"},
	{"http://h:1/a", "", "http://h:1/", "http://h:1/a"},
	{"http://h:1/a", "x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1/a", "./x", "http://h:1/x", "http://h:1/x"},
	{"http://h:1/a", "../x", "http://h:1/../x", "http://h:1/../x"},
	{"http://h:1/a", "../../x", "http://h:1/../../x", "http://h:1/../../x"},
	{"http://h:1/a", "../../../../x", "http://h:1/../../../../x", "http://h:1/../../x"},
	{"http://h:1/a", "/a/../b", "http://h:1/a/../b", "http://h:1/a/../b"},
	{"http://h:1/a", "/../b", "http://h:1/../b", "http://h:1/../b"},
	{"http://h:1/a", "/./b", "http://h:1/./b", "http://h:1/./b"},
	{"http://h:1/a", "http://h2/a/./b/../c", "http://h2/a/./b/../c", "http://h2/a/./b/../c"},
	{"http://h:1/a", "http://h2", "http://h2", "http://h2"},
	{"http://h:1/a", "http://h2?x", "http://h2?x", "http://h2?x"},
	{"http://h:1/a", "//h2/a/../b", "http://h2/a/../b", "http://h2/a/../b"},
	{"http://h:1/a", "a/./b/../c", "http://h:1/a/c", "http://h:1/a/c"},
	{"http://h:1/a", ".", "http://h:1/", "http://h:1/"},
	{"http://h:1/a", "..", "http://h:1/..", "http://h:1/.."},
	{"http://h:1/a", "./", "http://h:1/", "http://h:1/"},
	{"http://h:1/a", "../", "http://h:1/../", "http://h:1/../"},
	{"http://h:1/a", "#f", "http://h:1/a#f", "http://h:1/a#f"},
	{"http://h:1/a", "?t=x#f", "http://h:1/?t=x#f", "http://h:1/?t=x#f"},
	{"http://h:1/a", ";p", "http://h:1/;p", "http://h:1/;p"},
	{"http://h:1/a", "x?y#z", "http://h:1/x?y#z", "http://h:1/x?y#z"},
	{"http://h:1/a", "/a//b/../c", "http://h:1/a//b/../c", "http://h:1/a//b/../c"},
	{"http://h:1/a", "a:b", "a:b", "ERR MalformedURLException"},
	{"http://h:1/a", "http:x", "http:x", "http://h:1/x"},
	{"http://h:1/a", "http:/x", "http:/x", "http://h:1/x"},
	{"http://h:1/a", "HTTP://h2/x", "HTTP://h2/x", "http://h2/x"},
	{"http://h:1/a", "g;x?y", "http://h:1/g;x?y", "http://h:1/g;x?y"},
	{"http://h:1/a", "..x/y", "http://h:1/..x/y", "http://h:1/..x/y"},
	{"http://h:1/a", "x/..", "http://h:1/", "http://h:1/"},
	{"http://h:1/a", "x/.", "http://h:1/x/", "http://h:1/x/"},
	{"http://h:1/a", "/a/b/..", "http://h:1/a/b/..", "http://h:1/a/b/.."},
	{"http://h:1/a", "%2e%2e/x", "http://h:1/%2e%2e/x", "http://h:1/%2e%2e/x"},
	{"http://h:1/a", "/./../x", "http://h:1/./../x", "http://h:1/./../x"},
}

func TestJavaResolveGolden(t *testing.T) {
	for _, g := range javaResolveGolden {
		if got := javaURIResolve(g.base, g.ref); got != g.uri {
			t.Errorf("URI %q resolve %q: %q, want %q", g.base, g.ref, got, g.uri)
		}
		if _, scheme := uriScheme(g.ref); scheme || strings.HasPrefix(g.url, "ERR") {
			continue
		}
		base, err := url.Parse(g.base)
		if err != nil {
			t.Fatal(err)
		}
		// The fragment is not part of a request.
		want, _, _ := strings.Cut(g.url, "#")
		if got := javaURLResolve(base, g.ref); got != want {
			t.Errorf("URL %q with %q: %q, want %q", g.base, g.ref, got, want)
		}
	}
}

// java.net.URI's normalize, for paths the golden table does not reach.
func TestJavaNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"":                "",
		"/":               "/",
		"//":              "/",
		"/a//b/../c":      "/a/c",
		"a/../b:c/d":      "./b:c/d",
		"./a":             "a",
		"../a/./b/..":     "../a/",
		"/a/b/c/../../..": "/",
		"a/..":            "",
	} {
		if got := javaNormalize(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Apache HttpClient 4.5.14 resolves a Location as RFC 3986 says, removes
// dot segments (a .. at the root dropped), and reads bytes beyond US-ASCII
// of the path as UTF-8 (observed with Maven 3.8.8 and 3.10.3, Gradle 9.9.4
// and Ivy 2.6.0 over HttpClient against a logging server) (#161).
func TestHTTPClientTarget(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1/repo/com/example/x/maven-metadata.xml?q=1")
	for _, tc := range []struct{ loc, want string }{
		{"?t=x", "http://127.0.0.1:1/repo/com/example/x/maven-metadata.xml?t=x"},
		{"", "http://127.0.0.1:1/repo/com/example/x/maven-metadata.xml?q=1"},
		{"/repo/x/../com/example/x/maven-metadata.xml", "http://127.0.0.1:1/repo/com/example/x/maven-metadata.xml"},
		{"../../../../../../dr/maven-metadata.xml", "http://127.0.0.1:1/dr/maven-metadata.xml"},
		{"http://127.0.0.1:1/repo/y/./../com/m.xml", "http://127.0.0.1:1/repo/com/m.xml"},
		{"http://127.0.0.1:1/../repo/m.xml?d=1", "http://127.0.0.1:1/repo/m.xml?d=1"},
		{"/../repo/./m.xml?d=1", "http://127.0.0.1:1/repo/m.xml?d=1"},
		{"/repo/\xc3\xa9/m.xml", "http://127.0.0.1:1/repo/%C3%A9/m.xml"},
		{"/repo/\xe9/m.xml", "http://127.0.0.1:1/repo/%EF%BF%BD/m.xml"},
		{"/repo/%e9/m.xml", "http://127.0.0.1:1/repo/%EF%BF%BD/m.xml"},
		{"/repo/%2e%2e/m.xml", "http://127.0.0.1:1/m.xml"},
		{"HTTP://Repo.Example/a", "http://repo.example/a"},
		{"http://repo.example", "http://repo.example/"},
		{"http://u:p\xc3\xa9@127.0.0.1:2/m.xml#f", "http://u:p%C3%83%C2%A9@127.0.0.1:2/m.xml"},
		{"/m.xml?\xc3\xa9", "http://127.0.0.1:1/m.xml?%C3%83%C2%A9"},
	} {
		to, _, err := httpClientTarget(u, tc.loc)
		if err != nil || to.String() != tc.want {
			t.Errorf("%q: %v %v, want %q", tc.loc, to, err, tc.want)
		}
	}
	for _, loc := range []string{"http:/x", "http:x"} {
		if to, _, err := httpClientTarget(u, loc); !errors.Is(err, errLocationUnparsable) {
			t.Errorf("%q: %v %v, want an error", loc, to, err)
		}
	}
}

// The JDK's HttpURLConnection takes a Location with a scheme as written and
// resolves any other as java.net.URL does: dot segments of a path that
// starts with / stay, ?t=x goes to the directory, an empty Location is the
// URL itself (observed with Ivy 2.6.0 over the JDK 21) (#161).
func TestURLConnectionTarget(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1/repo/com/example/x/maven-metadata.xml?q=1")
	for _, tc := range []struct{ loc, want string }{
		{"?t=x", "http://127.0.0.1:1/repo/com/example/x/?t=x"},
		{"", "http://127.0.0.1:1/repo/com/example/x/maven-metadata.xml?q=1"},
		{"/repo/x/../com/m.xml", "http://127.0.0.1:1/repo/x/../com/m.xml"},
		{"../../../../../../dr/m.xml", "http://127.0.0.1:1/../../dr/m.xml"},
		{"http://127.0.0.1:1/repo/y/./../m.xml#f", "http://127.0.0.1:1/repo/y/./../m.xml"},
		{"/repo//m.xml", "http://127.0.0.1:1/repo//m.xml"},
		{"/repo/\xc3\xa9/m.xml", "http://127.0.0.1:1/repo/%C3%83%C2%A9/m.xml"},
		{"/repo/\xe9/m.xml", "http://127.0.0.1:1/repo/%C3%A9/m.xml"},
		{"/repo/sp ace/m.xml", "http://127.0.0.1:1/repo/sp%20ace/m.xml"},
	} {
		to, err := urlConnectionTarget(u, tc.loc)
		if err != nil || to.String() != tc.want {
			t.Errorf("%q: %v %v, want %q", tc.loc, to, err, tc.want)
		}
	}
}

// locationCaseServer redirects each /<case>/.../maven-metadata.xml below it
// with the Location fields of that case, relative ones followed by the rest of the path;
// /auth/ asks for Basic authentication of a request without it. seen lists
// each other request as host-name request-target authorization.
func locationCaseServer(t *testing.T, cases map[string][]string) (a, b *httptest.Server, seen func() []string) {
	t.Helper()
	var mu sync.Mutex
	var got []string
	var aHost, bHost string
	handler := func(w http.ResponseWriter, r *http.Request) {
		name := "a"
		if r.Host == bHost {
			name = "b"
		}
		for c, locs := range cases {
			if rest, ok := strings.CutPrefix(r.RequestURI, "/"+c+"/"); ok && name == "a" && strings.HasSuffix(rest, "/maven-metadata.xml") {
				for _, loc := range locs {
					loc = strings.NewReplacer("{a}", aHost, "{b}", bHost, "{rest}", rest).Replace(loc)
					w.Header()["Location"] = append(w.Header()["Location"], loc)
				}
				w.WriteHeader(http.StatusFound)
				return
			}
		}
		auth := r.Header.Get("Authorization")
		mu.Lock()
		got = append(got, strings.TrimSpace(name+" "+r.RequestURI+" "+auth))
		mu.Unlock()
		if strings.Contains(r.RequestURI, "/auth/") && auth == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r161"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}
	a = httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(a.Close)
	b = httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(b.Close)
	aHost, bHost = strings.TrimPrefix(a.URL, "http://"), strings.TrimPrefix(b.URL, "http://")
	return a, b, func() []string {
		mu.Lock()
		defer mu.Unlock()
		defer func() { got = nil }()
		return got
	}
}

// Each tool's client reads a redirect's Location as observed against a
// logging server (#161): Apache HttpClient (Maven 3.8.8 and 3.10.3, Gradle
// 9.9.4) the first field, resolved as RFC 3986 says, dot segments
// removed, a Location java.net.URI refuses or one back to where an earlier
// redirect went refused; the JDK's HttpURLConnection (Ivy 2.6.0) and
// coursier (scala-cli 1.20.0) the last field, resolved as java.net.URL
// and java.net.URI do, dot segments kept; tools not measured as net/http.
func TestRedirectLocationAsTheTool(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	a, _, seen := locationCaseServer(t, map[string][]string{
		"rq": {"?t=x"},
		"dt": {"/x/../real/{rest}?d"},
		"ml": {"/first/{rest}", "/last/{rest}"},
		"em": {""},
		"sp": {"/sp ace/{rest}"},
		"rp": {"/\xc3\xa9/{rest}"},
		"rl": {"/\xe9/{rest}"},
	})
	const circular = "metadata request failed: circular redirect: the Location of a redirect names a URL an earlier redirect went to"
	const unparsable = "metadata request failed: failed to parse the Location header of a redirect"
	type want struct {
		seen []string
		err  string
	}
	for _, tc := range []struct {
		tool, version, client string
		want                  map[string]want
	}{
		{tool: "maven", version: "3.10.3", want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/maven-metadata.xml?t=x"}},
			"dt": {seen: []string{"a /real/g/a/maven-metadata.xml?d"}},
			"ml": {seen: []string{"a /first/g/a/maven-metadata.xml"}},
			"em": {err: circular},
			"sp": {err: unparsable},
			"rp": {seen: []string{"a /%C3%A9/g/a/maven-metadata.xml"}},
			"rl": {seen: []string{"a /%EF%BF%BD/g/a/maven-metadata.xml"}},
		}},
		{tool: "gradle", version: "9.9.4", want: map[string]want{
			"ml": {seen: []string{"a /first/g/a/maven-metadata.xml"}},
			"em": {err: circular},
			"sp": {err: unparsable},
		}},
		{tool: "ant", client: model.ClientIvy, want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/?t=x"}},
			"dt": {seen: []string{"a /x/../real/g/a/maven-metadata.xml?d"}},
			"ml": {seen: []string{"a /last/g/a/maven-metadata.xml"}},
			"em": {err: "metadata request failed: too many redirects"},
			"sp": {seen: []string{"a /sp%20ace/g/a/maven-metadata.xml"}},
			"rp": {seen: []string{"a /%C3%83%C2%A9/g/a/maven-metadata.xml"}},
			"rl": {seen: []string{"a /%C3%A9/g/a/maven-metadata.xml"}},
		}},
		{tool: "ant", client: model.ClientIvyHTTPClient, want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/maven-metadata.xml?t=x"}},
			"ml": {seen: []string{"a /first/g/a/maven-metadata.xml"}},
			"sp": {err: unparsable},
		}},
		{tool: "scala-cli", version: "1.20.0", want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/?t=x"}},
			"dt": {seen: []string{"a /x/../real/g/a/maven-metadata.xml?d"}},
			"ml": {seen: []string{"a /last/g/a/maven-metadata.xml"}},
			"em": {seen: []string{"a /em/g/a/"}},
			"sp": {err: unparsable},
			"rp": {seen: []string{"a /%C3%83%C2%A9/g/a/maven-metadata.xml"}},
			"rl": {seen: []string{"a /%C3%A9/g/a/maven-metadata.xml"}},
		}},
		// Not measured: net/http's reading.
		{tool: "jeka", want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/maven-metadata.xml?t=x"}},
			"dt": {seen: []string{"a /real/g/a/maven-metadata.xml?d"}},
			"ml": {seen: []string{"a /first/g/a/maven-metadata.xml"}},
			"em": {err: "metadata request returned HTTP 302"},
			"sp": {seen: []string{"a /sp%20ace/g/a/maven-metadata.xml"}},
		}},
	} {
		for _, c := range slices.Sorted(func(yield func(string) bool) {
			for k := range tc.want {
				if !yield(k) {
					return
				}
			}
		}) {
			w := tc.want[c]
			t.Run(tc.tool+tc.version+tc.client+"/"+c, func(t *testing.T) {
				seen()
				cl := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
				vs, err := cl.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL + "/" + c + "/", Client: tc.client}, "g", "a")
				got := seen()
				switch {
				case w.err != "":
					if err == nil || !strings.HasPrefix(err.Error(), w.err) {
						t.Errorf("versions %v, error %v; want %q", vs, err, w.err)
					}
				case err != nil || len(vs) == 0:
					t.Errorf("versions %v, error %v", vs, err)
				}
				// A refused Location leads to no request.
				if !slices.Equal(got, w.seen) {
					t.Errorf("requests %q, want %q", got, w.seen)
				}
			})
		}
	}
}

// A Location's userinfo with bytes beyond US-ASCII is followed, and sent
// after a Basic 401 with each byte an ISO-8859-1 character, in the tool's
// charset (observed with Maven 3.8.8 and 3.10.3 and Gradle 9.9.4: é
// written as UTF-8 goes as C3 A9, C3 83 C2 A9 and ??; a lone 0xE9 as E9,
// C3 A9 and ?) (#161).
func TestLocationUserinfoRawBytes(t *testing.T) {
	clearProxyEnv(t)
	a, _, seen := locationCaseServer(t, map[string][]string{
		"ru": {"http://u:p\xc3\xa9@{b}/auth/{rest}"},
		"ul": {"http://u:p\xe9@{b}/auth/{rest}"},
	})
	for _, tc := range []struct {
		tool, version, path, sent string
	}{
		{"maven", "3.10.3", "ru", "u:p\xc3\xa9"},
		{"maven", "3.8.8", "ru", "u:p\xc3\x83\xc2\xa9"},
		{"gradle", "9.9.4", "ru", "u:p??"},
		{"maven", "3.10.3", "ul", "u:p\xe9"},
		{"maven", "3.8.8", "ul", "u:p\xc3\xa9"},
		{"gradle", "9.9.4", "ul", "u:p?"},
	} {
		t.Run(tc.tool+tc.version+tc.path, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			seen()
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: a.URL + "/" + tc.path + "/"}, "g", "a")
			if err != nil || len(vs) == 0 {
				t.Fatalf("versions %v, error %v", vs, err)
			}
			want := []string{"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + basicBytes(tc.sent)}
			if got := seen(); !slices.Equal(got, want) {
				t.Errorf("requests %q, want %q", got, want)
			}
		})
	}
}

// Within one build, Maven's native transport sends a Location's userinfo
// at once to a host where one was accepted, for the whole build in 3.9
// and per repository in 3.10, Maven 3.8 never; Gradle answers each later
// 401 of that host to the repository's requests with the last userinfo a
// Location gave it there, a redirect without one or a request to the
// repository itself included, and never sends it at once (observed with
// Maven 3.8.8, 3.9.11 and 3.10.3 and Gradle 9.9.4 against a logging
// server) (#161).
func TestLocationUserinfoWithinBuild(t *testing.T) {
	clearProxyEnv(t)
	a, b, seen := locationCaseServer(t, map[string][]string{
		"p":    {"http://tok:pw@{b}/auth/{rest}"},
		"bare": {"http://{b}/auth/{rest}"},
	})
	tok := basicBytes("tok:pw")
	type lookup struct{ repo, url string }
	r1 := func(path string) lookup { return lookup{"r1", a.URL + path} }
	r2 := func(path string) lookup { return lookup{"r2", a.URL + path} }
	for _, tc := range []struct {
		name, tool, version string
		lookups             []lookup
		want                []string
	}{
		{"maven3.10.3", "maven", "3.10.3", []lookup{r1("/p/"), r1("/p/x/"), r2("/p/"), r1("/bare/")}, []string{
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/x/g/a/maven-metadata.xml " + tok,
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/g/a/maven-metadata.xml",
		}},
		{"maven3.9.11", "maven", "3.9.11", []lookup{r1("/p/"), r2("/p/"), r1("/bare/")}, []string{
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/g/a/maven-metadata.xml",
		}},
		{"maven3.8.8", "maven", "3.8.8", []lookup{r1("/p/"), r1("/p/x/")}, []string{
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/x/g/a/maven-metadata.xml", "b /auth/x/g/a/maven-metadata.xml " + tok,
		}},
		{"maven-wagon", "maven", "3.10.3-wagon", []lookup{r1("/p/"), r1("/p/x/")}, []string{
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/x/g/a/maven-metadata.xml", "b /auth/x/g/a/maven-metadata.xml " + tok,
		}},
		{"gradle", "gradle", "9.9.4", []lookup{r1("/p/"), r1("/p/x/"), r1("/bare/"), r2("/bare/"), {"r1", b.URL + "/auth/y/"}}, []string{
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/x/g/a/maven-metadata.xml", "b /auth/x/g/a/maven-metadata.xml " + tok,
			"b /auth/g/a/maven-metadata.xml", "b /auth/g/a/maven-metadata.xml " + tok,
			"b /auth/g/a/maven-metadata.xml",
			"b /auth/y/g/a/maven-metadata.xml", "b /auth/y/g/a/maven-metadata.xml " + tok,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			seen()
			version, wagon := strings.CutSuffix(tc.version, "-wagon")
			project := t.TempDir()
			if wagon {
				writeFile(t, project+"/.mvn/maven.config", "-Dmaven.resolver.transport=wagon\n")
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: project, Tool: tc.tool, ToolVersion: version})
			for _, l := range tc.lookups {
				if _, err := c.Versions(t.Context(), model.Repository{ID: l.repo, URL: l.url}, "g", "a"); err != nil && !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("%v: %v", l, err)
				}
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("requests\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// A 401 to the userinfo a Location sent at once forgets the host: the
// next lookup waits for the 401 again (HttpClient's authFailed) (#161).
func TestLocationUserinfoPreemptiveRejected(t *testing.T) {
	clearProxyEnv(t)
	var mu sync.Mutex
	var got []string
	reject := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/p/") {
			w.Header().Set("Location", "http://tok:pw@"+r.Host+"/auth"+strings.TrimPrefix(r.URL.Path, "/p"))
			w.WriteHeader(http.StatusFound)
			return
		}
		mu.Lock()
		got = append(got, strings.TrimSpace(r.URL.Path+" "+r.Header.Get("Authorization")))
		rejected := reject
		mu.Unlock()
		if r.Header.Get("Authorization") == "" || rejected {
			w.Header().Set("WWW-Authenticate", `Basic realm="r161"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	repo := model.Repository{ID: "r1", URL: srv.URL + "/p/"}
	if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	reject = true
	mu.Unlock()
	_, err := c.Versions(t.Context(), model.Repository{ID: "r1", URL: srv.URL + "/p/x/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "the userinfo of a redirect's Location") {
		t.Errorf("error %v; want the 401 naming the Location's userinfo", err)
	}
	mu.Lock()
	reject = false
	mu.Unlock()
	if _, err := c.Versions(t.Context(), model.Repository{ID: "r1", URL: srv.URL + "/p/y/"}, "g", "a"); err != nil {
		t.Fatal(err)
	}
	tok := basicBytes("tok:pw")
	want := []string{
		"/auth/g/a/maven-metadata.xml", "/auth/g/a/maven-metadata.xml " + tok,
		"/auth/x/g/a/maven-metadata.xml " + tok,
		"/auth/y/g/a/maven-metadata.xml", "/auth/y/g/a/maven-metadata.xml " + tok,
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
}

// Which client reads each tool's Locations, and how long it keeps what
// their userinfo gave (#161).
func TestWireLocation(t *testing.T) {
	for _, tc := range []struct {
		tool, version, resolver, client string
		props                           map[string]string
		reader                          locationReader
		kept                            locationKeep
	}{
		{tool: "maven", version: "3.8.8", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "maven", version: "3.9.11", reader: locationHTTPClient, kept: cachedForBuild},
		{tool: "maven", version: "3.9.11", props: map[string]string{"maven.resolver.transport": "wagon"}, reader: locationHTTPClient, kept: keptForLookup},
		{tool: "maven", version: "3.10.3", reader: locationHTTPClient, kept: cachedForRepository},
		{tool: "maven", reader: locationHTTPClient, kept: cachedForRepository},
		{tool: "maven", version: "4.0.0", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "gradle", version: "9.9.4", reader: locationHTTPClient, kept: keptForRepository},
		{tool: "bazel", resolver: "gradle", reader: locationHTTPClient, kept: keptForRepository},
		{tool: "bazel", resolver: "maven", reader: locationGo, kept: keptForLookup},
		{tool: "leiningen", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "ant", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "ant", client: model.ClientIvy, reader: locationURLConnection, kept: keptForLookup},
		{tool: "gradle", client: model.ClientIvyHTTPClient, reader: locationHTTPClient, kept: keptForLookup},
		{tool: "jeka", reader: locationGo, kept: keptForLookup},
		{tool: "scala-cli", reader: locationGo, kept: keptForLookup},
	} {
		w := wireFor(tc.tool, tc.version, wireOptions{maven: tc.props, bazelResolver: tc.resolver}).forRepository(model.Repository{ID: "r", Client: tc.client})
		if w.location != tc.reader || w.locationKept != tc.kept {
			t.Errorf("%+v: reader %v, kept %v", tc, w.location, w.locationKept)
		}
	}
}

// Apache HttpClient compares the URIs a request was redirected to whole,
// userinfo and fragment included (RedirectLocations, java.net.URI.equals;
// checked against HttpClient 4.5.14's DefaultRedirectStrategy): a
// redirect to the same path with userinfo or a fragment is not circular
// (#161).
func TestCircularRedirectWholeURI(t *testing.T) {
	clearProxyEnv(t)
	var mu sync.Mutex
	var got []string
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.Path)
		if r.URL.Path != "/y" {
			mu.Unlock()
			w.Header().Set("Location", "/y")
			w.WriteHeader(http.StatusFound)
			return
		}
		hits++
		n := hits
		mu.Unlock()
		switch n {
		case 1:
			w.Header().Set("Location", "http://u:p@"+r.Host+"/y")
		case 2:
			w.Header().Set("Location", "/y#f")
		default:
			w.Header().Set("Location", "/y")
		}
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: srv.URL + "/x/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "circular redirect") {
		t.Errorf("error %v; want a circular redirect", err)
	}
	want := []string{"/x/g/a/maven-metadata.xml", "/y", "/y", "/y"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("requests %q, want %q", got, want)
	}
}

// Lookups run in parallel: the userinfo a tool keeps for the build or a
// repository goes only to the host its Location named, whichever lookup
// meets it first (#161).
func TestLocationUserinfoKeptConcurrently(t *testing.T) {
	clearProxyEnv(t)
	a, _, seen := redirectServer(t, map[string][]string{
		"p":    {"http://tok:pw@{b}/auth/{rest}"},
		"bare": {"http://{b}/auth/{rest}"},
	})
	tok := basicBytes("tok:pw")
	for _, tool := range []struct{ name, version string }{{"maven", "3.9.11"}, {"maven", "3.10.3"}, {"gradle", "9.9.4"}} {
		t.Run(tool.name+tool.version, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			seen()
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version})
			var wg sync.WaitGroup
			for i := range 24 {
				wg.Go(func() {
					path := []string{"/p/", "/bare/", "/plain/"}[i%3]
					repo := model.Repository{ID: fmt.Sprint("r", i%2), URL: fmt.Sprintf("%s%s%d/", a.URL, path, i)}
					if _, err := c.Versions(t.Context(), repo, "g", "a"); err != nil && !strings.Contains(err.Error(), "HTTP 401") {
						t.Errorf("%v: %v", repo.URL, err)
					}
				})
			}
			wg.Wait()
			for _, r := range seen() {
				host, rest, _ := strings.Cut(r, " ")
				_, auth, hasAuth := strings.Cut(rest, " ")
				if hasAuth && (host != "b" || auth != tok) {
					t.Errorf("request %q", r)
				}
			}
		})
	}
}
