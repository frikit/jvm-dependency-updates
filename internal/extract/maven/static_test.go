package maven

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// writePOMs writes files named with forward slashes under root.
func writePOMs(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, content, 0o600)
	}
}

// rowsOf lists a module's dependencies as "group:artifact:version:kind:scope",
// with " managed by X" and " (reason)" when set.
func rowsOf(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		s := strings.Join([]string{d.Group, d.Artifact, d.Version, d.Kind, d.Scope}, ":")
		if d.ManagedBy != "" {
			s += " managed by " + d.ManagedBy
		}
		if d.UncheckedReason != "" {
			s += " (" + d.UncheckedReason + ")"
		}
		out = append(out, s)
	}
	return out
}

var central = model.Repository{ID: "central", URL: "https://repo.maven.apache.org/maven2"}

// testSession is a session that reads nothing of the machine running the
// test: no settings files, MAVEN_ARGS or MAVEN_OPTS, an empty local
// repository, and Maven 3.10.3 on Java 21 and Linux. change adjusts it.
func testSession(t *testing.T, root string, change ...func(*sessionEnv)) *session {
	t.Helper()
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_OPTS", "")
	env := sessionEnv{home: t.TempDir(), goos: "linux", goarch: "amd64",
		runtime: &mavenRuntime{version: "3.10.3", javaVersion: "21.0.5", osName: "linux", osVersion: "6.8.0", osArch: "amd64"}}
	for _, c := range change {
		c(&env)
	}
	return newSession(root, "", env)
}

// The reproduction of the issue: a parent POM in a repository Maven cannot
// reach. The parent and the dependency with a version are still reported.
func TestStaticProjectWithUnreachableParent(t *testing.T) {
	root := t.TempDir()
	writePOMs(t, root, map[string]string{"pom.xml": `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <parent>
    <groupId>com.example</groupId>
    <artifactId>example-parent</artifactId>
    <version>1.0.0</version>
    <relativePath/>
  </parent>
  <artifactId>app</artifactId>
  <repositories>
    <repository><id>example</id><url>https://repo.example.invalid/maven/</url></repository>
  </repositories>
  <dependencies>
    <dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.4</version><scope>test</scope></dependency>
  </dependencies>
</project>
`})
	p, err := staticProject(root, testSession(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if p.Tool != "maven" || p.Root != root || p.SchemaVersion != model.SchemaVersion || len(p.Modules) != 1 {
		t.Fatalf("project %+v", p)
	}
	m := p.Modules[0]
	want := []string{"com.example:example-parent:1.0.0:bom:parent", "org.junit.jupiter:junit-jupiter:5.11.4:library:test"}
	if got := rowsOf(m); !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
	if m.Name != "app" || !slices.Equal(m.Repositories, []model.Repository{{ID: "example", URL: "https://repo.example.invalid/maven/"}, central}) ||
		!slices.Equal(m.PluginRepositories, []model.Repository{central}) {
		t.Errorf("module %+v", m)
	}
	if d := m.Dependencies[1]; d.Source == nil || d.Source.File != filepath.Join(root, "pom.xml") || d.Source.Line != 15 {
		t.Errorf("source %+v", d.Source)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "parent POMs that are neither on disk nor in the local repository (com.example:example-parent:1.0.0)") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

// A reactor whose root has an unreachable parent: the modules, their parents
// on disk, properties, dependency and plugin management and profiles active
// by default are read; nothing is guessed.
func TestStaticProjectMultiModule(t *testing.T) {
	root := t.TempDir()
	writePOMs(t, root, map[string]string{
		"pom.xml": `<project>
  <parent><groupId>corp</groupId><artifactId>corp-parent</artifactId><version>7</version></parent>
  <groupId>demo</groupId><artifactId>root</artifactId><version>1.0-SNAPSHOT</version><packaging>pom</packaging>
  <modules><module>core</module><module>tools/app/pom.xml</module><module>missing</module></modules>
  <properties>
    <guava.version>${guava.base}-jre</guava.version><guava.base>33.0</guava.base>
    <plugin.version>3.11.0</plugin.version><managed.version>1.0</managed.version>
  </properties>
  <repositories><repository><id>corp</id><url>https://repo.corp.invalid/m2/</url></repository></repositories>
  <dependencyManagement><dependencies>
    <dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId><version>${guava.version}</version></dependency>
    <dependency><groupId>demo.lib</groupId><artifactId>overridden</artifactId><version>${managed.version}</version></dependency>
    <dependency><groupId>org.junit</groupId><artifactId>junit-bom</artifactId><version>5.11.4</version><type>pom</type><scope>import</scope></dependency>
  </dependencies></dependencyManagement>
  <build><pluginManagement><plugins>
    <plugin><artifactId>maven-compiler-plugin</artifactId><version>${plugin.version}</version></plugin>
  </plugins></pluginManagement></build>
  <profiles>
    <profile><id>default</id><activation><activeByDefault>true</activeByDefault></activation>
      <modules><module>extra</module></modules>
      <dependencies><dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.9</version></dependency></dependencies>
    </profile>
    <profile><id>ci</id><activation><property><name>ci</name></property></activation>
      <modules><module>skipped</module></modules>
      <dependencies><dependency><groupId>org.inactive</groupId><artifactId>inactive</artifactId><version>1</version></dependency></dependencies>
    </profile>
  </profiles>
</project>`,
		"core/pom.xml": `<project>
  <parent><groupId>demo</groupId><artifactId>root</artifactId><version>1.0-SNAPSHOT</version></parent>
  <artifactId>core</artifactId>
  <properties><managed.version>2.0</managed.version></properties>
  <dependencies>
    <dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId></dependency>
    <dependency><groupId>demo.lib</groupId><artifactId>overridden</artifactId></dependency>
    <dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><scope>test</scope></dependency>
    <dependency><groupId>org.unknown</groupId><artifactId>lib</artifactId><version>${undefined.version}</version></dependency>
    <dependency><groupId>demo</groupId><artifactId>app</artifactId><version>${project.version}</version></dependency>
  </dependencies>
  <build><plugins>
    <plugin><groupId>org.apache.maven.plugins</groupId><artifactId>maven-compiler-plugin</artifactId>
      <dependencies><dependency><groupId>org.ow2.asm</groupId><artifactId>asm</artifactId><version>9.7</version></dependency></dependencies>
      <configuration><annotationProcessorPaths>
        <path><groupId>org.projectlombok</groupId><artifactId>lombok</artifactId><version>1.18.34</version></path>
        <path><groupId>com.google.guava</groupId><artifactId>guava</artifactId></path>
      </annotationProcessorPaths></configuration>
    </plugin>
    <plugin><artifactId>maven-surefire-plugin</artifactId></plugin>
  </plugins></build>
</project>`,
		"tools/app/pom.xml": `<project>
  <parent><groupId>demo</groupId><artifactId>root</artifactId><version>1.0-SNAPSHOT</version><relativePath>../..</relativePath></parent>
  <artifactId>app</artifactId>
  <repositories><repository><id>corp</id><url>https://mirror.corp.invalid/m2/</url></repository></repositories>
  <dependencies><dependency><groupId>demo</groupId><artifactId>core</artifactId><version>${project.version}</version></dependency></dependencies>
</project>`,
		"extra/pom.xml": `<project>
  <parent><groupId>demo</groupId><artifactId>root</artifactId><version>1.0-SNAPSHOT</version></parent>
  <artifactId>extra</artifactId>
</project>`,
		"skipped/pom.xml": `<project><groupId>demo</groupId><artifactId>skipped</artifactId><version>1</version></project>`,
	})
	p, err := staticProject(root, testSession(t, root))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	modules := map[string]model.Module{}
	for _, m := range p.Modules {
		names = append(names, m.Name)
		modules[m.Name] = m
	}
	if !slices.Equal(names, []string{"root", "core", "app", "extra"}) {
		t.Fatalf("modules %q", names)
	}
	for name, want := range map[string][]string{
		"root": {
			"corp:corp-parent:7:bom:parent",
			"com.google.guava:guava:33.0-jre:library:compile managed by property guava.version",
			"demo.lib:overridden:1.0:library:compile managed by property managed.version",
			"org.junit:junit-bom:5.11.4:bom:import",
			"org.apache.maven.plugins:maven-compiler-plugin:3.11.0:plugin: managed by property plugin.version",
			"org.slf4j:slf4j-api:2.0.9:library:compile",
		},
		"core": {
			"com.google.guava:guava:33.0-jre:library:compile managed by dependencyManagement",
			// The child's property wins in the parent's management, as in Maven.
			"demo.lib:overridden:2.0:library:compile managed by dependencyManagement",
			// Managed by the imported BOM, which jvmup cannot read.
			"org.junit.jupiter:junit-jupiter::library:test (" + noVersion + ")",
			"org.unknown:lib:${undefined.version}:library:compile managed by property undefined.version (unresolved Maven property)",
			"org.apache.maven.plugins:maven-compiler-plugin:3.11.0:plugin: managed by pluginManagement",
			"org.ow2.asm:asm:9.7:build:maven-compiler-plugin",
			"org.projectlombok:lombok:1.18.34:library:annotationProcessor",
			"com.google.guava:guava:33.0-jre:library:annotationProcessor managed by dependencyManagement",
			"org.apache.maven.plugins:maven-surefire-plugin::plugin: (" + noVersion + ")",
		},
		// What a module inherits is reported where it is declared, as with
		// the effective POM.
		"app":   nil,
		"extra": nil,
	} {
		got := rowsOf(modules[name])
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s rows\n got %q\nwant %q", name, got, want)
		}
	}
	corp := model.Repository{ID: "corp", URL: "https://repo.corp.invalid/m2/"}
	if got := modules["core"].Repositories; !slices.Equal(got, []model.Repository{corp, central}) {
		t.Errorf("core repositories %+v", got)
	}
	// A child's repository replaces the inherited one with the same id.
	if got := modules["app"].Repositories; !slices.Equal(got, []model.Repository{{ID: "corp", URL: "https://mirror.corp.invalid/m2/"}, central}) {
		t.Errorf("app repositories %+v", got)
	}
	if len(p.Warnings) != 2 || !strings.Contains(p.Warnings[0], "(corp:corp-parent:7)") ||
		!strings.HasPrefix(p.Warnings[1], "missing/pom.xml: ") || !strings.HasSuffix(p.Warnings[1], "; skipped") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

// Parents found through relativePath only when their coordinates match;
// a POM that names itself as parent does not loop.
func TestStaticProjectParents(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   map[string]string
		version string
		missing string
	}{
		{
			name: "parent in another folder",
			files: map[string]string{
				"pom.xml":            `<project><parent><groupId>g</groupId><artifactId>p</artifactId><version>1</version><relativePath>parent/pom.xml</relativePath></parent><artifactId>a</artifactId><dependencies><dependency><groupId>x</groupId><artifactId>y</artifactId><version>${v}</version></dependency></dependencies></project>`,
				"parent/pom.xml":     `<project><parent><groupId>g</groupId><artifactId>top</artifactId><version>9</version><relativePath/></parent><artifactId>p</artifactId><version>1</version><properties><v>2.5</v></properties></project>`,
				"parent/ignored.xml": `not xml`,
			},
			version: "2.5", missing: "g:top:9",
		},
		{
			// Maven interpolates after inheritance: the child's version and
			// properties win in the parent's properties.
			name: "inherited properties expand in the child",
			files: map[string]string{
				"pom.xml":        `<project><parent><groupId>g</groupId><artifactId>p</artifactId><version>1</version><relativePath>parent</relativePath></parent><artifactId>a</artifactId><version>5</version><properties><b>2</b></properties><dependencies><dependency><groupId>x</groupId><artifactId>y</artifactId><version>${v}</version></dependency></dependencies></project>`,
				"parent/pom.xml": `<project><groupId>g</groupId><artifactId>p</artifactId><version>1</version><properties><v>${b}-jre-${project.version}</v><b>1</b></properties></project>`,
			},
			version: "2-jre-5", missing: "",
		},
		{
			name: "coordinates do not match",
			files: map[string]string{
				"pom.xml":        `<project><parent><groupId>g</groupId><artifactId>p</artifactId><version>2</version><relativePath>parent</relativePath></parent><artifactId>a</artifactId><dependencies><dependency><groupId>x</groupId><artifactId>y</artifactId><version>${v}</version></dependency></dependencies></project>`,
				"parent/pom.xml": `<project><groupId>g</groupId><artifactId>p</artifactId><version>1</version><properties><v>2.5</v></properties></project>`,
			},
			version: "${v}", missing: "g:p:2",
		},
		{
			name: "itself as parent",
			files: map[string]string{
				"pom.xml": `<project><parent><groupId>g</groupId><artifactId>a</artifactId><version>1</version><relativePath>pom.xml</relativePath></parent><artifactId>a</artifactId><properties><v>3</v></properties><dependencies><dependency><groupId>x</groupId><artifactId>y</artifactId><version>${v}</version></dependency></dependencies></project>`,
			},
			version: "3", missing: "g:a:1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePOMs(t, root, tc.files)
			p, err := staticProject(root, testSession(t, root))
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for _, d := range p.Modules[0].Dependencies {
				if d.Artifact == "y" {
					got = d.Version
				}
			}
			named := strings.Contains(p.Warnings[0], "nor in the local repository ("+tc.missing+")")
			if tc.missing == "" {
				named = strings.Contains(p.Warnings[0], "Not included: plugin versions")
			}
			if got != tc.version || !named {
				t.Errorf("version %q, warnings %q", got, p.Warnings)
			}
		})
	}
}

func TestStaticProjectFails(t *testing.T) {
	for name, content := range map[string]string{
		"not XML":       "<project>",
		"no artifactId": "<project/>",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writePOMs(t, root, map[string]string{"pom.xml": content})
			if _, err := staticProject(root, testSession(t, root)); err == nil {
				t.Error("no error")
			}
		})
	}
	if _, err := staticProject(t.TempDir(), testSession(t, t.TempDir())); err == nil {
		t.Error("no pom.xml: no error")
	}
}

// When Maven fails, Extract returns what the POM files declare with
// Maven's error; when they cannot be read either, Maven's error alone.
func TestExtractFallsBackToPOMFiles(t *testing.T) {
	for _, skip := range []bool{false, true} {
		root, command, runs := fakeMavenBuild(t, nil)
		writeFile(t, filepath.Join(root, "pom.xml"), `<project><parent><groupId>corp</groupId><artifactId>parent</artifactId><version>1</version></parent>
<artifactId>app</artifactId><dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></dependency></dependencies></project>`, 0o600)
		t.Setenv("JVMUP_FAKE_FAIL", parentOutput)
		t.Setenv("MAVEN_ARGS", "-q -Dx=1 --quiet")
		_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: skip})
		var partial *extract.PartialError
		if !errors.As(err, &partial) {
			t.Fatalf("error %v", err)
		}
		if !strings.HasPrefix(err.Error(), "Maven effective-pom in "+root+" failed: Non-resolvable parent POM") || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error:\n%s", err)
		}
		p := partial.Project
		if len(p.Modules) != 1 || !slices.Contains(rowsOf(p.Modules[0]), "g:a:1.0:library:compile") {
			t.Errorf("project %+v", p)
		}
		// The lookups take the global settings of the Maven that ran (#35).
		if skip && p.Build != nil || !skip && (p.Build == nil || p.Build.MavenSettings != nil || p.Build.MavenHome != "/opt/maven") {
			t.Errorf("build %#v", p.Build)
		}
		// No effective-settings run: it would fail on the same POM. mvn -v,
		// run once before, tells the Maven version and the Java and OS
		// profiles are activated with; -q would hide it.
		if got := runs(); len(got) != 2 || !slices.Equal(got[0].Args, []string{"-v", "-B"}) || got[0].MavenArgs != "-Dx=1" {
			t.Errorf("runs %+v", got)
		}

		writeFile(t, filepath.Join(root, "pom.xml"), "<project/>", 0o600)
		_, err = (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: skip})
		if err == nil || errors.As(err, &partial) {
			t.Errorf("unreadable POM: %v", err)
		}
	}
}

// repoFile is the path of a POM in a local repository, written with
// forward slashes for writePOMs.
func repoFile(group, artifact, version string) string {
	return strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + artifact + "-" + version + ".pom"
}

// The issue's reproduction: the parent cannot be read, but ${revision}
// comes from .mvn/maven.config and junit-bom from the local repository
// manages junit-jupiter's version.
func TestStaticProjectRevisionAndLocalBOM(t *testing.T) {
	root := t.TempDir()
	repo := t.TempDir()
	writePOMs(t, root, map[string]string{
		".mvn/maven.config": "-Drevision=1.0.0\n-Dmaven.repo.local=" + repo + "\n",
		"pom.xml": `<project>
  <modelVersion>4.0.0</modelVersion>
  <parent><groupId>com.example</groupId><artifactId>unreachable-parent</artifactId><version>1</version><relativePath/></parent>
  <artifactId>app</artifactId>
  <version>${revision}</version>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.junit</groupId><artifactId>junit-bom</artifactId><version>5.11.4</version><type>pom</type><scope>import</scope></dependency>
  </dependencies></dependencyManagement>
  <dependencies>
    <dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><scope>test</scope></dependency>
    <dependency><groupId>demo</groupId><artifactId>tools</artifactId><version>${revision}</version></dependency>
  </dependencies>
</project>`,
	})
	writePOMs(t, repo, map[string]string{repoFile("org.junit", "junit-bom", "5.11.4"): `<project><modelVersion>4.0.0</modelVersion>
<groupId>org.junit</groupId><artifactId>junit-bom</artifactId><version>5.11.4</version><packaging>pom</packaging>
<dependencyManagement><dependencies>
<dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.4</version></dependency>
</dependencies></dependencyManagement></project>`})
	p, err := staticProject(root, testSession(t, root))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"com.example:unreachable-parent:1:bom:parent",
		"org.junit.jupiter:junit-jupiter:5.11.4:library:test managed by dependencyManagement",
		"demo:tools:1.0.0:library:compile managed by property revision",
		"org.junit:junit-bom:5.11.4:bom:import",
	}
	if got := rowsOf(p.Modules[0]); !slices.Equal(got, want) {
		t.Errorf("rows\n got %q\nwant %q", got, want)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "(com.example:unreachable-parent:1)") || strings.Contains(p.Warnings[0], "imported BOMs") ||
		p.ToolVersion != "3.10.3" {
		t.Errorf("warnings %q, tool version %q", p.Warnings, p.ToolVersion)
	}
}

// Imported BOMs, as Maven imports them: from the build (built as a
// project) or the local repository (with its parents and their profiles,
// restricted properties and nested imports); the POMs' own management
// wins, then the first BOM; a parent's imports reach its children.
func TestStaticProjectBOMs(t *testing.T) {
	root := t.TempDir()
	repo := t.TempDir()
	writePOMs(t, root, map[string]string{
		"pom.xml": `<project><groupId>demo</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging>
<modules><module>bom</module><module>app</module></modules>
<dependencyManagement><dependencies>
  <dependency><groupId>corp</groupId><artifactId>corp-bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency>
  <dependency><groupId>corp</groupId><artifactId>absent-bom</artifactId><version>2</version><type>pom</type><scope>import</scope></dependency>
  <dependency><groupId>corp</groupId><artifactId>unresolved-bom</artifactId><version>${nothing}</version><type>pom</type><scope>import</scope></dependency>
  <dependency><groupId>corp</groupId><artifactId>not-a-pom</artifactId><version>1</version><scope>import</scope></dependency>
</dependencies></dependencyManagement>
</project>`,
		"bom/pom.xml": `<project><parent><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></parent><artifactId>bom</artifactId><packaging>pom</packaging>
<properties><own.version>4</own.version></properties>
<dependencyManagement><dependencies>
  <dependency><groupId>x</groupId><artifactId>reactor-managed</artifactId><version>${own.version}</version></dependency>
  <dependency><groupId>x</groupId><artifactId>both</artifactId><version>reactor</version></dependency>
</dependencies></dependencyManagement></project>`,
		"app/pom.xml": `<project><parent><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></parent><artifactId>app</artifactId>
<properties><home.version>app</home.version></properties>
<dependencyManagement><dependencies>
  <dependency><groupId>demo</groupId><artifactId>bom</artifactId><version>${project.version}</version><type>pom</type><scope>import</scope></dependency>
  <dependency><groupId>x</groupId><artifactId>own</artifactId><version>own</version></dependency>
</dependencies></dependencyManagement>
<dependencies>
  <dependency><groupId>x</groupId><artifactId>reactor-managed</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>both</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>own</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>from-bom-parent</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>nested</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>jdk</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>home</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>revision</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>file</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>user</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>cli</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>cycle</artifactId></dependency>
  <dependency><groupId>x</groupId><artifactId>unknown</artifactId></dependency>
</dependencies></project>`,
	})
	writePOMs(t, repo, map[string]string{
		repoFile("corp", "corp-parent", "1"): `<project><groupId>corp</groupId><artifactId>corp-parent</artifactId><version>1</version><packaging>pom</packaging>
<properties><lib.version>3.1</lib.version></properties>
<dependencyManagement><dependencies><dependency><groupId>x</groupId><artifactId>from-bom-parent</artifactId><version>${lib.version}</version></dependency></dependencies></dependencyManagement>
<profiles>
  <profile><id>jdk</id><activation><jdk>[17,)</jdk></activation><properties><jdk.version>17+</jdk.version></properties></profile>
  <profile><id>file</id><activation><file><missing>nothing</missing></file></activation>
    <dependencyManagement><dependencies><dependency><groupId>x</groupId><artifactId>file</artifactId><version>1</version></dependency></dependencies></dependencyManagement></profile>
  <profile><id>user</id><activation><property><name>only.user</name></property></activation>
    <dependencyManagement><dependencies><dependency><groupId>x</groupId><artifactId>user</artifactId><version>1</version></dependency></dependencies></dependencyManagement></profile>
  <profile><id>cli</id><activation><property><name>cli.flag</name></property></activation>
    <dependencyManagement><dependencies><dependency><groupId>x</groupId><artifactId>cli</artifactId><version>1</version></dependency></dependencies></dependencyManagement></profile>
</profiles></project>`,
		repoFile("corp", "corp-bom", "1"): `<project><parent><groupId>corp</groupId><artifactId>corp-parent</artifactId><version>1</version></parent><artifactId>corp-bom</artifactId><packaging>pom</packaging>
<dependencyManagement><dependencies>
  <dependency><groupId>x</groupId><artifactId>both</artifactId><version>repository</version></dependency>
  <dependency><groupId>x</groupId><artifactId>own</artifactId><version>bom</version></dependency>
  <dependency><groupId>x</groupId><artifactId>jdk</artifactId><version>${jdk.version}</version></dependency>
  <dependency><groupId>x</groupId><artifactId>home</artifactId><version>${home.version}</version></dependency>
  <dependency><groupId>x</groupId><artifactId>revision</artifactId><version>${revision}</version></dependency>
  <dependency><groupId>corp</groupId><artifactId>nested-bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency>
</dependencies></dependencyManagement></project>`,
		repoFile("corp", "nested-bom", "1"): `<project><groupId>corp</groupId><artifactId>nested-bom</artifactId><version>1</version><packaging>pom</packaging>
<dependencyManagement><dependencies>
  <dependency><groupId>x</groupId><artifactId>nested</artifactId><version>7</version></dependency>
  <dependency><groupId>x</groupId><artifactId>from-bom-parent</artifactId><version>0.1</version></dependency>
  <dependency><groupId>corp</groupId><artifactId>corp-bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency>
  <dependency><groupId>corp</groupId><artifactId>cycle-bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency>
</dependencies></dependencyManagement></project>`,
		repoFile("corp", "cycle-bom", "1"): `<project><groupId>corp</groupId><artifactId>cycle-bom</artifactId><version>1</version>
<dependencyManagement><dependencies>
  <dependency><groupId>x</groupId><artifactId>cycle</artifactId><version>c</version></dependency>
  <dependency><groupId>corp</groupId><artifactId>nested-bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency>
</dependencies></dependencyManagement></project>`,
	})
	writePOMs(t, root, map[string]string{
		".mvn/maven.config": "-Dmaven.repo.local=" + repo + "\n-Drevision=9.9\n-Dhome.version=user\n-Dcli.flag=1\n",
		"settings.xml": `<settings><profiles><profile><id>sp</id><properties><only.user>1</only.user></properties></profile></profiles>
<activeProfiles><activeProfile>sp</activeProfile></activeProfiles></settings>`,
	})
	s := testSession(t, root, func(e *sessionEnv) {
		e.environ = []string{"home.version=env"}
		e.settingsFiles = []string{filepath.Join(root, "settings.xml")}
	})
	p, err := staticProject(root, s)
	if err != nil {
		t.Fatal(err)
	}
	app := p.Modules[2]
	want := []string{
		"x:reactor-managed:4:library:compile managed by dependencyManagement",
		"x:both:reactor:library:compile managed by dependencyManagement",
		"x:own:own:library:compile managed by dependencyManagement",
		"x:from-bom-parent:3.1:library:compile managed by dependencyManagement",
		"x:nested:7:library:compile managed by dependencyManagement",
		"x:jdk:17+:library:compile managed by dependencyManagement",
		// A repository POM takes no user property but the CI-friendly ones,
		// and no environment.
		"x:home:${home.version}:library:compile managed by dependencyManagement (unresolved Maven property)",
		"x:revision:9.9:library:compile managed by dependencyManagement",
		// Nor file activation, nor settings profile properties for
		// activation; -D, a system property too, activates (checked with
		// Maven 3.10.3).
		"x:file::library:compile (" + noVersion + ")",
		"x:user::library:compile (" + noVersion + ")",
		"x:cli:1:library:compile managed by dependencyManagement",
		"x:cycle:c:library:compile managed by dependencyManagement",
		"x:unknown::library:compile (" + noVersion + ")",
		// The POM's own managed entry is a row; the BOM from the build is a
		// module of it, so it is not.
		"x:own:own:library:compile",
	}
	if got := rowsOf(app); !slices.Equal(got, want) {
		t.Errorf("app rows\n got %q\nwant %q", got, want)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "imported BOMs that are neither in the build nor in the local repository (corp:absent-bom:2)") ||
		strings.Contains(p.Warnings[0], "parent POMs") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

// Properties come from the POMs, the user properties (which win), the
// system properties (which lose) and the environment; profiles are
// activated as Maven activates them, per POM, with the project's
// directory also for its parents' file activation; settings profiles add
// properties and repositories.
func TestStaticProjectSession(t *testing.T) {
	root := t.TempDir()
	writePOMs(t, root, map[string]string{
		".mvn/maven.config": "-Pexplicit\n-Duser.wins=user\n",
		"pom.xml": `<project><groupId>demo</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging>
<modules><module>child</module></modules>
<repositories><repository><id>same</id><url>https://pom.example/</url></repository></repositories>
<properties><user.wins>model</user.wins><model.wins>model</model.wins><src.version>no-src</src.version></properties>
<profiles>
  <profile><id>def</id><activation><activeByDefault>true</activeByDefault></activation>
    <dependencies><dependency><groupId>p</groupId><artifactId>default</artifactId><version>1</version></dependency></dependencies></profile>
  <profile><id>explicit</id><modules><module>extra</module></modules>
    <repositories><repository><id>same</id><url>https://profile.example/</url></repository></repositories>
    <dependencies><dependency><groupId>p</groupId><artifactId>explicit</artifactId><version>1</version></dependency></dependencies></profile>
  <profile><id>src</id><activation><file><exists>${basedir}/src/main/java</exists></file></activation>
    <properties><src.version>has-src</src.version></properties></profile>
</profiles></project>`,
		"child/pom.xml": `<project><parent><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></parent><artifactId>child</artifactId>
<dependencies><dependency><groupId>p</groupId><artifactId>versions</artifactId><version>${user.wins}-${model.wins}-${src.version}-${env.JVMUP_E}-${JVMUP_E}-${settings.prop}</version></dependency></dependencies>
<profiles>
  <profile><id>def</id><activation><activeByDefault>true</activeByDefault></activation>
    <dependencies><dependency><groupId>p</groupId><artifactId>child-default</artifactId><version>1</version></dependency></dependencies></profile>
</profiles></project>`,
		"child/src/main/java/A.java": "",
		"extra/pom.xml":              `<project><groupId>demo</groupId><artifactId>extra</artifactId><version>1</version></project>`,
		"settings.xml": `<settings><profiles><profile><id>sp</id><properties><settings.prop>sp</settings.prop></properties>
<repositories><repository><id>sp</id><url>https://settings.example/</url></repository></repositories></profile></profiles>
<activeProfiles><activeProfile>sp</activeProfile></activeProfiles></settings>`,
	})
	s := testSession(t, root, func(e *sessionEnv) {
		e.environ = []string{"JVMUP_E=e"}
		e.settingsFiles = []string{filepath.Join(root, "settings.xml")}
	})
	s.system["model.wins"] = "system"
	p, err := staticProject(root, s)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	if !slices.Equal(names, []string{"root", "child", "extra"}) {
		t.Fatalf("modules %q", names)
	}
	if got := rowsOf(p.Modules[0]); !slices.Equal(got, []string{"p:explicit:1:library:compile"}) {
		t.Errorf("root rows %q", got)
	}
	// The child's default profile is on: the parent's active profiles do
	// not count. The parent's file profile sees the child's directory.
	want := []string{"p:versions:user-model-has-src-e-e-sp:library:compile", "p:child-default:1:library:compile"}
	if got := rowsOf(p.Modules[1]); !slices.Equal(got, want) {
		t.Errorf("child rows %q", got)
	}
	repos := []model.Repository{{ID: "sp", URL: "https://settings.example/"}, {ID: "same", URL: "https://profile.example/"}, central}
	if got := p.Modules[1].Repositories; !slices.Equal(got, repos) {
		t.Errorf("child repositories %+v", got)
	}
}

// When Maven cannot start, the warning says so; the Java version for
// profile activation then comes from JAVA_HOME, and a profile that needs
// an unknown fact is reported as not evaluated.
func TestStaticProjectMavenNotStarted(t *testing.T) {
	root := t.TempDir()
	writePOMs(t, root, map[string]string{"pom.xml": `<project><groupId>demo</groupId><artifactId>app</artifactId><version>1</version>
<profiles><profile><id>j21</id><activation><jdk>21</jdk></activation>
<dependencies><dependency><groupId>p</groupId><artifactId>j21</artifactId><version>1</version></dependency></dependencies></profile>
<profile><id>osv</id><activation><os><version>1</version></os></activation></profile></profiles></project>`})
	p, err := staticProject(root, testSession(t, root, func(e *sessionEnv) { e.runtime = nil }))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 3 || !strings.HasPrefix(p.Warnings[0], "Maven could not be started, so jvmup read the POM files itself") ||
		p.Warnings[1] != "profile j21 in pom.xml not evaluated: its <jdk> activation needs the Java version Maven runs on, which jvmup could not learn; it is taken as inactive" ||
		!strings.HasPrefix(p.Warnings[2], "profile osv in pom.xml not evaluated: its <os> activation needs os.version") || p.ToolVersion != "" {
		t.Errorf("warnings %q, tool version %q", p.Warnings, p.ToolVersion)
	}
}

// Maven 3.9 and later make a project's packaging a user property, unless
// -D sets one, for profile activation (its own, its parents' and the
// settings.xml profiles); Maven 3.9 and 3.10 also take it for ${packaging}
// over a property of that name; Maven 3.8 does neither. With the version
// not known such a profile is not evaluated and ${packaging} stays
// unresolved (checked with mvn dependency:tree on Maven 3.8.8, 3.9.10,
// 3.9.16, 3.10.2, 3.10.3 and 4.0.0-rc-7, #178).
func TestStaticProjectPackaging(t *testing.T) {
	root := t.TempDir()
	activation := func(packaging string) string {
		return `<activation><property><name>packaging</name><value>` + packaging + `</value></property></activation>`
	}
	writePOMs(t, root, map[string]string{
		"pom.xml": `<project><groupId>demo</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging>
<modules><module>child</module></modules><properties><sv>1.0</sv><pv>off</pv></properties>
<profiles><profile><id>pk-parent</id>` + activation("jar") + `<properties><pv>on</pv></properties></profile>
<profile><id>pk-parent-pom</id>` + activation("pom") + `
<dependencies><dependency><groupId>p</groupId><artifactId>marker-pom</artifactId><version>1</version></dependency></dependencies></profile></profiles></project>`,
		"child/pom.xml": `<project><parent><groupId>demo</groupId><artifactId>root</artifactId><version>1</version></parent><artifactId>child</artifactId>
<properties><packaging>7.7</packaging></properties>
<dependencies><dependency><groupId>p</groupId><artifactId>t-pk</artifactId><version>${packaging}</version></dependency>
<dependency><groupId>p</groupId><artifactId>t-sv</artifactId><version>${sv}</version></dependency>
<dependency><groupId>p</groupId><artifactId>t-pv</artifactId><version>${pv}</version></dependency></dependencies>
<profiles><profile><id>pk-own</id>` + activation("jar") + `
<dependencies><dependency><groupId>p</groupId><artifactId>marker-own</artifactId><version>1</version></dependency></dependencies></profile></profiles></project>`,
		"settings.xml": `<settings><profiles><profile><id>s-pk</id>` + activation("jar") + `<properties><sv>9.9</sv></properties></profile></profiles></settings>`,
	})
	rows := func(m model.Module) []string {
		got := rowsOf(m)
		slices.Sort(got)
		return got
	}
	row := func(artifact, version string) string {
		r := "p:" + artifact + ":" + version + ":library:compile"
		if artifact != "marker-own" && artifact != "marker-pom" {
			r += " managed by property " + strings.TrimPrefix(artifact, "t-")
			if artifact == "t-pk" {
				r = strings.Replace(r, "property pk", "property packaging", 1)
			}
		}
		return r
	}
	marker := []string{row("marker-pom", "1")}
	for _, tc := range []struct {
		maven, define string
		root, child   []string
		notes         []string
	}{
		{maven: "3.8.8", child: []string{row("t-pk", "7.7"), row("t-pv", "off"), row("t-sv", "1.0")}},
		{maven: "3.9.16", root: marker, child: []string{row("marker-own", "1"), row("t-pk", "jar"), row("t-pv", "on"), row("t-sv", "9.9")}},
		{maven: "3.10.3", root: marker, child: []string{row("marker-own", "1"), row("t-pk", "jar"), row("t-pv", "on"), row("t-sv", "9.9")}},
		{maven: "4.0.0-rc-7", root: marker, child: []string{row("marker-own", "1"), row("t-pk", "7.7"), row("t-pv", "on"), row("t-sv", "9.9")}},
		{maven: "3.9.16", define: "pom", root: marker, child: []string{row("t-pk", "pom"), row("t-pv", "off"), row("t-sv", "1.0")}},
		{maven: "3.8.8", define: "pom", root: marker, child: []string{row("t-pk", "pom"), row("t-pv", "off"), row("t-sv", "1.0")}},
		{maven: "", child: []string{row("t-pk", "${packaging}") + " (unresolved Maven property)", row("t-pv", "off"), row("t-sv", "1.0")},
			notes: []string{"profile s-pk in settings.xml", "profile pk-parent-pom in pom.xml", "profile pk-own in child/pom.xml", "profile pk-parent in pom.xml"}},
		{maven: "", define: "pom", root: marker, child: []string{row("t-pk", "pom"), row("t-pv", "off"), row("t-sv", "1.0")}},
	} {
		name := tc.maven + " -Dpackaging=" + tc.define
		files := map[string]string{".mvn/maven.config": ""}
		if tc.define != "" {
			files[".mvn/maven.config"] = "-Dpackaging=" + tc.define + "\n"
		}
		writePOMs(t, root, files)
		s := testSession(t, root, func(e *sessionEnv) {
			e.runtime.version = tc.maven
			e.settingsFiles = []string{filepath.Join(root, "settings.xml")}
		})
		p, err := staticProject(root, s)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Modules) != 2 {
			t.Fatalf("%s: modules %+v", name, p.Modules)
		}
		if got := rows(p.Modules[0]); !slices.Equal(got, tc.root) {
			t.Errorf("%s: root rows %q, want %q", name, got, tc.root)
		}
		if got := rows(p.Modules[1]); !slices.Equal(got, tc.child) {
			t.Errorf("%s: child rows %q, want %q", name, got, tc.child)
		}
		var notes []string
		for _, w := range p.Warnings {
			if strings.Contains(w, "on packaging depends on the Maven version") {
				notes = append(notes, w[:strings.Index(w, " not evaluated")])
			}
		}
		slices.Sort(notes)
		want := slices.Clone(tc.notes)
		slices.Sort(want)
		if !slices.Equal(notes, want) {
			t.Errorf("%s: notes %q, want %q (warnings %q)", name, notes, want, p.Warnings)
		}
	}
}

// A packaging property of an active settings.xml profile: Maven 3.8 and 4
// activate a project's profiles with it, Maven 3.9 and 3.10 with the
// project's packaging. With the version not known both profiles are not
// evaluated (checked with mvn dependency:tree on Maven 3.8.8, 3.9.16,
// 3.10.3 and 4.0.0-rc-7, #178). ${packaging} follows the rule checked
// without settings.xml: the project's packaging with 3.9 and 3.10, the
// property otherwise.
func TestStaticProjectSettingsPackaging(t *testing.T) {
	root := t.TempDir()
	profile := func(id, packaging string) string {
		return `<profile><id>` + id + `</id><activation><property><name>packaging</name><value>` + packaging + `</value></property></activation>
<dependencies><dependency><groupId>p</groupId><artifactId>marker-` + packaging + `</artifactId><version>1</version></dependency></dependencies></profile>`
	}
	writePOMs(t, root, map[string]string{
		"pom.xml": `<project><groupId>demo</groupId><artifactId>app</artifactId><version>1</version>
<dependencies><dependency><groupId>p</groupId><artifactId>pk</artifactId><version>${packaging}</version></dependency></dependencies>
<profiles>` + profile("w", "war") + profile("j", "jar") + `</profiles></project>`,
		"settings.xml": `<settings><profiles><profile><id>s</id><properties><packaging>war</packaging></properties></profile></profiles>
<activeProfiles><activeProfile>s</activeProfile></activeProfiles></settings>`,
	})
	// ${packaging}: Maven 3.9 and 3.10 take the project's packaging over
	// the settings.xml property.
	pk := func(v string) string { return "p:pk:" + v + ":library:compile managed by property packaging" }
	for _, tc := range []struct {
		maven string
		rows  []string
		notes int
	}{
		{"3.8.8", []string{pk("war"), "p:marker-war:1:library:compile"}, 0},
		{"3.9.16", []string{pk("jar"), "p:marker-jar:1:library:compile"}, 0},
		{"3.10.3", []string{pk("jar"), "p:marker-jar:1:library:compile"}, 0},
		{"4.0.0-rc-7", []string{pk("war"), "p:marker-war:1:library:compile"}, 0},
		{"", []string{pk("${packaging}") + " (unresolved Maven property)"}, 2},
	} {
		s := testSession(t, root, func(e *sessionEnv) {
			e.runtime.version = tc.maven
			e.settingsFiles = []string{filepath.Join(root, "settings.xml")}
		})
		p, err := staticProject(root, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := rowsOf(p.Modules[0]); !slices.Equal(got, tc.rows) {
			t.Errorf("%q: rows %q, want %q", tc.maven, got, tc.rows)
		}
		notes := 0
		for _, w := range p.Warnings {
			if strings.Contains(w, "on packaging depends on the Maven version") {
				notes++
			}
		}
		if notes != tc.notes {
			t.Errorf("%q: %d notes, want %d (warnings %q)", tc.maven, notes, tc.notes, p.Warnings)
		}
	}
}
