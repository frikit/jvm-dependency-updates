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
	p, err := staticProject(root)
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
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "parent POMs that are not on disk (com.example:example-parent:1.0.0)") {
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
	p, err := staticProject(root)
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
			p, err := staticProject(root)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for _, d := range p.Modules[0].Dependencies {
				if d.Artifact == "y" {
					got = d.Version
				}
			}
			named := strings.Contains(p.Warnings[0], "not on disk ("+tc.missing+")")
			if tc.missing == "" {
				named = strings.Contains(p.Warnings[0], "not on disk, of profiles")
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
			if _, err := staticProject(root); err == nil {
				t.Error("no error")
			}
		})
	}
	if _, err := staticProject(t.TempDir()); err == nil {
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
		_, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: skip})
		var partial *extract.PartialError
		if !errors.As(err, &partial) {
			t.Fatalf("error %v", err)
		}
		if !strings.HasPrefix(err.Error(), "Maven effective-pom in "+root+" failed: Non-resolvable parent POM") || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error:\n%s", err)
		}
		p := partial.Project
		if p.Build != nil || len(p.Modules) != 1 || !slices.Contains(rowsOf(p.Modules[0]), "g:a:1.0:library:compile") {
			t.Errorf("project %+v", p)
		}
		// No effective-settings run: it would fail on the same POM.
		if got := runs(); len(got) != 1 {
			t.Errorf("runs %+v", got)
		}

		writeFile(t, filepath.Join(root, "pom.xml"), "<project/>", 0o600)
		_, err = (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: skip})
		if err == nil || errors.As(err, &partial) {
			t.Errorf("unreadable POM: %v", err)
		}
	}
}
