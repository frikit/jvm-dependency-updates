package mill

import (
	"encoding/json"
	"strings"
	"testing"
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
	for _, bad := range []string{"", "org", "org:name", "org::::name:1"} {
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
	mods := toModules(values, tasks1, "build.mill")
	if len(mods) != 3 {
		t.Fatalf("modules %d", len(mods))
	}
	app, core, test := mods[0], mods[1], mods[2]
	if app.Dependencies[0].Unchecked == "" {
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
	if test.Dependencies[0].Scope != "test" || test.Dependencies[1].Scope != "test" {
		t.Errorf("test scope: %+v", test.Dependencies)
	}
	for _, d := range app.Dependencies {
		if d.Kind == "language" {
			t.Errorf("Java module got a Scala library: %+v", d)
		}
	}
}

func TestDeclaredScalaLibraryIsNotDuplicated(t *testing.T) {
	raw := `{"core.mvnDeps":["org.scala-lang:scala-library:2.13.10"],"core.scalaVersion":"2.13.12"}`
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		t.Fatal(err)
	}
	mods := toModules(values, tasks1, "build.mill")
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
	mods := toModules(values, tasks1, "build.mill")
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
	if id := js.Repositories[1].ID; strings.Contains(id, "secret") {
		t.Errorf("repository ID leaks credentials: %s", id)
	}
}
