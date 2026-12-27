package bleep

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
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// render lists a module's dependencies as "g:a:v kind scope line [managed|unchecked]".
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

func extractYAML(t *testing.T, yaml string) *model.Project {
	t.Helper()
	dir := write(t, map[string]string{"bleep.yaml": yaml})
	// No user home or environment: the machine's must not change the result.
	p, err := Extractor{}.extract(dir, extract.Options{}, "linux", "", noEnv)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func modules(p *model.Project) map[string][]string {
	out := map[string][]string{}
	for _, m := range p.Modules {
		out[m.Name] = render(m)
	}
	return out
}

func TestExtract(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       map[string][]string
	}{
		{
			name: "string forms",
			yaml: `$version: 1.0.0-M16
projects:
  app:
    scala:
      version: 2.13.16
    platform:
      name: jvm
    dependencies:
      - org.typelevel::cats-core:2.13.0   # binary
      - org.scalameta:::semanticdb-scalac:4.13.4
      - com.typesafe:config:1.4.3
      - "org.slf4j:slf4j-api:2.0.17"
`,
			want: map[string][]string{
				"app": {
					"org.scala-lang:scala-library:2.13.16 language @5",
					"org.typelevel:cats-core_2.13:2.13.0 @9",
					"org.scalameta:semanticdb-scalac_2.13.16:4.13.4 @10",
					"com.typesafe:config:1.4.3 @11",
					"org.slf4j:slf4j-api:2.0.17 @12",
				},
				"bleep build": {"build.bleep:bleep-core_3:1.0.0-M16 build @1"},
			},
		},
		{
			name: "map forms and scalar list",
			yaml: `$version: 1.0.0-M16
projects:
  app:
    scala: {version: 3.7.1}
    dependencies:
      - module: ch.epfl.scala::libdaemon:0.0.12
        for3Use213: true
      - configuration: provided
        module: io.quarkus:quarkus-bootstrap-core:3.15.1
      - module: com.lihaoyi::os-lib:0.11.4
        forceJvm: true
  single:
    dependencies: ch.epfl.scala:scalafix-interfaces:0.14.9
  one-map:
    dependencies:
      configuration: provided
      module: org.scala-sbt:sbt:1.5.8
`,
			want: map[string][]string{
				"app": {
					"org.scala-lang:scala3-library_3:3.7.1 language @4",
					"ch.epfl.scala:libdaemon_2.13:0.0.12 @6",
					"io.quarkus:quarkus-bootstrap-core:3.15.1 provided @8",
					"com.lihaoyi:os-lib_3:0.11.4 @10",
				},
				"single":      {"ch.epfl.scala:scalafix-interfaces:0.14.9 @13"},
				"one-map":     {"org.scala-sbt:sbt:1.5.8 provided @16"},
				"bleep build": {"build.bleep:bleep-core_3:1.0.0-M16 build @1"},
			},
		},
		{
			name: "templates and cross",
			yaml: `$version: 1.0.0-M16
projects:
  mylib:
    extends: template-cross
    dependencies:
      - org.typelevel::cats-core:2.13.0
  mylib-test:
    dependsOn: mylib
    extends: [template-cross, template-test]
    dependencies:
      - org.scalameta::munit:1.0.0
templates:
  template-test:
    isTestProject: true
  template-common:
    platform:
      name: jvm
  template-cross:
    extends: template-common
    cross:
      jvm213:
        scala:
          version: 2.13.18
        dependencies:
          - org.scala-lang.modules::scala-collection-compat:2.13.0
      js3:
        scala:
          version: 3.7.1
        platform:
          name: js
          jsVersion: 1.19.0
`,
			want: map[string][]string{
				"mylib@jvm213": {
					"org.scala-lang:scala-library:2.13.18 language @23",
					"org.scala-lang.modules:scala-collection-compat_2.13:2.13.0 @25",
					"org.typelevel:cats-core_2.13:2.13.0 @6",
				},
				"mylib@js3": {
					"org.scala-lang:scala3-library_3:3.7.1 language @28",
					"org.typelevel:cats-core_sjs1_3:2.13.0 @6",
					"org.scala-js:scalajs-library_2.13:1.19.0 platform.jsVersion @31",
				},
				"mylib-test@jvm213": {
					"org.scala-lang:scala-library:2.13.18 language @23",
					"org.scala-lang.modules:scala-collection-compat_2.13:2.13.0 test @25",
					"org.scalameta:munit_2.13:1.0.0 test @11",
				},
				"mylib-test@js3": {
					"org.scala-lang:scala3-library_3:3.7.1 language @28",
					"org.scalameta:munit_sjs1_3:1.0.0 test @11",
					"org.scala-js:scalajs-library_2.13:1.19.0 platform.jsVersion @31",
				},
				"bleep build": {"build.bleep:bleep-core_3:1.0.0-M16 build @1"},
			},
		},
		{
			name: "native, boms, placeholders and unchecked",
			yaml: `$version: 1.0.0-M16
projects:
  native:
    scala:
      version: 3.7.1
    platform:
      name: native
      nativeVersion: 0.5.8
    dependencies:
      - com.lihaoyi::utest:0.8.9
  js:
    scala:
      version: 3.7.1
    platform:
      name: js
    dependencies:
      - com.lihaoyi::utest:0.8.9
  java:
    boms:
      - io.quarkus:quarkus-bom:3.20.0
    dependencies:
      - io.quarkus:quarkus-core
      - build.bleep:bleep-plugin-dynver_3:${BLEEP_VERSION}
      - org.example:thing:${UNKNOWN}
      - org.typelevel::cats-core:2.13.0
      - module: com.github.sbt:sbt-native-packager:1.11.1
        isSbtPlugin: true
  plain:
    dependencies:
      - org.example:no-version
      - not-a-coordinate
`,
			want: map[string][]string{
				"native": {
					"org.scala-lang:scala3-library_3:3.7.1 language @5",
					"com.lihaoyi:utest_native0.5_3:0.8.9 @10",
					"org.scala-native:nativelib_native0.5_3:0.5.8 platform.nativeVersion @8",
				},
				"js": {
					"org.scala-lang:scala3-library_3:3.7.1 language @13",
					"com.lihaoyi:utest:0.8.9 @17 unchecked(Scala.js project without platform.jsVersion)",
				},
				"java": {
					"io.quarkus:quarkus-bom:3.20.0 bom @20",
					"io.quarkus:quarkus-core: @22 managed(bom io.quarkus:quarkus-bom)",
					"build.bleep:bleep-plugin-dynver_3:1.0.0-M16 @23",
					"org.example:thing:${UNKNOWN} @24 unchecked(unresolved placeholder in version ${UNKNOWN})",
					"org.typelevel:cats-core:2.13.0 @25 unchecked(Scala dependency in a project without a Scala version)",
					"com.github.sbt:sbt-native-packager:1.11.1 plugin @26 unchecked(sbt plugin artifact names are not computed)",
				},
				"plain": {
					"org.example:no-version: @30 unchecked(no version and no BOM)",
					":not-a-coordinate: @31 unchecked(not a valid dependency string)",
				},
				"bleep build": {"build.bleep:bleep-core_3:1.0.0-M16 build @1"},
			},
		},
		{
			name: "placeholder bleep version",
			yaml: "$version: BLEEP_LATEST_VERSION\nprojects:\n  a:\n    kotlin:\n      version: 2.3.21\n",
			want: map[string][]string{
				"a":           {"org.jetbrains.kotlin:kotlin-stdlib:2.3.21 language @5"},
				"bleep build": {"build.bleep:bleep-core_3:BLEEP_LATEST_VERSION build @1 unchecked($version is not a release number)"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := modules(extractYAML(t, tc.yaml))
			if !reflect.DeepEqual(got, tc.want) {
				for name, deps := range got {
					t.Logf("%s:\n  %s", name, strings.Join(deps, "\n  "))
				}
				t.Fatal("mismatch")
			}
		})
	}
}

func TestModuleOrderAndScala(t *testing.T) {
	p := extractYAML(t, "projects:\n  b:\n    scala:\n      version: 2.12.20\n  a: {}\n")
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	if !reflect.DeepEqual(names, []string{"b", "a", "bleep build"}) {
		t.Fatal(names)
	}
	if m := p.Modules[0]; m.ScalaVersion != "2.12.20" || m.ScalaBinaryVersion != "2.12" {
		t.Fatal(m)
	}
	if p.Tool != "bleep" || p.SchemaVersion != model.SchemaVersion || !filepath.IsAbs(p.Root) || p.Modules[0].Dependencies[0].Source.File != filepath.Join(p.Root, "bleep.yaml") {
		t.Fatal(p)
	}
	if d := p.Modules[2].Dependencies[0]; d.UncheckedReason != "bleep.yaml has no $version" {
		t.Fatal(d)
	}
}

func TestRepositories(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       []model.Repository
		warnings   int
	}{
		{"default", "projects:\n  a: {}\n", []model.Repository{model.MavenCentral}, 0},
		{"declared", `resolvers:
  - https://user:secret@repo.example.com/maven
  - name: company
    type: maven
    uri: https://artifactory.example.com/libs-release
  - type: ivy
    uri: https://ivy.example.com/releases
  - type: maven-folder
    path: ./repo
  - https://repo1.maven.org/maven2/
  - name: upper
    type: maven
    uri: HTTP://upper.example.com/m2
projects:
  a: {}
`, []model.Repository{
			{ID: "https://repo.example.com/maven", URL: "https://repo.example.com/maven", URLUserinfo: true},
			{ID: "company", URL: "https://artifactory.example.com/libs-release"},
			{ID: "https://ivy.example.com/releases", URL: "https://ivy.example.com/releases", Layout: "ivy"},
			{ID: "https://repo1.maven.org/maven2/", URL: "https://repo1.maven.org/maven2/"},
			// The scheme as written, which coursier before 2.1.27 compares (#120).
			{ID: "upper", URL: "HTTP://upper.example.com/m2"},
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractYAML(t, tc.yaml)
			extract.MoveUserinfo(p)
			if got := p.Modules[0].Repositories; !reflect.DeepEqual(got, tc.want) {
				t.Fatal(got)
			}
			if len(p.Warnings) != tc.warnings {
				t.Fatal(p.Warnings)
			}
			if got := p.Modules[len(p.Modules)-1].Repositories; !reflect.DeepEqual(got, []model.Repository{model.MavenCentral}) {
				t.Fatal(got)
			}
		})
	}
}

func TestDetect(t *testing.T) {
	if (Extractor{}).Detect(t.TempDir()) {
		t.Fatal("empty dir detected")
	}
	if !(Extractor{}).Detect(write(t, map[string]string{"bleep.yaml": "projects: {}\n"})) {
		t.Fatal("bleep.yaml not detected")
	}
	if (Extractor{}).Detect(write(t, map[string]string{"sub/bleep.yaml": "projects: {}\n"})) {
		t.Fatal("nested bleep.yaml detected")
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"malformed", "projects:\n  a:\n    dependencies: [x\n", "bleep.yaml: line 3: unterminated flow"},
		{"no projects", "$version: 1.0.0\n", "no projects declared"},
		{"missing template", "projects:\n  a:\n    extends: nope\n", "project a: reference to non-existing template nope"},
		{"template cycle", "projects:\n  a:\n    extends: t\ntemplates:\n  t:\n    extends: t\n", "template t extends itself"},
		{"bad resolver", "resolvers:\n  - type: p2\n    uri: x\nprojects:\n  a: {}\n", "line 2: resolver type"},
		{"bad dependency", "projects:\n  a:\n    dependencies:\n      - [x]\n", "line 4: dependency must be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, map[string]string{"bleep.yaml": tc.yaml})
			_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{}); err == nil {
		t.Fatal("missing bleep.yaml accepted")
	}
}

type versions map[string][]string

func (v versions) Versions(_ context.Context, r model.Repository, g, a string) ([]string, error) {
	return v[g+":"+a], nil
}

func TestEndToEnd(t *testing.T) {
	dir := write(t, map[string]string{"bleep.yaml": `$version: 1.0.0-M15
projects:
  core:
    scala:
      version: 3.7.1
    platform:
      name: jvm
    dependencies:
      - org.typelevel::cats-core:2.12.0
      - com.typesafe:config:1.4.3
      - org.example:local:${NOPE}
`})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	report := check.Run(t.Context(), p, check.Options{MetadataClient: versions{
		"org.scala-lang:scala3-library_3": {"3.7.1", "3.7.2"},
		"org.typelevel:cats-core_3":       {"2.12.0", "2.13.0"},
		"com.typesafe:config":             {"1.4.3"},
		"build.bleep:bleep-core_3":        {"1.0.0-M15", "1.0.0-M16"},
	}})
	if len(report.Errors) > 0 {
		t.Fatal(report.Errors)
	}
	got := map[string]string{}
	for _, r := range report.Results {
		got[r.Dependency.Group+":"+r.Dependency.Artifact] = r.Status + " " + r.Latest + r.Reason
	}
	want := map[string]string{
		"org.scala-lang:scala3-library_3": "outdated 3.7.2",
		"org.typelevel:cats-core_3":       "outdated 2.13.0",
		"com.typesafe:config":             "current ",
		"org.example:local":               "unchecked unresolved placeholder in version ${NOPE}",
		"build.bleep:bleep-core_3":        "outdated 1.0.0-M16",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestScalafmtVersion(t *testing.T) {
	dir := write(t, map[string]string{
		"bleep.yaml":     "$version: 0.0.12\nprojects:\n  app:\n    dependencies: com.lihaoyi::os-lib:0.10.0\n    scala:\n      version: 3.3.4\n",
		".scalafmt.conf": "version = \"3.8.3\"\n",
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	build := p.Modules[len(p.Modules)-1]
	if build.Name != buildModuleName || len(build.Dependencies) != 2 {
		t.Fatalf("build module %+v", build)
	}
	d := build.Dependencies[1]
	if d.Artifact != "scalafmt-core_2.13" || d.Version != "3.8.3" || d.Kind != model.KindBuildDep || d.Source.File != filepath.Join(p.Root, ".scalafmt.conf") || d.Source.Line != 1 {
		t.Fatalf("scalafmt %+v", d)
	}
}

func noEnv(string) (string, bool) { return "", false }

// Compiler plugins run on the JVM, whatever the project's platform, and
// come from templates too (#287).
func TestCompilerPlugins(t *testing.T) {
	p := extractYAML(t, `$version: 1.0.0-M16
projects:
  a:
    extends: base
    platform:
      name: js
      jsVersion: 1.19.0
    scala:
      compilerPlugins: org.example::plain:1.0
      version: 2.13.16
templates:
  base:
    scala:
      compilerPlugins:
        - org.typelevel:::kind-projector:0.13.3
        - org.example::none
`)
	want := []string{
		"org.scala-lang:scala-library:2.13.16 language @10",
		"org.example:plain_2.13:1.0 scala.compilerPlugins @9",
		"org.typelevel:kind-projector_2.13.16:0.13.3 scala.compilerPlugins @15",
		"org.example:none_2.13: scala.compilerPlugins @16 unchecked(no version)",
		"org.scala-js:scalajs-library_2.13:1.19.0 platform.jsVersion @7",
	}
	for _, m := range p.Modules {
		if got := render(m); m.Name == "a" && !reflect.DeepEqual(got, want) {
			t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}
