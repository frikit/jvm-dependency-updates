package mill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestParseDep(t *testing.T) {
	cases := []struct {
		in                          string
		group, name, version, cross string
		platform                    bool
	}{
		{"org.slf4j:slf4j-api:1.7.36", "org.slf4j", "slf4j-api", "1.7.36", "none", false},
		{"com.lihaoyi::os-lib:0.9.1", "com.lihaoyi", "os-lib", "0.9.1", "binary", false},
		{"org.scalameta:::semanticdb-scalac:4.8.0", "org.scalameta", "semanticdb-scalac", "4.8.0", "full", false},
		{"com.goyeau::mill-scalafix::0.6.0", "com.goyeau", "mill-scalafix", "0.6.0", "binary", true},
		{"org.lwjgl:lwjgl:3.3.1;classifier=natives-macos", "org.lwjgl", "lwjgl", "3.3.1", "none", false},
		{"org.a:plain:", "org.a", "plain", "", "none", false},
		{"org.a::cross:", "org.a", "cross", "", "binary", false},
		{"org.a::platform::", "org.a", "platform", "", "binary", true},
		{"org.a:cls:;classifier=x", "org.a", "cls", "", "none", false},
		{"org.a:bare", "org.a", "bare", "", "none", false},
	}
	for _, c := range cases {
		d, ok := parseDep(c.in)
		if !ok {
			t.Fatalf("%s: not parsed", c.in)
		}
		if d.group != c.group || d.name != c.name || d.version != c.version || d.cross != c.cross || d.platform != c.platform {
			t.Errorf("%s: got %+v", c.in, d)
		}
	}
	for _, bad := range []string{"", "org", "org:", "org::", ":name:1", "org::::name:1"} {
		if _, ok := parseDep(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestPhysical(t *testing.T) {
	d, _ := parseDep("com.goyeau::mill-scalafix::0.6.0")
	if got := d.physical("3.7.0", "3", "mill1").Artifact; got != "mill-scalafix_mill1_3" {
		t.Errorf("plugin artifact %s", got)
	}
	d, _ = parseDep("org.typelevel::cats-core:2.9.0")
	if got := d.physical("2.13.12", "2.13", "").Artifact; got != "cats-core_2.13" {
		t.Errorf("binary artifact %s", got)
	}
	d, _ = parseDep("org.scalameta:::semanticdb-scalac:4.8.0")
	if got := d.physical("2.13.12", "2.13", "").Artifact; got != "semanticdb-scalac_2.13.12" {
		t.Errorf("full artifact %s", got)
	}
}

func TestToModules(t *testing.T) {
	raw := `{"core.mvnDeps":["org.typelevel::cats-core:2.9.0"],"core.scalaVersion":"3.3.1",
	"core.test.mvnDeps":["org.scalameta::munit:0.7.29"],"core.test.scalaVersion":"3.3.1",
	"app.bomMvnDeps":["com.fasterxml.jackson:jackson-bom:2.15.0"],"app.repositories":["https://example.org/m2"],
	"app.mvnDeps":["org.typelevel::cats-core:2.9.0"]}`
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		t.Fatal(err)
	}
	mods, _ := toModules(values, "build.mill", nil)
	if len(mods) != 3 {
		t.Fatalf("modules %d", len(mods))
	}
	app, core, test := mods[0], mods[1], mods[2]
	if app.Dependencies[0].UncheckedReason == "" {
		t.Errorf("cross dep in Java module must be unchecked")
	}
	if app.Dependencies[1].Kind != "bom" || len(app.Repositories) != 2 {
		t.Errorf("app: %+v", app)
	}
	if lib := core.Dependencies[0]; lib.Artifact != "scala3-library_3" || lib.Version != "3.3.1" || lib.Kind != "language" || lib.Scope != "compile" {
		t.Errorf("core scala library: %+v", lib)
	}
	if core.Dependencies[1].Artifact != "cats-core_3" || core.Dependencies[1].Scope != "compile" {
		t.Errorf("core: %+v", core.Dependencies[1])
	}
	// core.test has core's scalaVersion, so it gets no Scala library row.
	if len(test.Dependencies) != 1 || test.Dependencies[0].Artifact != "munit_3" || test.Dependencies[0].Scope != "test" {
		t.Errorf("test module: %+v", test.Dependencies)
	}
	for _, d := range app.Dependencies {
		if d.Kind == "language" {
			t.Errorf("Java module got a Scala library: %+v", d)
		}
	}
}

// Dependencies without a string form keep their rows, with the artifact Mill
// resolves: .withDottyCompat takes the Scala 2.13 one, also in a module whose
// platform has a suffix (#264).
func TestDependenciesWithoutStringForm(t *testing.T) {
	object := func(name, cross string) string { return noStringForm("o", name, "1", cross) }
	mods := modulesFrom(t, `{"core.scalaVersion":"3.3.3","core.platformSuffix":"_sjs1","core.mvnDeps":["o:first:1",`+
		object("optional", `{"$type":"Constant","value":"","platformed":false}`)+`,`+
		object("binary", `{"$type":"Binary","platformed":true}`)+`,`+
		object("full", `{"$type":"Full","platformed":false}`)+`,`+
		object("compat", `{"$type":"Constant","value":"_2.13","platformed":false}`)+`,`+
		object("platform", `{"$type":"Constant","value":"_2.13","platformed":true}`)+`,"o:last:1"],
		"java.mvnDeps":[`+object("compat", `{"$type":"Constant","value":"_2.13","platformed":false}`)+`]}`)
	var got []string
	for _, d := range slices.Concat(mods["core"].Dependencies[1:], mods["java"].Dependencies) {
		got = append(got, d.Name+" "+d.Artifact+" "+d.CrossVersion+" "+d.UncheckedReason)
	}
	want := []string{"first first none ", "optional optional none ", "binary binary_sjs1_3 binary ", "full full_3.3.3 full ",
		"compat compat_2.13 constant ", "platform platform_sjs1_2.13 constant ", "last last none ", "compat compat_2.13 constant "}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A dependency without a version takes it from the BOMs of its module, also
// those a framework module adds, and has no version without one. The rows of
// one dependency with and without a classifier are one (#265).
func TestVersionlessAndClassifierDependencies(t *testing.T) {
	mods := modulesFrom(t, `{"core.scalaVersion":"2.13.12",
		"core.mvnDeps":["o:none:","o::cross:","o:cls:;classifier=x","o:set:1"],"core.bomMvnDeps":["b:bom:2","b::scala-bom:3"],
		"boot.mvnDeps":["o:none:"],"boot.mandatoryBomMvnDeps":["b:boot-bom:4"],
		"plain.mvnDeps":["o:none:"],
		"native.mvnDeps":["o:lwjgl:1","o:lwjgl:1;classifier=linux","o:lwjgl:1;classifier=macos","o:lwjgl:2;classifier=macos"],"native.runMvnDeps":["o:lwjgl:1"]}`)
	for module, want := range map[string][]string{
		"core": {"scala-library:2.13.12 ", "none: bom b:bom or b:scala-bom_2.13", "cross_2.13: bom b:bom or b:scala-bom_2.13",
			"cls: bom b:bom or b:scala-bom_2.13", "set:1 ", "bom:2 ", "scala-bom_2.13:3 "},
		"boot":   {"none: bom b:boot-bom", "boot-bom:4 "},
		"plain":  {"none: "},
		"native": {"lwjgl:1 ", "lwjgl:2 ", "lwjgl:1 "},
	} {
		var got []string
		for _, d := range mods[module].Dependencies {
			got = append(got, d.Artifact+":"+d.Version+" "+d.ManagedBy)
			if d.UncheckedReason != "" || d.Source == nil {
				t.Errorf("%s: %+v", module, d)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", module, got, want)
		}
	}
}

// kotlinVersion has a row as scalaVersion has, and the BOMs a module type of
// Mill's adds have rows; a test module repeats neither (#295).
func TestKotlinVersionAndFrameworkBOMs(t *testing.T) {
	mods := modulesFrom(t, `{
		"k.kotlinVersion":"2.0.0","k.mvnDeps":["o:n:1"],"k.mandatoryBomMvnDeps":["b:boot:3"],
		"k.test.kotlinVersion":"2.0.0","k.test.mvnDeps":["o:t:1","o:v:"],"k.test.mandatoryBomMvnDeps":["b:boot:3"],
		"other.kotlinVersion":"2.0.0","other.mvnDeps":[],"other.test.kotlinVersion":"2.1.0","other.test.mvnDeps":[],
		"same.kotlinVersion":"2.0.0","same.mvnDeps":["org.jetbrains.kotlin:kotlin-stdlib:2.0.0"],
		"managed.kotlinVersion":"2.0.0","managed.bomMvnDeps":["b:bom:1"],"managed.mvnDeps":["org.jetbrains.kotlin:kotlin-stdlib:"],
		"kmp.kotlinVersion":"2.0.0","kmp.jvm.kotlinVersion":"2.0.0","kmp.jvm.mvnDeps":["o:n:1"],"kmp.jvm.test.kotlinVersion":"2.0.0","kmp.jvm.test.mvnDeps":[],
		"both.kotlinVersion":"2.0.0","both.mvnDeps":[],"both.scalaVersion":"2.13.12"}`)
	for module, want := range map[string][]string{
		"k":          {"kotlin-stdlib:2.0.0 compile language ", "n:1 compile library ", "boot:3 import bom "},
		"k.test":     {"t:1 test library ", "v: test library bom b:boot"},
		"kmp":        nil,
		"kmp.jvm":    {"kotlin-stdlib:2.0.0 compile language ", "n:1 compile library "},
		"other":      {"kotlin-stdlib:2.0.0 compile language "},
		"other.test": {"kotlin-stdlib:2.1.0 test language "},
		"same":       {"kotlin-stdlib:2.0.0 compile library "},
		"managed":    {"kotlin-stdlib:2.0.0 compile language ", "kotlin-stdlib: compile library bom b:bom", "bom:1 import bom "},
		"both":       {"kotlin-stdlib:2.0.0 compile language ", "scala-library:2.13.12 compile language "},
	} {
		var got []string
		for _, d := range mods[module].Dependencies {
			got = append(got, d.Artifact+":"+d.Version+" "+d.Scope+" "+d.Kind+" "+d.ManagedBy)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", module, got, want)
		}
	}
}

// Of mandatoryMvnDeps, which module types of Mill's fill, the entries whose
// version the build sets have rows; not those Mill versions itself, those
// another row shows, and those a test module takes from its parent (#297).
func TestMandatoryDependencies(t *testing.T) {
	js3 := noStringForm("org.scala-js", "scalajs-library", "1.16.0", `{"$type":"Constant","value":"_2.13","platformed":false}`)
	mods := modulesFrom(t, `{
		"s.scalaVersion":"3.3.6","s.mandatoryMvnDeps":["org.scala-lang::scala3-library:3.3.6"],
		"s.test.scalaVersion":"3.3.6","s.test.mandatoryMvnDeps":["org.scala-lang::scala3-library:3.3.6","org.scalameta::munit::1.0.0","dev.zio::zio-test:2.1.0"],
		"j.test.mandatoryMvnDeps":["com.github.sbt.junit:jupiter-interface:0.13.3","org.junit.platform:junit-platform-launcher:","org.junit.jupiter:junit-jupiter-api:5.12.0"],
		"j.test.bomMvnDeps":["org.junit:junit-bom:5.12.0"],
		"j4.test.mvnDeps":["junit:junit:4.13.1","o:v:"],"j4.test.mandatoryMvnDeps":["com.github.sbt:junit-interface:0.13.2","junit:junit:4.13.1"],
		"tng.test.mvnDeps":["org.testng:testng:7.8.0"],"tng.test.mandatoryMvnDeps":["com.lihaoyi:mill-contrib-testng:1.4.2","org.testng:testng:7.9.0"],
		"g.mandatoryMvnDeps":["org.apache.groovy:groovy:4.0.24"],
		"g.test.mandatoryMvnDeps":["org.apache.groovy:groovy:4.0.24","org.spockframework:spock-core:2.3-groovy-4.0"],
		"k.kotlinVersion":"2.1.0","k.mvnDeps":[],"k.mandatoryMvnDeps":["org.jetbrains.kotlin:kotlin-stdlib-js:2.1.0"],
		"k.test.kotlinVersion":"2.1.0","k.test.mvnDeps":[],"k.test.mandatoryMvnDeps":["org.jetbrains.kotlin:kotlin-stdlib-js:2.1.0","org.jetbrains.kotlin:kotlin-test:2.1.0"],
		"js2.scalaVersion":"2.13.12","js2.scalacPluginMvnDeps":["org.scala-js:::scalajs-compiler:1.16.0"],
		"js2.mandatoryMvnDeps":["org.scala-lang:scala-library:2.13.12","org.scala-js::scalajs-library:1.16.0","org.scala-js::scalajs-scalalib:2.13.12+1.16.0"],
		"js3.scalaVersion":"3.3.6","js3.scalacPluginMvnDeps":["o:plugin:1"],"js3.mandatoryMvnDeps":["org.scala-lang::scala3-library::3.3.6",`+js3+`],
		"js3.test.scalaVersion":"3.3.6","js3.test.mandatoryMvnDeps":[`+js3+`,"org.scala-js:scalajs-test-bridge_2.13:1.16.0"],
		"n.scalaVersion":"3.3.6","n.scalacPluginMvnDeps":["org.scala-native:::nscplugin:0.5.4"],"n.mandatoryMvnDeps":["org.scala-native::nativelib::0.5.4","org.scala-native::scala3lib::3.3.6+0.5.4"]}`)
	for module, want := range map[string][]string{
		"s":        {"scala3-library_3:3.3.6:compile"},
		"s.test":   {"munit_3:1.0.0:test", "zio-test_3:2.1.0:test"},
		"j.test":   {"junit-jupiter-api:5.12.0:test", "junit-bom:5.12.0:import"},
		"j4.test":  {"junit:4.13.1:test", "v::test"},
		"tng.test": {"testng:7.8.0:test", "testng:7.9.0:test"},
		"g":        {"groovy:4.0.24:compile"},
		"g.test":   {"spock-core:2.3-groovy-4.0:test"},
		"k":        {"kotlin-stdlib:2.1.0:compile"},
		"k.test":   nil,
		"js2":      {"scala-library:2.13.12:compile", "scalajs-compiler_2.13.12:1.16.0:compiler-plugin"},
		"js3":      {"scala3-library_3:3.3.6:compile", "scalajs-library_2.13:1.16.0:compile", "plugin:1:compiler-plugin"},
		"js3.test": nil,
		"n":        {"scala3-library_3:3.3.6:compile", "nscplugin_3.3.6:0.5.4:compiler-plugin"},
	} {
		if got := rows(mods[module]); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", module, got, want)
		}
	}
}

// Compiler plugins, annotation and symbol processors and depManagement have
// rows of their own, which a test module does not repeat, and depManagement
// sets the missing version of the same dependency, type and classifier
// before a BOM does; a module without these tasks is read as before (#266).
func TestPluginProcessorAndManagementTasks(t *testing.T) {
	mods := modulesFrom(t, `{
		"core.scalaVersion":"2.13.12","core.mvnDeps":["o:managed:","o:managed:;classifier=x","o:other:"],"core.bomMvnDeps":["b:bom:2"],
		"core.depManagement":["o:managed:1","o:unused:;exclude=a:b"],
		"core.scalacPluginMvnDeps":["o:::kp:3","o:nov:"],"core.scalaDocPluginMvnDeps":["o:::kp:3","o:nov:","o:doc:4"],
		"core.test.scalaVersion":"2.13.12","core.test.mvnDeps":["o:managed:"],"core.test.depManagement":["o:managed:1"],
		"core.test.scalacPluginMvnDeps":["o:::kp:3","o:nov:","o:own:5"],"core.test.scalaDocPluginMvnDeps":["o:::kp:3","o:nov:","o:own:5"],
		"kt.kotlincPluginMvnDeps":["o:ser:6"],"kt.kotlinSymbolProcessors":["o:ksp:7"],"kt.annotationProcessorsMvnDeps":["o:ap:8","o:apb:"],"kt.bomMvnDeps":["b:bom:2"],
		"kt.depManagement":["o:apb:9"],
		"java.mvnDeps":["o:plain:1"]}`)
	for module, want := range map[string][]string{
		"core": {"scala-library:2.13.12 compile ", "managed:1 compile dependencyManagement", "managed: compile bom b:bom", "other: compile bom b:bom",
			"bom:2 import ", "managed:1 dependencyManagement ", "kp_2.13.12:3 compiler-plugin ", "nov: compiler-plugin ", "doc:4 compiler-plugin "},
		"core.test": {"managed:1 test dependencyManagement", "own:5 compiler-plugin "},
		"kt":        {"bom:2 import ", "apb:9 dependencyManagement ", "ser:6 compiler-plugin ", "ap:8 annotationProcessor ", "apb: annotationProcessor bom b:bom", "ksp:7 ksp "},
		"java":      {"plain:1 compile "},
	} {
		var got []string
		for _, d := range mods[module].Dependencies {
			got = append(got, d.Artifact+":"+d.Version+" "+d.Scope+" "+d.ManagedBy)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", module, got, want)
		}
	}
}

func TestDeclaredScalaLibraryIsNotDuplicated(t *testing.T) {
	raw := `{"core.mvnDeps":["org.scala-lang:scala-library:2.13.10"],"core.scalaVersion":"2.13.12"}`
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		t.Fatal(err)
	}
	mods, _ := toModules(values, "build.mill", nil)
	if len(mods) != 1 || len(mods[0].Dependencies) != 1 || mods[0].Dependencies[0].Version != "2.13.10" {
		t.Fatalf("%+v", mods)
	}
}

func TestRootModulePlatformAndRepoIDs(t *testing.T) {
	raw := `{"mvnDeps":["org.typelevel::cats-core:2.9.0"],"scalaVersion":"2.13.12",
	"js.mvnDeps":["org.typelevel::cats-core::2.9.0"],"js.scalaVersion":"2.13.12","js.platformSuffix":"_sjs1",
	"js.repositories":["https://reader:secret@repo.invalid/m2"]}`
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		t.Fatal(err)
	}
	mods, _ := toModules(values, "build.mill", nil)
	if len(mods) != 2 {
		t.Fatalf("modules: %+v", mods)
	}
	root, js := mods[0], mods[1]
	if root.Name != rootModule || root.Dependencies[0].Artifact != "scala-library" || root.Dependencies[1].Artifact != "cats-core_2.13" {
		t.Errorf("root: %+v", root)
	}
	if js.Dependencies[1].Artifact != "cats-core_sjs1_2.13" {
		t.Errorf("scala.js artifact %s", js.Dependencies[1].Artifact)
	}
	if id := js.Repositories[1].ID; id != "repo.invalid" {
		t.Errorf("repository ID %q, want the host", id)
	}
}

func TestRepoID(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"https://repo1.maven.org/maven2", "repo1.maven.org"},
		{"https://oss.sonatype.org/content/repositories/releases", "oss.sonatype.org"},
		{"https://reader:secret@repo.example.com/m2/", "repo.example.com"},
		// A password with an unencoded / or @ is removed whole, though
		// net/url reads part of it as host, port or path.
		{"https://reader:12/34@repo.example.com/m2/", "repo.example.com"},
		{"https://reader:se/cret@repo.example.com/m2/", "repo.example.com"},
		{"https://reader:se@cr/et@repo.example.com:8443/m2/", "repo.example.com:8443"},
		{"https://repo.example.com:443/m2/", "repo.example.com"},
		{"https://repo.example.com:8443/m2/", "repo.example.com:8443"},
		{"http://localhost:8081/repository/maven-public/", "localhost:8081"},
		{"file:///home/me/.m2/repository", "file:///home/me/.m2/repository"},
	}
	for _, c := range cases {
		if got := repoID(c.raw); got != c.want {
			t.Errorf("repoID(%s) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func modulesFrom(t *testing.T, raw string) map[string]model.Module {
	t.Helper()
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		t.Fatal(err)
	}
	out := map[string]model.Module{}
	mods, _ := toModules(values, "build.mill", nil)
	for _, m := range mods {
		out[m.Name] = m
	}
	return out
}

// rows lists a module's dependencies as "artifact:version:scope".
func rows(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		out = append(out, d.Artifact+":"+d.Version+":"+d.Scope)
	}
	return out
}

func TestTestModules(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want map[string]string // module -> rows joined by " "
	}{
		{
			name: "same scalaVersion as parent: no Scala library row",
			raw: `{"core.scalaVersion":"2.13.12","core.mvnDeps":["org.typelevel::cats-core:2.9.0"],
			"core.test.scalaVersion":"2.13.12","core.test.mvnDeps":["org.scalameta::munit:0.7.29"]}`,
			want: map[string]string{
				"core":      "scala-library:2.13.12:compile cats-core_2.13:2.9.0:compile",
				"core.test": "munit_2.13:0.7.29:test",
			},
		},
		{
			name: "different scalaVersion from parent: row kept",
			raw: `{"core.scalaVersion":"2.13.12","core.mvnDeps":["org.typelevel::cats-core:2.9.0"],
			"core.test.scalaVersion":"3.3.1","core.test.mvnDeps":["org.scalameta::munit:0.7.29"]}`,
			want: map[string]string{
				"core":      "scala-library:2.13.12:compile cats-core_2.13:2.9.0:compile",
				"core.test": "scala3-library_3:3.3.1:test munit_3:0.7.29:test",
			},
		},
		{
			name: "parent without scalaVersion: row kept",
			raw: `{"app.mvnDeps":["org.slf4j:slf4j-api:1.7.36"],
			"app.test.scalaVersion":"3.3.1","app.test.mvnDeps":["org.scalameta::munit:0.7.29"]}`,
			want: map[string]string{
				"app":      "slf4j-api:1.7.36:compile",
				"app.test": "scala3-library_3:3.3.1:test munit_3:0.7.29:test",
			},
		},
		{
			name: "parent not exported: row kept",
			raw:  `{"core.test.scalaVersion":"3.3.1","core.test.mvnDeps":["org.scalameta::munit:0.7.29"]}`,
			want: map[string]string{"core.test": "scala3-library_3:3.3.1:test munit_3:0.7.29:test"},
		},
		{
			name: "root module's test modules are test and test.*",
			raw: `{"scalaVersion":"3.3.6","mvnDeps":["org.typelevel::cats-core:2.13.0"],
			"test.scalaVersion":"3.3.6","test.mvnDeps":["org.scalameta::munit:1.1.0"],
			"test.integ.scalaVersion":"3.7.1","test.integ.mvnDeps":["org.scalameta::munit:1.1.0"]}`,
			want: map[string]string{
				rootModule:   "scala3-library_3:3.3.6:compile cats-core_3:2.13.0:compile",
				"test":       "munit_3:1.1.0:test",
				"test.integ": "scala3-library_3:3.7.1:test munit_3:1.1.0:test",
			},
		},
		{
			name: "top-level module named test without a root module stays compile",
			raw:  `{"test.scalaVersion":"3.3.6","test.mvnDeps":["org.scalameta::munit:1.1.0"]}`,
			want: map[string]string{"test": "scala3-library_3:3.3.6:compile munit_3:1.1.0:compile"},
		},
		{
			name: "testkit is not a test module",
			raw:  `{"scalaVersion":"3.3.6","mvnDeps":[],"testkit.scalaVersion":"3.3.6","testkit.mvnDeps":["org.scalameta::munit:1.1.0"]}`,
			want: map[string]string{
				rootModule: "scala3-library_3:3.3.6:compile",
				"testkit":  "scala3-library_3:3.3.6:compile munit_3:1.1.0:compile",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mods := modulesFrom(t, c.raw)
			if len(mods) != len(c.want) {
				t.Errorf("modules %v, want %d", mods, len(c.want))
			}
			for name, want := range c.want {
				if got := strings.Join(rows(mods[name]), " "); got != want {
					t.Errorf("%s:\n got %s\nwant %s", name, got, want)
				}
			}
		})
	}
}

func TestReadMillVersion(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		version  string
		fromFile string
	}{
		{"header", map[string]string{"build.mill": "//| mill-version: 1.4.1\npackage build\n"}, "1.4.1", "build.mill"},
		{"header with quotes and comment", map[string]string{"build.mill": "//| mill-version: \"1.4.1\" # pinned\n"}, "1.4.1", "build.mill"},
		{".mill-version wins over header", map[string]string{".mill-version": "0.11.13\n", "build.mill": "//| mill-version: 1.4.1\n"}, "0.11.13", ".mill-version"},
		{".mill-version wins over .config", map[string]string{".mill-version": "0.12.17", ".config/mill-version": "1.4.1"}, "0.12.17", ".mill-version"},
		{".config/mill-version wins over header", map[string]string{".config/mill-version": "0.12.17\r\n", "build.mill": "//| mill-version: 1.4.1\n"}, "0.12.17", ".config/mill-version"},
		{"only the first line", map[string]string{".mill-version": "1.4.1\nextra\n"}, "1.4.1", ".mill-version"},
		{"build.mill.yaml before header", map[string]string{"build.mill.yaml": "mill-version: 0.12.17\n", "build.mill": "//| mill-version: 1.4.1\n"}, "0.12.17", "build.mill.yaml"},
		{"header of build.sc", map[string]string{"build.sc": "//| mill-version: 0.11.13\nimport mill._\n"}, "0.11.13", "build.sc"},
		{"header after code is ignored", map[string]string{"build.mill": "package build\n//| mill-version: 1.4.1\n"}, "", ""},
		{"none", map[string]string{"build.mill": "package build\n"}, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			v, f := readMillVersion(dir)
			wantFile := ""
			if c.fromFile != "" {
				wantFile = filepath.Join(dir, c.fromFile)
			}
			if v != c.version || f != wantFile {
				t.Errorf("got %q from %q, want %q from %q", v, f, c.version, wantFile)
			}
		})
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeMill returns a Mill command (the test binary, see TestMain) that prints
// version for -i --version and records every other call in a marker file, then
// fails.
func fakeMill(t *testing.T, version string) (bin, marker string) {
	t.Helper()
	marker = filepath.Join(t.TempDir(), "ran")
	t.Setenv("JVMUP_FAKE_MILL", "probe")
	t.Setenv("JVMUP_FAKE_VERSION", version)
	t.Setenv("JVMUP_FAKE_MARKER", marker)
	return os.Args[0], marker
}

func TestRefusesMillBelow1(t *testing.T) {
	cases := []struct {
		name    string
		files   map[string]string
		mill    string // version the command reports
		wantErr string
	}{
		// A command that cannot say its version: the pin stands.
		{"0.11 in .mill-version", map[string]string{".mill-version": "0.11.13\n", "build.mill": "//| mill-version: 1.4.1\n"}, "",
			"Mill 0.11.13 is not supported; jvmup needs Mill 1.0 or later (pinned in .mill-version)"},
		{"0.12 in .config/mill-version", map[string]string{".config/mill-version": "0.12.17", "build.mill": "package build\n"}, "",
			"Mill 0.12.17 is not supported; jvmup needs Mill 1.0 or later (pinned in .config/mill-version)"},
		{"0.12 in build header", map[string]string{"build.mill": "//| mill-version: 0.12.17\npackage build\n"}, "",
			"Mill 0.12.17 is not supported; jvmup needs Mill 1.0 or later (pinned in build.mill)"},
		{"0.11 in build.sc header", map[string]string{"build.sc": "//| mill-version: 0.11.13\n"}, "",
			"Mill 0.11.13 is not supported; jvmup needs Mill 1.0 or later (pinned in build.sc)"},
		{"unpinned build.sc, command is 1.4", map[string]string{"build.sc": "import mill._\n"}, "1.4.1",
			"Mill 1.4.1 does not read build.sc (reported by "},
		{"build.sc pinned to 1.4", map[string]string{"build.sc": "import mill._\n", ".mill-version": "1.4.1"}, "",
			"Mill 1.4.1 does not read build.sc (pinned in .mill-version); rename it to build.mill"},
		// The command runs its own version, whatever the pin (#44).
		{"pinned 1.0, command is 1.4", map[string]string{"build.sc": "import mill._\n", ".mill-version": "1.0.6"}, "1.4.1",
			"Mill 1.4.1 does not read build.sc (reported by "},
		{"pinned 1.4, command is 0.12", map[string]string{"build.mill": "package build\n", ".mill-version": "1.4.1"}, "0.12.17",
			"Mill 0.12.17 is not supported; jvmup needs Mill 1.0 or later (reported by "},
		{"build.mill.scala pinned to 1.1", map[string]string{"build.mill.scala": "//| mill-version: 1.1.0\n"}, "",
			"Mill 1.1.0 does not read build.mill.scala (pinned in build.mill.scala)"},
		{"unpinned, command is 0.11", map[string]string{"build.mill": "package build\n"}, "0.11.13",
			"Mill 0.11.13 is not supported; jvmup needs Mill 1.0 or later (reported by "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			bin, marker := fakeMill(t, c.mill)
			_, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("error %v, want %q", err, c.wantErr)
			}
			if exists(marker) {
				t.Errorf("Mill was run")
			}
		})
	}
}

func TestMill1IsRun(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		mill  string // version the command reports
	}{
		{"pinned 1.x", map[string]string{"build.mill": "//| mill-version: 1.4.1\n"}, "1.4.1"},
		{"pinned 1.x native", map[string]string{".mill-version": "1.4.1-native", "build.mill": "package build\n"}, "1.4.1"},
		{"unpinned, 1.x mill", map[string]string{"build.mill": "package build\n"}, "1.4.1"},
		// Mill 1.0 still reads the older build file names.
		{"build.sc pinned to 1.0", map[string]string{"build.sc": "import mill._\n", ".mill-version": "1.0.6"}, ""},
		// The command runs its own version, whatever the pin (#44).
		{"pinned 0.11, command is 1.4", map[string]string{".mill-version": "0.11.13", "build.mill": "package build\n"}, "1.4.1"},
		{"unpinned build.mill.scala, 1.0 mill", map[string]string{"build.mill.scala": "package build\n"}, "1.0.6"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			bin, marker := fakeMill(t, c.mill)
			// The fake fails every task, so Extract fails after running it.
			if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{Command: bin}); err == nil || strings.Contains(err.Error(), "not supported") || strings.Contains(err.Error(), "does not read") {
				t.Errorf("error %v", err)
			}
			if !exists(marker) {
				t.Errorf("Mill was not run")
			}
		})
	}
}

// Mill reports its repositories with any userinfo the build wrote: it is
// dropped from the model, so jvmup export never prints it, and the ID is
// still the host. A URL whose host a password would give is refused.
func TestRepositoryUserinfoDropped(t *testing.T) {
	raw := `{"mvnDeps":["g:a:1"],"repositories":["https://reader:s3cret@repo.example.com/m2/",
	"https://reader:12/s3cret@other.example.com/m2/","https://repo.example.com/x@v2/","ivy2Local"]}`
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		t.Fatal(err)
	}
	mods, warnings := toModules(values, "build.mill", nil)
	want := []model.Repository{
		model.MavenCentral,
		{ID: "repo.example.com", URL: "https://repo.example.com/m2/"},
		{ID: "repo.example.com", URL: "https://repo.example.com/x@v2/"},
		{ID: "ivy2Local", URL: "ivy2Local"},
	}
	if len(mods) != 1 || !slices.Equal(mods[0].Repositories, want) {
		t.Errorf("repositories %+v", mods)
	}
	if len(warnings) != 1 || strings.Contains(warnings[0], "s3cret") || !strings.Contains(warnings[0], "https://other.example.com/m2/ is not searched") {
		t.Errorf("warnings %q", warnings)
	}
}

// Mill stops when the build's mill-opts hold another flag for running
// without a daemon than the command line's (Mill 1.0.6 and 1.4.1), so a
// flag of the build's own is reused (#81).
func TestNoDaemonFlag(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"none", map[string]string{"build.mill": "package build\n"}, "--no-daemon"},
		{"other options", map[string]string{".mill-opts": "# comment\n--jobs\n4\n"}, "--no-daemon"},
		{".mill-opts", map[string]string{".mill-opts": "# comment\r\n  -i  \r\n"}, "-i"},
		{".config/mill-opts", map[string]string{".config/mill-opts": "--interactive\n"}, "--interactive"},
		{"commented out", map[string]string{".mill-opts": "#-i\n"}, "--no-daemon"},
		{"header list", map[string]string{"build.mill": "//| mill-version: 1.4.1\n//| mill-opts: [\"--jobs\", \"4\", \"--no-server\"]\npackage build\n"}, "--no-server"},
		{"header string", map[string]string{"build.mill": "//| mill-opts: -i\npackage build\n"}, "-i"},
		{"after the header", map[string]string{"build.mill": "package build\n//| mill-opts: -i\n"}, "--no-daemon"},
		{"build.mill.yaml", map[string]string{"build.mill.yaml": "mill-version: 1.4.1\nmill-opts:\n  - --no-daemon\n"}, "--no-daemon"},
		{"build.sc header", map[string]string{"build.sc": "//| mill-opts: [--interactive]\n"}, "--interactive"},
		{"not a map", map[string]string{"build.mill": "//| - -i\npackage build\n"}, "--no-daemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			if got := noDaemon(dir, "1.4.1"); got != tc.want {
				t.Errorf("noDaemon = %q, want %q", got, tc.want)
			}
		})
	}
}

// A Mill of unknown version gets -i, or a flag of the build's own that
// Mill 0.x reads as well; never --no-daemon, which Mill 0.x reads as a task
// and starts its server for (#83, #99).
func TestNoDaemonFlagUnknownVersion(t *testing.T) {
	for opts, want := range map[string]string{
		"":                "-i",
		"--jobs\n4\n":     "-i",
		"--no-daemon\n":   "-i",
		"-i\n":            "-i",
		"--interactive\n": "--interactive",
		"--no-server\n":   "--no-server",
	} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".mill-opts": opts})
		if got := noDaemon(dir, ""); got != want {
			t.Errorf("mill-opts %q: noDaemon = %q, want %q", opts, got, want)
		}
	}
}

// The flag for running without a daemon comes first, except on Windows,
// where it follows --ticker false for Mill 1.0.5 and later and is left out
// for older ones (#81).
func TestTaskArgs(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-opts": "-i\n"})
	for _, tc := range []struct {
		goos, version, dir, want string
	}{
		{"linux", "1.4.1", "", "--no-daemon --ticker false resolve __"},
		{"darwin", "1.0.0", dir, "-i --ticker false resolve __"},
		{"windows", "1.4.1-native", "", "--ticker false --no-daemon resolve __"},
		{"windows", "1.0.5", dir, "--ticker false -i resolve __"},
		{"windows", "1.0.4-jvm", "", "--ticker false resolve __"},
		{"windows", "1.0.0", dir, "--ticker false resolve __"},
		// An unknown version gets -i, which Mill 0.x reads too (#83).
		{"windows", "", "", "-i --ticker false resolve __"},
		{"linux", "", "", "-i --ticker false resolve __"},
		{"linux", "", dir, "-i --ticker false resolve __"},
	} {
		saved := hostOS
		hostOS = tc.goos
		d := tc.dir
		if d == "" {
			d = t.TempDir()
		}
		got := strings.Join(taskArgs(d, tc.version, "resolve", "__"), " ")
		hostOS = saved
		if got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.goos, tc.version, got, tc.want)
		}
	}
}

// Where mill.bat would turn the commas of a {a,b} selector into spaces,
// each task name is shown with __.<name>, or with its only path when that
// holds none of the characters cmd.exe changes (#112).
func TestShowSelectors(t *testing.T) {
	// Too many paths for a command line: each task name once.
	var many, manyOfOne []string
	for i := range 300 {
		module := "services.module" + strconv.Itoa(i)
		many = append(many, module+".mvnDeps", module+".scalaVersion")
		manyOfOne = append(manyOfOne, module+".mvnDeps")
	}
	for _, tc := range []struct {
		paths      []string
		commasLost bool
		want       []string
	}{
		{nil, true, nil},
		{[]string{"mvnDeps"}, false, []string{"mvnDeps"}},
		{[]string{"mvnDeps", "core.mvnDeps"}, false, []string{"{mvnDeps,core.mvnDeps}"}},
		{[]string{"mvnDeps"}, true, []string{"mvnDeps"}},
		{[]string{"mvnDeps", "core.repositories", "core.mvnDeps"}, true, []string{"__.mvnDeps", "core.repositories"}},
		// A cross module of two axes, as Mill 1.0.x names it.
		{[]string{"core[2.13,jvm].mvnDeps"}, true, []string{"__.mvnDeps"}},
		{[]string{"core[2.13,jvm].mvnDeps"}, false, []string{"core[2.13,jvm].mvnDeps"}},
		// Inside {a,b} the comma of a cross segment would split the path
		// (#128): the segment becomes [__], every value of the cross module.
		{[]string{"app.mvnDeps", "cr[a,x].mvnDeps", "cr[a,x].test.mvnDeps", "cr[b,y].mvnDeps", "cr[b,y].test.mvnDeps", "dv[2.13.12,jvm].mvnDeps", "one[a].mvnDeps"}, false,
			[]string{"{app.mvnDeps,cr[__].mvnDeps,cr[__].test.mvnDeps,dv[__].mvnDeps,one[a].mvnDeps}"}},
		{[]string{"out[a].in[b,c].mvnDeps", "out[b].in[b,c].mvnDeps"}, false, []string{"{out[a].in[__].mvnDeps,out[b].in[__].mvnDeps}"}},
		// One path left: Mill does not read a brace of one.
		{[]string{"cr[a,x].mvnDeps", "cr[b,y].mvnDeps"}, false, []string{"cr[__].mvnDeps"}},
		{[]string{"cr[a,x].mvnDeps", "cr[b,y].mvnDeps"}, true, []string{"__.mvnDeps"}},
		{many, false, []string{"{__.mvnDeps,__.scalaVersion}"}},
		{manyOfOne, false, []string{"__.mvnDeps"}},
	} {
		if got := showSelectors(tc.paths, tc.commasLost); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q (commas lost %v): %q, want %q", tc.paths, tc.commasLost, got, tc.want)
		}
	}
}
