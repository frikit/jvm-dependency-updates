package maven

import (
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestDeclaredCoordinatesUseMatchingEffectiveEntries(t *testing.T) {
	raw := `<project><groupId>demo</groupId><artifactId>sample</artifactId><version>1</version>
<dependencies>
 <dependency><groupId>demo</groupId><artifactId>lib</artifactId><type>test-jar</type><classifier>tests</classifier></dependency>
 <dependency><groupId>demo</groupId><artifactId>sample</artifactId><version>0.9</version></dependency>
</dependencies>
<dependencyManagement><dependencies><dependency><groupId>demo</groupId><artifactId>lib</artifactId><version>2</version></dependency></dependencies></dependencyManagement>
<build><extensions><extension><groupId>demo</groupId><artifactId>build-ext</artifactId><version>${ext.version}</version></extension></extensions></build>
</project>`
	effective := `<project><groupId>demo</groupId><artifactId>sample</artifactId><version>1</version>
<dependencies>
 <dependency><groupId>demo</groupId><artifactId>lib</artifactId><version>8</version></dependency>
 <dependency><groupId>demo</groupId><artifactId>lib</artifactId><type>test-jar</type><classifier>tests</classifier><version>6</version><scope>provided</scope></dependency>
</dependencies>
<build><extensions><extension><groupId>demo</groupId><artifactId>build-ext</artifactId><version>4</version></extension></extensions></build>
<repositories><repository><id>libraries</id><url>https://lib.invalid/</url></repository></repositories>
<pluginRepositories><pluginRepository><id>plugins</id><url>https://plugins.invalid/</url></pluginRepository></pluginRepositories>
</project>`
	var declaration pom
	if err := xml.Unmarshal([]byte(raw), &declaration); err != nil {
		t.Fatal(err)
	}
	projects, err := effectiveProjects(strings.NewReader(effective))
	if err != nil {
		t.Fatal(err)
	}
	m := modulePOM{path: "pom.xml", raw: declaration, effective: projects[0], props: projects[0].values()}
	module := m.export(map[coordinate]bool{projects[0].coordinate: true}, nil)
	assertModule(t, module, []string{
		"demo:lib:6:library:provided", "demo:sample:0.9:library:compile",
		"demo:lib:2:library:compile", "demo:build-ext:4:build:compile",
	})
	if !slices.Equal(module.Repositories, []model.Repository{{ID: "libraries", URL: "https://lib.invalid/"}}) ||
		!slices.Equal(module.PluginRepositories, []model.Repository{{ID: "plugins", URL: "https://plugins.invalid/"}}) {
		t.Fatalf("incorrect repository mapping: %+v", module)
	}
}

func TestWrapperFailureIncludesTailAndStreamsLog(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "pom.xml"), "<project/>", 0600)
	writeFile(t, filepath.Join(root, "mvnw"), "#!/bin/sh\necho wrapper-output >&2\nexit 7\n", 0700)
	writeFile(t, filepath.Join(root, "mvnw.cmd"), "@echo off\r\necho wrapper-output 1>&2\r\nexit /b 7\r\n", 0700)
	var log bytes.Buffer
	ex := Extractor{}
	if !ex.Detect(root) || ex.Detect(t.TempDir()) || ex.Name() != "maven" {
		t.Fatal("incorrect extractor detection or name")
	}
	_, err := ex.Extract(t.Context(), root, extract.Options{Log: &log})
	if err == nil || !strings.Contains(err.Error(), "wrapper-output") || !strings.Contains(log.String(), "wrapper-output") {
		t.Fatalf("wrapper failure: err=%v log=%q", err, &log)
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func assertModule(t *testing.T, m model.Module, want []string) {
	t.Helper()
	var got []string
	for _, d := range m.Dependencies {
		got = append(got, strings.Join([]string{d.Group, d.Artifact, d.Version, d.Kind, d.Scope}, ":"))
		if d.UncheckedReason != "" {
			t.Errorf("%s unchecked: %s", d.Artifact, d.UncheckedReason)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s dependencies = %v, want %v", m.Name, got, want)
	}
}

func TestMavenIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 for real Maven")
	}
	tests := []struct {
		fixture string
		modules map[string][]string
	}{
		{"maven-multi", map[string][]string{
			"multi": {
				"org.apache.maven:apache-maven:3.8.8:build:",
				"com.fasterxml.jackson:jackson-bom:2.15.0:bom:import",
				"org.apache.maven.plugins:maven-surefire-plugin:2.22.2:plugin:",
				"org.apache.maven.plugins:maven-compiler-plugin:3.8.1:plugin:",
			},
			"core": {
				"com.fasterxml.jackson.core:jackson-databind:2.15.0:library:compile",
				"com.google.guava:guava:32.0.0-jre:library:compile",
				"org.junit.jupiter:junit-jupiter:5.9.0:library:test",
			},
			"app": {
				"org.apache.commons:commons-lang3:3.12.0:library:compile",
				"org.apache.maven.plugins:maven-compiler-plugin:3.8.1:plugin:",
			},
		}},
		{"maven-boot", map[string][]string{
			"boot": {
				"org.springframework.boot:spring-boot-starter-parent:3.1.0:bom:parent",
				"org.springframework.boot:spring-boot-starter-web:3.1.0:library:compile",
			},
		}},
		{"maven-inputs", map[string][]string{
			"inputs": {
				"org.codehaus.mojo:exec-maven-plugin:3.1.0:plugin:",
				"org.ow2.asm:asm:9.6:build:exec-maven-plugin",
				"org.apache.maven.plugins:maven-checkstyle-plugin:3.3.1:plugin:",
				"com.puppycrawl.tools:checkstyle:9.3:build:maven-checkstyle-plugin",
				"org.mapstruct:mapstruct-processor:1.5.5.Final:library:compile",
				"org.apache.maven.plugins:maven-compiler-plugin:3.13.0:plugin:",
				"org.projectlombok:lombok:1.18.30:library:annotationProcessor",
				"org.mapstruct:mapstruct-processor:1.5.5.Final:library:annotationProcessor",
				"kr.motd.maven:os-maven-plugin:1.7.1:build:",
				"commons-io:commons-io:2.11.0:library:compile",
				"org.junit:junit-bom:5.10.0:bom:import",
				"org.apache.maven.plugins:maven-enforcer-plugin:3.4.1:plugin:",
			},
			"service": {
				"org.slf4j:slf4j-api:2.0.9:library:compile",
				"org.codehaus.mojo:exec-maven-plugin:3.1.0:plugin:",
				"org.apache.maven.plugins:maven-compiler-plugin:3.13.0:plugin:",
				"com.google.auto.service:auto-service:1.1.1:library:annotationProcessor",
				"org.junit.jupiter:junit-jupiter:5.10.0:library:test",
			},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.fixture, func(t *testing.T) {
			root, err := filepath.Abs(filepath.Join("..", "..", "..", "testdata", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			opts := extract.Options{Log: os.Stderr}
			if tc.fixture == "maven-multi" {
				tmp := t.TempDir()
				settings := filepath.Join(tmp, "settings.xml")
				empty := "file:///" + strings.TrimPrefix(filepath.ToSlash(tmp), "/") + "/empty"
				writeFile(t, settings, `<settings><mirrors><mirror><id>test-mirror</id><mirrorOf>sonatype-releases</mirrorOf><url>`+empty+`</url></mirror></mirrors></settings>`, 0600)
				// The test binary runs mvn -s settings.xml with its arguments.
				t.Setenv("JVMUP_FAKE_TOOL", "mvn-with-settings")
				t.Setenv("JVMUP_TEST_SETTINGS", settings)
				opts.Command = os.Args[0]
			}
			p, err := (Extractor{}).Extract(t.Context(), root, opts)
			if err != nil {
				t.Fatal(err)
			}
			if p.SchemaVersion != 1 || p.Root != root || p.Tool != "maven" || len(p.Modules) != len(tc.modules) {
				t.Fatalf("incorrect model: %+v", p)
			}
			// The second, offline run gave Maven's effective settings.
			if p.Build == nil || !isSettings(p.Build.MavenSettings) {
				t.Errorf("no effective settings")
			}
			// The version of the Maven that ran: maven-multi's wrapper
			// properties name 3.8.8, but no mvnw runs the build (#17).
			if v := p.ToolVersion; v == "3.8.8" || v == "" || v[0] < '0' || v[0] > '9' {
				t.Errorf("toolVersion %q", v)
			}
			for _, m := range p.Modules {
				assertModule(t, m, tc.modules[m.Name])
				central := func(r model.Repository) bool { return r.ID == "central" && strings.HasPrefix(r.URL, "https://") }
				if !slices.ContainsFunc(m.Repositories, central) || !slices.ContainsFunc(m.PluginRepositories, central) {
					t.Errorf("%s missing central: %+v", m.Name, m)
				}
				if tc.fixture == "maven-multi" {
					want := model.Repository{ID: "sonatype-releases", URL: "https://oss.sonatype.org/content/repositories/releases/"}
					if !slices.Contains(m.Repositories, want) || slices.ContainsFunc(m.Repositories, func(r model.Repository) bool { return r.ID == "test-mirror" }) {
						t.Errorf("%s repository declarations: %+v", m.Name, m.Repositories)
					}
				}
				assertFixtureProvenance(t, root, m)
			}
		})
	}
}

func assertFixtureProvenance(t *testing.T, root string, m model.Module) {
	t.Helper()
	type provenance struct {
		artifact, owner, path string
		line                  int
	}
	want := map[string][]provenance{
		"multi": {
			{"jackson-bom", "property jackson.version", "pom.xml", 12},
			{"maven-compiler-plugin", "", "pom.xml", 29},
			{"maven-surefire-plugin", "", "pom.xml", 33},
			{"apache-maven", "", ".mvn/wrapper/maven-wrapper.properties", 2},
		},
		"app": {
			{"maven-compiler-plugin", "pluginManagement", "app/pom.xml", 23},
			{"commons-lang3", "", "app/pom.xml", 15},
		},
		"core": {
			{"jackson-databind", "dependencyManagement", "core/pom.xml", 10},
			{"guava", "", "core/pom.xml", 14},
			{"junit-jupiter", "property junit.version", "pom.xml", 13},
		},
		"inputs": {
			{"asm", "", "pom.xml", 48},
			{"checkstyle", "property checkstyle.version", "pom.xml", 11},
			{"lombok", "property lombok.version", "pom.xml", 12},
			{"os-maven-plugin", "", ".mvn/extensions.xml", 3},
			{"junit-bom", "", "pom.xml", 79},
			{"commons-io", "", "pom.xml", 89},
			{"maven-enforcer-plugin", "", "pom.xml", 97},
		},
		"service": {
			{"auto-service", "", "service/pom.xml", 30},
			{"junit-jupiter", "dependencyManagement", "service/pom.xml", 15},
		},
		"boot": {
			{"spring-boot-starter-parent", "", "pom.xml", 3},
			{"spring-boot-starter-web", "parent org.springframework.boot:spring-boot-starter-parent", "pom.xml", 13},
		},
	}
	for _, w := range want[m.Name] {
		i := slices.IndexFunc(m.Dependencies, func(d model.Dependency) bool { return d.Artifact == w.artifact })
		if i < 0 {
			t.Errorf("%s missing %s", m.Name, w.artifact)
			continue
		}
		d := m.Dependencies[i]
		source := model.Source{File: filepath.Join(root, w.path), Line: w.line}
		if d.ManagedBy != w.owner || d.Source == nil || *d.Source != source {
			t.Errorf("%s/%s owner %q source %+v, want %q %+v", m.Name, w.artifact, d.ManagedBy, d.Source, w.owner, source)
		}
	}
}

// A CI-friendly version may come from -Drevision in .mvn/maven.config.
// Maven interpolates the project version without adding revision to <properties>.
func TestProjectVersionSuppliedByMaven(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "pom.xml"), `<project>
<groupId>demo</groupId><artifactId>sample</artifactId><version>${revision}</version>
</project>`, 0600)
	effective := `<project><groupId>demo</groupId><artifactId>sample</artifactId><version>1.7</version></project>`
	p, err := readProject(root, "", "", strings.NewReader(effective))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Modules) != 1 || p.Modules[0].Name != "sample" {
		t.Fatalf("modules = %+v", p.Modules)
	}
}

func TestCommandOverrideCleansTemporaryFiles(t *testing.T) {
	root := t.TempDir()
	pom := `<project><groupId>demo</groupId><artifactId>override</artifactId><version>1</version></project>`
	writeFile(t, filepath.Join(root, "pom.xml"), pom, 0600)
	writeFile(t, filepath.Join(root, "mvnw"), "#!/bin/sh\nexit 3\n", 0700)
	writeFile(t, filepath.Join(root, "mvnw.cmd"), "@exit /b 3\r\n", 0700)
	command := fakeTool(t, "write", "-Doutput=", pom)
	var log bytes.Buffer
	project, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	if project.Modules[0].Name != "override" {
		t.Fatal(project)
	}
	dir := filepath.Dir(strings.TrimSpace(log.String()))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("temp directory remains: %s: %v", dir, err)
	}
}

// A child of the build tool (such as a daemon) may keep the output pipe open
// after the build tool exits successfully.
func TestOutputHeldOpenAfterSuccess(t *testing.T) {
	root := t.TempDir()
	pom := `<project><groupId>demo</groupId><artifactId>held</artifactId><version>1</version></project>`
	writeFile(t, filepath.Join(root, "pom.xml"), pom, 0600)
	command := fakeTool(t, "write", "-Doutput=", pom)
	leakOutput(t)
	within(t, 30*time.Second, func() {
		project, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command})
		if err != nil || project.Modules[0].Name != "held" {
			t.Errorf("project %+v, err %v", project, err)
		}
	})
}

func TestMavenCommand(t *testing.T) {
	plain, unix, windows := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(unix, "mvnw"), "", 0700)
	writeFile(t, filepath.Join(windows, "mvnw"), "", 0700)
	writeFile(t, filepath.Join(windows, "mvnw.cmd"), "", 0700)
	repo := t.TempDir()
	module := filepath.Join(repo, "modules", "app")
	writeTree(t, repo, map[string]string{".git": "gitdir: elsewhere\n", "mvnw": "", "mvnw.cmd": "", filepath.Join("modules", "app", "pom.xml"): "<project/>"})
	for _, tc := range []struct {
		root, override, goos, want string
	}{
		{plain, "", "linux", "mvn"},
		{plain, "", "windows", "mvn"},
		{unix, "", "darwin", "./mvnw"},
		{unix, "", "windows", "mvn"},
		{windows, "", "linux", "./mvnw"},
		{windows, "", "windows", filepath.Join(windows, "mvnw.cmd")},
		{windows, "custom", "windows", "custom"},
		// A module run on its own uses the repository root's wrapper.
		{module, "", "linux", filepath.Join(repo, "mvnw")},
		{module, "", "windows", filepath.Join(repo, "mvnw.cmd")},
		{module, "custom", "linux", "custom"},
	} {
		if got := mavenCommand(tc.root, tc.override, tc.goos); got != tc.want {
			t.Errorf("mavenCommand(%s, %q, %s) = %q, want %q", tc.root, tc.override, tc.goos, got, tc.want)
		}
	}
}

func TestWrapperDistribution(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".mvn", "wrapper")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "maven-wrapper.properties")
	for _, tc := range []struct {
		name, content, version string
		line                   int
	}{
		{"qualified version and query", "# settings\r\ndistributionUrl : https\\://example.invalid/apache-maven-4.0.0-rc-2-bin.tar.gz?download=1\r\n", "4.0.0-rc-2", 2},
		{"continued property", "distributionUrl=https://example.invalid/\\\n  apache-maven-3.9.8-bin.zip\n", "3.9.8", 1},
		{"unrecognized archive", "# settings\ndistributionUrl=https://example.invalid/custom.zip\n", "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, file, tc.content, 0600)
			d, err := wrapperDependency(root, runtime.GOOS)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil || d.Version != tc.version || (d.UncheckedReason == "") != (tc.version != "") || d.Source.File != file || d.Source.Line != tc.line {
				t.Fatalf("wrapper: %+v", d)
			}
		})
	}
}

// A module run on its own reads the properties of the repository root's
// wrapper, which runs it; never those of a wrapper above the repository.
// The wrapper is the script the export runs on that system, mvnw or, on
// Windows, mvnw.cmd: the other one's properties are not read (#179).
func TestWrapperDistributionInParent(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			own, other := "mvnw", "mvnw.cmd"
			if goos == "windows" {
				own, other = other, own
			}
			outer := t.TempDir()
			repo := filepath.Join(outer, "repo")
			module := filepath.Join(repo, "app")
			file := filepath.Join(repo, ".mvn", "wrapper", "maven-wrapper.properties")
			writeTree(t, outer, map[string]string{
				own: "", filepath.Join(".mvn", "wrapper", "maven-wrapper.properties"): "distributionUrl=https://example.invalid/apache-maven-3.8.1-bin.zip\n",
				filepath.Join("repo", "app", "pom.xml"): "<project/>", filepath.Join("repo", ".git", "HEAD"): "ref: refs/heads/main\n",
			})
			if d, err := wrapperDependency(module, goos); d != nil || err != nil {
				t.Fatalf("wrapper above the repository: %+v, %v", d, err)
			}
			writeTree(t, repo, map[string]string{other: "", filepath.Join(".mvn", "wrapper", "maven-wrapper.properties"): "distributionUrl=https://example.invalid/apache-maven-3.9.11-bin.zip\n"})
			if d, err := wrapperDependency(module, goos); d != nil || err != nil {
				t.Fatalf("the other system's script: %+v, %v", d, err)
			}
			writeTree(t, repo, map[string]string{own: ""})
			d, err := wrapperDependency(module, goos)
			if err != nil || d == nil || d.Version != "3.9.11" || d.Source.File != file {
				t.Fatalf("wrapper: %+v, %v", d, err)
			}
			// Without a script, root's own properties still give the row.
			writeTree(t, module, map[string]string{filepath.Join(".mvn", "wrapper", "maven-wrapper.properties"): "distributionUrl=https://example.invalid/apache-maven-3.9.6-bin.zip\n"})
			if err := os.Remove(filepath.Join(repo, own)); err != nil {
				t.Fatal(err)
			}
			if d, err := wrapperDependency(module, goos); err != nil || d == nil || d.Version != "3.9.6" {
				t.Fatalf("root's own properties: %+v, %v", d, err)
			}
		})
	}
}

func TestManagementInProjectWithExternalParent(t *testing.T) {
	root := t.TempDir()
	raw := `<project>
<parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>
<artifactId>app</artifactId>
<dependencyManagement><dependencies>
<dependency><groupId>g</groupId><artifactId>local</artifactId><version>2</version></dependency>
<dependency><groupId>g</groupId><artifactId>bom</artifactId><version>3</version><scope>import</scope><type>pom</type></dependency>
</dependencies></dependencyManagement>
<dependencies>
<dependency
  ><groupId>g</groupId><artifactId>local</artifactId></dependency>
<dependency><groupId>g</groupId><artifactId>imported</artifactId></dependency>
<dependency><groupId>g</groupId><artifactId>inherited</artifactId></dependency>
<dependency><groupId>g</groupId><artifactId>from-nested-bom</artifactId></dependency>
</dependencies>
</project>`
	eff := `<project>
<parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>
<groupId>g</groupId><artifactId>app</artifactId><version>1</version><dependencies>
<dependency><groupId>g</groupId><artifactId>local</artifactId><version>2</version> <!-- g:app:1, line 5 --></dependency>
<dependency><groupId>g</groupId><artifactId>imported</artifactId><version>3</version> <!-- g:bom:3, line 40 --></dependency>
<dependency><groupId>g</groupId><artifactId>inherited</artifactId><version>7</version> <!-- g:parent:1, line 5 --></dependency>
<dependency><groupId>g</groupId><artifactId>from-nested-bom</artifactId><version>4</version> <!-- g:nested-bom:4, line 20 --></dependency>
</dependencies></project>`
	writeFile(t, filepath.Join(root, "pom.xml"), raw, 0600)
	p, err := readProject(root, "", "", strings.NewReader(eff))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		artifact, owner string
		line            int
	}{
		{"local", "dependencyManagement", 9}, {"imported", "dependencyManagement", 11}, {"inherited", "parent g:parent", 12}, {"from-nested-bom", "dependencyManagement", 13},
	} {
		if !slices.ContainsFunc(p.Modules[0].Dependencies, func(d model.Dependency) bool {
			return d.Artifact == tc.artifact && d.ManagedBy == tc.owner && d.Source != nil && d.Source.Line == tc.line
		}) {
			t.Errorf("missing provenance for %+v: %+v", tc, p.Modules[0])
		}
	}
}
