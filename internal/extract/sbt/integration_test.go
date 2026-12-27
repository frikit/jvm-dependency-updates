package sbt

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// findIn returns the dependency artifact of the module named module.
func findIn(p *model.Project, module, artifact string) *model.Dependency {
	for _, m := range p.Modules {
		for i := range m.Dependencies {
			if m.Name == module && m.Dependencies[i].Artifact == artifact {
				return &m.Dependencies[i]
			}
		}
	}
	return nil
}

func find(p *model.Project, artifact string) *model.Dependency {
	for _, m := range p.Modules {
		for i := range m.Dependencies {
			if m.Dependencies[i].Artifact == artifact {
				return &m.Dependencies[i]
			}
		}
	}
	return nil
}

func TestIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	cases := map[string][]string{
		"../../../testdata/sbt1-basic": {"cats-core_2.13", "munit_2.13", "guava", "slf4j-api", "sbt-scalafmt_2.12_1.0", "sbt"},
		"../../../testdata/sbt2-basic": {"cats-effect_3", "core_3", "munit_3", "sbt-scalafmt_sbt2_3", "sbt"},
	}
	for dir, want := range cases {
		t.Run(dir, func(t *testing.T) {
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range want {
				if find(p, a) == nil {
					t.Errorf("%s missing", a)
				}
			}
		})
	}
}

// crossBuild returns the module's cross build for a Scala version.
func crossBuild(p *model.Project, module, scala string) *model.CrossBuild {
	for _, m := range p.Modules {
		for i := range m.CrossBuilds {
			if m.Name == module && m.CrossBuilds[i].ScalaVersion == scala {
				return &m.CrossBuilds[i]
			}
		}
	}
	return nil
}

func artifacts(deps []model.Dependency) []string {
	var out []string
	for _, d := range deps {
		out = append(out, d.Artifact+":"+d.Version)
	}
	return out
}

// copyFixture copies a testdata build to a temp dir and applies edits.
func copyFixture(t *testing.T, name string, edits map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "..", "testdata", name))); err != nil {
		t.Fatal(err)
	}
	for file, content := range edits {
		path := filepath.Join(dir, filepath.FromSlash(file))
		if strings.HasPrefix(content, "+") {
			old, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			content = string(old) + content[1:]
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIntegrationCrossScalaVersions(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	full := map[string][]string{
		"core/2.12.18": {"scala-library:2.12.18", "cats-core_2.12:2.9.0", "guava:32.0.0-jre", "munit_2.12:0.7.29", "scala-collection-compat_2.12:2.11.0", "kind-projector_2.12.18:0.13.2"},
		"core/3.3.1":   {"scala3-library_3:3.3.1", "cats-core_3:2.9.0", "guava:32.0.0-jre", "munit_3:0.7.29"},
		"app/3.3.1":    {"scala3-library_3:3.3.1", "circe-core_3:0.14.6"},
	}
	broken := `
lazy val broken = project.settings(
  crossScalaVersions := Seq("2.13.12", "3.3.1"),
  libraryDependencies ++= {
    if (scalaVersion.value.startsWith("3.")) sys.error("jvmup test: no Scala 3 here") else Nil
  }
)
`
	for _, tc := range []struct {
		name     string
		edits    map[string]string
		want     map[string][]string
		warnings []string
	}{
		{"sbt 1", nil, full, nil},
		{"sbt 2", map[string]string{"project/build.properties": "sbt.version=2.1.4\n"}, full, nil},
		// One project cannot be evaluated for Scala 3: it keeps its main
		// build, and the other projects keep their Scala 3 cross builds.
		{"broken Scala 3 setting", map[string]string{"build.sbt": "+" + broken}, full,
			[]string{"broken: crossScalaVersions entry 3.3.1 could not be evaluated, so only the current scalaVersion is checked: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := copyFixture(t, "sbt1-cross", tc.edits)
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"core/2.12.18", "core/3.3.1", "app/3.3.1", "root/2.12.18", "root/3.3.1", "broken/3.3.1"} {
				module, scala, _ := strings.Cut(key, "/")
				cb := crossBuild(p, module, scala)
				want, ok := tc.want[key]
				switch {
				case !ok && cb != nil:
					t.Errorf("%s: unexpected cross build %v", key, artifacts(cb.Dependencies))
				case ok && cb == nil:
					t.Errorf("%s: no cross build", key)
				case ok && !reflect.DeepEqual(artifacts(cb.Dependencies), want):
					t.Errorf("%s: got %v, want %v", key, artifacts(cb.Dependencies), want)
				}
			}
			if find(p, "cats-core_2.13") == nil || find(p, "kind-projector_2.13.12") == nil {
				t.Error("main build missing")
			}
			if len(p.Warnings) != len(tc.warnings) {
				t.Fatalf("warnings %q", p.Warnings)
			}
			for i, w := range tc.warnings {
				if !strings.HasPrefix(p.Warnings[i], w) {
					t.Errorf("warning %q, want prefix %q", p.Warnings[i], w)
				}
			}
		})
	}
}

// With sbt.override.build.repos=true, sbt resolves only from its
// repositories file; the build's resolvers, also the meta-build's, are not
// searched.
func TestIntegrationOverrideBuildRepos(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	repos := filepath.Join(t.TempDir(), "repositories")
	if err := os.WriteFile(repos, []byte("[repositories]\n  local\n  corp-central: https://repo1.maven.org/maven2/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edits := map[string]string{
		// sbt resolves with fullResolvers, which a build may add to as well
		// (#43).
		"build.sbt":           "+\nresolvers += \"corp\" at \"https://repo.example.com/maven/\"\nfullResolvers += \"extra\" at \"https://extra.example.com/maven/\"\n",
		"project/plugins.sbt": "+\nresolvers += \"metacorp\" at \"https://meta.example.com/maven/\"\n",
	}
	ids := func(p *model.Project) []string {
		seen := map[string]bool{}
		var out []string
		for _, m := range p.Modules {
			for _, r := range m.Repositories {
				if !seen[r.ID] {
					seen[r.ID] = true
					out = append(out, r.ID)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	for _, fixture := range []string{"sbt1-basic", "sbt2-basic"} {
		for _, override := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s override=%v", fixture, override), func(t *testing.T) {
				opts := "-Dsbt.repository.config=" + repos
				// Explicit both ways: a developer's SBT_OPTS comes first.
				opts += fmt.Sprintf(" -Dsbt.override.build.repos=%v", override)
				// After the test cache's -Dsbt.coursier.home, if any.
				t.Setenv("SBT_OPTS", strings.TrimSpace(os.Getenv("SBT_OPTS")+" "+opts))
				p, err := Extractor{}.Extract(context.Background(), copyFixture(t, fixture, edits), extract.Options{})
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"corp", "corp-central", "extra", "metacorp"}
				if override {
					want = []string{"corp-central", "extra"}
				}
				if got := ids(p); !reflect.DeepEqual(got, want) {
					t.Errorf("repositories %v, want %v", got, want)
				}
			})
		}
	}
}

// dependencyOverrides of the projects, their cross builds and the meta-build
// are rows, but for the one sbt adds to a plugin's project itself (#276).
func TestIntegrationDependencyOverrides(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, sbt := range []string{"1.13.2", "2.1.4"} {
		t.Run(sbt, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"project/build.properties": "sbt.version=" + sbt + "\n",
				"project/plugins.sbt":      `dependencyOverrides += "commons-io" % "commons-io" % "2.11.0"` + "\n",
				"build.sbt": `lazy val app = (project in file(".")).settings(
  scalaVersion := "2.13.16",
  crossScalaVersions := Seq("2.13.16", "3.3.7"),
  libraryDependencies += "commons-io" % "commons-io" % "2.11.0",
  dependencyOverrides ++= Seq("commons-io" % "commons-io" % "2.11.0", "org.typelevel" %% "cats-core" % "2.10.0")
)
lazy val plug = project.settings(sbtPlugin := true)
`,
			})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			add := func(name string, ds []model.Dependency) {
				for _, d := range ds {
					if strings.Contains(d.Scope, "override") {
						got[name] = append(got[name], d.Artifact+":"+d.Version+" "+d.Scope)
					}
				}
			}
			for _, m := range p.Modules {
				add(m.Name, m.Dependencies)
				for _, c := range m.CrossBuilds {
					add(m.Name+" "+c.ScalaVersion, c.Dependencies)
				}
			}
			want := map[string][]string{
				"app":       {"commons-io:2.11.0 compile,override", "cats-core_2.13:2.10.0 override"},
				"app 3.3.7": {"commons-io:2.11.0 compile,override", "cats-core_3:2.10.0 override"},
				metaModule:  {"commons-io:2.11.0 override"},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %v\nwant %v", got, want)
			}
		})
	}
}

// Resolvers that jvmup does not search are named, but for local ones and
// those sbt adds itself (#277). coursier ignores an sftp resolver.
func TestIntegrationUnsearchedResolvers(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	const pattern = `Patterns("[organisation]/[module]/[revision]/[artifact].[ext]")`
	const resolvers = `+
ThisBuild / resolvers += Resolver.url("corp-ivy", url("https://repo.example/ivy"))(@PATTERN@)
ThisBuild / resolvers += Resolver.sftp("corp-sftp", "sftp.example", "/m2")
ThisBuild / resolvers += Resolver.file("corp-file", file("repo"))(@PATTERN@)
`
	const ivy = "sbt also resolves from resolver corp-ivy, which jvmup does not search"
	const both = "sbt also resolves from resolvers corp-ivy, corp-sftp, which jvmup does not search"
	for _, tc := range []struct {
		name, fixture, pattern, extra, project, meta string
	}{
		{"sbt 1 plain", "sbt1-basic", "", "", "", ""},
		{"sbt 2 plain", "sbt2-basic", "", "", "", ""},
		{"sbt 1", "sbt1-basic", pattern, "", ivy, ivy},
		{"sbt 2", "sbt2-basic", "using " + pattern, "", ivy, ivy},
		{"sbt 1 with Ivy", "sbt1-basic", pattern, "ThisBuild / useCoursier := false\n", both, ivy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var edits map[string]string
			if tc.pattern != "" {
				r := strings.ReplaceAll(resolvers, "@PATTERN@", tc.pattern)
				edits = map[string]string{"build.sbt": r + tc.extra, "project/plugins.sbt": strings.ReplaceAll(r, "ThisBuild / ", "")}
			}
			p, err := Extractor{}.Extract(context.Background(), copyFixture(t, tc.fixture, edits), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range p.Modules {
				want := tc.project
				if m.Name == metaModule {
					want = tc.meta
				}
				if m.RepositoriesIncomplete != want {
					t.Errorf("%s: %q, want %q", m.Name, m.RepositoriesIncomplete, want)
				}
			}
		})
	}
}

// The export marks the repositories of each project that resolves with Ivy,
// so credentials go as Ivy sends them (#22). The meta-build has its own
// useCoursier: it resolves the plugins with coursier unless it sets
// useCoursier := false itself (#37).
func TestIntegrationIvy(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	marked := func(p *model.Project) map[string]bool {
		got := map[string]bool{}
		for _, m := range p.Modules {
			for _, r := range m.Repositories {
				got[m.Name] = got[m.Name] || r.Client == model.ClientIvy
			}
		}
		return got
	}
	for _, tc := range []struct {
		name  string
		edits map[string]string
		want  map[string]bool
	}{
		{"coursier", nil, map[string]bool{"core": false, "root": false, metaModule: false}},
		{"useCoursier := false", map[string]string{"build.sbt": "+\nThisBuild / useCoursier := false\n"}, map[string]bool{"core": true, "root": true, metaModule: false}},
		{"meta-build useCoursier := false", map[string]string{"build.sbt": "+\nThisBuild / useCoursier := false\n", "project/plugins.sbt": "+\nuseCoursier := false\n"},
			map[string]bool{"core": true, "root": true, metaModule: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := copyFixture(t, "sbt1-basic", tc.edits)
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := marked(p); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Ivy repositories %v, want %v", got, tc.want)
			}
		})
	}
	p, err := Extractor{}.Extract(context.Background(), "../../../testdata/sbt2-basic", extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, ivy := range marked(p) {
		if ivy {
			t.Errorf("%s: sbt 2 has no Ivy", name)
		}
	}
}

// The export gives each project's own credentials, so that sbt-scalafmt
// before 2.6 sends the root project's to the root project's lookups only
// (#43).
func TestIntegrationScalafmtCredentials(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, fixture := range []string{"sbt1-basic", "sbt2-basic"} {
		t.Run(fixture, func(t *testing.T) {
			const cred = "credentials += Credentials(\"R\", \"corp.example.com\", \"rootuser\", \"rootpass\")"
			edits := map[string]string{
				".scalafmt.conf": "version = 3.8.3\n",
				"build.sbt":      "+\nThisBuild / resolvers += \"corp\" at \"https://corp.example.com/m2/\"\n" + cred + "\n",
			}
			if fixture == "sbt2-basic" {
				// sbt 2 gives bare settings to every project.
				edits["build.sbt"] = "+\nThisBuild / resolvers += \"corp\" at \"https://corp.example.com/m2/\"\n" +
					"lazy val core = project\nlazy val root = (project in file(\".\")).aggregate(core).settings(" + cred + ")\n"
			}
			p, err := Extractor{}.Extract(context.Background(), copyFixture(t, fixture, edits), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			lookups := map[string][]string{}
			for _, m := range p.Modules {
				if strings.HasPrefix(m.Name, "scalafmt") {
					for _, r := range m.Repositories {
						lookups[m.Name] = append(lookups[m.Name], r.ID+"/"+r.Scope+"@"+r.Client)
					}
				}
			}
			const dyn = "@" + model.ClientScalafmtDynamic
			want := map[string][]string{
				scalafmtModule:                  {"central/" + dyn, "corp/" + dyn},
				"scalafmt (sbt-scalafmt, core)": {"central/core" + dyn, "corp/core" + dyn},
			}
			if !reflect.DeepEqual(lookups, want) {
				t.Errorf("scalafmt lookups %v, want %v", lookups, want)
			}
			var scoped []string
			if p.Build != nil {
				for _, c := range p.Build.Credentials {
					if c.Client == model.ClientScalafmtDynamic {
						scoped = append(scoped, c.RepositoryID+":"+c.Username)
					}
				}
			}
			if !reflect.DeepEqual(scoped, []string{"corp:rootuser"}) {
				t.Errorf("scalafmt credentials %v, want [corp:rootuser]", scoped)
			}
		})
	}
}

// A ProjectRef to another build loads that build's meta-build too. The
// export keeps the root build's plugins, not the other build's, also where
// String.hashCode gives the two folders one value (Aa and BB), and a
// project of the other build with a name of this build's gets a module
// name of its own. sbt 2 allows that only where their output folders
// differ (observed with sbt 2.1.1: "Overlapping output directories"
// otherwise). sbt-scalafmt 2.5 asks Central and the Maven resolvers of the
// root build's projects only (#48).
func TestIntegrationMultiBuild(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, tc := range []struct {
		sbt, other, ivyURL, plugin string
		names                      []string
	}{
		{"1.13.2", `lazy val core = project.settings(resolvers += "b" at "https://b.example.com/m2/")`, `url("https://ivy.example.com/r/")`, "sbt-scalafmt_2.12_1.0",
			[]string{"root", "core", "bb", "core in ../BB", metaModule, scalafmtModule, "scalafmt (sbt-scalafmt, core)"}},
		{"2.1.4", `lazy val core = project.settings(target := baseDirectory.value / "target-bb", resolvers += "b" at "https://b.example.com/m2/")`, `new java.net.URI("https://ivy.example.com/r/").toURL`, "sbt-scalafmt_sbt2_3",
			[]string{"root", "core", "bb-root", "core in ../BB", metaModule, scalafmtModule, "scalafmt (sbt-scalafmt, core)"}},
	} {
		t.Run(tc.sbt, func(t *testing.T) {
			base := t.TempDir()
			writeFiles(t, base, map[string]string{
				"Aa/project/build.properties": "sbt.version=" + tc.sbt + "\n",
				"Aa/project/plugins.sbt":      `addSbtPlugin("org.scalameta" % "sbt-scalafmt" % "2.5.6")` + "\n",
				"Aa/.scalafmt.conf":           "version = 3.8.3\nrunner.dialect = scala213\n",
				"BB/project/build.properties": "sbt.version=" + tc.sbt + "\n",
				"BB/project/plugins.sbt":      `libraryDependencies += "org.slf4j" % "slf4j-api" % "2.0.16"` + "\n",
				"BB/build.sbt":                tc.other + "\n",
				"Aa/build.sbt": `lazy val core = project.settings(resolvers += "a" at "https://a.example.com/m2/", resolvers += Resolver.url("ivyr", ` + tc.ivyURL + `)(Resolver.ivyStylePatterns))
lazy val otherRef = ProjectRef(file("../BB"), "core")
lazy val root = (project in file(".")).aggregate(core).dependsOn(otherRef)
`,
			})
			p, err := Extractor{}.Extract(context.Background(), filepath.Join(base, "Aa"), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			repos := map[string][]string{}
			for _, m := range p.Modules {
				names = append(names, m.Name)
				for _, r := range m.Repositories {
					repos[m.Name] = append(repos[m.Name], r.ID)
				}
			}
			if !reflect.DeepEqual(names, tc.names) {
				t.Errorf("modules %q, want %q", names, tc.names)
			}
			checkRootMeta(t, p, tc.plugin)
			if got := repos["scalafmt (sbt-scalafmt, core)"]; !reflect.DeepEqual(got, []string{"central", "a"}) {
				t.Errorf("scalafmt for core asks %v", got)
			}
		})
	}
}

// A root build whose projects all disable JvmPlugin still exports its own
// meta-build, not that of the build it refers to (#48).
func TestIntegrationMultiBuildWithoutJvmPlugin(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, tc := range []struct{ sbt, plugin string }{{"1.13.2", "sbt-scalafmt_2.12_1.0"}, {"2.1.4", "sbt-scalafmt_sbt2_3"}} {
		t.Run(tc.sbt, func(t *testing.T) {
			base := t.TempDir()
			writeFiles(t, base, map[string]string{
				"app/project/build.properties":   "sbt.version=" + tc.sbt + "\n",
				"app/project/plugins.sbt":        `addSbtPlugin("org.scalameta" % "sbt-scalafmt" % "2.5.6")` + "\n",
				"other/project/build.properties": "sbt.version=" + tc.sbt + "\n",
				"other/project/plugins.sbt":      `libraryDependencies += "org.slf4j" % "slf4j-api" % "2.0.16"` + "\n",
				"other/build.sbt":                "lazy val lib = project\n",
				"app/build.sbt": `lazy val otherRef = ProjectRef(file("../other"), "lib")
lazy val root = (project in file(".")).disablePlugins(plugins.JvmPlugin).aggregate(otherRef)
`,
			})
			p, err := Extractor{}.Extract(context.Background(), filepath.Join(base, "app"), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			checkRootMeta(t, p, tc.plugin)
			if len(p.Warnings) != 0 {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

// checkRootMeta fails unless the meta-build module has the root build's
// sbt-scalafmt and not the other build's slf4j-api.
func checkRootMeta(t *testing.T, p *model.Project, plugin string) {
	t.Helper()
	var meta []string
	for _, m := range p.Modules {
		if m.Name == metaModule {
			meta = artifacts(m.Dependencies)
		}
	}
	if !slices.Contains(meta, plugin+":2.5.6") || slices.Contains(meta, "slf4j-api:2.0.16") {
		t.Errorf("meta-build %v, want %s:2.5.6 and not the other build's slf4j-api", meta, plugin)
	}
}

func writeFiles(t *testing.T, base string, files map[string]string) {
	t.Helper()
	for file, content := range files {
		path := filepath.Join(base, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A version taken from a play.core.PlayVersion constant, here in a
// project's own .sbt file, is managed by Play; the same value written as a
// literal in a module released apart from Pekko is not. The meta-build
// defines the object, as Play's sbt plugin does, so no Play is downloaded.
func TestIntegrationPlayVersion(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	files := map[string]string{
		"project/PlayVersion.scala": "package play.core\n\nobject PlayVersion {\n  val current = \"3.0.12\"\n  val pekkoVersion = \"1.0.3\"\n}\n",
		"core/build.sbt":            "import play.core.PlayVersion\n\nlibraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % PlayVersion.pekkoVersion\n",
		"build.sbt":                 "+\nlibraryDependencies += \"org.apache.pekko\" %% \"pekko-connectors-csv\" % \"1.0.3\"\n",
		// sbt-scalafmt 2.5.0 has no sbt 2 build.
		"project/plugins.sbt": "",
	}
	for _, tc := range []struct{ name, sbt string }{{"sbt 1", ""}, {"sbt 2", "sbt.version=2.1.4\n"}} {
		t.Run(tc.name, func(t *testing.T) {
			edits := maps.Clone(files)
			if tc.sbt != "" {
				edits["project/build.properties"] = tc.sbt
			}
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "..", "testdata", "sbt1-basic"))); err != nil {
				t.Fatal(err)
			}
			for file, content := range edits {
				if strings.HasPrefix(content, "+") {
					old, err := os.ReadFile(filepath.Join(dir, file))
					if err != nil {
						t.Fatal(err)
					}
					edits[file] = string(old) + content[1:]
				}
			}
			writeFiles(t, dir, edits)
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if d := find(p, "pekko-stream_2.13"); d == nil || d.ManagedBy != "plugin play.core.PlayVersion.pekkoVersion" {
				t.Errorf("pekko-stream: %+v", d)
			}
			if d := find(p, "pekko-connectors-csv_2.13"); d == nil || d.ManagedBy != "" {
				t.Errorf("pekko-connectors-csv: %+v", d)
			}
		})
	}
}

// Play's published sbt plugin: the constants and PlayImport's components
// come from its jar, the owner from the plugin row, and the modules it
// and sbt-twirl add are its own. Another project that writes play-server's
// version keeps its own row, and the Play project's stays the plugin's; so
// does lib's component, which the root folder's build.sbt writes for the
// root project (whose folder sbt names its own way); sbt 2 gives that
// statement to every project, so lib's is its own there. A path names the
// object of the val; a local val of a def body is not the object's. A val
// of lib's own build.sbt is lib's only. Versions pinned: 3.0.12 has no
// sbt 2 build.
func TestIntegrationPlayPlugin(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	build := `import play.core.PlayVersion

ThisBuild / scalaVersion := "3.3.7"

lazy val web = (project in file(".")).enablePlugins(PlayScala).settings(
  libraryDependencies ++= Seq(guice, "org.playframework" %% "play-json" % "3.0.4"),
  libraryDependencies += "org.apache.pekko" %% "pekko-stream" % PlayVersion.pekkoVersion,
  libraryDependencies += "org.apache.pekko" %% "pekko-slf4j" % Versions.pekko,
  libraryDependencies += "org.apache.pekko" %% "pekko-actor-typed" % Pinned.pekko,
  libraryDependencies += "org.apache.pekko" %% "pekko-serialization-jackson" % Inherited.pekko,
  libraryDependencies += "org.apache.pekko" %% "pekko-persistence" % Inherited.Nested.pekko,
  libraryDependencies += "org.apache.pekko" %% "pekko-testkit" % sys.props.getOrElse("jvmup.pekko", PlayVersion.pekkoVersion) % Test
)

lazy val lib = project.settings(libraryDependencies += caffeine)

lazy val api = project.settings(libraryDependencies += "org.playframework" %% "play-server" % "@PLAY@")

// The root project's own on sbt 1, not lib's; every project's on sbt 2.
libraryDependencies += "org.playframework" %% "play-caffeine-cache" % "@PLAY@"
`
	versions := "object Versions { val pekko = play.core.PlayVersion.pekkoVersion }\nobject Other { val pekko = \"1.0.0\" }\n"
	// A member inherited from a trait, and an object nested in it; sbt
	// compiles no subfolder of project/, so its Versions is no second
	// definition.
	inherited := "trait PekkoVersions {\n  val pekko = play.core.PlayVersion.pekkoVersion\n  object Nested { val pekko = play.core.PlayVersion.pekkoVersion }\n}\nobject Inherited extends PekkoVersions\n"
	// The def's local val would hide the import if it were the object's.
	pinned := map[string]string{
		"sbt 1": "object Pinned {\n  import play.core.PlayVersion._\n  def local: String = {\n    val pekkoVersion = \"1.0.0\"\n    pekkoVersion\n  }\n  val pekko = pekkoVersion\n}\n",
		"sbt 2": "object Pinned:\n  import play.core.PlayVersion.*\n  def local: String =\n    val pekkoVersion = \"1.0.0\"\n    pekkoVersion\n  val pekko = pekkoVersion\n",
	}
	for _, tc := range []struct{ name, sbt, play string }{{"sbt 1", "1.13.2", "3.0.12"}, {"sbt 2", "2.1.4", "3.1.0-M9"}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				"project/build.properties":   "sbt.version=" + tc.sbt + "\n",
				"project/plugins.sbt":        `addSbtPlugin("org.playframework" % "sbt-plugin" % "` + tc.play + `")` + "\n",
				"project/Versions.scala":     versions,
				"project/Pinned.scala":       pinned[tc.name],
				"project/Inherited.scala":    inherited,
				"project/foo/Versions.scala": "object Versions { val pekko = \"1.0.0\" }\n",
				"build.sbt":                  strings.ReplaceAll(build, "@PLAY@", tc.play),
				"lib/build.sbt":              "val pinned = Seq(\"org.playframework\" %% \"play-server\" % \"" + tc.play + "\")\nlibraryDependencies ++= pinned\n",
			})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			play := func(n string) string { return "plugin org.playframework:sbt-plugin (play.core.PlayVersion." + n + ")" }
			want := map[string]string{
				// Added by the plugin and its AutoPlugins.
				"play-server_3": play("current"), "play-test_3": play("current"), "play-logback_3": play("current"),
				"twirl-api_3": "plugin org.playframework:sbt-plugin (twirlVersion)",
				// PlayImport components, in a Play project and in another.
				"play-guice_3": play("current"), "play-caffeine-cache_3": play("current"),
				"pekko-stream_3": play("pekkoVersion"), "pekko-slf4j_3": play("pekkoVersion"), "pekko-actor-typed_3": play("pekkoVersion"),
				"pekko-serialization-jackson_3": play("pekkoVersion"), "pekko-persistence_3": play("pekkoVersion"),
				// A version jvmup cannot follow, and a module of its own.
				"pekko-testkit_3": "", "play-json_3": "",
			}
			if tc.name == "sbt 2" {
				want["play-caffeine-cache_3"] = ""
			}
			for artifact, owner := range want {
				d := findIn(p, "web", artifact)
				if artifact == "play-caffeine-cache_3" {
					d = findIn(p, "lib", artifact)
					if tc.sbt == "2.1.4" {
						// sbt 2 injects the root build.sbt's bare line into lib.
						owner = ""
					}
				}
				if d == nil || d.ManagedBy != owner {
					t.Errorf("%s: %+v, want managed by %q", artifact, d, owner)
				}
			}
			if d := findIn(p, "web", "play-server_3"); d == nil || d.Version != tc.play {
				t.Errorf("play-server %+v, want %s", d, tc.play)
			}
			if d := findIn(p, "api", "play-server_3"); d == nil || d.Version != tc.play || d.ManagedBy != "" {
				t.Errorf("api's play-server: %+v, want its own", d)
			}
			if d := findIn(p, "web", "play-caffeine-cache_3"); d == nil || d.ManagedBy != "" {
				t.Errorf("web's play-caffeine-cache: %+v, want its own", d)
			}
			if d := findIn(p, "lib", "play-server_3"); d == nil || d.Version != tc.play || d.ManagedBy != "" {
				t.Errorf("lib's play-server: %+v, want its own", d)
			}
		})
	}
}

// A project of another build (ProjectRef) is marked with the constants of
// that build's meta-build, which defines the object here, and with that
// build's sources; the root build has no Play.
func TestIntegrationPlayProjectRef(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, tc := range []struct{ name, sbt string }{{"sbt 1", "1.13.2"}, {"sbt 2", "2.1.4"}} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			writeFiles(t, base, map[string]string{
				"app/project/build.properties":    "sbt.version=" + tc.sbt + "\n",
				"other/project/build.properties":  "sbt.version=" + tc.sbt + "\n",
				"other/project/PlayVersion.scala": "package play.core\n\nobject PlayVersion {\n  val current = \"3.0.12\"\n  val pekkoVersion = \"1.0.3\"\n}\n",
				"other/build.sbt":                 "lazy val olib = project\n",
				"other/olib/build.sbt": "import play.core.PlayVersion\n\nscalaVersion := \"3.3.7\"\n" +
					"libraryDependencies += \"org.apache.pekko\" %% \"pekko-stream\" % PlayVersion.pekkoVersion\n" +
					"libraryDependencies += \"org.apache.pekko\" %% \"pekko-actor\" % \"1.0.3\"\n",
				"app/build.sbt": `lazy val otherRef = ProjectRef(file("../other"), "olib")
lazy val root = (project in file(".")).settings(scalaVersion := "3.3.7", libraryDependencies += "org.apache.pekko" %% "pekko-slf4j" % "1.0.3").aggregate(otherRef)
`,
			})
			p, err := Extractor{}.Extract(context.Background(), filepath.Join(base, "app"), extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if d := find(p, "pekko-stream_3"); d == nil || d.ManagedBy != "plugin play.core.PlayVersion.pekkoVersion" {
				t.Errorf("pekko-stream: %+v", d)
			}
			for _, a := range []string{"pekko-actor_3", "pekko-slf4j_3"} {
				if d := find(p, a); d == nil || d.ManagedBy != "" {
					t.Errorf("%s: %+v", a, d)
				}
			}
		})
	}
}
