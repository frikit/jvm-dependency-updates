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

// The scalafmt version goes to a module of its own, looked up in the
// project's resolvers, as the scalafmt-core that sbt 1 fetches.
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
	if meta.Name != scalafmtModule || len(meta.Dependencies) != 1 || len(meta.Repositories) != 1 || d.Artifact != "scalafmt-core_2.12" || d.Name != "scalafmt" || d.Version != "3.8.3" ||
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

// dependencyOverrides are rows of their own, or one row with the library
// dependency of that version (#276).
func TestDependencyOverrides(t *testing.T) {
	const deps = `"dependencies":[
			{"group":"org.scala-lang","name":"scala-library","version":"2.13.16"},
			{"group":"commons-io","name":"commons-io","version":"2.11.0","scope":"test"},
			{"group":"com.example","name":"lib","version":"1.0"}],
		"overrides":[
			{"group":"org.scala-lang","name":"scala-library","version":"2.13.16"},
			{"group":"commons-io","name":"commons-io","version":"2.11.0"},
			{"group":"commons-io","name":"commons-io","version":"2.11.0"},
			{"group":"com.example","name":"lib","version":"1.1"},
			{"group":"org.typelevel","name":"cats-core","artifact":"cats-core_2.13","version":"2.10.0","crossVersion":"binary"}]`
	var raw rawExport
	if err := json.Unmarshal([]byte(`{"modules":[{"name":"a","scalaVersion":"2.13.16",`+deps+`,"crossBuilds":[{"scalaVersion":"3.3.7",`+deps+`}]}],"meta":{`+deps+`}}`), &raw); err != nil {
		t.Fatal(err)
	}
	rows := func(ds []model.Dependency) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Artifact+":"+d.Version+" "+d.Scope+" "+d.Kind)
		}
		return out
	}
	want := []string{
		"scala-library:2.13.16 compile,override " + model.KindScala, "commons-io:2.11.0 test,override library", "lib:1.0 compile library",
		"lib:1.1 override library", "cats-core_2.13:2.10.0 override library",
	}
	p := toModel("/build", &raw)
	if got := rows(p.Modules[0].Dependencies); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := rows(p.Modules[0].CrossBuilds[0].Dependencies); !reflect.DeepEqual(got, want) {
		t.Errorf("cross build: got  %q\nwant %q", got, want)
	}
	meta := []string{"commons-io:2.11.0 test,override build", "lib:1.0 compile build", "lib:1.1 override build", "cats-core_2.13:2.10.0 override build"}
	if got := rows(p.Modules[1].Dependencies); !reflect.DeepEqual(got, meta) {
		t.Errorf("meta-build: got  %q\nwant %q", got, meta)
	}
	for _, d := range p.Modules[1].Dependencies {
		if d.Source == nil || d.Source.File != filepath.Join("/build", "project") {
			t.Errorf("%s: source %+v", d.Artifact, d.Source)
		}
	}
}

// The resolvers jvmup does not search are named, but those that coursier
// ignores only where Ivy resolves (#277).
func TestUnsearchedResolvers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = 3.8.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const unsearched = `"repositories":[{"id":"corp","url":"https://repo.example/m2/"}],
		"unsearched":[{"name":"patterns","ivy":false},{"name":"sftp","ivy":true}]`
	var raw rawExport
	if err := json.Unmarshal([]byte(`{"sbtVersion":"1.13.2",
		"modules":[{"name":"ivy","useCoursier":false,`+unsearched+`},
			{"name":"coursier","root":true,"useCoursier":true,`+unsearched+`},
			{"name":"plain","useCoursier":true}],
		"meta":{"useCoursier":true,"dependencies":[{"group":"com.example","name":"plugin","version":"1.0"}],`+unsearched+`}}`), &raw); err != nil {
		t.Fatal(err)
	}
	p := toModel(dir, &raw)
	addScalafmt(p, dir, &raw, nil)
	got := map[string]string{}
	for _, m := range p.Modules {
		got[m.Name] = m.RepositoriesIncomplete
	}
	const one = "sbt also resolves from resolver patterns, which jvmup does not search"
	want := map[string]string{
		"ivy":      "sbt also resolves from resolvers patterns, sftp, which jvmup does not search",
		"coursier": one, "plain": "", metaModule: one,
	}
	for name, why := range want {
		if got[name] != why {
			t.Errorf("%s: %q, want %q", name, got[name], why)
		}
	}
	n := 0
	for name, why := range got {
		if strings.HasPrefix(name, scalafmtModule) && why == one {
			n++
		}
	}
	if n != 1 {
		t.Errorf("scalafmt's repositories: %v, want one set with %q", got, one)
	}
}

// sbt-scalafmt downloads scalafmt with coursier from the resolvers and
// credentials of the project it formats, not the meta-build's: a resolver
// only in build.sbt was asked for scalafmt-core, one only in
// project/plugins.sbt was not, and credentials from either were sent
// (observed with sbt 1.12.15 and sbt-scalafmt 2.6.2). The row is in a
// module of its own with the root project's repositories, read by
// coursier whatever useCoursier says (#43); a subproject with other
// resolvers has its own (TestScalafmtPerRepositories).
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
		// An export without projects: the meta-build's repositories.
		{"no projects", true, true, "https://plugins.example.com/m2/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw rawExport
			if err := json.Unmarshal([]byte(export), &raw); err != nil {
				t.Fatal(err)
			}
			raw.Modules[0].Repositories = raw.Modules[1].Repositories
			raw.Meta.UseCoursier = &tc.useCoursier
			for i := range raw.Modules {
				raw.Modules[i].UseCoursier = &tc.useCoursier
			}
			if tc.noRoot {
				raw.Modules = nil
			}
			p := toModel(dir, &raw)
			addScalafmt(p, dir, &raw, nil)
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

// sbt-scalafmt fetches the scalafmt-core artifact that its
// scalafmt-dynamic picks: built for Scala 2.12 on sbt 1, and on sbt 2
// for Scala 2.13 (sbt-scalafmt 2.5) or, from sbt-scalafmt 2.6, for Scala
// 3 from scalafmt 3.11.1 and 2.13 before; scalafmt before 2.1.2 for 2.12
// and before 0.7.0 for 2.11, under com.geirsson before 2.0.0-RC2. Observed
// with sbt 1.11.7 (sbt-scalafmt 2.5.6), 1.12.15 (2.6.2) and 2.1.2 (2.5.6
// and 2.6.2); read in scalafmt-dynamic 3.5.9, 3.10.0 and 3.11.4 (#43).
func TestScalafmtArtifact(t *testing.T) {
	for _, tc := range []struct {
		sbt, plugin, scalafmt string
		group, artifact       string
	}{
		{"1.12.15", "2.6.2", "3.11.5", "org.scalameta", "scalafmt-core_2.12"},
		{"1.11.7", "2.5.6", "3.8.3", "org.scalameta", "scalafmt-core_2.12"},
		{"1.11.7", "", "3.8.3", "org.scalameta", "scalafmt-core_2.12"},
		{"2.1.2", "2.6.2", "3.11.1", "org.scalameta", "scalafmt-core_3"},
		{"2.1.2", "2.6.2", "3.11.0", "org.scalameta", "scalafmt-core_2.13"},
		{"2.1.2", "2.6.0", "3.12.0-RC1", "org.scalameta", "scalafmt-core_3"},
		{"2.1.2", "2.5.6", "3.11.5", "org.scalameta", "scalafmt-core_2.13"},
		{"2.1.2", "", "3.11.5", "org.scalameta", "scalafmt-core_3"},
		{"2.1.2", "2.6.2", "2.1.1", "org.scalameta", "scalafmt-core_2.12"},
		{"1.12.15", "2.6.2", "2.0.0-RC1", "com.geirsson", "scalafmt-core_2.12"},
		{"1.12.15", "2.6.2", "0.6.8", "com.geirsson", "scalafmt-core_2.11"},
		{"1.12.15", "2.6.2", "${?FMT}", "org.scalameta", "scalafmt-core_2.12"},
	} {
		t.Run(tc.sbt+" "+tc.plugin+" "+tc.scalafmt, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = \""+tc.scalafmt+"\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			raw := rawExport{SbtVersion: tc.sbt, Modules: []rawModule{{Name: "app", Root: true}}}
			if tc.plugin != "" {
				raw.Meta.Dependencies = []rawDep{{Group: "org.scalameta", Name: "sbt-scalafmt", Version: tc.plugin}}
			}
			p := toModel(dir, &raw)
			addScalafmt(p, dir, &raw, nil)
			m := p.Modules[len(p.Modules)-1]
			if m.Name != scalafmtModule || len(m.Dependencies) != 1 {
				t.Fatalf("module %+v", m)
			}
			if d := m.Dependencies[0]; d.Group != tc.group || d.Artifact != tc.artifact || d.Name != "scalafmt" {
				t.Errorf("%s:%s (%s), want %s:%s", d.Group, d.Artifact, d.Name, tc.group, tc.artifact)
			}
		})
	}
}

// sbt-scalafmt formats each project with scalafmt fetched from that
// project's resolvers: a resolver only in a subproject was asked when sbt
// formatted it (observed with sbt 1.12.15 and sbt-scalafmt 2.6.2). So
// there is one scalafmt lookup per set of repositories among the projects,
// the root project's first and named as when it is the only one (#43).
func TestScalafmtPerRepositories(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = 3.11.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	central := rawRepo{ID: "central", URL: "https://repo1.maven.org/maven2/"}
	sub := rawRepo{ID: "sub", URL: "https://sub.example.com/m2/"}
	ivyRepo := rawRepo{ID: "ivyr", URL: "https://ivy.example.com/repo/", Layout: "ivy"}
	// sbt gives canonical paths, file:/C:/x/ on Windows (#43).
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	other := fileURI(filepath.Join(filepath.Dir(real), "other"))
	for _, tc := range []struct {
		name    string
		plugin  string // sbt-scalafmt's version
		env     string // COURSIER_REPOSITORIES
		modules []rawModule
		want    map[string][]string // module name -> repository IDs
	}{
		// sbt-scalafmt before 2.6 hands scalafmt-dynamic only the Maven
		// resolvers, which its coursier asks after its own defaults (Maven
		// Central, or COURSIER_REPOSITORIES): a build without Central still
		// asks it, and an Ivy resolver is not asked (observed with sbt
		// 1.11.7 and sbt-scalafmt 2.5.6) (#43).
		{name: "2.5: Maven resolvers after Central", plugin: "2.5.6", modules: []rawModule{{Name: "app", Root: true, Repositories: []rawRepo{sub, ivyRepo}}},
			want: map[string][]string{scalafmtModule: {"central", "sub"}}},
		{name: "2.5: COURSIER_REPOSITORIES", plugin: "2.5.6", env: "https://cs.example.com/m2", modules: []rawModule{{Name: "app", Root: true, Repositories: []rawRepo{sub, ivyRepo}}},
			want: map[string][]string{scalafmtModule: {"sub"}}},
		{name: "2.6: every resolver", plugin: "2.6.2", modules: []rawModule{{Name: "app", Root: true, Repositories: []rawRepo{sub, ivyRepo}}},
			want: map[string][]string{scalafmtModule: {"sub", "ivyr"}}},
		// sbt-scalafmt formats the projects of the build whose meta-build
		// has it, with that build's .scalafmt.conf: a project of another
		// build (a ProjectRef) is not formatted with this one (#48).
		{name: "another build", modules: []rawModule{{Name: "app", Root: true, Build: fileURI(real), Repositories: []rawRepo{central}},
			{Name: "core", Build: fileURI(real), Repositories: []rawRepo{central, sub}},
			{Name: "core", Build: other, Repositories: []rawRepo{sub}}},
			want: map[string][]string{scalafmtModule: {"central"}, "scalafmt (sbt-scalafmt, core)": {"central", "sub"}}},
		{name: "one set", modules: []rawModule{{Name: "core", Repositories: []rawRepo{central}}, {Name: "app", Root: true, Repositories: []rawRepo{central}}},
			want: map[string][]string{scalafmtModule: {"central"}}},
		{name: "a subproject's own", modules: []rawModule{{Name: "core", Repositories: []rawRepo{central, sub}}, {Name: "app", Root: true, Repositories: []rawRepo{central}},
			{Name: "api", Repositories: []rawRepo{central, sub}}},
			want: map[string][]string{scalafmtModule: {"central"}, scalafmtModule[:len(scalafmtModule)-1] + ", core)": {"central", "sub"}}},
		// The same repositories in another order are another set: coursier
		// asks them in that order.
		{name: "order", modules: []rawModule{{Name: "app", Root: true, Repositories: []rawRepo{central, sub}}, {Name: "core", Repositories: []rawRepo{sub, central}}},
			want: map[string][]string{scalafmtModule: {"central", "sub"}, "scalafmt (sbt-scalafmt, core)": {"sub", "central"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("COURSIER_REPOSITORIES", tc.env)
			if tc.env == "" {
				os.Unsetenv("COURSIER_REPOSITORIES")
			}
			raw := rawExport{SbtVersion: "1.12.15", Modules: tc.modules}
			if tc.plugin != "" {
				raw.Meta.Dependencies = []rawDep{{Group: "org.scalameta", Name: "sbt-scalafmt", Version: tc.plugin}}
			}
			p := toModel(dir, &raw)
			addScalafmt(p, dir, &raw, nil)
			got := map[string][]string{}
			for _, m := range p.Modules {
				for _, d := range m.Dependencies {
					if d.Name != "scalafmt" {
						continue
					}
					var ids []string
					for _, r := range m.Repositories {
						ids = append(ids, r.ID)
					}
					got[m.Name] = ids
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("scalafmt lookups %v, want %v", got, tc.want)
			}
			if len(p.Warnings) != 0 {
				t.Errorf("warnings %q", p.Warnings)
			}
			for _, m := range p.Modules {
				if strings.HasPrefix(m.Name, "scalafmt") && (m.RepositoriesIncomplete != "") != (tc.env != "") {
					t.Errorf("%s: repositoriesIncomplete %q", m.Name, m.RepositoriesIncomplete)
				}
			}
		})
	}
}

// sbt-scalafmt before 2.6 sends each project's own credentials, the first
// for the repository's host, with the first request; a subproject without
// any sends none, also where the root project has some (observed with sbt
// 1.12.15 and sbt-scalafmt 2.5.6). Such projects get lookups of their own,
// with credentials keyed to their repositories; sbt-scalafmt 2.6 and later
// resolve with sbt's credentials (#43).
// Each project's scalafmt lookups carry its scope, not a name that a
// resolver could also have: the root's "corp (core)" and core's "corp" on
// one URL keep their own credentials. The Central that scalafmt-dynamic's
// coursier asks by default gets none: only the repositories sbt-scalafmt
// passes from fullResolvers do (CoursierDependencyDownloader in
// scalafmt-dynamic 3.10.0) (#43).
func TestScalafmtProjectScope(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = 3.11.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const corp = "https://corp.example.com/m2/"
	central := rawRepo{ID: "public", URL: "https://repo1.maven.org/maven2/"}
	modules := []rawModule{
		{Name: "app", Root: true, Build: "file:/b/", Repositories: []rawRepo{{ID: "corp (core)", URL: corp}}},
		{Name: "core", Build: "file:/b/", Repositories: []rawRepo{{ID: "corp", URL: corp}, central}},
	}
	own := map[string][]sbtCredential{
		projectKey("file:/b/", "app"):  {{Host: "corp.example.com", Username: "root", Password: "p"}},
		projectKey("file:/b/", "core"): {{Host: "corp.example.com", Username: "core", Password: "q"}, {Host: "repo1.maven.org", Username: "c", Password: "r"}},
	}
	raw := rawExport{SbtVersion: "1.12.15", Modules: modules}
	raw.Meta.Dependencies = []rawDep{{Group: "org.scalameta", Name: "sbt-scalafmt", Version: "2.5.6"}}
	p := toModel(dir, &raw)
	addScalafmt(p, dir, &raw, own)
	var creds []string
	for _, c := range p.Build.Credentials {
		creds = append(creds, c.RepositoryID+"/"+c.RepositoryScope+":"+c.Username)
		if c.RepositoryURL != corp {
			t.Errorf("%s: repository URL %q, want %q", c.Username, c.RepositoryURL, corp)
		}
	}
	// core's Central from fullResolvers is the Central coursier asks
	// first, without credentials.
	if want := []string{"corp (core)/:root", "corp/core:core"}; !reflect.DeepEqual(creds, want) {
		t.Errorf("credentials %q, want %q", creds, want)
	}
	for _, m := range p.Modules {
		if m.Name == "scalafmt (sbt-scalafmt, core)" && (len(m.Repositories) != 2 || m.Repositories[0].ID != "central" || m.Repositories[1].ID != "corp") {
			t.Errorf("core's lookups %+v", m.Repositories)
		}
	}
}

func TestScalafmtProjectCredentials(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = 3.11.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mine := rawRepo{ID: "mine", URL: "https://corp.example.com:8443/m2/"}
	modules := []rawModule{{Name: "app", Root: true, Build: "file:/b/", Repositories: []rawRepo{mine}}, {Name: "core", Build: "file:/b/", Repositories: []rawRepo{mine}}}
	own := map[string][]sbtCredential{
		projectKey("file:/b/", "app"): {{Host: "other.example.com", Username: "x", Password: "y"}, {Host: "CORP.example.com", Realm: "R", Username: "root", Password: "p"}, {Host: "corp.example.com", Username: "second", Password: "q"}},
	}
	for _, plugin := range []string{"2.5.6", "2.6.2"} {
		t.Run(plugin, func(t *testing.T) {
			raw := rawExport{SbtVersion: "1.12.15", Modules: modules}
			raw.Meta.Dependencies = []rawDep{{Group: "org.scalameta", Name: "sbt-scalafmt", Version: plugin}}
			p := toModel(dir, &raw)
			addScalafmt(p, dir, &raw, own)
			got := map[string][]model.Repository{}
			for _, m := range p.Modules {
				if strings.HasPrefix(m.Name, "scalafmt") {
					got[m.Name] = m.Repositories
				}
			}
			var creds []model.Credential
			if p.Build != nil {
				creds = p.Build.Credentials
			}
			if plugin == "2.6.2" {
				if len(got) != 1 || creds != nil {
					t.Errorf("lookups %v, credentials %d, want one set and none", got, len(creds))
				}
				return
			}
			dyn := func(id, url string) model.Repository {
				return model.Repository{ID: id, URL: url, Client: model.ClientScalafmtDynamic}
			}
			scoped := func(r model.Repository) model.Repository { r.Scope = "core"; return r }
			want := map[string][]model.Repository{
				scalafmtModule:                  {dyn("central", "https://repo1.maven.org/maven2/"), dyn("mine", mine.URL)},
				"scalafmt (sbt-scalafmt, core)": {scoped(dyn("central", "https://repo1.maven.org/maven2/")), scoped(dyn("mine", mine.URL))},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("lookups %+v, want %+v", got, want)
			}
			if len(creds) != 1 {
				t.Fatalf("credentials %d, want 1", len(creds))
			}
			// scalafmt-dynamic compares hosts as written: the CORP entry is
			// not for corp (observed with sbt 1.11.7 and sbt-scalafmt 2.5.6,
			// which sent the second of LOCALHOST and localhost).
			c := creds[0]
			if c.RepositoryID != "mine" || c.RepositoryScope != "" || c.Host != "corp.example.com:8443" || c.Username != "second" || c.Realm != "" || c.Client != model.ClientScalafmtDynamic || !c.CoursierRedirects {
				t.Errorf("credential %+v", c)
			}
		})
	}
}

// A project of another build (a ProjectRef) with the name of a project of
// this build is named after its build too, relative to the root, so every
// module has a name of its own; the root build's keep theirs. A build URI
// loses its user information, query and fragment, which may hold a token;
// distinct builds whose labels are then the same, or whose file URIs name
// one folder (%6F is o), are numbered in the order of their URIs (#48).
func TestModuleNamesAcrossBuilds(t *testing.T) {
	dir := t.TempDir()
	// sbt gives canonical paths; the folder jvmup was given may be a link.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	root := fileURI(real)
	sibling := func(name string) string { return fileURI(filepath.Join(filepath.Dir(real), name)) }
	raw := rawExport{SbtVersion: "1.11.7", Modules: []rawModule{
		{Name: "root", Root: true, Build: root},
		{Name: "core", Build: root},
		{Name: "core", Build: sibling("other")},
		{Name: "core", Build: "git:https://git.example.com/lib.git#main"},
		{Name: "core", Build: "git:https://user:tok3n@git.example.com/lib.git?access_token=tok4#v2"},
		{Name: "core", Build: strings.Replace(sibling("other"), "/other/", "/%6Fther/", 1)},
		{Name: "lib", Build: sibling("other")},
		{Name: "util", Build: sibling("one")},
		{Name: "util", Build: sibling("two")},
		{Name: "plain"},
	}}
	// Without a root project, the root build is dir's.
	if got := rootBuild(real, &rawExport{}); got != root {
		t.Errorf("rootBuild %q, want %q", got, root)
	}
	p := toModel(dir, &raw)
	var got []string
	for _, m := range p.Modules {
		got = append(got, m.Name)
	}
	want := []string{"root", "core", "core in ../other (2)", "core in git:https://git.example.com/lib.git", "core in git:https://git.example.com/lib.git (2)",
		"core in ../other", "lib", "util in ../one", "util in ../two", "plain", metaModule}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("modules %q, want %q", got, want)
	}
	if s := strings.Join(got, " "); strings.Contains(s, "tok3n") || strings.Contains(s, "tok4") {
		t.Errorf("a module name holds the token: %q", got)
	}
	// A number never gives a name another module has: other%20(2) is
	// "../other (2)" itself, so the second ../other gets (3) (#48).
	raw = rawExport{SbtVersion: "1.11.7", Modules: []rawModule{
		{Name: "root", Root: true, Build: root},
		{Name: "core", Build: sibling("other")},
		{Name: "core", Build: strings.Replace(sibling("other"), "/other/", "/%6Fther/", 1)},
		{Name: "core", Build: strings.Replace(sibling("other"), "/other/", "/other%20(2)/", 1)},
	}}
	got = nil
	for _, m := range toModel(dir, &raw).Modules {
		got = append(got, m.Name)
	}
	if want := []string{"root", "core in ../other (3)", "core in ../other", "core in ../other (2)", metaModule}; !reflect.DeepEqual(got, want) {
		t.Errorf("modules %q, want %q", got, want)
	}
}

// A build URI's label comes from the parsed URI, inner URL included, with
// user information, query and fragment cleared: an @ in the query does not
// hide where it starts. A URI that does not parse gets a generic label
// (#48).
func TestBuildLabel(t *testing.T) {
	for _, tc := range []struct{ build, want string }{
		{"git:https://git.example.com/lib.git?account=dev@example.com&access_token=secret", "git:https://git.example.com/lib.git"},
		{"git:https://user:secret@git.example.com/lib.git#secret", "git:https://git.example.com/lib.git"},
		{"https://user:secret@git.example.com/lib.git?access_token=secret", "https://git.example.com/lib.git"},
		{"git://git.example.com/lib.git#secret", "git://git.example.com/lib.git"},
		{"git:%zzsecret", "another build"},
		{"ssh:git@git.example.com:secret/lib.git", "another build"},
	} {
		if got := buildLabel(t.TempDir(), tc.build); got != tc.want {
			t.Errorf("buildLabel(%q) = %q, want %q", tc.build, got, tc.want)
		}
	}
}

// Without the root build's meta-build, the sbt-scalafmt version, and with
// it the scalafmt artifact, is not known: the dependency is unchecked, not
// guessed (#48).
func TestScalafmtWithoutRootMeta(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".scalafmt.conf"), []byte("version = 3.11.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw := rawExport{SbtVersion: "2.1.1", MetaMissing: true, Modules: []rawModule{{Name: "app", Root: true, Repositories: []rawRepo{{ID: "corp", URL: "https://corp.example.com/m2/"}}}}}
	p := toModel(dir, &raw)
	addScalafmt(p, dir, &raw, nil)
	var found bool
	for _, m := range p.Modules {
		if !strings.HasPrefix(m.Name, "scalafmt") {
			continue
		}
		found = true
		if d := m.Dependencies[0]; !strings.Contains(d.UncheckedReason, "meta-build") || len(m.Repositories) != 0 {
			t.Errorf("%s: %+v, repositories %+v", m.Name, d, m.Repositories)
		}
	}
	if !found {
		t.Error("no scalafmt module")
	}
}

// A build whose sbt runs on a Java before 17 gets one project warning, by
// the release file of its java.home, with jvmup export too, which keeps no
// build config (#222).
func TestOldJavaWarning(t *testing.T) {
	jdk := t.TempDir()
	writeRelease(t, jdk, "11.0.33.1")
	command := fakeTool(t, "write", "jvmupExport ", sample)
	for home, want := range map[string]int{jdk: 1, t.TempDir(): 0} {
		proxy, err := json.Marshal(map[string]string{"java.home": home})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("JVMUP_FAKE_PROXY", string(proxy))
		for _, export := range []bool{false, true} {
			p, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, SkipBuildConfig: export})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, w := range p.Warnings {
				if strings.HasPrefix(w, "sbt runs on Java 11.0.33.1; ") {
					n++
				}
			}
			if n != want || (p.Build == nil) != export {
				t.Errorf("export %v: %d warnings, want %d; build config %v; %q", export, n, want, p.Build, p.Warnings)
			}
		}
	}
}

func writeRelease(t *testing.T, jdk, version string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(jdk, "release"), []byte("JAVA_VERSION=\""+version+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
