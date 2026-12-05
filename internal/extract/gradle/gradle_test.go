package gradle

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvmup/internal/extract"
	"github.com/frikit/jvmup/internal/model"
)

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	e := Extractor{}
	if e.Name() != "gradle" || e.Detect(dir) {
		t.Fatal("unexpected name or detection in empty directory")
	}
	for _, file := range []string{"settings.gradle", "build.gradle", "settings.gradle.kts", "build.gradle.kts"} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, file), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if !e.Detect(dir) {
				t.Fatal("build not detected")
			}
		})
	}
}

func TestBuildFailure(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho early-message\nhead -c 16384 /dev/zero\necho late-message >&2\nexit 7\n"
	wrapper := filepath.Join(dir, "gradlew")
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
	if err == nil || !strings.Contains(err.Error(), "late-message") || strings.Contains(err.Error(), "early-message") || !strings.Contains(log.String(), "early-message") {
		t.Fatalf("unexpected log or error: %v", err)
	}
}

func TestParseModel(t *testing.T) {
	const valid = `{"schemaVersion":1,"tool":"gradle","toolVersion":"8.5","root":"/fixture","modules":[{"name":":","dependencies":[]}]}`
	m, err := parseModel([]byte(valid))
	if err != nil || m.ToolVersion != "8.5" || len(m.Modules) != 1 || m.Modules[0].Name != ":" {
		t.Fatalf("model %v, err %v", m, err)
	}
	for _, invalid := range []string{"null", "{}", valid + " garbage", strings.Replace(valid, `"schemaVersion":1`, `"schemaVersion":2`, 1)} {
		if _, err := parseModel([]byte(invalid)); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}

func fixtureModules(t *testing.T, fixture string) map[string]model.Module {
	t.Helper()
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "testdata", "gradle-"+fixture))
	if err != nil {
		t.Fatal(err)
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != dir || p.SchemaVersion != 1 || p.Tool != "gradle" || p.ToolVersion == "" {
		t.Fatalf("invalid model header: %+v", p)
	}
	modules := map[string]model.Module{}
	for _, m := range p.Modules {
		modules[m.Name] = m
		for _, d := range m.Dependencies {
			if d.Kind == "build" && strings.HasSuffix(d.Artifact, ".gradle.plugin") {
				t.Errorf("plugin reported twice: %+v", d)
			}
		}
	}
	return modules
}

func wantDependency(t *testing.T, m model.Module, group, artifact, version, scope, kind string) {
	t.Helper()
	for _, d := range m.Dependencies {
		if d.Group == group && d.Artifact == artifact && d.Version == version && d.Scope == scope && d.Kind == kind && d.Unchecked == "" {
			return
		}
	}
	t.Errorf("missing %s:%s:%s (%s, %s) in module %+v", group, artifact, version, scope, kind, m)
}

func wantRepository(t *testing.T, repos []model.Repository, id, url string) {
	t.Helper()
	for _, r := range repos {
		if r.ID == id && strings.TrimSuffix(r.URL, "/") == strings.TrimSuffix(url, "/") {
			return
		}
	}
	t.Errorf("missing repository %s %s in %v", id, url, repos)
}

func TestIntegrationKotlin(t *testing.T) {
	modules := fixtureModules(t, "kotlin")
	if len(modules) != 3 || modules[":"].Name != ":" || len(modules[":"].Dependencies) != 0 {
		t.Fatalf("unexpected modules: %+v", modules)
	}
	app := modules[":app"]
	wantDependency(t, app, "org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.jvm.gradle.plugin", "2.2.10", "plugins", "plugin")
	wantDependency(t, app, "org.jetbrains.kotlin", "kotlin-stdlib", "2.2.10", "api", "language")
	wantDependency(t, app, "com.fasterxml.jackson", "jackson-bom", "2.15.0", "implementation", "bom")
	wantDependency(t, app, "org.junit.jupiter", "junit-jupiter", "5.9.0", "testImplementation", "library")
	wantDependency(t, modules[":lib"], "org.apache.commons", "commons-lang3", "3.12.0", "api", "library")
	wantRepository(t, app.Repositories, "MavenRepo", "https://repo.maven.apache.org/maven2/")
	wantRepository(t, app.PluginRepositories, "gradlePluginPortal", "https://plugins.gradle.org/m2/")
}

func TestIntegrationGroovy(t *testing.T) {
	root := fixtureModules(t, "groovy")[":"]
	wantDependency(t, root, "com.github.ben-manes.versions", "com.github.ben-manes.versions.gradle.plugin", "0.52.0", "plugins", "plugin")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "api", "library")
	wantDependency(t, root, "commons-io", "commons-io", "2.15.0", "classpath", "build")
	wantDependency(t, root, "com.fasterxml.jackson", "jackson-bom", "2.15.0", "implementation", "bom")
	wantRepository(t, root.Repositories, "custom", "https://repo.example.invalid/maven/")
	wantRepository(t, root.Repositories, "MavenRepo", "https://repo.maven.apache.org/maven2/")
	wantRepository(t, root.PluginRepositories, "fixturePlugins", "https://plugins.gradle.org/m2/")
}

func TestUnrepresentableRepositories(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	for file, content := range map[string]string{
		"settings.gradle": "rootProject.name='legacy'",
		"build.gradle": `buildscript {
            repositories { mavenCentral() }
            dependencies { classpath 'commons-io:commons-io:2.15.0' }
        }
        plugins { id 'java' }
        repositories {
            mavenCentral { content { excludeGroup 'private.example' } }
            maven { url = uri('https://private.example/maven/') }
        }
        dependencies { implementation 'private.example:internal:1.0' }`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	deps := p.Modules[0].Dependencies
	if len(deps) != 2 {
		t.Fatalf("unexpected dependencies: %v", deps)
	}
	for _, d := range deps {
		if d.Unchecked == "" {
			t.Errorf("lookup could use an unauthorized repository: %+v", d)
		}
	}
}
