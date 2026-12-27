package pants

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func extractDir(t *testing.T, files map[string]string) *model.Project {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func summary(m model.Module) string {
	var out []string
	for _, d := range m.Dependencies {
		s := d.Group + ":" + d.Artifact + ":" + d.Version
		if d.Name != "" {
			s += " name=" + d.Name
		}
		if d.Kind != model.KindLibrary {
			s += " " + d.Kind
		}
		if d.UncheckedReason != "" {
			s += " (" + d.UncheckedReason + ")"
		}
		s += " @" + strconv.Itoa(d.Source.Line)
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func repoIDs(m model.Module) string {
	var ids []string
	for _, r := range m.Repositories {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ",")
}

const build = `# third-party artifacts
GUAVA = "33.0.0-jre"

jvm_artifact(
    name = "guava",
    group = "com.google.guava",
    artifact = "guava",
    version = GUAVA,
)
jvm_artifact(name="junit", group="junit", artifact="junit", version=JUNIT)
jvm_artifact(name = "local", group = "a", artifact = "b", version = "1", jar = "lib/b.jar")
jvm_artifact(name = "remote", group = "a", artifact = "c", version = "1", url = "https://example.com/c.jar")
scala_artifact(name = "cats", group = "org.typelevel", artifact = "cats-core", version = "2.10.0")
scala_artifact(name = "c3", group = "org.typelevel", artifact = "cats-core", version = "2.10.0", resolve = "scala3")
scala_artifact(name = "full", group = "org.scalameta", artifact = "semanticdb-scalac", version = "4.9.0", crossversion = "full", resolve = "scala3")
jvm_artifact(name = "lib", group = "org.scala-lang", artifact = "scala-library", version = "2.13.16")
`

func TestArtifacts(t *testing.T) {
	p := extractDir(t, map[string]string{
		"pants.toml": `[GLOBAL]
pants_version = "2.33.2"
backend_packages = [
  "pants.backend.experimental.java",  # comment
]

[jvm]
default_resolve = "jvm-default"

[scala.version_for_resolve]
scala3 = "3.3.4"
`,
		"3rdparty/jvm/BUILD": build,
		"dist/BUILD":         `jvm_artifact(group = "skip", artifact = "me", version = "1")`,
		".hidden/BUILD":      `jvm_artifact(group = "skip", artifact = "me", version = "1")`,
		"src/BUILD.pants":    "java_sources()\r\njvm_artifact(group = 'x', artifact = 'y', version = '1')\r\n",
		"src/BUILD":          `java_sources()`,
	})
	if len(p.Modules) != 2 || p.Modules[0].Name != "3rdparty/jvm" || p.Modules[1].Name != "src" {
		t.Fatalf("modules: %+v", p.Modules)
	}
	want := `com.google.guava:guava:33.0.0-jre @4
junit:junit:${JUNIT} (unresolved name JUNIT) @10
a:b:1 (provided by a local jar file) @11
a:c:1 (downloaded from a fixed URL) @12
org.typelevel:cats-core_2.13:2.10.0 name=cats-core @13
org.typelevel:cats-core_3:2.10.0 name=cats-core @14
org.scalameta:semanticdb-scalac_3.3.4:4.9.0 name=semanticdb-scalac @15
org.scala-lang:scala-library:2.13.16 language @16`
	if got := summary(p.Modules[0]); got != want {
		t.Errorf("deps:\n%s\nwant\n%s", got, want)
	}
	if got := summary(p.Modules[1]); got != "x:y:1 @2" {
		t.Errorf("src: %s", got)
	}
	if ids := repoIDs(p.Modules[0]); ids != "https://maven-central.storage-download.googleapis.com/maven2,central" {
		t.Errorf("default repositories: %s", ids)
	}
}

func TestConfig(t *testing.T) {
	cases := []struct{ name, toml, repos, scala string }{
		{"list", "[coursier]\nrepos = [\n  'https://u:p@nexus.example.com/repo/',\n  \"https://repo1.maven.org/maven2\",\n]\n[scala]\nversion_for_resolve = { jvm-default = \"3.3.4\" }\n",
			"https://nexus.example.com/repo,central", "3.3.4"},
		{"add and remove", "[coursier]\nrepos.add = [\"https://jitpack.io\"]\nrepos.remove = [\"https://maven-central.storage-download.googleapis.com/maven2\"]\n[jvm]\ndefault_resolve = \"x\"\n[scala]\nversion_for_resolve.x = \"2.12.19\"\n",
			"central,https://jitpack.io", "2.12.19"},
		{"string edits", "[coursier]\nrepos = \"+['https://jitpack.io'],-['https://repo1.maven.org/maven2']\"\n[scala]\nversion_for_resolve = \"{'jvm-default': '2.13.12'}\"\n",
			"https://maven-central.storage-download.googleapis.com/maven2,https://jitpack.io", "2.13.12"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		write(t, dir, map[string]string{"pants.toml": c.toml})
		cfg, err := readConfig(filepath.Join(dir, "pants.toml"))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var ids []string
		for _, r := range cfg.repos {
			ids = append(ids, r.ID)
		}
		if got := strings.Join(ids, ","); got != c.repos {
			t.Errorf("%s: repos %s, want %s", c.name, got, c.repos)
		}
		if got := cfg.scala.known[cfg.defaultResolve]; got != c.scala {
			t.Errorf("%s: scala %q, want %q", c.name, got, c.scala)
		}
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{"pants.toml": "[coursier]\nrepos = [\"https://a\"\n"}, "pants.toml:3: unterminated array"},
		{map[string]string{"pants.toml": "[coursier\n"}, "pants.toml:1: expected ]"},
		{map[string]string{"pants.toml": "", "BUILD": "jvm_artifact(group = 'a\n"}, "BUILD:1: unterminated string"},
		{map[string]string{"pants.toml": "", "BUILD": "python_sources()"}, "no jvm_artifact or scala_artifact targets"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		write(t, dir, c.files)
		_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("got %v, want %s", err, c.want)
		}
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	if (Extractor{}).Detect(dir) {
		t.Error("detected an empty directory")
	}
	write(t, dir, map[string]string{"pants.toml": ""})
	if !(Extractor{}).Detect(dir) {
		t.Error("pants.toml not detected")
	}
}

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	p := extractDir(t, map[string]string{
		"pants.toml": "[coursier]\nrepos = [\"https://repo1.maven.org/maven2\"]\n",
		"BUILD":      `scala_artifact(group = "org.typelevel", artifact = "cats-core", version = "2.9.0")`,
	})
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r != model.MavenCentral || g+":"+a != "org.typelevel:cats-core_2.13" {
			t.Errorf("unexpected lookup %s %s:%s", r.ID, g, a)
		}
		return []string{"2.9.0", "2.10.0"}, nil
	})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	if len(report.Errors) > 0 || len(report.Results) != 1 {
		t.Fatalf("report: %+v", report)
	}
	if r := report.Results[0]; r.Status != "outdated" || r.Minor != "2.10.0" || r.Module != "(root)" {
		t.Errorf("result: %+v", r)
	}
}

func TestExtractEdgeCases(t *testing.T) {
	p := extractDir(t, map[string]string{
		"pants.toml": "\r\n[coursier]\r\nrepos = \"['https://a.example.com/m2', 'https://b.example.com/m2']\"\r\n",
		"BUILD": `jvm_artifacts(name = "lock", file = "lock.txt")
def macro():
    jvm_artifact(group = "g", artifact = "hidden", version = "1")
scala_artifact(group = "g", artifact = "x", version = "1", crossversion = "partial")
scala_artifact(group = "g", artifact = "y", version = "1", crossversion = CROSS)
scala_artifact(group = "g", artifact = "z", version = "1", resolve = RESOLVE)
scala_artifact(group = "g", artifact = "w", version = "1", resolve = None, crossversion = None)
jvm_artifact(group = "g", artifact = "v", version = "1", jar = None, url = UNKNOWN)
jvm_artifact(artifact = "nogroup", version = "1", jar = "x.jar")
`,
	})
	want := `g:x:1 (unsupported crossversion partial) @4
g:y:1 (unsupported crossversion ${CROSS}) @5
g:z:1 (resolve could not be evaluated: unresolved name RESOLVE) @6
g:w_2.13:1 name=w @7
g:v:1 @8
:nogroup:1 (no group) @9`
	if got := summary(p.Modules[0]); got != want {
		t.Errorf("deps:\n%s\nwant\n%s", got, want)
	}
	if ids := repoIDs(p.Modules[0]); ids != "https://a.example.com/m2,https://b.example.com/m2" {
		t.Errorf("repositories: %s", ids)
	}
	if len(p.Warnings) != 2 || !strings.HasPrefix(p.Warnings[0], "BUILD:2: jvm_artifact in a ") || p.Warnings[1] != "BUILD:1: jvm_artifacts(...) generates targets from another file and was not read" {
		t.Errorf("warnings: %q", p.Warnings)
	}
}

func TestEditList(t *testing.T) {
	base := []string{"a", "b"}
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"['x']", "x", true},
		{"  +['x'] ", "a,b,x", true},
		{"-['a']", "b", true},
		// Each edit after the first needs + or -, and nothing follows a
		// replace (Pants' grammar, options/src/parse.rs).
		{"-['a'],+['c'],['d']", "a,b", false},
		{"['d'],+['c']", "a,b", false},
		{"-['a'] , +['c'] ", "b,c", true},
		{"+['c'],-['c']", "a,b", true},
		{"('x', 'y')", "x,y", true},
		{"[]", "", true},
		{"+[", "a,b", false},
		// Any other text is one item to add (Pants 2.34's implicit add).
		{"x", "a,b,x", true},
		{"-Da=b -Dc=d", "a,b,-Da=b -Dc=d", true},
		{"{'a': 1}", "a,b,{'a': 1}", true},
		{"['x'] , bogus", "a,b", false},
		{"[unclosed('x']", "a,b", false},
		// A bracket inside a string does not end the list.
		{`["https://[::1]:8443/m2"]`, "https://[::1]:8443/m2", true},
		{`+['a]b', "c\"]"]`, `a,b,a]b,c"]`, true},
		{`["c\\"]`, `c\`, true},
		{`[')']`, ")", true},
		{`-('a)b', 'c'),+["d]"]`, "a,b,d]", true},
		{`["x]`, "a,b", false},
		{"[1]", "a,b", false},
		{"[,]", "", true},
		{"['x',]", "x", true},
		{"\r['x']", "x", true},
		{"['x')", "a,b", false},
		// Python escapes, in an implicit add too; another backslash stays,
		// and \x needs two hex digits.
		{`['\x41\101\d']`, `AA\d`, true},
		{`['\xg1']`, `a,b`, false},
		{`['\x41\101\\d']`, `AA\d`, true},
		{`['a\d']`, `a\d`, true},
		{`a\tb`, "a,b,a\tb", true},
		{`C:\xyz`, "a,b", false},
		{`C:\yz`, `a,b,C:\yz`, true},
		// Placeholders are replaced in config files only, before this.
		{"%(env.X)s", "a,b,%(env.X)s", true},
	} {
		got := base
		edits, ok := parseListEdits(tc.in)
		if ok {
			got = applyListEdits(base, edits)
		}
		if strings.Join(got, ",") != tc.want || ok != tc.ok {
			t.Errorf("parseListEdits(%q) = %q, %v; want %s, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if strings.Join(base, ",") != "a,b" {
		t.Errorf("base changed: %q", base)
	}
}

func TestConfigWarnings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REPO", "")
	os.Unsetenv("REPO")
	// Pants stops at the first reason: the later ones are left out.
	write(t, dir, map[string]string{"pants.toml": "[coursier]\nrepos = \"%(env.REPO)s https://u:secret@x/\"\n[scala]\nversion_for_resolve = \"not a dict\"\n"})
	cfg, err := readConfig(filepath.Join(dir, "pants.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.warnings) != 0 || strings.Contains(cfg.stop, "secret") ||
		cfg.stop != "Pants stops: Unknown value for placeholder `env.REPO` in config file pants.toml, section coursier, key repos" {
		t.Errorf("warnings %q, stop %q", cfg.warnings, cfg.stop)
	}
	// A dict string Pants cannot parse stops it (#68); the reason leaves
	// the value out.
	write(t, dir, map[string]string{"pants.toml": "[scala]\nversion_for_resolve = \"{'jvm-default': 'pw-secret'\"\n"})
	cfg, err = readConfig(filepath.Join(dir, "pants.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.warnings) != 0 || cfg.stop != "Pants stops: pants.toml: [scala].version_for_resolve: not a valid dict" {
		t.Errorf("warnings %q, stop %q", cfg.warnings, cfg.stop)
	}
	// A JVM option the reason would quote is left out of it; a list Pants
	// cannot parse stops it.
	write(t, dir, map[string]string{"pants.toml": "", "v.yaml": "base: &b '3.3.4'\njvm-default: *b\n"})
	t.Setenv("PANTS_COURSIER_JVM_OPTIONS", "+[-Dhttps.proxyPassword=pw-secret")
	cfg, err = readConfig(filepath.Join(dir, "pants.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.warnings) != 0 || strings.Contains(cfg.stop, "secret") ||
		cfg.stop != "Pants stops: PANTS_COURSIER_JVM_OPTIONS: [coursier].jvm_options: not a valid string list" {
		t.Errorf("warnings %q, stop %q", cfg.warnings, cfg.stop)
	}
	if repoIDs(model.Module{Repositories: cfg.repos}) != "https://maven-central.storage-download.googleapis.com/maven2,central" {
		t.Errorf("repos %+v", cfg.repos)
	}
	// A dict file in YAML jvmup does not read leaves every resolve's
	// Scala version unknown.
	os.Unsetenv("PANTS_COURSIER_JVM_OPTIONS")
	write(t, dir, map[string]string{"pants.toml": "[scala]\nversion_for_resolve = \"@v.yaml\"\n"})
	cfg, err = readConfig(filepath.Join(dir, "pants.toml"))
	if err != nil {
		t.Fatal(err)
	}
	const skipped = "pants.toml: the value of [scala].version_for_resolve was skipped: @v.yaml uses YAML that jvmup does not read (line 1: anchors are not supported)"
	if cfg.stop != "" || !slices.Equal(cfg.warnings, []string{skipped}) || len(cfg.scala.known) != 0 || cfg.scala.all != skipped {
		t.Errorf("warnings %q, stop %q, scala %+v", cfg.warnings, cfg.stop, cfg.scala)
	}
	if _, err := readConfig(filepath.Join(dir, "missing.toml")); err == nil {
		t.Error("missing file: no error")
	}
}

func TestDetectDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "pants.toml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if (Extractor{}).Detect(dir) {
		t.Error("a pants.toml directory was detected")
	}
	if (Extractor{}).Name() != "pants" {
		t.Error("name")
	}
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil {
		t.Error("pants.toml directory: no error")
	}
}

// [coursier].jvm_options (Pants 2.34) reach coursier's launcher as -J-D
// options, which it sets before its proxy setup; they go to the build
// config, never into the model.
func TestJVMOptions(t *testing.T) {
	const build = "jvm_artifact(name = \"a\", group = \"g\", artifact = \"a\", version = \"1\")\n"
	for _, tc := range []struct{ name, toml, want string }{
		{"list", "[coursier]\njvm_options = [\"-Dhttps.proxyHost=p.example\", \"-J-Dhttps.proxyPassword=pw-secret\", \"-J-Xmx1g\", \"-Dflag\", \"-D=x\"]\n",
			"flag= https.proxyHost=p.example https.proxyPassword=pw-secret"},
		{"add and remove", "[coursier]\njvm_options.add = [\"-Dhttps.proxyHost=p.example\", \"-Dhttps.proxyPort=1\"]\njvm_options.remove = [\"-Dhttps.proxyPort=1\"]\n",
			"https.proxyHost=p.example"},
		{"string edit", "[coursier]\njvm_options = \"+['-Dhttps.proxyHost=p.example']\"\n", "https.proxyHost=p.example"},
		{"none", "[coursier]\nrepos = []\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"pants.toml": tc.toml, "BUILD": build})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if p.Build != nil {
				for k, v := range p.Build.ProxyProperties {
					got = append(got, k+"="+v)
				}
			}
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want {
				t.Errorf("properties %q, want %q", got, tc.want)
			}
			data, _ := json.Marshal(p)
			if strings.Contains(string(data), "pw-secret") || strings.Contains(fmt.Sprintf("%v %+v %#v", p, p, p.Build), "pw-secret") {
				t.Error("password in the model")
			}
			skipped, err := Extractor{}.Extract(context.Background(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil || skipped.Build != nil {
				t.Errorf("SkipBuildConfig: %v, %v", skipped.Build, err)
			}
		})
	}
}

// A scala-cli configuration that only a file of the project names is left
// out with a warning; the user's own files and variables may name one (#292).
func TestScalaCliConfigOfProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const build = "jvm_artifact(name = \"a\", group = \"g\", artifact = \"a\", version = \"1\")\n"
	const project = "[coursier]\njvm_options = ['-Dscala-cli.config=project.json', '-Dcoursier.mirrors=m']\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		home  string
		env   string
		want  string
		warns bool
	}{
		{name: "pants.toml", files: map[string]string{"pants.toml": project}, warns: true},
		{name: ".pants.rc", files: map[string]string{"pants.toml": "", ".pants.rc": project}, warns: true},
		{name: "~/.pants.rc", files: map[string]string{"pants.toml": ""}, home: "[coursier]\njvm_options = ['-Dscala-cli.config=mine.json']\n", want: "mine.json"},
		{name: "~/.pants.rc adds", files: map[string]string{"pants.toml": project}, home: "[coursier]\njvm_options.add = ['-Dscala-cli.config=mine.json']\n", want: "mine.json"},
		{name: "the variable", files: map[string]string{"pants.toml": project}, env: "+['-Dscala-cli.config=mine.json']", want: "mine.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			write(t, dir, map[string]string{"BUILD": build})
			os.Remove(filepath.Join(home, ".pants.rc"))
			if tc.home != "" {
				write(t, home, map[string]string{".pants.rc": tc.home})
			}
			if tc.env != "" {
				t.Setenv("PANTS_COURSIER_JVM_OPTIONS", tc.env)
			}
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if p.Build != nil {
				got = p.Build.ProxyProperties["scala-cli.config"]
			}
			if got != tc.want {
				t.Errorf("configuration %q, want %q", got, tc.want)
			}
			if warned := strings.Contains(strings.Join(p.Warnings, "\n"), "-Dscala-cli.config names is not read"); warned != tc.warns {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

// Pants layers pants.toml (or PANTS_CONFIG_FILES), the rc files and the
// PANTS_* variables (Pants 2.34, src/rust/options): a later source edits
// the lists of an earlier one; a bare string adds one item.
func TestOptionLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{"PANTS_CONFIG_FILES", "PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_COURSIER_REPOS", "PANTS_COURSIER_JVM_OPTIONS", "PANTS_JVM_DEFAULT_RESOLVE", "PANTS_SCALA_VERSION_FOR_RESOLVE"} {
		os.Unsetenv(k)
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	props := func(cfg *config) string {
		var got []string
		for k, v := range cfg.jvmProperties {
			got = append(got, k+"="+v)
		}
		slices.Sort(got)
		return strings.Join(got, " ")
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		home  string
		env   map[string]string
		props string
		repos string
	}{
		{name: "PANTS_COURSIER_JVM_OPTIONS adds one option",
			files: map[string]string{"pants.toml": "[coursier]\njvm_options = ['-Dhttps.proxyPort=3128']\n"},
			env:   map[string]string{"PANTS_COURSIER_JVM_OPTIONS": "-Dhttps.proxyHost=p.example"},
			props: "https.proxyHost=p.example https.proxyPort=3128"},
		{name: "a list in the variable replaces",
			files: map[string]string{"pants.toml": "[coursier]\njvm_options = ['-Dhttps.proxyPort=3128']\n"},
			env:   map[string]string{"PANTS_COURSIER_JVM_OPTIONS": "['-Dhttps.proxyHost=p.example', '-J-Dhttps.proxyPort=1']"},
			props: "https.proxyHost=p.example https.proxyPort=1"},
		{name: "a bare value is one option, spaces and all",
			files: map[string]string{"pants.toml": ""},
			env:   map[string]string{"PANTS_COURSIER_JVM_OPTIONS": "-Dhttps.proxyHost=p.example -Dhttps.proxyPort=1"},
			props: "https.proxyHost=p.example -Dhttps.proxyPort=1"},
		{name: ".pants.rc and ~/.pants.rc after pants.toml",
			files: map[string]string{"pants.toml": "[coursier]\njvm_options = ['-Dhttps.proxyHost=toml.example']\n", ".pants.rc": "[coursier]\njvm_options.add = ['-Dhttps.proxyHost=rc.example']\n"},
			home:  "[coursier]\nrepos = ['https://home.example/m2']\njvm_options = ['-Dhttps.proxyPort=9']\n",
			props: "https.proxyHost=rc.example https.proxyPort=9", repos: "https://home.example/m2"},
		{name: "pantsrc = false",
			files: map[string]string{"pants.toml": "[GLOBAL]\npantsrc = false\n", ".pants.rc": "[coursier]\njvm_options = ['-Dhttps.proxyHost=rc.example']\n"},
			props: ""},
		{name: "PANTS_PANTSRC_FILES",
			files: map[string]string{"pants.toml": "", "ci.rc": "[coursier]\njvm_options = ['-Dhttps.proxyHost=ci.example']\n", ".pants.rc": "[coursier]\njvm_options = ['-Dhttps.proxyHost=rc.example']\n"},
			env:   map[string]string{"PANTS_PANTSRC_FILES": "['ci.rc']"},
			props: "https.proxyHost=ci.example"},
		{name: "PANTS_CONFIG_FILES adds a file",
			files: map[string]string{"pants.toml": "[coursier]\njvm_options = ['-Dhttps.proxyHost=toml.example']\n", "pants.ci.toml": "[coursier]\njvm_options = ['-Dhttps.proxyHost=ci.example']\n"},
			env:   map[string]string{"PANTS_CONFIG_FILES": "pants.ci.toml"},
			props: "https.proxyHost=ci.example"},
		{name: "PANTS_COURSIER_REPOS",
			files: map[string]string{"pants.toml": "[coursier]\nrepos = ['https://toml.example/m2']\n"},
			env:   map[string]string{"PANTS_COURSIER_REPOS": "+['https://env.example/m2']"},
			repos: "https://toml.example/m2,https://env.example/m2"},
		{name: "a removal applies after a later add",
			files: map[string]string{"pants.toml": "[coursier]\nrepos.remove = ['https://env.example/m2']\n"},
			env:   map[string]string{"PANTS_COURSIER_REPOS": "https://env.example/m2"},
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			os.Remove(filepath.Join(home, ".pants.rc"))
			if tc.home != "" {
				write(t, home, map[string]string{".pants.rc": tc.home})
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := readConfig(filepath.Join(dir, "pants.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if got := props(cfg); got != tc.props {
				t.Errorf("properties %q, want %q", got, tc.props)
			}
			if tc.repos != "" {
				if got := repoIDs(model.Module{Repositories: cfg.repos}); got != tc.repos {
					t.Errorf("repos %s, want %s (warnings %q)", got, tc.repos, cfg.warnings)
				}
			}
		})
	}
}

// A placeholder without a value stops Pants before it resolves anything
// (Pants 2.33.2), as a rules_jvm_external rule that stops does: every
// dependency is unchecked with the reason.
func TestPlaceholderStops(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"pants.toml": "[GLOBAL]\npants_version = '2.33.2'\n[unrelated_section]\nx = '%(nope)s'\n",
		"BUILD":      "jvm_artifact(group='com.example', artifact='a', version='1.0')\njvm_artifact(group='com.example', artifact='b', version='1.0', jar='b.jar')\n",
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	deps := p.Modules[0].Dependencies
	want := "Pants stops: Unknown value for placeholder `nope` in config file pants.toml, section unrelated_section, key x"
	if len(deps) != 2 || deps[0].UncheckedReason != want || deps[1].UncheckedReason != "provided by a local jar file" {
		t.Errorf("dependencies %+v", deps)
	}
}

// A [jvm].default_resolve jvmup drops past its limits is not known: a
// lower source ([DEFAULT] here) must not stand in for it, and the Scala
// version of a scala_artifact without its own resolve is not known either.
func TestUnknownDefaultResolve(t *testing.T) {
	p := extractDir(t, map[string]string{
		"pants.toml": "[DEFAULT]\ndefault_resolve = 'scala3'\nbig = '" + strings.Repeat("x", 1000) + "'\n" +
			"[jvm]\ndefault_resolve = '" + strings.Repeat("%(big)s", 2000) + "'\n" +
			"[scala]\nversion_for_resolve = { scala3 = '3.3.4' }\n",
		"BUILD": `scala_artifact(group = "org.typelevel", artifact = "cats-core", version = "2.9.0")
scala_artifact(group = "org.typelevel", artifact = "cats-free", version = "2.9.0", resolve = "scala3")`,
	})
	deps := p.Modules[0].Dependencies
	if len(deps) != 2 || !strings.HasPrefix(deps[0].UncheckedReason, "the default resolve, and so the Scala version, is not known: ") ||
		deps[1].UncheckedReason != "" || deps[1].Artifact != "cats-free_3" {
		t.Errorf("dependencies %+v", deps)
	}
}

// Pants fails to parse a config file with an escape TOML 1.0 does not
// have, such as \e (Pants 2.33.2, #95), or nested too deep (#108): in
// pants.toml or an rc file jvmup fails too, and a file PANTS_CONFIG_FILES
// adds stops the lookups.
func TestInvalidTOMLEscape(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	for _, k := range []string{"PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_COURSIER_REPOS"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	const bad = "[coursier]\nrepos = [\"https://repo.example/m2\\e\"]\n"
	build := "jvm_artifact(group='com.example', artifact='a', version='1.0')\n"
	for _, files := range []map[string]string{{"pants.toml": bad}, {"pants.toml": "", ".pants.rc": bad}} {
		dir := t.TempDir()
		files["BUILD"] = build
		write(t, dir, files)
		t.Setenv("PANTS_CONFIG_FILES", "")
		os.Unsetenv("PANTS_CONFIG_FILES")
		if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), ":2: invalid escape sequence in string") {
			t.Errorf("%v: %v", slices.Sorted(maps.Keys(files)), err)
		}
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"pants.toml": "", "pants.ci.toml": bad, "BUILD": build})
	t.Setenv("PANTS_CONFIG_FILES", "+['pants.ci.toml']")
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	deps := p.Modules[0].Dependencies
	want := "Pants stops: Pants config file pants.ci.toml (PANTS_CONFIG_FILES) is not valid TOML (line 2)"
	if len(deps) != 1 || deps[0].UncheckedReason != want {
		t.Errorf("dependencies %+v", deps)
	}
	// The reason never quotes the file: a key may hold a password.
	write(t, dir, map[string]string{"pants.ci.toml": "[coursier]\n\"https://user:secret@repo.example/m2\"\n"})
	p, err = Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if deps := p.Modules[0].Dependencies; len(deps) != 1 || deps[0].UncheckedReason != want {
		t.Errorf("dependencies %+v", deps)
	}
	// Pants reads arrays nested 79 deep and fails at 80, as jvmup does
	// (Pants 2.33.2, #108).
	for depth, reason := range map[int]string{maxTOMLDepth: "", maxTOMLDepth + 1: want} {
		write(t, dir, map[string]string{"pants.ci.toml": "[DEFAULT]\na = " + strings.Repeat("[", depth) + strings.Repeat("]", depth) + "\n"})
		p, err = Extractor{}.Extract(t.Context(), dir, extract.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if deps := p.Modules[0].Dependencies; len(deps) != 1 || deps[0].UncheckedReason != reason || len(p.Warnings) != 0 {
			t.Errorf("depth %d: dependencies %+v, warnings %q", depth, deps, p.Warnings)
		}
	}
}

// Pants 2.33.2 fails on a config file whose top level holds a value that
// is not a table ("Expected the config file pants.toml to contain tables
// per section, but section x contained a integer: 1"), also an [[array]]
// of tables: in pants.toml or an rc file jvmup fails too, and a file
// PANTS_CONFIG_FILES adds stops the lookups (#122).
func TestConfigTablesPerSection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	for _, k := range []string{"PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_COURSIER_REPOS", "PANTS_CONFIG_FILES"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	build := "jvm_artifact(group='com.example', artifact='a', version='1.0')\n"
	for _, tc := range []struct{ files map[string]string }{
		{map[string]string{"pants.toml": "x = 'secret'\n[coursier]\nrepos = ['https://a.example/m2']\n"}},
		{map[string]string{"pants.toml": "[coursier]\nrepos = ['https://a.example/m2']\n[[x]]\n"}},
		{map[string]string{"pants.toml": "", ".pants.rc": "\nx = 1\n"}},
		// Pants names the key; jvmup does not, as a key may hold a password.
		{map[string]string{"pants.toml": "\"https://user:secret@repo.example/m2\" = 1\n"}},
	} {
		dir := t.TempDir()
		tc.files["BUILD"] = build
		write(t, dir, tc.files)
		_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
		if err == nil || !strings.Contains(err.Error(), "Expected the config file to contain tables per section, but a top-level key holds a") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v: %v", slices.Sorted(maps.Keys(tc.files)), err)
		}
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"pants.toml": "", "pants.ci.toml": "# c\n\n\nx = 1\n[coursier]\nrepos = ['https://a.example/m2']\n", "BUILD": build})
	t.Setenv("PANTS_CONFIG_FILES", "+['pants.ci.toml']")
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := "Pants stops: Pants config file pants.ci.toml (PANTS_CONFIG_FILES): Expected the config file to contain tables per section, but a top-level key holds a number (line 4)"
	if deps := p.Modules[0].Dependencies; len(deps) != 1 || deps[0].UncheckedReason != want {
		t.Errorf("dependencies %+v", deps)
	}
	// Tables made by dotted keys or inline tables pass.
	write(t, dir, map[string]string{"pants.ci.toml": "coursier.repos = ['https://a.example/m2']\nx = {}\n"})
	p, err = Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if deps, repos := p.Modules[0].Dependencies, p.Modules[0].Repositories; len(deps) != 1 || deps[0].UncheckedReason != "" || len(repos) != 1 || repos[0].URL != "https://a.example/m2" {
		t.Errorf("dependencies %+v, repositories %+v", deps, repos)
	}
}

// Pants 2.33.2 checks its config files after it reads the options, unless
// [GLOBAL] verify_config is false, and fails on a table that is not a
// known scope ("Invalid table name [x] in pants.toml") or an option its
// scope does not have. jvmup stops at a table name no Pants scope can have
// (#136); a name that may be a scope, or an option, it cannot check.
func TestVerifyConfigTableNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	for _, k := range []string{"PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_GLOBAL_PANTSRC", "PANTS_GLOBAL_PANTSRC_FILES", "PANTS_COURSIER_REPOS", "PANTS_CONFIG_FILES", "PANTS_VERIFY_CONFIG", "PANTS_GLOBAL_VERIFY_CONFIG"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	const repos = "[coursier]\nrepos = ['https://a.example/m2']\n"
	const notBool = "Pants stops: [GLOBAL] verify_config: Problem parsing its bool value: Pants takes true or false"
	const rcNotBool = "Pants stops: [GLOBAL] pantsrc: Problem parsing its bool value: Pants takes true or false"
	const missing = "Pants stops: pants.toml: [GLOBAL].verify_config: @none.txt cannot be read"
	stop := func(file string, line int) string {
		return fmt.Sprintf("Pants stops: %s: Invalid table name at line %d: no Pants scope has that name ([GLOBAL] verify_config = false turns the check off)", file, line)
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
		want  string
	}{
		{name: "a capital letter", files: map[string]string{"pants.toml": repos + "[Coursier]\nrepos = ['https://b.example/m2']\n"}, want: stop("pants.toml", 3)},
		{name: "the first by line", files: map[string]string{"pants.toml": "[jvm]\n[JVM]\n" + repos + "[pants]\n"}, want: stop("pants.toml", 2)},
		{name: "a dot in a quoted name", files: map[string]string{"pants.toml": repos + "[\"coursier.repos\"]\nadd = ['https://b.example/m2']\n"}, want: stop("pants.toml", 3)},
		{name: "a dotted key", files: map[string]string{"pants.toml": "Coursier.repos = ['https://b.example/m2']\n" + repos}, want: stop("pants.toml", 1)},
		{name: "two dashes", files: map[string]string{"pants.toml": repos + "[java--infer]\n"}, want: stop("pants.toml", 3)},
		{name: "in an rc file", files: map[string]string{"pants.toml": repos, ".pants.rc": "\n[Coursier]\n"}, want: stop(".pants.rc", 2)},
		{name: "in a file PANTS_CONFIG_FILES adds", files: map[string]string{"pants.toml": repos, "ci.toml": "[GLOBAL]\n[X]\n"},
			env: map[string]string{"PANTS_CONFIG_FILES": "+['ci.toml']"}, want: stop("ci.toml", 2)},
		{name: "a secret in the name", files: map[string]string{"pants.toml": repos + "[\"https://user:secret@repo.example/m2\"]\n"}, want: stop("pants.toml", 3)},
		// Pants reads the options first.
		{name: "after a value Pants stops at", files: map[string]string{"pants.toml": "[Coursier]\n[coursier]\nrepos = 7\n"},
			want: "Pants stops: pants.toml: Expected repos to be a toml array or Python sequence, but given a number."},
		{name: "verify_config = false", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = false\n" + repos + "[Coursier]\n"}},
		{name: "verify_config = 'False'", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = 'False'\n" + repos + "[Coursier]\n"}},
		{name: "verify_config in [DEFAULT]", files: map[string]string{"pants.toml": "[DEFAULT]\nverify_config = false\n" + repos + "[Coursier]\n"}},
		{name: "verify_config in an rc file", files: map[string]string{"pants.toml": repos + "[Coursier]\n", ".pants.rc": "[GLOBAL]\nverify_config = false\n"}},
		{name: "PANTS_VERIFY_CONFIG", files: map[string]string{"pants.toml": repos + "[Coursier]\n"}, env: map[string]string{"PANTS_VERIFY_CONFIG": "FALSE"}},
		{name: "PANTS_VERIFY_CONFIG = true", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = false\n" + repos + "[Coursier]\n"},
			env: map[string]string{"PANTS_VERIFY_CONFIG": "true"}, want: stop("pants.toml", 5)},
		{name: "PANTS_GLOBAL_VERIFY_CONFIG wins", files: map[string]string{"pants.toml": repos + "[Coursier]\n"},
			env: map[string]string{"PANTS_GLOBAL_VERIFY_CONFIG": "true", "PANTS_VERIFY_CONFIG": "false"}, want: stop("pants.toml", 3)},
		{name: "PANTS_GLOBAL_VERIFY_CONFIG = false", files: map[string]string{"pants.toml": repos + "[Coursier]\n"},
			env: map[string]string{"PANTS_GLOBAL_VERIFY_CONFIG": "false", "PANTS_VERIFY_CONFIG": "true"}},
		{name: "verify_config from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.json:verify'\n" + repos + "[Coursier]\n", "v.json": `{"verify": false}`}},
		{name: "verify_config from a text @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.txt'\n" + repos + "[Coursier]\n", "v.txt": "false"}},
		// An @file's boolean is the value; a number or a list stops Pants
		// (#152).
		{name: "verify_config true from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.json:verify'\n" + repos + "[Coursier]\n", "v.json": `{"verify": true}`}, want: stop("pants.toml", 5)},
		{name: "verify_config 'true' from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.json:verify'\n" + repos + "[Coursier]\n", "v.json": `{"verify": "true"}`}, want: stop("pants.toml", 5)},
		{name: "verify_config 0 from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.json:verify'\n" + repos + "[Coursier]\n", "v.json": `{"verify": 0}`},
			want: "Pants stops: pants.toml: [GLOBAL].verify_config: @v.json holds neither a boolean nor a string"},
		{name: "verify_config [false] from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.json:verify'\n" + repos + "[Coursier]\n", "v.json": `{"verify": [false]}`},
			want: "Pants stops: pants.toml: [GLOBAL].verify_config: @v.json holds neither a boolean nor a string"},
		{name: "verify_config True from a YAML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.yaml:verify'\n" + repos + "[Coursier]\n", "v.yaml": "verify: True\n"}, want: stop("pants.toml", 5)},
		{name: "verify_config false from a YAML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.yaml:verify'\n" + repos + "[Coursier]\n", "v.yaml": "verify: false\n"}},
		{name: "verify_config 'false' from a YAML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.yaml:verify'\n" + repos + "[Coursier]\n", "v.yaml": "verify: 'false'\n"}},
		{name: "verify_config yes from a YAML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.yaml:verify'\n" + repos + "[Coursier]\n", "v.yaml": "verify: yes\n"}, want: notBool},
		{name: "verify_config 0 from a YAML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.yaml:verify'\n" + repos + "[Coursier]\n", "v.yaml": "verify: 0\n"},
			want: "Pants stops: pants.toml: [GLOBAL].verify_config: @v.yaml holds neither a boolean nor a string"},
		{name: "verify_config true from a TOML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.toml:verify'\n" + repos + "[Coursier]\n", "v.toml": "verify = true\n"}, want: stop("pants.toml", 5)},
		{name: "verify_config false from a TOML @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@v.toml:verify'\n" + repos + "[Coursier]\n", "v.toml": "verify = false\n"}},
		// So it is for pantsrc, the other bool option jvmup reads.
		{name: "pantsrc false from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\npantsrc = '@v.json:p'\n" + repos, ".pants.rc": "[Coursier]\n", "v.json": `{"p": false}`}},
		{name: "pantsrc true from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\npantsrc = '@v.json:p'\n" + repos, ".pants.rc": "[Coursier]\n", "v.json": `{"p": true}`}, want: stop(".pants.rc", 1)},
		{name: "pantsrc yes from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\npantsrc = '@v.json:p'\n" + repos, "v.json": `{"p": "yes"}`}, want: rcNotBool},
		{name: "pantsrc ' false ' from a JSON @file", files: map[string]string{"pants.toml": "[GLOBAL]\npantsrc = '@v.json:p'\n" + repos, "v.json": `{"p": " false "}`}, want: rcNotBool},
		// PANTS_GLOBAL_PANTSRC wins over PANTS_PANTSRC and pants.toml, and
		// PANTS_GLOBAL_PANTSRC_FILES over PANTS_PANTSRC_FILES (checked with
		// Pants 2.33.2).
		{name: "PANTS_GLOBAL_PANTSRC", files: map[string]string{"pants.toml": "[GLOBAL]\npantsrc = false\n" + repos, ".pants.rc": "[Coursier]\n"},
			env: map[string]string{"PANTS_PANTSRC": "false", "PANTS_GLOBAL_PANTSRC": "true"}, want: stop(".pants.rc", 1)},
		{name: "PANTS_GLOBAL_PANTSRC false", files: map[string]string{"pants.toml": repos, ".pants.rc": "[Coursier]\n"},
			env: map[string]string{"PANTS_PANTSRC": "true", "PANTS_GLOBAL_PANTSRC": "false"}},
		{name: "PANTS_GLOBAL_PANTSRC yes", files: map[string]string{"pants.toml": repos}, env: map[string]string{"PANTS_GLOBAL_PANTSRC": "yes"}, want: rcNotBool},
		{name: "PANTS_GLOBAL_PANTSRC_FILES", files: map[string]string{"pants.toml": repos, "x.rc": "[Coursier]\n"},
			env: map[string]string{"PANTS_PANTSRC_FILES": "['y.rc']", "PANTS_GLOBAL_PANTSRC_FILES": "['x.rc']"}, want: stop("x.rc", 1)},
		{name: "PANTS_GLOBAL_PANTSRC_FILES first", files: map[string]string{"pants.toml": repos, "x.rc": "[Coursier]\n"},
			env: map[string]string{"PANTS_PANTSRC_FILES": "['x.rc']", "PANTS_GLOBAL_PANTSRC_FILES": "['y.rc']"}},
		{name: "verify_config = 7", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = 7\n" + repos + "[Coursier]\n"}, want: notBool},
		{name: "verify_config = ' false '", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = ' false '\n" + repos}, want: notBool},
		{name: "verify_config from a missing @file", files: map[string]string{"pants.toml": "[GLOBAL]\nverify_config = '@none.txt'\n" + repos}, want: missing},
		// Names that may be scopes, and options, are not checked.
		{name: "names that may be scopes", files: map[string]string{"pants.toml": repos + "a.b = 1\nx = {}\n[y.z]\n[[GLOBAL.x]]\n[java-infer]\n[scala_x]\n[DEFAULT]\n[coursier.extra]\nn = 1\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.files["BUILD"] = "jvm_artifact(group='com.example', artifact='a', version='1.0')\n"
			write(t, dir, tc.files)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if deps := p.Modules[0].Dependencies; len(deps) != 1 || deps[0].UncheckedReason != tc.want {
				t.Errorf("dependencies %+v, want %q", deps, tc.want)
			}
		})
	}
}
