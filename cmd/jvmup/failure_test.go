package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

// When Maven cannot build the model, the declarations of the POM files are
// still checked and reported with Maven's error, a warning that the model is
// partial, and exit code 2, in every format; jvmup export prints them too.
func TestPartialMavenModel(t *testing.T) {
	repo := newFakeRepo(t, repoFiles(meta("org.junit.jupiter", "junit-jupiter", "5.11.4", "5.12.0")))
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML("", mirrorXML("all", "*", repo.URL+"/"))})
	dir := t.TempDir()
	pomXML := `<project><modelVersion>4.0.0</modelVersion>
  <parent><groupId>com.example</groupId><artifactId>example-parent</artifactId><version>1.0.0</version><relativePath/></parent>
  <artifactId>app</artifactId>
  <dependencies>
    <dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.4</version><scope>test</scope></dependency>
    <dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId></dependency>
  </dependencies>
</project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pomXML), 0o600); err != nil {
		t.Fatal(err)
	}
	failing := filepath.Join(t.TempDir(), "no-such-mvn")
	args := []string{"--command", failing, dir}

	r := cli(t, append([]string{"--format", "json"}, args...)...)
	var rep jsonReport
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatalf("%v\n%s", err, r.stdout)
	}
	if r.code != 2 || !strings.Contains(r.stderr, "jvmup: maven build: Maven effective-pom") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
	if len(rep.Errors) != 1 || !strings.HasPrefix(rep.Errors[0], "maven build: Maven effective-pom") {
		t.Errorf("errors %q", rep.Errors)
	}
	if len(rep.Project.Warnings) != 1 || !strings.Contains(rep.Project.Warnings[0], "Maven could not be started") {
		t.Errorf("warnings %q", rep.Project.Warnings)
	}
	if row := rep.row(t, "junit-jupiter"); row.Status != "outdated" || row.Latest != "5.12.0" {
		t.Errorf("junit-jupiter: %+v", row)
	}
	if row := rep.row(t, "slf4j-api"); row.Status != "unchecked" || !strings.Contains(row.Reason, "no version in the POM files on disk") {
		t.Errorf("slf4j-api: %+v", row)
	}
	if row := rep.row(t, "example-parent"); row.Status != "missing" {
		t.Errorf("example-parent: %+v", row)
	}

	// --strict and --fail-on-updates do not hide the failure.
	if r := cli(t, append([]string{"--strict", "--fail-on-updates"}, args...)...); r.code != 2 ||
		!strings.Contains(r.stdout, "junit-jupiter") || !strings.Contains(r.stdout, "maven build: Maven effective-pom") {
		t.Errorf("text: exit %d\n%s", r.code, r.stdout)
	}
	r = cli(t, append([]string{"export"}, args...)...)
	if r.code != 2 || !strings.Contains(r.stdout, `"artifact": "junit-jupiter"`) || !strings.Contains(r.stderr, "Maven effective-pom") {
		t.Errorf("export: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}

	// The exported model says it is partial: checking it later fails as the
	// direct check does, with the same error, in every format.
	var exported struct {
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &exported); err != nil || len(exported.Errors) != 1 || exported.Errors[0] != rep.Errors[0] {
		t.Fatalf("exported errors %q (%v), want %q", exported.Errors, err, rep.Errors)
	}
	saved := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(saved, []byte(r.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	r = cli(t, "check", "--model", saved, "--format", "json")
	var later jsonReport
	if err := json.Unmarshal([]byte(r.stdout), &later); err != nil {
		t.Fatalf("%v\n%s", err, r.stdout)
	}
	if r.code != 2 || !slices.Equal(later.Errors, rep.Errors) || !strings.Contains(r.stderr, "jvmup: maven build: Maven effective-pom") ||
		later.Summary["errors"] != 1 || len(later.Results) != len(rep.Results) {
		t.Errorf("check --model json: exit %d, errors %q, summary %v\n%s", r.code, later.Errors, later.Summary, r.stderr)
	}
	// The error is reported once, at the top level, not again in project.
	if n := strings.Count(r.stdout, "Maven effective-pom"); n != 1 {
		t.Errorf("error in the report %d times:\n%s", n, r.stdout)
	}
	for _, format := range []string{"text", "markdown"} {
		r := cli(t, "check", "--model", saved, "--format", format, "--strict", "--fail-on-updates")
		if r.code != 2 || !strings.Contains(r.stdout, "maven build: Maven effective-pom") || !strings.Contains(r.stdout, "junit-jupiter") ||
			strings.Contains(r.stderr, "Maven effective-pom") {
			t.Errorf("check --model %s: exit %d\n%s%s", format, r.code, r.stdout, r.stderr)
		}
	}
	// Exporting the model again keeps it partial.
	if r := cli(t, "export", "--model", saved); r.code != 2 || !strings.Contains(r.stdout, `"errors": [`) {
		t.Errorf("export --model: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

// A model an adapter marks as partial, with errors, fails the check with
// those errors, redacted.
func TestModelErrors(t *testing.T) {
	e2eHome(t, nil)
	repo := newFakeRepo(t, repoFiles(meta("org.ex", "lib", "1.0")))
	m := modelOf(moduleOf("app", []obj{repoOf("r", repo.URL+"/")}, dep("org.ex", "lib", "1.0")))
	m["errors"] = []string{"my exporter: https://user:s3cret@repo.example/ could not be read"}
	path := writeJSON(t, m)
	r := cli(t, "--model", path, "--format", "json")
	var rep jsonReport
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatalf("%v\n%s", err, r.stdout)
	}
	if r.code != 2 || len(rep.Errors) != 1 || !strings.HasPrefix(rep.Errors[0], "my exporter: ") || strings.Contains(r.stdout+r.stderr, "s3cret") ||
		len(rep.Results) != 1 || rep.Results[0].Status != "current" {
		t.Errorf("exit %d, errors %q\n%s%s", r.code, rep.Errors, r.stdout, r.stderr)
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

// The POM fallback reads secrets Maven would run with: -D in
// .mvn/maven.config and MAVEN_ARGS, the environment and settings profile
// properties. None reaches a warning, an error or the report, even in a
// repository URL that uses one as its password.
func TestPartialMavenModelSecrets(t *testing.T) {
	const secret = "s3cret"
	repo := newFakeRepo(t, repoFiles(meta("org.junit.jupiter", "junit-jupiter", "5.11.4", "5.12.0")))
	e2eHome(t, map[string]string{".m2/settings.xml": `<settings><mirrors>` + mirrorXML("all", "*", repo.URL+"/") + `</mirrors>
<profiles><profile><id>sp</id><properties><from.settings>` + secret + `</from.settings></properties></profile></profiles>
<activeProfiles><activeProfile>sp</activeProfile></activeProfiles></settings>`})
	t.Setenv("MAVEN_ARGS", "-Dfrom.args="+secret)
	t.Setenv("JVMUP_TEST_SECRET", secret)
	dir := t.TempDir()
	for name, content := range map[string]string{
		".mvn/maven.config": "-Dtoken=" + secret + "\n",
		"pom.xml": `<project><modelVersion>4.0.0</modelVersion>
  <parent><groupId>com.example</groupId><artifactId>example-parent</artifactId><version>1.0.0</version><relativePath/></parent>
  <artifactId>app</artifactId>
  <repositories>
    <repository><id>cfg</id><url>https://u:${token}@repo.example/a/</url></repository>
    <repository><id>args</id><url>https://u:${from.args}@repo.example/b/</url></repository>
    <repository><id>env</id><url>https://u:${env.JVMUP_TEST_SECRET}@repo.example/c/</url></repository>
    <repository><id>settings</id><url>https://u:${from.settings}@repo.example/d/</url></repository>
  </repositories>
  <dependencies><dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.4</version></dependency></dependencies>
  <profiles>
    <profile><id>osv</id><activation><os><version>${token}</version></os></activation></profile>
    <profile><id>prop</id><activation><property><name>token</name><value>${from.args}</value></property></activation></profile>
  </profiles>
</project>`,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--command", filepath.Join(t.TempDir(), "no-such-mvn"), dir}
	for _, format := range []string{"json", "text", "markdown"} {
		r := cli(t, append([]string{"--format", format}, args...)...)
		if r.code != 2 || strings.Contains(r.stdout, secret) || strings.Contains(r.stderr, secret) ||
			!strings.Contains(r.stdout, "junit-jupiter") {
			t.Errorf("%s: exit %d\n%s\n%s", format, r.code, r.stdout, r.stderr)
		}
		if format == "json" && !strings.Contains(r.stdout, "https://repo.example/a/") {
			t.Errorf("json: repository not reported:\n%s", r.stdout)
		}
	}
	r := cli(t, append([]string{"export"}, args...)...)
	var exported struct {
		Errors   []string `json:"errors"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &exported); err != nil || r.code != 2 || strings.Contains(r.stderr, secret) {
		t.Fatalf("export: exit %d (%v)\n%s", r.code, err, r.stderr)
	}
	if len(exported.Warnings) != 2 || !strings.Contains(exported.Warnings[1], "profile osv in pom.xml not evaluated") {
		t.Errorf("warnings %q", exported.Warnings)
	}
	for _, s := range slices.Concat(exported.Errors, exported.Warnings) {
		if strings.Contains(s, secret) {
			t.Errorf("secret in %q", s)
		}
	}
}
