package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Issue #1: the build's parent POM is only in a repository that only a
// settings file other than ~/.m2/settings.xml declares. Without that file
// Maven cannot read the build and the error says how to name it; with
// MAVEN_ARGS="-s <file>" the build is exported and checked, also by a Maven
// older than 3.9, which ignores MAVEN_ARGS (jvmup passes the option itself).
func TestIntegrationMavenSettingsFileInMavenArgs(t *testing.T) {
	integrationOnly(t)
	unsetenv(t, "MAVEN_ARGS")
	// Maven and jvmup without the developer's home (exportEnv).
	env, unset := exportEnv(t, "maven")
	setEnv(t, env, unset)
	// Maven keeps the parent, and the markers of its failed lookups, in the
	// local repository: both Maven runs, and jvmup, use one of the test's
	// own (#47).
	id := fmt.Sprintf("jvmupfx%d", time.Now().UnixNano())
	group := "com.example." + id
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	for _, v := range []string{"1.0", "1.1"} {
		writeHomeFiles(t, repo, map[string]string{
			"com/example/" + id + "/corp-parent/" + v + "/corp-parent-" + v + ".pom": `<project><modelVersion>4.0.0</modelVersion>` +
				`<groupId>` + group + `</groupId><artifactId>corp-parent</artifactId><version>` + v + `</version><packaging>pom</packaging></project>`,
		})
	}
	writeHomeFiles(t, repo, map[string]string{
		"com/example/" + id + "/corp-parent/maven-metadata.xml": `<metadata><groupId>` + group + `</groupId><artifactId>corp-parent</artifactId>` +
			`<versioning><latest>1.1</latest><release>1.1</release><versions><version>1.0</version><version>1.1</version></versions></versioning></metadata>`,
	})
	repoURL := "file:///" + strings.TrimPrefix(filepath.ToSlash(repo), "/")
	// A folder name with a space where MAVEN_ARGS can quote it (mvn.cmd);
	// the Unix mvn script splits MAVEN_ARGS at every space.
	settingsDir := filepath.Join(tmp, "settings")
	if runtime.GOOS == "windows" {
		settingsDir = filepath.Join(tmp, "my settings")
	}
	settings := filepath.Join(settingsDir, "corp-settings.xml")
	writeHomeFiles(t, settingsDir, map[string]string{"corp-settings.xml": `<settings><profiles><profile><id>corp</id>` +
		`<repositories><repository><id>corp</id><url>` + repoURL + `</url></repository></repositories></profile></profiles>` +
		`<activeProfiles><activeProfile>corp</activeProfile></activeProfiles></settings>`})
	// In the build's own .mvn/maven.config, which ~/.mavenrc cannot
	// override, relative to the build: no space for the mvn script to split.
	dir := writeBuild(t, map[string]string{".mvn/maven.config": "-Dmaven.repo.local=.m2-local\n", "pom.xml": `<project><modelVersion>4.0.0</modelVersion>` +
		`<parent><groupId>` + group + `</groupId><artifactId>corp-parent</artifactId><version>1.0</version><relativePath/></parent>` +
		`<artifactId>app</artifactId></project>`})

	// Maven before 3.3.1 reads no maven.config, and a system property from
	// the environment (MAVEN_OPTS, _JAVA_OPTIONS) could name another local
	// repository: the build's mvnw, which jvmup runs, passes it to the
	// installed Maven on its command line, where it wins on every version.
	// MAVEN_ARGS tells jvmup's own reading of the build.
	local := "-Dmaven.repo.local=.m2-local"
	mvn, err := exec.LookPath("mvn")
	if err != nil {
		t.Skip("no mvn on PATH")
	}
	launcher, wrapper := "mvnw", "#!/bin/sh\nexec '"+mvn+"' "+local+` "$@"`+"\n"
	if runtime.GOOS == "windows" {
		launcher, wrapper = "mvnw.cmd", `@call "`+mvn+`" `+local+" %*\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, launcher), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAVEN_ARGS", local)

	// Without the settings file: Maven's line first, then the way out.
	r := cli(t, "export", "--tool", "maven", dir)
	for _, want := range []string{"maven build: Maven effective-pom in " + dir + " failed: Non-resolvable parent POM", group + ":corp-parent", `MAVEN_ARGS="-s <file>"`, "Last lines of Maven's output"} {
		if r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Fatalf("exit %d, stderr does not contain %q:\n%s", r.code, want, r.stderr)
		}
	}

	arg := settings
	if strings.Contains(arg, " ") {
		arg = `"` + arg + `"`
	}
	t.Setenv("MAVEN_ARGS", "-B "+local+" -s "+arg)
	r = cli(t, "--format", "json", "--include", group+":*", "--show-current", "--no-color", dir)
	if r.code != 0 {
		t.Fatalf("check: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	var report struct {
		Results []jsonRow `json:"results"`
		Errors  []string  `json:"errors"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &report); err != nil {
		t.Fatalf("%v\n%s", err, r.stdout)
	}
	if len(report.Results) != 1 || report.Results[0].Dependency.Artifact != "corp-parent" || report.Results[0].Dependency.Version != "1.0" ||
		report.Results[0].Status != "outdated" || report.Results[0].Latest != "1.1" || report.Results[0].RepositoryID != "corp" || len(report.Errors) != 0 {
		t.Fatalf("want corp-parent 1.0 -> 1.1 from corp, got %+v", report)
	}
	if _, err := os.Stat(filepath.Join(dir, ".m2-local", "com", "example", id, "corp-parent", "1.0", "corp-parent-1.0.pom")); err != nil {
		t.Errorf("the parent is not in the test's local repository: %v", err)
	}
}

// Credentials that only Maven sees (here: ~/.mavenrc names the settings
// file) reach jvmup's lookups through Maven's effective settings.
func TestIntegrationMavenEffectiveSettingsCredentials(t *testing.T) {
	integrationOnly(t)
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc is read by the Unix mvn script")
	}
	unsetenv(t, "MAVEN_ARGS")
	unsetenv(t, "MAVEN_SKIP_RC")
	repo := newPrivateRepo(t)
	dir := writeBuild(t, map[string]string{"pom.xml": `<project><modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>corp</id><url>` + repo.URL + `/</url></repository></repositories>
  <dependencies><dependency><groupId>com.example.private</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>
</project>`})
	settings := filepath.Join(t.TempDir(), "corp-settings.xml")
	// The mvn script reads $HOME/.mavenrc; Maven and jvmup run without the
	// developer's home (exportEnv).
	env, unset := exportEnv(t, "maven")
	setEnv(t, env, unset)
	writeHomeFiles(t, env["HOME"], map[string]string{".mavenrc": `MAVEN_ARGS="-s ` + settings + `"` + "\n"})
	check := func(t *testing.T) privResult {
		t.Helper()
		r := cli(t, "--format", "json", "--include", "com.example.private:*", "--show-current", "--no-color", "--timeout", "10s", dir)
		if r.code != 0 {
			t.Fatalf("exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		for _, secret := range []string{privPass, "wrong-corp-pass"} {
			if strings.Contains(r.stdout+r.stderr, secret) {
				t.Fatalf("output contains %q", secret)
			}
		}
		var report privResult
		if err := json.Unmarshal([]byte(r.stdout), &report); err != nil {
			t.Fatalf("%v\n%s", err, r.stdout)
		}
		return report
	}
	writeHomeFiles(t, filepath.Dir(settings), map[string]string{filepath.Base(settings): settingsXML(serverXML("corp", privUser, privPass), "")})
	wantOutdated(t, check(t))
	writeHomeFiles(t, filepath.Dir(settings), map[string]string{filepath.Base(settings): settingsXML(serverXML("corp", privUser, "wrong-corp-pass"), "")})
	// jvmup reads the .mavenrc too, so it knows which file the server came
	// from (#44).
	wantRefused("(corp)", "credentials from settings.xml server corp (Maven's effective settings, from "+settings+") were rejected")(t, check(t))
	repo.onlyJvmupAsked(t)
}
