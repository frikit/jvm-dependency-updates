package metadata

import (
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// pom is a POM of g:artifact:version with a parent (none when parent is
// ""), packaging (none when ""), properties and a relocation to
// artifact relocatedTo.
func pom(artifact, version, parent, packaging, relocatedTo string, props ...string) string {
	var b strings.Builder
	b.WriteString("<project>")
	if parent != "" {
		gav := strings.Split(parent, ":")
		fmt.Fprintf(&b, "<parent><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></parent>", gav[0], gav[1], gav[2])
	}
	fmt.Fprintf(&b, "<groupId>g</groupId><artifactId>%s</artifactId><version>%s</version>", artifact, version)
	if packaging != "" {
		fmt.Fprintf(&b, "<packaging>%s</packaging>", packaging)
	}
	b.WriteString("<properties>")
	for i := 0; i+1 < len(props); i += 2 {
		fmt.Fprintf(&b, "<%s>%s</%s>", props[i], props[i+1], props[i])
	}
	b.WriteString("</properties>")
	if relocatedTo != "" {
		fmt.Fprintf(&b, "<distributionManagement><relocation><artifactId>%s</artifactId></relocation></distributionManagement>", relocatedTo)
	}
	b.WriteString("</project>")
	return b.String()
}

// pomPath is the path of g:artifact:version's POM in a repository.
func pomPath(artifact, version string) string {
	return "g/" + artifact + "/" + version + "/" + artifact + "-" + version + ".pom"
}

// Built-in values and properties, as Maven 3.10.3, coursier 2.1.24 and
// Gradle 9.9.4 fill them in a relocation (mvn dependency:tree, coursier
// resolve and gradle dependencies against file repositories, #141): coursier
// and Gradle let the POM's own coordinates win over any property, know
// fewer names and no system property; an sbt repository read by Ivy and
// Bazel's maven resolver keep Maven's rules.
func TestRelocationToolRules(t *testing.T) {
	isolateMaven(t)
	root := t.TempDir()
	poms := map[string]string{
		pomPath("pp", "7"): pom("pp", "7", "g:gp:9", "pom", "", "x", "p", "parent.version", "pp", "version", "pv"),
		pomPath("gp", "9"): pom("gp", "9", "", "pom", "", "x", "gp"),
	}
	cases := []struct {
		name, parent, packaging, ref string
		props                        []string
		// want: Maven's, coursier's, Gradle's and sbt's Ivy's; "" when it
		// stays unresolved, A for the POM's artifactId.
		maven, coursier, gradle, ivy string
	}{
		{"own property named version", "", "", "${version}", []string{"version", "pv"}, "pv", "1", "1", "pv"},
		{"own property named artifactId", "", "", "${artifactId}", []string{"artifactId", "pa"}, "pa", "A", "A", "pa"},
		{"own property named groupId", "", "", "${groupId}", []string{"groupId", "pg"}, "pg", "g", "g", "pg"},
		{"property named project.version", "", "", "${project.version}", []string{"project.version", "pv"}, "1", "1", "1", "pv"},
		{"property named pom.groupId", "", "", "${pom.groupId}", []string{"pom.groupId", "pg"}, "g", "g", "g", "pg"},
		{"pom.artifactId", "", "", "${pom.artifactId}", nil, "A", "A", "A", "A"},
		{"parent's property named parent.version", "g:pp:7", "", "${parent.version}", nil, "pp", "7", "7", "7"},
		{"parent's property named version", "g:pp:7", "", "${version}", nil, "pv", "1", "1", "pv"},
		{"project.parent.artifactId", "g:pp:7", "", "${project.parent.artifactId}", nil, "pp", "pp", "pp", ""},
		{"pom.parent.version", "g:pp:7", "", "${pom.parent.version}", nil, "7", "", "", ""},
		{"parent.version without a parent", "", "", "${parent.version}", nil, "", "", "1", "1"},
		{"project.parent.artifactId without a parent", "", "", "${project.parent.artifactId}", nil, "", "", "A", ""},
		{"nearest parent wins", "g:pp:7", "", "${x}", nil, "p", "p", "p", "p"},
		{"own property wins", "g:pp:7", "", "${x}", []string{"x", "c"}, "c", "c", "c", "c"},
		{"project.packaging", "", "bundle", "${project.packaging}", nil, "bundle", "bundle", "", ""},
		{"project.packaging, none declared", "", "", "${project.packaging}", nil, "jar", "jar", "", ""},
		{"packaging", "", "", "${packaging}", nil, "jar", "", "", ""},
		{"pom.packaging", "", "bundle", "${pom.packaging}", nil, "bundle", "", "", ""},
		{"packaging that is a property", "", "${pk}", "${project.packaging}", []string{"pk", "war"}, "war", "war", "", ""},
		{"java.version", "", "", "${java.version}", nil, "21.0.1", "", "", ""},
		{"own property named parent.version", "g:pp:7", "", "${parent.version}", []string{"parent.version", "pv"}, "pv", "7", "7", "7"},
		{"parent.groupId without a parent", "", "", "${parent.groupId}", nil, "", "", "g", "g"},
		{"project.parent.version", "g:pp:7", "", "${project.parent.version}", nil, "7", "7", "7", "7"},
		{"parent.artifactId", "g:pp:7", "", "${parent.artifactId}", nil, "pp", "pp", "pp", ""},
	}
	for i, tc := range cases {
		artifact := fmt.Sprintf("a%d", i)
		poms[pomPath(artifact, "1")] = pom(artifact, "1", tc.parent, tc.packaging, "new-"+tc.ref, tc.props...)
	}
	writeFiles(t, root, poms)
	a := model.Repository{ID: "a", URL: fileURL(root)}
	ivyRead := a
	ivyRead.Client = model.ClientIvy
	build := &model.BuildConfig{MavenSystemProperties: model.JVMProperties{"java.version": "21.0.1"}}
	client := func(opts Options) *Client {
		opts.HomeDir, opts.ProjectDir, opts.Build = t.TempDir(), t.TempDir(), build
		return NewClient(opts)
	}
	tools := []struct {
		name  string
		c     *Client
		repo  model.Repository
		rules int // 0 Maven, 1 coursier, 2 Gradle, 3 sbt's Ivy
	}{
		{"maven", client(Options{Tool: "maven", ToolVersion: "3.10.3"}), a, 0},
		{"sbt", client(Options{Tool: "sbt", ToolVersion: "1.11.7"}), a, 1},
		{"mill", client(Options{Tool: "mill", ToolVersion: "1.4.1"}), a, 1},
		{"sbt, Ivy", client(Options{Tool: "sbt", ToolVersion: "1.11.7"}), ivyRead, 3},
		{"ant, Ivy", client(Options{Tool: "ant"}), ivyRead, 0},
		{"bazel, coursier", client(Options{Tool: "bazel"}), a, 1},
		{"bazel, maven resolver", client(Options{Tool: "bazel", BazelResolver: "maven"}), a, 0},
		// rules_jvm_external runs Gradle for its gradle resolver.
		{"bazel, gradle resolver", client(Options{Tool: "bazel", BazelResolver: "gradle"}), a, 2},
		// Bazel's version is not Maven's: no Maven 4 order of properties.
		{"bazel 8, maven resolver", client(Options{Tool: "bazel", ToolVersion: "8.4.2", BazelResolver: "maven"}), a, 0},
		{"gradle", client(Options{Tool: "gradle", ToolVersion: "9.9.4"}), a, 2},
	}
	for _, tool := range tools {
		for i, tc := range cases {
			artifact := fmt.Sprintf("a%d", i)
			want := []string{tc.maven, tc.coursier, tc.gradle, tc.ivy}[tool.rules]
			if tc.ref == "${java.version}" && tool.name != "maven" {
				want = "" // only a Maven build has system properties
			}
			// A relocation with an unresolved placeholder keeps the
			// original artifact, which is no relocation at all.
			var wantRel *Relocation
			if want != "" {
				wantRel = &Relocation{"g", "new-" + strings.ReplaceAll(want, "A", artifact), "1"}
			}
			got, err := tool.c.Relocation(t.Context(), tool.repo, "g", artifact, "1")
			if err != nil || !reflect.DeepEqual(got, wantRel) {
				t.Errorf("%s, %s: got %+v, %v; want %+v", tool.name, tc.name, got, err, wantRel)
			}
		}
	}
}

// Maven 3.8.5 and 3.8.6 let a -D option of .mvn/maven.config (a user
// property) win over a dependency POM's property (MNG-7563); a JVM option
// does not. Maven before 3.10 lets any -D option win over an unprefixed
// ${version}. A name whose value jvmup does not take leaves the reference
// unresolved there (checked with 3.8.5, 3.8.6, 3.8.7, 3.8.8, 3.9.16,
// 3.10.3 and 4.0.0-rc-7).
func TestRelocationMavenDefines(t *testing.T) {
	isolateMaven(t)
	t.Setenv("MAVEN_OPTS", "-Dos.name=opts -Dversion=sysv")
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		pomPath("arch", "1"):  pom("arch", "1", "", "", "new-${os.arch}", "os.arch", "pom"),
		pomPath("name", "1"):  pom("name", "1", "", "", "new-${os.name}", "os.name", "pom"),
		pomPath("token", "1"): pom("token", "1", "", "", "new-${corp.token}", "corp.token", "pom"),
		pomPath("ver", "1"):   pom("ver", "1", "", "", "new-${version}"),
		pomPath("pver", "1"):  pom("pver", "1", "", "", "new-${project.version}"),
	})
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dos.arch=cfg\n-Dcorp.token=s3cr3t\n"})
	a := model.Repository{ID: "a", URL: fileURL(root)}
	for _, tc := range []struct {
		version  string
		artifact string
		want     string // "" when unresolved
	}{
		{"3.8.5", "arch", "cfg"},
		{"3.8.6", "arch", "cfg"},
		{"3.8.7", "arch", "pom"},
		{"3.8.8", "arch", "pom"},
		{"3.10.3", "arch", "pom"},
		{"3.8.5", "name", "pom"},
		{"3.8.5", "token", ""},
		{"3.9.16", "token", "pom"},
		{"3.8.5", "ver", ""},
		{"3.9.16", "ver", ""},
		{"", "ver", ""},
		{"3.10.3", "ver", "1"},
		{"4.0.0-rc-7", "ver", "1"},
		{"3.9.16", "pver", "1"},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version, ProjectDir: dir})
		var want *Relocation
		if tc.want != "" {
			want = &Relocation{"g", "new-" + tc.want, "1"}
		}
		got, err := c.Relocation(t.Context(), a, "g", tc.artifact, "1")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Maven %q %s: got %+v, %v; want %+v", tc.version, tc.artifact, got, err, want)
		}
	}
}

// Maven refuses a dependency POM whose parent's packaging is not pom (none
// is jar; a ${...} is not resolved) and does not relocate it: Maven 3 for
// any parent up the chain, Maven 4.0.0-rc-7 for the POM's own parent only.
// coursier and Gradle relocate it. A parent jvmup cannot find leaves the
// relocation as it is (checked with Maven 3.8.8, 3.9.16, 3.10.3 and
// 4.0.0-rc-7, coursier 2.1.24 and Gradle 9.9.4).
func TestRelocationParentPackaging(t *testing.T) {
	isolateMaven(t)
	root := t.TempDir()
	poms := map[string]string{
		pomPath("jar", "1"):    pom("jar", "1", "", "jar", ""),
		pomPath("none", "1"):   pom("none", "1", "", "", ""),
		pomPath("pom", "1"):    pom("pom", "1", "", "pom", ""),
		pomPath("spaced", "1"): pom("spaced", "1", "", " pom ", ""),
		pomPath("prop", "1"):   pom("prop", "1", "", "${pk}", "", "pk", "pom"),
		pomPath("mid", "1"):    pom("mid", "1", "g:jar:1", "pom", ""),
	}
	for _, p := range []string{"jar", "none", "pom", "spaced", "prop", "mid", "missing"} {
		poms[pomPath("c-"+p, "1")] = pom("c-"+p, "1", "g:"+p+":1", "", "moved")
	}
	writeFiles(t, root, poms)
	a := model.Repository{ID: "a", URL: fileURL(root)}
	moved := &Relocation{"g", "moved", "1"}
	for _, tc := range []struct {
		tool, version, parent string
		want                  *Relocation
	}{
		{"maven", "3.9.16", "jar", nil},
		{"maven", "3.9.16", "none", nil},
		{"maven", "3.9.16", "prop", nil},
		{"maven", "3.9.16", "pom", moved},
		{"maven", "3.9.16", "spaced", moved},
		{"maven", "3.9.16", "missing", moved},
		{"maven", "3.8.8", "mid", nil},
		{"maven", "", "mid", nil},
		{"maven", "4.0.0-rc-7", "mid", moved},
		{"maven", "4.0.0-rc-7", "jar", nil},
		{"sbt", "1.11.7", "jar", moved},
		{"gradle", "9.9.4", "mid", moved},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
		got, err := c.Relocation(t.Context(), a, "g", "c-"+tc.parent, "1")
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %s, parent %s: got %+v, %v; want %+v", tc.tool, tc.version, tc.parent, got, err, tc.want)
		}
	}
}

// A parent POM is looked up only in the repositories whose content filter
// admits its coordinates and version, the POM's own repository too, in the
// build's order, also one that excludes the dependency (Gradle 9.9.4).
func TestRelocationParentContentFilters(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	writeFiles(t, rootA, map[string]string{
		"g/dep/1/dep-1.pom":                         `<project><parent><groupId>p</groupId><artifactId>parent</artifactId><version>1</version></parent><artifactId>dep</artifactId><distributionManagement><relocation><artifactId>new-${x}</artifactId></relocation></distributionManagement></project>`,
		"p/parent/1/parent-1.pom":                   `<project><groupId>p</groupId><artifactId>parent</artifactId><version>1</version><packaging>pom</packaging><properties><x>fromA</x></properties></project>`,
		"g/snap/1/snap-1.pom":                       `<project><parent><groupId>p</groupId><artifactId>parent</artifactId><version>2-SNAPSHOT</version></parent><artifactId>snap</artifactId><distributionManagement><relocation><artifactId>new-${x}</artifactId></relocation></distributionManagement></project>`,
		"p/parent/2-SNAPSHOT/parent-2-SNAPSHOT.pom": `<project><groupId>p</groupId><artifactId>parent</artifactId><version>2-SNAPSHOT</version><packaging>pom</packaging><properties><x>fromA</x></properties></project>`,
	})
	writeFiles(t, rootB, map[string]string{
		"p/parent/1/parent-1.pom":                   `<project><groupId>p</groupId><artifactId>parent</artifactId><version>1</version><packaging>pom</packaging><properties><x>fromB</x></properties></project>`,
		"p/parent/2-SNAPSHOT/parent-2-SNAPSHOT.pom": `<project><groupId>p</groupId><artifactId>parent</artifactId><version>2-SNAPSHOT</version><packaging>pom</packaging><properties><x>fromB</x></properties></project>`,
	})
	only := func(groups ...string) *model.RepositoryContent {
		c := &model.RepositoryContent{}
		for _, g := range groups {
			c.Include = append(c.Include, model.ContentRule{Group: g})
		}
		return c
	}
	a := model.Repository{ID: "a", URL: fileURL(rootA)}
	b := model.Repository{ID: "b", URL: fileURL(rootB)}
	with := func(r model.Repository, c *model.RepositoryContent) model.Repository {
		r.Content = c
		return r
	}
	af, aBoth, bp := with(a, only("g")), with(a, only("g", "p")), with(b, only("p"))
	bad := with(b, &model.RepositoryContent{Include: []model.ContentRule{{Group: "(?<=x)p", Match: model.MatchRegex}}})
	releases := with(a, &model.RepositoryContent{ReleasesOnly: true})
	// includeVersion 'p', 'parent', '2' and onlyForConfigurations, which the
	// model does not express: whether the build asks there is not known.
	pinned := with(a, &model.RepositoryContent{Include: []model.ContentRule{{Group: "g"}, {Group: "p", Artifact: "parent"}},
		Versioned: []model.ContentRule{{Group: "p", Artifact: "parent"}}})
	pinnedOther := with(a, &model.RepositoryContent{Versioned: []model.ContentRule{{Group: "o"}}})
	limited := with(a, &model.RepositoryContent{Limits: []string{"configurations"}})
	badVersioned := with(a, &model.RepositoryContent{Versioned: []model.ContentRule{{Group: "(?<=x)p", Match: model.MatchRegex}}})
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "gradle"})
	for _, tc := range []struct {
		name     string
		artifact string
		parents  []model.Repository
		want     string // "" when the parent is not found
	}{
		{"own repository, unfiltered", "dep", []model.Repository{a}, "fromA"},
		{"own repository excludes the parent", "dep", []model.Repository{af}, ""},
		{"own repository excludes it, another has it", "dep", []model.Repository{af, b}, "fromB"},
		{"build's order", "dep", []model.Repository{b, af}, "fromB"},
		{"own repository admits it, later", "dep", []model.Repository{b, aBoth}, "fromB"},
		{"own repository admits it, first", "dep", []model.Repository{aBoth, b}, "fromA"},
		{"a repository that excludes the dependency", "dep", []model.Repository{af, bp}, "fromB"},
		{"a filter that cannot be evaluated is not asked", "dep", []model.Repository{bad, a}, "fromA"},
		{"releases only, a snapshot parent", "snap", []model.Repository{releases, b}, "fromB"},
		{"releases only, a release parent", "dep", []model.Repository{releases, b}, "fromA"},
		{"a version rule for the parent", "dep", []model.Repository{pinned, b}, "fromB"},
		{"a version rule for the parent, alone", "dep", []model.Repository{pinned}, ""},
		{"a version rule for another module", "dep", []model.Repository{pinnedOther, b}, "fromA"},
		{"a filter on configurations", "dep", []model.Repository{limited, b}, "fromB"},
		{"a version rule that cannot be evaluated", "dep", []model.Repository{badVersioned, b}, "fromB"},
	} {
		var want *Relocation
		if tc.want != "" {
			want = &Relocation{"g", "new-" + tc.want, "1"}
		}
		got, err := c.Relocation(t.Context(), a, "g", tc.artifact, "1", tc.parents...)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, %v; want %+v", tc.name, got, err, want)
		}
	}
}

// The names of every -D option of a Maven build and, apart, those of its
// user properties (.mvn/maven.config, MAVEN_ARGS).
func TestMavenPOMDefines(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dcfg=1\n", ".mvn/jvm.config": "-Djvm=1"})
	env := mavenEnv{goos: "linux", version: "3.9.16", getenv: func(k string) string {
		return map[string]string{"MAVEN_OPTS": "-Dopts=1", "MAVEN_ARGS": "-Dargs=1", "JAVA_TOOL_OPTIONS": "-Dtool=1",
			"JDK_JAVA_OPTIONS": "-Djdk=1", "_JAVA_OPTIONS": "-Dversion=other"}[k]
	}}
	defined, user := mavenPOMDefines(Options{Tool: "maven", ProjectDir: dir}, env)
	if want := map[string]bool{"cfg": true, "args": true, "jvm": true, "opts": true, "tool": true, "jdk": true, "version": true}; !maps.Equal(defined, want) {
		t.Errorf("defined %v", defined)
	}
	if want := map[string]bool{"cfg": true, "args": true}; !maps.Equal(user, want) {
		t.Errorf("user %v", user)
	}
	// Maven 3.8 reads no MAVEN_ARGS.
	env.version = "3.8.5"
	if _, user := mavenPOMDefines(Options{Tool: "maven", ProjectDir: dir}, env); !maps.Equal(user, map[string]bool{"cfg": true}) {
		t.Errorf("3.8.5 user %v", user)
	}
	if defined, user := mavenPOMDefines(Options{Tool: "gradle", ProjectDir: dir}, env); defined != nil || user != nil {
		t.Errorf("gradle: %v %v", defined, user)
	}
}

// The -D options of JDK_JAVA_OPTIONS and _JAVA_OPTIONS are values too, in
// the JVM's order: JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, .mvn/jvm.config and
// MAVEN_OPTS, _JAVA_OPTIONS, then .mvn/maven.config and MAVEN_ARGS
// (checked with Maven 3.10.3 on JDK 21, #155). Java 8's launcher does not
// read JDK_JAVA_OPTIONS.
func TestMavenPOMPropertiesJVMOptions(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		vars map[string]string
		java string
		want string // os.arch; "" when not set
	}{
		{"JDK_JAVA_OPTIONS", map[string]string{"JDK_JAVA_OPTIONS": "-Dos.arch=jdk"}, "", "jdk"},
		{"JDK_JAVA_OPTIONS over JAVA_TOOL_OPTIONS", map[string]string{"JAVA_TOOL_OPTIONS": "-Dos.arch=tool", "JDK_JAVA_OPTIONS": "-Dos.arch=jdk"}, "21.0.13", "jdk"},
		{"MAVEN_OPTS over JDK_JAVA_OPTIONS", map[string]string{"JDK_JAVA_OPTIONS": "-Dos.arch=jdk", "MAVEN_OPTS": "-Dos.arch=opts"}, "", "opts"},
		{"_JAVA_OPTIONS over MAVEN_OPTS", map[string]string{"_JAVA_OPTIONS": "-Dos.arch=under", "MAVEN_OPTS": "-Dos.arch=opts"}, "", "under"},
		{"MAVEN_ARGS over _JAVA_OPTIONS", map[string]string{"_JAVA_OPTIONS": "-Dos.arch=under", "MAVEN_ARGS": "-Dos.arch=args"}, "", "args"},
		{"Java 8 reads no JDK_JAVA_OPTIONS", map[string]string{"JAVA_TOOL_OPTIONS": "-Dos.arch=tool", "JDK_JAVA_OPTIONS": "-Dos.arch=jdk"}, "1.8.0_472", "tool"},
		{"the JVM keeps java.version", map[string]string{"_JAVA_OPTIONS": "-Djava.version=99", "JDK_JAVA_OPTIONS": "-Djava.version=98"}, "", ""},
	} {
		env := mavenEnv{goos: "linux", version: "3.10.3", java: tc.java, getenv: func(k string) string { return tc.vars[k] }}
		opts := Options{Tool: "maven", ProjectDir: dir}
		if tc.java != "" {
			opts.Build = &model.BuildConfig{MavenSystemProperties: model.JVMProperties{"java.version": tc.java}}
		}
		got := mavenPOMProperties(opts, env)
		if got["os.arch"] != tc.want || tc.java == "" && got["java.version"] != "" {
			t.Errorf("%s: %v", tc.name, got)
		}
		if defined, _ := mavenPOMDefines(opts, env); tc.want != "" && !defined["os.arch"] {
			t.Errorf("%s: defined %v", tc.name, defined)
		}
	}
}

// Maven before 3.10 fills an unprefixed placeholder from an environment
// variable after the system properties, so a variable named version wins
// over the POM's ${version}: jvmup leaves it unresolved. Maven 3.10 and 4
// take no environment variable (checked with Maven 3.8.8, 3.9.16, 3.10.3
// and 4.0.0-rc-7, #155), also one exported empty, with an empty ${version}
// in 3.8.8 and 3.9.16 (#168). On Windows Maven keeps the names in upper
// case.
func TestRelocationMavenEnvironment(t *testing.T) {
	isolateMaven(t)
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("version", "fromenv")
	t.Setenv("groupId", "fromenv")
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		pomPath("ver", "1"):  pom("ver", "1", "", "", "new-${version}"),
		pomPath("pver", "1"): pom("pver", "1", "", "", "new-${project.version}"),
		pomPath("art", "1"):  pom("art", "1", "", "", "new-${artifactId}"),
	})
	a := model.Repository{ID: "a", URL: fileURL(root)}
	shadowed := runtime.GOOS != "windows"
	for _, tc := range []struct {
		tool, version, artifact string
		want                    string // "" when unresolved
	}{
		{"maven", "3.8.8", "ver", map[bool]string{true: "", false: "1"}[shadowed]},
		{"maven", "3.9.16", "ver", map[bool]string{true: "", false: "1"}[shadowed]},
		{"maven", "", "ver", map[bool]string{true: "", false: "1"}[shadowed]},
		{"maven", "3.10.3", "ver", "1"},
		{"maven", "4.0.0-rc-7", "ver", "1"},
		{"maven", "3.9.16", "pver", "1"},
		{"maven", "3.9.16", "art", "art"},
		{"gradle", "", "ver", "1"},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, ProjectDir: t.TempDir()})
		var want *Relocation
		if tc.want != "" {
			want = &Relocation{"g", "new-" + tc.want, "1"}
		}
		got, err := c.Relocation(t.Context(), a, "g", tc.artifact, "1")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s %q %s: got %+v, %v; want %+v", tc.tool, tc.version, tc.artifact, got, err, want)
		}
	}
	env := mavenEnv{goos: "windows", getenv: func(k string) string { return "x" }}
	if got := mavenPOMEnv(Options{Tool: "maven"}, env); got != nil {
		t.Errorf("Windows: %v", got)
	}
	env.goos = "linux"
	if got := mavenPOMEnv(Options{Tool: "maven"}, env); len(got) != len(pomFields) {
		t.Errorf("linux: %v", got)
	}

	// A variable exported empty wins too, with its empty value, which
	// jvmup leaves unresolved (#168).
	t.Setenv("version", "")
	own := &Relocation{"g", "new-1", "1"}
	for v, want := range map[string]*Relocation{"3.8.8": nil, "3.9.16": nil, "": nil, "3.10.3": own, "4.0.0-rc-7": own} {
		if !shadowed {
			want = own
		}
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: v, ProjectDir: t.TempDir()})
		if got, err := c.Relocation(t.Context(), a, "g", "ver", "1"); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("empty version, %q: got %+v, %v; want %+v", v, got, err, want)
		}
	}
	// So does one a shell rc file exports, not one it only assigns, and one
	// an rc file may change in a way jvmup cannot tell leaves it
	// unresolved.
	if shadowed {
		unsetenv(t, "version")
		t.Setenv("MAVEN_SKIP_RC", "")
		old := mavenrcSystemFiles
		mavenrcSystemFiles = func(string) []string { return nil }
		t.Cleanup(func() { mavenrcSystemFiles = old })
		for rc, want := range map[string]*Relocation{"export version=\n": nil, "version=\n": own,
			"export version=\nunset version\n": nil, "if [ -n \"$X\" ]; then MAVEN_OPTS=-Da=1; fi\n": own} {
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".mavenrc": rc})
			t.Setenv("HOME", home)
			c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.9.16", ProjectDir: t.TempDir()})
			if got, err := c.Relocation(t.Context(), a, "g", "ver", "1"); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("~/.mavenrc %q: got %+v, %v; want %+v", rc, got, err, want)
			}
		}
		// The mvn script sources the files in one shell: a function of a
		// system rc file that ~/.mavenrc calls may export it (checked with
		// Maven 3.9.16, #178).
		sys, home := t.TempDir(), t.TempDir()
		writeFiles(t, sys, map[string]string{"mavenrc": "setver() {\n  export version=\n}\n"})
		writeFiles(t, home, map[string]string{".mavenrc": "setver\n"})
		mavenrcSystemFiles = func(string) []string { return []string{filepath.Join(sys, "mavenrc")} }
		t.Setenv("HOME", home)
		c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.9.16", ProjectDir: t.TempDir()})
		if got, err := c.Relocation(t.Context(), a, "g", "ver", "1"); err != nil || got != nil {
			t.Errorf("a function of a system rc file: got %+v, %v; want unresolved", got, err)
		}
	}

	// A -Denv.artifactId option is the environment variable for Maven
	// before 3.10, on any system.
	project := t.TempDir()
	writeFiles(t, project, map[string]string{".mvn/maven.config": "-Denv.artifactId=x\n"})
	for v, want := range map[string]*Relocation{"3.9.16": nil, "3.10.3": {"g", "new-art", "1"}} {
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: v, ProjectDir: project})
		if got, err := c.Relocation(t.Context(), a, "g", "art", "1"); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("-Denv.artifactId, %s: got %+v, %v", v, got, err)
		}
	}
}

// Bazel's maven resolver fills a dependency's POM with Maven 3.9's model
// builder and the system properties of the pin's JVM: a -Dversion or
// -Denv.version option there wins over ${version}, which jvmup leaves
// unresolved, and a -Drevision fills ${revision} (rules_jvm_external 6.1
// and 7.3 and Maven 3.9.6 and 3.9.10 read in their sources; Maven 3.9.10
// and 3.9.16 with MAVEN_OPTS do the same, #178). Maven 3.9, and the
// resolver, take the requested POM's packaging for ${packaging} over a
// property of that name; Maven 3.8, 3.10 and 4 the property (checked with
// Maven 3.8.8, 3.9.10, 3.9.16, 3.10.2, 3.10.3 and 4.0.0-rc-7, #178).
func TestRelocationPinProperties(t *testing.T) {
	isolateMaven(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "JVM_FLAGS", "_JAVA_OPTIONS", "USE_BAZEL_VERSION")
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		pomPath("ver", "1"): pom("ver", "1", "", "", "new-${version}"),
		pomPath("rev", "1"): pom("rev", "1", "", "", "new-${revision}"),
		pomPath("pk", "1"):  pom("pk", "1", "", "", "new-${packaging}", "packaging", "7.7"),
		pomPath("pkb", "1"): pom("pkb", "1", "", "bundle", "new-${packaging}", "packaging", "bundle"),
		pomPath("pk2", "1"): pom("pk2", "1", "", "", "new-${packaging}"),
	})
	a := model.Repository{ID: "a", URL: fileURL(root)}
	bazel := func(resolver string) *Client {
		return NewClient(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: resolver,
			Build: &model.BuildConfig{RulesJVMExternal: "7.3"}})
	}
	maven := func(v string) *Client {
		return NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: v, ProjectDir: t.TempDir()})
	}
	check := func(what string, c *Client, artifact, want string) {
		t.Helper()
		var w *Relocation
		if want != "" {
			w = &Relocation{"g", "new-" + want, "1"}
		}
		if got, err := c.Relocation(t.Context(), a, "g", artifact, "1"); err != nil || !reflect.DeepEqual(got, w) {
			t.Errorf("%s, %s: got %+v, %v; want %+v", what, artifact, got, err, w)
		}
	}
	check("no option", bazel("maven"), "ver", "1")
	for name, value := range map[string]string{"JAVA_TOOL_OPTIONS": "-Dversion=9", "JDK_JAVA_OPTIONS": "-Denv.version=9",
		"JVM_FLAGS": "-Dversion=9", "_JAVA_OPTIONS": "-Dversion"} {
		t.Setenv(name, value)
		check(name, bazel("maven"), "ver", "")
		check(name+", coursier", bazel("coursier"), "ver", "1")
		unsetEnv(t, name)
	}
	t.Setenv("_JAVA_OPTIONS", "-Drevision=5 -Dpackaging=9")
	check("-Drevision", bazel("maven"), "rev", "5")
	check("-Drevision, coursier", bazel("coursier"), "rev", "")
	for _, artifact := range []string{"pk", "pk2"} {
		check("-Dpackaging", bazel("maven"), artifact, "jar")
	}
	unsetEnv(t, "_JAVA_OPTIONS")
	check("packaging", bazel("maven"), "pkb", "bundle")
	for v, want := range map[string]string{"3.8.8": "7.7", "3.9.10": "jar", "3.9.16": "jar", "3.10.2": "7.7", "3.10.3": "7.7", "4.0.0-rc-7": "7.7", "": ""} {
		check("Maven "+v, maven(v), "pk", want)
		check("Maven "+v, maven(v), "pk2", "jar")
		check("Maven "+v, maven(v), "pkb", "bundle")
	}
}

// In a Maven build a POM that Maven refuses for its parent's packaging has
// no prerequisite and no Scala library: Maven uses such a library without
// its dependencies (checked with Maven 3.9.16, 3.10.3 and 4.0.0-rc-7,
// #155). sbt reads it.
func TestPrerequisiteAndScalaParentPackaging(t *testing.T) {
	isolateMaven(t)
	root := t.TempDir()
	body := func(artifact, parent string) string {
		return `<project><parent><groupId>g</groupId><artifactId>` + parent + `</artifactId><version>1</version></parent>` +
			`<groupId>g</groupId><artifactId>` + artifact + `</artifactId><version>1</version><prerequisites><maven>3.9.0</maven></prerequisites>` +
			`<dependencies><dependency><groupId>org.scala-lang</groupId><artifactId>scala3-library_3</artifactId><version>3.8.1</version></dependency></dependencies></project>`
	}
	writeFiles(t, root, map[string]string{
		pomPath("jarparent", "1"): pom("jarparent", "1", "", "jar", ""),
		pomPath("pomparent", "1"): pom("pomparent", "1", "", "pom", ""),
		pomPath("bad", "1"):       body("bad", "jarparent"),
		pomPath("good", "1"):      body("good", "pomparent"),
	})
	a := model.Repository{ID: "a", URL: fileURL(root)}
	for _, tc := range []struct {
		tool, artifact string
		read           bool
	}{
		{"maven", "bad", false},
		{"maven", "good", true},
		{"sbt", "bad", true},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: "3.10.3"})
		req, err := c.MavenPrerequisite(t.Context(), a, "g", tc.artifact, "1")
		if err != nil || (req == "3.9.0") != tc.read {
			t.Errorf("%s %s: prerequisite %q, %v", tc.tool, tc.artifact, req, err)
		}
		libs, err := c.ScalaLibrary(t.Context(), a, "g", tc.artifact, "1")
		if err != nil || (libs.Scala3Library == "3.8.1") != tc.read {
			t.Errorf("%s %s: Scala %+v, %v", tc.tool, tc.artifact, libs, err)
		}
	}
}

// java.runtime.version, java.vm.version and java.vendor.version are those
// of the JVM that ran (from its JDK's release file); the JVM keeps them
// over a -D option it starts with, and jvmup takes none for them (#155).
func TestMavenPOMPropertiesJavaVersions(t *testing.T) {
	env := mavenEnv{goos: "linux", version: "3.10.3", getenv: func(k string) string {
		return map[string]string{"MAVEN_OPTS": "-Djava.runtime.version=x -Djava.vm.version=y -Djava.vendor.version=z"}[k]
	}}
	opts := Options{Tool: "maven", ProjectDir: t.TempDir(), Build: &model.BuildConfig{MavenSystemProperties: model.JVMProperties{
		"java.runtime.version": "21.0.13.1+2-LTS", "java.vm.version": "21.0.13.1+2-LTS"}}}
	got := mavenPOMProperties(opts, env)
	if got["java.runtime.version"] != "21.0.13.1+2-LTS" || got["java.vm.version"] != "21.0.13.1+2-LTS" {
		t.Errorf("got %v", got)
	}
	if _, ok := got["java.vendor.version"]; ok {
		t.Errorf("java.vendor.version from -D: %v", got)
	}
}

// Gradle fills placeholders in a POM's parent coordinates from the POM's
// own coordinates and properties, sbt's Ivy from its properties; Maven and
// coursier ask for the parent as written (checked with Maven 3.8.8 to
// 4.0.0-rc-7, coursier 2.1.24, Gradle 9.9.4 and sbt 1.9.9, #155). A
// placeholder Gradle or Ivy cannot fill leaves no parent.
func TestRelocationParentCoordinates(t *testing.T) {
	isolateMaven(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		pomPath("parent", "1"):           pom("parent", "1", "", "pom", "", "p", "from-1"),
		pomPath("parent", "${revision}"): pom("parent", "${revision}", "", "pom", "", "p", "from-literal"),
		pomPath("own", "1"):              pom("own", "1", "g:parent:${revision}", "", "new-${p}", "revision", "1"),
		pomPath("none", "1"):             pom("none", "1", "g:parent:${revision}", "", "new-${p}"),
		pomPath("pver", "1"):             pom("pver", "1", "g:parent:${project.version}", "", "new-${p}"),
		// Gradle reads mid's parent with deep's properties, which win.
		pomPath("top", "2"):  pom("top", "2", "", "pom", "", "p", "from-top"),
		pomPath("mid", "1"):  pom("mid", "1", "g:top:${gp.version}", "pom", "", "gp.version", "9"),
		pomPath("deep", "1"): pom("deep", "1", "g:mid:1", "", "new-${p}", "gp.version", "2"),
		// A parent Ivy cannot fill gives no ${parent.version}.
		pomPath("ivyalias", "1"): pom("ivyalias", "1", "g:parent:${project.version}", "", "new-${parent.version}"),
	})
	a := model.Repository{ID: "a", URL: fileURL(root)}
	for _, tc := range []struct {
		tool, artifact, want string // "" when unresolved
	}{
		{"gradle", "own", "from-1"},
		{"gradle", "none", ""},
		{"gradle", "pver", "from-1"},
		{"gradle", "deep", "from-top"},
		{"bazel, gradle", "deep", "from-top"},
		{"maven", "deep", ""},
		{"maven", "own", "from-literal"},
		{"maven", "none", "from-literal"},
		{"sbt", "own", "from-literal"},
		// sbt's Ivy fills them from the POM's own properties only.
		{"sbt, Ivy", "own", "from-1"},
		{"sbt, Ivy", "none", ""},
		{"sbt, Ivy", "pver", ""},
		{"sbt, Ivy", "ivyalias", ""},
	} {
		tool, repo, resolver := tc.tool, a, ""
		if rest, ok := strings.CutSuffix(tool, ", Ivy"); ok {
			tool, repo.Client = rest, model.ClientIvy
		}
		if rest, ok := strings.CutSuffix(tool, ", gradle"); ok {
			tool, resolver = rest, "gradle"
		}
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: tool, ToolVersion: "3.10.3", ProjectDir: t.TempDir(), BazelResolver: resolver})
		var want *Relocation
		if tc.want != "" {
			want = &Relocation{"g", "new-" + tc.want, "1"}
		}
		got, err := c.Relocation(t.Context(), repo, "g", tc.artifact, "1")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s: got %+v, %v; want %+v", tc.tool, tc.artifact, got, err, want)
		}
	}
}
