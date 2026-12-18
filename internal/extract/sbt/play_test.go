package sbt

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The constants the sources name, as Scala binds the names: Play's
// PlayVersion only, through imports, renames and the vals that hold one.
func TestPlayReferences(t *testing.T) {
	cases := []struct {
		name, src string
		// scala is a .scala file of project/ besides src.
		scala string
		want  []string
	}{
		{"member", "import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion`, "", []string{"pekkoVersion"}},
		{"spaced and qualified", "x % play.core.PlayVersion\n  . pekkoHttpVersion", "", []string{"pekkoHttpVersion"}},
		{"import", "import play.core.PlayVersion.current\nval v = current", "", []string{"current"}},
		{"renamed import", "import play.core.PlayVersion.{pekkoVersion => pv, current}", "", []string{"current", "pekkoVersion"}},
		{"wildcard import", "import play.core.PlayVersion._\nobject Deps { val pekko = pekkoVersion }", "", []string{"pekkoVersion"}},
		{"Scala 3 wildcard", "import _root_.play.core.PlayVersion.*\nval v = pekkoHttpVersion", "", []string{"pekkoHttpVersion"}},
		{"wildcard in braces", "import play.core.PlayVersion.{current => c, _}\nval v = pekkoVersion", "", []string{"current", "pekkoVersion"}},
		{"wildcard, name unused", "import play.core.PlayVersion._\nval v = \"1.0.3\"", "", nil},
		{"line comment", "import play.core.PlayVersion\n" + "// PlayVersion.pekkoVersion\nval v = \"1.0.3\"", "", nil},
		{"block comment", "import play.core.PlayVersion\n" + "/* outer /* PlayVersion.current */ PlayVersion.pekkoVersion */ val v = 1", "", nil},
		{"string", "import play.core.PlayVersion\n" + `val s = "PlayVersion.pekkoVersion"`, "", nil},
		{"triple-quoted string", "import play.core.PlayVersion\n" + `val s = """PlayVersion.pekkoVersion "quoted" """"`, "", nil},
		{"wildcard, name in a string", "import play.core.PlayVersion._\nval s = \"pekkoVersion\"", "", nil},
		{"interpolation", "import play.core.PlayVersion\n" + `val s = s"${PlayVersion.current}-x"`, "", []string{"current"}},
		// The text of an interpolated string is not code: only $name and
		// ${...} are.
		{"interpolated text", "import play.core.PlayVersion._\nval s = s\"pekkoVersion\"", "", nil},
		{"interpolated name", "import play.core.PlayVersion._\nval s = s\"v$pekkoVersion-x\"", "", []string{"pekkoVersion"}},
		{"interpolated name, then text", "import play.core.PlayVersion\n" + "val s = s\"$PlayVersion.current\"", "", nil},
		{"escaped dollar", "import play.core.PlayVersion._\nval s = s\"$$pekkoVersion\"", "", nil},
		{"triple-quoted interpolation", "import play.core.PlayVersion\n" + "import play.core.PlayVersion._\nval s = s\"\"\"a \"q\" ${PlayVersion.current} pekkoVersion\"\"\"", "", []string{"current"}},
		{"quotes inside ${}", "import play.core.PlayVersion\n" + "val s = s\"${f(\"a\")} PlayVersion.current\"", "", nil},
		{"literal inside ${}", "import play.core.PlayVersion._\nval s = s\"${f(\"pekkoVersion\")}\"\nval v = current", "", []string{"current"}},
		{"interpolation inside ${}", "import play.core.PlayVersion\n" + "val s = s\"${f(s\"${PlayVersion.current} PlayVersion.pekkoVersion\")} PlayVersion.pekkoHttpVersion\"", "", []string{"current"}},
		{"braces and a character inside ${}", "import play.core.PlayVersion\n" + "val s = f\"${Map('}' -> 1).size}%d ${PlayVersion.current}\"", "", []string{"current"}},
		{"comment inside ${}", "import play.core.PlayVersion\n" + "val s = s\"${/* version } */ PlayVersion.pekkoVersion}\"\nval t = s\"${x // }\n} PlayVersion.current\"", "", []string{"pekkoVersion"}},
		{"unclosed ${}", "import play.core.PlayVersion\n" + "val s = s\"${PlayVersion.current", "", []string{"current"}},
		{"unclosed interpolation", "import play.core.PlayVersion\n" + "val s = s\"x pekkoVersion\nval v = PlayVersion.pekkoVersion", "", []string{"pekkoVersion"}},
		{"after a character literal", "import play.core.PlayVersion\n" + "val q = '\"'\nval v = PlayVersion.current", "", []string{"current"}},
		{"after an escaped character", "import play.core.PlayVersion\n" + "val q = '\\''\nval v = PlayVersion.current", "", []string{"current"}},
		{"after an escaped quote", "import play.core.PlayVersion\n" + `val s = "a\"b"; val v = PlayVersion.current`, "", []string{"current"}},
		{"other object", "MyVersion.pekkoVersion", "", nil},
		{"renamed object", "import play.core.{PlayVersion => PV}\nval v = PV.pekkoVersion", "", []string{"pekkoVersion"}},
		{"renamed object among others", "import _root_.play.core.{BuildLink, PlayVersion => PV}\nval v = PV . current", "", []string{"current"}},
		{"Scala 3 renamed object", "import play.core.PlayVersion as PV\nval v = PV.pekkoHttpVersion", "", []string{"pekkoHttpVersion"}},
		{"Scala 3 renamed object in braces", "import play.core.{PlayVersion as PV}\nval v = PV.current", "", []string{"current"}},
		{"Scala 3 renamed member", "import play.core.PlayVersion.{pekkoVersion as pv}", "", []string{"pekkoVersion"}},
		{"object imported, not renamed", "import play.core.{PlayVersion, BuildLink}\nval v = BuildLink.current", "", nil},
		{"renamed object, other member", "import play.core.{PlayVersion => PV}\nval v = PV.other", "", nil},
		{"unknown member", "import play.core.PlayVersion\n" + "PlayVersion.other", "", nil},
		{"unterminated comment", "import play.core.PlayVersion\n" + "PlayVersion.current /* PlayVersion.pekkoVersion", "", []string{"current"}},
		{"unterminated string", "import play.core.PlayVersion\n" + "PlayVersion.current \"\"\" PlayVersion.pekkoVersion", "", []string{"current"}},
		{"a call on the constant", "import play.core.PlayVersion\n" + "val v = PlayVersion.current.trim", "", []string{"current"}},
		// Play's sbt plugin does not import PlayVersion.
		{"PlayVersion without an import", "val v = PlayVersion.current", "", nil},
		{"PlayVersion of play.core._", "import play.core._\nval v = PlayVersion.current", "", []string{"current"}},
		// A PlayVersion of the sources is not Play's.
		{"another PlayVersion", "x % PlayVersion.pekkoVersion", "object PlayVersion { val pekkoVersion = \"1.0.3\" }", nil},
		{"another PlayVersion, renamed", "import pins.{PlayVersion => PV}\nx % PV.pekkoVersion", "package pins\nobject PlayVersion { val pekkoVersion = \"1.0.3\" }", nil},
		{"another PlayVersion that holds Play's", "x % PlayVersion.pekkoVersion", "object PlayVersion { val pekkoVersion = play.core.PlayVersion.pekkoVersion }", []string{"pekkoVersion"}},
		{"a val that holds one", "x % Versions.pekko", "object Versions { val pekko = \"1.0.3\"; val play = _root_.play.core.PlayVersion.current }", []string{"current"}},
	}
	constants := map[string]string{"current": "3.0.12", "pekkoHttpVersion": "1.0.1", "pekkoVersion": "1.0.3"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := []playSource{{text: c.src}}
			if c.scala != "" {
				files = append(files, playSource{text: c.scala, scala: true})
			}
			src := newPlaySrc(constants, files, &rawExport{}, &rawMeta{}, nil, "")
			var names []string
			for _, r := range src.references() {
				if !slices.Contains(names, r.constant) {
					names = append(names, r.constant)
				}
			}
			slices.Sort(names)
			if !reflect.DeepEqual(names, c.want) {
				t.Errorf("got %v, want %v", names, c.want)
			}
		})
	}
}

func TestPlayGoverns(t *testing.T) {
	cases := []struct {
		constant, group, name string
		want                  bool
	}{
		{"pekkoVersion", "org.apache.pekko", "pekko-stream", true},
		{"pekkoVersion", "org.apache.pekko", "pekko-actor-testkit-typed", true},
		{"pekkoVersion", "org.apache.pekko", "pekko-serialization-jackson", true},
		{"pekkoVersion", "org.apache.pekko", "pekko-http", false},
		{"pekkoVersion", "org.apache.pekko", "pekko-connectors-csv", false},
		{"pekkoVersion", "org.apache.pekko", "pekko-discovery-kubernetes-api", false},
		{"pekkoVersion", "org.apache.pekko", "pekko-persistence-jdbc", false},
		{"pekkoVersion", "org.apache.pekko", "stream", false},
		{"pekkoVersion", "com.example", "pekko-stream", false},
		{"pekkoHttpVersion", "org.apache.pekko", "pekko-http", true},
		{"pekkoHttpVersion", "org.apache.pekko", "pekko-http-core", true},
		{"pekkoHttpVersion", "org.apache.pekko", "pekko-parsing", true},
		{"pekkoHttpVersion", "org.apache.pekko", "pekko-stream", false},
		{"pekkoHttpVersion", "org.apache.pekko", "pekko-http2-support", true},
		{"pekkoHttpVersion", "org.apache.pekko", "pekko-connectors-http", false},
		{"akkaVersion", "com.typesafe.akka", "akka-actor", true},
		{"akkaVersion", "com.typesafe.akka", "akka-camel", true},
		{"akkaVersion", "com.typesafe.akka", "akka-http", false},
		{"akkaVersion", "com.typesafe.akka", "akka-stream-kafka", false},
		{"akkaHttpVersion", "com.typesafe.akka", "akka-http-spray-json", true},
		{"akkaHttpVersion", "com.typesafe.akka", "akka-http2-support", true},
		{"akkaHttpVersion", "org.apache.pekko", "akka-http", false},
		{"current", "org.playframework", "play-guice", true},
		{"current", "org.playframework", "play", true},
		{"current", "org.playframework", "play-ws", true},
		{"current", "com.typesafe.play", "play-server", true},
		{"current", "com.typesafe.play", "filters-helpers", true},
		{"current", "org.playframework", "play-json", false},
		{"current", "org.playframework", "play-json-joda", false},
		{"current", "org.playframework", "play-ws-standalone-json", false},
		{"current", "org.playframework", "play-ahc-ws-standalone", false},
		{"current", "org.playframework", "play-doc", false},
		{"current", "org.playframework", "play-docs", true},
		{"current", "org.playframework.twirl", "twirl-api", false},
		{"current", "com.typesafe.play", "twirl-api", false},
		{"current", "com.example", "play-x", false},
		{"jettyAlpnAgentVersion", "org.mortbay.jetty.alpn", "jetty-alpn-agent", true},
		{"scalaVersion", "org.scala-lang", "scala3-library", false},
		{"sbtVersion", "org.scala-sbt", "sbt", false},
		{"twirlVersion", "org.playframework.twirl", "twirl-api", false},
	}
	for _, c := range cases {
		if got := playGoverns(c.constant, c.group, c.name); got != c.want {
			t.Errorf("playGoverns(%q, %q, %q) = %v, want %v", c.constant, c.group, c.name, got, c.want)
		}
	}
}

// playSample is what the plugin writes for a Play build: the root build's
// projects, a project of another build, and the meta-build's constants.
const playSample = `{"sbtVersion":"1.13.2","modules":[
{"name":"root","scalaVersion":"3.3.7","scalaBinaryVersion":"3","root":true,"build":"file:/b/","base":"/b",
"dependencies":[
 {"group":"org.scala-lang","name":"scala3-library","artifact":"scala3-library_3","version":"3.3.7","crossVersion":"disabled","scope":"","attributes":{}},
 {"group":"org.playframework","name":"play-server","artifact":"play-server_3","version":"3.0.12","crossVersion":"binary","scope":"","attributes":{}},
 {"group":"org.playframework","name":"play-json","artifact":"play-json_3","version":"3.0.12","crossVersion":"binary","scope":"","attributes":{}},
 {"group":"org.apache.pekko","name":"pekko-stream","artifact":"pekko-stream_3","version":"1.0.3","crossVersion":"binary","scope":"","attributes":{}},
 {"group":"org.apache.pekko","name":"pekko-testkit","artifact":"pekko-testkit_3","version":"1.0.3","crossVersion":"binary","scope":"test","attributes":{}},
 {"group":"org.apache.pekko","name":"pekko-slf4j","artifact":"pekko-slf4j_3","version":"1.0.2","crossVersion":"binary","scope":"","attributes":{}},
 {"group":"org.apache.pekko","name":"pekko-connectors-csv","artifact":"pekko-connectors-csv_3","version":"1.0.3","crossVersion":"binary","scope":"","attributes":{}},
 {"group":"org.apache.pekko","name":"pekko-http","artifact":"pekko-http_3","version":"1.0.1","crossVersion":"binary","scope":"","attributes":{}}],
"crossBuilds":[{"scalaVersion":"2.13.16","scalaBinaryVersion":"2.13","dependencies":[
 {"group":"org.apache.pekko","name":"pekko-stream","artifact":"pekko-stream_2.13","version":"1.0.3","crossVersion":"binary","scope":"","attributes":{}}]}],
"repositories":[{"id":"public","url":"https://repo1.maven.org/maven2/"}]},
{"name":"other","scalaVersion":"3.3.7","scalaBinaryVersion":"3","build":"file:/elsewhere/","base":"/elsewhere",
"dependencies":[
 {"group":"org.apache.pekko","name":"pekko-stream","artifact":"pekko-stream_3","version":"1.0.3","crossVersion":"binary","scope":"","attributes":{}}],
"repositories":[{"id":"public","url":"https://repo1.maven.org/maven2/"}]}],
"meta":{"scalaVersion":"2.12.21","scalaBinaryVersion":"2.12","sbtBinaryVersion":"1.0","dependencies":[
 {"group":"org.playframework","name":"sbt-plugin","artifact":"sbt-plugin","version":"3.0.12","crossVersion":"disabled","scope":"","attributes":{"e:sbtVersion":"1.0","e:scalaVersion":"2.12"}}],
"repositories":[{"id":"public","url":"https://repo1.maven.org/maven2/"}],
"playVersion":{"current":"3.0.12","pekkoHttpVersion":"1.0.1","pekkoVersion":"1.0.3","sbtVersion":"1.9.9","scalaVersion":"2.13.16"}}}`

func playRaw(t *testing.T) *rawExport {
	t.Helper()
	var raw rawExport
	if err := json.Unmarshal([]byte(playSample), &raw); err != nil {
		t.Fatal(err)
	}
	return &raw
}

// markRoot marks the dependencies of playSample's root build, with the
// sources given: a .scala file of project/ when it starts with object or
// package, else a .sbt file of no project's folder.
func markRoot(p *model.Project, raw *rawExport, sources []string) {
	var modules []int
	for i, m := range raw.Modules {
		if m.Build == "file:/b/" {
			modules = append(modules, i)
		}
	}
	var files []playSource
	for _, s := range sources {
		files = append(files, playSource{text: s, scala: strings.HasPrefix(s, "object ") || strings.HasPrefix(s, "package ")})
	}
	markPlayManaged(p, raw, playBuild{"file:/b/", "/b", &raw.Meta}, modules, files)
}

func managedBy(m model.Module) map[string]string {
	out := map[string]string{}
	for _, d := range m.Dependencies {
		out[d.Artifact] = d.ManagedBy
	}
	return out
}

func TestMarkPlayManaged(t *testing.T) {
	raw := playRaw(t)
	p := toModel("/b", raw)
	markRoot(p, raw, []string{
		"// PlayVersion.current is not used\nimport play.core.PlayVersion\n",
		"import play.core.PlayVersion\n" + `libraryDependencies += "org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion`,
	})
	owner := "plugin org.playframework:sbt-plugin (play.core.PlayVersion.pekkoVersion)"
	want := map[string]string{
		"scala3-library_3": "",
		// current is named only in a comment.
		"play-server_3":   "",
		"play-json_3":     "",
		"pekko-stream_3":  owner,
		"pekko-testkit_3": owner,
		// Not the constant's value.
		"pekko-slf4j_3": "",
		// Released apart from Pekko.
		"pekko-connectors-csv_3": "",
		// pekkoHttpVersion is not named.
		"pekko-http_3": "",
	}
	if got := managedBy(p.Modules[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("root: got %v, want %v", got, want)
	}
	if d := p.Modules[0].CrossBuilds[0].Dependencies[0]; d.ManagedBy != owner {
		t.Errorf("cross build: %+v", d)
	}
	// Another build has a meta-build, and so a Play, of its own.
	if d := p.Modules[1].Dependencies[0]; d.ManagedBy != "" {
		t.Errorf("other build: %+v", d)
	}
	for _, d := range p.Modules[2].Dependencies {
		if d.ManagedBy != "" {
			t.Errorf("meta-build: %+v", d)
		}
	}
}

func TestMarkPlayManagedOwners(t *testing.T) {
	src := []string{"import play.core.PlayVersion._\nval deps = Seq(current, pekkoHttpVersion, scalaVersion)"}
	raw := playRaw(t)
	p := toModel("/b", raw)
	markRoot(p, raw, src)
	got := managedBy(p.Modules[0])
	if got["play-server_3"] != "plugin org.playframework:sbt-plugin (play.core.PlayVersion.current)" || got["play-json_3"] != "" ||
		got["pekko-http_3"] != "plugin org.playframework:sbt-plugin (play.core.PlayVersion.pekkoHttpVersion)" || got["pekko-stream_3"] != "" ||
		got["scala3-library_3"] != "" {
		t.Errorf("%v", got)
	}

	// Play reached the meta-build through another plugin.
	raw = playRaw(t)
	raw.Meta.Dependencies = nil
	p = toModel("/b", raw)
	markRoot(p, raw, src)
	if got := managedBy(p.Modules[0])["play-server_3"]; got != "plugin play.core.PlayVersion.current" {
		t.Errorf("without the plugin row: %q", got)
	}

	// Without the constants nothing is managed, whatever the sources say.
	raw = playRaw(t)
	raw.Meta.PlayVersion = nil
	p = toModel("/b", raw)
	markRoot(p, raw, src)
	for a, owner := range managedBy(p.Modules[0]) {
		if owner != "" {
			t.Errorf("no constants: %s managed by %q", a, owner)
		}
	}

	// A constant without a value marks nothing.
	raw = playRaw(t)
	raw.Meta.PlayVersion = map[string]string{"pekkoVersion": " "}
	p = toModel("/b", raw)
	markRoot(p, raw, []string{"import play.core.PlayVersion\nPlayVersion.pekkoVersion"})
	for a, owner := range managedBy(p.Modules[0]) {
		if owner != "" {
			t.Errorf("empty constant: %s managed by %q", a, owner)
		}
	}

	// A module the sources also pin with a literal of the same version
	// keeps its own version, wherever the constant is used.
	raw = playRaw(t)
	p = toModel("/b", raw)
	markRoot(p, raw, []string{
		"import play.core.PlayVersion\n" + `libraryDependencies += "org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion`,
		"libraryDependencies += \"org.apache.pekko\" %% \"pekko-testkit\"  %  \"1.0.3\" % Test // \"pekko-stream\" % \"1.0.3\"",
	})
	if got := managedBy(p.Modules[0]); got["pekko-testkit_3"] != "" || got["pekko-stream_3"] == "" {
		t.Errorf("literal pin: %v", got)
	}

	// A version owned elsewhere keeps its owner.
	raw = playRaw(t)
	p = toModel("/b", raw)
	p.Modules[0].Dependencies[3].ManagedBy = "bom com.example:bom"
	markRoot(p, raw, []string{"import play.core.PlayVersion\nPlayVersion.pekkoVersion"})
	if got := p.Modules[0].Dependencies[3].ManagedBy; got != "bom com.example:bom" {
		t.Errorf("owner replaced: %q", got)
	}
}

func TestPlaySources(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("build.sbt", "root.sbt")
	write("notes.scala", "root.scala")
	write("core/build.sbt", "core.sbt")
	write("core/src/main/scala/App.scala", "App.scala")
	write("unlisted/build.sbt", "unlisted.sbt")
	// What the meta-build compiles (Compile / unmanagedSources of sbt
	// 1.11.7 and 2.1.1): project/*.scala and the source folders under
	// project/src/main of its Scala version, with their subfolders.
	write("project/Deps.scala", "Deps.scala")
	write("project/.Hidden.scala", "hidden")
	write("project/src/main/scala/Src.scala", "Src.scala")
	write("project/src/main/scala/pkg/target/Deep.scala", "Deep.scala")
	write("project/src/main/scala/.H.scala", "hidden")
	write("project/src/main/scala/.hd/InHidden.scala", "InHidden.scala")
	write("project/src/main/scala-2.12/V212.scala", "V212.scala")
	write("project/src/main/scala-2/V2.scala", "V2.scala")
	write("project/src/main/scala-sbt-1.0/Sbt1.scala", "Sbt1.scala")
	write("project/src/main/scala-3/V3.scala", "V3.scala")
	write("project/src/main/scala-sbt-2/Sbt2.scala", "Sbt2.scala")
	// Not the build's: a subfolder of project/, tests, the meta-build's
	// own settings and another build's sources.
	write("project/sub/Nested.scala", "nested")
	write("project/target/Generated.scala", "generated")
	write("project/src/test/scala/T.scala", "test")
	write("project/plugins.sbt", "plugins.sbt")
	write("project/project/Meta.scala", "meta")
	for _, c := range []struct {
		scala3 bool
		want   []string
	}{
		{false, []string{"Deep.scala", "Deps.scala", "InHidden.scala", "Sbt1.scala", "Src.scala", "V2.scala", "V212.scala", "core.sbt", "root.sbt"}},
		{true, []string{"Deep.scala", "Deps.scala", "InHidden.scala", "Sbt2.scala", "Src.scala", "V3.scala", "core.sbt", "root.sbt"}},
	} {
		var got []string
		for _, f := range playSources(dir, []string{dir, filepath.Join(dir, "core"), ""}, c.scala3) {
			got = append(got, f.text)
			if f.scala != strings.HasSuffix(f.text, ".scala") {
				t.Errorf("%s: scala %v", f.text, f.scala)
			}
		}
		slices.Sort(got)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("scala3 %v: got %v, want %v", c.scala3, got, c.want)
		}
	}
}

// The export's constants and project folders reach the model: a project's
// own .sbt file names the constant.
func TestExtractPlayManaged(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "core")
	if err := os.MkdirAll(core, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "build.sbt"), []byte("libraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % play.core.PlayVersion.pekkoVersion\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "build.sbt"), []byte("libraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % play.core.PlayVersion.pekkoVersion\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The plugin writes the folders as sbt has them, with the root build's
	// URI, the project's Play AutoPlugins and the other build with its own
	// meta-build.
	sample := strings.NewReplacer(
		`"file:/b/"`, jsonString(fileURI(dir)),
		`"base":"/b"`, `"base":`+jsonString(core)+`,"playPlugins":["play.sbt.PlayScala"],"twirlVersion":"2.0.9"`,
		`"playVersion":{`, `"twirlVersion":"2.0.9","playVersion":{`,
		`"file:/elsewhere/"`, jsonString(fileURI(other)),
		`"base":"/elsewhere"`, `"base":`+jsonString(other),
		`"org.apache.pekko","name":"pekko-slf4j","artifact":"pekko-slf4j_3","version":"1.0.2"`, `"org.playframework.twirl","name":"twirl-api","artifact":"twirl-api_3","version":"2.0.9"`,
	).Replace(playSample)
	sample = strings.TrimSuffix(sample, "}") + `,"builds":[{"uri":` + jsonString(fileURI(other)) + `,"base":` + jsonString(other) +
		`,"meta":{"playVersion":{"pekkoVersion":"1.0.3"}}}]}`
	command := fakeTool(t, "write", "jvmupExport ", sample)
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
	if err != nil {
		t.Fatal(err)
	}
	got := managedBy(p.Modules[0])
	if got["pekko-stream_3"] != playOwner("pekkoVersion") || got["play-server_3"] != playOwner("current") ||
		got["twirl-api_3"] != "plugin org.playframework:sbt-plugin (twirlVersion)" {
		t.Errorf("root: %v", got)
	}
	if got := p.Modules[1].Dependencies[0].ManagedBy; got != "plugin play.core.PlayVersion.pekkoVersion" {
		t.Errorf("other build: %q", got)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestExpression(t *testing.T) {
	cases := map[string]string{
		` "1.0.3" % Test`:                    `"1.0.3"`,
		` "a\"b"`:                            `"a\"b"`,
		` PlayVersion . pekkoVersion % Test`: "PlayVersion.pekkoVersion",
		"\n  Versions.pekko,":                "Versions.pekko",
		" pv)":                               "pv",
		" v cross CrossVersion.full":         "v",
		` sys.props("v")`:                    "",
		` s"${v}-x"`:                         "",
		" v + \"-x\"":                        "",
		" (v)":                               "",
		"":                                   "",
	}
	for in, want := range cases {
		if got := expression(in); got != want {
			t.Errorf("expression(%q) = %q, want %q", in, got, want)
		}
	}
}

// depsRaw is a root build with one project and the dependencies deps
// ("group:name:version"), and Play's constants.
func depsRaw(constants map[string]string, deps ...string) *rawExport {
	raw := &rawExport{Modules: []rawModule{{Name: "root", Root: true, Build: "file:/b/", Base: "/b"}}}
	for _, d := range deps {
		f := strings.Split(d, ":")
		raw.Modules[0].Dependencies = append(raw.Modules[0].Dependencies, rawDep{Group: f[0], Name: f[1], Artifact: f[1], Version: f[2]})
	}
	raw.Meta.PlayVersion = constants
	raw.Meta.Dependencies = []rawDep{{Group: "org.playframework", Name: "sbt-plugin", Artifact: "sbt-plugin", Version: "3.0.12"}}
	return raw
}

var play3 = map[string]string{"current": "3.0.12", "pekkoVersion": "1.0.3", "pekkoHttpVersion": "1.0.1", "scalaVersion": "2.13.18", "sbtVersion": "1.13.0"}

func playOwner(n string) string {
	return "plugin org.playframework:sbt-plugin (play.core.PlayVersion." + n + ")"
}

// Each declaration is followed to its version: a constant, a val or def
// that holds one (in another file too), an import of it, or something
// else, which keeps the module checked whatever the other declarations name.
func TestMarkPlayDeclarations(t *testing.T) {
	cases := []struct {
		name    string
		sources []string
		want    string
	}{
		{"constant", []string{"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion`}, playOwner("pekkoVersion")},
		{"val in another file", []string{
			"object Versions { val pekko: String = play.core.PlayVersion.pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"val of a val", []string{"import play.core.PlayVersion\nlazy val v = Versions.pekko\nobject Versions { def pekko = PlayVersion.pekkoVersion }\nx += \"org.apache.pekko\" %% \"pekko-stream\" % v"}, playOwner("pekkoVersion")},
		{"renamed import", []string{"import play.core.PlayVersion.{pekkoVersion => pv}\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pv"}, playOwner("pekkoVersion")},
		{"renamed object", []string{"import play.core.{PlayVersion => PV}\nx += \"org.apache.pekko\" %% \"pekko-stream\" % PV.pekkoVersion"}, playOwner("pekkoVersion")},
		{"wildcard import", []string{"import play.core.PlayVersion._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion"}, playOwner("pekkoVersion")},
		{"Scala 3 renamed member", []string{"import play.core.PlayVersion.pekkoVersion as pv\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pv"}, playOwner("pekkoVersion")},
		// Two projects declare it at the same version: one follows the
		// constant, the other's version jvmup cannot follow.
		{"two declarations", []string{
			"import play.core.PlayVersion\n" + `lazy val a = project.settings(libraryDependencies += "org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion)`,
			`lazy val b = project.settings(libraryDependencies += "org.apache.pekko" %% "pekko-stream" % sys.props.getOrElse("v", "1.0.3"))`,
		}, ""},
		// Another project's declaration at another version is not this row's.
		{"declaration at another version", []string{
			"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion`,
			`"org.apache.pekko" %% "pekko-stream" % "1.0.2"`,
			"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoHttpVersion`,
		}, playOwner("pekkoVersion")},
		// The path names the object: Versions' val, not Other's.
		{"val of the object named, a literal", []string{
			"object Versions { val pekko = \"1.0.3\" }\nobject Other { val pekko = play.core.PlayVersion.pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, ""},
		{"val of the object named", []string{
			"object Versions { val pekko = play.core.PlayVersion.pekkoVersion }\nobject Other { val pekko = \"1.0.3\" }",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"nested object", []string{
			"object Dependencies {\n  object Versions { val pekko = play.core.PlayVersion.pekkoVersion }\n  val pekko = \"1.0.3\"\n}",
			"import Dependencies._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko",
		}, playOwner("pekkoVersion")},
		{"package", []string{
			"package build\n\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % build.Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"Scala 3 indented objects", []string{
			"object Versions:\n  val pekko = play.core.PlayVersion.pekkoVersion\n\nobject Other:\n  val pekko = \"1.0.3\"\n",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		// A member of a class is not the object's.
		{"class member", []string{
			"object Deps { class Pinned { val pekko = play.core.PlayVersion.pekkoVersion } }",
			`"org.apache.pekko" %% "pekko-stream" % Deps.pekko`,
		}, ""},
		{"object not in the sources", []string{
			"object Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Other.pekko`,
		}, ""},
		// Members of an object of the sources, imported.
		{"wildcard import of an object", []string{
			"object Deps { val pekko = play.core.PlayVersion.pekkoVersion }",
			"import Deps._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekko",
		}, playOwner("pekkoVersion")},
		{"import of a member", []string{
			"object Deps { val pekko = play.core.PlayVersion.pekkoVersion; val other = \"1.0.3\" }",
			"import Deps.{pekko => pv, other}\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pv",
		}, playOwner("pekkoVersion")},
		{"import of an object", []string{
			"package build\nobject Deps { val pekko = play.core.PlayVersion.pekkoVersion }",
			"import build.{Deps => D}\nx += \"org.apache.pekko\" %% \"pekko-stream\" % D.pekko",
		}, playOwner("pekkoVersion")},
		// sbt imports the autoImport objects of the plugins into .sbt files.
		{"autoImport", []string{
			"object JvmupTestPlugin extends AutoPlugin {\n  object autoImport { val pekko = play.core.PlayVersion.pekkoVersion }\n}",
			"x += \"org.apache.pekko\" %% \"pekko-stream\" % pekko",
		}, playOwner("pekkoVersion")},
		{"member of an object, not imported", []string{
			"object Deps { val pekko = play.core.PlayVersion.pekkoVersion }",
			"x += \"org.apache.pekko\" %% \"pekko-stream\" % pekko",
		}, ""},
		// A val of another scope does not hide the import.
		{"val of another object", []string{
			"object Other { val pekkoVersion = \"1.0.3\" }",
			"import play.core.PlayVersion._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion",
		}, playOwner("pekkoVersion")},
		{"val of another block", []string{"import play.core.PlayVersion._\nval n = { val pekkoVersion = \"1.0.3\"; 1 }\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion"}, playOwner("pekkoVersion")},
		{"val of the block around", []string{"import play.core.PlayVersion._\nlazy val a = project.settings({\n  val pekkoVersion = \"1.0.3\"\n  libraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion\n})"}, ""},
		// A val of a .sbt file is that file's only.
		{"val of another .sbt file", []string{"val pekko = play.core.PlayVersion.pekkoVersion", "x += \"org.apache.pekko\" %% \"pekko-stream\" % pekko"}, ""},
		// The name is imported from elsewhere: not the wildcard's.
		{"import hides the wildcard", []string{"import play.core.PlayVersion._\nimport com.example.Deps.pekkoVersion\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion"}, ""},
		{"two wildcards that differ", []string{
			"object Deps { val pekkoVersion = \"1.0.3\" }",
			"import play.core.PlayVersion._\nimport Deps._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion",
		}, ""},
		// sbt hoists the imports of a .sbt file; a .scala file's hold after them.
		{"import after the use", []string{"x += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion\nimport play.core.PlayVersion._"}, playOwner("pekkoVersion")},
		{"import inside an object", []string{
			"object Deps {\n  import play.core.PlayVersion._\n  val pekko = pekkoVersion\n}\nobject Other { val pekko2 = pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Deps.pekko`,
		}, playOwner("pekkoVersion")},
		// Only play.core's PlayVersion is Play's.
		{"another PlayVersion, imported", []string{
			"package pins\nobject PlayVersion { val pekkoVersion = \"1.0.3\" }",
			"import pins.PlayVersion.pekkoVersion\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion",
		}, ""},
		{"another PlayVersion, by its name", []string{
			"package pins\nobject PlayVersion { val pekkoVersion = \"1.0.3\" }",
			"import pins._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % PlayVersion.pekkoVersion",
		}, ""},
		// The object the wildcard import brings, not another of its name.
		{"object of an imported object", []string{
			"object A { object Versions { val pekko = play.core.PlayVersion.pekkoVersion } }\nobject B { object Versions { val pekko = \"1.0.3\" } }",
			"import A._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko",
		}, playOwner("pekkoVersion")},
		// A name the selector hides is not the wildcard's.
		{"hidden from the wildcard", []string{
			"object Deps { val pekkoVersion = \"1.0.3\" }",
			"import play.core.PlayVersion._\nimport Deps.{pekkoVersion => _, _}\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion",
		}, playOwner("pekkoVersion")},
		// Only an AutoPlugin's autoImport is imported.
		{"autoImport of no plugin", []string{
			"object JvmupTestPlugin extends AutoPlugin {\n  object autoImport { val pekko = play.core.PlayVersion.pekkoVersion }\n}\nobject Unrelated {\n  object autoImport { val pekko = \"1.0.3\" }\n}",
			"x += \"org.apache.pekko\" %% \"pekko-stream\" % pekko",
		}, playOwner("pekkoVersion")},
		{"CRLF", []string{
			"package build\r\n\r\nobject Versions:\r\n  val pekko = play.core.PlayVersion.pekkoVersion\r\n\r\nobject Other:\r\n  val pekko = \"1.0.3\"\r\n",
			`"org.apache.pekko" %% "pekko-stream" % build.Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"import of another object's body", []string{
			"object Deps {\n  import play.core.PlayVersion._\n}\nobject Other { val pekko = pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Other.pekko`,
		}, ""},
		{"same constant twice", []string{
			"object Versions { val pekko = play.core.PlayVersion.pekkoVersion }\nobject Other { val pekko = _root_.play.core.PlayVersion.pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		// A path names an object in scope only: not one of a package that
		// is not imported, which a library jvmup cannot see may shadow.
		{"object of a package not imported", []string{
			"package build\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, ""},
		{"object of a library's package", []string{
			"package build\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			"import com.example.lib._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko",
		}, ""},
		{"object of a library, renamed", []string{
			"package build\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			"import com.example.{Deps => Versions}\nx += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko",
		}, ""},
		{"object of the package", []string{
			"package build\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			"package build\nobject Deps { val all = Seq(\"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko) }",
		}, playOwner("pekkoVersion")},
		{"object of an outer package clause", []string{
			"package build\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			"package build\npackage deps\nobject Deps { val all = Seq(\"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko) }",
		}, playOwner("pekkoVersion")},
		{"object of the parent of the package", []string{
			"package build\nobject Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			"package build.deps\nobject Deps { val all = Seq(\"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko) }",
		}, ""},
		{"import relative to an import", []string{
			"package build\nobject Deps { object Versions { val pekko = play.core.PlayVersion.pekkoVersion } }",
			"import build._\nimport Deps.Versions\nx += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko",
		}, playOwner("pekkoVersion")},
		// sbt imports an AutoPlugin object by its name into .sbt files.
		{"AutoPlugin of a package", []string{
			"package build\nobject JvmupTestPlugin extends AutoPlugin { val pekko = play.core.PlayVersion.pekkoVersion }",
			"x += \"org.apache.pekko\" %% \"pekko-stream\" % JvmupTestPlugin.pekko",
		}, playOwner("pekkoVersion")},
		{"object of a plugin's autoImport", []string{
			"package build\nobject JvmupTestPlugin extends AutoPlugin {\n  object autoImport { object Versions { val pekko = play.core.PlayVersion.pekkoVersion } }\n}",
			"x += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko",
		}, playOwner("pekkoVersion")},
		{"object of a plugin's autoImport, in a .scala file", []string{
			"package build\nobject JvmupTestPlugin extends AutoPlugin {\n  object autoImport { object Versions { val pekko = play.core.PlayVersion.pekkoVersion } }\n}",
			"object Deps { val all = Seq(\"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko) }",
		}, ""},
		{"Scala 3 top-level val of a package", []string{
			"package build\n\nval pekko = play.core.PlayVersion.pekkoVersion\n",
			"x += \"org.apache.pekko\" %% \"pekko-stream\" % pekko",
		}, ""},
		{"Scala 3 top-level val of a package, imported", []string{
			"package build\n\nval pekko = play.core.PlayVersion.pekkoVersion\n",
			"import build.*\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekko",
		}, playOwner("pekkoVersion")},
		// The vals of a Scala 3 indented def body are not the object's.
		{"Scala 3 indented def body", []string{
			"object Versions:\n  import play.core.PlayVersion.*\n  def pinned: String =\n    val pekkoVersion = \"1.0.3\"\n    pekkoVersion\n  val pekko = pekkoVersion\n",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"Scala 3 indented def body with parameters", []string{
			"object Versions:\n  import play.core.PlayVersion.*\n  private def pinned(n: Int)(using x: Int): String =\n    val pekkoVersion = \"1.0.3\"\n    pekkoVersion\n\n  val pekko = pekkoVersion\n",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"val of a Scala 3 indented def body", []string{
			"object Versions:\n  def pinned =\n    val pekko = play.core.PlayVersion.pekkoVersion\n    pekko\n",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, ""},
		{"indented def body in braces", []string{
			"object Versions {\n  import play.core.PlayVersion._\n  def pinned =\n    { val pekkoVersion = \"1.0.3\"; pekkoVersion }\n  val pekko = pekkoVersion }\nobject Other { val x =\n  1 }",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		{"indented val body", []string{
			"object Versions:\n  import play.core.PlayVersion.*\n  val pinned =\n    val pekkoVersion = \"1.0.3\"\n    Seq(\n  pekkoVersion)\n  val pekko = pekkoVersion\n",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		// A helper with Play's constant marks the family; one with another
		// object's PlayVersion does not.
		{"helper, another PlayVersion", []string{
			"object PlayVersion { val pekkoVersion = \"1.0.3\" }",
			`Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % PlayVersion.pekkoVersion)`,
		}, ""},
		{"helper, another PlayVersion renamed", []string{
			"package pins\nobject PlayVersion { val pekkoVersion = \"1.0.3\" }",
			"import pins.{PlayVersion => PV}\n" + `Seq("pekko-stream").map("org.apache.pekko" %% _ % PV.pekkoVersion)`,
		}, ""},
		{"helper, a val that holds the constant", []string{
			"object Versions { val pekko = play.core.PlayVersion.pekkoVersion }",
			`Seq("pekko-stream").map("org.apache.pekko" %% _ % Versions.pekko)`,
		}, playOwner("pekkoVersion")},
		{"Scala 3 indented def body after a signature on lines", []string{
			"object Versions:\n  import play.core.PlayVersion.*\n  def pinned(\n      n: Int\n  ) =\n    val pekkoVersion = \"1.0.3\"\n    pekkoVersion\n  val pekko = pekkoVersion\n",
			`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
		}, playOwner("pekkoVersion")},
		// A local object named PlayVersion is not Play's either.
		{"PlayVersion local to a def body", []string{
			"object Deps:\n  def all =\n    object PlayVersion:\n      val pekkoVersion = \"1.0.3\"\n    Seq(\"org.apache.pekko\" %% \"pekko-stream\" % PlayVersion.pekkoVersion)\n",
		}, ""},
		// An import's path is bound by the imports before it.
		{"wildcard of an object renamed PlayVersion", []string{
			"package pins\nobject Versions { val pekkoVersion = \"1.0.3\" }",
			"import pins.{Versions => PlayVersion}\nimport PlayVersion._\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion",
		}, ""},
		{"member of an object renamed PlayVersion", []string{
			"package pins\nobject Versions { val pekkoVersion = \"1.0.3\" }",
			"import pins.{Versions => PlayVersion}\nimport PlayVersion.pekkoVersion\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion",
		}, ""},
		{"cycle", []string{"val a = b\nval b = a\nx += \"org.apache.pekko\" %% \"pekko-stream\" % a"}, ""},
		{"name without import", []string{"x += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion"}, ""},
		{"wildcard in another file", []string{"import play.core.PlayVersion._", "x += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion"}, ""},
		{"local val shadows", []string{"import play.core.PlayVersion._\nval pekkoVersion = \"1.0.3\"\nx += \"org.apache.pekko\" %% \"pekko-stream\" % pekkoVersion"}, ""},
		// An expression jvmup cannot follow: the version is the build's,
		// though another module names the constant.
		{"unknown expression", []string{
			"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-actor" % PlayVersion.pekkoVersion`,
			"val mine = sys.env.getOrElse(\"PEKKO\", \"1.0.3\")\nx += \"org.apache.pekko\" %% \"pekko-stream\" % mine",
		}, ""},
		{"call", []string{"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-actor" % PlayVersion.pekkoVersion`, `"org.apache.pekko" %% "pekko-stream" % version("pekko")`}, ""},
		{"undefined name", []string{"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-actor" % PlayVersion.pekkoVersion`, `"org.apache.pekko" %% "pekko-stream" % fromPlugin`}, ""},
		{"literal", []string{`"org.apache.pekko" %% "pekko-stream" % "1.0.3"`, "import play.core.PlayVersion\n" + `"pekko-actor" % PlayVersion.pekkoVersion`}, ""},
		{"literal and constant", []string{"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion`, `"org.apache.pekko" %% "pekko-stream" % "1.0.3" % Test`}, ""},
		{"another constant's value", []string{"import play.core.PlayVersion\n" + `"org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoHttpVersion`}, ""},
		// A helper: the family of a constant the sources name, as before.
		{"helper", []string{"import play.core.PlayVersion\n" + `Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % PlayVersion.pekkoVersion)`}, playOwner("pekkoVersion")},
		{"helper, no constant", []string{`Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % v)`}, ""},
		// The constant's name in an interpolated string's text is not a use.
		{"helper, the name in an interpolated string", []string{"import play.core.PlayVersion._\nval label = s\"pekkoVersion\"\n" +
			`Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % v)`}, ""},
		{"helper, the name interpolated", []string{"import play.core.PlayVersion._\nval label = s\"$pekkoVersion\"\n" +
			`Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % v)`}, playOwner("pekkoVersion")},
		{"comment", []string{"import play.core.PlayVersion\n" + `// "org.apache.pekko" %% "pekko-stream" % "1.0.3"` + "\nx += \"org.apache.pekko\" %% \"pekko-stream\" % PlayVersion.pekkoVersion"}, playOwner("pekkoVersion")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
			p := toModel("/b", raw)
			markRoot(p, raw, c.sources)
			if got := p.Modules[0].Dependencies[0].ManagedBy; got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A constant jvmup has no family for (Play 2.9's jacksonVersion) marks
// the modules declared with it; scalaVersion and sbtVersion never do.
func TestMarkPlayOtherConstants(t *testing.T) {
	constants := map[string]string{"current": "2.9.12", "akkaVersion": "2.6.21", "jacksonVersion": "2.14.3", "scalaVersion": "2.13.18", "sbtVersion": "1.13.0"}
	raw := depsRaw(constants, "com.fasterxml.jackson.core:jackson-databind:2.14.3", "com.fasterxml.jackson.core:jackson-core:2.14.3",
		"com.fasterxml.jackson.core:jackson-annotations:2.14.3", "org.scala-lang:scala-library:2.13.18", "com.example:twirl-extras:9.9.9")
	raw.Meta.PlayVersion["twirlVersion"] = "9.9.9"
	raw.Meta.Dependencies[0].Group = "com.typesafe.play"
	p := toModel("/b", raw)
	markRoot(p, raw, []string{
		"import play.core.PlayVersion\n" +
			`libraryDependencies += "com.fasterxml.jackson.core" % "jackson-databind" % PlayVersion.jacksonVersion` + "\n" +
			`libraryDependencies += "com.fasterxml.jackson.core" % "jackson-core" % "2.14.3"` + "\n" +
			`Seq("jackson-annotations").map("com.fasterxml.jackson.core" % _ % PlayVersion.jacksonVersion)` + "\n" +
			`libraryDependencies += "org.scala-lang" % "scala-library" % PlayVersion.scalaVersion` + "\n" +
			`libraryDependencies += "com.example" %% "twirl-extras" % PlayVersion.twirlVersion`,
	})
	want := map[string]string{
		"jackson-databind":    "plugin com.typesafe.play:sbt-plugin (play.core.PlayVersion.jacksonVersion)",
		"jackson-core":        "",
		"jackson-annotations": "",
		"scala-library":       "",
		"twirl-extras":        "plugin com.typesafe.play:sbt-plugin (play.core.PlayVersion.twirlVersion)",
	}
	if got := managedBy(p.Modules[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Play's modules that the build does not name come from the plugin: in a
// project with Play's AutoPlugins (play-server, play-test, ...) or as a
// PlayImport component (guice) anywhere.
func TestMarkPlayPluginRows(t *testing.T) {
	raw := depsRaw(play3, "org.playframework:play-server:3.0.12", "org.playframework:play-guice:3.0.12",
		"org.playframework:play-json:3.0.12", "org.playframework:play-cache:3.0.12", "org.playframework:play-test:3.0.11",
		"org.playframework:play-mailer:3.0.12", "org.apache.pekko:pekko-stream:1.0.3")
	raw.Modules[0].PlayPlugins = []string{"play.sbt.PlayScala", "play.twirl.sbt.SbtTwirl"}
	lib := raw.Modules[0]
	lib.Name, lib.Root, lib.PlayPlugins = "lib", false, []string{"play.twirl.sbt.SbtTwirl"}
	raw.Modules = append(raw.Modules, lib)
	raw.Meta.PlayComponents = []string{"org.playframework:play-guice", "org.playframework:play-test"}
	sources := []string{"libraryDependencies ++= Seq(guice, \"org.playframework\" %% \"play-cache\" % \"3.0.12\")"}
	p := toModel("/b", raw)
	markRoot(p, raw, sources)
	owner := playOwner("current")
	web := map[string]string{
		"play-server": owner, "play-guice": owner,
		// Released apart from Play.
		"play-json": "", "play-mailer": "",
		// Declared with a literal.
		"play-cache": "",
		// Not the plugin's version.
		"play-test":    "",
		"pekko-stream": "",
	}
	if got := managedBy(p.Modules[0]); !reflect.DeepEqual(got, web) {
		t.Errorf("Play project: got %v, want %v", got, web)
	}
	// Without Play's AutoPlugins only the components.
	web["play-server"] = ""
	if got := managedBy(p.Modules[1]); !reflect.DeepEqual(got, web) {
		t.Errorf("other project: got %v, want %v", got, web)
	}

	// A build that names the module writes its version itself.
	raw = depsRaw(play3, "org.playframework:play-server:3.0.12")
	raw.Modules[0].PlayPlugins = []string{"play.sbt.PlayScala"}
	p = toModel("/b", raw)
	markRoot(p, raw, []string{`Seq("play-server").map("org.playframework" %% _ % v)`})
	if got := p.Modules[0].Dependencies[0].ManagedBy; got != "" {
		t.Errorf("named: %q", got)
	}
}

func TestMarkTwirl(t *testing.T) {
	cases := []struct {
		name      string
		constants map[string]string
		plugins   []rawDep
		group     string
		version   string
		sources   []string
		want      string
	}{
		{"with Play", play3, nil, "org.playframework.twirl", "2.0.9", nil, "plugin org.playframework:sbt-plugin (twirlVersion)"},
		{"sbt-twirl alone", nil, []rawDep{{Group: "org.playframework.twirl", Name: "sbt-twirl"}}, "org.playframework.twirl", "2.0.9", nil,
			"plugin org.playframework.twirl:sbt-twirl (twirlVersion)"},
		{"no plugin row", nil, []rawDep{}, "org.playframework.twirl", "2.0.9", nil, "plugin play.twirl.sbt.SbtTwirl (twirlVersion)"},
		{"Twirl 1", play3, nil, "com.typesafe.play", "2.0.9", nil, "plugin org.playframework:sbt-plugin (twirlVersion)"},
		{"other group", play3, nil, "com.example", "2.0.9", nil, ""},
		{"other version", play3, nil, "org.playframework.twirl", "2.0.8", nil, ""},
		// The project's twirlVersion is not sbt-twirl's own.
		{"twirlVersion set", play3, nil, "org.playframework.twirl", "2.0.9", []string{"default:2.0.8"}, ""},
		{"default unknown", play3, nil, "org.playframework.twirl", "2.0.9", []string{"default:"}, ""},
		{"declared with the setting, set", play3, nil, "org.playframework.twirl", "2.0.9",
			[]string{"default:2.0.8", `libraryDependencies += "org.playframework.twirl" %% "twirl-api" % twirlVersion.value`}, ""},
		{"declared with the setting", play3, nil, "org.playframework.twirl", "2.0.9",
			[]string{`libraryDependencies += "org.playframework.twirl" %% "twirl-api" % TwirlKeys.twirlVersion.value`}, "plugin org.playframework:sbt-plugin (twirlVersion)"},
		{"declared with a literal", play3, nil, "org.playframework.twirl", "2.0.9",
			[]string{`libraryDependencies += "org.playframework.twirl" %% "twirl-api" % "2.0.9"`}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := depsRaw(c.constants, c.group+":twirl-api:"+c.version)
			if c.plugins != nil {
				raw.Meta.Dependencies = c.plugins
			}
			raw.Modules[0].TwirlVersion = "2.0.9"
			raw.Meta.TwirlVersion = "2.0.9"
			sources := c.sources
			if len(sources) > 0 && strings.HasPrefix(sources[0], "default:") {
				raw.Meta.TwirlVersion = strings.TrimPrefix(sources[0], "default:")
				sources = sources[1:]
			}
			p := toModel("/b", raw)
			markRoot(p, raw, sources)
			if got := p.Modules[0].Dependencies[0].ManagedBy; got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// Each build is marked with its own meta-build's constants and its own
// sources.
func TestMarkPlayBuilds(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	writeFiles(t, other, map[string]string{"build.sbt": "lazy val olib = project\n", "olib/build.sbt": `libraryDependencies += "org.apache.pekko" %% "pekko-stream" % play.core.PlayVersion.pekkoVersion` + "\n"})
	writeFiles(t, dir, map[string]string{"build.sbt": `libraryDependencies += "org.apache.pekko" %% "pekko-stream" % play.core.PlayVersion.pekkoVersion` + "\n"})
	raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
	raw.Modules[0].Build = fileURI(dir)
	raw.Modules = append(raw.Modules,
		rawModule{Name: "olib", Build: fileURI(other), Base: filepath.Join(other, "olib"), Dependencies: []rawDep{{Group: "org.apache.pekko", Name: "pekko-stream", Artifact: "pekko-stream", Version: "1.0.2"}}},
		rawModule{Name: "unread", Build: "git:https://example.com/x", Dependencies: []rawDep{{Group: "org.apache.pekko", Name: "pekko-stream", Artifact: "pekko-stream", Version: "1.0.2"}}})
	raw.Builds = []rawBuild{
		{URI: fileURI(other), Base: other, Meta: rawMeta{
			PlayVersion:  map[string]string{"pekkoVersion": "1.0.2"},
			Dependencies: []rawDep{{Group: "com.example", Name: "sbt-plugin"}, {Group: "com.typesafe.play", Name: "sbt-plugin"}},
		}},
		// No folder: nothing to read.
		{URI: "git:https://example.com/x", Meta: rawMeta{PlayVersion: map[string]string{"pekkoVersion": "1.0.2"}}},
	}
	p := toModel(dir, raw)
	markPlay(p, dir, raw)
	if got := p.Modules[0].Dependencies[0].ManagedBy; got != playOwner("pekkoVersion") {
		t.Errorf("root: %q", got)
	}
	if got := p.Modules[1].Dependencies[0].ManagedBy; got != "plugin com.typesafe.play:sbt-plugin (play.core.PlayVersion.pekkoVersion)" {
		t.Errorf("other build: %q", got)
	}
	if got := p.Modules[2].Dependencies[0].ManagedBy; got != "" {
		t.Errorf("unread build: %q", got)
	}

	// The other build without Play: its modules stay checked, whatever the
	// root build's constants.
	raw.Builds[0].Meta = rawMeta{}
	p = toModel(dir, raw)
	markPlay(p, dir, raw)
	if got := p.Modules[1].Dependencies[0].ManagedBy; got != "" {
		t.Errorf("other build without Play: %q", got)
	}
}

// A declaration counts for the projects whose settings it may be, as sbt
// gives them: a project definition its own project's, any other statement
// of a .sbt file the project based in that folder, and a statement that
// names the build, a val other statements use or a file of project/ any
// project's. The module that Play's plugin adds to a Play project stays
// the plugin's when another project writes its version.
func TestMarkPlayPerProject(t *testing.T) {
	line := `libraryDependencies += "org.playframework" %% "play-server" % "3.0.12"`
	// Every project of the build, defined.
	defined := "lazy val api = project\nlazy val web = project\nlazy val other = project\n"
	cases := []struct {
		name  string
		files map[string]string
		// api and web: the owner of play-server in each.
		api, web string
		// sbt is the build's sbt version; "" is sbt 1.
		sbt string
	}{
		{"project definition", map[string]string{"build.sbt": "lazy val api = project.settings(\n  " + line + "\n)\n\nlazy val web = (project in file(\"web\"))\n  .enablePlugins(PlayScala)\n"}, "", playOwner("current"), ""},
		{"Project with an id", map[string]string{"build.sbt": "lazy val apiProject = Project(\"api\", file(\"api\")).settings(" + line + ")\nlazy val web = project\n"}, "", playOwner("current"), ""},
		{"the project's folder", map[string]string{"build.sbt": "lazy val api = project\nlazy val web = project\n", "api/build.sbt": line + "\n"}, "", playOwner("current"), ""},
		{"a project defined in another folder", map[string]string{"build.sbt": "lazy val web = project\n", "other/build.sbt": "lazy val api = project.settings(" + line + ")\n"}, "", playOwner("current"), ""},
		{"quoted project name", map[string]string{"build.sbt": "lazy val `api` = project.settings(" + line + ")\nlazy val web = project\n"}, "", playOwner("current"), ""},
		{"indented first statement", map[string]string{"build.sbt": "  lazy val api = project.settings(" + line + ")\nlazy val web = project\n"}, "", playOwner("current"), ""},
		{"comment before the first statement", map[string]string{"build.sbt": "/* the API */ lazy val api = project.settings(" + line + ")\nlazy val web = project\n"}, "", playOwner("current"), ""},
		{"Scala 3 wildcard import", map[string]string{"build.sbt": "import play.core.PlayVersion.*\nlazy val api = project.settings(" + line + ")\nlazy val web = project\n"}, "", playOwner("current"), ""},
		// Another project's definition does not reach the Play project.
		{"defined in the Play project's folder", map[string]string{"web/build.sbt": "lazy val api = (project in file(\"../api\")).settings(" + line + ")\n"}, "", playOwner("current"), ""},
		// Not placed: any project may have it.
		{"shared val", map[string]string{"build.sbt": "val common = Seq(" + line + ")\nlazy val api = project.settings(common)\nlazy val web = project\n"}, "", "", ""},
		{"ThisBuild", map[string]string{"api/build.sbt": "ThisBuild / " + line + "\n"}, "", "", ""},
		{"inThisBuild", map[string]string{"build.sbt": "lazy val api = project.settings(inThisBuild(" + line + "))\n"}, "", "", ""},
		{"another project's scope", map[string]string{"build.sbt": "lazy val api = project\nlazy val web = project\nweb / " + line + "\n"}, "", "", ""},
		{"a quoted project's scope", map[string]string{"build.sbt": "lazy val api = project\nlazy val `web-app` = project\n`web-app` / " + line + "\n"}, "", "", ""},
		{"sbt 1 scope", map[string]string{"build.sbt": "lazy val api = project\nlazy val web = project\n" + strings.Replace(line, " +=", " in web +=", 1) + "\n"}, "", "", ""},
		{"project/", map[string]string{"project/Deps.scala": "object Deps { val server = \"org.playframework\" %% \"play-server\" % \"3.0.12\" }\n"}, "", "", ""},
		{"not a project of the build", map[string]string{"build.sbt": "lazy val gone = project.settings(" + line + ")\n"}, "", "", ""},
		{"Project without a literal id", map[string]string{"build.sbt": "lazy val api = Project(apiId, file(\"api\")).settings(" + line + ")\n"}, "", "", ""},
		// The root folder's bare settings are the root project's.
		{"root project", map[string]string{"build.sbt": line + "\n"}, playOwner("current"), playOwner("current"), ""},
		// sbt 2 injects the root folder's bare settings into every subproject.
		{"sbt 2 root folder", map[string]string{"build.sbt": "lazy val api = project\nlazy val web = project\n" + line + "\n"}, "", "", "2.1.1"},
		// A subproject's own folder keeps its bare settings for itself.
		{"sbt 2 project folder", map[string]string{"api/build.sbt": line + "\n"}, "", playOwner("current"), "2.1.1"},
		// A val of a .sbt file counts for the projects its file gives
		// settings to: the folder's and those it defines.
		{"val of a project's folder", map[string]string{"build.sbt": defined, "api/build.sbt": "val pinned = Seq(" + line + ")\nlibraryDependencies ++= pinned\n"}, "", playOwner("current"), ""},
		{"def of a project's folder", map[string]string{"build.sbt": defined, "api/build.sbt": "def pinned(): Seq[ModuleID] = Seq(" + line + ")\nlibraryDependencies ++= pinned()\n"}, "", playOwner("current"), ""},
		{"val of the root folder", map[string]string{"build.sbt": "val pinned = Seq(" + line + ")\nlazy val api = project.settings(libraryDependencies ++= pinned)\nlazy val other = project\n", "web/build.sbt": "lazy val web = project\n"}, "", playOwner("current"), ""},
		{"val of a folder, for a project it defines", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\n", "api/build.sbt": "val pinned = Seq(" + line + ")\nlazy val web = (project in file(\"../web\")).settings(libraryDependencies ++= pinned)\n"}, "", "", ""},
		{"val of a folder, for a project named so", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\n", "api/build.sbt": "val pinned = Seq(" + line + ")\nlazy val web = module(\"web\", pinned)\n"}, "", "", ""},
		{"val of a folder, for the build", map[string]string{"build.sbt": defined, "api/build.sbt": "val pinned = Seq(" + line + ")\nThisBuild / libraryDependencies ++= pinned\n"}, "", "", ""},
		{"val of a folder, for a project of unknown id", map[string]string{"build.sbt": defined, "api/build.sbt": "val pinned = Seq(" + line + ")\nlazy val x = Project(webId, file(\"../web\")).settings(libraryDependencies ++= pinned)\n"}, "", "", ""},
		// A lazy val named as a project that has no other definition may
		// be its definition (by a helper); one of another type, or of a
		// project defined elsewhere, is not (sbt takes only vals of type
		// Project, as sbt 1.11.7 and 2.1.1 do with lazy val api = Seq(...)
		// beside lazy val api = project in another folder).
		{"a project made by a helper", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\nlazy val web = module(\"web\")\n", "api/build.sbt": "val pinned = Seq(" + line + ")\nlibraryDependencies ++= pinned\n"}, "", playOwner("current"), ""},
		{"a project made by a helper, of type Project", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\nlazy val web: sbt.Project = make(webId)\n", "api/build.sbt": "val pinned = Seq(" + line + ")\nlibraryDependencies ++= pinned\n"}, "", playOwner("current"), ""},
		{"a project made by a helper of project", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\nlazy val web = playModule(project)\n", "api/build.sbt": "val pinned = Seq(" + line + ")\nlibraryDependencies ++= pinned\n"}, "", playOwner("current"), ""},
		{"a lazy val named as a project, not one", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\nval pinned = Seq(" + line + ")\nlazy val webProject = mkWeb(pinned)\n", "api/build.sbt": "lazy val web = Seq(organization := \"x\")\n"}, "", "", ""},
		{"a lazy val named as a project, of another type", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\nval pinned = Seq(" + line + ")\nlazy val webProject = mkWeb(pinned)\n", "api/build.sbt": "lazy val web: Seq[Setting[_]] = module(\"web\")\n"}, "", "", ""},
		{"a lazy val named as a project, a collection of its id", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\nval pinned = Seq(" + line + ")\nlazy val webProject = mkWeb(pinned)\n", "api/build.sbt": "lazy val web = Seq(\"web\")\n"}, "", "", ""},
		// Scala 2 goes on with a condition on the next lines.
		{"sbt 1: a val's value that is a condition on lines", map[string]string{"build.sbt": "lazy val api = project.settings(libraryDependencies ++= pinned)\nval pinned =\n  if (sys.props.contains(\"pin\"))\n    Seq(" + line + ")\n  else Nil\n", "other/build.sbt": "lazy val web = project.in(file(\"../web\"))\nlazy val other = project.in(file(\".\"))\n"}, "", playOwner("current"), "1.11.7"},
		{"a lazy val named as a project defined elsewhere", map[string]string{"build.sbt": defined, "api/build.sbt": "val pinned = Seq(" + line + ")\nlazy val web = Seq(libraryDependencies ++= pinned)\nweb\n"}, "", playOwner("current"), ""},
		// A project jvmup finds no definition of may be defined anywhere.
		{"val of a folder, a project not found", map[string]string{"build.sbt": "lazy val api = project\nlazy val web = project\n", "api/build.sbt": "val pinned = Seq(" + line + ")\nlibraryDependencies ++= pinned\n"}, "", "", ""},
		// sbt 2 gives the bare settings of the build's folder to every
		// project; a project folder's stay its own.
		{"sbt 2: the root folder's bare settings", map[string]string{"build.sbt": defined + line + "\n"}, "", "", "2.1.1"},
		{"sbt 2: a project folder's bare settings", map[string]string{"build.sbt": defined, "api/build.sbt": line + "\n"}, "", playOwner("current"), "2.1.1"},
		{"sbt 1: the root folder's bare settings", map[string]string{"build.sbt": defined + line + "\n"}, playOwner("current"), playOwner("current"), "1.11.7"},
		{"val of a folder, through a scoped val", map[string]string{"build.sbt": defined, "api/build.sbt": "val pinned = Seq(" + line + ")\nval shared = LocalProject(\"web\") / libraryDependencies ++= pinned\nshared\n"}, "", "", ""},
		// A Scala 3 indented def body is one statement.
		{"sbt 2: Scala 3 def of a folder", map[string]string{"build.sbt": "lazy val api = project\nlazy val other = project\n", "api/build.sbt": "def pinned =\n  val v = \"3.0.12\"\n  Seq(\"org.playframework\" %% \"play-server\" % v)\nlazy val web = (project in file(\"../web\")).settings(libraryDependencies ++= pinned)\n"}, "", "", "2.1.1"},
	}
	// A deeper-indented line after a definition's '=': its body in sbt 2
	// (Scala 3), a statement of its own in sbt 1 (Scala 2), as sbt 1.11.7
	// and 2.1.1 apply it.
	indented := map[string]string{"build.sbt": defined + "val label =\n  \"x\"\n  " + line + "\n"}
	cases = append(cases,
		struct {
			name     string
			files    map[string]string
			api, web string
			sbt      string
		}{"sbt 1: an indented line after a val's value", indented, playOwner("current"), playOwner("current"), "1.11.7"},
		struct {
			name     string
			files    map[string]string
			api, web string
			sbt      string
		}{"sbt 2: an indented line in a val's body", indented, "", "", "2.1.1"})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			for _, d := range []string{"api", "web", "other"} {
				if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			raw := depsRaw(play3, "org.playframework:play-server:3.0.12")
			raw.SbtVersion = c.sbt
			raw.Modules[0].Build = fileURI(dir)
			raw.Modules[0].Base = dir
			api, web := raw.Modules[0], raw.Modules[0]
			// Both Play projects: a declaration lost for api would mark its
			// row too.
			api.Name, api.Root, api.Base, api.PlayPlugins = "api", false, filepath.Join(dir, "api"), []string{"play.sbt.PlayScala"}
			web.Name, web.Root, web.Base, web.PlayPlugins = "web", false, filepath.Join(dir, "web"), []string{"play.sbt.PlayScala"}
			// A project based in other/, whose .sbt files sbt loads.
			other := rawModule{Name: "other", Build: fileURI(dir), Base: filepath.Join(dir, "other")}
			raw.Modules = append(raw.Modules, api, web, other)
			if c.name == "root project" {
				// The root project is the Play one.
				raw.Modules[0].PlayPlugins = []string{"play.sbt.PlayScala"}
			}
			p := toModel(dir, raw)
			markPlay(p, dir, raw)
			if got := p.Modules[1].Dependencies[0].ManagedBy; got != c.api {
				t.Errorf("api: %q, want %q", got, c.api)
			}
			if got := p.Modules[2].Dependencies[0].ManagedBy; got != c.web {
				t.Errorf("web: %q, want %q", got, c.web)
			}
			if c.name == "root project" {
				if got := p.Modules[0].Dependencies[0].ManagedBy; got != "" {
					t.Errorf("root: %q", got)
				}
			}
		})
	}
}

// sbt writes a project's folder as it has it, which may not be the path
// jvmup was given (macOS's /var is /private/var; Windows expands 8.3
// names): a file is read once, and is still the project's.
func TestMarkPlayFolderPaths(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no symlink: %v", err)
	}
	writeFiles(t, real, map[string]string{
		"build.sbt":     "lazy val api = project\nlazy val web = project\n",
		"api/build.sbt": `libraryDependencies += "org.playframework" %% "play-server" % "3.0.12"` + "\n",
		"web/build.sbt": "\n",
	})
	// build.sbt and api/build.sbt, each once.
	if got := playSources(link, []string{real, filepath.Join(real, "api"), filepath.Join(link, "api")}, false); len(got) != 2 {
		t.Errorf("read %d files, want 2", len(got))
	}
	// A file linked into two project folders is each one's.
	shared := t.TempDir()
	writeFiles(t, shared, map[string]string{"a/build.sbt": "x\n"})
	if err := os.MkdirAll(filepath.Join(shared, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(shared, "a", "build.sbt"), filepath.Join(shared, "b", "build.sbt")); err != nil {
		t.Fatal(err)
	}
	if got := playSources(filepath.Join(shared, "none"), []string{filepath.Join(shared, "a"), filepath.Join(shared, "b")}, false); len(got) != 2 || got[0].folder == got[1].folder {
		t.Errorf("linked file: %+v", got)
	}
	if !sameFolder(link, real) || sameFolder(real, filepath.Join(real, "api")) || sameFolder("", real) || sameFolder(filepath.Join(real, "missing"), real) || sameFolder(real, filepath.Join(real, "missing")) {
		t.Error("sameFolder")
	}
	raw := depsRaw(play3, "org.playframework:play-server:3.0.12")
	raw.Modules[0].Build, raw.Modules[0].Base = fileURI(link), real
	api, web := raw.Modules[0], raw.Modules[0]
	api.Name, api.Root, api.Base = "api", false, filepath.Join(real, "api")
	web.Name, web.Root, web.Base, web.PlayPlugins = "web", false, filepath.Join(real, "web"), []string{"play.sbt.PlayScala"}
	raw.Modules = append(raw.Modules, api, web)
	p := toModel(link, raw)
	markPlay(p, link, raw)
	if got := p.Modules[1].Dependencies[0].ManagedBy; got != "" {
		t.Errorf("api: %q", got)
	}
	if got := p.Modules[2].Dependencies[0].ManagedBy; got != playOwner("current") {
		t.Errorf("web: %q", got)
	}
}

// A helper's constant counts for the projects whose settings it may be, as
// a declaration does: one project's helper does not mark another's module.
func TestMarkPlayHelperPerProject(t *testing.T) {
	helper := func(v string) string {
		return `libraryDependencies ++= Seq("pekko-actor", "pekko-stream").map("org.apache.pekko" %% _ % ` + v + ")\n"
	}
	cases := []struct {
		name     string
		files    map[string]string
		api, web string
	}{
		{"each project's helper", map[string]string{"api/build.sbt": "import play.core.PlayVersion\n" + helper("PlayVersion.pekkoVersion"), "web/build.sbt": helper("mine")},
			playOwner("pekkoVersion"), ""},
		{"a helper of project/", map[string]string{
			"project/Deps.scala": "object Deps { def pekko(m: String) = \"org.apache.pekko\" %% m % play.core.PlayVersion.pekkoVersion }\n",
			"web/build.sbt":      "libraryDependencies += Deps.pekko(\"pekko-stream\")\n",
		}, playOwner("pekkoVersion"), playOwner("pekkoVersion")},
		{"an import of a project's folder", map[string]string{
			"api/build.sbt": "import play.core.PlayVersion.pekkoVersion\n" + helper("pekkoVersion"),
			"web/build.sbt": helper(`"1.0.3"`),
		}, playOwner("pekkoVersion"), ""},
		{"a val of a project's folder", map[string]string{
			"api/build.sbt": "val v = play.core.PlayVersion.pekkoVersion\n" + helper("v"),
			"web/build.sbt": helper("mine"),
		}, playOwner("pekkoVersion"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.files["build.sbt"] = "lazy val api = project\nlazy val web = project\n"
			writeFiles(t, dir, c.files)
			raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
			raw.Modules[0].Build, raw.Modules[0].Base = fileURI(dir), dir
			api, web := raw.Modules[0], raw.Modules[0]
			api.Name, api.Root, api.Base = "api", false, filepath.Join(dir, "api")
			web.Name, web.Root, web.Base = "web", false, filepath.Join(dir, "web")
			raw.Modules = append(raw.Modules, api, web)
			p := toModel(dir, raw)
			markPlay(p, dir, raw)
			if got := p.Modules[1].Dependencies[0].ManagedBy; got != c.api {
				t.Errorf("api: %q, want %q", got, c.api)
			}
			if got := p.Modules[2].Dependencies[0].ManagedBy; got != c.web {
				t.Errorf("web: %q, want %q", got, c.web)
			}
		})
	}
}

// sbt 1 reads the build definition as Scala 2, which has no indented
// bodies: a deeper-indented val after a def's value is the object's (as
// sbt 1.11.7 compiles it; sbt 2.1.1 finds no such member).
func TestMarkPlayDialect(t *testing.T) {
	sources := []string{
		"object Versions {\n  def label =\n    \"x\"\n    val pekko = play.core.PlayVersion.pekkoVersion\n}\n",
		`"org.apache.pekko" %% "pekko-stream" % Versions.pekko`,
	}
	cases := []struct {
		sbt, scala, want string
	}{
		{"1.11.7", "", playOwner("pekkoVersion")},
		{"", "2.12.20", playOwner("pekkoVersion")},
		{"2.1.1", "", ""},
		{"1.11.7", "3.7.4", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
		raw.SbtVersion, raw.Meta.ScalaVersion = c.sbt, c.scala
		p := toModel("/b", raw)
		markRoot(p, raw, sources)
		if got := p.Modules[0].Dependencies[0].ManagedBy; got != c.want {
			t.Errorf("sbt %q, Scala %q: got %q, want %q", c.sbt, c.scala, got, c.want)
		}
	}
	// Each build by its own meta-build's Scala version.
	raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
	raw.Meta.ScalaVersion = "3.7.4"
	meta := raw.Meta
	meta.ScalaVersion = "2.12.20"
	p := toModel("/b", raw)
	var files []playSource
	for _, s := range sources {
		files = append(files, playSource{text: s, scala: strings.HasPrefix(s, "object ")})
	}
	markPlayManaged(p, raw, playBuild{"file:/b/", "/b", &meta}, []int{0}, files)
	if got := p.Modules[0].Dependencies[0].ManagedBy; got != playOwner("pekkoVersion") {
		t.Errorf("a build of Scala 2: got %q", got)
	}
}

// Interpolations inside interpolations are read once each.
func TestScalaSourceNested(t *testing.T) {
	code := "PlayVersion.current"
	for range 40 {
		code = `s"${` + code + `} x"`
	}
	src := "val v = " + code
	got := scalaSource(src, blankPlain)
	if len(got) != len(src) || strings.Count(got, "PlayVersion.current") != 1 || strings.Contains(got, " x") {
		t.Errorf("got %q", got)
	}
}

func TestSbtStatements(t *testing.T) {
	src := "val label =\n  \"x\"\n  name := \"a\"\ndef deps =\n  Seq(\n    1)\nversion := \"1\"\n"
	for _, c := range []struct {
		scala3 bool
		want   []string
	}{
		{false, []string{"val label =\n  \"x\"", "name := \"a\"", "def deps =\n  Seq(\n    1)", "version := \"1\""}},
	} {
		var got []string
		for _, se := range sbtStatements(src, c.scala3) {
			got = append(got, strings.TrimSpace(src[se[0]:se[1]]))
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("scala3 %v: got %q, want %q", c.scala3, got, c.want)
		}
	}
	// Conditions, loops and try go on over lines, in both.
	control := "val a =\n  if (x)\n    1\n  else\n    2\nval b = if (x) f(1)\ng(2)\nval c =\n  try\n    1\n  catch { case _: Throwable => 2 }\n  finally ()\nval d = for (i <- xs)\n  yield i\nval e =\n  if (x) 1 else 2\nh(3)\n"
	for _, scala3 := range []bool{false, true} {
		var got []string
		for _, se := range sbtStatements(control, scala3) {
			got = append(got, strings.TrimSpace(control[se[0]:se[1]]))
		}
		want := []string{"val a =\n  if (x)\n    1\n  else\n    2", "val b = if (x) f(1)", "g(2)", "val c =\n  try\n    1\n  catch { case _: Throwable => 2 }\n  finally ()", "val d = for (i <- xs)\n  yield i", "val e =\n  if (x) 1 else 2", "h(3)"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("control, scala3 %v: got %q, want %q", scala3, got, want)
		}
	}
	for _, c := range []struct {
		scala3 bool
		want   []string
	}{
		{true, []string{"val label =\n  \"x\"\n  name := \"a\"", "def deps =\n  Seq(\n    1)", "version := \"1\""}},
	} {
		var got []string
		for _, se := range sbtStatements(src, c.scala3) {
			got = append(got, strings.TrimSpace(src[se[0]:se[1]]))
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("scala3 %v: got %q, want %q", c.scala3, got, c.want)
		}
	}
}

// A wildcard import of a library may bring a name of the sources too, and
// Scala binds it to the library's where that one has precedence (observed
// with scala.util._'s Properties against an object of project/, sbt 1.11.7
// and 2.1.1): such a name is followed to no version. Where both would have
// the same precedence the build does not compile unless only the sources
// have the name.
func TestMarkPlayLibraryWildcard(t *testing.T) {
	decl := func(v string) string { return `"org.apache.pekko" %% "pekko-stream" % ` + v }
	versions := "object Versions { val pekko = play.core.PlayVersion.pekkoVersion }"
	deps := "object Deps { object Versions { val pekko = play.core.PlayVersion.pekkoVersion } }"
	plugin := "object JvmupTestPlugin extends AutoPlugin {\n  object autoImport { val pekko = play.core.PlayVersion.pekkoVersion }\n}"
	owner := playOwner("pekkoVersion")
	cases := []bindingCase{
		// Scala 3 binds a member of a package that another file defines
		// after a wildcard import; Scala 2.12 as this file's.
		{"top-level object of project/", []string{versions, "import com.example.lib._\nx += " + decl("Versions.pekko")}, owner, ""},
		{"object of the package, another file", []string{
			"package build\n" + versions,
			"package build\nimport com.example.lib._\nobject Deps { val all = Seq(" + decl("Versions.pekko") + ") }",
		}, owner, ""},
		{"Scala 3 top-level val of the package, another file", []string{
			"package build\n\nval pekko = play.core.PlayVersion.pekkoVersion\n",
			"package build\nimport com.example.lib._\nobject Deps { val all = Seq(" + decl("pekko") + ") }",
		}, "-", ""},
		{"object of the package, this file", []string{
			"package build\nimport com.example.lib._\n" + versions + "\nobject Deps { val all = Seq(" + decl("Versions.pekko") + ") }",
		}, owner, owner},
		{"the name hidden from the wildcard", []string{versions, "import com.example.lib.{Versions => _, _}\nx += " + decl("Versions.pekko")}, owner, owner},
		{"sbt's own imports", []string{versions, "import sbt._\nimport Keys._\nimport _root_.sbt.nio.Keys._\nx += " + decl("Versions.pekko")}, owner, owner},
		// Wildcards of one scope: only one may have the name.
		{"a wildcard of the sources beside", []string{deps, "import Deps._\nimport com.example.lib._\nx += " + decl("Versions.pekko")}, owner, owner},
		{"Play's wildcard beside", []string{"import play.core.PlayVersion._\nimport com.example.lib._\nx += " + decl("pekkoVersion")}, owner, owner},
		{"autoImport beside", []string{plugin, "import com.example.lib._\nx += " + decl("pekko")}, owner, owner},
		{"AutoPlugin imported by name", []string{
			"package build\nobject JvmupTestPlugin extends AutoPlugin { val pekko = play.core.PlayVersion.pekkoVersion }",
			"import com.example.lib._\nx += " + decl("JvmupTestPlugin.pekko"),
		}, owner, owner},
		// A wildcard of an inner scope binds first.
		{"library wildcard inside", []string{deps, "import Deps._\nlazy val a = project.settings({ import com.example.lib._; libraryDependencies += " + decl("Versions.pekko") + " })"}, "", ""},
		{"library wildcard inside, Play's around", []string{"import play.core.PlayVersion._\nlazy val a = project.settings({ import com.example.lib._; libraryDependencies += " + decl("pekkoVersion") + " })"}, "", ""},
		{"library wildcard inside, autoImport", []string{plugin, "lazy val a = project.settings({ import com.example.lib._; libraryDependencies += " + decl("pekko") + " })"}, "", ""},
		{"PlayVersion of play.core._, a library wildcard inside", []string{"import play.core._\nlazy val a = project.settings({ import com.example.lib._; libraryDependencies += " + decl("PlayVersion.pekkoVersion") + " })"}, "", ""},
		{"PlayVersion of play.core._, a library wildcard beside", []string{"import play.core._\nimport com.example.lib._\nx += " + decl("PlayVersion.pekkoVersion")}, owner, owner},
		{"wildcard of the sources inside", []string{deps, "import com.example.lib._\nlazy val a = project.settings({ import Deps._; libraryDependencies += " + decl("Versions.pekko") + " })"}, owner, ""},
		{"wildcard of the sources inside, by its package", []string{
			"package build\n" + deps,
			"import com.example.lib._\nlazy val a = project.settings({ import _root_.build.Deps._; libraryDependencies += " + decl("Versions.pekko") + " })",
		}, owner, owner},
	}
	checkBinding(t, cases)
}

// bindingCase is a build whose pekko-stream 1.0.3 is declared in sources
// (markRoot) and its owner with sbt 1.11.7 and 2.1.1; "-" skips one.
type bindingCase struct {
	name       string
	sources    []string
	sbt1, sbt2 string
}

func checkBinding(t *testing.T, cases []bindingCase) {
	t.Helper()
	for _, c := range cases {
		for _, v := range []struct{ sbt, want string }{{"1.11.7", c.sbt1}, {"2.1.1", c.sbt2}} {
			if v.want == "-" {
				continue
			}
			t.Run(c.name+"/sbt "+v.sbt, func(t *testing.T) {
				raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
				raw.SbtVersion = v.sbt
				p := toModel("/b", raw)
				markRoot(p, raw, c.sources)
				if got := p.Modules[0].Dependencies[0].ManagedBy; got != v.want {
					t.Errorf("got %q, want %q", got, v.want)
				}
			})
		}
	}
}

// A name stands for what the first scope around it that binds it gives,
// the innermost first (observed with sbt 1.11.7 and 2.1.1): a member of
// an enclosing object before an import of a scope around and a package
// member of another file; a wildcard import of an inner scope before one
// of an outer. A package member of another file binds after the imports
// (Scala 2.12: of a block's, but before the file's own); an object of the
// empty package is not seen from another package.
func TestMarkPlayFirstBinding(t *testing.T) {
	decl := func(v string) string { return `"org.apache.pekko" %% "pekko-stream" % ` + v }
	play := "play.core.PlayVersion.pekkoVersion"
	owner := playOwner("pekkoVersion")
	checkBinding(t, []bindingCase{
		{"member of the enclosing object, a library wildcard around, an object of the package in another file", []string{
			"package build\nobject Versions { val pekko = \"1.0.2\" }",
			"package build\nimport com.example.lib._\nobject Deps {\n  object Versions { val pekko = " + play + " }\n  val all = Seq(" + decl("Versions.pekko") + ")\n}",
		}, owner, owner},
		{"member of the enclosing object, an import by name around", []string{
			"package build\nobject Other { object Versions { val pekko = \"1.0.2\" } }",
			"package build\nimport Other.Versions\nobject Deps {\n  object Versions { val pekko = " + play + " }\n  val all = Seq(" + decl("Versions.pekko") + ")\n}",
		}, owner, owner},
		{"a val, wildcards of the sources in two scopes", []string{
			"package build\nobject A { val pekko = \"1.0.2\" }\nobject B { val pekko = " + play + " }\nimport A._\nobject Deps { import B._; val all = Seq(" + decl("pekko") + ") }",
		}, owner, owner},
		// Play's scalaVersion, which is no version jvmup follows.
		{"a member of PlayVersion that is no constant", []string{
			"object A { val scalaVersion = " + play + " }",
			"import A._\nobject Deps { import play.core.PlayVersion._; val all = Seq(" + decl("scalaVersion") + ") }",
		}, "", ""},
		{"an object of the package before one of the empty package", []string{
			"object Versions { val pekko = \"1.0.2\" }",
			"package build\nobject Versions { val pekko = " + play + " }",
			"package build\nobject Deps { val all = Seq(" + decl("Versions.pekko") + ") }",
		}, owner, owner},
		{"a library wildcard of a block before an object of another file", []string{
			"object Versions { val pekko = " + play + " }",
			"object Deps { import com.example.lib._; val all = Seq(" + decl("Versions.pekko") + ") }",
		}, "", ""},
		{"a wildcard of the .sbt file after an object of the empty package (Scala 2.12)", []string{
			"object Versions { val pekko = " + play + " }\nobject W { object Versions { val pekko = \"1.0.2\" } }",
			"import W._\nx += " + decl("Versions.pekko"),
		}, owner, ""},
		// The first name of a path is bound too: play is the sources' here.
		{"play renamed from an object of the sources", []string{
			"package pins\nobject Versions { object core { object PlayVersion { val pekkoVersion = \"1.0.3\" } } }",
			"import pins.{Versions => play}\nx += " + decl("play.core.PlayVersion.pekkoVersion"),
		}, "", ""},
		{"an import repeated", []string{"import play.core.PlayVersion\nimport play.core.PlayVersion\nimport PlayVersion._\nx += " + decl("pekkoVersion")}, owner, owner},
		// Play's sbt plugin does not import PlayVersion: without an import
		// a library or another plugin brings the name.
		{"PlayVersion without an import", []string{"x += " + decl("PlayVersion.pekkoVersion")}, "", ""},
		{"PlayVersion without an import, a library wildcard", []string{"import com.example.lib._\nx += " + decl("PlayVersion.pekkoVersion")}, "", ""},
		{"PlayVersion of play.core._", []string{"import play.core._\nx += " + decl("PlayVersion.pekkoVersion")}, owner, owner},
		{"PlayVersion of the package play.core", []string{"package play.core\nobject Deps { val all = Seq(" + decl("PlayVersion.pekkoVersion") + ") }"}, owner, owner},
		// A library may add members to a package of the sources.
		{"wildcard of a package of the sources inside", []string{
			"object Outer { object Versions { val pekko = " + play + " } }",
			"package com.example\nobject Probe",
			"import Outer._\nlazy val a = project.settings({ import com.example._; libraryDependencies += " + decl("Versions.pekko") + " })",
		}, "", ""},
		{"wildcard of a package of the sources, its member", []string{
			"package com.example\nobject Versions { val pekko = " + play + " }",
			"import com.example._\nx += " + decl("Versions.pekko"),
		}, owner, owner},
		// sbt imports an AutoPlugin of the empty package not by name
		// (sbt.internal.DetectedPlugins): a member of the empty package,
		// which a library's wildcard hides in Scala 3.
		{"AutoPlugin of the empty package, a library wildcard beside", []string{
			"object JvmupTestPlugin extends AutoPlugin { val pekko = " + play + " }",
			"import com.example.lib._\nx += " + decl("JvmupTestPlugin.pekko"),
		}, owner, ""},
	})
}

// A class or trait binds the members it inherits as its own definitions
// (observed with sbt 1.11.7 and 2.1.1): before an import of its body or
// around it, and a member of the package in another file. A parent jvmup
// cannot read (a library's) may bring the name; sbt's AutoPlugin brings
// only its own members.
func TestMarkPlayInherited(t *testing.T) {
	decl := func(v string) string { return `"org.apache.pekko" %% "pekko-stream" % ` + v }
	play := "play.core.PlayVersion.pekkoVersion"
	owner := playOwner("pekkoVersion")
	base := func(v string) string { return "trait Base { val pekko = " + v + " }" }
	other := "object Other { val pekko = " + play + " }"
	checkBinding(t, []bindingCase{
		{"a path to an inherited val", []string{"object Deps extends Base\n" + base(play), "x += " + decl("Deps.pekko")}, owner, owner},
		{"a wildcard import brings inherited vals", []string{"object Deps extends Base\n" + base(play), "import Deps._\nx += " + decl("pekko")}, owner, owner},
		{"an import by name of an inherited val", []string{"object Deps extends Base\n" + base(play), "import Deps.pekko\nx += " + decl("pekko")}, owner, owner},
		{"through a trait, a class with arguments and type arguments", []string{
			"object Deps extends K[Int](1) with C\ntrait A { val pekko = " + play + " }\ntrait B extends A\nabstract class K[T](x: Int) extends B\ntrait C",
			"x += " + decl("Deps.pekko"),
		}, owner, owner},
		{"a parent named on the next line", []string{"object Deps\n  extends Base {\n}\n" + base(play), "x += " + decl("Deps.pekko")}, owner, owner},
		{"a parent of another package", []string{
			"package pins\ntrait Base { val pekko = " + play + " }",
			"package build\nimport pins.Base\nobject Deps extends Base",
			"x += " + decl("build.Deps.pekko"),
		}, owner, owner},
		{"a parent of the package in another file", []string{
			"package build\ntrait Base { val pekko = " + play + " }",
			"package build\nobject Deps extends Base",
			"x += " + decl("build.Deps.pekko"),
		}, owner, owner},
		{"a parent a wildcard import brings", []string{
			"package pins\ntrait Base { val pekko = " + play + " }",
			"object Deps {}\nimport pins._\nobject Holder extends Base",
			"x += " + decl("Holder.pekko"),
		}, owner, owner},
		// A parent is bound as a name: Scala 3 binds a library's wildcard
		// before a member of the package in another file.
		{"a parent of the package, a library wildcard beside", []string{
			"package build\ntrait Base { val pekko = " + play + " }",
			"package build\nimport com.example.lib._\nobject Deps extends Base { val other = 1 }",
			"x += " + decl("build.Deps.pekko"),
		}, owner, ""},
		{"a parent named in full", []string{
			"package pins\ntrait Base { val pekko = " + play + " }",
			"object Deps extends _root_.pins.Base",
			"x += " + decl("Deps.pekko"),
		}, owner, owner},
		{"its own member before the inherited one", []string{"object Deps extends Base { override val pekko = " + play + " }\n" + base(`"1.0.2"`), "x += " + decl("Deps.pekko")}, owner, owner},
		{"two parents that agree", []string{"object Deps extends Base with Base2\n" + base(play) + "\ntrait Base2 { val pekko: String = " + play + " }", "x += " + decl("Deps.pekko")}, owner, owner},
		// The inherited member binds first.
		{"before an import by name around", []string{"object Other { val pekko = " + play + " }\n" + base(`"1.0.2"`),
			"object Deps2 {}\nimport Other.pekko\nobject Deps extends Base { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		{"before a wildcard import of its body", []string{other + "\n" + base(`"1.0.2"`),
			"object Deps extends Base { import Other._; val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		{"an inherited object before an object of the package in another file", []string{
			"package build\nobject Versions { val pekko = " + play + " }",
			"package build\ntrait Base { object Versions { val pekko = \"1.0.2\" } }\nobject Deps extends Base { val all = Seq(" + decl("Versions.pekko") + ") }",
		}, "", ""},
		{"an abstract member binds", []string{"object Outer {\n  val v = " + play + "\n  trait Base { def v: String; val pekko = v }\n  object Deps extends Base { def v = \"1.0.2\" }\n}", "x += " + decl("Outer.Deps.pekko")}, "", ""},
		{"an inherited def that reads a member the object overrides", []string{
			"object Deps extends Base { override def v = \"1.0.2\" }\ntrait Base { def v = " + play + "; def pekko = v }",
			"x += " + decl("Deps.pekko"),
		}, "", ""},
		{"an inherited def that reads a member nothing overrides", []string{
			"object Deps extends Base { def other = \"1.0.2\" }\ntrait Base { def v = " + play + "; def pekko = v }",
			"x += " + decl("Deps.pekko"),
		}, owner, owner},
		{"an anonymous class", []string{other + "\n" + base(`"1.0.2"`), "import Other._\nval x = new Base { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		// sbt finds an AutoPlugin through the classes it extends.
		{"autoImport of a plugin that extends AutoPlugin through a class", []string{
			"object JvmupTestPlugin extends Base { object autoImport { val pekko = " + play + " } }\nimport sbt._\nabstract class Base extends AutoPlugin",
			"x += " + decl("pekko"),
		}, owner, owner},
		{"a plugin that extends AutoPlugin through a class, imported by name", []string{
			"package build\nobject JvmupTestPlugin extends Base { val pekko = " + play + " }\nabstract class Base extends sbt.AutoPlugin",
			"import com.example.lib._\nx += " + decl("JvmupTestPlugin.pekko"),
		}, owner, owner},
		{"autoImport extends a trait", []string{"object JvmupTestPlugin extends sbt.AutoPlugin { object autoImport extends Versions }\ntrait Versions { val pekko = " + play + " }", "x += " + decl("pekko")}, owner, owner},
		// A parent jvmup cannot read may have the name.
		{"a library parent before a wildcard import around", []string{other, "import Other._\nobject Deps extends com.example.lib.Base { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		{"a library parent before an import by name around", []string{other, "import Other.pekko\nobject Deps extends com.example.lib.Base { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		// Scala 3 refuses an inherited member and a definition around it in
		// the file as ambiguous, but takes the inherited one before a
		// top-level object of the file. Scala 2 takes the inherited member
		// (2.12.20 refuses both).
		{"a library parent, a definition around", []string{"object Outer {\n  val pekko = " + play + "\n  object Deps extends com.example.lib.Base { val all = Seq(" + decl("pekko") + ") }\n}"}, "", owner},
		{"a library parent, a top-level object of the file", []string{"object Versions { val pekko = " + play + " }\nobject Deps extends com.example.lib.Base { val all = Seq(" + decl("Versions.pekko") + ") }"}, "", ""},
		// A head with '=' (named arguments) is read too.
		{"a library parent with named arguments", []string{other, "import Other._\nobject Deps extends com.example.lib.Base(flag = true) { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		{"a parent with named arguments", []string{"object Deps extends K(x = 1)\n" + "abstract class K(x: Int = 0) { val pekko = " + play + " }", "x += " + decl("Deps.pekko")}, owner, owner},
		{"sbt's AutoPlugin", []string{other, "import Other._\nobject JvmupTestPlugin extends AutoPlugin { val all = Seq(" + decl("pekko") + ") }"}, owner, owner},
		{"sbt.AutoPlugin, in full", []string{other, "import Other._\nobject JvmupTestPlugin extends sbt.AutoPlugin { val all = Seq(" + decl("pekko") + ") }"}, owner, owner},
		{"a wildcard of an object with a library parent inside", []string{
			other + "\nobject Deps extends com.example.lib.Base { val other = 1 }",
			"import Other._\nlazy val a = project.settings({ import Deps._; libraryDependencies += " + decl("pekko") + " })",
		}, "", ""},
		// sbt's autoImport binds before an object of the package in Scala 3.
		{"autoImport with a library parent before an object of the package", []string{
			"object JvmupTestPlugin extends AutoPlugin { object autoImport extends com.example.lib.Keys }",
			"object Versions { val pekko = " + play + " }",
			"x += " + decl("Versions.pekko"),
		}, owner, ""},
		// A head that goes on with the rest of a path (sbt 1.11.7 and 2.1.1
		// compile it); a bare _root_ names no class.
		{"_root_ and the path on the next line", []string{"object Deps extends _root_\n  .pins.Base", "package pins\ntrait Base { val pekko = " + play + " }", "x += " + decl("Deps.pekko")}, owner, owner},
		{"a package and its class on the next line", []string{"object Deps extends pins\n  .Base", "package pins\ntrait Base { val pekko = " + play + " }", "x += " + decl("Deps.pekko")}, owner, owner},
		{"a bare _root_", []string{other, "object Deps extends _root_ { val x = 1 }\nobject Deps2 extends _root_\nimport Other._\nobject Deps3 extends _root_ { val all = Seq(" + decl("pekko") + ") }", "x += " + decl("Deps.pekko")}, "", ""},
		// A val or var parameter is a member of its class; another binds in
		// its body only (sbt 1.11.7 and 2.1.1).
		{"a val parameter overrides an inherited val", []string{
			"object Deps extends Pinned(\"1.0.3\")\n" + base(play) + "\nclass Pinned(override val pekko: String) extends Base",
			"x += " + decl("Deps.pekko"),
		}, "", ""},
		{"a val that implements an abstract member", []string{"object Deps extends B\ntrait A { def pekko: String }\ntrait B extends A { val pekko = " + play + " }", "x += " + decl("Deps.pekko")}, owner, owner},
		{"an inherited val parameter before a wildcard import around", []string{other + "\nclass K(val pekko: String)", "import Other._\nobject Deps extends K(\"1.0.3\") { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		{"a private val parameter is not the enclosing object's", []string{"object Outer {\n  class K(private val pekko: String)\n  import Other._\n  val all = Seq(" + decl("pekko") + ")\n}\n" + other}, owner, owner},
		{"a parameter binds in the class's body", []string{"object Outer {\n  val v = " + play + "\n  class K(v: String) { val pekko = v }\n  object Deps extends K(\"1.0.2\")\n}", "x += " + decl("Outer.Deps.pekko")}, "", ""},
		// The import of an object binds the name of its parent first.
		{"a wildcard of the object before its own head", []string{
			"package build\ntrait BaseVersions { val pekko = " + play + " }",
			"package build\nimport Versions._\nobject Versions extends BaseVersions\nobject Deps { val all = Seq(" + decl("pekko") + ") }",
		}, owner, owner},
		{"an anonymous class with named arguments", []string{other, "import Other._\nval x = new com.example.lib.Base(flag = true) { val all = Seq(" + decl("pekko") + ") }"}, "", ""},
		{"the last new before the body", []string{other + "\n" + base(`"1.0.2"`), "import Other._\nval x = Seq(new Object, new Base { val all = Seq(" + decl("pekko") + ") })"}, "", ""},
		// Scala 3 syntax.
		{"Scala 3 head on two lines", []string{other + "\n" + base(`"1.0.2"`), "import Other._\nobject Deps\n  extends Base:\n  val all = Seq(" + decl("pekko") + ")\n"}, "-", ""},
		{"Scala 3 indented body, named arguments", []string{other, "import Other._\nobject Deps extends com.example.lib.Base(flag = true):\n  val all = Seq(" + decl("pekko") + ")\n"}, "-", ""},
		{"Scala 3 anonymous class with an indented body", []string{other + "\n" + base(`"1.0.2"`), "import Other._\nval x = new Base:\n  val all = Seq(" + decl("pekko") + ")\n"}, "-", ""},
		{"Scala 3 parents with commas", []string{"object Deps extends A, Base\ntrait A\n" + base(play), "x += " + decl("Deps.pekko")}, "-", owner},
		{"Scala 3 indented body", []string{other + "\n" + base(`"1.0.2"`), "import Other._\nobject Deps extends Base:\n  val all = Seq(" + decl("pekko") + ")\n"}, "-", ""},
	})
}

// An object nested in a class or trait is followed through the objects
// that extend it, a private member is not inherited, a parent's name binds
// a class or trait that a template around inherits first, and _root_ has
// no member of the empty package (scalac 2.12.20 and 3.9.0). A def nested
// in a trait reads its members as the object that extends it has them.
func TestMarkPlayInheritedNested(t *testing.T) {
	decl := func(v string) string { return `"org.apache.pekko" %% "pekko-stream" % ` + v }
	play := "play.core.PlayVersion.pekkoVersion"
	owner := playOwner("pekkoVersion")
	nested := func(v string) string { return "trait Base { object Versions { val pekko = " + v + " } }" }
	checkBinding(t, []bindingCase{
		// Inherited objects.
		{"a path to an inherited object", []string{"object Deps extends Base\n" + nested(play), "x += " + decl("Deps.Versions.pekko")}, owner, owner},
		{"a wildcard import of an inherited object", []string{"object Deps extends Base\n" + nested(play), "import Deps.Versions._\nx += " + decl("pekko")}, owner, owner},
		{"an import by name of an inherited object", []string{"object Deps extends Base\n" + nested(play), "import Deps.Versions\nx += " + decl("Versions.pekko")}, owner, owner},
		{"an inherited object in the object's body", []string{"object Deps extends Base { val all = Seq(" + decl("Versions.pekko") + ") }\n" + nested(play)}, owner, owner},
		{"an import of an inherited object in the object's body", []string{"object Deps extends Base { import Versions._; val all = Seq(" + decl("pekko") + ") }\n" + nested(play)}, owner, owner},
		{"an inherited object's own value", []string{"object Deps extends Base\n" + nested(`"1.0.2"`), "x += " + decl("Deps.Versions.pekko")}, "", ""},
		{"an object nested in an inherited object", []string{
			"object Deps extends Base\ntrait Base { object Versions { object Pins { val pekko = " + play + " } } }",
			"x += " + decl("Deps.Versions.Pins.pekko"),
		}, owner, owner},
		{"an inherited object that extends a trait", []string{
			"object Deps extends Base\ntrait Base { object Versions extends Pins }\ntrait Pins { val pekko = " + play + " }",
			"x += " + decl("Deps.Versions.pekko"),
		}, owner, owner},
		{"through a trait that extends the trait", []string{"object Deps extends Mid\ntrait Mid extends Base\n" + nested(play), "x += " + decl("Deps.Versions.pekko")}, owner, owner},
		// The nested object reads the trait's members as the object has them.
		{"an inherited object reads a member the object overrides", []string{
			"object Deps extends Base { override def v = \"1.0.2\" }\ntrait Base { def v = " + play + "; object Versions { val pekko = v } }",
			"x += " + decl("Deps.Versions.pekko"),
		}, "", ""},
		{"in the object's body, a member it overrides", []string{
			"object Deps extends Base { override def v = \"1.0.2\"; val all = Seq(" + decl("Versions.pekko") + ") }\ntrait Base { def v = " + play + "; object Versions { val pekko = v } }",
		}, "", ""},
		{"an inherited object reads a member nothing overrides", []string{
			"object Deps extends Base { def other = \"1.0.2\" }\ntrait Base { def v = " + play + "; object Versions { val pekko = v } }",
			"x += " + decl("Deps.Versions.pekko"),
		}, owner, owner},
		{"a nested object reads a member another parent overrides", []string{
			"object Deps extends Base with Pinned\ntrait Pinned extends Base { override def v = \"1.0.2\" }\ntrait Base { def v = " + play + "; object Versions { object Pins { val pekko = v } } }",
			"x += " + decl("Deps.Versions.Pins.pekko"),
		}, "", ""},
		{"an inherited object's own val before the trait's", []string{
			"object Deps extends Base { override def v = \"1.0.2\" }\ntrait Base { def v = \"1.0.3\"; object Versions { val v = " + play + "; val pekko = v } }",
			"x += " + decl("Deps.Versions.pekko"),
		}, owner, owner},
		{"an inherited object's parent binds the name before the trait", []string{
			"package build\ntrait BaseV { def v = \"1.0.2\" }",
			"package build\nobject Deps extends Base { override def v = \"1.0.3\" }\ntrait Base extends BaseV { object Versions extends Pins { val pekko = v } }\ntrait Pins { def v = " + play + " }",
			"x += " + decl("build.Deps.Versions.pekko"),
		}, owner, owner},
		// Private members are not inherited: the name binds around.
		{"a private object", []string{
			"object Deps extends Base { val all = Seq(" + decl("Versions.pekko") + ") }\ntrait Base { private object Versions { val pekko = \"1.0.2\" } }",
			"object Versions { val pekko = " + play + " }",
		}, owner, owner},
		{"a private val", []string{"object Outer {\n  val pekko = " + play + "\n  trait Base { private val pekko = \"1.0.2\" }\n  object Deps extends Base { val all = Seq(" + decl("pekko") + ") }\n}"}, owner, owner},
		{"a private[this] lazy val", []string{"object Outer {\n  val pekko = " + play + "\n  trait Base { private[this] lazy val pekko = \"1.0.2\" }\n  object Deps extends Base { val all = Seq(" + decl("pekko") + ") }\n}"}, owner, owner},
		{"a private val parameter", []string{"object Outer {\n  val pekko = " + play + "\n  class K(private val pekko: String)\n  object Deps extends K(\"1.0.2\") { val all = Seq(" + decl("pekko") + ") }\n}"}, owner, owner},
		{"a private case class parameter", []string{"object Outer {\n  val pekko = " + play + "\n  case class K(private val pekko: String)\n  object Deps extends K(\"1.0.2\") { val all = Seq(" + decl("pekko") + ") }\n}"}, owner, owner},
		{"a qualified private val is inherited", []string{
			"object Other { val pekko = " + play + " }",
			"object Outer {\n  import Other._\n  trait Base { private[Outer] val pekko = \"1.0.2\" }\n  object Deps extends Base { val all = Seq(" + decl("pekko") + ") }\n}",
		}, "", ""},
		{"a protected val is inherited", []string{
			"object Other { val pekko = " + play + " }",
			"object Outer {\n  import Other._\n  trait Base { protected val pekko = \"1.0.2\" }\n  object Deps extends Base { val all = Seq(" + decl("pekko") + ") }\n}",
		}, "", ""},
		{"a private def an inherited def reads is not overridden", []string{
			"object Deps extends Base { def v = \"1.0.2\" }\ntrait Base { private def v = " + play + "; def pekko = v }",
			"x += " + decl("Deps.pekko"),
		}, owner, owner},
		// Parents bind as terms do.
		{"a class an object around inherits before one of the package in another file", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\ntrait Base { trait Inner { val pekko = \"1.0.2\" } }\nobject O extends Base { object D extends Inner }",
			"x += " + decl("build.O.D.pekko"),
		}, "", ""},
		{"a class an object around inherits", []string{
			"package build\ntrait Inner { val pekko = \"1.0.2\" }",
			"package build\ntrait Base { trait Inner { val pekko = " + play + " } }\nobject O extends Base { object D extends Inner }",
			"x += " + decl("build.O.D.pekko"),
		}, owner, owner},
		{"a class an object around inherits before a top-level one of the file", []string{
			"package build\ntrait Inner { val pekko = \"1.0.2\" }\ntrait Base { trait Inner { val pekko = " + play + " } }\nobject O extends Base { object D extends Inner }",
			"x += " + decl("build.O.D.pekko"),
		}, owner, owner},
		{"a library parent of an object around", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\nobject O extends com.example.lib.HasInner { object D extends Inner }",
			"x += " + decl("build.O.D.pekko"),
		}, "", ""},
		{"a private class is not inherited", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\ntrait Base { private trait Inner { val pekko = \"1.0.2\" } }\nobject O extends Base { object D extends Inner }",
			"x += " + decl("build.O.D.pekko"),
		}, owner, owner},
		{"an inherited type member", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\ntrait Base { type Inner = Other }\ntrait Other { val pekko = \"1.0.2\" }\nobject O extends Base { object D extends Inner }",
			"x += " + decl("build.O.D.pekko"),
		}, "", ""},
		{"a type member around", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\nobject O { type Inner = Other; object D extends Inner }\ntrait Other { val pekko = \"1.0.2\" }",
			"x += " + decl("build.O.D.pekko"),
		}, "", ""},
		{"an inherited class reads a member the object around overrides", []string{
			"object O extends Base { override def v = \"1.0.2\"; object D extends Inner }\ntrait Base { def v = " + play + "; trait Inner { val pekko = v } }",
			"x += " + decl("O.D.pekko"),
		}, "", ""},
		{"a class of an object's path that it inherits", []string{
			"object Deps extends Base\ntrait Base { trait Inner { val pekko = " + play + " } }\nobject D extends Deps.Inner",
			"x += " + decl("D.pekko"),
		}, owner, owner},
		{"a class of an object's path that reads a member it overrides", []string{
			"object Deps extends Base { override def v = \"1.0.2\" }\ntrait Base { def v = " + play + "; trait Inner { val pekko = v } }\nobject D extends Deps.Inner",
			"x += " + decl("D.pekko"),
		}, "", ""},
		// A holder further out reads its members as the object around has
		// them, two levels up too.
		{"an object two levels up overrides", []string{
			"object O extends Outer { override def v = \"1.0.3\"; object Deps extends Base }\ntrait Outer { def v = " + play + "; trait Base { object Versions { val pekko = v } } }",
			"x += " + decl("O.Deps.Versions.pekko"),
		}, "", ""},
		{"an object two levels up overrides, in the body", []string{
			"object O extends Outer { override def v = \"1.0.3\"; object Deps extends Base { val all = Seq(" + decl("Versions.pekko") + ") } }\ntrait Outer { def v = " + play + "; trait Base { object Versions { val pekko = v } } }",
		}, "", ""},
		{"a top-level object extends a class of an object that overrides", []string{
			"object O extends Outer { override def v = \"1.0.3\" }\nobject Deps extends O.Base\ntrait Outer { def v = " + play + "; trait Base { object Versions { val pekko = v } } }",
			"x += " + decl("Deps.Versions.pekko"),
		}, "", ""},
		{"a class nested two levels down", []string{
			"object O extends Outer { override def v = \"1.0.3\"; object Deps extends Base { object D extends Inner } }\ntrait Outer { def v = " + play + "; trait Base { trait Inner { val pekko = v } } }",
			"x += " + decl("O.Deps.D.pekko"),
		}, "", ""},
		{"a class of a nested object's path", []string{
			"object O extends Outer { override def v = \"1.0.3\"; object Deps extends Base }\nobject D extends O.Deps.Inner\ntrait Outer { def v = " + play + "; trait Base { trait Inner { val pekko = v } } }",
			"x += " + decl("D.pekko"),
		}, "", ""},
		{"two levels up, nothing overrides", []string{
			"object O extends Outer { object Deps extends Base }\ntrait Outer { def v = " + play + "; trait Base { object Versions { val pekko = v } } }",
			"x += " + decl("O.Deps.Versions.pekko"),
		}, owner, owner},
		// An overload is a member of its own: one private does not hide a
		// public one.
		{"a private overload", []string{
			"object Other { val pekko = " + play + " }",
			"object Outer {\n  import Other._\n  trait Base { def pekko = \"1.0.3\"; private def pekko(s: String) = s }\n  object Deps extends Base { val all = Seq(" + decl("pekko") + ") }\n}",
		}, "", ""},
		{"a private overload of a member the object overrides", []string{
			"object Deps extends Base { override def v = \"1.0.3\" }\ntrait Base { private def v(x: Int) = \"1.0.2\"; def v = " + play + "; def pekko = v }",
			"x += " + decl("Deps.pekko"),
		}, "", ""},
		{"a private overload, through a nested object", []string{
			"object Deps extends Base { override def v = \"1.0.3\" }\ntrait Base { private def v(x: Int) = \"1.0.2\"; def v = " + play + "; object Versions { val pekko = v } }",
			"x += " + decl("Deps.Versions.pekko"),
		}, "", ""},
		// A wildcard that brings a type member binds the name.
		{"a type member a wildcard brings", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\nobject Types { type Inner = Other }\ntrait Other { val pekko = \"1.0.3\" }\nobject Wrap { import Types._; object D extends Inner }",
			"x += " + decl("build.Wrap.D.pekko"),
		}, "", ""},
		{"an inherited type member a wildcard brings", []string{
			"package build\ntrait Inner { val pekko = " + play + " }",
			"package build\ntrait HasAlias { type Inner = Other }\nobject Types extends HasAlias\ntrait Other { val pekko = \"1.0.3\" }\nobject Wrap { import Types._; object D extends Inner }",
			"x += " + decl("build.Wrap.D.pekko"),
		}, "", ""},
		// A declaration in a trait's body reads its members as each object
		// that extends it has them.
		{"a declaration in a trait reads a member an object overrides", []string{
			"object Deps extends Base { override def v = \"1.0.3\" }\ntrait Base { def v = " + play + "; val all = Seq(" + decl("v") + ") }",
		}, "", ""},
		{"a declaration in a trait reads a def that reads an overridden member", []string{
			"object Deps extends Base { override def v = \"1.0.3\" }\ntrait Base { def v = " + play + "; def pekko = v; val all = Seq(" + decl("pekko") + ") }",
		}, "", ""},
		{"a declaration in an object nested in a trait", []string{
			"object Deps extends Base { override def v = \"1.0.3\" }\ntrait Base { def v = " + play + "; object Versions { val all = Seq(" + decl("v") + ") } }",
		}, "", ""},
		{"a declaration in a trait, an anonymous class overrides", []string{
			"object Deps { val b = new Base { override def v = \"1.0.3\" } }\ntrait Base { def v = " + play + "; val all = Seq(" + decl("v") + ") }",
		}, "", ""},
		{"a declaration in a trait, nothing overrides", []string{
			"object Deps extends Base { def other = \"1.0.3\" }\ntrait Base { def v = " + play + "; val all = Seq(" + decl("v") + ") }",
		}, owner, owner},
		// _root_ names no member of the empty package.
		{"_root_ and a trait of the empty package", []string{"object Deps extends _root_.Base\ntrait Base { val pekko = " + play + " }", "x += " + decl("Deps.pekko")}, "", ""},
		{"_root_ and an object of the empty package", []string{"object Versions { val pekko = " + play + " }", "x += " + decl("_root_.Versions.pekko")}, "", ""},
		{"_root_ and a package", []string{"package pins\nobject Versions { val pekko = " + play + " }", "x += " + decl("_root_.pins.Versions.pekko")}, owner, owner},
	})
}

// A deep diamond of parents reached through an object around keeps one
// step per holder: each level would double them.
func TestMarkPlayDiamondSteps(t *testing.T) {
	var b strings.Builder
	b.WriteString("object O extends Outer {\n")
	const levels = 26
	for i := 1; i <= levels; i++ {
		fmt.Fprintf(&b, "  trait L%d extends B%d\n  trait R%d extends B%d\n  trait B%d extends L%d with R%d\n", i, i-1, i, i-1, i, i, i)
	}
	fmt.Fprintf(&b, "  object D extends B%d\n}\ntrait Outer { trait B0 { val pekko = play.core.PlayVersion.pekkoVersion } }", levels)
	start := time.Now()
	checkBinding(t, []bindingCase{{"a deep diamond", []string{b.String(), `x += "org.apache.pekko" %% "pekko-stream" % O.D.pekko`}, playOwner("pekkoVersion"), playOwner("pekkoVersion")}})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

// The heads of templates: their parents, without a body too, and which
// '{' opens an anonymous class.
func TestPlayTemplates(t *testing.T) {
	src := `object Deps extends K[Int](1) with pins . Base
case class C(a: Int = 1)
trait T
  extends A
  with B
object P extends sbt.AutoPlugin { object autoImport extends Keys }
val a = new Base with Other { val x = 1 }
val b = new java.io.File("x").listFiles.map { f => f }
val c = Seq(new A(1), x).map { y => y }
val d = new A map { y => y }
object Q extends (Int => Int) { def apply(i: Int) = i }
`
	type tpl struct {
		name    string
		kind    byte
		parents string
		unread  bool
	}
	var got []tpl
	for _, b := range playBlocks(scalaSource(src, blankLiterals), false) {
		var ps []string
		for _, p := range b.parents {
			ps = append(ps, strings.Join(p, "."))
		}
		if b.head != "" {
			got = append(got, tpl{b.name, b.kind, strings.Join(ps, " "), b.unread})
		}
	}
	want := []tpl{
		{"Deps", 'o', "K pins.Base", false},
		{"C", 't', "", false},
		{"T", 't', "A B", false},
		{"P", 'o', "sbt.AutoPlugin", false},
		{"autoImport", 'o', "Keys", false},
		{"", 'b', "Base Other", false},
		{"Q", 'o', "", true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	// A head jvmup does not read leaves the template open.
	if _, ok := anonymous("new A(1) . b", 0, 0); ok {
		t.Error("anonymous: a selection after arguments")
	}
	if _, ok := parentsOf("object X extends A)", len("object X extends")); ok {
		t.Error("parentsOf: unbalanced")
	}
	if ps, ok := parentsOf("object X extends A, B derives C:", len("object X extends")); !ok || len(ps) != 2 {
		t.Errorf("parentsOf: Scala 3 %v", ps)
	}
}

// The build's sources are what sbt compiles into it (sbt 1.11.7 and
// 2.1.1): not a subfolder of project/, another build's (project/project)
// or the meta-build's own settings (project/*.sbt); the folders under
// project/src/main of the meta-build's Scala version.
func TestMarkPlayMetaSources(t *testing.T) {
	decl := `libraryDependencies += "org.apache.pekko" %% "pekko-stream" % `
	versions := "object Versions { val pekko = play.core.PlayVersion.pekkoVersion }\n"
	owner := playOwner("pekkoVersion")
	for _, c := range []struct {
		name, sbt string
		files     map[string]string
		want      string
	}{
		{"project/*.scala", "1.11.7", map[string]string{"project/Versions.scala": versions}, owner},
		{"a subfolder of project/", "1.11.7", map[string]string{"project/foo/Versions.scala": versions}, ""},
		{"project/project", "2.1.1", map[string]string{"project/project/Versions.scala": versions}, ""},
		{"project/src/test", "1.11.7", map[string]string{"project/src/test/scala/Versions.scala": versions}, ""},
		{"project/src/main/scala, a package folder", "2.1.1", map[string]string{"project/src/main/scala/build/Versions.scala": versions}, owner},
		{"scala-2.12 with sbt 1", "1.11.7", map[string]string{"project/src/main/scala-2.12/Versions.scala": versions}, owner},
		{"scala-2.12 with sbt 2", "2.1.1", map[string]string{"project/src/main/scala-2.12/Versions.scala": versions}, ""},
		{"scala-3 with sbt 2", "2.1.1", map[string]string{"project/src/main/scala-3/Versions.scala": versions}, owner},
		// The meta-build's own dependency is not the build's.
		{"a declaration of project/*.sbt", "1.11.7", map[string]string{
			"project/Versions.scala": versions,
			"project/plugins.sbt":    decl + "\"1.0.3\"\n",
		}, owner},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"build.sbt": decl + "Versions.pekko\n"}
			maps.Copy(files, c.files)
			writeFiles(t, dir, files)
			raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
			raw.SbtVersion = c.sbt
			raw.Modules[0].Build, raw.Modules[0].Base = fileURI(dir), dir
			p := toModel(dir, raw)
			markPlay(p, dir, raw)
			if got := p.Modules[0].Dependencies[0].ManagedBy; got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
