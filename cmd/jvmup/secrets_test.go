package main

import (
	"encoding/base64"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/report"
)

// A build tool that prints a settings.xml password and a -D password of
// MAVEN_OPTS in plain prose, which no pattern finds: jvmup knows the values,
// and no output has them, in any form, whatever the command, format and
// -v (#46).
func TestKnownSecretsLeaveNoOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	const pass, opt = "Pr0se Secret/42", "Env0ptSecret"
	repo := newFakeRepo(t, repoFiles(meta("org.junit.jupiter", "junit-jupiter", "5.11.4", "5.12.0")))
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", "deployer", pass), mirrorXML("all", "*", repo.URL+"/"))})
	t.Setenv("MAVEN_OPTS", "-Dcorp.password="+opt)
	basic := base64.StdEncoding.EncodeToString([]byte("deployer:" + pass))
	dir := t.TempDir()
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.4</version></dependency></dependencies>
</project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	mvn := filepath.Join(t.TempDir(), "mvn")
	script := "#!/bin/sh\necho \"[ERROR] the server said no to " + pass + " and " + url.QueryEscape(pass) + " (Basic " + basic + ")\"\n" +
		"echo \"[ERROR] options were " + opt + "\" >&2\nexit 1\n"
	if err := os.WriteFile(mvn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"export"}, {"export", "-v"},
		{"check"}, {"check", "-v"}, {"check", "--format", "json"}, {"check", "-v", "--format", "markdown"},
	} {
		r := cli(t, append(args, "--command", mvn, dir)...)
		all := r.stdout + r.stderr
		if !strings.Contains(all, "the server said no to ***") && !strings.Contains(all, `the server said no to ***`) {
			t.Errorf("%q: exit %d, the output was not read\n%s%s", args, r.code, r.stdout, r.stderr)
		}
		for _, s := range []string{pass, url.QueryEscape(pass), url.PathEscape(pass), basic, opt} {
			if strings.Contains(all, s) {
				t.Errorf("%q: %q in the output\n%s%s", args, s, r.stdout, r.stderr)
			}
		}
	}
}

// With -v, a warning that jvmup cannot mask a value comes on stderr before
// Maven's output, which it is about, and once: export and the JSON report,
// which print the model's warnings on stderr at the end, leave it out there,
// and so does the error when there is no model, as the POM reader cannot
// read a broken POM either (#177).
func TestUnmaskedSecretWarningOnceBeforeMavenOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	e2eHome(t, nil)
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_DEBUG_OPTS", "")
	t.Setenv("MAVEN_ARGS", "-Drepo.password=$(printf dummy-177) -B")
	dir := t.TempDir()
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version></project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	mvn := filepath.Join(home, "bin", "mvn")
	script := "#!/bin/sh\ncase \" $* \" in *\" -v \"*) printf 'Apache Maven 4.0.0-rc-5\\nMaven home: " + home + "\\n'; exit 0;; esac\n" +
		"echo '[ERROR] maven output'\nexit 1\n"
	if err := os.MkdirAll(filepath.Dir(mvn), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mvn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	const warning = "warning: the mvn script of Maven 4.0.0-rc-5 runs MAVEN_ARGS through eval"
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "pom.xml"), []byte("<project><modelVersion>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, build := range []string{dir, broken} {
		for _, args := range [][]string{{"export", "-v"}, {"check", "-v"}, {"check", "-v", "--format", "json"}, {"export"}} {
			r := cli(t, append(args, "--command", mvn, build)...)
			first, output := strings.Index(r.stderr, warning), strings.Index(r.stderr, "[ERROR] maven output")
			if strings.Count(r.stderr, warning) != 1 || slices.Contains(args, "-v") && (output < 0 || first > output) || strings.Contains(r.stdout+r.stderr, "dummy-177") {
				t.Errorf("%q, broken POM %v: exit %d\n%s", args, build == broken, r.code, r.stderr)
			}
		}
	}
}

// A known secret in a report field is masked before Markdown escapes it:
// escaped, `|` and `<` would hide it from the mask, and the rendered table
// would show it again (#46).
func TestMarkdownReportMasksBeforeEscaping(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const pass = "pa|ss<w>rd\\1"
	redact.Secret(pass)
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "maven", Warnings: []string{"server said " + pass}, Modules: []model.Module{}}
	r := &check.Report{Project: p, Errors: []string{"error " + pass}, Results: []check.Result{{
		Module: "app " + pass, Status: "unchecked", Reason: "denied for " + pass,
		Dependency: model.Dependency{Group: "com.example", Artifact: "lib", Version: "1"}}}}
	var out strings.Builder
	if err := writeReport(&out, r, "markdown", report.Options{ShowCurrent: true}); err != nil {
		t.Fatal(err)
	}
	for _, form := range []string{"pa|ss", "pa\\|ss", "ss&lt;w", "rd\\\\1"} {
		if strings.Contains(out.String(), form) {
			t.Errorf("%q in\n%s", form, out.String())
		}
	}
	if !strings.Contains(out.String(), "server said \\*\\*\\*") && !strings.Contains(out.String(), "server said ***") {
		t.Errorf("no mask in\n%s", out.String())
	}
}

// Colour is decided on the real stdout, not on the buffer the report is
// rendered into for masking: a Windows console that cannot process escapes
// gets none (#46).
func TestReportColorAskedOfStdout(t *testing.T) {
	var out strings.Builder
	var asked []io.Writer
	saved := colorSupported
	colorSupported = func(w io.Writer) bool { asked = append(asked, w); return false }
	t.Cleanup(func() { colorSupported = saved })
	r := &check.Report{Project: &model.Project{SchemaVersion: model.SchemaVersion, Tool: "maven", Modules: []model.Module{}}, Results: []check.Result{{
		Module: "app", Status: "outdated", Patch: "1.0.1", Latest: "1.0.1",
		Dependency: model.Dependency{Group: "com.example", Artifact: "lib", Version: "1.0.0"}}}}
	if err := writeReport(&out, r, "text", report.Options{Color: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b[") || len(asked) != 1 || asked[0] != io.Writer(&out) {
		t.Errorf("asked %v; output %q", asked, out.String())
	}
}

// A token given as the user, without a password (a settings.xml server
// with an empty password, JVMUP_REPO_<ID>_USERNAME alone), never shows in jvmup's output, as written or as
// the Basic authentication it goes as: not in the build tool's output, nor
// in the end of it that an error quotes (#135).
func TestUserWithoutPasswordLeavesNoOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	const tok, envTok = "UserTok3n/135", "EnvUserTok3n-135"
	basic := base64.StdEncoding.EncodeToString([]byte(tok + ":"))
	envBasic := base64.StdEncoding.EncodeToString([]byte(envTok + ":"))
	repo := newFakeRepo(t, nil)
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", tok, ""), mirrorXML("all", "*", repo.URL+"/"))})
	// Read by jvmup alone, which may send it as the user.
	t.Setenv("JVMUP_REPO_CORP_USERNAME", envTok)
	dir := t.TempDir()
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version></project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	mvn := filepath.Join(t.TempDir(), "mvn")
	script := "#!/bin/sh\necho \"[ERROR] the server said no to " + tok + " (Basic " + basic + ")\"\n" +
		"echo \"[ERROR] as " + url.QueryEscape(tok) + " or " + envTok + " (Basic " + envBasic + ")\" >&2\nexit 1\n"
	if err := os.WriteFile(mvn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"export"}, {"export", "-v"}, {"check"}, {"check", "-v", "--format", "json"}} {
		r := cli(t, append(args, "--command", mvn, dir)...)
		all := r.stdout + r.stderr
		if !strings.Contains(all, "the server said no to ***") {
			t.Errorf("%q: exit %d, the output was not read\n%s", args, r.code, all)
		}
		for _, s := range []string{tok, url.QueryEscape(tok), basic, envTok, envBasic} {
			if strings.Contains(all, s) {
				t.Errorf("%q: %q in the output\n%s", args, s, all)
			}
		}
	}
}

// The user of a settings.xml server without a password is masked in messages and in the
// build tool's output, but the coordinates of the report and of the exported
// model that hold the word stay, so that the model can be checked (#213).
func TestUserWithoutPasswordKeepsCoordinates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	repo := newFakeRepo(t, repoFiles(meta("io.jenkins.plugins", "workflow-api", "1.0", "1.1")))
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", "jenkins", ""), mirrorXML("all", "*", repo.URL+"/"))})
	dir := t.TempDir()
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>io.jenkins.plugins</groupId><artifactId>workflow-api</artifactId><version>1.0</version></dependency></dependencies>
</project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	mvn := filepath.Join(t.TempDir(), "mvn")
	if err := os.WriteFile(mvn, []byte("#!/bin/sh\necho '[ERROR] no access for jenkins at https://jenkins@repo.example/'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"export"}, {"check"}, {"check", "--format", "markdown"}, {"check", "-v", "--format", "json"}} {
		r := cli(t, append(args, "--command", mvn, dir)...)
		all := strings.ReplaceAll(r.stdout+r.stderr, `\*`, "*") // Markdown
		if !strings.Contains(all, "no access for *** at https://") || strings.Count(strings.ReplaceAll(all, "io.jenkins.plugins", ""), "jenkins") != 0 {
			t.Errorf("%q: exit %d\n%s", args, r.code, all)
		}
		if !strings.Contains(r.stdout, "io.jenkins.plugins:workflow-api") && !strings.Contains(r.stdout, `"group": "io.jenkins.plugins"`) {
			t.Errorf("%q: no coordinate in\n%s", args, r.stdout)
		}
	}
}

// A check of the exported model finds the repositories whose ID and URL hold
// such a user name, and a token or a password in a URL stays out of the
// model (#223).
func TestUserWithoutPasswordKeepsRepositories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	path, body := versions("com.example", "lib", "1.0", "1.1")
	repo := newFakeRepo(t, map[string]string{"/jenkins/releases" + path: body})
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML(serverXML("jenkins-releases", "jenkins", ""), "")})
	dir := t.TempDir()
	host := strings.TrimPrefix(repo.URL, "http://")
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>jenkins-releases</id><url>` + repo.URL + `/jenkins/releases/</url></repository>
    <repository><id>central</id><url>http://T0ken-223@` + host + `/jenkins/central/</url></repository>
    <repository><id>other</id><url>http://jenkins:s3cret-223@` + host + `/other/</url></repository></repositories>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>
</project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	mvn := filepath.Join(t.TempDir(), "mvn")
	if err := os.WriteFile(mvn, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := cli(t, "export", "--command", mvn, dir)
	if !strings.Contains(r.stdout, `"id": "jenkins-releases"`) || !strings.Contains(r.stdout, repo.URL+"/jenkins/releases/") ||
		strings.Contains(r.stdout+r.stderr, "T0ken") || strings.Contains(r.stdout+r.stderr, "s3cret") || strings.Contains(r.stdout, "@") {
		t.Fatalf("export: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	saved := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(saved, []byte(r.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	if r = cli(t, "check", "--model", saved); !strings.Contains(r.stdout, "-> 1.1") {
		t.Errorf("check --model: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

// A check of the exported model of a project in a folder that holds such a user
// name reads the settings file its .mvn/maven.config names, whose mirror
// answers (#227).
func TestUserWithoutPasswordKeepsProjectFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	path, body := versions("com.example", "lib", "1.0", "1.1")
	repo := newFakeRepo(t, map[string]string{path: body})
	e2eHome(t, nil)
	dir := filepath.Join(t.TempDir(), "jenkins", "app")
	for name, text := range map[string]string{
		"pom.xml": `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>
</project>`,
		".mvn/maven.config": "-s\nconf/settings.xml\n",
		"conf/settings.xml": settingsXML(serverXML("corp", "jenkins", ""), mirrorXML("all", "*", repo.URL+"/")),
	} {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mvn := filepath.Join(t.TempDir(), "mvn")
	if err := os.WriteFile(mvn, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := cli(t, "export", "--command", mvn, dir)
	saved := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(saved, []byte(r.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.stdout, `/jenkins/app"`) || !strings.Contains(r.stdout, `/jenkins/app/pom.xml"`) {
		t.Errorf("export: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if r = cli(t, "check", "--model", saved); !strings.Contains(r.stdout, "-> 1.1") {
		t.Errorf("check --model: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
}

// A password that ~/.mavenrc gives MAVEN_OPTS through a default assignment is
// masked where Maven prints the value alone, and one given through a name or
// a command jvmup does not read gets the warning, in check and in export
// (#216), whatever the version of Maven, known or not.
func TestMavenrcDefaultAssignmentLeavesNoOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	dir, bin := t.TempDir(), t.TempDir()
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version></project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	// mvn-unknown names no version, as a Maven whose JVM does not start
	// (#223).
	script := "#!/bin/sh\n. \"$HOME/.mavenrc\"\n" +
		"case \" $* \" in *\" -v \"*) echo 'Apache Maven 3.9.9'; exit 0;; esac\necho \"[ERROR] the value is ${MAVEN_OPTS#*=}\"\nexit 1\n"
	mvn, unknown := filepath.Join(bin, "mvn"), filepath.Join(bin, "mvn-unknown")
	if err := os.WriteFile(mvn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unknown, []byte(strings.Replace(script, "echo 'Apache Maven 3.9.9'; exit 0", "exit 1", 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	// dash, the sh of many Linux systems, refuses an array element.
	bash := filepath.Join(bin, "mvn-bash")
	if err := os.WriteFile(bash, []byte(strings.Replace(script, "#!/bin/sh", "#!/bin/bash", 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rc   string
		warn bool
		bash bool
		// masked is whether the password is masked although jvmup warns.
		masked bool
	}{
		{rc: ": ${MAVEN_OPTS:=-Drepo.password=s3cret-216}\n"},
		{rc: ": \"${MAVEN_OPTS=-Drepo.password=s3cret-216}\"\n"},
		{rc: "N=MAVEN_OPTS\nexport $N=-Drepo.password=s3cret-216\n", warn: true},
		{rc: "export \"MAVEN_OPTS=-Drepo.password=s3cret-216\"\n"},
		{rc: ": ${MAVEN_OPTS[0]:=-Drepo.password=s3cret-216}\n", bash: true},
		{rc: "export \\\n$N=-Drepo.password=s3cret-216\n", warn: true},
		// The password in a file the line sources (#223).
		{rc: "[ -n \"$HOME\" ] &&\\\n. ~/.s\n"},
		{rc: "Y=\"a b\" \\\n. ~/.s\n"},
		{rc: "[ -n \"$HOME\" ] && . ~/.s\n"},
		{rc: "F=.a\nF=.s; . \"$HOME/$F\"\n"},
		{rc: "HOME=\"$HOME/alt\" && . ~/.b\n", warn: true},
		// (#232)
		{rc: "[ -s \"$HOME/.s\" ] && \\. \"$HOME/.s\"  # This loads it\n"},
		{rc: "true && . ~/.s >/dev/null\n"},
		{rc: "F=$(echo .s)\nF=.a . \"$HOME/$F\"\n", warn: true},
		{rc: "if [ -f ~/.s ]; then\n. ~/.s\nfi\n", warn: true, masked: true},
	} {
		const sourced = "MAVEN_OPTS=-Drepo.password=s3cret-216\n"
		e2eHome(t, map[string]string{".mavenrc": tc.rc, ".a": "Z=1\n", ".b": "Z=1\n", ".s": sourced, "alt/.b": sourced})
		unsetenv(t, "MAVEN_OPTS")
		unsetenv(t, "MAVEN_SKIP_RC")
		for _, args := range [][]string{{"export", "--command", mvn}, {"check", "--command", mvn}, {"check", "--format", "json", "--command", mvn},
			{"export", "--command", unknown}, {"check", "--command", unknown}} {
			if tc.bash {
				args[len(args)-1] = bash
			}
			r := cli(t, append(args, dir)...)
			all := r.stdout + r.stderr
			if warned := strings.Contains(all, "jvmup cannot mask its value in Maven's output"); warned != tc.warn {
				t.Errorf("%q, %q: warned %v\n%s", tc.rc, args, warned, all)
			}
			if (!tc.warn || tc.masked) && (strings.Contains(all, "s3cret-216") || !strings.Contains(all, "the value is ***")) {
				t.Errorf("%q, %q:\n%s", tc.rc, args, all)
			}
		}
	}
}
