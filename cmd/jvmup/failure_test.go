package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A check with --format json prints a report even when the build or the
// model cannot be read: no modules, no results, the error, exit code 2.
// Text output and export print nothing on stdout.
func TestJSONReportWhenBuildCannotBeRead(t *testing.T) {
	empty := t.TempDir()
	maven := t.TempDir()
	if err := os.WriteFile(filepath.Join(maven, "pom.xml"), []byte("<project/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	badModel := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(badModel, []byte(`{"modules":[{"dependencies":[{"unchecked":"x"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	missingCommand := filepath.Join(t.TempDir(), "no-such-mvn")
	for _, tc := range []struct {
		name  string
		args  []string
		tool  string
		root  string
		error string
	}{
		{"no build", []string{empty}, "", empty, "no supported build found"},
		{"export fails", []string{"--tool", "maven", "--command", missingCommand, maven}, "maven", maven, "maven build: Maven effective-pom"},
		{"bad model", []string{"--model", badModel}, "", "", `the model field "unchecked" was renamed`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := cli(t, append([]string{"--format", "json"}, tc.args...)...)
			if r.code != 2 || !strings.Contains(r.stderr, tc.error) {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			var rep struct {
				SchemaVersion int `json:"schemaVersion"`
				Project       struct {
					SchemaVersion int               `json:"schemaVersion"`
					Tool          string            `json:"tool"`
					Root          string            `json:"root"`
					Modules       []json.RawMessage `json:"modules"`
				} `json:"project"`
				Results []json.RawMessage `json:"results"`
				Errors  []string          `json:"errors"`
				Summary map[string]int    `json:"summary"`
			}
			if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
				t.Fatalf("%v\n%s", err, r.stdout)
			}
			root := tc.root
			if root != "" {
				root, _ = filepath.Abs(root)
			}
			if rep.SchemaVersion != 1 || rep.Project.SchemaVersion != 1 || rep.Project.Tool != tc.tool || rep.Project.Root != root ||
				rep.Project.Modules == nil || len(rep.Project.Modules) != 0 || rep.Results == nil || len(rep.Results) != 0 ||
				len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0], tc.error) || rep.Summary["errors"] != 1 || rep.Summary["outdated"] != 0 {
				t.Errorf("report %+v\n%s", rep, r.stdout)
			}
			for _, args := range [][]string{tc.args, append([]string{"export"}, tc.args...)} {
				if tc.name == "bad model" && args[0] == "export" {
					args = []string{"export", "--model", badModel}
				}
				if r := cli(t, args...); r.code != 2 || r.stdout != "" {
					t.Errorf("%v: exit %d, stdout %q", args, r.code, r.stdout)
				}
			}
		})
	}
}

// Retired repositories (Sonatype OSSRH) are not searched: one warning per
// repository, no error, and --strict passes when the others answered.
func TestRetiredRepositoriesNotSearched(t *testing.T) {
	e2eHome(t, nil)
	good := newFakeRepo(t, repoFiles(meta("org.ex", "lib", "1.0")))
	ossrh := obj{"id": "sonatype-releases", "url": "https://oss.sonatype.org/service/local/repositories/releases/content/"}
	s01 := obj{"url": "https://S01.oss.sonatype.org/service/local/repositories/releases/content/"}
	path := writeJSON(t, modelOf(
		moduleOf("app", []obj{ossrh, repoOf("good", good.URL+"/"), s01}, dep("org.ex", "lib", "1.0")),
		moduleOf("old", []obj{ossrh}, dep("org.ex", "lib", "1.0")),
	))
	r := cli(t, "--model", path, "--format", "json", "--strict")
	var rep jsonReport
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatalf("%v\n%s%s", err, r.stdout, r.stderr)
	}
	// The module whose only repository is retired is unchecked: exit 3.
	if r.code != 3 || len(rep.Errors) != 0 {
		t.Errorf("exit %d, errors %q", r.code, rep.Errors)
	}
	want := []string{
		"repository S01.oss.sonatype.org not searched: Sonatype shut down OSSRH (s01.oss.sonatype.org) in June 2025 and this address answers every request with HTTP 402; its releases are on Maven Central",
		"repository sonatype-releases not searched: Sonatype shut down OSSRH (oss.sonatype.org) in June 2025 and this address answers every request with HTTP 402; its releases are on Maven Central",
	}
	if strings.Join(rep.Project.Warnings, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings %q", rep.Project.Warnings)
	}
	app, old := rep.Results[0], rep.Results[1]
	if app.Module != "app" || app.Status != "current" || app.RepositoryID != "good" || app.FailedRepositories != nil {
		t.Errorf("app: %+v", app)
	}
	if old.Module != "old" || old.Status != "unchecked" || old.Reason != "every declared repository is retired" {
		t.Errorf("old: %+v", old)
	}
}
