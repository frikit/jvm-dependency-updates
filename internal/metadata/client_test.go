package metadata

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const fixture = `<metadata><version>ignore</version><versioning><release>9</release><versions><version>1.2</version><version>2</version></versions></versioning></metadata>`

func repo(raw string) model.Repository { return model.Repository{ID: "central", URL: raw} }

// fileURL returns a file: URL for an absolute local path on any platform.
func fileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file://" + p
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPStatuses(t *testing.T) {
	for _, code := range []int{200, 401, 403, 404, 500} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// A 404 on the metadata falls back to the directory listing.
				listing := code == 404 && r.URL.Path == "/repo/org/example/lib_2.13/"
				if (r.URL.Path != "/repo/org/example/lib_2.13/maven-metadata.xml" && !listing) || r.UserAgent() != "jvmup" {
					t.Errorf("unexpected request %s %s", r.URL.Path, r.UserAgent())
				}
				w.WriteHeader(code)
				fmt.Fprint(w, fixture)
			}))
			defer s.Close()
			c := NewClient(Options{HomeDir: t.TempDir()})
			vs, err := c.Versions(t.Context(), repo(s.URL+"/repo/"), "org.example", "lib_2.13")
			switch code {
			case 200:
				if err != nil || !reflect.DeepEqual(vs, []string{"1.2", "2"}) {
					t.Fatal(vs, err)
				}
			case 404:
				if err != nil || vs != nil {
					t.Fatal(vs, err)
				}
			default:
				var e *Error
				if !errors.As(err, &e) || e.StatusCode != code {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTimeoutAndNetworkErrors(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir(), Timeout: 100 * time.Millisecond})
	get := func() error { _, err := c.Versions(t.Context(), repo(s.URL), "g", "a"); return err }
	err := get()
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	s.Close()
	if err = get(); !errors.As(err, &e) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestSingleFlightAndCache(t *testing.T) {
	var count atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 1 {
			close(entered)
		}
		<-release
		fmt.Fprint(w, fixture)
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			vs, err := c.Versions(t.Context(), repo(s.URL), "g", "a")
			if err != nil || len(vs) != 2 {
				t.Error(vs, err)
				return
			}
			vs[0] = "changed"
		})
	}
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Versions(ctx, repo(s.URL), "g", "a"); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	close(release)
	wg.Wait()
	vs, err := c.Versions(t.Context(), repo(s.URL+"/"), "g", "a")
	if err != nil || vs[0] != "1.2" || count.Load() != 1 {
		t.Fatal(vs, err, count.Load())
	}
}

func TestConcurrencyLimit(t *testing.T) {
	var active, peak atomic.Int32
	two, barrier := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		if n == 2 && peak.CompareAndSwap(0, 2) {
			close(two)
		}
		if n > 2 {
			t.Errorf("concurrency %d", n)
		}
		select {
		case <-barrier:
		case <-time.After(30 * time.Second):
			t.Error("concurrent requests never reached server")
		}
		fmt.Fprint(w, fixture)
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir(), Concurrency: 2})
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			_, err := c.Versions(t.Context(), repo(s.URL), "g", fmt.Sprint(i))
			if err != nil {
				t.Error(err)
			}
		})
	}
	select {
	case <-two:
	case <-time.After(20 * time.Second):
	}
	close(barrier)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatal("expected two concurrent requests")
	}
}

func TestFileRepository(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	local := repo(fileURL(root))
	dir := filepath.Join(root, "org", "test", "a")
	get := func() ([]string, error) {
		return NewClient(Options{HomeDir: home}).Versions(t.Context(), local, "org.test", "a")
	}
	if vs, err := get(); vs != nil || err != nil {
		t.Fatal(vs, err)
	}
	writeFile(t, filepath.Join(dir, "1.0", "a.pom"), "")
	writeFile(t, filepath.Join(dir, "2.0", "a.jar"), "")
	writeFile(t, filepath.Join(dir, "resolver-status.properties"), "")
	if vs, err := get(); err != nil || !reflect.DeepEqual(vs, []string{"1.0", "2.0"}) {
		t.Fatal(vs, err)
	}
	writeFile(t, filepath.Join(dir, "maven-metadata.xml"), fixture)
	if vs, err := get(); err != nil || len(vs) != 2 || vs[0] != "1.2" {
		t.Fatal(vs, err)
	}
	writeFile(t, filepath.Join(dir, "maven-metadata-local.xml"), strings.ReplaceAll(fixture, "1.2", "3"))
	if vs, err := get(); err != nil || len(vs) != 2 || vs[0] != "3" {
		t.Fatal(vs, err)
	}
	writeFile(t, filepath.Join(dir, "maven-metadata-local.xml"), "<bad")
	if _, err := get(); err == nil {
		t.Fatal("accepted malformed metadata")
	}
}

func TestCredentialsAndMirrors(t *testing.T) {
	for _, source := range []string{"server", "env", "sbt-dot", "sbt-other"} {
		t.Run(source, func(t *testing.T) {
			home := t.TempDir()
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("original repository used despite mirror")
				w.WriteHeader(500)
			}))
			defer origin.Close()
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u, p, ok := r.BasicAuth()
				if !ok || u != source || p != "secret" {
					w.Header().Set("WWW-Authenticate", "Basic")
					w.WriteHeader(401)
					return
				}
				fmt.Fprint(w, fixture)
			}))
			defer s.Close()
			settings := `<settings><mirrors><mirror><id>my-mirror</id><mirrorOf>*,!excluded</mirrorOf><url>` + s.URL + `</url></mirror></mirrors>`
			if source == "server" || source == "env" {
				settings += `<servers><server><id>my-mirror</id><username>server</username><password>secret</password></server></servers>`
			}
			writeFile(t, filepath.Join(home, ".m2", "settings.xml"), settings+"</settings>")
			switch source {
			case "env":
				t.Setenv("JVMUP_REPO_MY_MIRROR_USERNAME", "env")
				t.Setenv("JVMUP_REPO_MY_MIRROR_PASSWORD", "secret")
			case "sbt-dot", "sbt-other":
				name := ".credentials"
				if source == "sbt-other" {
					name = "corp-credentials.properties"
				}
				writeFile(t, filepath.Join(home, ".sbt", name), "realm=private\nhost=127.0.0.1\nuser="+source+"\npassword=secret\n")
			}
			vs, err := NewClient(Options{HomeDir: home}).Versions(t.Context(), repo(origin.URL), "g", "a")
			if err != nil || len(vs) != 2 {
				t.Fatal(vs, err)
			}
		})
	}
}

func TestMirrorSelection(t *testing.T) {
	for _, tc := range []struct {
		pattern, id, raw string
		want             bool
	}{
		{"external:*", "central", "https://repo.example", true}, {"external:*", "central", "file:///tmp/repo", false}, {"external:*", "central", "http://127.0.0.1:8080", false}, {"external:*", "central", "http://[::1]", true}, {"external:http:*", "r", "http://repo.example", true}, {"external:http:*", "r", "https://repo.example", false}, {"external:http:*", "r", "http://localhost", false}, {"external:http:*,!r", "r", "http://repo.example", false}, {"r,!r", "r", "http://repo.example", true}, {"*,!custom", "custom", "https://repo.example", false}, {"custom,central", "central", "https://repo.example", true}, {"central", "private", "https://repo.example", false},
	} {
		if got := mirrorMatches(mirror{MirrorOf: tc.pattern}, model.Repository{ID: tc.id, URL: tc.raw}); got != tc.want {
			t.Error(tc, got)
		}
	}
	for layouts, want := range map[string]bool{"": true, "*": true, "default": true, "p2": false, "p2,default": true, "p2, default": false, "*,!default": false} {
		if got := mirrorMatches(mirror{MirrorOf: "*", MirrorOfLayouts: layouts}, model.Repository{ID: "r", URL: "https://repo.example"}); got != want {
			t.Errorf("layouts %q: %v", layouts, got)
		}
	}
}

func TestMalformedAndEmptyMetadata(t *testing.T) {
	for _, tc := range []struct {
		xml   string
		valid bool
	}{{"<bad", false}, {"<html/>", false}, {"<metadata/>", true}} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.xml) }))
		vs, err := NewClient(Options{HomeDir: t.TempDir()}).Versions(t.Context(), repo(s.URL), "g", "a")
		s.Close()
		if tc.valid {
			if err != nil || vs == nil || len(vs) != 0 {
				t.Fatal(vs, err)
			}
		} else if err == nil {
			t.Fatal(tc)
		}
	}
}

func TestErrorOmitsCredentials(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://reader:private-pass@bad%host/path")
		w.WriteHeader(http.StatusFound)
	}))
	defer s.Close()
	_, err := NewClient(Options{HomeDir: t.TempDir()}).Versions(t.Context(), repo(s.URL), "g", "a")
	if err == nil || strings.Contains(err.Error(), "private-pass") {
		t.Error("redirect diagnostic contains credentials")
	}
}

func TestFailureRetryAndNegativeCache(t *testing.T) {
	var hits atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	for i := range 3 {
		vs, err := c.Versions(t.Context(), repo(s.URL), "g", "lib")
		if vs != nil || (err != nil) != (i == 0) {
			t.Fatalf("call %d: %v %v", i, vs, err)
		}
	}
	// 500, then 404 on the metadata and 404 on the listing fallback, then cached.
	if hits.Load() != 3 {
		t.Errorf("expected one retry and one cached 404, got %d requests", hits.Load())
	}
}

func TestDecodeASCIIMetadata(t *testing.T) {
	doc := `<?xml version='1.0' encoding='US-ASCII'?><metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`
	vs, err := decode(strings.NewReader(doc))
	if err != nil || len(vs) != 2 {
		t.Fatalf("got %v, %v", vs, err)
	}
}

func TestIvyDirectoryListing(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ivy2/uk.gov.hmrc/sbt-auto-build/scala_2.12/sbt_1.0/" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `<html><body><a href="../">../</a><a href="3.23.0/">3.23.0/</a>
		<a href="/ivy2/uk.gov.hmrc/sbt-auto-build/scala_2.12/sbt_1.0/3.24.0/">3.24.0/</a><a href="maven-metadata.xml">x</a></body></html>`)
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	repo := model.Repository{ID: "hmrc-ivy", URL: s.URL + "/ivy2/", Layout: "ivy"}
	vs, err := c.Versions(t.Context(), repo, "uk.gov.hmrc", "sbt-auto-build/scala_2.12/sbt_1.0")
	if err != nil || !slices.Equal(vs, []string{"3.23.0", "3.24.0"}) {
		t.Fatalf("got %v, %v", vs, err)
	}
	vs, err = c.Versions(t.Context(), repo, "uk.gov.hmrc", "nothing-here")
	if err != nil || vs != nil {
		t.Fatalf("missing module: %v, %v", vs, err)
	}
	if _, err := c.Versions(t.Context(), repo, "uk.gov.hmrc", "a/../../etc"); err == nil {
		t.Fatal("path traversal accepted")
	}
}

// An Ivy repository with [orgPath] lists revisions in the Maven folders
// and has neither maven-metadata.xml nor POMs to ask for.
func TestIvyOrgPathListing(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/ivy/com/example/lib/" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `<a href="../">../</a><a href="1.0.0/">1.0.0/</a><a href="1.1.0/">1.1.0/</a>`)
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	repo := model.Repository{ID: "corp", URL: s.URL + "/ivy/", Layout: model.LayoutIvyOrgPath}
	vs, err := c.Versions(t.Context(), repo, "com.example", "lib")
	if err != nil || !slices.Equal(vs, []string{"1.0.0", "1.1.0"}) {
		t.Fatalf("got %v, %v", vs, err)
	}
	if rel, err := c.Relocation(t.Context(), repo, "com.example", "lib", "1.1.0"); rel != nil || err != nil {
		t.Fatalf("relocation %v, %v", rel, err)
	}
	if p, err := c.MavenPrerequisite(t.Context(), repo, "com.example", "lib", "1.1.0"); p != "" || err != nil {
		t.Fatalf("prerequisite %q, %v", p, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(paths, []string{"/ivy/com/example/lib/"}) {
		t.Fatalf("requests %v, want only the listing", paths)
	}
}

func TestMavenListingFallback(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m2/uk/gov/hmrc/lib_3/" {
			fmt.Fprint(w, `<a href="../">../</a><a href="10.0.0/">10.0.0/</a><a href="10.9.0/">10.9.0/</a>`)
			return
		}
		http.NotFound(w, r)
	}))
	defer s.Close()
	vs, err := NewClient(Options{HomeDir: t.TempDir()}).Versions(t.Context(), repo(s.URL+"/m2/"), "uk.gov.hmrc", "lib_3")
	if err != nil || !slices.Equal(vs, []string{"10.0.0", "10.9.0"}) {
		t.Fatalf("got %v, %v", vs, err)
	}
}

func TestListingOnlyAcceptsDirectChildren(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/m2/g/a/" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `<a href="/m2/g/b/99.0/">sibling</a><a href="2.0/?view=browse">2.0/</a>
		<a href="https://evil.invalid/m2/g/a/98.0/">other host</a><a href="1.0/sub/">deeper</a>
		<a href="/m2/g/a/3.0/">abs</a><a href="../">up</a><a href="4.0">file</a>`)
	}))
	defer s.Close()
	vs, err := NewClient(Options{HomeDir: t.TempDir()}).Versions(t.Context(), repo(s.URL+"/m2/"), "g", "a")
	if err != nil || !slices.Equal(vs, []string{"2.0", "3.0"}) {
		t.Fatalf("got %v, %v", vs, err)
	}
}

func TestRelocation(t *testing.T) {
	const stub = `<?xml version="1.0" encoding="UTF-8"?>
<project><modelVersion>4.0.0</modelVersion><groupId>org.hibernate</groupId><artifactId>hibernate-core</artifactId><version>7.0.0.Final</version>
<description>Moved &nbsp; elsewhere</description>
<distributionManagement><relocation><groupId>org.hibernate.orm</groupId>%s</relocation></distributionManagement></project>`
	var paths []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/org/hibernate/hibernate-core/7.0.0.Final/hibernate-core-7.0.0.Final.pom":
			fmt.Fprintf(w, stub, "<version>${project.version}</version>")
		case "/org/hibernate/hibernate-core/7.1.0/hibernate-core-7.1.0.pom":
			fmt.Fprintf(w, stub, "<artifactId>hibernate-orm</artifactId><version>7.1.1</version>")
		case "/org/hibernate/hibernate-core/5.6.15.Final/hibernate-core-5.6.15.Final.pom":
			fmt.Fprint(w, `<project><groupId>org.hibernate</groupId><distributionManagement><site><id>x</id></site></distributionManagement></project>`)
		case "/org/hibernate/hibernate-core/6.0/hibernate-core-6.0.pom":
			fmt.Fprint(w, `<project><distributionManagement><relocation><groupId>org.hibernate</groupId></relocation></distributionManagement></project>`)
		case "/org/hibernate/hibernate-core/6.1/hibernate-core-6.1.pom":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	for _, tc := range []struct {
		version string
		want    *Relocation
		err     bool
	}{
		{"7.0.0.Final", &Relocation{"org.hibernate.orm", "hibernate-core", "7.0.0.Final"}, false},
		{"7.1.0", &Relocation{"org.hibernate.orm", "hibernate-orm", "7.1.1"}, false},
		{"5.6.15.Final", nil, false},
		{"6.0", nil, false}, // points to itself
		{"6.1", nil, true},
		{"9.9", nil, false}, // no POM
		{"..", nil, true},
		{"1/2", nil, true},
	} {
		got, err := c.Relocation(t.Context(), repo(s.URL), "org.hibernate", "hibernate-core", tc.version)
		if (err != nil) != tc.err || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, %v", tc.version, got, err)
		}
	}
	if got, err := c.Relocation(t.Context(), model.Repository{URL: s.URL, Layout: "ivy"}, "org.hibernate", "hibernate-core", "7.0.0.Final"); got != nil || err != nil {
		t.Errorf("ivy: %+v, %v", got, err)
	}
	for _, p := range paths {
		if strings.Contains(p, "..") {
			t.Errorf("requested %s", p)
		}
	}

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "g", "a", "2", "a-2.pom"), `<project><distributionManagement><relocation><artifactId>b</artifactId></relocation></distributionManagement></project>`)
	local := repo(fileURL(root))
	if got, err := c.Relocation(t.Context(), local, "g", "a", "2"); err != nil || !reflect.DeepEqual(got, &Relocation{"g", "b", "2"}) {
		t.Errorf("file: %+v, %v", got, err)
	}
	if got, err := c.Relocation(t.Context(), local, "g", "a", "3"); got != nil || err != nil {
		t.Errorf("file missing: %+v, %v", got, err)
	}
}

// TestRelocationSyntax drops a relocation whose coordinates are not Maven
// coordinates, such as text with a tab, a newline or a table separator in
// it, and keeps every version Maven accepts.
func TestRelocationSyntax(t *testing.T) {
	var relocation string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/com/example/lib/1/lib-1.pom" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `<project><distributionManagement><relocation>%s</relocation></distributionManagement></project>`, relocation)
	}))
	defer s.Close()
	for _, tc := range []struct {
		relocation string
		want       *Relocation
	}{
		{"<version>7.4.17.Final</version>", &Relocation{"com.example", "lib", "7.4.17.Final"}},
		{"<version>1.0.0.RELEASE</version>", &Relocation{"com.example", "lib", "1.0.0.RELEASE"}},
		{"<version>r09</version>", &Relocation{"com.example", "lib", "r09"}},
		{"<version>2.0 beta</version>", &Relocation{"com.example", "lib", "2.0 beta"}},
		{"<groupId> com.example.new_2 </groupId><artifactId>lib_2.13</artifactId>", &Relocation{"com.example.new_2", "lib_2.13", "1"}},
		{"<groupId>com.example&#9;x</groupId>", nil},
		{"<groupId>com.example\nx</groupId>", nil},
		{"<groupId>com.example|x</groupId>", nil},
		{"<groupId>com.example x</groupId>", nil},
		{"<groupId>..</groupId>", nil},
		{"<artifactId>lib&#9;x</artifactId>", nil},
		{"<artifactId>lib\nx</artifactId>", nil},
		{"<artifactId>lib|x</artifactId>", nil},
		{"<artifactId>lib:x</artifactId>", nil},
		{"<artifactId>..</artifactId>", nil},
		{"<version>2.0&#9;x</version>", nil},
		{"<version>2.0\nx</version>", nil},
		{"<version>2.0|x</version>", nil},
		{"<version>2.0/x</version>", nil},
		{"<version>2.0 x</version>", nil},
		{"<version>..</version>", nil},
		// a bad field drops the whole relocation, not only that field
		{"<artifactId>lib2</artifactId><version>2.0|x</version>", nil},
		// a placeholder keeps the original; the text around it is checked
		{"<artifactId>lib2</artifactId><version>${project.version}</version>", &Relocation{"com.example", "lib2", "1"}},
		{"<groupId>${project.groupId}</groupId><artifactId>lib2</artifactId>", &Relocation{"com.example", "lib2", "1"}},
		{"<artifactId>lib2</artifactId><version>${project.version}|x</version>", nil},
		{"<groupId>${project.groupId}&#9;x</groupId><artifactId>lib2</artifactId>", nil},
	} {
		relocation = tc.relocation
		got, err := NewClient(Options{HomeDir: t.TempDir()}).Relocation(t.Context(), repo(s.URL), "com.example", "lib", "1")
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: got %+v, %v", tc.relocation, got, err)
		}
	}
}

// TestRelocationInterpolation resolves the placeholders in a relocation as
// Maven 3.8.8 and 3.10.3 do (checked with mvn dependency:tree), also those
// mixed with text: built-in values, the POM's properties and its parents'.
func TestRelocationInterpolation(t *testing.T) {
	var pom string
	var paths []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/com/example/lib/1/lib-1.pom":
			fmt.Fprint(w, pom)
		case "/com/example/parent/1/parent-1.pom":
			fmt.Fprint(w, `<project><properties><parentprop>3.0</parentprop></properties></project>`)
		case "/com/example/broken/1/broken-1.pom":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	const parent = `<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1</version></parent>`
	// Each property repeats the next 16 times: 16^9 bytes if fully expanded.
	bomb := "<properties>"
	for i := range 9 {
		bomb += fmt.Sprintf("<p%d>%s</p%d>", i, strings.Repeat(fmt.Sprintf("${p%d}", i+1), 16), i)
	}
	bomb += "<p9>x</p9></properties>"
	for _, tc := range []struct {
		head, relocation string
		want             *Relocation
		parentRead       bool
	}{
		{"", "<artifactId>new</artifactId><version>${project.version}-new</version>", &Relocation{"com.example", "new", "1-new"}, false},
		{"", "<artifactId>new</artifactId><version>v${project.version}</version>", &Relocation{"com.example", "new", "v1"}, false},
		{"", "<artifactId>new</artifactId><version>${project.version}-${project.artifactId}</version>", &Relocation{"com.example", "new", "1-lib"}, false},
		{"", "<artifactId>${project.artifactId}-next</artifactId>", &Relocation{"com.example", "lib-next", "1"}, false},
		{"", "<artifactId>${pom.artifactId}-k</artifactId>", &Relocation{"com.example", "lib-k", "1"}, false},
		{"", "<artifactId>${artifactId}-l</artifactId>", &Relocation{"com.example", "lib-l", "1"}, false},
		{"", "<groupId>${project.groupId}.next</groupId>", &Relocation{"com.example.next", "lib", "1"}, false},
		{"<properties><relver>2.0</relver></properties>", "<artifactId>new</artifactId><version>${relver}-x</version>", &Relocation{"com.example", "new", "2.0-x"}, false},
		{"<properties><relver>2.0</relver></properties>", "<artifactId>new</artifactId><version>${relver}</version>", &Relocation{"com.example", "new", "2.0"}, false},
		{"<properties><a>${project.version}-x</a></properties>", "<artifactId>new</artifactId><version>${a}</version>", &Relocation{"com.example", "new", "1-x"}, false},
		{parent, "<artifactId>new</artifactId><version>${parentprop}.1</version>", &Relocation{"com.example", "new", "3.0.1"}, true},
		{"<properties><major>2</major><minor>3</minor><patch>4</patch></properties>", "<artifactId>new</artifactId><version>${major}.${minor}.${patch}</version>", &Relocation{"com.example", "new", "2.3.4"}, false},
		// a property wins over an unprefixed built-in, not over a project.* one
		{"<properties><artifactId>foo</artifactId><version>9</version></properties>", "<artifactId>${artifactId}-o</artifactId><version>${version}</version>", &Relocation{"com.example", "foo-o", "9"}, false},
		{"<properties><artifactId>foo</artifactId></properties>", "<artifactId>${project.artifactId}-q</artifactId>", &Relocation{"com.example", "lib-q", "1"}, false},
		{parent, "<artifactId>${artifactId}-l</artifactId>", &Relocation{"com.example", "lib-l", "1"}, true},
		// a property value is checked as the field's own text is
		{"<properties><relver>2.0|x</relver></properties>", "<artifactId>new</artifactId><version>${relver}</version>", nil, false},
		{"<properties><g>com.example&#9;x</g></properties>", "<groupId>${g}</groupId>", nil, false},
		// a value that cannot be resolved keeps the original, as before
		{"", "<artifactId>new</artifactId><version>${nope}-new</version>", &Relocation{"com.example", "new", "1"}, false},
		{"", "<groupId>${nope}</groupId>", nil, false},
		{"<properties><a>${b}</a><b>${a}</b></properties>", "<artifactId>new</artifactId><version>${a}</version>", &Relocation{"com.example", "new", "1"}, false},
		{bomb, "<artifactId>new</artifactId><version>${p0}</version>", &Relocation{"com.example", "new", "1"}, false},
		{parent, "<artifactId>new</artifactId><version>${nope}</version>", &Relocation{"com.example", "new", "1"}, true},
		{`<parent><groupId>com.example</groupId><artifactId>broken</artifactId><version>1</version></parent>`,
			"<artifactId>new</artifactId><version>${parentprop}.1</version>", &Relocation{"com.example", "new", "1"}, true},
		// no parent is read for a plain value, a built-in or a POM property
		{parent, "<artifactId>new</artifactId><version>2</version>", &Relocation{"com.example", "new", "2"}, false},
		{parent + "<properties><relver>2.0</relver></properties>", "<artifactId>new</artifactId><version>${relver}.${project.version}</version>", &Relocation{"com.example", "new", "2.0.1"}, false},
	} {
		pom = `<project><groupId>com.example</groupId><artifactId>lib</artifactId><version>1</version>` + tc.head +
			`<distributionManagement><relocation>` + tc.relocation + `</relocation></distributionManagement></project>`
		paths = nil
		got, err := NewClient(Options{HomeDir: t.TempDir()}).Relocation(t.Context(), repo(s.URL), "com.example", "lib", "1")
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %s: got %+v, %v", tc.head, tc.relocation, got, err)
		}
		if read := len(paths) > 1; read != tc.parentRead {
			t.Errorf("%s %s: requested %v", tc.head, tc.relocation, paths)
		}
	}
}

func TestLocalPath(t *testing.T) {
	const local = "expected a local absolute file repository path"
	for _, tc := range []struct {
		goos, raw, want, err string
	}{
		{"linux", "file:/repo/m2", "/repo/m2", ""},
		{"linux", "file:///repo/m2", "/repo/m2", ""},
		{"linux", "FILE:///repo/m2", "/repo/m2", ""},
		{"linux", "file://localhost/repo/a%20b", "/repo/a b", ""},
		{"linux", "file:/C:/repo", "/C:/repo", ""},
		{"darwin", "file://host/repo", "", local},
		{"linux", "file:relative", "", local},
		{"linux", "file://C:/repo", "", local},
		{"linux", "file:C:/repo", "", local},
		{"linux", `file://C:\repo`, "", "invalid repository URL"},
		{"windows", "file:/C:/Users/me/.m2/repository/", `C:\Users\me\.m2\repository\`, ""},
		{"windows", "file:///C:/repo", `C:\repo`, ""},
		{"windows", "file:///c:/My%20Repo", `c:\My Repo`, ""},
		{"windows", "file://localhost/D:/repo", `D:\repo`, ""},
		{"windows", "file:C:/repo", `C:\repo`, ""},
		{"windows", "file://C:/repo", `C:\repo`, ""},
		{"windows", `file://C:\repo`, `C:\repo`, ""},
		{"windows", `file:C:\repo`, `C:\repo`, ""},
		{"windows", (&url.URL{Scheme: "file", Path: `C:\Users\me`}).String(), `C:\Users\me`, ""},
		{"windows", "file:////server/share/repo", `\\server\share\repo`, ""},
		{"windows", "file:///repo", "", local},
		{"windows", "file://host/C:/repo", "", local},
		{"windows", "file:C:repo", "", local},
		{"windows", `file://host\x`, "", "invalid repository URL"},
	} {
		got, err := localPath(tc.raw, tc.goos)
		if got != tc.want || (err == nil) != (tc.err == "") || (err != nil && err.Error() != tc.err) {
			t.Errorf("localPath(%q, %s) = %q, %v; want %q, %q", tc.raw, tc.goos, got, err, tc.want, tc.err)
		}
	}
}

func TestSettingsInterpolation(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		u, p, ok := r.BasicAuth()
		if strings.Contains(r.Header.Get("Authorization")+r.URL.String(), "${") || strings.Contains(u+p, "${") {
			t.Errorf("placeholder sent: %q %q", r.URL, r.Header.Get("Authorization"))
		}
		if !ok || u != "reader" || p != "s3cret" {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	defer s.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("original repository used despite mirror")
		w.WriteHeader(500)
	}))
	defer origin.Close()
	settings := func(t *testing.T, mirrorURL string) string {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".m2", "settings.xml"), `<settings>
<servers><server><id>corp</id><username>${env.JVMUP_TEST_USER}</username><password>${env.JVMUP_TEST_PASS}</password></server></servers>
<mirrors><mirror><id>corp</id><mirrorOf>*</mirrorOf><url>`+mirrorURL+`</url></mirror></mirrors>
</settings>`)
		return home
	}

	t.Run("defined", func(t *testing.T) {
		t.Setenv("JVMUP_TEST_USER", "reader")
		t.Setenv("JVMUP_TEST_PASS", "s3cret")
		t.Setenv("JVMUP_TEST_MIRROR", s.URL)
		home := settings(t, "${env.JVMUP_TEST_MIRROR}/maven")
		vs, err := NewClient(Options{HomeDir: home}).Versions(t.Context(), repo(origin.URL), "g", "a")
		if err != nil || len(vs) != 2 {
			t.Fatal(vs, err)
		}
	})

	t.Run("undefined credentials", func(t *testing.T) {
		unsetenv(t, "JVMUP_TEST_USER")
		t.Setenv("JVMUP_TEST_PASS", "s3cret")
		home := settings(t, s.URL)
		_, err := NewClient(Options{HomeDir: home}).Versions(t.Context(), repo(origin.URL), "g", "a")
		want := "metadata request returned HTTP 401 (settings.xml server corp ignored: ${env.JVMUP_TEST_USER} is not defined)"
		if err == nil || err.Error() != want || strings.Contains(err.Error(), "s3cret") {
			t.Fatalf("got %v, want %s", err, want)
		}
	})

	t.Run("undefined credentials with override", func(t *testing.T) {
		unsetenv(t, "JVMUP_TEST_USER")
		unsetenv(t, "JVMUP_TEST_PASS")
		t.Setenv("JVMUP_REPO_CORP_USERNAME", "reader")
		t.Setenv("JVMUP_REPO_CORP_PASSWORD", "s3cret")
		vs, err := NewClient(Options{HomeDir: settings(t, s.URL)}).Versions(t.Context(), repo(origin.URL), "g", "a")
		if err != nil || len(vs) != 2 {
			t.Fatal(vs, err)
		}
	})

	t.Run("undefined mirror URL", func(t *testing.T) {
		unsetenv(t, "JVMUP_TEST_MIRROR")
		before := requests.Load()
		home := settings(t, "${env.JVMUP_TEST_MIRROR}/maven")
		_, err := NewClient(Options{HomeDir: home}).Versions(t.Context(), repo(origin.URL), "g", "a")
		if err == nil || err.Error() != "settings.xml mirror corp: ${env.JVMUP_TEST_MIRROR} is not defined" || requests.Load() != before {
			t.Fatal(err)
		}
	})

	t.Run("user.home", func(t *testing.T) {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, "mirror", "g", "a", "maven-metadata.xml"), fixture)
		// file:///home/me/mirror, or file://C:\Users\me/mirror on Windows.
		writeFile(t, filepath.Join(home, ".m2", "settings.xml"), `<settings><mirrors><mirror><id>local</id><mirrorOf>*</mirrorOf><url>file://${user.home}/mirror</url></mirror></mirrors></settings>`)
		vs, err := NewClient(Options{HomeDir: home}).Versions(t.Context(), repo(origin.URL), "g", "a")
		if err != nil || len(vs) != 2 {
			t.Fatal(vs, err)
		}
	})
}

// unsetenv unsets an environment variable until the test ends.
func unsetenv(t *testing.T, name string) {
	t.Setenv(name, "")
	os.Unsetenv(name)
}

func TestErrorNamesMirror(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer s.Close()
	for _, tc := range []struct{ name, settings, mirror string }{
		{"no mirror", `<settings/>`, ""},
		{"mirror by ID", `<settings><mirrors><mirror><id>corp</id><mirrorOf>origin</mirrorOf><url>` + s.URL + `</url></mirror></mirrors></settings>`, "corp"},
		{"mirror without ID", `<settings><mirrors><mirror><mirrorOf>*</mirrorOf><url>` + s.URL + `</url></mirror></mirrors></settings>`, "127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, filepath.Join(home, ".m2", "settings.xml"), tc.settings)
			_, err := NewClient(Options{HomeDir: home}).Versions(t.Context(), model.Repository{ID: "origin", URL: s.URL}, "g", "a")
			var typed *Error
			if !errors.As(err, &typed) || typed.StatusCode != 503 || typed.Mirror != tc.mirror {
				t.Fatalf("%#v", err)
			}
		})
	}
}

// Maven 4's JDK transport: the JDK's HttpClient makes 5 attempts for a
// request at most, its redirects and its answer to a 401 together, and
// follows a redirect while fewer than 5 came before it, one less;
// jdk.httpclient.redirects.retrylimit sets both (observed with
// 4.0.0-rc-5 on JDK 21 through a logging server: 3 redirects then a 401
// get their 5th request; 4 redirects then a 401 fail with "Too many
// retries" before a 6th; with the limit at 3, 1 redirect then a 401 get
// their 3rd, 2 fail, and a third redirect is not followed) (#153).
func TestMavenJDKTransportAttempts(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
		if parts[0] == "redir" {
			n, _ := strconv.Atoi(parts[1])
			next := "/" + parts[2]
			if n > 1 {
				next = fmt.Sprintf("/redir/%d/%s", n-1, parts[2])
			}
			http.Redirect(w, r, next, http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name, opts string
		redirects  int
		sent       int
		err        string
		netProps   string
	}{
		{"3 redirects and a 401", "", 3, 5, "", ""},
		// Above jvmup's own 10 (#153).
		{"limit 14: 12 redirects and a 401", "-Djdk.httpclient.redirects.retrylimit=14", 12, 14, "", ""},
		// The JDK's conf/net.properties, below the system properties.
		{"limit 3 in net.properties", "", 2, 3, "makes 3 attempts", "jdk.httpclient.redirects.retrylimit=3\n"},
		{"a system property over net.properties", "-Djdk.httpclient.redirects.retrylimit=5", 3, 5, "", "jdk.httpclient.redirects.retrylimit=3\n"},
		{"4 redirects and a 401", "", 4, 5, "too many retries: the JDK's HttpClient makes 5 attempts", ""},
		{"limit 3: 1 redirect and a 401", "-Djdk.httpclient.redirects.retrylimit=3", 1, 3, "", ""},
		{"limit 3: 2 redirects and a 401", "-Djdk.httpclient.redirects.retrylimit=3", 2, 3, "makes 3 attempts", ""},
		{"limit 0x3, as Integer.decode reads it", "-Djdk.httpclient.redirects.retrylimit=0x3", 2, 3, "makes 3 attempts", ""},
		{"limit 3: the third redirect is not followed", "-Djdk.httpclient.redirects.retrylimit=3", 3, 3, "HTTP 302", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			mu.Lock()
			seen = nil
			mu.Unlock()
			cred := model.Credential{RepositoryID: "corp", Host: strings.TrimPrefix(srv.URL, "http://"), Source: "src", Username: "u", Password: "p"}
			build := &model.BuildConfig{Credentials: []model.Credential{cred}}
			if tc.netProps != "" {
				javaHome := t.TempDir()
				writeFiles(t, javaHome, map[string]string{"conf/net.properties": tc.netProps})
				props := model.JVMProperties{"java.home": javaHome}
				if v, ok := strings.CutPrefix(tc.opts, "-Djdk.httpclient.redirects.retrylimit="); ok {
					props["jdk.httpclient.redirects.retrylimit"] = v
				}
				build.ProxyProperties = props
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5", Build: build})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: fmt.Sprintf("%s/redir/%d/m2/", srv.URL, tc.redirects)}, "g", "a")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != tc.sent {
				t.Errorf("the server saw %q, want %d requests", seen, tc.sent)
			}
		})
	}
}

// Maven 4's JDK transport holds a settings.xml server's credentials back
// until a 401 that asks for Basic; JVMUP_REPO_<ID>_* are jvmup's own and
// go with the first request, as for Wagon, so a repository that answers
// without them with a 403 still gets them (#181).
func TestMavenJDKTransportJvmupCredentialsFirst(t *testing.T) {
	isolateMaven(t)
	clearProxyEnv(t)
	unsetEnv(t, "JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != basic {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	for _, env := range []bool{false, true} {
		t.Run(fmt.Sprintf("JVMUP_REPO_CORP_* %v", env), func(t *testing.T) {
			mu.Lock()
			auths = nil
			mu.Unlock()
			home := t.TempDir()
			if env {
				t.Setenv("JVMUP_REPO_CORP_USERNAME", "u")
				t.Setenv("JVMUP_REPO_CORP_PASSWORD", "p")
			} else {
				writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>corp</id><username>u</username><password>p</password></server></servers></settings>`})
			}
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5"})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
			if (err == nil) != env {
				t.Errorf("error %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(auths) == 0 || (auths[0] == basic) != env {
				t.Errorf("Authorization %q", auths)
			}
		})
	}
}

// Each tool follows its own number of redirects, and fails the request on
// the next: Wagon and Maven's native transport before resolver 1.9.23
// 50, the native transport from 1.9.23 (Maven 3.9.10) and in resolver 2 5,
// or its maxRedirects (0 or less is HttpClient's 50), and Gradle 10
// (observed through a logging server with Maven 3.8.8, 3.9.9, 3.9.16,
// 3.10.3 and 4.0.0-rc-7, and Gradle 9.9.4) (#153).
func TestRedirectLimitPerTool(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		n, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(r.URL.Path, "/r/"), "/", 2)[0])
		if n > 0 {
			http.Redirect(w, r, fmt.Sprintf("/r/%d/m2/g/a/maven-metadata.xml", n-1), http.StatusFound)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		name, tool, version, opts string
		redirects, sent           int
		fails                     bool
	}{
		{"Maven 3.8.8: 50", "maven", "3.8.8", "", 50, 51, false},
		{"Maven 3.8.8: not 51", "maven", "3.8.8", "", 60, 51, true},
		{"Maven 3.9.9: 50", "maven", "3.9.9", "", 60, 51, true},
		{"Maven 3.9.9 reads no maxRedirects", "maven", "3.9.9", "-Daether.connector.http.maxRedirects=2", 60, 51, true},
		{"Maven 3.9.16: 5", "maven", "3.9.16", "", 5, 6, false},
		{"Maven 3.9.16: not 6", "maven", "3.9.16", "", 60, 6, true},
		{"Maven 3.9.16 with maxRedirects", "maven", "3.9.16", "-Daether.connector.http.maxRedirects=7", 60, 8, true},
		{"Maven 3.9.16 with Wagon", "maven", "3.9.16", "-Dmaven.resolver.transport=wagon", 60, 51, true},
		{"Maven 3.10.3: 5", "maven", "3.10.3", "", 60, 6, true},
		{"Maven 3.10.3 with maxRedirects", "maven", "3.10.3", "-Daether.transport.apache.maxRedirects=2", 60, 3, true},
		{"Maven 3.10.3 with maxRedirects for the repository", "maven", "3.10.3",
			"-Daether.transport.apache.maxRedirects=3 -Daether.transport.apache.maxRedirects.corp=1", 60, 2, true},
		{"Maven 3.10.3 with maxRedirects 0", "maven", "3.10.3", "-Daether.transport.apache.maxRedirects=0", 60, 51, true},
		{"Maven 3.10.3 with maxRedirects not a number", "maven", "3.10.3", "-Daether.transport.apache.maxRedirects=x", 60, 6, true},
		{"Maven 4.0.0-rc-7: 5", "maven", "4.0.0-rc-7", "", 60, 6, true},
		{"Gradle 9.9.4: 10", "gradle", "9.9.4", "", 10, 11, false},
		{"Gradle 9.9.4: not 11", "gradle", "9.9.4", "", 60, 11, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			sent.Store(0)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: fmt.Sprintf("%s/r/%d/m2/", srv.URL, tc.redirects)}, "g", "a")
			if tc.fails != (err != nil) || tc.fails && !strings.Contains(err.Error(), "too many redirects") {
				t.Errorf("error %v, want a failure: %v", err, tc.fails)
			}
			if got := int(sent.Load()); got != tc.sent {
				t.Errorf("%d requests, want %d", got, tc.sent)
			}
		})
	}
}

// Maven takes resolver options from the settings profiles that are
// requested (activeProfiles, -P) or, from 3.10, active by default, not
// from one that a property activates, although that profile's
// repositories are used (observed through a logging server with
// aether.*.maxRedirects=1: a profile activated by -Dx or -Dx=1 left 5
// redirects on Maven 3.9.16, 3.10.3 and 4.0.0-rc-7; one active by default
// left 5 on 3.9.16 and 1 on 3.10.3 and 4.0.0-rc-7; activeProfiles, 1 on
// 3.9.16) (#153).
func TestMavenResolverOptionsFromRequestedProfilesOnly(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		n, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(r.URL.Path, "/r/"), "/", 2)[0])
		http.Redirect(w, r, fmt.Sprintf("/r/%d/m2/g/a/maven-metadata.xml", n+1), http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	const apacheKey, connectorKey = "aether.transport.apache.maxRedirects", "aether.connector.http.maxRedirects"
	for _, tc := range []struct {
		name, version, key, activation, active string
		sent                                   int32
	}{
		{"activated by a property", "3.10.3", apacheKey, `<property><name>x</name><value>1</value></property>`, "", 6},
		{"activated by a property without a value", "3.10.3", apacheKey, `<property><name>x</name></property>`, "", 6},
		{"Maven 4, activated by a property", "4.0.0-rc-7", apacheKey, `<property><name>x</name></property>`, "", 6},
		{"Maven 3.9, activated by a property", "3.9.16", connectorKey, `<property><name>x</name></property>`, "", 6},
		{"active by default", "3.10.3", apacheKey, `<activeByDefault>true</activeByDefault>`, "", 2},
		{"Maven 4, active by default", "4.0.0-rc-7", apacheKey, `<activeByDefault>true</activeByDefault>`, "", 2},
		{"Maven 3.9, active by default", "3.9.16", connectorKey, `<activeByDefault>true</activeByDefault>`, "", 6},
		{"in activeProfiles", "3.10.3", apacheKey, ``, `<activeProfiles><activeProfile>pp</activeProfile></activeProfiles>`, 2},
		{"Maven 3.9, in activeProfiles", "3.9.16", connectorKey, ``, `<activeProfiles><activeProfile>pp</activeProfile></activeProfiles>`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", "-Dx=1")
			sent.Store(0)
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><profiles><profile><id>pp</id><activation>` + tc.activation +
				`</activation><properties><` + tc.key + `>1</` + tc.key + `></properties></profile></profiles>` +
				tc.active + `</settings>`})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/r/0/m2/"}, "g", "a")
			if got := sent.Load(); got != tc.sent {
				t.Errorf("%d requests, want %d", got, tc.sent)
			}
		})
	}
}

// A hop that answered 503 is asked again with the redirects before it
// still counted: Apache HttpClient repeats the status inside the redirect
// it follows, so with maxRedirects=1 the hop's own redirect is one too many
// (#153).
func TestRedirectLimitAcrossResumedHop(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	fakeRetryClock(t)
	var mu sync.Mutex
	var seen []string
	busy := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.URL.Path)
		switch {
		case strings.HasPrefix(r.URL.Path, "/r0/"):
			http.Redirect(w, r, strings.Replace(r.URL.Path, "/r0/", "/r1/", 1), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/r1/") && busy > 0:
			busy--
			w.WriteHeader(http.StatusServiceUnavailable)
		case strings.HasPrefix(r.URL.Path, "/r1/"):
			http.Redirect(w, r, strings.Replace(r.URL.Path, "/r1/", "/r2/", 1), http.StatusFound)
		default:
			fmt.Fprint(w, fixture)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("JAVA_TOOL_OPTIONS", "-Daether.transport.apache.maxRedirects=1")
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/r0/m2/"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "follows 1 at most") {
		t.Errorf("error %v, want too many redirects", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range seen {
		if strings.HasPrefix(p, "/r2/") {
			t.Errorf("the second redirect was followed: %q", seen)
		}
	}
}
