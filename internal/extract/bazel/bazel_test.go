package bazel

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// TestMain keeps the developer's Bazelisk and Bazel settings out of the
// tests: the version variables, BAZELRC and NETRC, the home folder's
// .bazeliskrc, .bazelrc and .netrc, a .bazelversion or .bazeliskrc
// above the temporary folder (#69), and the system bazelrc (#94).
func TestMain(m *testing.M) {
	for _, name := range []string{"USE_BAZEL_VERSION", "USE_BAZEL_FALLBACK_VERSION", "BAZELRC", "NETRC"} {
		os.Unsetenv(name)
	}
	metadata.BazelrcSystemFiles = func() []string { return nil }
	done, err := testcache.TempRoot(".bazelversion", ".bazeliskrc")
	if err != nil {
		panic(err)
	}
	home, err := os.MkdirTemp("", "home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	code := m.Run()
	done()
	os.Exit(code)
}

// workspaceBazel runs the test for Bazel 7.7.3, which reads WORKSPACE: the
// latest Bazel, which the tests otherwise get, does not (#157).
func workspaceBazel(t *testing.T) {
	t.Helper()
	t.Setenv("USE_BAZEL_VERSION", "7.7.3")
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func run(t *testing.T, files map[string]string) (*model.Project, string) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p, dir
}

// summary renders a dependency as group:artifact:version kind scope
// managedBy unchecked @line.
func summary(d model.Dependency) string {
	s := d.Group + ":" + d.Artifact + ":" + d.Version
	for _, extra := range []string{d.Kind, d.Scope, d.ManagedBy, d.UncheckedReason} {
		if extra != "" && extra != model.KindLibrary {
			s += " " + extra
		}
	}
	if d.Source != nil {
		s += " @" + filepath.Base(d.Source.File) + ":" + strconv.Itoa(d.Source.Line)
	}
	return s
}

func deps(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		out = append(out, summary(d))
	}
	return out
}

func repoIDs(m model.Module) string {
	var ids []string
	for _, r := range m.Repositories {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ",")
}

func TestBzlmod(t *testing.T) {
	p, _ := run(t, map[string]string{"MODULE.bazel": `module(name = "app")
bazel_dep(name = "rules_jvm_external", version = "6.7")

GUAVA = "33.0.0-jre"
ext = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
ext.install(
    artifacts = [
        "com.google.guava:guava:%s" % GUAVA,   # formatted
        "junit:junit:" + JUNIT_VERSION,
        'org.scala-lang:scala-library:2.13.16',
        "io.netty:netty-tcnative:2.0.0:linux-x86_64@jar",
        "io.grpc:grpc-core:jar:1.60.0",
        "io.grpc:grpc-api:1.60.0:sources",
        "com.example:lib:jar:tests:1.0",
        "com.fasterxml.jackson.core:jackson-databind",
    ],
    boms = ["com.fasterxml.jackson:jackson-bom:2.17.0"],
)
ext.artifact(group = "org.slf4j", artifact = "slf4j-api", version = "2.0.9", testonly = True)
ext.install(name = "other", artifacts = ["{}:{}:{}".format("a", "b", "1")], repositories = ["https://user:secret@repo.example.com/maven2/"])
use_repo(ext, "maven")
`})
	if len(p.Modules) != 2 || p.Modules[0].Name != "maven" || p.Modules[1].Name != "other" {
		t.Fatalf("modules: %+v", p.Modules)
	}
	want := []string{
		"com.fasterxml.jackson:jackson-bom:2.17.0 bom @MODULE.bazel:17",
		"com.google.guava:guava:33.0.0-jre @MODULE.bazel:8",
		"junit:junit:${JUNIT_VERSION} unresolved name JUNIT_VERSION @MODULE.bazel:9",
		"org.scala-lang:scala-library:2.13.16 language @MODULE.bazel:10",
		"io.netty:netty-tcnative:2.0.0 @MODULE.bazel:11",
		"io.grpc:grpc-core:1.60.0 @MODULE.bazel:12",
		"io.grpc:grpc-api:1.60.0 @MODULE.bazel:13",
		"com.example:lib:1.0 @MODULE.bazel:14",
		"com.fasterxml.jackson.core:jackson-databind: bom com.fasterxml.jackson:jackson-bom @MODULE.bazel:15",
		"org.slf4j:slf4j-api:2.0.9 test @MODULE.bazel:19",
	}
	if got := deps(p.Modules[0]); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("deps:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if ids := repoIDs(p.Modules[0]); ids != "central" {
		t.Errorf("default repositories: %s", ids)
	}
	if got := deps(p.Modules[1]); len(got) != 1 || got[0] != "a:b:1 @MODULE.bazel:20" {
		t.Errorf("other: %v", got)
	}
	if ids := repoIDs(p.Modules[1]); ids != "https://repo.example.com/maven2" {
		t.Errorf("repository ID: %s", ids)
	}
}

func TestWorkspace(t *testing.T) {
	workspaceBazel(t)
	p, _ := run(t, map[string]string{"WORKSPACE": "load(\"@rules_jvm_external//:defs.bzl\", mi = \"maven_install\")\r\n" +
		"load(\"@rules_jvm_external//:specs.bzl\", \"maven\")\r\n" +
		"COMMON = [\"com.google.guava:guava:33.0.0-jre\"]\r\n" +
		"mi(\r\n" +
		"    artifacts = COMMON + [\r\n" +
		"        maven.artifact(\"junit\", \"junit\", \"4.13.2\", testonly = True),\r\n" +
		"        {\"group\": \"org.slf4j\", \"artifact\": \"slf4j-api\", \"version\": \"2.0.9\"},\r\n" +
		"        LOADED,\r\n" +
		"    ],\r\n" +
		"    repositories = [maven.repository(\"https://repo1.maven.org/maven2\"), \"https://jitpack.io\", \"m2Local\"],\r\n" +
		")\r\n" +
		"def deps():\r\n" +
		"    maven_install(artifacts = [\"a:b:1\"])\r\n"})
	if len(p.Modules) != 1 {
		t.Fatalf("modules: %+v", p.Modules)
	}
	want := "com.google.guava:guava:33.0.0-jre @WORKSPACE:3|junit:junit:4.13.2 test @WORKSPACE:6|org.slf4j:slf4j-api:2.0.9 @WORKSPACE:7"
	if got := strings.Join(deps(p.Modules[0]), "|"); got != want {
		t.Errorf("deps:\n%s\nwant\n%s", got, want)
	}
	if ids := repoIDs(p.Modules[0]); ids != "central,https://jitpack.io" {
		t.Errorf("repositories: %s", ids)
	}
	warnings := strings.Join(p.Warnings, "\n")
	for _, w := range []string{"WORKSPACE:8: artifacts entry could not be evaluated: unresolved name LOADED", "WORKSPACE:12: maven_install in a def block was not read", "WORKSPACE:10: the m2Local repository"} {
		if !strings.Contains(warnings, w) {
			t.Errorf("missing warning %q in\n%s", w, warnings)
		}
	}
}

func TestWorkspaceHasNoDefaultRepository(t *testing.T) {
	workspaceBazel(t)
	p, _ := run(t, map[string]string{"WORKSPACE.bazel": `maven_install(artifacts = ["a:b:1"])`, "WORKSPACE": `maven_install(artifacts = ["ignored:x:1"])`})
	if len(p.Modules) != 1 || len(p.Modules[0].Repositories) != 0 || p.Modules[0].Dependencies[0].Group != "a" {
		t.Errorf("got %+v", p.Modules)
	}
}

func TestUnevaluatedRepositories(t *testing.T) {
	p, _ := run(t, map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], repositories = REPOS)
`})
	m := p.Modules[0]
	if len(m.Repositories) != 0 || !strings.Contains(m.Dependencies[0].UncheckedReason, "repositories could not be evaluated") {
		t.Errorf("got %+v", m)
	}
}

func TestIncludeAndModuleAndWorkspace(t *testing.T) {
	workspaceBazel(t)
	p, _ := run(t, map[string]string{
		"MODULE.bazel": `include("//bazel:java.MODULE.bazel")` + "\n" + `include("@other//:x.MODULE.bazel")`,
		"bazel/java.MODULE.bazel": `m = use_extension("@rules_jvm_external//:extensions.bzl", "maven", dev_dependency = True)
m.artifact(group = "a", artifact = "b", version = "1")
m.install(repositories = [])
m.from_toml(libs_versions_toml = "//:libs.versions.toml")
`,
		"WORKSPACE": `maven_install(artifacts = ["c:d:2"], repositories = ["https://repo1.maven.org/maven2/"])`,
	})
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name+"="+strings.Join(deps(m), ",")+"/"+repoIDs(m))
	}
	want := "maven=a:b:1 @java.MODULE.bazel:2/central|maven (WORKSPACE)=c:d:2 @WORKSPACE:1/central"
	if got := strings.Join(names, "|"); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "include of @other//:x.MODULE.bazel was not followed") || !strings.Contains(w, "from_toml") {
		t.Errorf("warnings: %s", w)
	}
}

func TestExtensionLabels(t *testing.T) {
	p, _ := run(t, map[string]string{"MODULE.bazel": `module(name = "rules_jvm_external")
a = use_extension(":extensions.bzl", "maven")
a.install(artifacts = ["a:b:1"])
b = use_extension("@other_rules//:extensions.bzl", "maven")
b.install(name = "not_rje", artifacts = ["c:d:1"])
c = use_extension("@@rules_jvm_external~6.7//:extensions.bzl", "maven")
c.install(name = "canonical", artifacts = ["e:f:1"])
`})
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	if strings.Join(names, ",") != "maven,canonical" {
		t.Errorf("modules: %v", names)
	}
}

func TestErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"MODULE.bazel": `bazel_dep(name = "rules_java", version = "8.0")`})
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), "bazel_dep") {
		t.Errorf("got %v", err)
	}
	write(t, dir, map[string]string{"MODULE.bazel": "maven.install(\n  artifacts = [\"a:b:1\",\n"})
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), "MODULE.bazel:2: '[' is never closed") {
		t.Errorf("got %v", err)
	}
}

func TestDetect(t *testing.T) {
	for _, name := range markers {
		dir := t.TempDir()
		write(t, dir, map[string]string{name: ""})
		if !(Extractor{}).Detect(dir) {
			t.Errorf("%s not detected", name)
		}
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"sub/MODULE.bazel": "", "BUILD.bazel": ""})
	if (Extractor{}).Detect(dir) {
		t.Error("detected without a marker in the directory itself")
	}
}

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	p, _ := run(t, map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["com.google.guava:guava:32.0.0-jre", "junit:junit:" + V])
`})
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r != rjeCentral || g+":"+a != "com.google.guava:guava" {
			t.Errorf("unexpected lookup %s %s:%s", r.ID, g, a)
		}
		return []string{"32.0.0-jre", "33.0.0-jre"}, nil
	})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	if len(report.Errors) > 0 || len(report.Results) != 2 {
		t.Fatalf("report: %+v", report)
	}
	if r := report.Results[0]; r.Status != "outdated" || r.Major != "33.0.0-jre" {
		t.Errorf("guava: %+v", r)
	}
	if r := report.Results[1]; r.Status != "unchecked" || r.Reason != "unresolved name V" {
		t.Errorf("junit: %+v", r)
	}
}

// Maven Central keeps the build's spelling, and the default is
// rules_jvm_external's, without the trailing slash: the maven resolver
// before 7.1 names a repository by its URL as written, which a retry
// option for one repository ends with (#139).
func TestCentralAsWritten(t *testing.T) {
	for _, tc := range []struct{ name, repos, want string }{
		{"default", "", "https://repo1.maven.org/maven2"},
		{"with a slash", `, repositories = ["https://repo1.maven.org/maven2/"]`, "https://repo1.maven.org/maven2/"},
		{"without a slash", `, repositories = ["https://repo1.maven.org/maven2"]`, "https://repo1.maven.org/maven2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := run(t, map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"]` + tc.repos + `)
`})
			if len(p.Modules) != 1 || len(p.Modules[0].Repositories) != 1 {
				t.Fatalf("modules: %+v", p.Modules)
			}
			if r := p.Modules[0].Repositories[0]; r.ID != "central" || r.URL != tc.want {
				t.Errorf("repository %+v, want central %s", r, tc.want)
			}
		})
	}
}
