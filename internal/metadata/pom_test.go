package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestMavenPrerequisite(t *testing.T) {
	poms := map[string]string{
		"p/literal/1/literal-1.pom": `<project><prerequisites><maven>3.9.0</maven></prerequisites></project>`,
		"p/none/1/none-1.pom":       `<project><description>a &nbsp; b</description></project>`,
		"p/own/1/own-1.pom": `<project><prerequisites><maven>${mavenVersion}</maven></prerequisites>
			<properties><mavenVersion>4.0.0-rc-6</mavenVersion></properties></project>`,
		// The property comes from the parent, as in maven-surefire-plugin.
		"p/child/1/child-1.pom": `<project><parent><groupId>p</groupId><artifactId>parent</artifactId><version>7</version></parent>
			<prerequisites><maven>${mavenVersion.prerequisite}</maven></prerequisites></project>`,
		"p/other/1/other-1.pom": `<project><parent><groupId>p</groupId><artifactId>parent</artifactId><version>7</version></parent>
			<prerequisites><maven>${mavenVersion.prerequisite}</maven></prerequisites></project>`,
		"p/parent/7/parent-7.pom": `<project><parent><groupId>p</groupId><artifactId>root</artifactId><version>1</version></parent>
			<properties><mavenVersion.prerequisite>${mavenVersion}</mavenVersion.prerequisite></properties></project>`,
		"p/root/1/root-1.pom": `<project><properties><mavenVersion>3.6.3</mavenVersion></properties></project>`,
		// The child's own value wins over the parent's.
		"p/override/1/override-1.pom": `<project><parent><groupId>p</groupId><artifactId>parent</artifactId><version>7</version></parent>
			<prerequisites><maven>${mavenVersion.prerequisite}</maven></prerequisites>
			<properties><mavenVersion>3.9.6</mavenVersion></properties></project>`,
		"p/self/2.1/self-2.1.pom":   `<project><prerequisites><maven>${project.version}</maven></prerequisites></project>`,
		"p/range/1/range-1.pom":     `<project><prerequisites><maven>[3.9.0,)</maven></prerequisites></project>`,
		"p/upper/1/upper-1.pom":     `<project><prerequisites><maven>(,3.0]</maven></prerequisites></project>`,
		"p/unknown/1/unknown-1.pom": `<project><prerequisites><maven>${nowhere}</maven></prerequisites></project>`,
		"p/text/1/text-1.pom":       `<project><prerequisites><maven>latest</maven></prerequisites></project>`,
		"p/orphan/1/orphan-1.pom":   `<project><parent><groupId>p</groupId><artifactId>gone</artifactId><version>1</version></parent><prerequisites><maven>${x}</maven></prerequisites></project>`,
		"p/broken/1/broken-1.pom":   `<project><parent><groupId>p</groupId><artifactId>fails</artifactId><version>1</version></parent><prerequisites><maven>${x}</maven></prerequisites></project>`,
		"p/cycle/1/cycle-1.pom":     `<project><parent><groupId>p</groupId><artifactId>cycle</artifactId><version>1</version></parent><prerequisites><maven>${x}</maven></prerequisites></project>`,
		"p/recursive/1/recursive-1.pom": `<project><prerequisites><maven>${a}</maven></prerequisites>
			<properties><a>${b}</a><b>${a}</b></properties></project>`,
		"p/invalid/1/invalid-1.pom": `not xml`,
		// Text that is not a version, such as a tab, a newline or a table
		// separator inside it, is no label.
		"p/tab/1/tab-1.pom":         "<project><prerequisites><maven>3.9\t0</maven></prerequisites></project>",
		"p/newline/1/newline-1.pom": "<project><prerequisites><maven>3.9.0\n|x|</maven></prerequisites></project>",
		"p/escaped/1/escaped-1.pom": `<project><prerequisites><maven>[3.9&#9;0,)</maven></prerequisites></project>`,
		"p/pipe/1/pipe-1.pom": `<project><prerequisites><maven>${m}</maven></prerequisites>
			<properties><m>3.9.0|x</m></properties></project>`,
	}
	var mu sync.Mutex
	requests := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		requests[path]++
		mu.Unlock()
		switch {
		case strings.Contains(path, "fails") || strings.Contains(path, "status"):
			w.WriteHeader(http.StatusInternalServerError)
		case poms[path] != "":
			fmt.Fprint(w, poms[path])
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	for _, tc := range []struct {
		artifact, version, want string
		err                     bool
	}{
		{"literal", "1", "3.9.0", false},
		{"none", "1", "", false},
		{"own", "1", "4.0.0-rc-6", false},
		{"child", "1", "3.6.3", false},
		{"other", "1", "3.6.3", false},
		{"override", "1", "3.9.6", false},
		{"self", "2.1", "2.1", false},
		{"range", "1", "3.9.0", false},
		{"upper", "1", "", false},
		{"unknown", "1", "", false},
		{"text", "1", "", false},
		{"orphan", "1", "", false},
		{"broken", "1", "", true},
		{"cycle", "1", "", false},
		{"recursive", "1", "", false},
		{"invalid", "1", "", true},
		{"tab", "1", "", false},
		{"newline", "1", "", false},
		{"escaped", "1", "", false},
		{"pipe", "1", "", false},
		{"status", "1", "", true},
		{"absent", "1", "", false},
	} {
		got, err := c.MavenPrerequisite(t.Context(), repo(s.URL), "p", tc.artifact, tc.version)
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%s: got %q, %v; want %q, error %v", tc.artifact, got, err, tc.want, tc.err)
		}
	}
	if got, err := c.MavenPrerequisite(t.Context(), model.Repository{URL: s.URL, Layout: "ivy"}, "p", "literal", "1"); got != "" || err != nil {
		t.Errorf("ivy: %q, %v", got, err)
	}
	// Every POM is read once, also by Relocation and by a second call; the
	// shared parents once for all their children.
	if _, err := c.Relocation(t.Context(), repo(s.URL), "p", "own", "1"); err != nil {
		t.Error(err)
	}
	if got, _ := c.MavenPrerequisite(t.Context(), repo(s.URL), "p", "child", "1"); got != "3.6.3" {
		t.Errorf("second read: %q", got)
	}
	for path, n := range requests {
		if n != 1 {
			t.Errorf("%s requested %d times", path, n)
		}
	}
	if requests["p/cycle/1/cycle-1.pom"] != 1 || requests["p/root/1/root-1.pom"] != 1 {
		t.Errorf("requests: %v", requests)
	}

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "g", "a", "2", "a-2.pom"), `<project><prerequisites><maven>3.8.1</maven></prerequisites></project>`)
	if got, err := c.MavenPrerequisite(t.Context(), repo(fileURL(root)), "g", "a", "2"); got != "3.8.1" || err != nil {
		t.Errorf("file: %q, %v", got, err)
	}
}

func TestScalaLibrary(t *testing.T) {
	dep := func(g, a, v, scope string) string {
		return "<dependency><groupId>" + g + "</groupId><artifactId>" + a + "</artifactId><version>" + v + "</version><scope>" + scope + "</scope></dependency>"
	}
	project := func(extra string, deps ...string) string {
		return "<project>" + extra + "<dependencies>" + strings.Join(deps, "") + "</dependencies></project>"
	}
	const lang = "org.scala-lang"
	poms := map[string]string{
		// sbt 1 with scalaVersion 3.9.0, as sttp client4 core_3 4.1.6.
		"p/scala3/1/scala3-1.pom": project("", dep(lang, "scala3-library_3", "3.9.0", ""), dep("p", "other_3", "1", "")),
		"p/scala2/1/scala2-1.pom": project("", dep(lang, "scala-library", "2.13.18", "compile")),
		// The Scala 3 library before 3.8 next to an explicit Scala 2 one.
		"p/both/1/both-1.pom": project("", dep(lang, "scala-library", "2.13.16", ""), dep(lang, "scala3-library_3", "3.3.8", "")),
		// From Scala 3.8 the standard library is scala-library 3.x.
		"p/stdlib3/1/stdlib3-1.pom": project("", dep(lang, "scala-library", "3.9.0", "")),
		"p/sjs/1/sjs-1.pom":         project("", dep(lang, "scala3-library_sjs1_3", "3.4.2", "")),
		"p/prop/1/prop-1.pom": project(`<parent><groupId>p</groupId><artifactId>parent</artifactId><version>1</version></parent>`,
			dep(lang, "scala-library", "${scala.version}", "")),
		"p/parent/1/parent-1.pom":     `<project><properties><scala.version>2.13.17</scala.version></properties></project>`,
		"p/testonly/1/testonly-1.pom": project("", dep(lang, "scala3-library_3", "3.9.0", "test")),
		"p/range/1/range-1.pom":       project("", dep(lang, "scala-library", "[2.13.17,2.14)", "")),
		"p/twice/1/twice-1.pom":       project("", dep(lang, "scala-library", "2.13.16", ""), dep(lang, "scala-library", "2.13.18", "")),
		// A value that would break the report's rows is not a version.
		"p/whitespace/1/whitespace-1.pom": project("", dep(lang, "scala-library", "2.13.18\tx\ny", ""), dep(lang, "scala3-library_3", "3.9.0 x", "")),
		"p/modules/1/modules-1.pom":       project("", dep("org.scala-lang.modules", "scala-xml_3", "2.4.0", ""), dep(lang, "scala-reflect", "2.13.18", "")),
		"p/managed/1/managed-1.pom":       `<project><dependencyManagement><dependencies>` + dep(lang, "scala-library", "2.13.18", "") + `</dependencies></dependencyManagement></project>`,
		"p/unknown/1/unknown-1.pom":       project("", dep(lang, "scala-library", "${nowhere}", "")),
		"p/noversion/1/noversion-1.pom":   project("", "<dependency><groupId>org.scala-lang</groupId><artifactId>scala-library</artifactId></dependency>"),
		"p/broken/1/broken-1.pom": project(`<parent><groupId>p</groupId><artifactId>fails</artifactId><version>1</version></parent>`,
			dep(lang, "scala-library", "${scala.version}", "")),
		"p/java/1/java-1.pom": project("", dep("org.slf4j", "slf4j-api", "2.0.17", "")),
	}
	var mu sync.Mutex
	requests := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		requests[path]++
		mu.Unlock()
		switch {
		case strings.Contains(path, "fails"):
			w.WriteHeader(http.StatusInternalServerError)
		case poms[path] != "":
			fmt.Fprint(w, poms[path])
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	for _, tc := range []struct {
		artifact      string
		scala3, scala string
		err           bool
	}{
		{"scala3", "3.9.0", "", false},
		{"scala2", "", "2.13.18", false},
		{"both", "3.3.8", "2.13.16", false},
		{"stdlib3", "", "3.9.0", false},
		{"sjs", "3.4.2", "", false},
		{"prop", "", "2.13.17", false},
		{"range", "", "2.13.17", false},
		{"twice", "", "2.13.18", false},
		{"whitespace", "", "", false},
		{"testonly", "", "", false},
		{"modules", "", "", false},
		{"managed", "", "", false},
		{"unknown", "", "", false},
		{"noversion", "", "", false},
		{"broken", "", "", true},
		{"java", "", "", false},
		{"absent", "", "", false},
	} {
		got, err := c.ScalaLibrary(t.Context(), repo(s.URL), "p", tc.artifact, "1")
		if want := (ScalaLibraries{tc.scala3, tc.scala}); got != want || (err != nil) != tc.err {
			t.Errorf("%s: got %+v, %v; want %+v, error %v", tc.artifact, got, err, want, tc.err)
		}
	}
	if got, err := c.ScalaLibrary(t.Context(), model.Repository{URL: s.URL, Layout: "ivy"}, "p", "scala3", "1"); got != (ScalaLibraries{}) || err != nil {
		t.Errorf("ivy: %+v, %v", got, err)
	}
	// The POM is shared with the other checks.
	if _, err := c.Relocation(t.Context(), repo(s.URL), "p", "scala3", "1"); err != nil {
		t.Error(err)
	}
	if n := requests["p/scala3/1/scala3-1.pom"]; n != 1 {
		t.Errorf("POM requested %d times", n)
	}
}

func TestPOMReadSharedByConcurrentCallers(t *testing.T) {
	var mu sync.Mutex
	n := 0
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		<-release
		fmt.Fprint(w, `<project><prerequisites><maven>3.9.0</maven></prerequisites>
			<distributionManagement><relocation><artifactId>b</artifactId></relocation></distributionManagement></project>`)
	}))
	defer s.Close()
	c := NewClient(Options{HomeDir: t.TempDir()})
	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := range results {
		wg.Go(func() {
			if i%2 == 0 {
				results[i], _ = c.MavenPrerequisite(t.Context(), repo(s.URL), "g", "a", "1")
			} else if rel, err := c.Relocation(t.Context(), repo(s.URL), "g", "a", "1"); err == nil && rel != nil {
				results[i] = rel.Artifact
			}
		})
	}
	close(release)
	wg.Wait()
	for i, got := range results {
		want := "3.9.0"
		if i%2 == 1 {
			want = "b"
		}
		if got != want {
			t.Errorf("caller %d: %q", i, got)
		}
	}
	if n != 1 {
		t.Errorf("POM requested %d times", n)
	}
}

func TestLowerBound(t *testing.T) {
	for in, want := range map[string]string{
		"3.9.0": "3.9.0", " 3.6.3 ": "3.6.3", "[3.9.0,)": "3.9.0", "[3.9.0, 4)": "3.9.0",
		"(3.5,)": "3.5", "[3.8.1]": "3.8.1", "(,3.0]": "", "": "", "${x}": "", "latest": "",
		"4.0.0-rc-6": "4.0.0-rc-6", "3.0 or later": "",
		"3.9\t0": "", "3.9.0\n| x |": "", "[3.9\t0,)": "", "3.9.0|x": "", "3.9.0\x1b[31m": "",
		"3.9.0\nx": "", "3.x": "", "\t3.9.0\n": "3.9.0",
	} {
		if got := lowerBound(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// Published POMs do not change, so pinned versions keep their requirement.
func TestMavenPrerequisiteIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 for Maven Central")
	}
	c := NewClient(Options{HomeDir: t.TempDir()})
	for _, tc := range []struct{ group, artifact, version, want string }{
		{"org.codehaus.mojo", "versions-maven-plugin", "2.26.0", "3.9.0"},
		// ${mavenVersion} in the plugin's own properties.
		{"org.apache.maven.plugins", "maven-compiler-plugin", "4.0.0-beta-5", "4.0.0-rc-6"},
		// ${mavenVersion.prerequisite} from the parent POM.
		{"org.apache.maven.plugins", "maven-surefire-plugin", "3.6.1", "3.6.3"},
		// A range.
		{"io.github.git-commit-id", "git-commit-id-maven-plugin", "10.0.2", "3.9.0"},
		// No <prerequisites>.
		{"org.springframework.boot", "spring-boot-maven-plugin", "3.3.0", ""},
	} {
		got, err := c.MavenPrerequisite(t.Context(), model.MavenCentral, tc.group, tc.artifact, tc.version)
		if got != tc.want || err != nil {
			t.Errorf("%s:%s: got %q, %v; want %q", tc.artifact, tc.version, got, err, tc.want)
		}
	}
}

// Published POMs do not change, so pinned versions keep their Scala library.
func TestScalaLibraryIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 for Maven Central")
	}
	c := NewClient(Options{HomeDir: t.TempDir()})
	for _, tc := range []struct{ group, artifact, version, scala3, scala string }{
		{"com.softwaremill.sttp.client4", "core_3", "4.1.6", "3.9.0", ""},
		{"com.softwaremill.sttp.client4", "core_3", "4.0.27", "3.3.8", ""},
		{"com.softwaremill.sttp.client4", "core_2.13", "4.1.6", "", "2.13.18"},
		{"org.slf4j", "slf4j-api", "2.0.17", "", ""},
	} {
		got, err := c.ScalaLibrary(t.Context(), model.MavenCentral, tc.group, tc.artifact, tc.version)
		if want := (ScalaLibraries{tc.scala3, tc.scala}); got != want || err != nil {
			t.Errorf("%s:%s: got %+v, %v; want %+v", tc.artifact, tc.version, got, err, want)
		}
	}
}
