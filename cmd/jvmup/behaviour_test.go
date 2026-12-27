package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Behaviour of the jvmup command as docs/usage.md, docs/compatibility.md,
// docs/version-rules.md and docs/repositories-and-credentials.md describe
// it, through run() with --model files and local repositories.

// fakeRepo serves files by path; paths under /fail/ answer HTTP 500, the
// rest 404. It records the paths asked for.
type fakeRepo struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newFakeRepo(t *testing.T, files map[string]string) *fakeRepo {
	t.Helper()
	r := &fakeRepo{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.asked = append(r.asked, req.URL.Path)
		r.mu.Unlock()
		if strings.HasPrefix(req.URL.Path, "/fail/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		body, ok := files[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *fakeRepo) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
}

// versions is the maven-metadata.xml path and body of group:artifact.
func versions(group, artifact string, vs ...string) (string, string) {
	var b strings.Builder
	b.WriteString("<metadata><versioning><versions>")
	for _, v := range vs {
		fmt.Fprintf(&b, "<version>%s</version>", v)
	}
	b.WriteString("</versions></versioning></metadata>")
	return "/" + strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/maven-metadata.xml", b.String()
}

func repoFiles(entries ...[2]string) map[string]string {
	files := map[string]string{}
	for _, e := range entries {
		files[e[0]] = e[1]
	}
	return files
}

func meta(group, artifact string, vs ...string) [2]string {
	p, body := versions(group, artifact, vs...)
	return [2]string{p, body}
}

// pom is the path and body of a POM.
func pom(group, artifact, version, body string) [2]string {
	return [2]string{"/" + strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + artifact + "-" + version + ".pom",
		"<project>" + body + "</project>"}
}

// writeJSON writes v as a model file and returns its path.
func writeJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type obj = map[string]any

func dep(group, artifact, version string, extra ...string) obj {
	d := obj{"group": group, "artifact": artifact, "version": version}
	for i := 0; i+1 < len(extra); i += 2 {
		d[extra[i]] = extra[i+1]
	}
	return d
}

func repoOf(id, url string) obj { return obj{"id": id, "url": url} }

func modelOf(modules ...obj) obj {
	return obj{"schemaVersion": 1, "tool": "test", "modules": modules}
}

func moduleOf(name string, repos []obj, deps ...obj) obj {
	m := obj{"name": name, "dependencies": deps}
	if repos != nil {
		m["repositories"] = repos
	}
	return m
}

type cliResult struct {
	code           int
	stdout, stderr string
}

func cli(t *testing.T, args ...string) cliResult {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return cliResult{code, out.String(), errOut.String()}
}

type jsonRow struct {
	Module     string `json:"module"`
	Dependency struct {
		Group, Artifact, Name, Version, Kind string
	} `json:"dependency"`
	Status             string              `json:"status"`
	Reason             string              `json:"reason"`
	Patch              string              `json:"patch"`
	Minor              string              `json:"minor"`
	Major              string              `json:"major"`
	Latest             string              `json:"latest"`
	RepositoryID       string              `json:"repositoryId"`
	FailedRepositories []string            `json:"failedRepositories"`
	ScalaVersions      []string            `json:"scalaVersions"`
	CrossArtifacts     []string            `json:"crossArtifacts"`
	RequiresMaven      map[string]string   `json:"requiresMaven"`
	RequiresScala      map[string][]string `json:"requiresScala"`
	Relocation         *struct {
		Group, Artifact, Version string
	} `json:"relocation"`
}

type jsonReport struct {
	SchemaVersion int `json:"schemaVersion"`
	Project       struct {
		Warnings []string `json:"warnings"`
	} `json:"project"`
	Results []jsonRow      `json:"results"`
	Errors  []string       `json:"errors"`
	Summary map[string]int `json:"summary"`
}

// checkJSON runs a check with --format json and decodes the report.
func checkJSON(t *testing.T, args ...string) jsonReport {
	t.Helper()
	r := cli(t, append(append([]string{"check"}, args...), "--format", "json")...)
	if r.code != 0 {
		t.Fatalf("%v: exit %d\n%s%s", args, r.code, r.stdout, r.stderr)
	}
	var rep jsonReport
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatalf("%v\n%s", err, r.stdout)
	}
	return rep
}

func (r jsonReport) row(t *testing.T, artifact string) jsonRow {
	t.Helper()
	for _, row := range r.Results {
		if row.Dependency.Artifact == artifact {
			return row
		}
	}
	t.Fatalf("no row for %s in %+v", artifact, r.Results)
	return jsonRow{}
}

// statusModel has one row of each status and of each unchecked reason the
// core gives without a lookup.
func statusModel(t *testing.T) (string, *fakeRepo) {
	t.Helper()
	repo := newFakeRepo(t, repoFiles(
		meta("org.ex", "lib", "1.0", "1.0.1", "1.1", "2.0"),
		meta("org.ex", "stable", "3.0"),
		meta("org.ex", "informational", "1.0"),
	))
	repos := []obj{repoOf("local", repo.URL+"/")}
	path := writeJSON(t, modelOf(
		moduleOf("app", repos,
			dep("org.ex", "lib", "1.0"),
			dep("org.ex", "stable", "3.0", "scope", "test"),
			dep("org.ex", "owned", "1.0", "managedBy", "bom org.ex:bom"),
			dep("org.ex", "informational", "1.0", "managedBy", "bombastic"),
			dep("org.ex", "absent", "1.0"),
			dep("org.ex", "dynamic", "1.+"),
			dep("org.ex", "local", "1.0", "uncheckedReason", "project dependency"),
			dep("org.ex", "unversioned", ""),
		),
		moduleOf("tools", nil, dep("org.ex", "norepo", "1.0", "kind", "plugin")),
	))
	return path, repo
}

// Every status, the reason of each undecided row, the summary counts and
// the default kind, in the JSON report; and that only rows that need a
// lookup are looked up.
func TestStatusesAndSummary(t *testing.T) {
	e2eHome(t, nil)
	path, repo := statusModel(t)
	rep := checkJSON(t, "--model", path)
	want := map[string][2]string{
		"lib":           {"outdated", ""},
		"stable":        {"current", ""},
		"owned":         {"managed", ""},
		"informational": {"current", ""},
		"absent":        {"missing", "missing from declared repositories"},
		"dynamic":       {"unchecked", "dynamic version"},
		"local":         {"unchecked", "project dependency"},
		"unversioned":   {"unchecked", "no version declared"},
		"norepo":        {"unchecked", "no repositories declared"},
	}
	if len(rep.Results) != len(want) {
		t.Fatalf("%d rows, want %d: %+v", len(rep.Results), len(want), rep.Results)
	}
	for artifact, w := range want {
		row := rep.row(t, artifact)
		if row.Status != w[0] || row.Reason != w[1] {
			t.Errorf("%s: status %q reason %q, want %q %q", artifact, row.Status, row.Reason, w[0], w[1])
		}
		wantKind := "library"
		if artifact == "norepo" {
			wantKind = "plugin"
		}
		if row.Dependency.Kind != wantKind {
			t.Errorf("%s: kind %q, want %q", artifact, row.Dependency.Kind, wantKind)
		}
	}
	lib := rep.row(t, "lib")
	if lib.Patch != "1.0.1" || lib.Minor != "1.1" || lib.Major != "2.0" || lib.Latest != "2.0" || lib.RepositoryID != "local" {
		t.Errorf("lib: %+v", lib)
	}
	if got := rep.Summary; !reflect.DeepEqual(got, map[string]int{"outdated": 1, "current": 2, "unchecked": 4, "missing": 1, "managed": 1, "errors": 0}) {
		t.Errorf("summary %v", got)
	}
	if rep.SchemaVersion != 1 || rep.Errors == nil || rep.Project.Warnings == nil {
		t.Errorf("report %+v", rep)
	}
	asked := repo.requests()
	for _, skipped := range []string{"owned", "dynamic", "local", "unversioned", "norepo"} {
		for _, p := range asked {
			if strings.Contains(p, "/"+skipped+"/") {
				t.Errorf("%s was looked up: %s", skipped, p)
			}
		}
	}
}

// JSON lists every row whatever --show-current says; text and markdown list
// current and managed rows only with it, and count them either way.
func TestShowCurrent(t *testing.T) {
	e2eHome(t, nil)
	path, _ := statusModel(t)
	for _, tc := range []struct {
		format, summary string
	}{
		{"text", "1 outdated, 2 current, 4 unchecked, 1 missing, 1 managed\n"},
		{"markdown", "1 outdated, 2 current, 4 unchecked, 1 missing, 1 managed\n"},
		{"json", `"current": 2,`},
	} {
		plain := cli(t, "--model", path, "--format", tc.format)
		shown := cli(t, "--model", path, "--format", tc.format, "--show-current")
		if plain.code != 0 || shown.code != 0 {
			t.Fatalf("%s: exit %d/%d\n%s%s", tc.format, plain.code, shown.code, plain.stderr, shown.stderr)
		}
		for _, out := range []string{plain.stdout, shown.stdout} {
			if !strings.Contains(out, tc.summary) || strings.Contains(out, "\x1b[") {
				t.Errorf("%s: summary or colour:\n%s", tc.format, out)
			}
		}
		for _, hidden := range []string{"org.ex:stable", "org.ex:owned", "org.ex:informational", "bom org.ex:bom"} {
			if got, want := strings.Contains(plain.stdout, hidden), tc.format == "json"; got != want && !(tc.format == "json" && strings.HasPrefix(hidden, "org.ex:")) {
				t.Errorf("%s without --show-current: %s shown %v", tc.format, hidden, got)
			}
			if tc.format != "json" && !strings.Contains(shown.stdout, hidden) {
				t.Errorf("%s with --show-current: no %s\n%s", tc.format, hidden, shown.stdout)
			}
		}
		if tc.format == "json" && plain.stdout != shown.stdout {
			t.Error("JSON changes with --show-current")
		}
	}
	text := cli(t, "--model", path, "--show-current").stdout
	for _, want := range []string{"  Managed\n", "  Unchecked\n", "  Missing\n", "tools\n  Unchecked\n  org.ex:norepo", "org.ex:stable [test]"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

// Exit codes and their precedence: 2 over 3 over 1, for every combination
// of --fail-on-updates and --strict.
func TestExitCodePrecedence(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(
		meta("org.ex", "old", "1.0", "2.0"),
		meta("org.ex", "new", "2.0"),
	))
	good := []obj{repoOf("good", repo.URL+"/")}
	withFailing := []obj{repoOf("good", repo.URL+"/"), repoOf("flaky", repo.URL+"/fail/")}
	models := map[string]string{
		"clean":      writeJSON(t, modelOf(moduleOf("m", good, dep("org.ex", "new", "2.0")))),
		"updates":    writeJSON(t, modelOf(moduleOf("m", good, dep("org.ex", "old", "1.0")))),
		"missing":    writeJSON(t, modelOf(moduleOf("m", good, dep("org.ex", "new", "2.0"), dep("org.ex", "gone", "1")))),
		"unchecked":  writeJSON(t, modelOf(moduleOf("m", good, dep("org.ex", "new", "2.0"), dep("org.ex", "dyn", "latest.release")))),
		"failedRepo": writeJSON(t, modelOf(moduleOf("m", withFailing, dep("org.ex", "new", "2.0")))),
		"both":       writeJSON(t, modelOf(moduleOf("m", good, dep("org.ex", "old", "1.0"), dep("org.ex", "gone", "1")))),
		"bothFailed": writeJSON(t, modelOf(moduleOf("m", withFailing, dep("org.ex", "old", "1.0")))),
	}
	outdated := map[string]bool{"updates": true, "both": true, "bothFailed": true}
	incomplete := map[string]bool{"missing": true, "unchecked": true, "failedRepo": true, "both": true, "bothFailed": true}
	for name, path := range models {
		for _, flags := range [][]string{nil, {"--fail-on-updates"}, {"--strict"}, {"--strict", "--fail-on-updates"}} {
			want := 0
			switch {
			case slices.Contains(flags, "--strict") && incomplete[name]:
				want = 3
			case slices.Contains(flags, "--fail-on-updates") && outdated[name]:
				want = 1
			}
			for _, format := range []string{"text", "json", "markdown"} {
				args := append([]string{"--model", path, "--format", format}, flags...)
				if r := cli(t, args...); r.code != want {
					t.Errorf("%s %v: exit %d, want %d\n%s%s", name, args, r.code, want, r.stdout, r.stderr)
				}
			}
			// An error wins over both.
			for _, bad := range [][]string{{"--format", "yaml"}, {"--include", "[x"}, {"--timeout", "soon"}, {"--concurrency", "many"}} {
				args := append(append([]string{"--model", path}, flags...), bad...)
				if r := cli(t, args...); r.code != 2 || r.stdout != "" {
					t.Errorf("%s %v: exit %d, want 2\n%s", name, args, r.code, r.stdout)
				}
			}
		}
	}
}

// failedRepositories and repositoryId name repositories by ID, else host;
// one error line per repository and failure counts the stale results.
func TestFailedRepositoriesAndRepositoryID(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(
		meta("org.ex", "lib", "1.0", "1.1"),
		meta("org.ex", "other", "1.0"),
		meta("org.ex", "both", "1.0"),
	))
	unnamed := repo.URL
	path := writeJSON(t, modelOf(moduleOf("m",
		[]obj{repoOf("flaky", repo.URL+"/fail/"), repoOf("good", repo.URL+"/"), {"url": unnamed + "/"}},
		dep("org.ex", "lib", "1.0"),
		dep("org.ex", "other", "1.0"),
	)))
	rep := checkJSON(t, "--model", path)
	lib, other := rep.row(t, "lib"), rep.row(t, "other")
	if lib.Status != "outdated" || lib.RepositoryID != "good" || !reflect.DeepEqual(lib.FailedRepositories, []string{"flaky"}) {
		t.Errorf("lib: %+v", lib)
	}
	// The current version is listed by the first repository that answered.
	if other.Status != "current" || other.RepositoryID != "good" || !reflect.DeepEqual(other.FailedRepositories, []string{"flaky"}) {
		t.Errorf("other: %+v", other)
	}
	if len(rep.Errors) != 1 || !strings.HasPrefix(rep.Errors[0], "flaky: ") || !strings.Contains(rep.Errors[0], "2 lookups, e.g. org.ex:lib; 2 results may be stale") {
		t.Errorf("errors %q", rep.Errors)
	}
	if rep.Summary["errors"] != 1 {
		t.Errorf("summary %v", rep.Summary)
	}
	text := cli(t, "--model", path, "--show-current")
	if text.code != 0 || !strings.Contains(text.stdout, "(flaky failed)") || !strings.Contains(text.stdout, "Error: flaky: ") || !strings.HasSuffix(text.stdout, ", 1 error\n") {
		t.Errorf("text:\n%s", text.stdout)
	}
	// A repository without an ID is named by its host, without the port;
	// it supplies the newest version here.
	path = writeJSON(t, modelOf(moduleOf("m", []obj{{"url": unnamed + "/"}, repoOf("good", repo.URL+"/")}, dep("org.ex", "lib", "1.0"))))
	if got := checkJSON(t, "--model", path).row(t, "lib"); got.RepositoryID != "127.0.0.1" {
		t.Errorf("unnamed repository: %+v", got)
	}
	// Every repository failed: unchecked, no repositoryId, no failedRepositories.
	path = writeJSON(t, modelOf(moduleOf("m", []obj{repoOf("flaky", repo.URL+"/fail/")}, dep("org.ex", "lib", "1.0"))))
	if got := checkJSON(t, "--model", path).row(t, "lib"); got.Status != "unchecked" || got.Reason != "repository lookup failed" || got.RepositoryID != "" || got.FailedRepositories != nil {
		t.Errorf("all failed: %+v", got)
	}
}

// --include and --exclude: globs on group:artifact or the reported
// group:name, repeatable or comma-separated; excluded rows are not reported
// or looked up.
func TestIncludeExclude(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(
		meta("org.typelevel", "cats-core_2.13", "2.9.0"),
		meta("org.typelevel", "cats-effect_2.13", "3.5.0"),
		meta("com.google.guava", "guava", "33.0.0-jre"),
		meta("org.slf4j", "slf4j-api", "2.0.9"),
	))
	path := writeJSON(t, modelOf(moduleOf("m", []obj{repoOf("r", repo.URL+"/")},
		dep("org.typelevel", "cats-core_2.13", "2.9.0", "name", "cats-core"),
		dep("org.typelevel", "cats-effect_2.13", "3.5.0", "name", "cats-effect"),
		dep("com.google.guava", "guava", "33.0.0-jre"),
		dep("org.slf4j", "slf4j-api", "2.0.9"),
	)))
	for _, tc := range []struct {
		flags []string
		want  []string
	}{
		{nil, []string{"cats-core_2.13", "cats-effect_2.13", "guava", "slf4j-api"}},
		{[]string{"--include", "org.typelevel:*"}, []string{"cats-core_2.13", "cats-effect_2.13"}},
		{[]string{"--include", "org.typelevel:cats-core"}, []string{"cats-core_2.13"}},        // the reported name
		{[]string{"--include", "org.typelevel:cats-core_2.13"}, []string{"cats-core_2.13"}},   // the physical artifact
		{[]string{"--include", "org.typelevel:cats-core_2.1?"}, []string{"cats-core_2.13"}},   // ?
		{[]string{"--include", "org.typelevel:cats-[a-d]*"}, []string{"cats-core_2.13"}},      // classes
		{[]string{"--include", "org.slf4j:*,com.google.*:*"}, []string{"guava", "slf4j-api"}}, // comma-separated
		{[]string{"--include", "org.slf4j:*", "--include", " , "}, []string{"slf4j-api"}},     // empty items dropped
		{[]string{"--include", "org.slf4j:*", "--include", "*:guava"}, []string{"guava", "slf4j-api"}},
		{[]string{"--exclude", "org.typelevel:cats-effect"}, []string{"cats-core_2.13", "guava", "slf4j-api"}},
		{[]string{"--exclude", "*:*_2.13,org.slf4j:*"}, []string{"guava"}},
		{[]string{"--include", "org.typelevel:*", "--exclude", "*:cats-core*"}, []string{"cats-effect_2.13"}},
		{[]string{"--include", "nothing:*"}, nil},
		{[]string{"--include", "org.typelevel"}, nil}, // a group alone matches nothing
	} {
		rep := checkJSON(t, append([]string{"--model", path}, tc.flags...)...)
		var got []string
		for _, r := range rep.Results {
			got = append(got, r.Dependency.Artifact)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: rows %q, want %q", tc.flags, got, tc.want)
		}
	}
	before := len(repo.requests())
	checkJSON(t, "--model", path, "--exclude", "*:*")
	if n := len(repo.requests()) - before; n != 0 {
		t.Errorf("%d lookups for excluded rows", n)
	}
}

// Pre-releases are offered to a stable version only with --pre-release; a
// pre-release is offered later pre-releases and its release; flavours stay.
func TestPreReleases(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(
		meta("org.ex", "lib", "2.0.0", "2.0.1-SNAPSHOT", "2.1.0-RC1", "3.0.0-M1", "3.0.0-alpha2"),
		meta("org.ex", "rc", "2.1.0-RC1", "2.1.0-RC2", "2.1.0"),
		meta("com.google.guava", "guava", "32.0.0-jre", "32.0.1-android", "33.0.0-android"),
	))
	path := writeJSON(t, modelOf(moduleOf("m", []obj{repoOf("r", repo.URL+"/")},
		dep("org.ex", "lib", "2.0.0"),
		dep("org.ex", "rc", "2.1.0-RC1"),
		dep("com.google.guava", "guava", "32.0.0-jre"),
	)))
	stable := checkJSON(t, "--model", path)
	if r := stable.row(t, "lib"); r.Status != "current" || r.Latest != "" {
		t.Errorf("lib without --pre-release: %+v", r)
	}
	if r := stable.row(t, "rc"); r.Status != "outdated" || r.Patch != "2.1.0" || r.Latest != "2.1.0" {
		t.Errorf("rc: %+v", r)
	}
	if r := stable.row(t, "guava"); r.Status != "unchecked" || r.Reason != "newer versions use a different qualifier, e.g. 33.0.0-android" {
		t.Errorf("guava: %+v", r)
	}
	pre := checkJSON(t, "--model", path, "--pre-release")
	if r := pre.row(t, "lib"); r.Status != "outdated" || r.Patch != "2.0.1-SNAPSHOT" || r.Minor != "2.1.0-RC1" || r.Major != "3.0.0-M1" {
		t.Errorf("lib with --pre-release: %+v", r)
	}
}

// managedBy is managed only when one of the owner words stands alone at
// its start; other values are informational and the version is checked.
func TestManagedByWholeWord(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, nil)
	cases := map[string]bool{
		"parent org.ex:parent":          true,
		"dependencyManagement":          true,
		"pluginManagement":              true,
		"bom org.ex:bom":                true,
		"bom":                           true,
		"platform(project(:versions))":  true,
		"platform:org.ex:bom":           true,
		"bombastic":                     false,
		"parentheses":                   false,
		"platforms":                     false,
		"bom-x":                         false,
		"bom_x":                         false,
		"bom.x":                         false,
		"bom2":                          false,
		"property lib.version":          false,
		"Parent org.ex:parent":          false, // case-sensitive, as exporters write it
		" bom org.ex:bom":               false, // the word must start the value
		"imported bom org.ex:bom":       false,
		"pluginManagement of org.ex:pm": true,
	}
	var deps []obj
	var owners []string
	for owner := range cases {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	for i, owner := range owners {
		deps = append(deps, dep("org.ex", fmt.Sprintf("a%02d", i), "1.0", "managedBy", owner))
	}
	rep := checkJSON(t, "--model", writeJSON(t, modelOf(moduleOf("m", []obj{repoOf("r", repo.URL+"/")}, deps...))))
	for i, owner := range owners {
		row := rep.row(t, fmt.Sprintf("a%02d", i))
		if got := row.Status == "managed"; got != cases[owner] {
			t.Errorf("managedBy %q: status %s", owner, row.Status)
		}
	}
}

// uncheckedReason and content rules decide what is looked up, and export
// --model writes them back. The 0.6 names "unchecked" and a content rule's
// "module" are refused with exit 2, not ignored.
func TestModelFieldNames(t *testing.T) {
	e2eHome(t, nil)
	only := newFakeRepo(t, repoFiles(meta("org.ex", "special", "1.0", "1.1")))
	rest := newFakeRepo(t, repoFiles(meta("org.ex", "special", "1.0", "9.0"), meta("org.ex", "plain", "1.0")))
	path := writeJSON(t, modelOf(moduleOf("m", []obj{
		{"id": "only", "url": only.URL + "/", "content": obj{"include": []obj{{"group": "org.ex", "artifact": "special"}}}},
		{"id": "rest", "url": rest.URL + "/", "content": obj{"exclude": []obj{{"group": "org.ex", "artifact": "spec.*", "match": "regex"}}}},
	},
		dep("org.ex", "special", "1.0"),
		dep("org.ex", "plain", "1.0"),
		dep("org.ex", "local", "1.0", "uncheckedReason", "project dependency"),
	)))
	rep := checkJSON(t, "--model", path)
	if r := rep.row(t, "special"); r.Latest != "1.1" || r.RepositoryID != "only" {
		t.Errorf("special: %+v", r)
	}
	if r := rep.row(t, "plain"); r.Status != "current" || r.RepositoryID != "rest" {
		t.Errorf("plain: %+v", r)
	}
	if r := rep.row(t, "local"); r.Status != "unchecked" || r.Reason != "project dependency" {
		t.Errorf("local: %+v", r)
	}
	for _, p := range only.requests() {
		if strings.Contains(p, "plain") {
			t.Errorf("plain looked up in only: %s", p)
		}
	}
	for _, p := range rest.requests() {
		if strings.Contains(p, "special") {
			t.Errorf("special looked up in rest: %s", p)
		}
	}
	exported := cli(t, "export", "--model", path)
	if exported.code != 0 || strings.Contains(exported.stdout, `"unchecked"`) || strings.Contains(exported.stdout, `"module"`) ||
		!strings.Contains(exported.stdout, `"uncheckedReason": "project dependency"`) || !strings.Contains(exported.stdout, `"artifact": "special"`) {
		t.Errorf("export: exit %d\n%s%s", exported.code, exported.stdout, exported.stderr)
	}
	for old, msg := range map[string]string{
		"unchecked": `the model field "unchecked" was renamed "uncheckedReason" in jvmup 0.7.0`,
		"module":    `the model field "module" was renamed "artifact" in jvmup 0.7.0`,
	} {
		var m obj
		if old == "unchecked" {
			m = modelOf(moduleOf("m", nil, dep("org.ex", "local", "1.0", "unchecked", "project dependency")))
		} else {
			m = modelOf(moduleOf("m", []obj{{"id": "only", "url": only.URL + "/", "content": obj{"include": []obj{{"group": "org.ex", "module": "special"}}}}}, dep("org.ex", "special", "1.0")))
		}
		for _, args := range [][]string{{"--model"}, {"export", "--model"}} {
			r := cli(t, append(args, writeJSON(t, m))...)
			if r.code != 2 || !strings.Contains(r.stderr, msg) {
				t.Errorf("%s %v: exit %d, stderr %q", old, args, r.code, r.stderr)
			}
		}
	}
}

// A session in a repository URL's path stays in the exported model, which
// the lookups need, and is masked in the report and its messages (#293).
func TestSessionInRepositoryPath(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, nil)
	path := writeJSON(t, modelOf(moduleOf("m", []obj{{"id": "corp", "url": repo.URL + "/fail/m2;jsessionid=s3ss-1"}}, dep("org.ex", "a", "1.0"))))
	exported := cli(t, "export", "--model", path)
	if exported.code != 0 || !strings.Contains(exported.stdout, "/m2;jsessionid=s3ss-1") {
		t.Fatalf("export: exit %d\n%s%s", exported.code, exported.stdout, exported.stderr)
	}
	model := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(model, []byte(exported.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	r := cli(t, "--format", "json", "--model", model)
	if out := r.stdout + r.stderr; strings.Contains(out, "s3ss-1") || !strings.Contains(out, "/m2;jsessionid=***") {
		t.Errorf("report: %s", out)
	}
	if asked := repo.requests(); len(asked) == 0 || !strings.Contains(asked[0], "/m2;jsessionid=s3ss-1/") {
		t.Errorf("asked %q", asked)
	}
}

// Relocations of the newest version and the Maven a plugin update needs.
func TestRelocationAndRequiresMaven(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(
		meta("org.hibernate", "hibernate-core", "5.6.15.Final", "5.6.16.Final", "7.4.17.Final"),
		pom("org.hibernate", "hibernate-core", "7.4.17.Final", "<distributionManagement><relocation><groupId>org.hibernate.orm</groupId></relocation></distributionManagement>"),
		pom("org.hibernate", "hibernate-core", "5.6.16.Final", ""),
		meta("org.apache.maven.plugins", "maven-x-plugin", "1.0", "1.0.1", "1.1"),
		pom("org.apache.maven.plugins", "maven-x-plugin", "1.0.1", "<prerequisites><maven>3.6.3</maven></prerequisites>"),
		pom("org.apache.maven.plugins", "maven-x-plugin", "1.1", "<prerequisites><maven>3.9.0</maven></prerequisites>"),
	))
	write := func(tool, toolVersion string) string {
		m := modelOf(moduleOf("m", []obj{repoOf("r", repo.URL+"/")},
			dep("org.hibernate", "hibernate-core", "5.6.15.Final"),
			dep("org.apache.maven.plugins", "maven-x-plugin", "1.0", "kind", "plugin"),
		))
		m["tool"], m["toolVersion"] = tool, toolVersion
		return writeJSON(t, m)
	}
	maven := write("maven", "3.8.8")
	rep := checkJSON(t, "--model", maven)
	h := rep.row(t, "hibernate-core")
	if h.Relocation == nil || h.Relocation.Group != "org.hibernate.orm" || h.Relocation.Artifact != "hibernate-core" || h.Relocation.Version != "7.4.17.Final" {
		t.Errorf("hibernate: %+v", h)
	}
	if p := rep.row(t, "maven-x-plugin"); !reflect.DeepEqual(p.RequiresMaven, map[string]string{"1.1": "3.9.0"}) || p.Relocation != nil {
		t.Errorf("plugin: %+v", p)
	}
	for format, want := range map[string][]string{
		"text":     {"-> 7.4.17.Final (moved to org.hibernate.orm:hibernate-core)", "-> 1.0.1  -> 1.1 (needs Maven 3.9.0)"},
		"markdown": {"| 7.4.17.Final (moved to org.hibernate.orm:hibernate-core) |", "| 1.0.1 | 1.1 (needs Maven 3.9.0) |"},
	} {
		out := cli(t, "--model", maven, "--format", format).stdout
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s lacks %q:\n%s", format, w, out)
			}
		}
	}
	// Not labelled when the build's Maven is new enough, unknown, or not
	// Maven at all.
	for _, path := range []string{write("maven", "3.9.6"), write("maven", ""), write("gradle", "3.8.8")} {
		if p := checkJSON(t, "--model", path).row(t, "maven-x-plugin"); p.RequiresMaven != nil {
			t.Errorf("%s: %+v", path, p)
		}
	}
}

// Library updates built with a newer Scala than the build's can use.
func TestRequiresScala(t *testing.T) {
	e2eHome(t, nil)
	scala := func(lib, v string) string {
		return "<dependencies><dependency><groupId>org.scala-lang</groupId><artifactId>" + lib +
			"</artifactId><version>" + v + "</version></dependency></dependencies>"
	}
	repo := newFakeRepo(t, repoFiles(
		meta("com.example", "core_3", "4.0.15", "4.0.27", "4.1.6"),
		pom("com.example", "core_3", "4.0.27", scala("scala3-library_3", "3.3.8")),
		pom("com.example", "core_3", "4.1.6", scala("scala3-library_3", "3.9.0")),
	))
	write := func(toolVersion, scalaVersion string) string {
		mod := moduleOf("m", []obj{repoOf("r", repo.URL+"/")}, dep("com.example", "core_3", "4.0.15", "name", "core"))
		mod["scalaVersion"] = scalaVersion
		m := modelOf(mod)
		m["tool"], m["toolVersion"] = "sbt", toolVersion
		return writeJSON(t, m)
	}
	path := write("1.13.2", "3.3.7")
	if r := checkJSON(t, "--model", path).row(t, "core_3"); !reflect.DeepEqual(r.RequiresScala, map[string][]string{"4.1.6": {"3.9.0"}}) || r.Patch != "4.0.27" {
		t.Errorf("sbt 1: %+v", r)
	}
	for format, want := range map[string]string{
		"text":     "-> 4.0.27  -> 4.1.6 (needs Scala 3.9.0)",
		"markdown": "| 4.0.27 | 4.1.6 (needs Scala 3.9.0) |",
	} {
		if out := cli(t, "--model", path, "--format", format).stdout; !strings.Contains(out, want) {
			t.Errorf("%s lacks %q:\n%s", format, want, out)
		}
	}
	// sbt 2.1 also refuses a later patch of scala3-library.
	if r := checkJSON(t, "--model", write("2.1.3", "3.3.7")).row(t, "core_3"); !reflect.DeepEqual(r.RequiresScala, map[string][]string{"4.0.27": {"3.3.8"}, "4.1.6": {"3.9.0"}}) {
		t.Errorf("sbt 2: %+v", r)
	}
	if r := checkJSON(t, "--model", write("1.13.2", "3.9.0")).row(t, "core_3"); r.RequiresScala != nil {
		t.Errorf("Scala 3.9: %+v", r)
	}
}

// A cross-built module's rows: one per declaration, offered only versions
// published for every Scala version, labelled with the Scala versions that
// declare it when not all do.
func TestCrossBuilds(t *testing.T) {
	e2eHome(t, nil)
	for _, tc := range []struct {
		name       string
		cats3      []string
		status     string
		latest     string
		reasonPart string
	}{
		{"published for both", []string{"2.9.0", "2.10.0"}, "outdated", "2.10.0", ""},
		{"only for 2.13", []string{"2.9.0"}, "unchecked", "", "2.10.0 is not published as org.typelevel:cats-core_3"},
		{"cross artifact missing", nil, "missing", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := repoFiles(
				meta("org.typelevel", "cats-core_2.13", "2.9.0", "2.10.0"),
				meta("org.scala-lang", "scala-library", "2.13.12", "2.13.16", "3.0.0"),
				meta("org.scala-lang", "scala3-library_3", "3.3.1"),
			)
			if tc.cats3 != nil {
				p, body := versions("org.typelevel", "cats-core_3", tc.cats3...)
				files[p] = body
			}
			repo := newFakeRepo(t, files)
			path := writeJSON(t, modelOf(obj{
				"name": "core", "scalaVersion": "2.13.12", "scalaBinaryVersion": "2.13",
				"repositories": []obj{repoOf("r", repo.URL+"/")},
				"dependencies": []obj{
					dep("org.scala-lang", "scala-library", "2.13.12", "kind", "language"),
					dep("org.typelevel", "cats-core_2.13", "2.9.0", "name", "cats-core"),
				},
				"crossBuilds": []obj{{"scalaVersion": "3.3.1", "scalaBinaryVersion": "3", "dependencies": []obj{
					dep("org.scala-lang", "scala3-library_3", "3.3.1", "name", "scala3-library", "kind", "language"),
					dep("org.typelevel", "cats-core_3", "2.9.0", "name", "cats-core"),
				}}},
			}))
			rep := checkJSON(t, "--model", path)
			if len(rep.Results) != 3 {
				t.Fatalf("rows %+v", rep.Results)
			}
			cats := rep.row(t, "cats-core_2.13")
			if cats.Status != tc.status || cats.Latest != tc.latest || !strings.Contains(cats.Reason, tc.reasonPart) ||
				!reflect.DeepEqual(cats.CrossArtifacts, []string{"org.typelevel:cats-core_3"}) && tc.status != "missing" {
				t.Errorf("cats: %+v", cats)
			}
			if lib := rep.row(t, "scala-library"); lib.Status != "outdated" || lib.Latest != "2.13.16" || !reflect.DeepEqual(lib.ScalaVersions, []string{"2.13.12"}) {
				t.Errorf("scala-library stays on 2.13 and is labelled: %+v", lib)
			}
			if s3 := rep.row(t, "scala3-library_3"); s3.Status != "current" || !reflect.DeepEqual(s3.ScalaVersions, []string{"3.3.1"}) {
				t.Errorf("scala3-library: %+v", s3)
			}
			text := cli(t, "--model", path, "--show-current").stdout
			if !strings.Contains(text, "org.scala-lang:scala3-library (Scala 3.3.1)") || !strings.Contains(text, "org.scala-lang:scala-library (Scala 2.13.12)") {
				t.Errorf("text:\n%s", text)
			}
		})
	}
}

// Model files that cannot be checked: unreadable, not JSON, a newer schema.
// Unknown fields are ignored; stdin is read with "-".
func TestModelInput(t *testing.T) {
	e2eHome(t, nil)
	dir := t.TempDir()
	file := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		path, want string
	}{
		{file("bad.json", "{"), "model " + filepath.Join(dir, "bad.json") + ": unexpected end of JSON input"},
		{file("type.json", `{"modules":{}}`), "cannot unmarshal object"},
		{file("newer.json", `{"schemaVersion":2,"modules":[]}`), "schemaVersion 2 is newer than this jvmup supports (1)"},
		// JSON that is no model would pass as a build without dependencies.
		{file("object.json", `{}`), "object.json is not a model: schemaVersion must be 1"},
		{file("null.json", `null`), "not a model"},
		{file("zero.json", `{"modules":[]}`), "schemaVersion must be 1"},
		{file("negative.json", `{"schemaVersion":-1,"modules":[]}`), "schemaVersion must be 1"},
		{file("nomodules.json", `{"schemaVersion":1,"tool":"x"}`), "not a model: it has no modules"},
		{file("nullmodules.json", `{"schemaVersion":1,"tool":"x","modules":null}`), "not a model: it has no modules"},
		{file("report.json", cli(t, "--model", file("m.json", `{"schemaVersion":1,"tool":"x","modules":[]}`), "--format", "json").stdout), "not a model but a jvmup report"},
		{filepath.Join(dir, "absent.json"), "absent.json"},
		{dir, dir},
	} {
		for _, sub := range []string{"check", "export"} {
			r := cli(t, sub, "--model", tc.path)
			if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, tc.want) {
				t.Errorf("%s %s: exit %d, stderr %q", sub, tc.path, r.code, r.stderr)
			}
		}
	}
	future := file("future.json", `{"schemaVersion":1,"tool":"x","newField":{"a":[1]},"modules":[{"name":"m","futureField":1,
	  "dependencies":[{"group":"g","artifact":"a","version":"1","uncheckedReason":"r","futureDep":true}]}]}`)
	if r := cli(t, "--model", future, "--strict"); r.code != 3 || !strings.Contains(r.stdout, "0 outdated, 0 current, 1 unchecked, 0 missing") {
		t.Errorf("unknown fields: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	// An empty build is a model.
	if r := cli(t, "--model", file("empty.json", `{"schemaVersion":1,"tool":"x","modules":[]}`), "--strict"); r.code != 0 {
		t.Errorf("no modules: exit %d %s", r.code, r.stderr)
	}

	stdin, err := os.Open(future)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	saved := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() { os.Stdin = saved })
	if r := cli(t, "export", "--model", "-"); r.code != 0 || !strings.Contains(r.stdout, `"uncheckedReason": "r"`) || strings.Contains(r.stdout, "futureDep") {
		t.Errorf("stdin: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

func TestVersionCommand(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}} {
		if r := cli(t, args...); r.code != 0 || r.stdout != "jvmup "+versionString()+"\n" || r.stderr != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	saved := version
	version = "1.2.3"
	t.Cleanup(func() { version = saved })
	if r := cli(t, "version"); r.stdout != "jvmup 1.2.3\n" {
		t.Errorf("release build: %q", r.stdout)
	}
	// "version" after other arguments is a directory, not the command.
	if r := cli(t, "check", "version"); r.code != 2 || !strings.Contains(r.stderr, "version: no such directory") {
		t.Errorf("check version: %+v", r)
	}
}

// A directory argument that is none is named as such, a word also with the
// commands, and no list of build files follows.
func TestNoSuchDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "pom.xml")
	if err := os.WriteFile(file, []byte("<project/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ arg, want string }{
		{"update", "jvmup: update: no such directory, and no command (commands: check, export, version, help); nothing was checked\n"},
		{filepath.Join(dir, "absent"), "jvmup: " + filepath.Join(dir, "absent") + ": no such directory; nothing was checked\n"},
		{filepath.Join(file, "x"), "jvmup: " + filepath.Join(file, "x") + ": "},
		{file, "jvmup: " + file + " is not a directory: pass the folder of the build; nothing was checked\n"},
	} {
		for _, args := range [][]string{{tc.arg}, {"export", tc.arg}, {"--tool", "maven", tc.arg}} {
			if r := cli(t, args...); r.code != 2 || r.stdout != "" || !strings.HasPrefix(r.stderr, tc.want) || strings.Count(r.stderr, "\n") != 1 || !strings.HasSuffix(r.stderr, "nothing was checked\n") {
				t.Errorf("%q: %+v", args, r)
			}
		}
	}
	var rep jsonReport
	if r := cli(t, "--format", "json", "update"); r.code != 2 || json.Unmarshal([]byte(r.stdout), &rep) != nil || len(rep.Errors) != 1 || !strings.HasPrefix(rep.Errors[0], "update: no such directory") {
		t.Errorf("json: %+v", r)
	}
}

// A build tool that is not installed gets one line that names --command: it
// printed nothing that could hold a secret.
func TestBuildToolNotFound(t *testing.T) {
	for _, tc := range []struct{ tool, file, content string }{
		{"sbt", "project/build.properties", "sbt.version=1.11.7\n"},
		{"gradle", "settings.gradle", ""},
		{"mill", "build.mill", "//| mill-version: 1.0.6\n"},
	} {
		dir := writeProject(t, map[string]string{tc.file: tc.content})
		e2eHome(t, nil)
		t.Setenv("PATH", t.TempDir())
		want := "jvmup: " + tc.tool + " build: " + tc.tool + " was not found on PATH; install it, or name the executable with --command\n"
		for _, args := range [][]string{{dir}, {"-v", dir}, {"export", dir}} {
			if r := cli(t, args...); r.code != 2 || r.stdout != "" || r.stderr != want {
				t.Errorf("%s %q: %+v", tc.tool, args, r)
			}
		}
		if r := cli(t, "--command", "jvmup-no-such-tool", dir); r.code != 2 || !strings.Contains(r.stderr, "jvmup-no-such-tool was not found on PATH") {
			t.Errorf("%s: %+v", tc.tool, r)
		}
	}
}

// --model says what is checked: a directory or --tool next to it is refused
// rather than ignored.
func TestModelTakesNoBuild(t *testing.T) {
	path := writeJSON(t, modelOf())
	for _, args := range [][]string{{"--model", path, t.TempDir()}, {".", "--model", path}, {"--model", path, "--tool", "sbt"}, {"export", "--model", path, "--tool", "nosuchtool"}} {
		if r := cli(t, args...); r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "--model takes neither a directory nor --tool") {
			t.Errorf("%q: %+v", args, r)
		}
	}
}

// Every --include pattern that matches no dependency is a warning, in the
// report and, for JSON, on stderr; it does not change the exit code.
func TestIncludeMatchesNothing(t *testing.T) {
	path := writeJSON(t, modelOf(moduleOf("m", nil, dep("org.example", "lib", "1", "managedBy", "parent"))))
	warning := func(p string) string { return "--include \"" + p + "\" matches no dependency of the build" }
	for _, tc := range []struct {
		flags []string
		want  []string
	}{
		{[]string{"--include", "lib"}, []string{warning("lib")}},
		{[]string{"--include", "org.example:*,lib", "--include", "org.exmaple:*,lib"}, []string{warning("lib"), warning("org.exmaple:*")}},
		{[]string{"--include", "org.example:*,*:lib", "--exclude", "org.example:lib"}, nil},
		{[]string{"--exclude", "other:*"}, nil},
	} {
		for _, format := range []string{"text", "markdown", "json"} {
			r := cli(t, append([]string{"--model", path, "--strict", "--fail-on-updates", "--format", format}, tc.flags...)...)
			if r.code != 0 {
				t.Errorf("%q %s: exit %d", tc.flags, format, r.code)
			}
			shown := r.stdout
			if format == "json" {
				shown = r.stderr
				var rep jsonReport
				if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil || len(rep.Project.Warnings) != len(tc.want) {
					t.Errorf("%q: %v, warnings %q", tc.flags, err, rep.Project.Warnings)
				}
			} else if r.stderr != "" {
				t.Errorf("%q %s: stderr %q", tc.flags, format, r.stderr)
			}
			if n := strings.Count(shown, "matches no dependency"); n != len(tc.want) {
				t.Errorf("%q %s: %d warnings\n%s", tc.flags, format, n, shown)
			}
			for _, w := range tc.want {
				if format != "markdown" && !strings.Contains(shown, w) {
					t.Errorf("%q %s: no %q in\n%s", tc.flags, format, w, shown)
				}
			}
		}
	}
}

// The usage lists every tool, every flag, the commands and the exit codes.
func TestHelpContent(t *testing.T) {
	r := cli(t, "help")
	if r.code != 0 {
		t.Fatal(r)
	}
	for _, b := range buildFiles {
		if !strings.Contains(r.stdout, "  "+b.tool) || !strings.Contains(r.stdout, b.files) {
			t.Errorf("usage lacks %s (%s)", b.tool, b.files)
		}
	}
	for _, want := range append(append([]string{}, checkOnly...), "tool", "command", "model", "v",
		"jvmup export", "jvmup check --model FILE", "jvmup version", "2 wins over 3, 3 over 1.") {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}

// Directories: at most one, before or after the flags.
func TestPositionalArguments(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "deps.edn"), []byte(`{:deps {org.clojure/clojure {:mvn/version "1.11.1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"export", dir, dir},
		{"export", dir, "-v", "other"},
		{"check", "a", "b", "--strict"},
	} {
		if r := cli(t, args...); r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "expected at most one directory") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	for _, args := range [][]string{
		{"export", dir},
		{"export", "-v", dir},
		{"export", dir, "-v"},
		{"export", dir, "--tool", "clojure"},
		{"export", "--tool=clojure", dir},
	} {
		r := cli(t, args...)
		if r.code != 0 || !strings.Contains(r.stdout, `"tool": "clojure"`) || !strings.Contains(r.stdout, `"artifact": "clojure"`) {
			t.Errorf("%v: %+v", args, r)
		}
	}
	// An extractor error names the tool and exits 2.
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "deps.edn"), []byte(`{:deps`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, "export", bad); r.code != 2 || r.stdout != "" || !strings.HasPrefix(r.stderr, "jvmup: clojure build: ") {
		t.Errorf("bad deps.edn: %+v", r)
	}
	if r := cli(t, "export", "--tool", "Clojure", dir); r.code != 2 || !strings.Contains(r.stderr, `unknown tool "Clojure" (choose from sbt, mill,`) {
		t.Errorf("tool names are case-sensitive: %+v", r)
	}
}

// Writing to a file, which is not a terminal: no progress line, no colour.
func TestOutputToFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "deps.edn"), []byte(`{:deps {org.clojure/clojure {:mvn/version "1.11.1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(filepath.Join(t.TempDir(), "out.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	errFile, err := os.Create(filepath.Join(t.TempDir(), "err.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()
	if code := run([]string{"export", dir}, out, errFile); code != 0 {
		t.Fatalf("exit %d", code)
	}
	data, _ := os.ReadFile(out.Name())
	errs, _ := os.ReadFile(errFile.Name())
	if !strings.Contains(string(data), `"tool": "clojure"`) || len(errs) != 0 {
		t.Errorf("stdout %q, stderr %q", data, errs)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// A report that cannot be written is an error (exit 2), whatever the other
// exit conditions.
func TestReportWriteFails(t *testing.T) {
	e2eHome(t, nil)
	path, _ := statusModel(t)
	for _, format := range []string{"text", "markdown", "json"} {
		var errOut bytes.Buffer
		code := run([]string{"--model", path, "--format", format, "--strict", "--fail-on-updates"}, failingWriter{}, &errOut)
		if code != 2 || !strings.Contains(errOut.String(), "jvmup: disk full") {
			t.Errorf("%s: exit %d, stderr %q", format, code, errOut.String())
		}
	}
	if code := run([]string{"export", "--model", path}, failingWriter{}, &bytes.Buffer{}); code != 2 {
		t.Errorf("export: exit %d", code)
	}
}

// --concurrency and --timeout take any value Go parses; zero or a negative
// concurrency means the default.
func TestConcurrencyAndTimeout(t *testing.T) {
	e2eHome(t, nil)
	path, _ := statusModel(t)
	for _, flags := range [][]string{
		{"--concurrency", "1"},
		{"--concurrency", "0"},
		{"--concurrency", "-3"},
		{"--timeout", "2s"},
		{"--timeout=1m", "--concurrency=64"},
	} {
		rep := checkJSON(t, append([]string{"--model", path}, flags...)...)
		if rep.Summary["outdated"] != 1 || len(rep.Results) != 9 {
			t.Errorf("%v: %+v", flags, rep.Summary)
		}
	}
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{[]string{"--timeout", "5"}, `invalid value "5" for flag -timeout: a duration needs a unit, e.g. 5s`},
		{[]string{"--timeout", "soon"}, "not a duration such as 5s or 1m"},
		{[]string{"--concurrency", "1.5"}, `invalid value "1.5" for flag -concurrency`},
		{[]string{"--timeout"}, "flag needs an argument"},
	} {
		// The error and one more line, not the whole usage text.
		if r := cli(t, append([]string{"--model", path}, tc.flags...)...); r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, tc.want) || strings.Count(r.stderr, "\n") != 2 {
			t.Errorf("%v: %+v", tc.flags, r)
		}
	}
	if r := cli(t, "help"); !strings.Contains(r.stdout, "-timeout duration") || !strings.Contains(r.stdout, "(default 20s)") {
		t.Errorf("usage of --timeout:\n%s", r.stdout)
	}
}

// Values of a build file and of a repository reach text, markdown and stderr
// without their control characters; JSON holds them.
func TestValuesWithControlCharacters(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(meta("com.example", "lib", "1.0.0", "2.0.0-x&#10;&#10;::error::fake&#10;0 outdated")))
	clean := func(name, s string) {
		t.Helper()
		if strings.ContainsAny(s, "\x1b\u202e\r") || strings.Contains(s, "\n::") || strings.Contains(s, "\n0 outdated\n") {
			t.Errorf("%s: %q", name, s)
		}
	}
	path := writeJSON(t, modelOf(moduleOf("::warning::m\x1b[2J", []obj{repoOf("r", repo.URL+"/")},
		dep("com.example", "lib", "1.0.0"), dep("com.example", "esc", "1.0\x1b]0;t\x07\u202e", "uncheckedReason", "r"))))
	for _, format := range []string{"text", "markdown", "json"} {
		r := cli(t, "--model", path, "--format", format)
		if r.code != 0 {
			t.Errorf("%s: %+v", format, r)
		}
		// JSON escapes control characters; U+202E is no such character to it.
		if format == "json" {
			r.stdout = strings.ReplaceAll(r.stdout, "\u202e", "")
		}
		clean(format, r.stdout+r.stderr)
		want := map[string]string{"text": `1.0\x1b]0;t\x07\u202e`, "markdown": `1.0\\x1b\]0;t\\x07\\u202e`, "json": `1.0\u001b]0;t\u0007`}[format]
		if !strings.Contains(r.stdout, want) {
			t.Errorf("%s: no %q in\n%s", format, want, r.stdout)
		}
	}
	warned := modelOf(moduleOf("m", nil))
	warned["warnings"] = []string{"w\x1b[2J\n::error::fake"}
	warned["errors"] = []string{"e\x1b[2J"}
	for _, args := range [][]string{{"export"}, {"check", "--format", "json"}} {
		r := cli(t, append(args, "--model", writeJSON(t, warned))...)
		if clean(args[0], r.stderr); !strings.Contains(r.stderr, `jvmup: warning: w\x1b[2J\n::error::fake`) || !strings.Contains(r.stderr, `jvmup: e\x1b[2J`) {
			t.Errorf("%q: %+v", args, r)
		}
	}
	// An error that quotes a build file jvmup reads itself.
	r := cli(t, writeProject(t, map[string]string{"project.clj": "(defproject a \"1\"\n  \x1b[2J\x07"}))
	if clean("project.clj", r.stderr); r.code != 2 || !strings.HasPrefix(r.stderr, "jvmup: leiningen build: ") || strings.Count(r.stderr, "\n") != 1 {
		t.Errorf("project.clj: %+v", r)
	}
	r = cli(t, "no\x1b[2J\nsuch")
	if clean("directory", r.stderr); r.code != 2 || !strings.HasPrefix(r.stderr, `jvmup: no\x1b[2J\nsuch: `) {
		t.Errorf("directory: %+v", r)
	}
}

// The variables a message names for a repository whose ID is its URL do not
// hold the session of its path, and are read under that name (#293).
func TestSessionNotInVariableName(t *testing.T) {
	const session = "0A1B2C3D4E5F60718293A4B5C6D7E8F9"
	e2eHome(t, nil)
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer repo.Close()
	url := repo.URL + "/deny/m2;jsessionid=" + session
	path := writeJSON(t, modelOf(moduleOf("m", []obj{{"id": url, "url": url}}, dep("org.ex", "a", "1.0"))))
	_, vars, _ := strings.Cut(repo.URL, "://")
	name := "JVMUP_REPO_HTTP___" + strings.NewReplacer(".", "_", ":", "_").Replace(vars) + "_DENY_M2_JSESSIONID__"
	r := cli(t, "--model", path)
	if out := r.stdout + r.stderr; strings.Contains(out, session) || !strings.Contains(out, "set "+name+"USERNAME and "+name+"PASSWORD") {
		t.Errorf("output %s", out)
	}
	t.Setenv(name+"USERNAME", "us3r-1")
	t.Setenv(name+"PASSWORD", "pa55-word")
	r = cli(t, "--model", path)
	if out := r.stdout + r.stderr; !strings.Contains(out, name+"PASSWORD have no access") && !strings.Contains(out, name+"PASSWORD were rejected") {
		t.Errorf("output with the variables %s", out)
	}
}
