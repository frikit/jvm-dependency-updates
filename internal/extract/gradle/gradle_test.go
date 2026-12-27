package gradle

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	e := Extractor{}
	if e.Name() != "gradle" || e.Detect(dir) {
		t.Fatal("unexpected name or detection in empty directory")
	}
	for _, file := range []string{"settings.gradle", "build.gradle", "settings.gradle.kts", "build.gradle.kts"} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, file), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if !e.Detect(dir) {
				t.Fatal("build not detected")
			}
		})
	}
}

func TestBuildFailure(t *testing.T) {
	command := fakeTool(t, "fail", "", "")
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log})
	if err == nil || !strings.Contains(err.Error(), "late-message") || strings.Contains(err.Error(), "early-message") || !strings.Contains(log.String(), "early-message") {
		t.Fatalf("unexpected log or error: %v", err)
	}
}

// The tail of Gradle's output in an export error keeps no part of a token
// whose URL the tail cut.
func TestBuildFailureCutsTokenFromTail(t *testing.T) {
	command := fakeTool(t, "print", "", "> Configure project :\nCould not GET 'https://user:"+strings.Repeat("T0K", 3000)+
		"@repo.example/m2/a.pom'.\nBUILD FAILED in 1s\n")
	_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command})
	if err == nil || strings.Contains(err.Error(), "T0K") || !strings.Contains(err.Error(), "BUILD FAILED in 1s") {
		t.Fatalf("error: %.2000v", err)
	}
}

// The integration tests run Gradle with --no-daemon (#55): the wrapper
// takes systemProp.org.gradle.daemon=true of the developer's
// gradle.properties over GRADLE_OPTS, and a daemon would outlive the tests.
// Gradle runs as before otherwise.
func TestNoDaemon(t *testing.T) {
	if integration := os.Getenv("JVMUP_INTEGRATION") == "1"; noDaemon != integration {
		t.Errorf("TestMain: noDaemon %v with JVMUP_INTEGRATION=%q", noDaemon, os.Getenv("JVMUP_INTEGRATION"))
	}
	saved := noDaemon
	t.Cleanup(func() { noDaemon = saved })
	for _, on := range []bool{false, true} {
		noDaemon = on
		command := fakeTool(t, "args", "", "")
		_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command})
		if err == nil || !strings.Contains(err.Error(), "\n:help") {
			t.Fatalf("error: %v", err)
		}
		if got := strings.Contains(err.Error(), "\n--no-daemon\n"); got != on {
			t.Errorf("noDaemon %v: --no-daemon passed %v:\n%v", on, got, err)
		}
	}
}

// A JVM startup line whose quoted password goes on across lines longer
// than the tail keeps, and a build that ends inside userinfo with no @ yet,
// leave the secret out of the error and the log (#46).
func TestBuildFailureHidesSecretsTheTailCuts(t *testing.T) {
	for _, tc := range []struct{ name, content, kept string }{
		{"a value across lines", "Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=\"first\n" +
			strings.Repeat("S3CR3T-S3CR3T-S3CR3T-S3CR3T\n", 400) + "S3CR3T\" -Dhttps.proxyHost=proxy.example\nBUILD FAILED in 1s\n", "BUILD FAILED in 1s"},
		{"userinfo cut short", "> Configure project :\nCould not GET 'https://user:S3CR3T", "Could not GET 'https://***"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := fakeTool(t, "print", "", tc.content)
			var log bytes.Buffer
			_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log})
			if err == nil || strings.Contains(err.Error(), "S3CR3T") || !strings.Contains(err.Error(), tc.kept) {
				t.Errorf("error: %.2000v", err)
			}
			if strings.Contains(log.String(), "S3CR3T") || !strings.Contains(log.String(), tc.kept) {
				t.Errorf("log: %.2000q", log.String())
			}
		})
	}
}

// A build script that resolves a repository password and prints it: the
// verbose log is held until jvmup has read the credentials Gradle
// resolved, then passed on, all of it, without the password; so is the
// error. With jvmup export, which keeps no credentials, too (#46).
func TestVerboseLogWithoutResolvedPassword(t *testing.T) {
	const pass = "Scr1ptPassw0rd"
	for _, skip := range []bool{false, true} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		basic := base64.StdEncoding.EncodeToString([]byte("deployer:" + pass))
		command := fakeTool(t, "credentials", "> Configure project :\nresolved "+pass+" for corp ("+basic+")\nBUILD FAILED\n",
			`[{"id":"corp","url":"https://repo.example/m2","username":"deployer","password":"`+pass+`"}]`)
		var log bytes.Buffer
		_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log, SkipBuildConfig: skip})
		if err == nil || strings.Contains(err.Error(), pass) || strings.Contains(err.Error(), basic) || !strings.Contains(err.Error(), "BUILD FAILED") {
			t.Errorf("export %v: error %v", skip, err)
		}
		if l := log.String(); strings.Contains(l, pass) || strings.Contains(l, basic) || !strings.Contains(l, "resolved *** for corp") || !strings.Contains(l, "BUILD FAILED") {
			t.Errorf("export %v: log %q", skip, l)
		}
	}
}

// The values of the HTTP header, AWS and Ivy password credentials that the
// init script writes to masked.json are masked in the -v log and the
// error, with jvmup export too; they never reach the model (#61).
func TestVerboseLogWithoutOtherCredentials(t *testing.T) {
	const header, aws, ivy = "Hdr-T0ken-61a", "Aws-S3cret-61b", "Ivy-Passw0rd-61c"
	for _, skip := range []bool{false, true} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		t.Setenv("JVMUP_FAKE_FILE", "masked.json")
		command := fakeTool(t, "credentials", "> Configure project :\nheader Bearer "+header+", token "+header+", aws "+aws+", ivy "+ivy+"\nBUILD FAILED\n",
			`[{"header":"Bearer `+header+`"},{"secret":"`+aws+`"},{"username":"ivy","password":"`+ivy+`"}]`)
		var log bytes.Buffer
		_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log, SkipBuildConfig: skip})
		const want = "header ***, token ***, aws ***, ivy ***"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("export %v: error %v", skip, err)
		}
		if l := log.String(); !strings.Contains(l, want) || strings.Contains(l, "jvmup: Gradle") {
			t.Errorf("export %v: log %q", skip, l)
		}
	}
}

// Gradle failed, or was stopped, before the init script wrote what it
// resolved: the values that the build files read by name from the
// environment, Gradle properties and system properties are masked as well,
// but not a path, and the log and the error say that the output may still
// show a secret (#61).
func TestUnreportedRunMasksWhatTheBuildReads(t *testing.T) {
	const env, prop, sys = "Env-Valu3-61", "Prop-Valu3-61", "Sys-Valu3-61"
	// Gradle reads gradle.properties as ISO-8859-1.
	const latin = "Lat\u00e9n-Valu3-61"
	for _, stopped := range []bool{false, true} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		dir, userHome := t.TempDir(), t.TempDir()
		writeFile(t, filepath.Join(dir, "settings.gradle"), "println System.getProperty('corp.sys')\n")
		writeFile(t, filepath.Join(dir, "app", "build.gradle.kts"), `val pw = System.getenv("JVMUP_T_CORP_PW") + findProperty("corpPw") + System.getenv("JVMUP_T_DIR") + property("latinPw")`+"\n")
		writeFile(t, filepath.Join(userHome, "gradle.properties"), "corpPw="+prop+"\nlatinPw=Lat\xe9n-Valu3-61\n")
		t.Setenv("GRADLE_USER_HOME", userHome)
		t.Setenv("GRADLE_OPTS", "-Dcorp.sys="+sys)
		t.Setenv("JVMUP_T_CORP_PW", env)
		t.Setenv("JVMUP_T_DIR", dir)
		t.Setenv("JVMUP_FAKE_UNREPORTED", "1")
		ctx := t.Context()
		if stopped {
			t.Setenv("JVMUP_FAKE_SLEEP", "1")
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
		}
		command := fakeTool(t, "credentials", "read "+env+" "+prop+" "+sys+" "+latin+" in "+dir+"\n", "")
		var log bytes.Buffer
		_, err := (Extractor{}).Extract(ctx, dir, extract.Options{Command: command, Log: &log})
		masked := "read *** *** *** *** in " + dir + "\n"
		note := "jvmup: Gradle failed before it reported the repository credentials it resolved;"
		if stopped {
			note = "jvmup: Gradle was stopped before it reported the repository credentials it resolved;"
		}
		if err == nil || !strings.Contains(err.Error(), masked) || !strings.Contains(err.Error(), note) {
			t.Errorf("stopped %v: error %v", stopped, err)
		}
		if l := log.String(); !strings.Contains(l, masked) || !strings.HasPrefix(l[strings.Index(l, masked)+len(masked):], note) {
			t.Errorf("stopped %v: log %q", stopped, l)
		}
	}
}

// Gradle was stopped while it configured an included build, outside the
// build's directory, that only jvmup's :help configures: the main build had
// reported its credentials, the included build had not. What the included
// build's scripts read is masked, and the log says so (#61).
func TestStoppedInForcedIncludedBuild(t *testing.T) {
	const secret = "Incl-Valu3-61"
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir, included, userHome := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(dir, "settings.gradle"), "includeBuild '"+filepath.ToSlash(included)+"'\n")
	writeFile(t, filepath.Join(included, "build.gradle"), "println System.getenv('JVMUP_T_INCLUDED_PW')\n")
	t.Setenv("GRADLE_USER_HOME", userHome)
	t.Setenv("JVMUP_T_INCLUDED_PW", secret)
	t.Setenv("JVMUP_FAKE_SLEEP", "1")
	model, _ := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "root": dir, "modules": []map[string]string{{"name": ":"}},
		"includedBuilds": []map[string]string{{"name": "incl", "dir": included}}, "forcedBuilds": []string{"incl"}})
	t.Setenv("JVMUP_FAKE_MODEL", string(model))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	command := fakeTool(t, "credentials", "> Configure project :incl\n"+secret+"\n", "[]")
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(ctx, dir, extract.Options{Command: command, Log: &log})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("error %v", err)
	}
	if l := log.String(); strings.Contains(l, secret) || !strings.Contains(l, "jvmup: Gradle was stopped before it reported") {
		t.Errorf("log %q", l)
	}
}

// Gradle failed after the main build wrote the proxy file, and an
// included build that Gradle had started to configure wrote no export: what
// its build files read is masked and the log says that it had not reported,
// whether the main build's export was written (kept, with a warning) or
// not (the export fails, and its error is masked too) (#101).
func TestUnreportedIncludedBuild(t *testing.T) {
	const secret = "Incl-Valu3-101"
	for _, exported := range []bool{true, false} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		dir, included, userHome := t.TempDir(), t.TempDir(), t.TempDir()
		writeFile(t, filepath.Join(dir, "settings.gradle"), "includeBuild '"+filepath.ToSlash(included)+"'\n")
		writeFile(t, filepath.Join(included, "build.gradle"), "println System.getenv('JVMUP_T_INCLUDED_PW')\n")
		t.Setenv("GRADLE_USER_HOME", userHome)
		t.Setenv("JVMUP_T_INCLUDED_PW", secret)
		t.Setenv("JVMUP_FAKE_FILE", "started-0123.json")
		model := ""
		if exported {
			data, _ := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "root": dir, "modules": []map[string]string{{"name": ":"}},
				"includedBuilds": []map[string]string{{"name": "incl", "dir": included}}, "forcedBuilds": []string{"incl"}})
			model = string(data)
		}
		t.Setenv("JVMUP_FAKE_MODEL", model)
		started, _ := json.Marshal(map[string]string{"dir": included})
		command := fakeTool(t, "credentials", "> Configure project :incl\n"+secret+"\n", string(started))
		var log bytes.Buffer
		p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command, Log: &log})
		name := "included build incl"
		if !exported {
			name = "included build " + filepath.Base(included)
		}
		note := "jvmup: Gradle failed before " + name + " reported the repository credentials it resolved"
		if exported {
			if err != nil || len(p.Warnings) == 0 {
				t.Errorf("exported: project %+v, error %v", p, err)
			}
		} else if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), note) {
			t.Errorf("error %v", err)
		}
		if l := log.String(); strings.Contains(l, secret) || !strings.Contains(l, note) {
			t.Errorf("exported %v: log %q", exported, l)
		}
	}
}

// The builds that Gradle started to configure and that wrote no export,
// named as the main build's export names them, else after their
// directory, or buildSrc, also in a folder whose name holds [ ] (#101). A
// build exported with its root project moved is matched by its settings
// directory; one that finished without a failure of its own is masked but
// not named (#117).
func TestUnreportedBuilds(t *testing.T) {
	// A folder name that filepath.Glob would read as a pattern.
	out, base := filepath.Join(t.TempDir(), "team[1]"), t.TempDir()
	done, renamed, other, buildSrc := filepath.Join(base, "done"), filepath.Join(base, "renamed"), filepath.Join(base, "other"), filepath.Join(base, "app", "buildSrc")
	moved, quiet := filepath.Join(base, "moved"), filepath.Join(base, "quiet")
	write := func(name string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(out, name), string(data))
	}
	for i, d := range []string{done, renamed, other, buildSrc, moved, quiet} {
		write(fmt.Sprintf("started-%d.json", i), map[string]string{"dir": d})
	}
	write("started-bad.json", map[string]string{})
	write("finished-5.json", map[string]string{"dir": quiet})
	write("nested-1.json", map[string]any{"schemaVersion": 1, "tool": "gradle", "root": filepath.Join(moved, "core"), "settingsDir": moved,
		"modules": []map[string]string{{"name": ":"}}})
	write("model.json", map[string]any{"schemaVersion": 1, "tool": "gradle", "root": base, "modules": []map[string]string{{"name": ":"}},
		"includedBuilds": []map[string]string{{"name": "lib", "dir": renamed}}})
	write("nested-0.json", map[string]any{"schemaVersion": 1, "tool": "gradle", "root": done, "modules": []map[string]string{{"name": ":"}}})
	names, dirs, err := unreportedBuilds(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"included build lib", "included build other", "buildSrc"}; !slices.Equal(names, want) {
		t.Errorf("names %q, want %q", names, want)
	}
	if want := []string{renamed, other, buildSrc, quiet}; !slices.Equal(dirs, want) {
		t.Errorf("dirs %q, want %q", dirs, want)
	}
	if names, dirs, err := unreportedBuilds(t.TempDir()); names != nil || dirs != nil || err != nil {
		t.Errorf("no started builds: %q %q %v", names, dirs, err)
	}
}

// Gradle was stopped before the main build reported, in an included build
// that the settings script includes by a path jvmup cannot read: Gradle
// had started to configure it, and what it reads is masked (#101).
func TestStoppedInDynamicIncludedBuild(t *testing.T) {
	const secret = "Dyn-Valu3-101"
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir, included, userHome := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(dir, "settings.gradle"), "includeBuild(System.getenv('JVMUP_T_DIR'))\n")
	writeFile(t, filepath.Join(included, "build.gradle"), "println System.getenv('JVMUP_T_DYNAMIC_PW')\n")
	t.Setenv("GRADLE_USER_HOME", userHome)
	t.Setenv("JVMUP_T_DYNAMIC_PW", secret)
	t.Setenv("JVMUP_FAKE_SLEEP", "1")
	t.Setenv("JVMUP_FAKE_FILE", "started-0123.json")
	started, _ := json.Marshal(map[string]string{"dir": included})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	command := fakeTool(t, "credentials", "> Configure project :dyn\n"+secret+"\n", string(started))
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(ctx, dir, extract.Options{Command: command, Log: &log})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("error %v", err)
	}
	if l := log.String(); strings.Contains(l, secret) || !strings.Contains(l, "jvmup: Gradle was stopped before it reported") {
		t.Errorf("log %q", l)
	}
}

// failListing makes every listing of a folder fail after it read the
// entries not named in hide, as os.ReadDir does when it fails part way.
func failListing(t *testing.T, hide ...string) {
	t.Helper()
	readDir = func(dir string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool { return slices.Contains(hide, e.Name()) })
		return entries, errors.New("listing broke off")
	}
	t.Cleanup(func() { readDir = os.ReadDir })
}

// The folder Gradle's export was written to could not be listed whole,
// after a run that worked or failed: the files found are still read, and
// the main build's credentials.json is looked for by name, so the
// credentials Gradle reported there are masked; what every build Gradle
// started reads by name is masked too, an included build that wrote its
// export included, since a file not found may have held a secret the build
// printed, and the log says so. The export fails rather than leave out the
// nested builds' modules; a failed run's error quotes the masked tail
// (#130).
func TestUnlistedExportFolder(t *testing.T) {
	const env, incl, pass = "List-Valu3-130", "Incl-Valu3-130", "Cred-Passw0rd-130"
	for _, ok := range []bool{true, false} {
		t.Run(fmt.Sprint("ok=", ok), func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			failListing(t, "credentials.json")
			dir, included, userHome := t.TempDir(), t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(dir, "build.gradle"), "println System.getenv('JVMUP_T_LIST_PW')\n")
			writeFile(t, filepath.Join(included, "build.gradle"), "println System.getenv('JVMUP_T_INCL_PW')\n")
			t.Setenv("GRADLE_USER_HOME", userHome)
			t.Setenv("JVMUP_T_LIST_PW", env)
			t.Setenv("JVMUP_T_INCL_PW", incl)
			model, _ := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "root": dir, "modules": []map[string]string{{"name": ":"}}})
			t.Setenv("JVMUP_FAKE_MODEL", string(model))
			started, _ := json.Marshal(map[string]string{"dir": included})
			nested, _ := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "root": included, "modules": []map[string]string{{"name": ":"}}})
			files, _ := json.Marshal(map[string]string{"started-1.json": string(started), "nested-1.json": string(nested)})
			t.Setenv("JVMUP_FAKE_FILES", string(files))
			t.Setenv("JVMUP_FAKE_OK", map[bool]string{true: "1", false: ""}[ok])
			command := fakeTool(t, "credentials", "read "+env+" "+incl+" and "+pass+"\n",
				`[{"id":"corp","url":"https://repo.example/m2","username":"deployer","password":"`+pass+`"}]`)
			var log bytes.Buffer
			_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command, Log: &log})
			const masked = "read *** *** and ***\n"
			if err == nil || strings.Contains(err.Error(), env) || strings.Contains(err.Error(), incl) || strings.Contains(err.Error(), pass) {
				t.Fatalf("error %v", err)
			}
			if ok && !strings.Contains(err.Error(), "list jvmup's Gradle export folder: listing broke off") {
				t.Errorf("error %v", err)
			}
			if !ok && (!strings.Contains(err.Error(), "exit status 1") || !strings.Contains(err.Error(), masked)) {
				t.Errorf("error %v", err)
			}
			note := strings.TrimSuffix(extract.UnreadNote("Gradle"), "\n")
			if l := log.String(); !strings.Contains(l, masked+note) {
				t.Errorf("log %q", l)
			}
		})
	}
}

// A proxy file that Gradle wrote but jvmup cannot read may hold a proxy
// password: what the build reads is masked, and the log says so (#130).
func TestUnreadProxyFile(t *testing.T) {
	const env = "Prox-Valu3-130"
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir, userHome := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(dir, "build.gradle"), "println System.getenv('JVMUP_T_PROXY_PW')\n")
	t.Setenv("GRADLE_USER_HOME", userHome)
	t.Setenv("JVMUP_T_PROXY_PW", env)
	t.Setenv("JVMUP_FAKE_FILES", `{"proxy.json":"{not json"}`)
	command := fakeTool(t, "credentials", "read "+env+"\n", "[]")
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command, Log: &log})
	if err == nil || strings.Contains(err.Error(), env) {
		t.Errorf("error %v", err)
	}
	note := strings.TrimSuffix(extract.UnreadNote("Gradle"), "\n")
	if l := log.String(); !strings.Contains(l, "read ***\n"+note) {
		t.Errorf("log %q", l)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The project's wrapper runs instead of gradle on PATH; stubs for both
// platforms keep a real Gradle out of this test.
func TestWrapperRuns(t *testing.T) {
	dir := t.TempDir()
	for name, script := range map[string]string{
		"gradlew":     "#!/bin/sh\necho wrapper-ran >&2\nexit 7\n",
		"gradlew.bat": "@echo off\r\necho wrapper-ran 1>&2\r\nexit /b 7\r\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err == nil || !strings.Contains(err.Error(), "wrapper-ran") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGradleCommand(t *testing.T) {
	plain, both, repo := t.TempDir(), t.TempDir(), t.TempDir()
	for _, name := range []string{"gradlew", "gradlew.bat"} {
		if err := os.WriteFile(filepath.Join(both, name), nil, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	app := filepath.Join(repo, "builds", "app")
	if err := os.MkdirAll(app, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		root, override, goos, want, wantDir string
	}{
		{plain, "", "linux", "gradle", ""},
		{plain, "", "windows", "gradle", ""},
		{both, "", "darwin", filepath.Join(both, "gradlew"), both},
		{both, "", "windows", filepath.Join(both, "gradlew.bat"), both},
		{both, "custom", "linux", "custom", ""},
		// A build in a subdirectory runs the repository's wrapper.
		{app, "", "linux", filepath.Join(repo, "gradlew"), repo},
		{app, "", "windows", filepath.Join(repo, "gradlew.bat"), repo},
		{app, "custom", "linux", "custom", ""},
	} {
		if got, dir := gradleCommand(tc.root, tc.override, tc.goos); got != tc.want || dir != tc.wantDir {
			t.Errorf("gradleCommand(%s, %q, %s) = %q, %q, want %q, %q", tc.root, tc.override, tc.goos, got, dir, tc.want, tc.wantDir)
		}
	}
}

// A build in a subdirectory runs the wrapper of the repository root in its
// own directory, as ./gradlew -p app does.
func TestParentWrapperRuns(t *testing.T) {
	repo := t.TempDir()
	app := filepath.Join(repo, "app")
	for name, content := range map[string]string{
		".git/HEAD":           "ref: refs/heads/main\n",
		"gradlew":             "#!/bin/sh\necho \"parent-wrapper-ran in $(pwd)\" >&2\nexit 7\n",
		"gradlew.bat":         "@echo off\r\necho parent-wrapper-ran in %CD% 1>&2\r\nexit /b 7\r\n",
		"app/settings.gradle": "",
	} {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := (Extractor{}).Extract(t.Context(), app, extract.Options{})
	if err == nil || !strings.Contains(err.Error(), "parent-wrapper-ran in ") || !strings.Contains(err.Error(), string(filepath.Separator)+"app") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// The wrapper row comes from the repository root's wrapper, which ran, and
// no warning is given.
func TestParentWrapperModel(t *testing.T) {
	repo := t.TempDir()
	app := filepath.Join(repo, "app")
	properties := filepath.Join(repo, "gradle", "wrapper", "gradle-wrapper.properties")
	for _, dir := range []string{filepath.Join(repo, ".git"), app, filepath.Dir(properties)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(properties, []byte("distributionUrl=https\\://services.gradle.org/distributions/gradle-9.9.3-bin.zip\n"), 0600); err != nil {
		t.Fatal(err)
	}
	model, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "toolVersion": "9.9.3", "root": app, "modules": []map[string]any{{"name": ":"}}})
	if err != nil {
		t.Fatal(err)
	}
	exe := fakeTool(t, "write", "-Djvmup.out=", string(model))
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "gradlew"), data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "gradlew.bat"), []byte("@\""+exe+"\" %*\r\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p, err := (Extractor{}).Extract(t.Context(), app, extract.Options{SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 0 || len(p.Modules) != 2 || p.Modules[1].Name != wrapperModuleName {
		t.Fatalf("warnings %q, modules %+v", p.Warnings, p.Modules)
	}
	if d := p.Modules[1].Dependencies[0]; d.Version != "9.9.3" || d.Source.File != properties {
		t.Errorf("wrapper row %+v, source %+v", d, d.Source)
	}
	// --command: the build still declares the wrapper's version; no warning.
	p, err = (Extractor{}).Extract(t.Context(), app, extract.Options{Command: exe, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 0 || len(p.Modules) != 2 || p.Modules[1].Dependencies[0].Source.File != properties {
		t.Errorf("with --command: warnings %q, modules %+v", p.Warnings, p.Modules)
	}
}

// Without a wrapper the warning names the Gradle on PATH and its version.
func TestPathGradleWarning(t *testing.T) {
	bin, repo := t.TempDir(), t.TempDir()
	name := "gradle"
	if runtime.GOOS == "windows" {
		name = "gradle.bat"
	}
	if err := os.WriteFile(filepath.Join(bin, name), nil, 0700); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(repo, "app")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, tc := range []struct {
		root, version, goos, want string
	}{
		{app, "9.9.4", "linux", "no Gradle wrapper (gradlew) in " + app + " or a parent directory up to " + repo +
			"; jvmup ran the gradle on PATH (" + filepath.Join(bin, name) + "), Gradle 9.9.4, which may not be the Gradle version the project builds with"},
		{repo, "", "windows", "no Gradle wrapper (gradlew.bat) in " + repo +
			"; jvmup ran the gradle on PATH (" + filepath.Join(bin, name) + "), which may not be the Gradle version the project builds with"},
		{bin, "8.5", "linux", "no Gradle wrapper (gradlew) in " + bin +
			"; jvmup ran the gradle on PATH (" + filepath.Join(bin, name) + "), Gradle 8.5, which may not be the Gradle version the project builds with"},
	} {
		if got := pathGradleWarning(tc.root, tc.version, tc.goos); got != tc.want {
			t.Errorf("pathGradleWarning(%s) =\n%s\nwant\n%s", tc.root, got, tc.want)
		}
	}
}

// A Gradle daemon may keep the output pipe open after the client exits.
func TestOutputHeldOpenAfterSuccess(t *testing.T) {
	dir := t.TempDir()
	model, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "toolVersion": "9.0", "root": dir, "modules": []map[string]any{{"name": ":"}}})
	if err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "write", "-Djvmup.out=", string(model))
	leakOutput(t)
	within(t, 30*time.Second, func() {
		p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
		if err != nil || p.ToolVersion != "9.0" {
			t.Errorf("project %+v, err %v", p, err)
		}
	})
}

// Gradle may fail after the export was written, while configuring the
// included builds that only jvmup asked for. That failure is a warning.
func TestFailureAfterExport(t *testing.T) {
	for _, tc := range []struct {
		name   string
		forced []string
		ok     bool
	}{
		{"included builds configured for jvmup", []string{"legacy"}, true},
		{"no included builds configured for jvmup", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			model, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "root": dir,
				"modules": []map[string]any{{"name": ":"}}, "forcedBuilds": tc.forced})
			if err != nil {
				t.Fatal(err)
			}
			command := fakeTool(t, "write", "-Djvmup.out=", string(model))
			t.Setenv("JVMUP_FAKE_EXIT", "1")
			p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command})
			if !tc.ok {
				if err == nil {
					t.Fatalf("no error, project %+v", p)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "while configuring included builds legacy") {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

func TestParseModel(t *testing.T) {
	const valid = `{"schemaVersion":1,"tool":"gradle","toolVersion":"8.5","root":"/fixture","modules":[{"name":":","dependencies":[]}]}`
	m, err := parseModel([]byte(valid))
	if err != nil || m.ToolVersion != "8.5" || len(m.Modules) != 1 || m.Modules[0].Name != ":" {
		t.Fatalf("model %v, err %v", m, err)
	}
	// The init script writes content filters in the model's shape.
	const filtered = `{"schemaVersion":1,"tool":"gradle","root":"/fixture","modules":[{"name":":","dependencies":[],"repositories":[` +
		`{"id":"google","url":"https://google.invalid/","content":{"include":[{"group":"com.android","match":"subgroups"}],` +
		`"exclude":[{"group":"org\\.jetbrains.*","artifact":".*-for-ide","match":"regex"}],"snapshotsOnly":true}}]}]}`
	m, err = parseModel([]byte(filtered))
	want := &model.RepositoryContent{Include: []model.ContentRule{{Group: "com.android", Match: model.MatchSubgroups}},
		Exclude: []model.ContentRule{{Group: `org\.jetbrains.*`, Artifact: ".*-for-ide", Match: model.MatchRegex}}, SnapshotsOnly: true}
	if err != nil || !reflect.DeepEqual(m.Modules[0].Repositories[0].Content, want) {
		t.Fatalf("model %v, err %v", m, err)
	}
	for _, invalid := range []string{"null", "{}", valid + " garbage", strings.Replace(valid, `"schemaVersion":1`, `"schemaVersion":2`, 1)} {
		if _, err := parseModel([]byte(invalid)); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}

func fixtureModules(t *testing.T, fixture string) map[string]model.Module {
	t.Helper()
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "testdata", "gradle-"+fixture))
	if err != nil {
		t.Fatal(err)
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != dir || p.SchemaVersion != 1 || p.Tool != "gradle" || p.ToolVersion == "" {
		t.Fatalf("invalid model header: %+v", p)
	}
	modules := map[string]model.Module{}
	for _, m := range p.Modules {
		modules[m.Name] = m
		for _, d := range m.Dependencies {
			if d.Kind == "build" && strings.HasSuffix(d.Artifact, ".gradle.plugin") {
				t.Errorf("plugin reported twice: %+v", d)
			}
		}
	}
	return modules
}

func wantDependency(t *testing.T, m model.Module, group, artifact, version, scope, kind string) {
	t.Helper()
	for _, d := range m.Dependencies {
		if d.Group == group && d.Artifact == artifact && d.Version == version && d.Scope == scope && d.Kind == kind && d.UncheckedReason == "" {
			return
		}
	}
	t.Errorf("missing %s:%s:%s (%s, %s) in module %+v", group, artifact, version, scope, kind, m)
}

func wantRepository(t *testing.T, repos []model.Repository, id, url string) {
	t.Helper()
	for _, r := range repos {
		if r.ID == id && strings.TrimSuffix(r.URL, "/") == strings.TrimSuffix(url, "/") {
			return
		}
	}
	t.Errorf("missing repository %s %s in %v", id, url, repos)
}

func TestIntegrationKotlin(t *testing.T) {
	modules := fixtureModules(t, "kotlin")
	if len(modules) != 4 || modules[":"].Name != ":" || len(modules[":"].Dependencies) != 0 {
		t.Fatalf("unexpected modules: %+v", modules)
	}
	wantDependency(t, modules[wrapperModuleName], "org.gradle", "gradle-tooling-api", "8.5", "", "build")
	app := modules[":app"]
	wantDependency(t, app, "org.jetbrains.kotlin.jvm", "org.jetbrains.kotlin.jvm.gradle.plugin", "2.2.10", "plugins", "plugin")
	wantDependency(t, app, "org.jetbrains.kotlin", "kotlin-stdlib", "2.2.10", "api", "language")
	wantDependency(t, app, "com.fasterxml.jackson", "jackson-bom", "2.15.0", "implementation", "bom")
	wantDependency(t, app, "org.junit.jupiter", "junit-jupiter", "5.9.0", "testImplementation", "library")
	wantDependency(t, modules[":lib"], "org.apache.commons", "commons-lang3", "3.12.0", "api", "library")
	if len(app.Dependencies) != 4 {
		t.Errorf("unexpected Kotlin toolchain dependencies: %+v", app.Dependencies)
	}
	catalog, err := filepath.Abs("../../../testdata/gradle-kotlin/gradle/libs.versions.toml")
	if err != nil {
		t.Fatal(err)
	}
	catalogLines := map[string]int{"org.jetbrains.kotlin.jvm.gradle.plugin": 2, "jackson-bom": 3, "junit-jupiter": 4}
	for _, d := range app.Dependencies {
		line := catalogLines[d.Artifact]
		if line != 0 && (d.Source == nil || d.Source.File != catalog || d.Source.Line != line) {
			t.Errorf("source for %s = %+v, want %s:%d", d.Artifact, d.Source, catalog, line)
		}
	}
	wantRepository(t, app.Repositories, "MavenRepo", "https://repo.maven.apache.org/maven2/")
	wantRepository(t, app.PluginRepositories, "gradlePluginPortal", "https://plugins.gradle.org/m2/")
}

func TestIntegrationGroovy(t *testing.T) {
	root := fixtureModules(t, "groovy")[":"]
	wantDependency(t, root, "com.github.ben-manes.versions", "com.github.ben-manes.versions.gradle.plugin", "0.52.0", "plugins", "plugin")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "api,testImplementation", "library")
	wantDependency(t, root, "commons-io", "commons-io", "2.15.0", "classpath", "build")
	wantDependency(t, root, "com.fasterxml.jackson", "jackson-bom", "2.15.0", "implementation", "bom")
	if len(root.Dependencies) != 4 {
		t.Errorf("duplicate declarations: %+v", root.Dependencies)
	}
	wantRepository(t, root.Repositories, "custom", "https://maven.google.com/")
	wantRepository(t, root.Repositories, "MavenRepo", "https://repo.maven.apache.org/maven2/")
	wantRepository(t, root.PluginRepositories, "fixturePlugins", "https://plugins.gradle.org/m2/")
}

// Content filters reach the model; only the rules it cannot express leave
// dependencies unchecked. A buildscript classpath whose repositories are not
// the plugin repositories is a module of its own, with those repositories and
// their filters.
func TestContentFilterRepositories(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	for file, content := range map[string]string{
		"settings.gradle": "rootProject.name='legacy'",
		"build.gradle": `buildscript {
            repositories {
                mavenCentral { content { excludeGroup 'private.example' } }
                maven {
                    name = 'pinned'
                    url = uri('https://repo.maven.apache.org/maven2/')
                    content { includeVersion 'commons-codec', 'commons-codec', '1.16.0' }
                }
            }
            dependencies { classpath 'commons-io:commons-io:2.15.0', 'commons-codec:commons-codec:1.16.0' }
        }
        plugins { id 'java' }
        repositories {
            mavenCentral { content { excludeGroup 'private.example' } }
            maven { url = uri('https://private.example/maven/') }
        }
        dependencies { implementation 'private.example:internal:1.0' }`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Modules) < 2 || p.Modules[0].Name != ":" || p.Modules[1].Name != ": (buildscript)" {
		t.Fatalf("modules %s", mustJSON(t, p.Modules))
	}
	m, build := p.Modules[0], p.Modules[1]
	if len(m.Dependencies) != 1 {
		t.Fatalf("unexpected dependencies: %v", m.Dependencies)
	}
	wantUnchecked(t, m, "private.example", "internal", "")
	if len(build.Dependencies) != 2 || len(build.Repositories) != 0 {
		t.Errorf("buildscript module %s", mustJSON(t, build))
	}
	wantDependency(t, build, "commons-io", "commons-io", "2.15.0", "classpath", "build")
	wantUnchecked(t, build, "commons-io", "commons-io", "")
	wantUnchecked(t, build, "commons-codec", "commons-codec", "Repository pinned content filter selects versions")
	codec := []model.ContentRule{{Group: "commons-codec", Artifact: "commons-codec"}}
	wantBuild := []model.Repository{
		{ID: "MavenRepo", URL: "https://repo.maven.apache.org/maven2/", Content: &model.RepositoryContent{Exclude: []model.ContentRule{{Group: "private.example"}}}},
		{ID: "pinned", URL: "https://repo.maven.apache.org/maven2/", Content: &model.RepositoryContent{Include: codec, Versioned: codec}},
		// Gradle's own, for the plugins {} block.
		{ID: "Gradle Central Plugin Repository", URL: "https://plugins.gradle.org/m2"},
	}
	if !reflect.DeepEqual(build.PluginRepositories, wantBuild) {
		t.Errorf("buildscript repositories %s", mustJSON(t, build.PluginRepositories))
	}
	want := []model.Repository{
		{ID: "MavenRepo", URL: "https://repo.maven.apache.org/maven2/", Content: &model.RepositoryContent{Exclude: []model.ContentRule{{Group: "private.example"}}}},
		{ID: "maven", URL: "https://private.example/maven/"},
	}
	if !reflect.DeepEqual(m.Repositories, want) {
		t.Errorf("repositories %s", mustJSON(t, m.Repositories))
	}
}

// The plugin repositories of the settings, which Gradle adds to a
// buildscript's repositories in wrappers once a plugins {} block applied a
// plugin, serve the buildscript classpath too, with their credentials and
// the content filters of the wrappers: an exclusiveContent of the buildscript
// keeps its groups from them (#267).
func TestBuildscriptPluginRepositories(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	var mu sync.Mutex
	var asked []string
	files := http.FileServer(http.Dir(filepath.Join(dir, "repos")))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		files.ServeHTTP(w, r)
	}))
	defer server.Close()
	content := map[string]string{}
	publish := func(repo, group string, versions ...string) {
		base := "repos/" + repo + "/com/example/" + group + "/lib/"
		list := ""
		for _, v := range versions {
			list += "<version>" + v + "</version>"
			content[base+v+"/lib-"+v+".pom"] = `<project><modelVersion>4.0.0</modelVersion><groupId>com.example.` + group +
				`</groupId><artifactId>lib</artifactId><version>` + v + `</version><packaging>pom</packaging></project>`
		}
		content[base+"maven-metadata.xml"] = `<metadata><groupId>com.example.` + group +
			`</groupId><artifactId>lib</artifactId><versioning><versions>` + list + `</versions></versioning></metadata>`
	}
	publish("own", "own", "1.0", "1.1")
	publish("plug", "plug", "1.0", "1.2")
	// A newer version that Gradle never sees where the group is exclusive.
	publish("plug", "own", "1.0", "6.6")
	repo := func(name string) string {
		return "maven { name = '" + name + "'; url = uri('" + server.URL + "/" + name + "'); allowInsecureProtocol = true }\n"
	}
	// corp is asked for no dependency of the build.
	content["settings.gradle"] = `pluginManagement { repositories {
            ` + repo("plug") + `
            maven {
                name = 'corp'
                url = uri('https://repo.example/plugins')
                credentials { username = 'reader'; password = 'made-up' }
                content { includeGroup 'com.example.corp' }
                mavenContent { releasesOnly() }
            }
        } }
        rootProject.name = 'wrapped'
        include 'own', 'none', 'without', 'exclusive'`
	content["build.gradle"] = ""
	content["own/build.gradle"] = `buildscript {
            repositories { ` + repo("own") + ` }
            dependencies { classpath 'com.example.own:lib:1.0', 'com.example.plug:lib:1.0' }
        }
        plugins { id 'java' }`
	// No repositories of its own.
	content["none/build.gradle"] = `buildscript { dependencies { classpath 'com.example.plug:lib:1.0' } }
        plugins { id 'java' }`
	// No plugins {} block: Gradle adds nothing.
	content["without/build.gradle"] = `buildscript {
            repositories { ` + repo("own") + ` }
            dependencies { classpath 'com.example.own:lib:1.0' }
        }`
	content["exclusive/build.gradle"] = `buildscript {
            repositories { exclusiveContent {
                forRepository { ` + repo("own") + ` }
                filter { includeGroup 'com.example.own' }
            } }
            dependencies { classpath 'com.example.own:lib:1.0', 'com.example.plug:lib:1.0' }
        }
        plugins { id 'java' }`
	for file, text := range content {
		path := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p.Modules = slices.DeleteFunc(p.Modules, func(m model.Module) bool {
		return m.Name == wrapperModuleName || len(m.Dependencies) == 0
	})
	rules := func(groups ...string) (rules []model.ContentRule) {
		for _, g := range groups {
			rules = append(rules, model.ContentRule{Group: "com.example." + g})
		}
		return rules
	}
	own := model.Repository{ID: "own", URL: server.URL + "/own"}
	plug := model.Repository{ID: "plug", URL: server.URL + "/plug"}
	// Gradle 8.5 leaves releasesOnly() out of the copy that the script reads.
	releases := !strings.HasPrefix(p.ToolVersion, "8.")
	corp := model.Repository{ID: "corp", URL: "https://repo.example/plugins",
		Content: &model.RepositoryContent{Include: rules("corp"), ReleasesOnly: releases}}
	// What exclusiveContent makes of the three.
	only, plugWithout, corpWithout := own, plug, corp
	only.Content = &model.RepositoryContent{Include: rules("own")}
	plugWithout.Content = &model.RepositoryContent{Exclude: rules("own")}
	corpWithout.Content = &model.RepositoryContent{Include: rules("corp"), Exclude: rules("own"), ReleasesOnly: releases}
	want := map[string][]model.Repository{
		":own (buildscript)":       {own, plug, corp},
		":none":                    {plug, corp},
		":without (buildscript)":   {own},
		":exclusive (buildscript)": {only, plugWithout, corpWithout},
	}
	got := map[string][]model.Repository{}
	for _, m := range p.Modules {
		got[m.Name] = m.PluginRepositories
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %s\nwant %s", mustJSON(t, got), mustJSON(t, want))
	}
	if !slices.ContainsFunc(p.Build.Credentials, func(c model.Credential) bool {
		return c.RepositoryID == "corp" && c.Username == "reader" && c.Password == "made-up"
	}) {
		t.Error("no credentials for corp")
	}

	// updates checks the modules and returns the latest version of each
	// dependency, and what the check asked the server for.
	updates := func(modules ...model.Module) (map[string]string, string) {
		mu.Lock()
		asked = nil
		mu.Unlock()
		checked := *p
		checked.Modules = modules
		report := check.Run(t.Context(), &checked, check.Options{MetadataClient: metadata.NewClient(metadata.Options{HomeDir: t.TempDir()})})
		latest := map[string]string{}
		for _, r := range report.Results {
			latest[r.Module+" "+r.Dependency.Group] = r.Status + " " + r.Latest + " " + r.RepositoryID
		}
		mu.Lock()
		defer mu.Unlock()
		return latest, strings.Join(asked, "\n")
	}
	latest, _ := updates(p.Modules...)
	if want := map[string]string{
		":own (buildscript) com.example.own":        "outdated 6.6 plug",
		":own (buildscript) com.example.plug":       "outdated 1.2 plug",
		":none com.example.plug":                    "outdated 1.2 plug",
		":without (buildscript) com.example.own":    "outdated 1.1 own",
		":exclusive (buildscript) com.example.own":  "outdated 1.1 own",
		":exclusive (buildscript) com.example.plug": "outdated 1.2 plug",
	}; !reflect.DeepEqual(latest, want) {
		t.Errorf("rows %v\nwant %v", latest, want)
	}
	for _, m := range p.Modules {
		if m.Name != ":exclusive (buildscript)" {
			continue
		}
		_, requests := updates(m)
		if strings.Contains(requests, "/plug/com/example/own/") || !strings.Contains(requests, "/own/com/example/own/") {
			t.Errorf("the check asked for\n%s", requests)
		}
	}
}

// A repository jvmup does not search (Ivy) is named, so that a dependency
// the others do not have is not called missing; not one whose content filter
// admits none of the project's dependencies, nor a local one (#277).
func TestUnsearchedRepositories(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	const deps = `
        apply plugin: 'java'
        dependencies { implementation 'com.example.nowhere:lib:1.0' }`
	for file, content := range map[string]string{
		"settings.gradle": `pluginManagement { repositories {
            gradlePluginPortal()
            ivy { name = 'corpPlugins'; url = uri('https://repo.example/plugins'); content { excludeGroupByRegex 'com[.]github[.].*' } }
        } }
        rootProject.name='unsearched'
        include 'node', 'local', 'only', 'exclusive'`,
		"build.gradle": `buildscript {
            repositories {
                ivy { name = 'corpBuild'; url = uri('https://repo.example/build'); content { includeVersion 'commons-io', 'commons-io', '1' } }
                mavenCentral()
            }
            dependencies { classpath 'commons-io:commons-io:2.15.0' }
        }
        plugins { id 'com.github.ben-manes.versions' version '0.52.0' }
        repositories {
            ivy { name = 'corpIvy'; url = uri('https://repo.example/ivy') }
            ivy { name = 'patterns'; artifactPattern 'https://repo.example/[module]-[revision].[ext]' }
            mavenCentral()
        }` + deps,
		"node/build.gradle": `repositories {
            ivy { name = 'node'; url = uri('https://nodejs.org/dist'); content { includeModule 'org.nodejs', 'node' } }
            mavenCentral()
        }` + deps,
		"local/build.gradle": `repositories {
            flatDir { dirs 'libs' }
            ivy { url = uri('repo') }
            mavenCentral()
        }` + deps,
		// Gradle never asks corpPlugins for the group that is exclusive here.
		"exclusive/build.gradle": `buildscript {
            repositories { exclusiveContent {
                forRepository { mavenCentral() }
                filter { includeGroup 'commons-io' }
            } }
            dependencies { classpath 'commons-io:commons-io:2.15.0' }
        }
        plugins { id 'java' }`,
		"only/build.gradle": `repositories { ivy { name = 'corpIvy'; url = uri('https://repo.example/ivy') } }` + deps,
	} {
		path := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	for _, m := range p.Modules {
		got[m.Name] = [2]string{m.RepositoriesIncomplete, m.PluginRepositoriesIncomplete}
		if m.RepositoriesIncompleteLibrariesOnly != (m.RepositoriesIncomplete != "") {
			t.Errorf("%s: repositoriesIncompleteLibrariesOnly %v", m.Name, m.RepositoriesIncompleteLibrariesOnly)
		}
	}
	want := map[string][2]string{
		":":               {"Gradle also resolves from Ivy repositories corpIvy, patterns, which jvmup does not search", ""},
		": (buildscript)": {"", "Gradle also resolves from Ivy repositories corpBuild, corpPlugins, which jvmup does not search"},
		":node":           {}, ":local": {},
		":only": {"Gradle also resolves from Ivy repository corpIvy, which jvmup does not search", ""}, ":exclusive": {}, ":exclusive (buildscript)": {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wantUnchecked(t *testing.T, m model.Module, group, artifact, reason string) {
	t.Helper()
	for _, d := range m.Dependencies {
		if d.Group == group && d.Artifact == artifact {
			if d.UncheckedReason != reason {
				t.Errorf("%s:%s unchecked %q, want %q", group, artifact, d.UncheckedReason, reason)
			}
			return
		}
	}
	t.Errorf("missing %s:%s in module %+v", group, artifact, m)
}

func TestIntegrationContent(t *testing.T) {
	root := fixtureModules(t, "content")[":"]
	wantDependency(t, root, "com.github.ben-manes.versions", "com.github.ben-manes.versions.gradle.plugin", "0.52.0", "plugins", "plugin")
	wantDependency(t, root, "com.android.tools", "r8", "8.5.35", "implementation", "library")
	wantDependency(t, root, "org.jetbrains.kotlin", "kotlin-compiler-for-ide", "2.1.0", "implementation", "library")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "implementation", "library")
	wantDependency(t, root, "org.example", "plain", "1.0", "implementation", "library")
	wantUnchecked(t, root, "com.example", "pinned", "Repository pinned content filter selects versions")
	wantUnchecked(t, root, "org.compile", "lib", "Repository compileOnly content filter depends on configurations")
	android := model.ContentRule{Group: "com.android", Match: model.MatchSubgroups}
	forIde := model.ContentRule{Group: "org.jetbrains.kotlin", Artifact: ".*-for-ide", Match: model.MatchRegex}
	contents := map[string]*model.RepositoryContent{
		"Google":    {Include: []model.ContentRule{android}, Exclude: []model.ContentRule{forIde}},
		"intellij":  {Include: []model.ContentRule{forIde}, Exclude: []model.ContentRule{android}},
		"snapshots": {Exclude: []model.ContentRule{android, forIde}, SnapshotsOnly: true},
		// includeModule is stored as a regular expression.
		"releases": {Include: []model.ContentRule{{Group: "org.example", Artifact: "plain", Match: model.MatchRegex}},
			Exclude: []model.ContentRule{android, forIde}, ReleasesOnly: true},
		// The rules the model does not express keep parent POM lookups away.
		"pinned": {Include: []model.ContentRule{{Group: "com.example", Artifact: "pinned"}}, Exclude: []model.ContentRule{android, forIde},
			Versioned: []model.ContentRule{{Group: "com.example", Artifact: "pinned"}}},
		"compileOnly": {Include: []model.ContentRule{{Group: "org.compile"}}, Exclude: []model.ContentRule{android, forIde},
			Limits: []string{"configurations"}},
		// mavenCentral() is releases-only, which changes nothing there.
		"MavenRepo": {Exclude: []model.ContentRule{android, forIde}},
	}
	if len(root.Repositories) != len(contents) {
		t.Errorf("repositories %s", mustJSON(t, root.Repositories))
	}
	// Gradle 9.9.4 and later keep includeModule as a plain module name;
	// earlier versions as a regular expression. Both match the same.
	plain := *contents["releases"]
	plain.Include = []model.ContentRule{{Group: "org.example", Artifact: "plain"}}
	for _, r := range root.Repositories {
		if r.ID == "releases" && reflect.DeepEqual(r.Content, &plain) {
			continue
		}
		if !reflect.DeepEqual(r.Content, contents[r.ID]) {
			t.Errorf("repository %s content %s", r.ID, mustJSON(t, r.Content))
		}
	}
	plugins := []model.Repository{
		{ID: "Gradle Central Plugin Repository", URL: "https://plugins.gradle.org/m2", Content: &model.RepositoryContent{Include: []model.ContentRule{{Group: `com\.github\.ben-manes.*`, Match: model.MatchRegex}}}},
		{ID: "MavenRepo", URL: "https://repo.maven.apache.org/maven2/", Content: &model.RepositoryContent{Exclude: []model.ContentRule{{Group: `com\.github\.ben-manes.*`, Match: model.MatchRegex}}}},
	}
	for i := range root.PluginRepositories {
		root.PluginRepositories[i].URL = strings.TrimSuffix(root.PluginRepositories[i].URL, "/")
		plugins[i].URL = strings.TrimSuffix(plugins[i].URL, "/")
	}
	if !reflect.DeepEqual(root.PluginRepositories, plugins) {
		t.Errorf("plugin repositories %s", mustJSON(t, root.PluginRepositories))
	}
}

func TestIntegrationSubstitution(t *testing.T) {
	modules := fixtureModules(t, "substitution")
	app := modules[":app"]
	wantUnchecked(t, app, "com.example", "lib", "Replaced by project :lib through dependencySubstitution")
	wantUnchecked(t, app, "javax.inject", "javax.inject", "Replaced by jakarta.inject:jakarta.inject-api:2.0.1 through dependencySubstitution")
	wantDependency(t, app, "jakarta.inject", "jakarta.inject-api", "2.0.1", "implementation", "library")
	wantUnchecked(t, app, "old.group", "old", "Replaced by org.slf4j:slf4j-api:2.0.0 through dependencySubstitution")
	wantDependency(t, app, "org.slf4j", "slf4j-api", "2.0.0", "implementation", "library")
	// A version-only substitution, like a force, keeps the declaration.
	wantDependency(t, app, "commons-io", "commons-io", "2.11.0", "implementation", "library")
	// The runtime classpath still uses joda-time.
	wantDependency(t, app, "joda-time", "joda-time", "2.10", "implementation", "library")
	// A rule for one version replaces only that version.
	wantUnchecked(t, app, "org.exact", "lib", "Replaced by org.exact:other:2.0 through dependencySubstitution")
	wantDependency(t, app, "org.exact", "other", "2.0", "implementation", "library")
	wantDependency(t, app, "org.exact", "kept", "1.1", "implementation", "library")
	if len(app.Dependencies) != 10 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, app.Dependencies))
	}
	// A rule only on the compile classpath: the runtime classpath, which has
	// no rule, still uses joda-time; the compile classpath uses the target.
	lib := modules[":lib"]
	wantDependency(t, lib, "joda-time", "joda-time", "2.10", "implementation", "library")
	wantDependency(t, lib, "joda-time", "joda-time-other", "1.0", "implementation", "library")
	if len(lib.Dependencies) != 2 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, lib.Dependencies))
	}
}

func TestIntegrationPlatformProjectConstraints(t *testing.T) {
	bom := fixtureModules(t, "platform")[":bom"]
	wantDependency(t, bom, "org.slf4j", "slf4j-api", "2.0.0", "api", "library")
	// api project(':core') is a project of this build, not a repository module.
	if len(bom.Dependencies) != 1 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, bom.Dependencies))
	}
}

func TestIntegrationSuites(t *testing.T) {
	root := fixtureModules(t, "suites")[":"]
	wantDependency(t, root, "org.junit.jupiter", "junit-jupiter", "5.10.0", "testImplementation", "library")
	wantDependency(t, root, "org.jetbrains.kotlin", "kotlin-test-junit5", "2.0.0", "integrationTestImplementation", "library")
	wantDependency(t, root, "com.google.guava", "guava", "32.0.0-jre", "integrationTestImplementation", "library")
	wantDependency(t, root, "org.slf4j", "slf4j-simple", "2.0.0", "integrationTestRuntimeOnly", "library")
	wantDependency(t, root, "org.spockframework", "spock-core", "2.3-groovy-4.0", "spockTestImplementation", "library")
	wantDependency(t, root, "junit", "junit", "4.13.1", "legacyTestImplementation", "library")
	// Gradle's default Jupiter version and the versionless launcher are Gradle's.
	if len(root.Dependencies) != 6 {
		t.Errorf("unexpected dependencies: %s", mustJSON(t, root.Dependencies))
	}
}

func TestUnreachableRepository(t *testing.T) {
	server := httptest.NewServer(nil)
	server.Close()
	data := fmt.Sprintf(`{"tool":"gradle","schemaVersion":1,"root":"/fixture","modules":[{"name":":","repositories":[{"id":"custom","url":%q}],"dependencies":[{"group":"example","artifact":"lib","version":"1"}]}]}`, server.URL)
	p, err := parseModel([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	report := check.Run(t.Context(), p, check.Options{MetadataClient: metadata.NewClient(metadata.Options{HomeDir: t.TempDir()})})
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "example:lib (custom)") || report.Unchecked() != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestExportDoesNotRunDependencyHooks(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"settings.gradle": "rootProject.name = 'declaration-only'",
		"build.gradle": `
def detached = configurations.detachedConfiguration()
detached.incoming.beforeResolve { throw new GradleException('export attempted resolution') }
configurations.create('pluginDefaults') {
    defaultDependencies { detached.resolve() }
}
configurations.create('declared') {
    withDependencies { detached.resolve() }
}
dependencies { declared 'example:direct:1.0' }
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Modules[0]
	wantDependency(t, m, "example", "direct", "1.0", "declared", "library")
	if len(m.Dependencies) != 1 {
		t.Fatalf("unexpected dependencies: %+v", m.Dependencies)
	}
}

func TestIntegrationComposite(t *testing.T) {
	modules := fixtureModules(t, "composite")
	builds := map[string]string{}
	for name, m := range modules {
		builds[name] = m.Build
	}
	for name, build := range map[string]string{
		":": "", ":app": "", ":build-logic": ":build-logic", ":buildSrc": ":buildSrc", ":libs": ":libs", ":libs:core": ":libs",
		":libs:buildSrc": ":libs:buildSrc", ":legacy": ":legacy", ":legacy:api": ":legacy", ":unused": ":unused",
	} {
		if got, ok := builds[name]; !ok || got != build {
			t.Errorf("module %s: build %q (present %v), want %q", name, got, ok, build)
		}
	}
	if len(modules) != 10 {
		t.Errorf("unexpected modules: %v", builds)
	}
	app := modules[":app"]
	wantDependency(t, app, "org.apache.commons", "commons-lang3", "3.12.0", "implementation", "library")
	wantUnchecked(t, app, "com.example", "core", "Built by included build :libs")
	// Replaced through the included build's dependencySubstitution.
	wantUnchecked(t, app, "com.example", "legacy-api", "Built by included build :legacy")
	logic := modules[":build-logic"]
	wantDependency(t, logic, "com.github.ben-manes", "gradle-versions-plugin", "0.52.0", "implementation", "library")
	catalog, err := filepath.Abs("../../../testdata/gradle-composite/build-logic/gradle/libs.versions.toml")
	if err != nil {
		t.Fatal(err)
	}
	if s := logic.Dependencies[0].Source; s == nil || s.File != catalog || s.Line != 2 {
		t.Errorf("source %+v, want %s:2", s, catalog)
	}
	wantRepository(t, logic.Repositories, "Gradle Central Plugin Repository", "https://plugins.gradle.org/m2/")
	wantDependency(t, modules[":buildSrc"], "commons-io", "commons-io", "2.15.0", "implementation", "library")
	wantDependency(t, modules[":libs:core"], "com.google.guava", "guava", "32.0.0-jre", "api", "library")
	wantDependency(t, modules[":libs:buildSrc"], "org.slf4j", "slf4j-api", "2.0.0", "implementation", "library")
	// Configured only because jvmup asks for its :help task.
	wantDependency(t, modules[":legacy:api"], "joda-time", "joda-time", "2.10", "api", "library")
	wantDependency(t, modules[":unused"], "org.yaml", "snakeyaml", "2.0", "implementation", "library")
}

// An included build whose settings script moves its root project
// (rootProject.projectDir = file('core')) is found by its settings
// directory: it is named after the includer's name for it, and no warning
// says that it was not configured (#117).
func TestIntegrationIncludedBuildMovedRoot(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	base, userHome := t.TempDir(), extracttest.GradleHome(t)
	writeFile(t, filepath.Join(base, "app", "settings.gradle"), "rootProject.name = 'app'\nincludeBuild('../lib')\n")
	writeFile(t, filepath.Join(base, "app", "build.gradle"), "")
	writeFile(t, filepath.Join(base, "lib", "settings.gradle"), "rootProject.name = 'lib'\nrootProject.projectDir = file('core')\n")
	writeFile(t, filepath.Join(base, "lib", "core", "build.gradle"), "plugins { id 'java' }\ngroup = 'com.example'\n"+
		"repositories { mavenCentral() }\ndependencies { implementation 'org.slf4j:slf4j-api:2.0.0' }\n")
	writeFile(t, filepath.Join(userHome, "gradle.properties"), "org.gradle.daemon=false\n")
	t.Setenv("GRADLE_USER_HOME", userHome)
	p, err := (Extractor{}).Extract(t.Context(), filepath.Join(base, "app"), extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if w := strings.Join(p.Warnings, "\n"); strings.Contains(w, "was not configured") {
		t.Errorf("warnings %q", p.Warnings)
	}
	for _, m := range p.Modules {
		if m.Name == ":lib" && m.Build == ":lib" {
			wantDependency(t, m, "org.slf4j", "slf4j-api", "2.0.0", "implementation", "library")
			return
		}
	}
	t.Errorf("no module :lib in %+v", p.Modules)
}

// What a stopped or failed Gradle run masks, without the init script's
// report (#76): included builds found in the settings scripts, also
// nested and in pluginManagement, with their own gradle.properties and
// the Kotlin, Groovy and Java sources of build logic outside buildSrc;
// Gradle properties read without a call (by project, a bare Groovy name,
// properties["x"]), from gradle.properties or ORG_GRADLE_PROJECT_. The
// project's own properties (version=, group=) are no secret, nor are the
// sources of the root build, a property no build code names, or a version
// number that a Groovy script names bare (#101); one it reads by a literal
// name is masked, as is a bare one that only starts like a version or
// whose name is that of a password.
func TestMaskBuildReadsWithoutReport(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	base, userHome := t.TempDir(), t.TempDir()
	t.Setenv("GRADLE_USER_HOME", userHome)
	root := filepath.Join(base, "app")
	files := map[string]string{
		"app/settings.gradle.kts": "pluginManagement { includeBuild(\"build-logic\") }\nincludeBuild(\"../lib\")\nincludeBuild(\"missing\")\n",
		"app/gradle.properties": "version=1.2.3-76\ngroup=com.example.app76\nkotlinPw=Kotlin-Valu3-76\nunusedPw=Unused-Valu3-76\n" +
			"kotlin_version=2.0.21\nguava_version=33.3.1-jre\npwLikeVersion=1.2-AnyLongPassw0rd\nexplicitVersion=4.5.6.7\n",
		"app/build.gradle.kts": "val kotlinPw: String by project\nval s = properties[\"indexedPw\"] + findProperty(\"optsPw\")\n",
		"app/legacy.gradle": "repositories { maven { credentials { password = groovyPw; username = \"${envUser}\" } } }\nversion = version\ngroup = group\n" +
			"println \"$kotlin_version $guava_version $pwLikeVersion ${findProperty('explicitVersion')}\"\n",
		"app/src/main/kotlin/App.kt":                    "fun main() { System.getenv(\"JVMUP_T_APP_ENV\") }\n",
		"app/build-logic/settings.gradle.kts":           "rootProject.name = \"build-logic\"\n",
		"app/build-logic/src/main/kotlin/Convention.kt": "val token = System.getenv(\"JVMUP_T_CONVENTION\")\n",
		"lib/settings.gradle":                           "includeBuild '../nested'\n",
		"lib/gradle.properties":                         "libPw=Lib-Valu3-76\nrepoPassword=1.2.3.4\nlibToken=1.2-CorrectHorseBatteryStaple42\n",
		"lib/build.gradle":                              "println findProperty('libPw')\nprintln \"$repoPassword $libToken\"\n",
		"nested/build.gradle":                           "println System.getenv('JVMUP_T_NESTED')\n",
		"nested/buildSrc/src/main/groovy/Nested.groovy": "class Nested { def p = System.getProperty('nested.prop') }\n",
	}
	for name, content := range files {
		writeFile(t, filepath.Join(base, filepath.FromSlash(name)), content)
	}
	writeFile(t, filepath.Join(userHome, "gradle.properties"), "groovyPw=Groovy-Valu3-76\nindexedPw=Indexed-Valu3-76\nsystemProp.nested.prop=Nested-Prop-76\n")
	t.Setenv("ORG_GRADLE_PROJECT_envUser", "Env-User-Valu3-76")
	for name, value := range map[string]string{"JVMUP_T_APP_ENV": "App-Valu3-76", "JVMUP_T_CONVENTION": "Convention-Valu3-76", "JVMUP_T_NESTED": "Nested-Valu3-76"} {
		t.Setenv(name, value)
	}
	for _, name := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		t.Setenv(name, "")
	}
	t.Setenv("GRADLE_OPTS", "-Dorg.gradle.project.optsPw=Opts-Valu3-76")
	maskBuildReads(root, root)
	in := "Opts-Valu3-76 Kotlin-Valu3-76 Groovy-Valu3-76 Indexed-Valu3-76 Env-User-Valu3-76 Lib-Valu3-76 Nested-Valu3-76 Convention-Valu3-76 Nested-Prop-76 1.2-AnyLongPassw0rd 4.5.6.7 1.2.3.4 1.2-CorrectHorseBatteryStaple42 | 1.2.3-76 com.example.app76 Unused-Valu3-76 App-Valu3-76 2.0.21 33.3.1-jre"
	want := "*** *** *** *** *** *** *** *** *** *** *** *** *** | 1.2.3-76 com.example.app76 Unused-Valu3-76 App-Valu3-76 2.0.21 33.3.1-jre"
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A bare Groovy name that reads a version is left visible when the name
// says that it is a version, or the value is numbers joined by dots; under
// another name a qualified one is masked (2.5-Winter2024). A value that is
// the name of a folder of the build, such as the project's, is left
// visible: masked, it would hide every path to that folder (#117).
func TestMaskBuildReadsBareNames(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	base, userHome := t.TempDir(), t.TempDir()
	t.Setenv("GRADLE_USER_HOME", userHome)
	for _, name := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "GRADLE_OPTS"} {
		t.Setenv(name, "")
	}
	root := filepath.Join(base, "my-service-117")
	writeFile(t, filepath.Join(root, "settings.gradle"), "rootProject.name = appName\ninclude moduleName\n")
	writeFile(t, filepath.Join(root, "core-module-117", "build.gradle"), "")
	// A folder that is not a project's: a password may equal its name.
	writeFile(t, filepath.Join(root, "core-module-117", "src", "main", "resources", "staging-117", "app.conf"), "")
	writeFile(t, filepath.Join(root, "gradle.properties"), "appName=my-service-117\nmoduleName=core-module-117\n"+
		"kotlin_version=2.0.21\nguavaVersion=33.3.1-jre\nVERSION_JUNIT=5.10.0-M1\nspringBootVer=3.3.0.RELEASE\n"+
		"releaseTag=2.5-Winter2024\nplainNumbers=4.5.6\nconversionRate=1.5-Beta2\nqualified=32.1.2-android\nrepoPw=staging-117\n")
	writeFile(t, filepath.Join(root, "build.gradle"), "println \"$kotlin_version ${guavaVersion} $VERSION_JUNIT $springBootVer\"\n"+
		"println \"$releaseTag $plainNumbers ${conversionRate} $project.qualified\"\nrepositories { maven { credentials { password = repoPw } } }\n")
	maskBuildReads(root, root)
	in := root + " my-service-117 core-module-117 2.0.21 33.3.1-jre 5.10.0-M1 3.3.0.RELEASE 4.5.6 | 2.5-Winter2024 1.5-Beta2 32.1.2-android staging-117"
	want := root + " my-service-117 core-module-117 2.0.21 33.3.1-jre 5.10.0-M1 3.3.0.RELEASE 4.5.6 | *** *** *** ***"
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestVersionName(t *testing.T) {
	for name, want := range map[string]bool{
		"version": true, "kotlin_version": true, "guavaVersion": true, "VERSION_JUNIT": true, "springBootVer": true,
		"XMLVersion": true, "lib.ver": true, "conversionRate": false, "CONVERSION": false, "verbose": false, "serverUrl": false,
		"releaseTag": false, "": false,
	} {
		if got := versionName(name); got != want {
			t.Errorf("versionName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestIncludedBuilds(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "a", "settings.gradle"), "includeBuild('../b')\nincludeBuild file('c')\nincludeBuild(\"$dynamic\")\n")
	writeFile(t, filepath.Join(base, "b", "settings.gradle.kts"), "includeBuild(\"../a\")\n")
	writeFile(t, filepath.Join(base, "a", "c", "build.gradle"), "")
	got := includedBuilds([]string{filepath.Join(base, "a"), filepath.Join(base, "a")})
	want := []string{filepath.Join(base, "a"), filepath.Join(base, "b"), filepath.Join(base, "a", "c")}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// An included build that is a link to a folder is read at its target,
// which WalkDir would not enter (#76).
func TestMaskBuildReadsLinkedIncludedBuild(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	base, userHome := t.TempDir(), t.TempDir()
	t.Setenv("GRADLE_USER_HOME", userHome)
	writeFile(t, filepath.Join(base, "app", "settings.gradle"), "includeBuild '../linked'\n")
	writeFile(t, filepath.Join(base, "target", "build.gradle"), "println System.getenv('JVMUP_T_LINKED')\n")
	if err := os.Symlink(filepath.Join(base, "target"), filepath.Join(base, "linked")); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	t.Setenv("JVMUP_T_LINKED", "Linked-Valu3-76")
	maskBuildReads(filepath.Join(base, "app"), filepath.Join(base, "app"))
	if got := redact.Values("Linked-Valu3-76"); got != "***" {
		t.Errorf("got %q", got)
	}
}

// A build whose Gradle runs on a Java before 17 gets one project warning,
// by the release file of its java.home, with jvmup export too, which keeps
// no build config (#222).
func TestOldJavaWarning(t *testing.T) {
	jdk, dir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(jdk, "release"), "JAVA_VERSION=\"11.0.33.1\"\n")
	exported, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "toolVersion": "8.14.4", "root": dir,
		"modules": []any{map[string]any{"name": ":", "repositories": []any{}, "dependencies": []any{}}}})
	if err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "write", "-Djvmup.out=", string(exported))
	for home, want := range map[string]int{jdk: 1, t.TempDir(): 0} {
		proxy, err := json.Marshal(map[string]string{"java.home": home})
		if err != nil {
			t.Fatal(err)
		}
		files, err := json.Marshal(map[string]string{"proxy.json": string(proxy)})
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("JVMUP_FAKE_NESTED", string(files))
		for _, export := range []bool{false, true} {
			p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command, SkipBuildConfig: export})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, w := range p.Warnings {
				if strings.HasPrefix(w, "Gradle runs on Java 11.0.33.1; ") {
					n++
				}
			}
			if n != want || (p.Build == nil) != export {
				t.Errorf("export %v: %d warnings, want %d; build config %v; %q", export, n, want, p.Build, p.Warnings)
			}
		}
	}
}
