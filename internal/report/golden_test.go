package report

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// annotated has a row of every status and every annotation: failed
// repositories, Scala labels, needs Maven and Scala, relocation, managed, Gradle
// plugin markers, build dependencies and the default kind.
func annotated() *check.Report {
	p := &model.Project{SchemaVersion: 1, Tool: "maven", ToolVersion: "3.8.8", Warnings: []string{"pom.xml: profile dev not read"},
		Modules: []model.Module{{Name: "core", Dependencies: []model.Dependency{},
			Repositories: []model.Repository{{ID: "corp", URL: "https://reader:pass@repo.example/m2?token=t"}, model.MavenCentral}}}}
	row := func(a, v, status string) check.Result {
		return check.Result{Module: "core", Status: status, Dependency: model.Dependency{Group: "org.test", Artifact: a, Version: v, Kind: model.KindLibrary}}
	}
	cats := row("cats-core_2.13", "2.9.0", "outdated")
	cats.Dependency.Name, cats.Dependency.Scope = "cats-core", "compile"
	cats.Patch, cats.Minor, cats.Latest, cats.RepositoryID = "2.9.1", "2.13.0", "2.13.0", "central"
	cats.FailedRepositories = []string{"corp"}
	cats.CrossArtifacts = []string{"org.test:cats-core_3"}
	cats.RequiresScala = map[string][]string{"2.13.0": {"2.13.18", "3.9.0"}}
	scala3 := row("scala3-library_3", "3.3.1", "current")
	scala3.Dependency.Name, scala3.Dependency.Kind, scala3.RepositoryID = "scala3-library", model.KindScala, "central"
	scala3.ScalaVersions = []string{"3.3.1"}
	compiler := row("maven-compiler-plugin", "3.11.0", "outdated")
	compiler.Dependency.Kind, compiler.Dependency.Scope = model.KindPlugin, "build"
	compiler.Patch, compiler.Minor, compiler.Major, compiler.Latest, compiler.RepositoryID = "3.11.1", "3.15.0", "4.0.0", "4.0.0", "central"
	compiler.RequiresMaven = map[string]string{"3.15.0": "3.9.0", "4.0.0": "4.0.0-rc-6"}
	hibernate := row("hibernate-core", "5.6.15.Final", "outdated")
	hibernate.Major, hibernate.Latest, hibernate.RepositoryID = "7.4.17.Final", "7.4.17.Final", "central"
	hibernate.Relocation = &metadata.Relocation{Group: "org.hibernate.orm", Artifact: "hibernate-core", Version: "7.4.17.Final"}
	marker := row("org.test.gradle.plugin", "1.0", "current")
	marker.Dependency.Group, marker.Dependency.Artifact = "org.test.lint", "org.test.lint.gradle.plugin"
	marker.Dependency.Kind, marker.RepositoryID = model.KindPlugin, "gradlePluginPortal"
	wrapper := row("gradle-tooling-api", "8.5", "outdated")
	wrapper.Dependency.Name, wrapper.Dependency.Kind = "gradle", model.KindBuildDep
	wrapper.Minor, wrapper.Latest, wrapper.RepositoryID = "8.14", "8.14", "gradle"
	owned := row("owned", "1.0", "managed")
	owned.Dependency.ManagedBy = "bom org.test:bom"
	gone := row("internal", "1", "missing")
	gone.Reason = "missing from declared repositories"
	dynamic := row("changing", "1.+", "unchecked")
	dynamic.Reason, dynamic.Dependency.Kind = "dynamic version", ""
	flavour := row("guava", "32.0.0-jre", "unchecked")
	flavour.Reason, flavour.RepositoryID = "newer versions use a different qualifier, e.g. 33.0.0-android", "central"
	flavour.FailedRepositories = []string{"corp"}
	failed := row("private", "2", "unchecked")
	failed.Reason = "repository lookup failed"
	return &check.Report{Project: p,
		Results: []check.Result{cats, scala3, compiler, hibernate, marker, wrapper, owned, gone, dynamic, flavour, failed},
		Errors:  []string{"org.test:private (corp): metadata request returned HTTP 500 (2 lookups, e.g. org.test:private; 2 results may be stale)"}}
}

// TestAnnotatedGolden pins every status and annotation in each format, and
// what text and markdown leave out without --show-current. Run
// go test ./internal/report -run AnnotatedGolden -update to rewrite them.
func TestAnnotatedGolden(t *testing.T) {
	for _, tc := range []struct {
		file, format string
		opts         Options
	}{
		{"annotated.text.golden", "text", Options{ShowCurrent: true}},
		{"annotated-default.text.golden", "text", Options{}},
		{"annotated.markdown.golden", "markdown", Options{ShowCurrent: true}},
		{"annotated-default.markdown.golden", "markdown", Options{}},
		{"annotated.json.golden", "json", Options{}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			var b bytes.Buffer
			if err := Write(&b, annotated(), tc.format, tc.opts); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", tc.file)
			if *update {
				if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if b.String() != string(want) {
				t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
			}
		})
	}
	// JSON lists every row whatever ShowCurrent says.
	var plain, shown bytes.Buffer
	if err := Write(&plain, annotated(), "json", Options{}); err != nil {
		t.Fatal(err)
	}
	if err := Write(&shown, annotated(), "json", Options{ShowCurrent: true, Color: true}); err != nil {
		t.Fatal(err)
	}
	if plain.String() != shown.String() {
		t.Error("JSON depends on the display options")
	}
}
