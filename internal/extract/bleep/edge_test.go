package bleep

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
)

func TestErrorsEdgeCases(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"not a map", "- a\n", "bleep.yaml: line 1: expected a map"},
		{"templates not a map", "templates: [a]\nprojects:\n  a: {}\n", "line 1: templates must be a map"},
		{"projects not a map", "projects: [a]\n", "line 1: projects must be a map"},
		{"project not a map", "projects:\n  a: [x]\n", "line 2: expected a project map"},
		{"extends not names", "projects:\n  a:\n    extends:\n      - {x: 1}\n", "line 4: extends must name templates"},
		{"field not a scalar", "projects:\n  a:\n    scala:\n      version: [3]\n", "line 4: scala.version must be a scalar"},
		{"cross not a map", "projects:\n  a:\n    cross: [x]\n", "line 3: cross must be a map"},
		{"bad cross project", "projects:\n  a:\n    cross:\n      jvm3: [x]\n", "line 4: expected a project map"},
		{"bad template", "projects:\n  a:\n    extends: t\ntemplates:\n  t: [x]\n", "project a: line 5: expected a project map"},
		{"missing cross template", "projects:\n  a:\n    cross:\n      jvm3:\n        extends: nope\n", "project a@jvm3: reference to non-existing template nope"},
		{"dependency map without module", "projects:\n  a:\n    dependencies:\n      - {forceJvm: true}\n", "line 4: dependency map needs module"},
		{"bad bom", "projects:\n  a:\n    boms:\n      - [x]\n", "line 4: dependency must be"},
		{"resolver without uri", "resolvers:\n  - name: x\n    type: maven\nprojects:\n  a: {}\n", "line 2: resolver needs a URI"},
		{"relative resolver", "resolvers:\n  - repo.example.com/m2\nprojects:\n  a: {}\n", "line 2: resolver needs a URI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, map[string]string{"bleep.yaml": tc.yaml})
			_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestDependencyEdgeCases(t *testing.T) {
	p := extractYAML(t, `$version: v1-dev
resolvers:
  - type: maven-folder
    path: /tmp/m2
  - name: secret
    type: maven
    uri: https://user:pass@repo.example.com/m2
projects:
  js:
    scala: {version: 3.3.4}
    platform: {name: js}
    dependencies: [org::a:1]
  native:
    scala: {version: 2.13.16}
    platform: {name: native, nativeVersion: 0.5.6}
    dependencies:
      - org::b:1
      - {module: "org::c:1", forceJvm: true}
      - {module: "org::d:1", for213Use3: true}
  wasm:
    scala: {version: 3.3.4}
    platform: {name: wasm}
    dependencies: [org::e:1]
  java:
    isTestProject: true
    dependencies:
      - org::f:1
      - "org:g:${SCALA_VERSION}"
      - "a:b:c:d:e:f"
      - ":x:1"
      - {module: "org:h:1", isSbtPlugin: true, configuration: provided}
      - org:i
`)
	want := map[string][]string{
		"js":     {"org.scala-lang:scala3-library_3:3.3.4 language @10", "org:a:1 @12 unchecked(Scala.js project without platform.jsVersion)"},
		"native": {"org.scala-lang:scala-library:2.13.16 language @14", "org:b_native0.5_2.13:1 @17", "org:c_2.13:1 @18", "org:d_native0.5_3:1 @19", "org.scala-native:nativelib_native0.5_2.13:0.5.6 platform.nativeVersion @15"},
		"wasm":   {"org.scala-lang:scala3-library_3:3.3.4 language @21", "org:e:1 @23 unchecked(unknown platform wasm)"},
		"java": {
			"org:f:1 test @27 unchecked(Scala dependency in a project without a Scala version)",
			"org:g:${SCALA_VERSION} test @28 unchecked(unresolved placeholder in version ${SCALA_VERSION})",
			":a:b:c:d:e:f: test @29 unchecked(not a valid dependency string)",
			"::x:1:1 test @30 unchecked(not a valid dependency string)",
			"org:h:1 plugin provided @31 unchecked(sbt plugin artifact names are not computed)",
			"org:i: test @32 unchecked(no version and no BOM)",
		},
		"bleep build": {"build.bleep:bleep-core_3:v1-dev build @1 unchecked($version is not a release number)"},
	}
	if got := modules(p); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	extract.MoveUserinfo(p)
	repos := p.Modules[0].Repositories
	if len(repos) != 2 || repos[0].ID != "secret" || repos[0].URL != "https://repo.example.com/m2" || repos[1].ID != "central" {
		t.Errorf("repositories %+v", repos)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "local resolver /tmp/m2 is not searched") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

func TestPlatformBinary(t *testing.T) {
	for in, want := range map[string]string{"1.16.0": "1", "0.4.17": "0.4", "0.5": "0.5", "0": "0", "": ""} {
		if got := platformBinary(in); got != want {
			t.Errorf("platformBinary(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDepKeyAndUnion(t *testing.T) {
	n, err := yamlite.Parse([]byte("- a:b:1\n- {module: 'a:c:1', forceJvm: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := depKey(n.Items[0]) + "|" + depKey(n.Items[1]); got != "a:b:1|module=a:c:1,forceJvm=true" {
		t.Errorf("depKey %q", got)
	}
	// Templates merge dependency lists without duplicates; a cross
	// template's settings are merged into the project's cross entries.
	p := extractYAML(t, `projects:
  a:
    extends: [t1, t2]
    dependencies: [x:y:1]
    cross:
      jvm3:
        scala: {version: 3.3.4}
templates:
  t1:
    dependencies: [x:y:1, x:z:1]
    cross:
      jvm3:
        dependencies: [x:w:1]
      jvm213:
        scala: {version: 2.13.16}
  t2:
    scala: {version: 2.12.20}
`)
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name+"="+m.ScalaVersion+"/"+itoa(len(m.Dependencies)))
	}
	if got := strings.Join(names, " "); got != "a@jvm3=3.3.4/4 a@jvm213=2.13.16/3 bleep build=/1" {
		t.Errorf("modules %s", got)
	}
}

func itoa(n int) string { return string(rune('0' + n)) }

func TestDetectDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bleep.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if (Extractor{}).Detect(dir) || (Extractor{}).Name() != "bleep" {
		t.Error("a bleep.yaml directory was detected")
	}
}
