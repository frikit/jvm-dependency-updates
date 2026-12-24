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
	// java.net.URI ends the userinfo at the first @: HttpClient connects
	// to a.example@host, which does not resolve.
	if to, _, err := httpClientTarget(u, "http://user:pw@a.example@127.0.0.1:2/m.xml"); !errors.Is(err, errLocationNoHost) {
		t.Errorf("two @: %v %v, want no host", to, err)
	}
}

// The key of each target compares as java.net.URI.equals does, an empty
// Location's too (#161).
func TestHTTPClientTargetKey(t *testing.T) {
	u, _ := url.Parse("http://LOCALHOST:1/x/g/a/maven-metadata.xml")
	key := func(loc string) string {
		t.Helper()
		_, k, err := httpClientTarget(u, loc)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	same := [][2]string{
		{"", "/x/g/a/maven-metadata.xml"},
		{"", "http://localhost:1/x/g/a/maven-metadata.xml"},
		{"/x/g/a/maven-metadata.xml", "/x/g/a/./maven-metadata.xml"},
	}
	for _, p := range same {
		if a, b := key(p[0]), key(p[1]); a != b {
			t.Errorf("%q: %q, %q: %q; want the same", p[0], a, p[1], b)
		}
	}
	differ := [][2]string{
		{"/x/g/a/maven-metadata.xml", "/x/g/a/maven-metadata.xml#f"},
		{"/x/g/a/maven-metadata.xml", "http://u:p@localhost:1/x/g/a/maven-metadata.xml"},
	}
	for _, p := range differ {
		if a, b := key(p[0]), key(p[1]); a == b {
			t.Errorf("%q and %q: both %q", p[0], p[1], a)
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
		to, err := urlConnectionTarget(u, tc.loc, false)
		if err != nil || to.String() != tc.want {
			t.Errorf("%q: %v %v, want %q", tc.loc, to, err, tc.want)
		}
	}
	// java.net.URL finds no host in an authority with two @.
	for _, loc := range []string{"http://user:pw@a.example@127.0.0.1:2/m.xml", "//u@a@127.0.0.1:2/m.xml"} {
		if to, err := urlConnectionTarget(u, loc, false); !errors.Is(err, errLocationNoHost) {
			t.Errorf("%q: %v %v, want no host", loc, to, err)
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
// and java.net.URI do, dot segments kept; the JDK's HttpClient (JeKa)
// the first, resolved as java.net.URI does (#176); tools not measured as
// net/http.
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
		"ua": {"http://user:pw@a.example@{b}/auth/{rest}"},
	})
	const circular = "metadata request failed: circular redirect: the Location of a redirect names a URL an earlier redirect went to"
	const unparsable = "metadata request failed: failed to parse the Location header of a redirect"
	const noHost = "metadata request failed: the Location header of a redirect names no host (more than one @ in its authority)"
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
			"ua": {err: noHost},
		}},
		{tool: "gradle", version: "9.9.4", want: map[string]want{
			"ml": {seen: []string{"a /first/g/a/maven-metadata.xml"}},
			"ua": {err: noHost},
			"em": {err: circular},
			"sp": {err: unparsable},
		}},
		{tool: "ant", client: model.ClientIvy, want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/?t=x"}},
			"dt": {seen: []string{"a /x/../real/g/a/maven-metadata.xml?d"}},
			"ml": {seen: []string{"a /last/g/a/maven-metadata.xml"}},
			"em": {err: "metadata request failed: too many redirects"},
			// The path as written, each byte as the UTF-8 of its ISO-8859-1
			// character (#176); a space: TestIvyJDKRequestsAsWritten.
			"rp": {seen: []string{"a /\xc3\x83\xc2\xa9/g/a/maven-metadata.xml"}},
			"rl": {seen: []string{"a /\xc3\xa9/g/a/maven-metadata.xml"}},
			"ua": {err: noHost},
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
		// The JDK's HttpClient (observed with the JDK 21) (#176): the first
		// field, resolved as java.net.URI does.
		{tool: "jeka", want: map[string]want{
			"rq": {seen: []string{"a /rq/g/a/?t=x"}},
			"dt": {seen: []string{"a /x/../real/g/a/maven-metadata.xml?d"}},
			"ml": {seen: []string{"a /first/g/a/maven-metadata.xml"}},
			"em": {seen: []string{"a /em/g/a/"}},
			"sp": {err: unparsable},
			"rp": {seen: []string{"a /%C3%83%C2%A9/g/a/maven-metadata.xml"}},
			"rl": {seen: []string{"a /%C3%A9/g/a/maven-metadata.xml"}},
			"ua": {err: noHost},
		}},
		// Not measured: net/http's reading.
		{tool: "amper", want: map[string]want{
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

// locationHosts is three hosts, a, b and c, that log every request as
// host request-target authorization. A lookup of group p, bare, sh, u2 or
// toc in a repository /<repo>/ on any of them is redirected to /auth/ on b
// (on the same host for sh), the Location with userinfo tok:pw (tok2 and a
// password with bytes beyond US-ASCII for u2; none for bare). /auth/ asks
// for Basic authentication of a request without it; with it, b answers
// as answer says ("" for the metadata, a 404 for artifact missing), and
// redirects group toc on to c, which asks for it again.
type locationHosts struct {
	a, b, c *httptest.Server
	mu      sync.Mutex
	got     []string
	answer  int
}

func newLocationHosts(t *testing.T) *locationHosts {
	t.Helper()
	h := &locationHosts{}
	handler := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			h.mu.Lock()
			h.got = append(h.got, strings.TrimSpace(name+" "+r.RequestURI+" "+auth))
			answer := h.answer
			h.mu.Unlock()
			bHost := strings.TrimPrefix(h.b.URL, "http://")
			segs := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
			if len(segs) == 4 && segs[0] != "auth" {
				rest := "/auth/" + strings.Join(segs[1:], "/")
				loc := map[string]string{
					"p":    "http://tok:pw@" + bHost + rest,
					"toc":  "http://tok:pw@" + bHost + rest,
					"bare": "http://" + bHost + rest,
					"sh":   "http://tok:pw@" + r.Host + rest,
					"u2":   "http://tok2:s\xc3\xa9cr\xc3\xa8tpw%C3%A9@" + bHost + rest,
				}[segs[1]]
				if loc != "" {
					w.Header()["Location"] = []string{loc}
					w.WriteHeader(http.StatusFound)
					return
				}
			}
			if slices.Contains(segs, "auth") {
				switch {
				case auth == "" || name == "c":
					w.Header().Set("WWW-Authenticate", `Basic realm="r161"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				case answer != 0:
					w.WriteHeader(answer)
					return
				case slices.Contains(segs, "missing"):
					w.WriteHeader(http.StatusNotFound)
					return
				case name == "b" && segs[1] == "toc":
					w.Header().Set("Location", h.c.URL+r.URL.Path)
					w.WriteHeader(http.StatusFound)
					return
				}
			}
			fmt.Fprint(w, fixture)
		}
	}
	h.a = httptest.NewServer(handler("a"))
	h.b = httptest.NewServer(handler("b"))
	h.c = httptest.NewServer(handler("c"))
	t.Cleanup(h.a.Close)
	t.Cleanup(h.b.Close)
	t.Cleanup(h.c.Close)
	return h
}

// seen returns the requests logged since the last call, those of host
// only unless host is "".
func (h *locationHosts) seen(host string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, r := range h.got {
		if host == "" || strings.HasPrefix(r, host+" ") {
			out = append(out, r)
		}
	}
	h.got = nil
	return out
}

func (h *locationHosts) setAnswer(status int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer = status
}

// Within one build, Maven's native transport sends a Location's userinfo
// at once to a host where one was accepted, for the whole build in 3.9
// and per repository in 3.10, Maven 3.8 never; Gradle answers each later
// 401 of that host to the repository's requests with the last userinfo a
// Location gave it there, a redirect without one or a request to the
// repository itself included, and never sends it at once (observed with
// Maven 3.8.8, 3.9.11 and 3.10.3 and Gradle 9.9.4 against a logging
// server). A repository is its ID and URL: two without an ID are two
// (#161).
func TestLocationUserinfoWithinBuild(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	tok := basicBytes("tok:pw")
	type lookup struct{ id, url, group, artifact string }
	r1 := func(group, artifact string) lookup { return lookup{"r1", h.a.URL + "/r1/", group, artifact} }
	r2 := func(group, artifact string) lookup { return lookup{"r2", h.a.URL + "/r2/", group, artifact} }
	r3 := func(group, artifact string) lookup { return lookup{"", h.a.URL + "/r3/", group, artifact} }
	r4 := func(group, artifact string) lookup { return lookup{"", h.a.URL + "/r4/", group, artifact} }
	rb := func(group, artifact string) lookup { return lookup{"rb", h.b.URL + "/rb/", group, artifact} }
	for _, tc := range []struct {
		name, tool, version string
		lookups             []lookup
		want                []string
	}{
		{"maven3.10.3", "maven", "3.10.3", []lookup{r1("p", "a"), r1("p", "b"), r2("p", "a"), r1("bare", "a"), r3("p", "a"), r4("p", "a")}, []string{
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/p/b/maven-metadata.xml " + tok,
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/bare/a/maven-metadata.xml",
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
		}},
		{"maven3.9.11", "maven", "3.9.11", []lookup{r1("p", "a"), r2("p", "a"), r1("bare", "a")}, []string{
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/bare/a/maven-metadata.xml",
		}},
		{"maven3.8.8", "maven", "3.8.8", []lookup{r1("p", "a"), r1("p", "b")}, []string{
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/p/b/maven-metadata.xml", "b /auth/p/b/maven-metadata.xml " + tok,
		}},
		{"maven-wagon", "maven", "3.10.3-wagon", []lookup{r1("p", "a"), r1("p", "b")}, []string{
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/p/b/maven-metadata.xml", "b /auth/p/b/maven-metadata.xml " + tok,
		}},
		{"gradle", "gradle", "9.9.4", []lookup{r1("p", "a"), r1("p", "b"), r1("bare", "a"), r2("bare", "a"), r3("p", "a"), r4("bare", "a")}, []string{
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/p/b/maven-metadata.xml", "b /auth/p/b/maven-metadata.xml " + tok,
			"b /auth/bare/a/maven-metadata.xml", "b /auth/bare/a/maven-metadata.xml " + tok,
			"b /auth/bare/a/maven-metadata.xml",
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /auth/bare/a/maven-metadata.xml",
		}},
		{"gradle-direct", "gradle", "9.9.4", []lookup{rb("p", "a"), rb("auth", "x")}, []string{
			"b /rb/p/a/maven-metadata.xml",
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
			"b /rb/auth/x/maven-metadata.xml", "b /rb/auth/x/maven-metadata.xml " + tok,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			h.seen("")
			version, wagon := strings.CutSuffix(tc.version, "-wagon")
			project := t.TempDir()
			if wagon {
				writeFile(t, project+"/.mvn/maven.config", "-Dmaven.resolver.transport=wagon\n")
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: project, Tool: tc.tool, ToolVersion: version})
			for _, l := range tc.lookups {
				if _, err := c.Versions(t.Context(), model.Repository{ID: l.id, URL: l.url}, l.group, l.artifact); err != nil && !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("%v: %v", l, err)
				}
			}
			if got := h.seen("b"); !slices.Equal(got, tc.want) {
				t.Errorf("requests\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// The userinfo a Location sent at once is the lookup's credentials,
// whatever the answer (#161): a 403, a 401 or a 404, a 404 one of
// credentials that were sent. Maven 3.9 keeps the host after a 401
// (observed with 3.9.11) (#221); 3.10 forgets it
// (TestLocationUserinfoAndOtherCredentials).
func TestLocationUserinfoPreemptiveAnswered(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("JVMUP_REPO_R1_USERNAME", "own")
	t.Setenv("JVMUP_REPO_R1_PASSWORD", "ownsecret")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.11"})
	// A saved model without the credential parameters of the URL: a 404
	// to credentials that were sent is not there. Maven 3.9's native
	// transport reads such a URL; Maven 3.10 reads it with Wagon, which
	// keeps nothing for the next lookup (#153).
	repo := model.Repository{ID: "r1", URL: h.a.URL + "/r1/", QueryCredentials: "token"}
	if _, err := c.Versions(t.Context(), repo, "p", "a"); err != nil {
		t.Fatal(err)
	}
	h.setAnswer(http.StatusForbidden)
	_, err := c.Versions(t.Context(), repo, "p", "b")
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "the userinfo of a redirect's Location") {
		t.Errorf("error %v; want the 403 naming the Location's userinfo", err)
	}
	h.setAnswer(http.StatusUnauthorized)
	_, err = c.Versions(t.Context(), repo, "p", "c")
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || !strings.Contains(err.Error(), "the userinfo of a redirect's Location") {
		t.Errorf("error %v; want the 401 naming the Location's userinfo", err)
	}
	h.setAnswer(0)
	if _, err := c.Versions(t.Context(), repo, "p", "d"); err != nil {
		t.Fatal(err)
	}
	if vs, err := c.Versions(t.Context(), repo, "p", "missing"); err != nil || vs != nil {
		t.Errorf("versions %v, error %v; want not there", vs, err)
	}
	tok := basicBytes("tok:pw")
	want := []string{
		"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
		"b /auth/p/b/maven-metadata.xml " + tok,
		"b /auth/p/c/maven-metadata.xml " + tok,
		"b /auth/p/d/maven-metadata.xml " + tok,
		"b /auth/p/missing/maven-metadata.xml " + tok,
		"b /auth/p/missing/ " + tok, // the directory, for an index
	}
	if got := h.seen("b"); !slices.Equal(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
}

// A Location's userinfo with bytes beyond US-ASCII that goes at once is
// masked in all output, decoded and as Basic, as any credentials jvmup
// sends (#161).
func TestLocationUserinfoPreemptiveMasked(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	for _, props := range []string{"", "-Daether.transport.http.credentialEncoding=UTF-8\n"} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		project := t.TempDir()
		if props != "" {
			writeFile(t, project+"/.mvn/maven.config", props)
		}
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: project, Tool: "maven", ToolVersion: "3.10.3"})
		repo := model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}
		if _, err := c.Versions(t.Context(), repo, "p", "a"); err != nil {
			t.Fatal(err)
		}
		h.seen("")
		// Masked as written in the Location, not as sent.
		redact.ForgetSecrets()
		if _, err := c.Versions(t.Context(), repo, "u2", "a"); err != nil {
			t.Fatal(err)
		}
		got := h.seen("b")
		if len(got) != 1 {
			t.Fatalf("%q: requests %q, want one sent at once", props, got)
		}
		basic := strings.TrimPrefix(got[0], "b /auth/u2/a/maven-metadata.xml ")
		// Each byte a character, a percent escape UTF-8 (java.net.URI).
		decoded := "sÃ©crÃ¨tpwé"
		for _, v := range []string{basic, strings.TrimPrefix(basic, "Basic "), decoded} {
			if strings.Contains(redact.Values("x "+v+" x"), v) {
				t.Errorf("%q: %q is not masked", props, v)
			}
		}
	}
}

// The repository's own credentials, which Maven's AuthCache sends at once
// to a host where credentials were accepted, give way to a Location's
// userinfo on a redirect to the same host: HttpClient puts it in their
// place for that host (observed with Maven 3.9.11 and 3.10.3 against a
// logging server) (#176).
func TestLocationUserinfoReplacesOwnFromCache(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("JVMUP_REPO_R1_USERNAME", "own")
	t.Setenv("JVMUP_REPO_R1_PASSWORD", "ownsecret")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.9.11"})
	// r2, without credentials of its own, has the userinfo accepted on a,
	// for the whole build.
	if _, err := c.Versions(t.Context(), model.Repository{ID: "r2", URL: h.a.URL + "/r2/"}, "sh", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Versions(t.Context(), model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}, "sh", "b"); err != nil {
		t.Fatal(err)
	}
	own, tok := basicBytes("own:ownsecret"), basicBytes("tok:pw")
	want := []string{
		"a /r2/sh/a/maven-metadata.xml",
		"a /auth/sh/a/maven-metadata.xml", "a /auth/sh/a/maven-metadata.xml " + tok,
		"a /r1/sh/b/maven-metadata.xml " + own,
		"a /auth/sh/b/maven-metadata.xml " + tok,
	}
	if got := h.seen("a"); !slices.Equal(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
}

// A host that accepted a Location's userinfo and redirects on is
// remembered as accepting it, and a later host's 401, which never got it,
// is not blamed on it (#161).
func TestLocationUserinfoAcceptedThenRedirected(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	repo := model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}
	_, err := c.Versions(t.Context(), repo, "toc", "a")
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), "Location") {
		t.Errorf("error %v; want a 401 not blamed on the Location's userinfo", err)
	}
	c.Versions(t.Context(), repo, "toc", "b")
	tok := basicBytes("tok:pw")
	want := []string{
		"b /auth/toc/a/maven-metadata.xml", "b /auth/toc/a/maven-metadata.xml " + tok,
		"b /auth/toc/b/maven-metadata.xml " + tok,
	}
	if got := h.seen("b"); !slices.Equal(got, want) {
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
		{tool: "maven", version: "4.0.0", reader: locationHTTPClient, kept: cachedForRepository},
		{tool: "maven", version: "4.0.0-alpha-8", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "gradle", version: "9.9.4", reader: locationHTTPClient, kept: keptForRepository},
		{tool: "bazel", resolver: "gradle", reader: locationHTTPClient, kept: keptForRepository},
		{tool: "bazel", resolver: "maven", reader: locationJDK, kept: keptForLookup},
		{tool: "bazel", reader: locationGo, kept: keptForLookup},
		{tool: "leiningen", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "ant", reader: locationHTTPClient, kept: keptForLookup},
		{tool: "ant", client: model.ClientIvy, reader: locationURLConnection, kept: keptForLookup},
		{tool: "gradle", client: model.ClientIvyHTTPClient, reader: locationHTTPClient, kept: keptForLookup},
		{tool: "jeka", reader: locationJDK, kept: keptForLookup},
		{tool: "jeka", client: model.ClientIvy, reader: locationURLConnection, kept: keptForLookup},
		{tool: "amper", reader: locationGo, kept: keptForLookup},
		{tool: "scala-cli", reader: locationGo, kept: keptForLookup},
	} {
		o := wireOptions{maven: tc.props, bazelResolver: tc.resolver}
		if tc.tool == "maven" {
			o.mavenTransport = mavenTransportOf(tc.version, tc.props, nil, nil)
		}
		w := wireFor(tc.tool, tc.version, o).forRepository(model.Repository{ID: "r", Client: tc.client})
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
	h := newLocationHosts(t)
	tok := basicBytes("tok:pw")
	for _, tool := range []struct{ name, version string }{{"maven", "3.9.11"}, {"maven", "3.10.3"}, {"gradle", "9.9.4"}} {
		t.Run(tool.name+tool.version, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			h.seen("")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version})
			var wg sync.WaitGroup
			for i := range 24 {
				wg.Go(func() {
					group := []string{"p", "bare", "plain"}[i%3]
					repo := model.Repository{ID: fmt.Sprint("r", i%2), URL: fmt.Sprintf("%s/r%d/", h.a.URL, i%2)}
					if _, err := c.Versions(t.Context(), repo, group, fmt.Sprint("x", i)); err != nil && !strings.Contains(err.Error(), "HTTP 401") {
						t.Errorf("%v: %v", repo.URL, err)
					}
				})
			}
			wg.Wait()
			got := h.seen("")
			if len(got) < 24 {
				t.Errorf("requests %q, want one at least for each lookup", got)
			}
			for _, r := range got {
				host, rest, _ := strings.Cut(r, " ")
				_, auth, hasAuth := strings.Cut(rest, " ")
				if hasAuth && (host != "b" || auth != tok) {
					t.Errorf("request %q", r)
				}
			}
		})
	}
}
