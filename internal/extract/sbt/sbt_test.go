package sbt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const sample = `{"sbtVersion":"1.9.9","modules":[{"name":"core","scalaVersion":"2.13.12","scalaBinaryVersion":"2.13",
"dependencies":[
 {"group":"org.scala-lang","name":"scala-library","artifact":"scala-library","version":"2.13.12","crossVersion":"disabled","scope":"","attributes":{}},
 {"group":"org.typelevel","name":"cats-core","artifact":"cats-core_2.13","version":"2.9.0","crossVersion":"binary","scope":"","attributes":{}},
 {"group":"org.scalameta","name":"munit","artifact":"munit_2.13","version":"0.7.29","crossVersion":"binary","scope":"test","attributes":{}},
 {"group":"org.typelevel","name":"kind-projector","artifact":"kind-projector_2.13.12","version":"0.13.2","crossVersion":"full","scope":"plugin->default(compile)","attributes":{}}],
"repositories":[{"id":"public","url":"https://repo1.maven.org/maven2/"},{"id":"public","url":"https://repo1.maven.org/maven2/"}]}],
"meta":{"scalaVersion":"2.12.18","scalaBinaryVersion":"2.12","sbtBinaryVersion":"1.0","dependencies":[
 {"group":"org.scala-lang","name":"scala-library","artifact":"scala-library","version":"2.12.18","crossVersion":"disabled","scope":"provided","attributes":{}},
 {"group":"org.scalameta","name":"sbt-scalafmt","artifact":"sbt-scalafmt","version":"2.5.0","crossVersion":"disabled","scope":"","attributes":{"e:sbtVersion":"1.0","e:scalaVersion":"2.12"}},
 {"group":"io.circe","name":"circe-core","artifact":"circe-core_2.12","version":"0.14.1","crossVersion":"binary","scope":"","attributes":{}}],
"repositories":[{"id":"public","url":"https://repo1.maven.org/maven2/"}]}}`

func TestToModel(t *testing.T) {
	var raw rawExport
	if err := json.Unmarshal([]byte(sample), &raw); err != nil {
		t.Fatal(err)
	}
	p := toModel("/b", &raw)
	if p.Tool != "sbt" || p.ToolVersion != "1.9.9" || len(p.Modules) != 2 {
		t.Fatalf("project: %+v", p)
	}
	core := p.Modules[0]
	if len(core.Repositories) != 1 || core.Repositories[0].ID != "central" {
		t.Errorf("repositories: %+v", core.Repositories)
	}
	want := []struct{ artifact, kind, scope string }{
		{"scala-library", "language", "compile"},
		{"cats-core_2.13", "library", "compile"},
		{"munit_2.13", "library", "test"},
		{"kind-projector_2.13.12", "library", "compiler-plugin"},
	}
	for i, w := range want {
		d := core.Dependencies[i]
		if d.Artifact != w.artifact || d.Kind != w.kind || d.Scope != w.scope {
			t.Errorf("dep %d: got %s %s %s, want %+v", i, d.Artifact, d.Kind, d.Scope, w)
		}
	}
	meta := p.Modules[1]
	if len(meta.Dependencies) != 3 {
		t.Fatalf("meta deps: %+v", meta.Dependencies)
	}
	if d := meta.Dependencies[0]; d.Artifact != "sbt" || d.Version != "1.9.9" || d.Kind != "build" {
		t.Errorf("sbt itself: %+v", d)
	}
	if d := meta.Dependencies[1]; d.Artifact != "sbt-scalafmt_2.12_1.0" || d.Kind != "plugin" {
		t.Errorf("plugin: %+v", d)
	}
	if d := meta.Dependencies[2]; d.Artifact != "circe-core_2.12" || d.Kind != "build" {
		t.Errorf("build dep: %+v", d)
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	if (Extractor{}).Detect(dir) {
		t.Fatal("empty dir detected")
	}
	os.MkdirAll(filepath.Join(dir, "project"), 0o755)
	os.WriteFile(filepath.Join(dir, "project", "build.properties"), []byte("sbt.version = 1.10.0\n"), 0o644)
	if !(Extractor{}).Detect(dir) || readSbtVersion(dir) != "1.10.0" {
		t.Fatal("build.properties not detected")
	}
}

func TestPluginDependencyInPluginProject(t *testing.T) {
	d := dep(rawDep{Group: "org.scalameta", Name: "sbt-scalafmt", Artifact: "sbt-scalafmt", Version: "2.5.0",
		Attributes: map[string]string{"e:sbtVersion": "1.0", "e:scalaVersion": "2.12"}}, "library")
	if d.Artifact != "sbt-scalafmt_2.12_1.0" || d.IvyModule != "sbt-scalafmt/scala_2.12/sbt_1.0" || d.Kind != "plugin" {
		t.Fatalf("%+v", d)
	}
}

func TestPluginFileArg(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/tmp/jvmup-sbt-1/jvmup-inject.sbt", "/tmp/jvmup-sbt-1/jvmup-inject.sbt"},
		{"/tmp/a b/jvmup-inject.sbt", `"\"/tmp/a b/jvmup-inject.sbt\""`},
		{`/tmp/a "b"/x.sbt`, `"\"/tmp/a \\\"b\\\"/x.sbt\""`},
	} {
		if got := pluginFileArg(tc.path); got != tc.want {
			t.Errorf("pluginFileArg(%q) = %s, want %s", tc.path, got, tc.want)
		}
	}
}

// The temporary directory may contain spaces, and a child of sbt may keep the
// output pipe open after sbt exits.
func TestExportInTempDirWithSpaces(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "temp dir")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, tmp)
	}
	dir := t.TempDir()
	command := fakeTool(t, "write", "jvmupExport ", sample)
	leakOutput(t)
	within(t, 30*time.Second, func() {
		p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
		if err != nil || p.ToolVersion != "1.9.9" {
			t.Errorf("project %+v, err %v", p, err)
		}
	})
}

// The scalafmt version goes to a module of its own; sample has no root
// project, so it is looked up in the meta-build's resolvers.
func TestScalafmtVersion(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, ".scalafmt.conf")
	if err := os.WriteFile(conf, []byte("runner.dialect = scala213\nversion = \"3.8.3\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "write", "jvmupExport ", sample)
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	meta := p.Modules[len(p.Modules)-1]
	d := meta.Dependencies[len(meta.Dependencies)-1]
	if meta.Name != scalafmtModule || len(meta.Dependencies) != 1 || len(meta.Repositories) != 1 || d.Artifact != "scalafmt-core_2.13" || d.Name != "scalafmt" || d.Version != "3.8.3" ||
		d.Kind != "build" || d.Source == nil || d.Source.File != conf || d.Source.Line != 2 {
		t.Fatalf("meta module %+v", meta)
	}
}

// crossSample is what the plugin writes for a module cross-built for Scala
// 2.12 and 3, with a third Scala version sbt could not evaluate.
const crossSample = `{"sbtVersion":"1.9.9",
"warnings":["core: crossScalaVersions entry 2.11.12 could not be evaluated, so only the current scalaVersion is checked: boom"],
"modules":[{"name":"core","scalaVersion":"2.13.12","scalaBinaryVersion":"2.13",
"dependencies":[
 {"group":"org.scala-lang","name":"scala-library","artifact":"scala-library","version":"2.13.12","crossVersion":"disabled","scope":"","attributes":{}},
 {"group":"org.typelevel","name":"cats-core","artifact":"cats-core_2.13","version":"2.9.0","crossVersion":"binary","scope":"","attributes":{}}],
"repositories":[{"id":"public","url":"https://repo1.maven.org/maven2/"}],
"crossBuilds":[
 {"scalaVersion":"2.12.18","scalaBinaryVersion":"2.12","dependencies":[
  {"group":"org.scala-lang","name":"scala-library","artifact":"scala-library","version":"2.12.18","crossVersion":"disabled","scope":"","attributes":{}},
  {"group":"org.typelevel","name":"cats-core","artifact":"cats-core_2.12","version":"2.9.0","crossVersion":"binary","scope":"","attributes":{}},
  {"group":"org.typelevel","name":"kind-projector","artifact":"kind-projector_2.12.18","version":"0.13.2","crossVersion":"full","scope":"plugin->default(compile)","attributes":{}}]},
 {"scalaVersion":"3.3.1","scalaBinaryVersion":"3","dependencies":[
  {"group":"org.scala-lang","name":"scala3-library","artifact":"scala3-library_3","version":"3.3.1","crossVersion":"binary","scope":"","attributes":{}},
  {"group":"org.typelevel","name":"cats-core","artifact":"cats-core_3","version":"2.9.0","crossVersion":"binary","scope":"","attributes":{}}]},
 {"scalaVersion":"2.13.12","scalaBinaryVersion":"2.13","dependencies":[]}]},
 {"name":"plain","scalaVersion":"2.13.12","scalaBinaryVersion":"2.13","dependencies":[],"repositories":[],"crossBuilds":[]}],
"meta":{"scalaVersion":"2.12.18","scalaBinaryVersion":"2.12","sbtBinaryVersion":"1.0","dependencies":[],"repositories":[]}}`

func TestCrossBuilds(t *testing.T) {
	dir := t.TempDir()
	command := fakeTool(t, "write", "jvmupExport ", crossSample)
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "2.11.12 could not be evaluated") {
		t.Errorf("warnings %q", p.Warnings)
	}
	core, plain := p.Modules[0], p.Modules[1]
	if plain.CrossBuilds != nil {
		t.Errorf("plain: %+v", plain.CrossBuilds)
	}
	type dep struct{ artifact, kind, scope string }
	want := []struct {
		scala, binary string
		deps          []dep
	}{
		{"2.12.18", "2.12", []dep{{"scala-library", "language", "compile"}, {"cats-core_2.12", "library", "compile"}, {"kind-projector_2.12.18", "library", "compiler-plugin"}}},
		{"3.3.1", "3", []dep{{"scala3-library_3", "language", "compile"}, {"cats-core_3", "library", "compile"}}},
		// The module's own Scala version is not a cross build.
	}
	if len(core.CrossBuilds) != len(want) {
		t.Fatalf("cross builds %+v", core.CrossBuilds)
	}
	for i, w := range want {
		cb := core.CrossBuilds[i]
		var got []dep
		for _, d := range cb.Dependencies {
			got = append(got, dep{d.Artifact, d.Kind, d.Scope})
		}
		if cb.ScalaVersion != w.scala || cb.ScalaBinaryVersion != w.binary || !reflect.DeepEqual(got, w.deps) {
			t.Errorf("cross build %d: %+v", i, cb)
		}
	}
	// Without cross builds the model is unchanged: no crossBuilds key.
	data, err := json.Marshal(plain)
	if err != nil || strings.Contains(string(data), "crossBuilds") {
		t.Errorf("%s %v", data, err)
	}
}

// sbt sends credentials as Ivy does for each project that resolves with Ivy
// (useCoursier := false), and the meta-build as its own useCoursier says;
// sbt 2 reports no useCoursier (#37).
func TestIvy(t *testing.T) {
	var raw rawExport
	if err := json.Unmarshal([]byte(`{"sbtVersion":"1.11.7",
		"modules":[{"name":"a","useCoursier":false,"repositories":[{"id":"corp","url":"https://repo.example.com/m2/"}]},
			{"name":"b","useCoursier":true,"repositories":[{"id":"corp","url":"https://repo.example.com/m2/"}]},
			{"name":"c","useCoursier":null,"repositories":[{"id":"corp","url":"https://repo.example.com/m2/"}]}],
		"meta":{"useCoursier":true,"dependencies":[{"group":"com.example","name":"plugin","version":"1.0"}],
			"repositories":[{"id":"corp","url":"https://repo.example.com/m2/"}]}}`), &raw); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range toModel("/build", &raw).Modules {
		got[m.Name] = m.Repositories[0].Client == model.ClientIvy
	}
	if want := map[string]bool{"a": true, "b": false, "c": false, metaModule: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("Ivy repositories %v, want %v", got, want)
	}
	f := false
	raw.Meta.UseCoursier = &f
	if m := toModel("/build", &raw).Modules[3]; m.Name != metaModule || m.Repositories[0].Client != model.ClientIvy {
		t.Errorf("a meta-build with useCoursier := false: %+v", m)
	}
}

// sbt-scalafmt downloads scalafmt with coursier from the resolvers and
// credentials of the project it formats, not the meta-build's: a resolver
// only in build.sbt was asked for scalafmt-core, one only in
// project/plugins.sbt was not, and credentials from either were sent
// (observed with sbt 1.12.15 and sbt-scalafmt 2.6.2). The row is in a
// module of its own with the root project's repositories, read by
// coursier whatever useCoursier says (#43).
func TestScalafmtRepositories(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = 3.8.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const export = `{"sbtVersion":"1.12.15",
		"modules":[{"name":"core","repositories":[{"id":"sub","url":"https://sub.example.com/m2/"}]},
			{"name":"app","root":true,"repositories":[{"id":"corp","url":"https://repo.example.com/m2/"}]}],
		"meta":{"dependencies":[{"group":"com.example","name":"plugin","version":"1.0"}],
			"repositories":[{"id":"plugins","url":"https://plugins.example.com/m2/"}]}}`
	for _, tc := range []struct {
		name        string
		useCoursier bool
		noRoot      bool
		want        string
	}{
		{"coursier", true, false, "https://repo.example.com/m2/"},
		{"Ivy", false, false, "https://repo.example.com/m2/"},
		// An export without the root project (a model of an older jvmup's
		// plugin): the meta-build's repositories, as before.
		{"no root", true, true, "https://plugins.example.com/m2/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw rawExport
			if err := json.Unmarshal([]byte(export), &raw); err != nil {
				t.Fatal(err)
			}
			if tc.noRoot {
				raw.Modules[1].Root = false
			}
			raw.Meta.UseCoursier = &tc.useCoursier
			raw.Modules[1].UseCoursier = &tc.useCoursier
			p := toModel(dir, &raw)
			addScalafmt(p, dir, &raw)
			var rows []string
			for _, m := range p.Modules {
				for _, d := range m.Dependencies {
					if d.Name != "scalafmt" {
						continue
					}
					rows = append(rows, m.Name)
					if len(m.Repositories) != 1 || m.Repositories[0].URL != tc.want || m.Repositories[0].Client != "" {
						t.Errorf("scalafmt looked up in %+v, want %s through coursier", m.Repositories, tc.want)
					}
				}
			}
			if want := []string{scalafmtModule}; !reflect.DeepEqual(rows, want) {
				t.Errorf("scalafmt rows in %q, want %q", rows, want)
			}
		})
	}
}
