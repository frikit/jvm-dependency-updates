package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// repoServer serves maven-metadata.xml for a few coordinates.
func repoServer(t *testing.T) *httptest.Server {
	versions := map[string][]string{
		"/org/typelevel/cats-core_2.13/maven-metadata.xml": {"2.9.0", "2.9.1", "2.10.0", "3.0.0-RC1"},
		"/com/google/guava/guava/maven-metadata.xml":       {"32.0.0-jre", "32.0.1-android", "32.0.1-jre", "33.0.0-jre"},
		"/org/slf4j/slf4j-api/maven-metadata.xml":          {"1.7.36"},
		"/broken/lib/maven-metadata.xml":                   nil,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken/lib/maven-metadata.xml" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		vs, ok := versions[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "<metadata><versioning><versions>")
		for _, v := range vs {
			fmt.Fprintf(w, "<version>%s</version>", v)
		}
		fmt.Fprint(w, "</versions></versioning></metadata>")
	}))
	t.Cleanup(s.Close)
	return s
}

func writeModel(t *testing.T, repoURL string, extra string) string {
	t.Helper()
	m := `{"schemaVersion":1,"tool":"test","modules":[{"name":"core",
	  "repositories":[{"id":"local","url":"` + repoURL + `/"}],
	  "dependencies":[
	    {"group":"org.typelevel","artifact":"cats-core_2.13","name":"cats-core","version":"2.9.0"},
	    {"group":"com.google.guava","artifact":"guava","version":"32.0.0-jre"},
	    {"group":"org.slf4j","artifact":"slf4j-api","version":"1.7.36"}` + extra + `]}]}`
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckModelText(t *testing.T) {
	s := repoServer(t)
	path := writeModel(t, s.URL, "")
	var out, errOut bytes.Buffer
	code := run([]string{"check", "--model", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{"org.typelevel:cats-core", "2.9.1", "2.10.0", "33.0.0-jre"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"3.0.0-RC1", "android"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("output must not offer %q:\n%s", unwanted, text)
		}
	}
}

func TestExitCodes(t *testing.T) {
	s := repoServer(t)
	clean := writeModel(t, s.URL, "")
	broken := writeModel(t, s.URL, `,{"group":"broken","artifact":"lib","version":"1.0"}`)
	absent := writeModel(t, s.URL, `,{"group":"org.example","artifact":"absent","version":"1.0"}`)
	unchecked := writeModel(t, s.URL, `,{"group":"org.example","artifact":"local","version":"1.0","uncheckedReason":"project dependency"}`)
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"--model", clean}, 0},
		{[]string{"--model", clean, "--strict"}, 0},
		{[]string{"--model", clean, "--fail-on-updates"}, 1},
		{[]string{"--model", broken}, 0},
		{[]string{"--model", broken, "--strict"}, 3},
		{[]string{"--model", broken, "--strict", "--fail-on-updates"}, 3},
		{[]string{"--model", absent, "--strict"}, 3},
		{[]string{"--model", absent, "--fail-on-updates"}, 1},
		{[]string{"--model", unchecked, "--strict"}, 3},
		{[]string{"--model", clean, "--include", "org.slf4j:*", "--fail-on-updates"}, 0},
		{[]string{"--model", clean, "--include", "org.slf4j:*", "--strict"}, 0},
		{[]string{"--model", filepath.Join(t.TempDir(), "missing.json")}, 2},
		{[]string{"--model", filepath.Join(t.TempDir(), "missing.json"), "--strict", "--fail-on-updates"}, 2},
		{[]string{"--model", broken, "--strict", "--fail-on-updates", "--format", "xml"}, 2},
		{[]string{"--model", broken, "--strict", "--include", "["}, 2},
		{[]string{t.TempDir()}, 2}, // no build found
		{[]string{"--no-such-flag"}, 2},
	}
	for _, c := range cases {
		var out, errOut bytes.Buffer
		if got := run(c.args, &out, &errOut); got != c.want {
			t.Errorf("%v: exit %d, want %d\n%s%s", c.args, got, c.want, out.String(), errOut.String())
		}
	}
}

// Bad --format, --include and --exclude values fail before anything is
// exported or looked up.
func TestFlagValuesCheckedUpFront(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	model := writeModel(t, s.URL, "")
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--format", "xml"}, `unknown report format "xml"`},
		{[]string{"--format", "JSON"}, `unknown report format "JSON"`},
		{[]string{"--include", "["}, `--include: invalid coordinate filter "["`},
		{[]string{"--include", "org.slf4j:*,["}, `--include: invalid coordinate filter "["`},
		{[]string{"--exclude", "org.example:[a-"}, `--exclude: invalid coordinate filter "org.example:[a-"`},
		{[]string{"--exclude", `org\`}, `--exclude: invalid coordinate filter`},
	}
	for _, c := range cases {
		// With a model, and with a build directory that would otherwise be
		// exported (an empty folder: nothing to detect).
		for _, target := range [][]string{{"--model", model}, {t.TempDir()}} {
			args := append(append([]string{}, target...), c.args...)
			var out, errOut bytes.Buffer
			code := run(args, &out, &errOut)
			if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), c.want) || strings.Contains(errOut.String(), "no supported build") {
				t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), errOut.String())
			}
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d repository requests", n)
	}
}

func TestJSONFormat(t *testing.T) {
	s := repoServer(t)
	path := writeModel(t, s.URL, "")
	var out, errOut bytes.Buffer
	if code := run([]string{"--model", path, "--format", "json"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
}

func TestFlagsAfterDirectory(t *testing.T) {
	var out, errOut bytes.Buffer
	dir := t.TempDir()
	if code := run([]string{dir, "--tool", "nope"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), `unknown tool "nope"`) {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

func TestNoSupportedBuild(t *testing.T) {
	var out, errOut bytes.Buffer
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	code := run([]string{dir}, &out, &errOut)
	if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "no supported build found") || !strings.Contains(errOut.String(), "deps.edn") || !strings.Contains(errOut.String(), "nothing was checked") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

// Without a build in the directory, the error lists the builds in its
// subdirectories, a bounded number of levels down.
func TestNoSupportedBuildListsSubdirectories(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{
		"gradlew", "app/settings.gradle.kts", "app/lib/pom.xml", "services/api/pom.xml", "x/y/z/build.sbt",
		"x/y/z/w/pom.xml", ".hidden/pom.xml", "node_modules/m/pom.xml", "target/pom.xml", "build/pom.xml",
		"docs/notes.md", "scripts/run.java",
	} {
		path := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		content := ""
		if strings.HasSuffix(f, ".java") {
			content = "//DEPS org.slf4j:slf4j-api:2.0.0\n"
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errOut bytes.Buffer
	if code := run([]string{dir}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	want := "builds in subdirectories:\n" +
		"  " + filepath.Join(dir, "app") + " (gradle)\n" +
		"  " + filepath.Join(dir, "services", "api") + " (maven)\n" +
		"  " + filepath.Join(dir, "x", "y", "z") + " (sbt)\n" +
		"run jvmup in the build root or pass its directory"
	if !strings.Contains(errOut.String(), want) {
		t.Fatalf("stderr %q, want it to contain %q", errOut.String(), want)
	}

	many := t.TempDir()
	for i := range belowShown + 2 {
		path := filepath.Join(many, fmt.Sprintf("b%02d", i), "pom.xml")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := subdirectoryBuilds(many)
	if !strings.HasSuffix(got, filepath.Join(many, "b09")+" (maven)\n  and 2 more\n") || strings.Contains(got, "b10") {
		t.Errorf("many builds: %q", got)
	}
	if got := subdirectoryBuilds(t.TempDir()); got != "" {
		t.Errorf("empty directory: %q", got)
	}
}

func TestToolWithoutItsBuild(t *testing.T) {
	for _, tool := range []string{"sbt", "mill", "gradle", "maven", "clojure"} {
		var out, errOut bytes.Buffer
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code := run([]string{"--tool", tool, dir}, &out, &errOut)
		if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "no "+tool+" build found") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tool, code, out.String(), errOut.String())
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: the folder was changed: %v", tool, entries)
		}
	}
}

func TestBuildFilesMatchExtractors(t *testing.T) {
	if len(buildFiles) != len(extractors) {
		t.Fatalf("%d build file entries for %d extractors", len(buildFiles), len(extractors))
	}
	for i, e := range extractors {
		if buildFiles[i].tool != e.Name() {
			t.Errorf("entry %d is %q, extractor is %q", i, buildFiles[i].tool, e.Name())
		}
	}
}

// Each warning is shown once: in the report for text and markdown, on stderr
// for JSON (which also has it in project.warnings) and for export.
func TestWarningsOnce(t *testing.T) {
	s := repoServer(t)
	path := filepath.Join(t.TempDir(), "model.json")
	m := `{"schemaVersion":1,"tool":"test","warnings":["build.mill: something odd"],"modules":[{"name":"core",
	  "repositories":[{"id":"local","url":"` + s.URL + `/"}],
	  "dependencies":[{"group":"org.slf4j","artifact":"slf4j-api","version":"1.7.36"}]}]}`
	if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	const warning = "build.mill: something odd"
	cases := []struct {
		args           []string
		stdout, stderr int
	}{
		{[]string{"--model", path}, 1, 0},
		{[]string{"--model", path, "--format", "text"}, 1, 0},
		{[]string{"--model", path, "--format", "markdown"}, 1, 0},
		{[]string{"--model", path, "--format", "json"}, 1, 1}, // stdout: project.warnings
		{[]string{"export", "--model", path}, 1, 1},           // stdout: the model's warnings
	}
	for _, c := range cases {
		var out, errOut bytes.Buffer
		if code := run(c.args, &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d: %s", c.args, code, errOut.String())
		}
		if got := strings.Count(out.String(), warning); got != c.stdout {
			t.Errorf("%v: warning %d times on stdout, want %d:\n%s", c.args, got, c.stdout, out.String())
		}
		if got := strings.Count(errOut.String(), warning); got != c.stderr {
			t.Errorf("%v: warning %d times on stderr, want %d:\n%s", c.args, got, c.stderr, errOut.String())
		}
	}
}

// jvmup export rejects the flags that only change the check and the report,
// before reading anything.
func TestExportRejectsCheckFlags(t *testing.T) {
	path := writeModel(t, "http://repo.invalid", "")
	cases := [][]string{
		{"--format", "json"},
		{"--format", "markdown"},
		{"--include", "org.slf4j:*"},
		{"--exclude", "org.slf4j:*"},
		{"--fail-on-updates"},
		{"--strict"},
		{"--show-current"},
		{"--pre-release"},
		{"--concurrency", "4"},
		{"--timeout", "5s"},
		{"--no-color"},
		{"--strict=false"}, // set, even to its default
	}
	for _, flags := range cases {
		for _, args := range [][]string{
			append([]string{"export", "--model", path}, flags...),
			append(append([]string{"export"}, flags...), t.TempDir()),
		} {
			var out, errOut bytes.Buffer
			code := run(args, &out, &errOut)
			name, _, _ := strings.Cut(flags[0], "=")
			if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "export does not take "+name) || strings.Contains(errOut.String(), "no supported build") {
				t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), errOut.String())
			}
		}
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"export", "--strict", "--format", "json", "--model", path}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "--format, --strict") {
		t.Errorf("several flags: exit %d, stderr %q", code, errOut.String())
	}
	// The flags export uses are accepted.
	for _, args := range [][]string{
		{"export", "--model", path},
		{"export", "--model", path, "-v", "--command", "sbt"},
		{"export", "-v", "--model", path},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"schemaVersion": 1`) {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut.String())
		}
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"-help"}, {"check", "--help"}, {"export", "-h"}, {".", "--help"}, {"help", "export"}} {
		var out, errOut bytes.Buffer
		code := run(args, &out, &errOut)
		if code != 0 || !strings.Contains(out.String(), "Usage:") || !strings.Contains(out.String(), "-fail-on-updates") || errOut.Len() != 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), errOut.String())
		}
	}
	// A bad flag prints the error on stderr, and how to get the usage.
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-such-flag"}, &out, &errOut); code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "no-such-flag") || !strings.Contains(errOut.String(), "jvmup --help") || strings.Contains(errOut.String(), "Usage:") {
		t.Errorf("bad flag: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

// check --model has no Maven run behind it: the global settings of a
// Maven model come from the installation --command names (#44).
func TestCheckMavenModelCommand(t *testing.T) {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "MAVEN_ARGS", "MAVEN_OPTS"} {
		t.Setenv(k, "")
	}
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("PATH", t.TempDir())
	s := repoServer(t)
	mvnHome, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for name, text := range map[string]string{
		"bin/mvn": "#!/bin/sh\n",
		// The mirror stands in for a repository that does not answer.
		"conf/settings.xml": `<settings><mirrors><mirror><id>m</id><mirrorOf>*</mirrorOf><url>` + s.URL + `/</url></mirror></mirrors></settings>`,
	} {
		path := filepath.Join(mvnHome, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := `{"schemaVersion":1,"tool":"maven","root":"` + filepath.ToSlash(t.TempDir()) + `","modules":[{"name":"core",
	  "repositories":[{"id":"down","url":"http://127.0.0.1:1/"}],
	  "dependencies":[{"group":"org.slf4j","artifact":"slf4j-api","version":"1.7.36"}]}]}`
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"the installation --command names", []string{"--command", filepath.Join(mvnHome, "bin", "mvn")}, 0},
		{"no --command: no global settings here", nil, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(append([]string{"check", "--model", path, "--format", "json", "--strict"}, tc.args...), &out, &errOut)
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s %s", code, tc.code, errOut.String(), out.String())
			}
		})
	}
}

// A model keeps the Bazel resolver and the Pants coursier version, which
// decide how coursier's credentials go and the lookups retry: jvmup export
// writes them, and check --model passes them to the lookups; a model
// without them leaves both unknown (#44).
func TestModelSelectorsReachLookups(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "model.json")
	if err := os.WriteFile(file, []byte(`{"schemaVersion":1,"tool":"bazel","bazelResolver":"maven","coursierVersion":"2.1.24","rulesJvmExternal":"6.7","modules":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := readModel(file)
	if err != nil {
		t.Fatal(err)
	}
	if o := lookupOptions(p, 1, time.Second); o.BazelResolver != "maven" || o.CoursierVersion != "2.1.24" || o.RulesJVMExternal != "6.7" {
		t.Errorf("options %+v", o)
	}
	// JeKa's dependency engine, which decides how the lookups retry (#153).
	if o := lookupOptions(&model.Project{Tool: "jeka", ToolVersion: "0.11.73", JekaEngine: "ivy"}, 1, time.Second); o.JekaEngine != "ivy" || o.ToolVersion != "0.11.73" {
		t.Errorf("JeKa options %+v", o)
	}
	data, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(data), `"bazelResolver":"maven"`) || !strings.Contains(string(data), `"coursierVersion":"2.1.24"`) ||
		!strings.Contains(string(data), `"rulesJvmExternal":"6.7"`) {
		t.Errorf("export %s %v", data, err)
	}
	data, _ = json.Marshal(&model.Project{SchemaVersion: 1, Tool: "bazel"})
	if strings.Contains(string(data), "bazelResolver") || strings.Contains(string(data), "coursierVersion") {
		t.Errorf("unknown selectors written: %s", data)
	}
}

// A Bazel lock file that Bazel refuses with --lockfile_mode=error stops
// the check of a saved model as it stops jvmup check: jvmup export writes
// the stop, and check --model reports it once, leaves every row unchecked,
// BOM-managed ones too, and looks nothing up (#90).
func TestBazelLockStopInSavedModel(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	for _, name := range []string{"USE_BAZEL_FALLBACK_VERSION", "BAZELRC", "NETRC", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy",
		"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	// Bazel 8.4 reads lock files of schema 18 only.
	t.Setenv("USE_BAZEL_VERSION", "8.4.2")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	for name, text := range map[string]string{
		"MODULE.bazel": `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["com.example:lib", "com.example:other:1.0"], boms = ["com.example:bom:1.0"], repositories = ["` + srv.URL + `/m2"])
`,
		"MODULE.bazel.lock": `{"lockFileVersion": 28}`,
		".bazelrc":          "common --lockfile_mode=error\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const stop = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel."
	var exported, errOut bytes.Buffer
	if code := run([]string{"export", dir}, &exported, &errOut); code != 0 {
		t.Fatalf("export: exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(exported.String(), `"stop": "`+stop) {
		t.Fatalf("the model has no stop: %s", exported.String())
	}
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, exported.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// The saved model's check, as jvmup check of the build itself.
	for _, args := range [][]string{{"--model", path}, {dir}} {
		var out bytes.Buffer
		errOut.Reset()
		if code := run(append([]string{"check", "--format", "json", "--strict"}, args...), &out, &errOut); code != 3 {
			t.Fatalf("check %q: exit %d, want 3: %s %s", args, code, errOut.String(), out.String())
		}
		var report struct {
			Errors  []string `json:"errors"`
			Results []struct {
				Dependency struct {
					ManagedBy string `json:"managedBy"`
				} `json:"dependency"`
				Status, Reason string
			} `json:"results"`
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Errors) != 1 || !strings.HasPrefix(report.Errors[0], stop) {
			t.Errorf("check %q: errors %q", args, report.Errors)
		}
		if len(report.Results) != 3 {
			t.Errorf("check %q: results %+v", args, report.Results)
		}
		for _, r := range report.Results {
			if r.Status != "unchecked" || !strings.HasPrefix(r.Reason, stop) || r.Dependency.ManagedBy != "" {
				t.Errorf("check %q: result %+v", args, r)
			}
		}
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// After a Bazelisk stop jvmup export still checks the lock file, for a
// Bazel version not known, so a saved model checked once the stop is gone
// stops at it; while Bazelisk stops, its stop comes first, after the
// fallback warning it logs before it (#106).
func TestBazeliskStopAndLockInSavedModel(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	for _, name := range []string{"USE_BAZEL_VERSION", "BAZELRC", "NETRC", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy",
		"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	t.Setenv("USE_BAZEL_FALLBACK_VERSION", "warn:https://user:Secr3tPw106@repo.example/bazel")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	for name, text := range map[string]string{
		"MODULE.bazel": `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["com.example:lib:1.0"], repositories = ["` + srv.URL + `/m2"])
`,
		"MODULE.bazel.lock": `{"lockFileVersion": 28}`,
		".bazelrc":          "common --lockfile_mode=error\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const bazelisk = `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "https://repo.example/bazel", could not parse version with more than one slash`
	const warning = `Bazelisk: used fallback version "https://repo.example/bazel" (USE_BAZEL_FALLBACK_VERSION=warn:...)`
	const lock = "jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema, and the Bazel version was not known " +
		"when the model was exported (" + bazelisk + "); export it again"
	var exported, errOut bytes.Buffer
	if code := run([]string{"export", dir}, &exported, &errOut); code != 0 {
		t.Fatalf("export: exit %d: %s", code, errOut.String())
	}
	var m model.Project
	if err := json.Unmarshal(exported.Bytes(), &m); err != nil || m.Stop != lock {
		t.Fatalf("model stop %q, want %q (%v)", m.Stop, lock, err)
	}
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, exported.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(stop string, warnings []string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		errOut.Reset()
		if code := run(append([]string{"check", "--format", "json", "--strict"}, args...), &out, &errOut); code != 3 {
			t.Fatalf("check %q: exit %d, want 3: %s %s", args, code, errOut.String(), out.String())
		}
		if strings.Contains(out.String(), "Secr3tPw106") {
			t.Errorf("check %q: the password in %s", args, out.String())
		}
		var report struct {
			Project struct {
				Warnings []string `json:"warnings"`
			} `json:"project"`
			Errors  []string `json:"errors"`
			Results []struct{ Status, Reason string }
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Errors) != 1 || !strings.HasPrefix(report.Errors[0], stop) {
			t.Errorf("check %q: errors %q, want %q", args, report.Errors, stop)
		}
		if len(report.Results) != 1 || report.Results[0].Status != "unchecked" || !strings.HasPrefix(report.Results[0].Reason, stop) {
			t.Errorf("check %q: results %+v", args, report.Results)
		}
		if !slices.Equal(report.Project.Warnings, warnings) {
			t.Errorf("check %q: warnings %q, want %q", args, report.Project.Warnings, warnings)
		}
	}
	// While Bazelisk stops: its stop and warning, once each.
	check(bazelisk, []string{warning}, dir)
	check(bazelisk, []string{warning}, "--model", path)
	// Once it runs a Bazel, of the lock file's schema or another: the lock
	// file's stop the model keeps.
	t.Setenv("USE_BAZEL_FALLBACK_VERSION", "")
	for _, v := range []string{"9.3.3", "8.4.2"} {
		t.Setenv("USE_BAZEL_VERSION", v)
		check(lock, []string{}, "--model", path)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// Bazel reads the .bazelrc files before the lock file: their stop comes
// before the lock file's that a model or a check keeps (#118).
func TestBazelrcStopBeforeLockStop(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	for _, name := range []string{"USE_BAZEL_FALLBACK_VERSION", "BAZELRC", "NETRC", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy",
		"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	t.Setenv("USE_BAZEL_VERSION", "9.3.3")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	for name, text := range map[string]string{
		"MODULE.bazel": `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["com.example:lib:1.0"], repositories = ["` + srv.URL + `/m2"])
`,
		"MODULE.bazel.lock": `{"lockFileVersion": 13}`,
		".bazelrc":          "common --lockfile_mode=error\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const lock = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel."
	var exported, errOut bytes.Buffer
	if code := run([]string{"export", dir}, &exported, &errOut); code != 0 {
		t.Fatalf("export: exit %d: %s", code, errOut.String())
	}
	var m model.Project
	if err := json.Unmarshal(exported.Bytes(), &m); err != nil || !strings.HasPrefix(m.Stop, lock) {
		t.Fatalf("model stop %q, want %q (%v)", m.Stop, lock, err)
	}
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, exported.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(stop string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		errOut.Reset()
		if code := run(append([]string{"check", "--format", "json", "--strict"}, args...), &out, &errOut); code != 3 {
			t.Fatalf("check %q: exit %d, want 3: %s %s", args, code, errOut.String(), out.String())
		}
		var report struct {
			Errors  []string `json:"errors"`
			Results []struct{ Status, Reason string }
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Errors) != 1 || !strings.HasPrefix(report.Errors[0], stop) {
			t.Errorf("check %q: errors %q, want %q", args, report.Errors, stop)
		}
		if len(report.Results) != 1 || report.Results[0].Status != "unchecked" || !strings.HasPrefix(report.Results[0].Reason, stop) {
			t.Errorf("check %q: results %+v", args, report.Results)
		}
	}
	check(lock, dir)
	check(lock, "--model", path)
	// A BAZELRC file Bazel 9 cannot read stops its client first.
	t.Setenv("BAZELRC", "missing.bazelrc")
	rc := "Bazel stops: Unable to read .bazelrc file '" + filepath.Join(dir, "missing.bazelrc") + "' (BAZELRC)"
	check(rc, dir)
	check(rc, "--model", path)
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// The secrets registered before a Maven build runs are those of the
// settings that --command's Maven reads (#44).
func TestSecretsBuild(t *testing.T) {
	if b := secretsBuild("maven", "/opt/bin/mvn-corp"); b == nil || b.MavenCommand != "/opt/bin/mvn-corp" {
		t.Errorf("maven: %+v", b)
	}
	if b := secretsBuild("maven", ""); b != nil {
		t.Errorf("no command: %+v", b)
	}
	if b := secretsBuild("gradle", "./gradlew"); b != nil {
		t.Errorf("gradle: %+v", b)
	}
}

// A saved model whose repository lost the credential parameters of its
// URL: what it lacks is unchecked, unless jvmup has other credentials for
// it, such as JVMUP_REPO_<ID>_*, which may let the lookup succeed; then it
// is missing (#52).
func TestCheckModelQueryCredentialsElsewhere(t *testing.T) {
	// No credentials or proxies of the machine's own.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{"COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "XDG_CONFIG_HOME", "LOCALAPPDATA", "NETRC",
		"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(k, "")
	}
	s := repoServer(t)
	m := `{"schemaVersion":1,"tool":"test","modules":[{"name":"core",
	  "repositories":[{"id":"qc-52","url":"` + s.URL + `/","queryCredentials":"access_token"}],
	  "dependencies":[{"group":"com.example","artifact":"absent","version":"1.0"}]}]}`
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	status := func() (string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		run([]string{"check", "--model", path, "--format", "json"}, &out, &errOut)
		var doc struct {
			Results []struct{ Status, Reason string }
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Results) != 1 {
			t.Fatalf("%v: %s %s", err, out.String(), errOut.String())
		}
		return doc.Results[0].Status, doc.Results[0].Reason
	}
	if st, why := status(); st != "unchecked" || !strings.Contains(why, "without the credential parameters") {
		t.Errorf("without other credentials: %s (%s)", st, why)
	}
	t.Setenv("JVMUP_REPO_QC_52_USERNAME", "deployer")
	t.Setenv("JVMUP_REPO_QC_52_PASSWORD", "env-pass-52")
	if st, why := status(); st != "missing" {
		t.Errorf("with JVMUP_REPO_QC_52_*: %s (%s)", st, why)
	}
	// A tool that resolves with coursier holds its entries back until the
	// repository asks, and sends one for a realm only to a challenge for
	// that realm: a repository that answers 404 without asking gets an
	// entry without a realm, which makes what it lacks missing, but not an
	// entry for a realm, which leaves it unchecked (#53).
	t.Setenv("JVMUP_REPO_QC_52_USERNAME", "")
	t.Setenv("JVMUP_REPO_QC_52_PASSWORD", "")
	os.Unsetenv("JVMUP_REPO_QC_52_USERNAME")
	os.Unsetenv("JVMUP_REPO_QC_52_PASSWORD")
	if err := os.WriteFile(path, []byte(strings.Replace(m, `"tool":"test"`, `"tool":"mill"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ entry, want, why string }{
		{s.URL + " deployer:cs-pass-53", "missing", ""},
		{s.URL + "(Corp) deployer:cs-pass-53", "unchecked", "repository lookup failed"},
	} {
		t.Setenv("COURSIER_CREDENTIALS", tc.entry)
		if st, why := status(); st != tc.want || !strings.Contains(why, tc.why) {
			t.Errorf("coursier entry %q: %s (%s)", strings.TrimPrefix(tc.entry, s.URL), st, why)
		}
	}
}

// The warning about a Java before 17 comes from the export and travels in
// the model: jvmup check --model shows it once, wherever it runs, and does
// not judge a model by the JDK of this machine (#222).
func TestOldJavaWarningInSavedModel(t *testing.T) {
	const warning = "jvmup supports Java 17 and later"
	repo := newFakeRepo(t, repoFiles(meta("org.apache.maven", "apache-maven", "3.9.16")))
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML("", mirrorXML("all", "*", repo.URL+"/"))})
	dir, jdk := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(jdk, "release"), []byte("JAVA_VERSION=\"11.0.33.1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte("<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version></project>"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A Maven wrapper that names its version: jvmup reads the Java version
	// from JAVA_HOME. The script fails, so the POM file is read.
	for name, content := range map[string]string{"mvnw": "#!/bin/sh\nexit 1\n", "mvnw.cmd": "@exit /b 1\r\n",
		".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.9.16/apache-maven-3.9.16-bin.zip\n"} {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MAVEN_SKIP_RC", "true")
	t.Setenv("JAVA_HOME", jdk)
	exported := cli(t, "export", dir)
	if got := strings.Count(exported.stdout, warning); got != 1 {
		t.Fatalf("export: warning %d times:\n%s%s", got, exported.stdout, exported.stderr)
	}
	without := strings.ReplaceAll(exported.stdout, warning, "another warning")
	for _, home := range []string{jdk, t.TempDir()} {
		t.Setenv("JAVA_HOME", home)
		for model, want := range map[string]int{exported.stdout: 1, without: 0} {
			saved := filepath.Join(t.TempDir(), "model.json")
			if err := os.WriteFile(saved, []byte(model), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{"text", "json"} {
				if got := strings.Count(cli(t, "check", "--model", saved, "--format", format).stdout, warning); got != want {
					t.Errorf("check --model, %s: warning %d times, want %d", format, got, want)
				}
			}
		}
	}
}
