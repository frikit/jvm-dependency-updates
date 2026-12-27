package bld

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func render(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		s := fmt.Sprintf("%s:%s:%s", d.Group, d.Artifact, d.Version)
		for _, extra := range []string{d.Kind, d.Scope} {
			if extra != "" {
				s += " " + extra
			}
		}
		if d.Source != nil {
			s += fmt.Sprintf(" @%d", d.Source.Line)
		}
		if d.ManagedBy != "" {
			s += " managed(" + d.ManagedBy + ")"
		}
		if d.UncheckedReason != "" {
			s += " unchecked(" + d.UncheckedReason + ")"
		}
		out = append(out, s)
	}
	return out
}

const buildClass = "src/bld/java/com/example/AppBuild.java"

func extractFiles(t *testing.T, files map[string]string) (*model.Project, map[string][]string) {
	t.Helper()
	// No user home or environment: the machine's must not change the result.
	p, err := Extractor{}.extract(write(t, files), extract.Options{}, "", noEnv)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, m := range p.Modules {
		got[m.Name] = render(m)
	}
	return p, got
}

func TestBuildClass(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"bld": "#!/bin/sh\n",
		buildClass: `package com.example;

import rife.bld.Project;
import java.util.List;
import static rife.bld.dependencies.Repository.*;
import static rife.bld.dependencies.Scope.*;

public class AppBuild extends Project {
    static final String JACKSON = "2.19.1";
    private final VersionNumber junit = version(5, 13, 1);

    public AppBuild() {
        pkg = "com.example";
        repositories = List.of(MAVEN_CENTRAL, RIFE2_RELEASES, repository("https://user:pw@repo.example.com/maven"), MY_REPO);

        // scope(compile).include(dependency("commented", "out", "1"));
        /* dependency("block", "comment", "1") */
        scope(compile)
            .include(dependency("com.uwyn.rife2", "rife2", version(1, 9, 1)))
            .include(dependency("com.fasterxml.jackson.core", "jackson-databind", JACKSON))
            .include(dependency("org.json:json:20250517"))
            .include(module("org.slf4j", "slf4j-api", version(2, 0, 17, "beta1")))
            .include(dependency("com.example", "computed", computeVersion()))
            .include(dependency("com.example", "unknown", someVar))
            .include(local("lib/compile/custom.jar"));
        scope(Scope.test)
            .include(dependency("org.junit.jupiter", "junit-jupiter", junit))
            .include(dependency("org.junit.platform",
                                "junit-platform-console-standalone",
                                version(1, 13)));
        scope(provided).include(dependency("jakarta.servlet", "jakarta.servlet-api", version(6)));
        scope(runtime).include(dependency("org.postgresql:postgresql:42.7.7:sources@jar"));
        scope(standalone).include(dependency("org.eclipse.jetty.ee10", "jetty-ee10", "12.0.22"));
        scope(compile).include(bom("org.junit", "junit-bom", "5.13.1"));
        scope(test).include(dependency("org.junit.jupiter", "junit-jupiter-params"));
        var snap = dependency("com.example", "snap", snapshot(1, 2));
    }

    public Dependency dependency(String a, String b, String c) { return null; }
    void run(String s) { switch (s) { case "local" -> local(); } }
}
`,
	})
	want := []string{
		"com.uwyn.rife2:rife2:1.9.1 compile @19",
		"com.fasterxml.jackson.core:jackson-databind:2.19.1 compile @20",
		"org.json:json:20250517 compile @21",
		"org.slf4j:slf4j-api:2.0.17-beta1 compile @22",
		"com.example:computed: compile @23 unchecked(version computed by code: expression computeVersion())",
		"com.example:unknown: compile @24 unchecked(version computed by code: unresolved variable someVar)",
		":lib/compile/custom.jar: compile @25 unchecked(local file dependency)",
		"org.junit.jupiter:junit-jupiter:5.13.1 test @27",
		"org.junit.platform:junit-platform-console-standalone:1.13 test @28",
		"jakarta.servlet:jakarta.servlet-api:6 provided @31",
		"org.postgresql:postgresql:42.7.7 runtime @32",
		"org.eclipse.jetty.ee10:jetty-ee10:12.0.22 standalone @33",
		"org.junit:junit-bom:5.13.1 bom compile @34",
		"org.junit.jupiter:junit-jupiter-params: test @35 managed(bom org.junit:junit-bom)",
		"com.example:snap:1.2-SNAPSHOT @36",
	}
	if g := got[buildClass]; !reflect.DeepEqual(g, want) {
		t.Fatalf("got:\n  %s", strings.Join(g, "\n  "))
	}
	wantRepos := []model.Repository{
		{ID: "MAVEN_CENTRAL", URL: "https://repo1.maven.org/maven2/"},
		{ID: "RIFE2_RELEASES", URL: "https://repo.rife2.com/releases/"},
		{ID: "https://repo.example.com/maven", URL: "https://repo.example.com/maven", URLUserinfo: true},
	}
	extract.MoveUserinfo(p)
	if r := p.Modules[0].Repositories; !reflect.DeepEqual(r, wantRepos) {
		t.Fatal(r)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "MY_REPO") {
		t.Fatal(p.Warnings)
	}
	if len(p.Modules) != 1 || p.Tool != "bld" {
		t.Fatal(p.Modules)
	}
}

func TestNoVersionWithoutBOMAndNoRepositories(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"bld":      "",
		buildClass: "class B { B() { scope(compile).include(dependency(\"a\", \"b\")); } }\n",
	})
	if !reflect.DeepEqual(got[buildClass], []string{"a:b: compile @1 unchecked(no version declared)"}) || p.Modules[0].Repositories != nil {
		t.Fatal(got, p.Modules[0].Repositories)
	}
}

func TestWrapper(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"lib/bld/bld-wrapper.properties": `bld.downloadExtensionJavadoc=false
bld.extension-antlr=com.uwyn.rife2:bld-antlr4:1.4.5
bld.extension-multi=com.uwyn.rife2:bld-archive:0.6.5, \
  com.uwyn.rife2:bld-tests-badge:1.6.5
bld.extension-bad=not-a-coordinate
bld.repositories=MAVEN_CENTRAL,RIFE2_RELEASES,company,unknown
bld.repo.company=https://user:secret@repo.company.com/maven
bld.sourceDirectories=build/java
bld.version=3.0.1
`,
		"build/java/Other.java": "class Other { void x() { scope(test).include(dependency(\"org.junit.jupiter:junit-jupiter:5.13.1\")); } }\n",
	})
	want := map[string][]string{
		"build/java/Other.java": {"org.junit.jupiter:junit-jupiter:5.13.1 test @1"},
		"bld":                   {"com.uwyn.rife2:bld:3.0.1 build @9"},
		"bld extensions": {
			"com.uwyn.rife2:bld-antlr4:1.4.5 plugin bld.extension-antlr @2",
			"com.uwyn.rife2:bld-archive:0.6.5 plugin bld.extension-multi @3",
			"com.uwyn.rife2:bld-tests-badge:1.6.5 plugin bld.extension-multi @3",
			":not-a-coordinate: plugin bld.extension-bad @5 unchecked(cannot read coordinates not-a-coordinate)",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	extract.MoveUserinfo(p)
	for _, m := range p.Modules {
		switch m.Name {
		case "bld":
			if !reflect.DeepEqual(m.Repositories, []model.Repository{model.MavenCentral}) {
				t.Fatal(m.Repositories)
			}
		case "bld extensions":
			want := []model.Repository{
				{ID: "MAVEN_CENTRAL", URL: "https://repo1.maven.org/maven2/"},
				{ID: "RIFE2_RELEASES", URL: "https://repo.rife2.com/releases/"},
				{ID: "company", URL: "https://repo.company.com/maven", URLUserinfo: true},
			}
			if !reflect.DeepEqual(m.Repositories, want) {
				t.Fatal(m.Repositories)
			}
		}
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], `"unknown"`) {
		t.Fatal(p.Warnings)
	}
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		files map[string]string
		want  bool
	}{
		{map[string]string{"lib/bld/bld-wrapper.properties": ""}, true},
		{map[string]string{"bld": "", "src/bld/java/A.java": ""}, true},
		{map[string]string{"bld": ""}, false},
		{map[string]string{"src/bld/java/A.java": ""}, false},
	} {
		if got := (Extractor{}).Detect(write(t, tc.files)); got != tc.want {
			t.Errorf("%v: %v", tc.files, got)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"unterminated string", map[string]string{"bld": "", buildClass: "class A {\n String s = \"open;\n}\n"}, "AppBuild.java: line 2: unterminated string"},
		{"unterminated call", map[string]string{"bld": "", buildClass: "class A { void x() { dependency(\"a\", \"b\"; } }\n"}, "AppBuild.java:1: unterminated dependency(...) call"},
		{"nothing", map[string]string{"bld": "", buildClass: "class A {}\n"}, "no dependencies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extractor{}.Extract(t.Context(), write(t, tc.files), extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

type versions map[string][]string

func (v versions) Versions(_ context.Context, r model.Repository, g, a string) ([]string, error) {
	return v[g+":"+a], nil
}

func TestEndToEnd(t *testing.T) {
	dir := write(t, map[string]string{
		"lib/bld/bld-wrapper.properties": "bld.version=3.0.0\nbld.repositories=MAVEN_CENTRAL\nbld.extension-jacoco=com.uwyn.rife2:bld-jacoco-report:0.9.10\n",
		buildClass: `class AppBuild extends Project {
  AppBuild() {
    repositories = List.of(MAVEN_CENTRAL);
    scope(compile).include(dependency("com.uwyn.rife2", "rife2", version(1, 9, 0)));
    scope(test).include(dependency("org.junit.jupiter", "junit-jupiter", version(5, 13, 1)));
    scope(compile).include(local("lib/x.jar"));
  }
}
`,
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	report := check.Run(t.Context(), p, check.Options{MetadataClient: versions{
		"com.uwyn.rife2:rife2":             {"1.9.0", "1.9.1"},
		"org.junit.jupiter:junit-jupiter":  {"5.13.1"},
		"com.uwyn.rife2:bld":               {"3.0.0", "3.0.1"},
		"com.uwyn.rife2:bld-jacoco-report": {"0.9.10"},
	}})
	if len(report.Errors) > 0 {
		t.Fatal(report.Errors)
	}
	got := map[string]string{}
	for _, r := range report.Results {
		got[r.Dependency.Group+":"+r.Dependency.Artifact] = r.Status + " " + r.Latest + r.Reason
	}
	want := map[string]string{
		"com.uwyn.rife2:rife2":             "outdated 1.9.1",
		"org.junit.jupiter:junit-jupiter":  "current ",
		":lib/x.jar":                       "unchecked local file dependency",
		"com.uwyn.rife2:bld":               "outdated 3.0.1",
		"com.uwyn.rife2:bld-jacoco-report": "current ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func noEnv(string) (string, bool) { return "", false }

// A method of another object is none of bld's helpers (#287).
func TestMethodsOfOtherObjects(t *testing.T) {
	_, got := extractFiles(t, map[string]string{"bld": "#!/bin/sh\n", buildClass: `package com.example;
public class AppBuild extends rife.bld.Project {
    public AppBuild() {
        jlinkOptions().module("com.example.app/com.example.Main");
        scope(compile).include(dependency("a", "read", version(1)), this.dependency("a:own:1"));
    }
}
`})
	var all []string
	for _, deps := range got {
		all = append(all, deps...)
	}
	if text := strings.Join(all, "\n"); strings.Contains(text, "Main") || !strings.Contains(text, "a:read:1") || !strings.Contains(text, "a:own:1") {
		t.Errorf("got %q", all)
	}
}
