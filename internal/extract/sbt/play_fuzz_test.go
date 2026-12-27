package sbt

import (
	"reflect"
	"strings"
	"testing"
)

// The files whose first statement is not at their start, and those that end
// in an odd place: sbtStatements starts after what is blank, comments too.
func TestSbtStatementsStart(t *testing.T) {
	const def = "lazy val a = (project in file(\"a\"))\n  .enablePlugins(PlayScala)"
	for _, c := range []struct{ name, before, after string }{
		{"nothing before", "", "\n"},
		{"blank line", "\n", "\n"},
		{"blank lines and spaces", "\n  \n\t\n", "\n"},
		{"line comment", "// A doc.\n", "\n"},
		{"block comment", "/* A doc. */\n", "\n"},
		{"doc comment over lines", "/**\n * A doc.\n */\n", "\n"},
		{"comment and a blank line", "// A doc.\n\n", "\n"},
		{"two comments", "// One.\n\n// Two.\n", "\n"},
		{"CRLF", "// A doc.\r\n\r\n", "\r\n"},
		{"no line break at the end", "// A doc.\n", ""},
		{"blank lines at the end", "// A doc.\n", "\n\n  \n"},
		{"comment at the end", "// A doc.\n", "\n// end"},
		{"open comment at the end", "// A doc.\n", "\n/* end"},
	} {
		for _, scala3 := range []bool{false, true} {
			mask := scalaSource(c.before+def+c.after, blankLiterals)
			var got []string
			for _, se := range sbtStatements(mask, scala3) {
				got = append(got, strings.TrimSpace(mask[se[0]:se[1]]))
			}
			if want := []string{scalaSource(def, blankLiterals)}; !reflect.DeepEqual(got, want) {
				t.Errorf("%s, scala3 %v: got %q, want %q", c.name, scala3, got, want)
			}
		}
	}
	for _, src := range []string{"", "\n", "// only a comment", "// only a comment\n\n", "/* open\n\n", ")\n", "\n)\n}", "{\n", "\"", "\"\"\"\n\n", "=\n", "\n=", "'", "'\\"} {
		for _, scala3 := range []bool{false, true} {
			sbtStatements(scalaSource(src, blankLiterals), scala3)
		}
	}
}

// playEdges are pieces of build files that start or end a source oddly.
var playEdges = []string{
	"", "\n", "\r\n\r\n", "// A doc.\n", "/** A doc. */\n\n", "/* open\n", "\"", "\"\"\"", "s\"${", "s\"$", "'", "'\\", "`", ")", "}\n", "{", "(", "=", ":\n", "\n\n", "%", "%%", "import", "import ", "import a.{", "import a.b.",
	"object", "object A", "object A:", "object A extends", "object A extends B with", "package", "package a", "val", "val a", "val a =", "lazy val a = Project(", "lazy val a = Project(\"a\"", "new A:", "new A {", "def f(", "Project", "é", "\x00", "\xff",
}

// No start or end of a source makes markPlay panic.
func TestMarkPlayEdges(t *testing.T) {
	middle := []string{
		"",
		"lazy val core = (project in file(\"core\"))\n  .enablePlugins(PlayScala)",
		"import play.core.PlayVersion\nlibraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % PlayVersion.pekkoVersion",
		"object Versions extends Base {\n  val pekko = play.core.PlayVersion.pekkoVersion\n}",
	}
	for _, m := range middle {
		for _, a := range playEdges {
			for _, b := range playEdges {
				markSource(t, a+m+b)
			}
		}
	}
}

// FuzzMarkPlay checks that no build definition makes markPlay panic, as a
// .sbt file and as a .scala file of project/, with sbt 1 and sbt 2, and that
// the statements of a .sbt file are in order and inside it.
func FuzzMarkPlay(f *testing.F) {
	for _, e := range playEdges {
		f.Add(e)
	}
	f.Add("// A doc.\nlazy val service = (project in file(\"service\"))\n  .enablePlugins(PlayScala)\n")
	f.Add("object Versions:\n  val pekko =\n    play.core.PlayVersion.pekkoVersion\n\nclass A(x: Int) extends B(new C { def y = 1 }):\n  def z =\n    x\n")
	f.Add("import play.core.{PlayVersion => PV, _}\nval v = PV.current\nx % s\"${PV.pekkoVersion}\"\nval w: String = if (a) v\n  else \"1\"\n")
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 4096 {
			return
		}
		markSource(t, src)
		for _, scala3 := range []bool{false, true} {
			mask := scalaSource(src, blankLiterals)
			end := 0
			for _, se := range sbtStatements(mask, scala3) {
				if se[0] < end || se[1] < se[0] || se[1] > len(mask) {
					t.Fatalf("statement %v after %d of %d bytes", se, end, len(mask))
				}
				end = se[1]
			}
		}
	})
}

// markSource marks a Play build whose definition is src: alone and next to
// another file, as the build's .sbt file and as a .scala file of project/.
func markSource(t *testing.T, src string) {
	t.Helper()
	for _, version := range []string{"1.13.2", "2.1.4"} {
		raw := depsRaw(play3, "org.apache.pekko:pekko-stream:1.0.3")
		raw.SbtVersion = version
		raw.Modules[0].Name = "core"
		for _, files := range [][]playSource{
			{{text: src, folder: "/b"}},
			{{text: src, scala: true}, {text: "libraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % Versions.pekko\n", folder: "/b"}},
		} {
			markPlayManaged(toModel("/b", raw), raw, playBuild{"file:/b/", "/b", &raw.Meta}, []int{0}, files)
		}
	}
}
