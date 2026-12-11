package gradle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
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
	command := fakeTool(t, "fail", "", "")
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log})
	if err == nil || !strings.Contains(err.Error(), "late-message") || strings.Contains(err.Error(), "early-message") || !strings.Contains(log.String(), "early-message") {
		t.Fatalf("unexpected log or error: %v", err)
	}
}

// The project's wrapper runs instead of gradle on PATH; stubs for both
// platforms keep a real Gradle out of this test.
func TestWrapperRuns(t *testing.T) {
	dir := t.TempDir()
	for name, script := range map[string]string{
		"gradlew":     "#!/bin/sh\necho wrapper-ran >&2\nexit 7\n",
		"gradlew.bat": "@echo off\r\necho wrapper-ran 1>&2\r\nexit /b 7\r\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err == nil || !strings.Contains(err.Error(), "wrapper-ran") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGradleCommand(t *testing.T) {
	plain, both := t.TempDir(), t.TempDir()
	for _, name := range []string{"gradlew", "gradlew.bat"} {
		if err := os.WriteFile(filepath.Join(both, name), nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		root, override, goos, want string
	}{
		{plain, "", "linux", "gradle"},
		{plain, "", "windows", "gradle"},
		{both, "", "darwin", filepath.Join(both, "gradlew")},
		{both, "", "windows", filepath.Join(both, "gradlew.bat")},
		{both, "custom", "linux", "custom"},
	} {
		if got := gradleCommand(tc.root, tc.override, tc.goos); got != tc.want {
			t.Errorf("gradleCommand(%s, %q, %s) = %q, want %q", tc.root, tc.override, tc.goos, got, tc.want)
		}
	}
}

// A Gradle daemon may keep the output pipe open after the client exits.
func TestOutputHeldOpenAfterSuccess(t *testing.T) {
	dir := t.TempDir()
	model, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "toolVersion": "9.0", "root": dir, "modules": []map[string]any{{"name": ":"}}})
	if err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "write", "-Djvmup.out=", string(model))
	leakOutput(t)
	within(t, 30*time.Second, func() {
		p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
		if err != nil || p.ToolVersion != "9.0" {
			t.Errorf("project %+v, err %v", p, err)
		}
	})
}

// Gradle may fail after the export was written, while configuring the
// included builds that only jvmup asked for. That failure is a warning.
func TestFailureAfterExport(t *testing.T) {
	for _, tc := range []struct {
		name   string
		forced []string
		ok     bool
	}{
		{"included builds configured for jvmup", []string{"legacy"}, true},
		{"no included builds configured for jvmup", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			model, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "root": dir,
				"modules": []map[string]any{{"name": ":"}}, "forcedBuilds": tc.forced})
			if err != nil {
				t.Fatal(err)
			}
			command := fakeTool(t, "write", "-Djvmup.out=", string(model))
			t.Setenv("JVMUP_FAKE_EXIT", "1")
			p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
			if !tc.ok {
				if err == nil {
					t.Fatalf("no error, project %+v", p)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "while configuring included builds legacy") {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

func TestParseModel(t *testing.T) {
	const valid = `{"schemaVersion":1,"tool":"gradle","toolVersion":"8.5","root":"/fixture","modules":[{"name":":","dependencies":[]}]}`
	m, err := parseModel([]byte(valid))
	if err != nil || m.ToolVersion != "8.5" || len(m.Modules) != 1 || m.Modules[0].Name != ":" {
		t.Fatalf("model %v, err %v", m, err)
	}
	// The init script writes content filters in the model's shape.
	const filtered = `{"schemaVersion":1,"tool":"gradle","root":"/fixture","modules":[{"name":":","dependencies":[],"repositories":[` +
		`{"id":"google","url":"https://google.invalid/","content":{"include":[{"group":"com.android","match":"subgroups"}],` +
		`"exclude":[{"group":"org\\.jetbrains.*","artifact":".*-for-ide","match":"regex"}],"snapshotsOnly":true}}]}]}`
	m, err = parseModel([]byte(filtered))
	want := &model.RepositoryContent{Include: []model.ContentRule{{Group: "com.android", Match: model.MatchSubgroups}},
		Exclude: []model.ContentRule{{Group: `org\.jetbrains.*`, Artifact: ".*-for-ide", Match: model.MatchRegex}}, SnapshotsOnly: true}
	if err != nil || !reflect.DeepEqual(m.Modules[0].Repositories[0].Content, want) {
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
		if d.Group == group && d.Artifact == artifact && d.Version == version && d.Scope == scope && d.Kind == kind && d.UncheckedReason == "" {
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
	if len(modules) != 4 || modules[":"].Name != ":" || len(modules[":"].Dependencies) != 0 {
		t.Fatalf("unexpected modules: %+v", modules)
	}
	wantDependency(t, modules[wrapperModuleName], "org.gradle", "gradle-tooling-api", "8.5", "", "build")
	app := modules[":app"]
	wantDependency(t, app, "org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.jvm.gradle.plugin", "2.2.10", "plugins", "plugin")
	wantDependency(t, app, "org.jetbrains.kotlin", "kotlin-stdlib", "2.2.10", "api", "language")
	wantDependency(t, app, "com.fasterxml.jackson", "jackson-bom", "2.15.0", "implementation", "bom")
	wantDependency(t, app, "org.junit.jupiter", "junit-jupiter", "5.9.0", "testImplementation", "library")
	wantDependency(t, modules[":lib"], "org.apache.commons", "commons-lang3", "3.12.0", "api", "library")
	if len(app.Dependencies) != 4 {
		t.Errorf("unexpected Kotlin toolchain dependencies: %+v", app.Dependencies)
	}
	catalog, err := filepath.Abs("../../../testdata/gradle-kotlin/gradle/libs.versions.toml")
	if err != nil {
		t.Fatal(err)
	}
	catalogLines := map[string]int{"org.jetbrains.kotlin.jvm.gradle.plugin": 2, "jackson-bom": 3, "junit-jupiter": 4}
	for _, d := range app.Dependencies {
		line := catalogLines[d.Artifact]
		if line != 0 && (d.Source == nil || d.Source.File != catalog || d.Source.Line != line) {
			t.Errorf("source for %s = %+v, want %s:%d", d.Artifact, d.Source, catalog, line)
		}
	}
	wantRepository(t, app.Repositories, "MavenRepo", "https://repo.maven.apache.org/maven2/")
	wantRepository(t, app.PluginRepositories, "gradlePluginPortal", "https://plugins.gradle.org/m2/")
}

func TestIntegrationGroovy(t *testing.T) {
	root := fixtureModules(t, "groovy")[":"]
	wantDependency(t, root, "com.github.ben-manes.versions", "com.github.ben-manes.versions.gradle.plugin", "0.52.0", "plugins", "plugin")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "api,testImplementation", "library")
	wantDependency(t, root, "commons-io", "commons-io", "2.15.0", "classpath", "build")
	wantDependency(t, root, "com.fasterxml.jackson", "jackson-bom", "2.15.0", "implementation", "bom")
	if len(root.Dependencies) != 4 {
		t.Errorf("duplicate declarations: %+v", root.Dependencies)
	}
	wantRepository(t, root.Repositories, "custom", "https://maven.google.com/")
	wantRepository(t, root.Repositories, "MavenRepo", "https://repo.maven.apache.org/maven2/")
	wantRepository(t, root.PluginRepositories, "fixturePlugins", "https://plugins.gradle.org/m2/")
}

// Content filters reach the model; only the rules it cannot express, and the
// buildscript repositories that differ from the plugin repositories, leave
// dependencies unchecked.
func TestContentFilterRepositories(t *testing.T) {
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
	m := p.Modules[0]
	if len(m.Dependencies) != 2 {
		t.Fatalf("unexpected dependencies: %v", m.Dependencies)
	}
	for _, d := range m.Dependencies {
		if (d.UncheckedReason == "") != (d.Artifact == "internal") {
			t.Errorf("unexpected dependency: %+v", d)
		}
	}
	want := []model.Repository{
		{ID: "MavenRepo", URL: "https://repo.maven.apache.org/maven2/", Content: &model.RepositoryContent{Exclude: []model.ContentRule{{Group: "private.example"}}}},
		{ID: "maven", URL: "https://private.example/maven/"},
	}
	if !reflect.DeepEqual(m.Repositories, want) {
		t.Errorf("repositories %s", mustJSON(t, m.Repositories))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantUnchecked(t *testing.T, m model.Module, group, artifact, reason string) {
	t.Helper()
	for _, d := range m.Dependencies {
		if d.Group == group && d.Artifact == artifact {
			if d.UncheckedReason != reason {
				t.Errorf("%s:%s unchecked %q, want %q", group, artifact, d.UncheckedReason, reason)
			}
			return
		}
	}
	t.Errorf("missing %s:%s in module %+v", group, artifact, m)
}

func TestIntegrationContent(t *testing.T) {
	root := fixtureModules(t, "content")[":"]
	wantDependency(t, root, "com.github.ben-manes.versions", "com.github.ben-manes.versions.gradle.plugin", "0.52.0", "plugins", "plugin")
	wantDependency(t, root, "com.android.tools", "r8", "8.5.35", "implementation", "library")
	wantDependency(t, root, "org.jetbrains.kotlin", "kotlin-compiler-for-ide", "2.1.0", "implementation", "library")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "implementation", "library")
	wantDependency(t, root, "org.example", "plain", "1.0", "implementation", "library")
	wantUnchecked(t, root, "com.example", "pinned", "Repository pinned content filter selects versions")
	wantUnchecked(t, root, "org.compile", "lib", "Repository compileOnly content filter depends on configurations")
	android := model.ContentRule{Group: "com.android", Match: model.MatchSubgroups}
	forIde := model.ContentRule{Group: "org.jetbrains.kotlin", Artifact: ".*-for-ide", Match: model.MatchRegex}
	contents := map[string]*model.RepositoryContent{
		"Google":    {Include: []model.ContentRule{android}, Exclude: []model.ContentRule{forIde}},
		"intellij":  {Include: []model.ContentRule{forIde}, Exclude: []model.ContentRule{android}},
		"snapshots": {Exclude: []model.ContentRule{android, forIde}, SnapshotsOnly: true},
		// includeModule is stored as a regular expression.
		"releases": {Include: []model.ContentRule{{Group: "org.example", Artifact: "plain", Match: model.MatchRegex}},
			Exclude: []model.ContentRule{android, forIde}, ReleasesOnly: true},
		"pinned":      {Include: []model.ContentRule{{Group: "com.example", Artifact: "pinned"}}, Exclude: []model.ContentRule{android, forIde}},
		"compileOnly": {Include: []model.ContentRule{{Group: "org.compile"}}, Exclude: []model.ContentRule{android, forIde}},
		// mavenCentral() is releases-only, which changes nothing there.
		"MavenRepo": {Exclude: []model.ContentRule{android, forIde}},
	}
	if len(root.Repositories) != len(contents) {
		t.Errorf("repositories %s", mustJSON(t, root.Repositories))
	}
	// Gradle 9.9.4 and later keep includeModule as a plain module name;
	// earlier versions as a regular expression. Both match the same.
	plain := *contents["releases"]
	plain.Include = []model.ContentRule{{Group: "org.example", Artifact: "plain"}}
	for _, r := range root.Repositories {
		if r.ID == "releases" && reflect.DeepEqual(r.Content, &plain) {
			continue
		}
		if !reflect.DeepEqual(r.Content, contents[r.ID]) {
			t.Errorf("repository %s content %s", r.ID, mustJSON(t, r.Content))
		}
	}
	plugins := []model.Repository{
		{ID: "Gradle Central Plugin Repository", URL: "https://plugins.gradle.org/m2", Content: &model.RepositoryContent{Include: []model.ContentRule{{Group: `com\.github\.ben-manes.*`, Match: model.MatchRegex}}}},
		{ID: "MavenRepo", URL: "https://repo.maven.apache.org/maven2/", Content: &model.RepositoryContent{Exclude: []model.ContentRule{{Group: `com\.github\.ben-manes.*`, Match: model.MatchRegex}}}},
	}
	for i := range root.PluginRepositories {
		root.PluginRepositories[i].URL = strings.TrimSuffix(root.PluginRepositories[i].URL, "/")
		plugins[i].URL = strings.TrimSuffix(plugins[i].URL, "/")
	}
	if !reflect.DeepEqual(root.PluginRepositories, plugins) {
		t.Errorf("plugin repositories %s", mustJSON(t, root.PluginRepositories))
	}
}

func TestIntegrationSubstitution(t *testing.T) {
	modules := fixtureModules(t, "substitution")
	app := modules[":app"]
	wantUnchecked(t, app, "com.example", "lib", "Replaced by project :lib through dependencySubstitution")
	wantUnchecked(t, app, "javax.inject", "javax.inject", "Replaced by jakarta.inject:jakarta.inject-api:2.0.1 through dependencySubstitution")
	wantDependency(t, app, "jakarta.inject", "jakarta.inject-api", "2.0.1", "implementation", "library")
	wantUnchecked(t, app, "old.group", "old", "Replaced by org.slf4j:slf4j-api:2.0.0 through dependencySubstitution")
	wantDependency(t, app, "org.slf4j", "slf4j-api", "2.0.0", "implementation", "library")
	// A version-only substitution, like a force, keeps the declaration.
	wantDependency(t, app, "commons-io", "commons-io", "2.11.0", "implementation", "library")
	// The runtime classpath still uses joda-time.
	wantDependency(t, app, "joda-time", "joda-time", "2.10", "implementation", "library")
	// A rule for one version replaces only that version.
	wantUnchecked(t, app, "org.exact", "lib", "Replaced by org.exact:other:2.0 through dependencySubstitution")
	wantDependency(t, app, "org.exact", "other", "2.0", "implementation", "library")
	wantDependency(t, app, "org.exact", "kept", "1.1", "implementation", "library")
	if len(app.Dependencies) != 10 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, app.Dependencies))
	}
	// A rule only on the compile classpath: the runtime classpath, which has
	// no rule, still uses joda-time; the compile classpath uses the target.
	lib := modules[":lib"]
	wantDependency(t, lib, "joda-time", "joda-time", "2.10", "implementation", "library")
	wantDependency(t, lib, "joda-time", "joda-time-other", "1.0", "implementation", "library")
	if len(lib.Dependencies) != 2 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, lib.Dependencies))
	}
}

func TestIntegrationSuites(t *testing.T) {
	root := fixtureModules(t, "suites")[":"]
	wantDependency(t, root, "org.junit.jupiter", "junit-jupiter", "5.10.0", "testImplementation", "library")
	wantDependency(t, root, "org.jetbrains.kotlin", "kotlin-test-junit5", "2.0.0", "integrationTestImplementation", "library")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "integrationTestImplementation", "library")
	wantDependency(t, root, "org.slf4j", "slf4j-simple", "2.0.0", "integrationTestRuntimeOnly", "library")
	wantDependency(t, root, "org.spockframework", "spock-core", "2.3-groovy-4.0", "spockTestImplementation", "library")
	wantDependency(t, root, "junit", "junit", "4.13.1", "legacyTestImplementation", "library")
	// Gradle's default Jupiter version and the versionless launcher are Gradle's.
	if len(root.Dependencies) != 6 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, root.Dependencies))
	}
}

func TestUnreachableRepository(t *testing.T) {
	server := httptest.NewServer(nil)
	server.Close()
	data := fmt.Sprintf(`{"tool":"gradle","schemaVersion":1,"root":"/fixture","modules":[{"name":":","repositories":[{"id":"custom","url":%q}],"dependencies":[{"group":"example","artifact":"lib","version":"1"}]}]}`, server.URL)
	p, err := parseModel([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	report := check.Run(t.Context(), p, check.Options{MetadataClient: metadata.NewClient(metadata.Options{HomeDir: t.TempDir()})})
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "example:lib (custom)") || report.Unchecked() != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestExportDoesNotRunDependencyHooks(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"settings.gradle": "rootProject.name = 'declaration-only'",
		"build.gradle": `
def detached = configurations.detachedConfiguration()
detached.incoming.beforeResolve { throw new GradleException('export attempted resolution') }
configurations.create('pluginDefaults') {
    defaultDependencies { detached.resolve() }
}
configurations.create('declared') {
    withDependencies { detached.resolve() }
}
dependencies { declared 'example:direct:1.0' }
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Modules[0]
	wantDependency(t, m, "example", "direct", "1.0", "declared", "library")
	if len(m.Dependencies) != 1 {
		t.Fatalf("unexpected dependencies: %+v", m.Dependencies)
	}
}

func TestIntegrationComposite(t *testing.T) {
	modules := fixtureModules(t, "composite")
	builds := map[string]string{}
	for name, m := range modules {
		builds[name] = m.Build
	}
	for name, build := range map[string]string{
		":": "", ":app": "", ":build-logic": ":build-logic", ":buildSrc": ":buildSrc", ":libs": ":libs", ":libs:core": ":libs",
		":libs:buildSrc": ":libs:buildSrc", ":legacy": ":legacy", ":legacy:api": ":legacy", ":unused": ":unused",
	} {
		if got, ok := builds[name]; !ok || got != build {
			t.Errorf("module %s: build %q (present %v), want %q", name, got, ok, build)
		}
	}
	if len(modules) != 10 {
		t.Errorf("unexpected modules: %v", builds)
	}
	app := modules[":app"]
	wantDependency(t, app, "org.apache.commons", "commons-lang3", "3.12.0", "implementation", "library")
	wantUnchecked(t, app, "com.example", "core", "Built by included build :libs")
	// Replaced through the included build's dependencySubstitution.
	wantUnchecked(t, app, "com.example", "legacy-api", "Built by included build :legacy")
	logic := modules[":build-logic"]
	wantDependency(t, logic, "com.github.ben-manes", "gradle-versions-plugin", "0.52.0", "implementation", "library")
	catalog, err := filepath.Abs("../../../testdata/gradle-composite/build-logic/gradle/libs.versions.toml")
	if err != nil {
		t.Fatal(err)
	}
	if s := logic.Dependencies[0].Source; s == nil || s.File != catalog || s.Line != 2 {
		t.Errorf("source %+v, want %s:2", s, catalog)
	}
	wantRepository(t, logic.Repositories, "Gradle Central Plugin Repository", "https://plugins.gradle.org/m2/")
	wantDependency(t, modules[":buildSrc"], "commons-io", "commons-io", "2.15.0", "implementation", "library")
	wantDependency(t, modules[":libs:core"], "com.google.guava", "guava", "32.0.0-jre", "api", "library")
	wantDependency(t, modules[":libs:buildSrc"], "org.slf4j", "slf4j-api", "2.0.0", "implementation", "library")
	// Configured only because jvmup asks for its :help task.
	wantDependency(t, modules[":legacy:api"], "joda-time", "joda-time", "2.10", "api", "library")
	wantDependency(t, modules[":unused"], "org.yaml", "snakeyaml", "2.0", "implementation", "library")
}
