package scalacli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func extractDir(t *testing.T, files map[string]string) *model.Project {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Modules) != 1 || p.Tool != "scala-cli" || p.SchemaVersion != model.SchemaVersion {
		t.Fatalf("project: %+v", p)
	}
	return p
}

func summaries(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		s := d.Group + ":" + d.Artifact + ":" + d.Version
		for _, extra := range []struct{ k, v string }{{"kind", d.Kind}, {"scope", d.Scope}, {"unchecked", d.UncheckedReason}} {
			if extra.v != "" {
				s += " " + extra.k + "=" + extra.v
			}
		}
		out = append(out, s)
	}
	return out
}

func urls(rs []model.Repository) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.URL)
	}
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\ngot:\n  %s\nwant:\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

const central = "https://repo1.maven.org/maven2/"

func TestExtract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		deps   []string
		repos  []string
		binary string
	}{
		{
			name: "default Scala 3 and the coordinate forms",
			files: map[string]string{"Main.scala": `//> using dep com.lihaoyi::os-lib:0.11.4
//>   using   deps "com.lihaoyi::upickle:4.0.0" org.slf4j:slf4j-api:2.0.9
//> using dependency com.lihaoyi::pprint::0.9.0
//> using dep "org.typelevel::cats-core:2.12.0,exclude=org.scala-lang%scala-library"
//> using dep org.scalameta:::semanticdb-scalac:4.9.9
// //> using dep commented:out:1.0
object Main { // > using dep not:a:directive
  def main(args: Array[String]): Unit = ()
}
`},
			deps: []string{
				"com.lihaoyi:os-lib_3:0.11.4",
				"com.lihaoyi:upickle_3:4.0.0",
				"org.slf4j:slf4j-api:2.0.9",
				"com.lihaoyi:pprint_3:0.9.0",
				"org.typelevel:cats-core_3:2.12.0",
				"org.scalameta:semanticdb-scalac_3:4.9.9 unchecked=full Scala version not declared",
			},
			repos:  []string{central},
			binary: "3",
		},
		{
			name: "Scala 2.13 in project.scala, scopes and full cross version",
			files: map[string]string{
				"project.scala":        "//> using scala 2.13.15 3.3.4\r\n//> using test.dep org.scalameta::munit:1.0.2\r\n//> using compileOnly.deps com.github.plokhotnyuk.jsoniter-scala::jsoniter-scala-macros:2.30.1\r\n",
				"src/A.scala":          "//> using scala 3.5.0\n//> using dep org.scalameta:::semanticdb-scalac:4.9.9\n",
				"src/A.test.scala":     "//> using dep com.lihaoyi::utest:0.8.4\n",
				"test/B.scala":         "//> using deps org.scalacheck::scalacheck:1.18.1\n",
				"target/C.scala":       "//> using dep ignored:ignored:1\n",
				".scala-build/D.scala": "//> using dep ignored:ignored:1\n",
				"Tool.java":            "//> using dep com.google.guava:guava:33.0.0-jre\nclass Tool {}\n",
			},
			deps: []string{
				"org.scala-lang:scala-library:2.13.15 kind=language",
				"org.scalameta:munit_2.13:1.0.2 scope=test",
				"com.github.plokhotnyuk.jsoniter-scala:jsoniter-scala-macros_2.13:2.30.1 scope=compileOnly",
				"com.google.guava:guava:33.0.0-jre",
				"org.scalameta:semanticdb-scalac_2.13.15:4.9.9",
				"com.lihaoyi:utest_2.13:0.8.4 scope=test",
				"org.scalacheck:scalacheck_2.13:1.18.1 scope=test",
			},
			repos:  []string{central},
			binary: "2.13",
		},
		{
			name:   "Scala 3 language library and short Scala 2",
			files:  map[string]string{"a.sc": "//> using scala 3.6.2\n//> using dep com.lihaoyi::os-lib:0.11.4\n", "b.sc": "//> using scala 2\n"},
			deps:   []string{"org.scala-lang:scala3-library_3:3.6.2 kind=language", "com.lihaoyi:os-lib_3:0.11.4"},
			repos:  []string{central},
			binary: "3",
		},
		{
			name:   "Scala version tags",
			files:  map[string]string{"a.sc": "//> using scala 2.13.nightly\n//> using dep com.lihaoyi::os-lib:0.11.4 org.scalameta:::semanticdb-scalac:4.9.9\n", "b.sc": "//> using scala lts\n"},
			deps:   []string{"com.lihaoyi:os-lib_2.13:0.11.4", "org.scalameta:semanticdb-scalac_2.13:4.9.9 unchecked=full Scala version not declared"},
			repos:  []string{central},
			binary: "2.13",
		},
		{
			name:   "Scala LTS tag",
			files:  map[string]string{"a.sc": "//> using scala 3.lts\n//> using dep com.lihaoyi::os-lib:0.11.4\n"},
			deps:   []string{"com.lihaoyi:os-lib_3:0.11.4"},
			repos:  []string{central},
			binary: "3",
		},
		{
			name:   "Scala.js platform",
			files:  map[string]string{"project.scala": "//> using scala 2\n//> using platform scala-js\n//> using dep org.scala-js::scalajs-dom::2.8.0 com.lihaoyi::os-lib:0.11.4\n"},
			deps:   []string{"org.scala-js:scalajs-dom_sjs1_2.13:2.8.0", "com.lihaoyi:os-lib_2.13:0.11.4"},
			repos:  []string{central},
			binary: "2.13",
		},
		{
			name:   "Scala Native with an older version",
			files:  map[string]string{"project.scala": "//> using platforms native jvm\n//> using native-version 0.4.17\n//> using dep com.lihaoyi::os-lib::0.9.1\n"},
			deps:   []string{"com.lihaoyi:os-lib_native0.4_3:0.9.1"},
			repos:  []string{central},
			binary: "3",
		},
		{
			name: "toolkits",
			files: map[string]string{"project.scala": `//> using toolkit 0.7.0
//> using test.toolkit typelevel:0.1.29
//> using toolkit default
`},
			deps: []string{
				"org.scala-lang:toolkit_3:0.7.0",
				"org.scala-lang:toolkit-test_3:0.7.0 scope=test",
				"org.typelevel:toolkit-test_3:0.1.29 scope=test",
				"org.scala-lang:toolkit_3:default unchecked=toolkit version 'default' is fixed by the scala-cli release",
				"org.scala-lang:toolkit-test_3:default scope=test unchecked=toolkit version 'default' is fixed by the scala-cli release",
			},
			repos:  []string{central},
			binary: "3",
		},
		{
			name: "repositories and dynamic versions",
			files: map[string]string{"project.scala": `//> using repository jitpack sonatype:snapshots
//> using repositories central "https://user:secret@repo.example.com/maven2" ivy2Local m2Local
//> using repository snapshots
//> using dep com.example::lib:latest.stable
//> using dep com.example::other:latest.release
`},
			deps: []string{
				// Both are left to the check, which reports them as dynamic.
				"com.example:lib_3:latest.stable",
				"com.example:other_3:latest.release",
			},
			repos: []string{
				central,
				"https://jitpack.io/",
				"https://oss.sonatype.org/content/repositories/snapshots/",
				"https://repo.example.com/maven2",
				"https://central.sonatype.com/repository/maven-snapshots/",
				"https://repo.scala-lang.org/artifactory/maven-nightlies/",
			},
			binary: "3",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, tc.files)
			m := p.Modules[0]
			equal(t, "dependencies", summaries(m), tc.deps)
			equal(t, "repositories", urls(m.Repositories), tc.repos)
			if m.ScalaBinaryVersion != tc.binary {
				t.Errorf("binary version %q", m.ScalaBinaryVersion)
			}
			for _, r := range m.Repositories {
				if strings.Contains(r.URL+r.ID, "secret") {
					t.Errorf("credentials in %+v", r)
				}
			}
		})
	}
}

func TestSourceLines(t *testing.T) {
	p := extractDir(t, map[string]string{"Main.scala": "// header\r\n\r\n//> using dep a:b:1\r\n"})
	d := p.Modules[0].Dependencies[0]
	if d.Source == nil || d.Source.Line != 3 || filepath.Base(d.Source.File) != "Main.scala" || !filepath.IsAbs(d.Source.File) {
		t.Fatalf("source %+v", d.Source)
	}
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"project.scala", map[string]string{"project.scala": "object A"}, true},
		{"script with directive", map[string]string{"hello.sc": "//> using dep a:b:1\nprintln(1)"}, true},
		{"java with directive", map[string]string{"Hello.java": "//> using jvm 21\nclass Hello {}"}, true},
		{"scala without directive", map[string]string{"A.scala": "object A"}, false},
		{"directive only in a subdirectory", map[string]string{"src/A.scala": "//> using dep a:b:1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			if got := (Extractor{}).Detect(dir); got != tc.want {
				t.Fatalf("Detect = %v", got)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"malformed coordinate", map[string]string{"A.scala": "\n//> using dep com.lihaoyi::os-lib\n"}, "A.scala:2: invalid dependency"},
		{"too many colons", map[string]string{"A.scala": "//> using dep a::::b:1\n"}, "A.scala:1: invalid dependency"},
		{"no directives", map[string]string{"A.scala": "object A"}, "no scala-cli using directives"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			_, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

type fakeClient func(context.Context, model.Repository, string, string) ([]string, error)

func (f fakeClient) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return f(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	p := extractDir(t, map[string]string{"project.scala": `//> using scala 3.3.4
//> using dep com.lihaoyi::os-lib:0.11.3
//> using test.dep org.scalameta::munit:1.0.2
`})
	client := fakeClient(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r != model.MavenCentral {
			t.Errorf("unexpected repository %+v", r)
		}
		return map[string][]string{
			"com.lihaoyi:os-lib_3":            {"0.11.3", "0.11.4"},
			"org.scalameta:munit_3":           {"1.0.2"},
			"org.scala-lang:scala3-library_3": {"3.3.4", "3.3.5"},
		}[g+":"+a], nil
	})
	report := check.Run(context.Background(), p, check.Options{MetadataClient: client})
	var got []string
	for _, r := range report.Results {
		got = append(got, r.Dependency.Artifact+" "+r.Status+" "+r.Patch)
	}
	equal(t, "results", got, []string{
		"scala3-library_3 outdated 3.3.5",
		"os-lib_3 outdated 0.11.4",
		"munit_3 current ",
	})
}

func TestScalafmtVersion(t *testing.T) {
	p := extractDir(t, map[string]string{"project.scala": "//> using dep a:b:1\n", ".scalafmt.conf": "version = 3.8.3\n"})
	m := p.Modules[0]
	d := m.Dependencies[len(m.Dependencies)-1]
	if d.Group != "org.scalameta" || d.Artifact != "scalafmt-core_2.13" || d.Version != "3.8.3" || d.Kind != model.KindBuildDep ||
		d.Source == nil || filepath.Base(d.Source.File) != ".scalafmt.conf" || d.Source.Line != 1 || len(m.Repositories) == 0 {
		t.Fatalf("module %+v", m)
	}
	p = extractDir(t, map[string]string{"project.scala": "//> using dep a:b:1\n", ".scalafmt.conf": "maxColumn = 100\n"})
	if len(p.Warnings) != 1 || len(p.Modules[0].Dependencies) != 1 {
		t.Fatalf("no version: %+v", p)
	}
}

func TestRepositoryIDIsHost(t *testing.T) {
	cases := []struct{ url, id string }{
		{"https://repo.example.com/maven2", "repo.example.com"},
		{"https://user:secret@repo.example.com/maven2", "repo.example.com"},
		{"https://repo.example.com/maven2@v2", "repo.example.com"},
		{"https://repo.example.com:443/maven2", "repo.example.com"},
		{"https://repo.example.com:8443/maven2", "repo.example.com:8443"},
		{"http://localhost:8081/repository/maven-public", "localhost:8081"},
	}
	for _, c := range cases {
		b := newBuild()
		b.repository(c.url, &model.Source{File: "project.scala", Line: 1})
		if len(b.repos) != 1 || b.repos[0].ID != c.id || strings.Contains(b.repos[0].URL, "secret") || strings.Contains(b.repos[0].URL, "cret") {
			t.Errorf("%s: repositories %+v, want ID %q", c.url, b.repos, c.id)
		}
	}
	// A password with an unencoded / moves the host net/url reads: refused.
	for _, v := range []string{"https://user:12/secret@repo.example.com/maven2", "https://user:se/cret@repo.example.com/maven2"} {
		b := newBuild()
		b.repository(v, &model.Source{File: "project.scala", Line: 1})
		if len(b.repos) != 0 || len(b.warnings) != 1 || strings.Contains(b.warnings[0], "cret") ||
			!strings.Contains(b.warnings[0], "https://repo.example.com/maven2 is not searched") {
			t.Errorf("%s: repositories %+v, warnings %q", v, b.repos, b.warnings)
		}
	}
}

// Repositories jvmup cannot use are quoted in warnings without their
// userinfo, also when the password holds an unencoded / or @.
func TestRepositoryWarningsRedacted(t *testing.T) {
	for _, v := range []string{
		"ivy:https://u:Zq9/a@repo.example.com/ivy/",
		"ftp://u:Zq9/b@repo.example.com/m2",
		"https://u:Zq9@c/d@:bad",
	} {
		b := newBuild()
		b.repository(v, &model.Source{File: "project.scala", Line: 3})
		if len(b.warnings) != 1 || strings.Contains(b.warnings[0], "Zq9") || !strings.HasPrefix(b.warnings[0], "project.scala:3: ") {
			t.Errorf("%s: warnings %q", v, b.warnings)
		}
		for _, r := range b.repos {
			if strings.Contains(r.URL+r.ID, "Zq9") {
				t.Errorf("%s: repository %+v", v, r)
			}
		}
	}
}

// scala-cli sends the user and password of a repository URL as written,
// percent escapes kept (observed with scala-cli 1.19.0): they become
// credentials, never part of the model, and jvmup export asks for none.
func TestRepositoryUserinfoCredentials(t *testing.T) {
	dir := t.TempDir()
	src := "//> using repository https://u%C3%A9:p%C3%A9-s3cret@repo.example.com/m2\n//> using dep com.example::lib:1.0\nobject A\n"
	if err := os.WriteFile(filepath.Join(dir, "a.scala"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Build == nil || len(p.Build.Credentials) != 1 {
		t.Fatalf("build %#v", p.Build)
	}
	c := p.Build.Credentials[0]
	if c.RepositoryID != "repo.example.com" || c.Host != "repo.example.com" || c.Username != "u%C3%A9" || c.Password != "p%C3%A9-s3cret" ||
		!strings.HasPrefix(c.Source, "the repository URL at ") {
		t.Errorf("credential %+v", c)
	}
	for _, r := range p.Modules[0].Repositories {
		if strings.Contains(r.URL+r.ID, "s3cret") {
			t.Errorf("repository %+v", r)
		}
	}
	skipped, err := Extractor{}.Extract(context.Background(), dir, extract.Options{SkipBuildConfig: true})
	if err != nil || skipped.Build != nil {
		t.Errorf("SkipBuildConfig: %#v %v", skipped.Build, err)
	}
}
