package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func example() *check.Report {
	p := &model.Project{SchemaVersion: 1, Tool: "sbt", Warnings: []string{"export warning"}, Modules: []model.Module{}}
	mk := func(module, a, v, status string) check.Result {
		return check.Result{Module: module, Dependency: model.Dependency{Group: "org.test", Artifact: a, Version: v}, Status: status}
	}
	lib := mk("app", "cats-core_2.13", "2.9.0", "outdated")
	lib.Dependency.Name = "cats-core"
	lib.Patch = "2.9.1"
	lib.Minor = "2.13.0"
	lib.Latest = lib.Minor
	lib.RepositoryID = "central"
	plugin := mk("app", "formatter", "1", "outdated")
	plugin.Dependency.Kind = model.KindPlugin
	plugin.Major = "2"
	plugin.Latest = "2"
	plugin.RepositoryID = "plugins"
	absent := mk("app", "internal", "1", "missing")
	absent.Reason = "missing from declared repositories"
	dynamic := mk("tools", "changing", "1.+", "unchecked")
	dynamic.Reason = "dynamic version"
	current := mk("app", "stable", "3", "current")
	lib.Dependency.Scope = "compile"
	testLib := lib
	testLib.Dependency.Scope = "test"
	testLib.Dependency.Source = &model.Source{File: "build.sbt", Line: 42}
	otherLib := lib
	otherLib.Module = "tools"
	owned := mk("app", "owned", "1.0", "managed")
	owned.Dependency.ManagedBy = "parent org.example:parent"
	return &check.Report{Project: p, Results: []check.Result{lib, plugin, absent, dynamic, current, testLib, otherLib, owned}, Errors: []string{"org.test:internal (backup): HTTP 500"}}
}

func TestGolden(t *testing.T) {
	for _, format := range []string{"text", "markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			var b bytes.Buffer
			if err := Write(&b, example(), format, Options{ShowCurrent: format != "json"}); err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/" + format + ".golden")
			if err != nil {
				t.Fatal(err)
			}
			if b.String() != string(want) {
				t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
			}
		})
	}
}

func TestDisplayOptions(t *testing.T) {
	for _, format := range []string{"", "text", "markdown", "json"} {
		var plain, shown bytes.Buffer
		if err := Write(&plain, example(), format, Options{}); err != nil {
			t.Fatal(err)
		}
		if err := Write(&shown, example(), format, Options{ShowCurrent: true, Color: true}); err != nil {
			t.Fatal(err)
		}
		// JSON lists every row; --show-current only changes text and markdown.
		if strings.Contains(plain.String(), "stable") != (format == "json") || !strings.Contains(shown.String(), "stable") {
			t.Error(format, "current visibility")
		}
		if strings.Contains(plain.String(), "owned") != (format == "json") || !strings.Contains(shown.String(), "parent org.example:parent") {
			t.Error(format, "managed visibility or owner")
		}
		if format != "json" && !strings.Contains(shown.String(), "Managed") {
			t.Error(format, "missing managed group")
		}
		if strings.Contains(plain.String(), "\x1b") || strings.Contains(shown.String(), "\x1b") != (format == "" || format == "text") {
			t.Error(format, "color")
		}
	}
}

func TestMarkdownEscaping(t *testing.T) {
	r := example()
	r.Results[2].Reason = "unknown|scope\nnext"
	var b bytes.Buffer
	if err := Write(&b, r, "markdown", Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `unknown\|scope`) || strings.Contains(b.String(), "scope\nnext") {
		t.Error(b.String())
	}
}

type brokenWriter struct{}

var errWrite = errors.New("write failed")

func (brokenWriter) Write(p []byte) (int, error) { return 0, errWrite }

func TestWriteErrors(t *testing.T) {
	for _, format := range []string{"text", "markdown", "json"} {
		if err := Write(brokenWriter{}, example(), format, Options{}); !errors.Is(err, errWrite) {
			t.Error(format, err)
		}
	}
	if err := Write(&bytes.Buffer{}, example(), "toml", Options{}); err == nil {
		t.Error("accepted unknown format")
	}
}

func TestJSONRedactsRepositoryCredentials(t *testing.T) {
	r := example()
	repo := model.Repository{ID: "https://reader:private-id@repo.example/maven", URL: "https://reader:private-pass@repo.example/maven?token=private-token"}
	r.Project.Modules = []model.Module{{Name: "app", Repositories: []model.Repository{repo}, PluginRepositories: []model.Repository{repo}}}
	var b bytes.Buffer
	if err := Write(&b, r, "json", Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "private-") || !strings.Contains(b.String(), "repo.example/maven") {
		t.Error("repository secrets in report")
	}
	if r.Project.Modules[0].Repositories[0] != repo {
		t.Error("mutated input")
	}
	// A password with an unencoded / or @, which net/url reads as part of
	// the host or path, and a URL net/url rejects.
	for raw, want := range map[string]string{
		"https://reader:12/private-a@repo.example/maven":      `"url": "https://repo.example/maven"`,
		"https://reader:pr/ivate-b@repo.example/maven":        `"url": "https://repo.example/maven"`,
		"https://reader:p@ss/private-c@repo.example:8443/m2/": `"url": "https://repo.example:8443/m2/"`,
		"https://reader:private-d@repo.example:port/maven":    `"url": "[invalid repository URL]"`,
		"mailto:private-e@example.com":                        `"url": "[invalid repository URL]"`,
		"https://repo.example/m2/;jsessionid=private-f":       `"url": "https://repo.example/m2/;jsessionid=***"`,
	} {
		r.Project.Modules[0].Repositories = []model.Repository{{URL: raw}}
		var b bytes.Buffer
		if err := Write(&b, r, "json", Options{}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "private-") || !strings.Contains(b.String(), want) {
			t.Errorf("%s:\n%s", raw, b.String())
		}
	}
}

func TestCollapseUsesPhysicalCoordinateAndResults(t *testing.T) {
	base := example().Results[0]
	repeat := base
	repeat.Dependency.Scope = "test"
	otherArtifact := base
	otherArtifact.Dependency.Artifact = "cats-core_3"
	otherVersion := base
	otherVersion.Dependency.Version = "2.8.0"
	otherUpdate := base
	otherUpdate.Latest = "3.0.0"
	otherUpdate.Major = "3.0.0"
	otherPatch := base
	otherPatch.Patch = "2.9.2"
	rows := []check.Result{base, repeat, repeat, otherArtifact, otherVersion, otherUpdate, otherPatch}
	for _, format := range []string{"text", "markdown"} {
		var b bytes.Buffer
		if err := Write(&b, &check.Report{Results: rows}, format, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(b.String(), "org.test:cats-core"); got != 5 {
			t.Errorf("%s: got %d rows, want 5", format, got)
		}
		if strings.Count(b.String(), "compile, test") != 1 || strings.Contains(b.String(), "test, test") {
			t.Error(format, "scopes", b.String())
		}
	}
}

func TestRelocationNote(t *testing.T) {
	row := check.Result{Module: "app", Status: "outdated", Patch: "5.6.16", Major: "7.4.17.Final", Latest: "7.4.17.Final",
		Dependency: model.Dependency{Group: "org.hibernate", Artifact: "hibernate-core", Version: "5.6.15"},
		Relocation: &metadata.Relocation{Group: "org.hibernate.orm", Artifact: "hibernate-core", Version: "7.4.17.Final"}}
	r := &check.Report{Project: &model.Project{}, Results: []check.Result{row}}
	for format, want := range map[string]string{
		"text":     "-> 5.6.16  -      -> 7.4.17.Final (moved to org.hibernate.orm:hibernate-core)",
		"markdown": "| 5.6.16 | | 7.4.17.Final (moved to org.hibernate.orm:hibernate-core) |",
		"json":     `"relocation": {`,
	} {
		var b bytes.Buffer
		if err := Write(&b, r, format, Options{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s: missing %q in\n%s", format, want, b.String())
		}
	}
	row.Relocation.Version = "7.5.0"
	if got := moved(row, row.Major); got != "7.4.17.Final (moved to org.hibernate.orm:hibernate-core:7.5.0)" {
		t.Error(got)
	}
	if got := moved(row, row.Patch); got != "5.6.16" {
		t.Error(got)
	}
}

func TestScalaRequirementNote(t *testing.T) {
	row := check.Result{Module: "app", Status: "outdated", Patch: "4.0.27", Minor: "4.1.6", Latest: "4.1.6",
		Dependency:    model.Dependency{Group: "com.example", Artifact: "core_3", Name: "core", Version: "4.0.15", Kind: model.KindLibrary},
		RequiresScala: map[string][]string{"4.1.6": {"3.9.0"}}}
	r := &check.Report{Project: &model.Project{Tool: "sbt", ToolVersion: "1.13.2"}, Results: []check.Result{row}}
	for format, want := range map[string]string{
		"text":     "4.0.15   -> 4.0.27  -> 4.1.6 (needs Scala 3.9.0)  -\n",
		"markdown": "| 4.0.15 | 4.0.27 | 4.1.6 (needs Scala 3.9.0) | | outdated |",
		"json":     "\"requiresScala\": {\n        \"4.1.6\": [\n          \"3.9.0\"\n        ]\n      }",
	} {
		var b bytes.Buffer
		if err := Write(&b, r, format, Options{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s: missing %q in\n%s", format, want, b.String())
		}
	}
	row.RequiresScala["4.1.6"] = []string{"2.13.18", "3.9.0"}
	row.RequiresMaven = map[string]string{"4.1.6": "3.9.0"}
	if got := offered(row, row.Minor); got != "4.1.6 (needs Maven 3.9.0) (needs Scala 2.13.18, 3.9.0)" {
		t.Error(got)
	}
	if got := offered(row, row.Patch); got != "4.0.27" {
		t.Error(got)
	}
}

func TestMavenRequirementNote(t *testing.T) {
	row := check.Result{Module: "app", Status: "outdated", Patch: "3.11.1", Minor: "3.15.0", Major: "4.0.0", Latest: "4.0.0",
		Dependency:    model.Dependency{Group: "org.apache.maven.plugins", Artifact: "maven-compiler-plugin", Version: "3.11.0", Kind: model.KindPlugin, Scope: "build"},
		RequiresMaven: map[string]string{"3.15.0": "3.9.0", "4.0.0": "4.0.0-rc-6"}}
	scoped := row
	scoped.Dependency.Scope = "pluginManagement"
	r := &check.Report{Project: &model.Project{Tool: "maven", ToolVersion: "3.8.8"}, Results: []check.Result{row, scoped}}
	for format, want := range map[string]string{
		"text":     "3.11.0   -> 3.11.1  -> 3.15.0 (needs Maven 3.9.0)  -> 4.0.0 (needs Maven 4.0.0-rc-6)\n",
		"markdown": "| plugin | 3.11.0 | 3.11.1 | 3.15.0 (needs Maven 3.9.0) | 4.0.0 (needs Maven 4.0.0-rc-6) | outdated |",
		"json":     "\"requiresMaven\": {\n        \"3.15.0\": \"3.9.0\",\n        \"4.0.0\": \"4.0.0-rc-6\"\n      }",
	} {
		var b bytes.Buffer
		if err := Write(&b, r, format, Options{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s: missing %q in\n%s", format, want, b.String())
		}
		// Rows that differ only in scope still merge.
		if format != "json" && strings.Count(b.String(), "maven-compiler-plugin") != 1 {
			t.Errorf("%s: rows not merged:\n%s", format, b.String())
		}
	}
	row.Relocation = &metadata.Relocation{Group: "org.example", Artifact: "compiler", Version: "4.0.0"}
	if got := offered(row, row.Major); got != "4.0.0 (moved to org.example:compiler) (needs Maven 4.0.0-rc-6)" {
		t.Error(got)
	}
	if got := offered(row, row.Patch); got != "3.11.1" {
		t.Error(got)
	}
	if got := offered(row, ""); got != "" {
		t.Error(got)
	}
}

// Colour reaches writers that are not files (and terminals outside Windows);
// on Windows a file that is not a console gets no escape codes.
func TestColorDestination(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, example(), "text", Options{Color: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "\x1b[1m") {
		t.Errorf("no colour for a buffer:\n%s", b.String())
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "report.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := Write(f, example(), "text", Options{Color: true}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Contains(string(data), "\x1b["), runtime.GOOS != "windows"; got != want {
		t.Errorf("escape codes in file: %v, want %v", got, want)
	}
}

// Rows that differ only in scope merge when their newest version is
// relocated too, as each row has a relocation of its own; rows moved to
// other coordinates do not.
func TestRelocatedRowsMerge(t *testing.T) {
	mk := func(scope, to string) check.Result {
		return check.Result{Module: "app", Status: "outdated", Major: "2.0", Latest: "2.0",
			Dependency: model.Dependency{Group: "com.example", Artifact: "moved", Version: "1.0", Scope: scope},
			Relocation: &metadata.Relocation{Group: "org.example", Artifact: to, Version: "2.0"}}
	}
	r := &check.Report{Project: &model.Project{}, Results: []check.Result{mk("compile", "newlib"), mk("test", "newlib"), mk("runtime", "other")}}
	for format, want := range map[string]string{
		"text":     "  com.example:moved [compile, test]  1.0      -      -      -> 2.0 (moved to org.example:newlib)\n  com.example:moved [runtime]        1.0      -      -      -> 2.0 (moved to org.example:other)\n",
		"markdown": "| com.example:moved [compile, test] | library | 1.0 | | | 2.0 (moved to org.example:newlib) | outdated |\n| com.example:moved [runtime] |",
	} {
		var b bytes.Buffer
		if err := Write(&b, MarkCoordinates(r), format, Options{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s: missing %q in\n%s", format, want, b.String())
		}
	}
}

func TestFailedRepositories(t *testing.T) {
	mk := func(a, status string) check.Result {
		return check.Result{Module: "app", Dependency: model.Dependency{Group: "org.test", Artifact: a, Version: "1"}, Status: status, FailedRepositories: []string{"private", "backup"}}
	}
	current := mk("current", "current")
	outdated := mk("outdated", "outdated")
	outdated.Minor, outdated.Latest = "1.1", "1.1"
	flavour := mk("flavour", "unchecked")
	flavour.Reason = "newer versions use a different qualifier, e.g. 2-jre"
	compile, test := outdated, outdated
	compile.Dependency.Scope, test.Dependency.Scope = "compile", "test"
	r := &check.Report{Project: &model.Project{}, Results: []check.Result{current, compile, test, flavour}, Errors: []string{}}
	for _, tc := range []struct {
		format string
		want   []string
	}{
		{"text", []string{
			"  org.test:current                   1        -      -       -  (private, backup failed)\n",
			"  org.test:outdated [compile, test]  1        -      -> 1.1  -  (private, backup failed)\n",
			"org.test:flavour  1  newer versions use a different qualifier, e.g. 2-jre (private, backup failed)",
		}},
		{"markdown", []string{
			"| org.test:current | library | 1 | | | | current (private, backup failed) |",
			"| org.test:outdated [compile, test] | library | 1 | | 1.1 | | outdated (private, backup failed) |",
		}},
		{"json", []string{`"failedRepositories": [
        "private",
        "backup"
      ]`}},
	} {
		var b bytes.Buffer
		if err := Write(&b, r, tc.format, Options{ShowCurrent: true}); err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(b.String(), want) {
				t.Errorf("%s: missing %q in\n%s", tc.format, want, b.String())
			}
		}
	}
	// Rows with different failed repositories are not merged.
	other := test
	other.FailedRepositories = nil
	if rows := collapse([]check.Result{compile, other}); len(rows) != 2 {
		t.Errorf("collapse merged rows with different incomplete repositories: %+v", rows)
	}
}

// A row that only some Scala versions of a cross-built module declare names
// them; the same coordinate for other Scala versions stays a separate row.
func TestScalaVersionsLabel(t *testing.T) {
	base := example().Results[0]
	scala3 := base
	scala3.Dependency.Artifact = "cats-core_3"
	scala3.ScalaVersions = []string{"3.3.1"}
	scala2 := base
	scala2.ScalaVersions = []string{"2.13.12", "2.12.18"}
	rows := []check.Result{base, scala3, scala2}
	for format, want := range map[string][]string{
		"text": {
			"  org.test:cats-core [compile]                           2.9.0",
			"  org.test:cats-core [compile] (Scala 3.3.1)             2.9.0",
			"  org.test:cats-core [compile] (Scala 2.13.12, 2.12.18)  2.9.0",
		},
		"markdown": {
			"| org.test:cats-core [compile] | library |",
			"| org.test:cats-core [compile] (Scala 3.3.1) | library |",
			"| org.test:cats-core [compile] (Scala 2.13.12, 2.12.18) | library |",
		},
		"json": {`"scalaVersions": [`, `"3.3.1"`},
	} {
		var b bytes.Buffer
		if err := Write(&b, &check.Report{Results: rows}, format, Options{}); err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%s: no %q in\n%s", format, w, b.String())
			}
		}
	}
}

func TestMissingIsItsOwnStatus(t *testing.T) {
	mk := func(a, status, reason string) check.Result {
		return check.Result{Module: "app", Dependency: model.Dependency{Group: "org.test", Artifact: a, Version: "1"}, Status: status, Reason: reason}
	}
	r := &check.Report{Results: []check.Result{
		mk("gone", "missing", "missing from declared repositories"),
		mk("dynamic", "unchecked", "dynamic version"),
		mk("other", "missing", "org.test:other_3 is missing from declared repositories"),
	}}
	cases := map[string]string{
		"text": `app
  Unchecked
  org.test:dynamic  1  dynamic version

  Missing
  org.test:gone   1  missing from declared repositories
  org.test:other  1  org.test:other_3 is missing from declared repositories

0 outdated, 0 current, 1 unchecked, 2 missing
`,
		"markdown": `## app

| Dependency | Kind | Current | Patch | Minor | Major | Status |
| --- | --- | --- | --- | --- | --- | --- |
| org.test:gone | library | 1 | | | | missing: missing from declared repositories |
| org.test:dynamic | library | 1 | | | | unchecked: dynamic version |
| org.test:other | library | 1 | | | | missing: org.test:other_3 is missing from declared repositories |

0 outdated, 0 current, 1 unchecked, 2 missing
`,
	}
	for format, want := range cases {
		var b bytes.Buffer
		if err := Write(&b, r, format, Options{}); err != nil {
			t.Fatal(err)
		}
		if b.String() != want {
			t.Errorf("%s:\n%s\nwant:\n%s", format, b.String(), want)
		}
	}
	var b bytes.Buffer
	if err := Write(&b, r, "json", Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"unchecked": 1,
    "missing": 2,`) {
		t.Errorf("json summary:\n%s", b.String())
	}
}

// project.warnings and errors are always lists in the JSON report, even
// where the model leaves warnings out.
func TestJSONListsAlwaysPresent(t *testing.T) {
	for _, warnings := range [][]string{nil, {}, {"w"}} {
		r := &check.Report{Project: &model.Project{SchemaVersion: 1, Tool: "sbt", Modules: []model.Module{}, Warnings: warnings}}
		var b bytes.Buffer
		if err := Write(&b, r, "json", Options{}); err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Project map[string]any `json:"project"`
			Results []any          `json:"results"`
			Errors  []string       `json:"errors"`
		}
		if err := json.Unmarshal(b.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		got, ok := doc.Project["warnings"].([]any)
		if !ok || len(got) != len(warnings) || doc.Errors == nil || doc.Results == nil {
			t.Errorf("warnings %v:\n%s", warnings, b.String())
		}
	}
}
