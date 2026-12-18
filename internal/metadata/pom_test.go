package metadata

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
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

// pomServer serves the POMs of poms by path and answers 500 for a path
// with "fails" in it; requests counts the requests per path.
func pomServer(t *testing.T, poms map[string]string) (url string, requests func(string) int) {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		counts[path]++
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
	t.Cleanup(s.Close)
	return s.URL, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[path]
	}
}

// relocated is a POM with a parent (none when parent is "") that moves to
// group:artifact:version, with properties.
func relocated(parent, group, artifact, version string, props ...string) string {
	var b strings.Builder
	b.WriteString("<project>")
	if parent != "" {
		gav := strings.Split(parent, ":")
		fmt.Fprintf(&b, "<parent><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></parent>", gav[0], gav[1], gav[2])
	}
	b.WriteString("<properties>")
	for i := 0; i+1 < len(props); i += 2 {
		fmt.Fprintf(&b, "<%s>%s</%s>", props[i], props[i+1], props[i])
	}
	fmt.Fprintf(&b, "</properties><distributionManagement><relocation><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></relocation></distributionManagement></project>", group, artifact, version)
	return b.String()
}

// Placeholders of a parent's coordinates, and parents many levels up or in
// another repository of the build, as Maven 3.8.8, 3.9.16, 3.10.3 and
// 4.0.0-rc-7 resolve them in a relocation (mvn dependency:tree against file
// repositories).
func TestRelocationParents(t *testing.T) {
	poms := map[string]string{
		"g/pp/7/pp-7.pom": `<project><properties><x>y</x></properties></project>`,
		"g/coords/1/coords-1.pom": relocated("g:pp:7", "${project.parent.groupId}.moved",
			"${project.parent.artifactId}-${pom.parent.artifactId}", "${pom.parent.version}"),
		// An unprefixed parent.groupId comes after the properties; the
		// prefixed one before them (Maven 3).
		"g/bare/1/bare-1.pom": relocated("g:pp:7", "${parent.groupId}", "${parent.artifactId}", "${parent.version}",
			"parent.groupId", "com.example.shadow"),
		"g/builtin/1/builtin-1.pom": relocated("g:pp:7", "${project.parent.groupId}", "builtin2", "1",
			"project.parent.groupId", "com.example.shadow"),
		"g/noparent/1/noparent-1.pom": relocated("", "${project.parent.groupId}", "b", "${parent.version}"),
		"g/deep/1/deep-1.pom":         relocated("g:l1:1", "g", "deep2", "${deep}"),
		"g/cycle/1/cycle-1.pom":       relocated("g:ca:1", "g", "cycle2", "${nowhere}"),
		"g/ca/1/ca-1.pom":             `<project><parent><groupId>g</groupId><artifactId>cb</artifactId><version>1</version></parent></project>`,
		"g/cb/1/cb-1.pom":             `<project><parent><groupId>g</groupId><artifactId>ca</artifactId><version>1</version></parent></project>`,
		"g/remote/1/remote-1.pom":     relocated("g:bparent:1", "g", "remote2", "${bprop}"),
		"g/broken/1/broken-1.pom":     relocated("g:fails:1", "g", "broken2", "${fprop}"),
		"g/failpre/1/failpre-1.pom":   `<project><parent><groupId>g</groupId><artifactId>fails</artifactId><version>1</version></parent><prerequisites><maven>${fprop}</maven></prerequisites></project>`,
	}
	for i := 1; i <= 6; i++ {
		parent := fmt.Sprintf("<parent><groupId>g</groupId><artifactId>l%d</artifactId><version>1</version></parent>", i+1)
		props := ""
		if i == 6 {
			parent, props = "", "<properties><deep>6.6.6</deep></properties>"
		}
		poms[fmt.Sprintf("g/l%d/1/l%d-1.pom", i, i)] = "<project>" + parent + props + "</project>"
	}
	urlA, requestsA := pomServer(t, poms)
	// b is a file repository, where the parent that a fails to serve is.
	rootB := t.TempDir()
	writeFiles(t, rootB, map[string]string{
		"g/bparent/1/bparent-1.pom": `<project><properties><bprop>2.2.2</bprop></properties></project>`,
		"g/fails/1/fails-1.pom":     `<project><properties><fprop>3.3</fprop></properties></project>`,
		// A parent of the same coordinates as a's, with another property.
		"g/pp/7/pp-7.pom":       `<project><properties><x>z</x></properties></project>`,
		"g/order/1/order-1.pom": relocated("g:pp:7", "g", "order2", "1.${x}"),
	})
	a := model.Repository{ID: "a", URL: urlA}
	b := model.Repository{ID: "b", URL: fileURL(rootB)}
	ivy := model.Repository{ID: "ivy", URL: urlA, Layout: "ivy"}
	c := NewClient(Options{HomeDir: t.TempDir()})
	for _, tc := range []struct {
		artifact string
		parents  []model.Repository
		want     *Relocation
	}{
		{"coords", nil, &Relocation{"g.moved", "pp-pp", "7"}},
		{"bare", nil, &Relocation{"com.example.shadow", "pp", "7"}},
		{"builtin", nil, &Relocation{"g", "builtin2", "1"}},
		{"noparent", nil, &Relocation{"g", "b", "1"}},
		{"deep", nil, &Relocation{"g", "deep2", "6.6.6"}},
		{"cycle", nil, &Relocation{"g", "cycle2", "1"}},
		{"remote", nil, &Relocation{"g", "remote2", "1"}},
		{"remote", []model.Repository{ivy, a, b}, &Relocation{"g", "remote2", "2.2.2"}},
		{"broken", nil, &Relocation{"g", "broken2", "1"}},
		{"broken", []model.Repository{b}, &Relocation{"g", "broken2", "3.3"}},
	} {
		got, err := c.Relocation(t.Context(), a, "g", tc.artifact, "1", tc.parents...)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %v: got %+v, %v; want %+v", tc.artifact, tc.parents, got, err, tc.want)
		}
	}
	// The parent comes from the first repository of the build that has it,
	// as Maven searches them, also when the child is in a later one; the
	// child's own repository first when the list lacks it.
	for _, tc := range []struct {
		parents []model.Repository
		want    *Relocation
	}{
		{[]model.Repository{a, b}, &Relocation{"g", "order2", "1.y"}},
		{[]model.Repository{b, a}, &Relocation{"g", "order2", "1.z"}},
		{[]model.Repository{a}, &Relocation{"g", "order2", "1.z"}},
	} {
		got, err := c.Relocation(t.Context(), b, "g", "order", "1", tc.parents...)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("order %v: got %+v, %v; want %+v", tc.parents, got, err, tc.want)
		}
	}
	if got, err := c.MavenPrerequisite(t.Context(), a, "g", "failpre", "1"); got != "" || err == nil {
		t.Errorf("parent read fails: %q, %v", got, err)
	}
	if got, err := c.MavenPrerequisite(t.Context(), a, "g", "failpre", "1", b); got != "3.3" || err != nil {
		t.Errorf("parent read fails, found in b: %q, %v", got, err)
	}
	for _, p := range []string{"g/ca/1/ca-1.pom", "g/cb/1/cb-1.pom", "g/l6/1/l6-1.pom"} {
		if n := requestsA(p); n != 1 {
			t.Errorf("%s requested %d times", p, n)
		}
	}
	if n := requestsA("g/bparent/1/bparent-1.pom"); n != 1 {
		t.Errorf("a asked for the parent %d times", n)
	}
}

// In a Maven build, placeholders are filled from the system properties of
// Maven's JVM, as far as Maven 3.10.3 and 4.0.0-rc-7 use them in a
// dependency's POM (java.*, os.*, maven.*): never from the environment or
// another property, which Maven 3.9 and older would use.
func TestRelocationSystemProperties(t *testing.T) {
	isolateMaven(t)
	t.Setenv("JVMUP_TEST_SECRET", "s3cr3t")
	t.Setenv("MAVEN_OPTS", "-Dos.arch=x99 -Dsecret.opts=s3cr3t")
	url, _ := pomServer(t, map[string]string{
		"g/sys/1/sys-1.pom":         relocated("", "g", "sys2", "${java.version}"),
		"g/pom/1/pom-1.pom":         relocated("", "g", "pom2", "${java.version}", "java.version", "17"),
		"g/home/1/home-1.pom":       relocated("", "g", "home2", "${user.home}"),
		"g/env/1/env-1.pom":         relocated("", "g", "env2", "${env.JVMUP_TEST_SECRET}"),
		"g/bareenv/1/bareenv-1.pom": relocated("", "g", "bareenv2", "${JVMUP_TEST_SECRET}"),
		"g/opts/1/opts-1.pom":       relocated("", "g", "opts2", "${os.arch}-${secret.opts}"),
		"g/arch/1/arch-1.pom":       relocated("", "g", "arch2", "${os.arch}"),
		"g/cfg/1/cfg-1.pom":         relocated("", "g", "cfg2", "1${changelist}"),
		"g/pass/1/pass-1.pom":       relocated("", "g", "pass2", "${maven.password}"),
		"g/projver/2/projver-2.pom": relocated("", "g", "projver2", "${project.version}", "project.version", "5.5"),
		"g/builtin/1/builtin-1.pom": relocated("g:pp:7", "${project.parent.groupId}", "builtin2", "1",
			"project.parent.groupId", "com.example.shadow"),
		"g/rev/1/rev-1.pom": relocated("", "g", "rev2", "${revision}", "revision", "1.1"),
		"g/sha/1/sha-1.pom": relocated("", "g", "sha2", "${sha1}"),
		"g/pp/7/pp-7.pom":   `<project><packaging>pom</packaging></project>`,
	})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dchangelist=-ci\n-Drevision=7.7\n-Dsha1=abc\n--define=maven.password=s3cr3t\n"})
	build := &model.BuildConfig{MavenSystemProperties: model.JVMProperties{"java.version": "21.0.1", "user.home": "/home/u"}}
	client := func(tool, version string) *Client {
		return NewClient(Options{HomeDir: t.TempDir(), Tool: tool, ToolVersion: version, ProjectDir: dir, Build: build})
	}
	maven, maven4, maven38, sbt := client("maven", "3.10.3"), client("maven", "4.0.0-rc-7"), client("maven", "3.8.8"), client("sbt", "1.11.0")
	for _, tc := range []struct {
		name     string
		c        *Client
		artifact string
		version  string
		want     string
	}{
		{"JVM", maven, "sys", "1", "21.0.1"},
		{"not a Maven build", sbt, "sys", "1", "1"},
		{"POM property first", maven, "pom", "1", "17"},
		{"user.home", maven, "home", "1", "1"},
		{"env", maven, "env", "1", "1"},
		{"bare env", maven, "bareenv", "1", "1"},
		{"MAVEN_OPTS, unsafe name", maven, "opts", "1", "1"},
		{"MAVEN_OPTS", maven, "arch", "1", "x99"},
		{"maven.config", maven, "cfg", "1", "1-ci"},
		{"maven.config, not a known name", maven, "pass", "1", "1"},
		{"maven.config, not a Maven build", sbt, "cfg", "1", "1"},
		{"project.version over a property", maven, "projver", "2", "2"},
		{"property over project.version, Maven 4", maven4, "projver", "2", "5.5"},
		{"property over project.version, Maven 4.0.0-rc-4", client("maven", "4.0.0-rc-4"), "projver", "2", "2"},
		{"POM revision", maven, "rev", "1", "1.1"},
		{"-Drevision over the POM's, Maven 3.8", maven38, "rev", "1", "7.7"},
		{"POM revision, Maven 3.9.0", client("maven", "3.9.0"), "rev", "1", "1.1"},
		{"-Dsha1", maven, "sha", "1", "abc"},
	} {
		got, err := tc.c.Relocation(t.Context(), repo(url), "g", tc.artifact, tc.version)
		if err != nil || got == nil || got.Version != tc.want {
			t.Errorf("%s: got %+v, %v; want version %q", tc.name, got, err, tc.want)
		}
	}
	got, err := maven4.Relocation(t.Context(), repo(url), "g", "builtin", "1")
	if err != nil || !reflect.DeepEqual(got, &Relocation{"com.example.shadow", "builtin2", "1"}) {
		t.Errorf("Maven 4 parent property: %+v, %v", got, err)
	}
}

func TestMavenPOMProperties(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mvn/maven.config": "-Dos.name=c\n-Duser.name=u\n-Drevision=1.0\n--define=maven.password=p\n-Djava.specification.version=c\n",
		".mvn/jvm.config":   "-Dos.version=j -Dpath.separator=!",
	})
	env := mavenEnv{goos: "linux", getenv: func(k string) string {
		return map[string]string{
			"JAVA_TOOL_OPTIONS": "-Dmaven.home=/t",
			"MAVEN_OPTS":        "-Djava.version=99 -Dos.arch=o -Dsecret=s -Dos.name=opts -Dmaven.secret=s -Djava.vendor=opts -Djava.class.version=1 -Djava.naming.security.credentials=s",
			"MAVEN_ARGS":        "-D sha1=a -Dmaven.repo.local=/r",
		}[k]
	}}
	opts := Options{Tool: "maven", ProjectDir: dir, Build: &model.BuildConfig{MavenSystemProperties: model.JVMProperties{
		"java.version": "21.0.1", "java.vendor": "Eclipse Adoptium", "user.home": "/h", "path.separator": ":", "os.arch": "aarch64"}}}
	// The JVM keeps its java.vendor and class version over MAVEN_OPTS;
	// maven.config sets the system property after it started.
	want := map[string]string{"java.version": "21.0.1", "java.vendor": "Eclipse Adoptium", "maven.home": "/t", "os.arch": "o", "sha1": "a",
		"os.version": "j", "os.name": "c", "path.separator": "!", "revision": "1.0", "java.specification.version": "c"}
	if got := mavenPOMProperties(opts, env); !maps.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	// The JVM keeps its java.version over -D also when mvn -v did not run.
	opts.Build = nil
	delete(want, "java.version")
	delete(want, "java.vendor")
	if got := mavenPOMProperties(opts, env); !maps.Equal(got, want) {
		t.Errorf("no runtime: got %v", got)
	}
	if got := mavenPOMProperties(Options{Tool: "gradle", ProjectDir: dir}, env); got != nil {
		t.Errorf("gradle: %v", got)
	}
}
