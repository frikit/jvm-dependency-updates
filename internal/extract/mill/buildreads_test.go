package mill

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The build files of millBuild read these by name: build.mill, a
// package.mill, the meta-build's sources, and mill-jvm-opts in a file and in
// the header.
var millBuild = map[string]string{
	".mill-version":             "1.4.1\n",
	".mill-jvm-opts":            "-Dfile.pw=File-Prop-76\n# -Dcommented=x\n",
	"build.mill":                "//| mill-jvm-opts: [\"-Dheader.pw=Header-Prop-76\", \"-Dfile.pw=Header-File-76\"]\npackage build\nobject app extends JavaModule { def pw = Task { sys.env(\"JVMUP_T_MILL_PW\") + Task.env(\"JVMUP_T_TASK_PW\") } }\n",
	"core/package.mill":         "package build.core\nval pw = sys.props(\"file.pw\") + sys.props(\"header.pw\")\n",
	"mill-build/src/Meta.scala": "object Meta { val pw = System.getenv(\"JVMUP_T_META_PW\") }\n",
	"app/src/Main.scala":        "object Main { val x = sys.env(\"JVMUP_T_APP_ENV\") }\n",
	"out/generated.mill":        "val x = sys.env(\"JVMUP_T_OUT_ENV\")\n",
}

const millSecrets = "Mill-Valu3-76 Task-Valu3-76 Meta-Valu3-76 File-Prop-76 Header-Prop-76"

func setMillSecrets(t *testing.T) {
	for k, v := range map[string]string{"JVMUP_T_MILL_PW": "Mill-Valu3-76", "JVMUP_T_TASK_PW": "Task-Valu3-76", "JVMUP_T_META_PW": "Meta-Valu3-76",
		"JVMUP_T_APP_ENV": "App-Valu3-76", "JVMUP_T_OUT_ENV": "Out-Valu3-76", "JAVA_OPTS": "", "JAVA_TOOL_OPTIONS": "", "JDK_JAVA_OPTIONS": ""} {
		t.Setenv(k, v)
	}
}

// What the build files read by name, from the environment (sys.env,
// Task.env) and from the system properties of Mill's JVM (mill-jvm-opts),
// is masked; not what the sources of a module or out/ read (#76).
func TestMaskBuildReads(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	writeFiles(t, dir, millBuild)
	setMillSecrets(t)
	maskBuildReads(dir)
	// The header's file.pw, which Mill does not use with .mill-jvm-opts,
	// does not hide the file's.
	if got, want := redact.Values(millSecrets+" Header-File-76 App-Valu3-76 Out-Valu3-76"), "*** *** *** *** *** *** App-Valu3-76 Out-Valu3-76"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// Mill failed, or was stopped, before jvmup's plugin reported the
// credentials Mill resolved: what the build files read by name is masked in
// the -v log and the error, and the log says that the output may still
// show a secret (#76). Before, a value from a variable such as
// JVMUP_T_MILL_PW was printed, with no note.
func TestUnreportedRunMasksWhatTheBuildReads(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers map[string]string
		stopped bool
		fails   bool
	}{
		// The build fails to load: the export fails.
		{"failed", map[string]string{"version": "Mill Build Tool version 1.4.1\n", "stderr-resolve": "[error] read " + millSecrets + "\n", "stderr-fallback": "[error] read " + millSecrets + "\n"}, false, true},
		// The plugin's run fails before it reports: the export goes on.
		{"plugin failed", map[string]string{"version": "Mill Build Tool version 1.4.1\n", "resolve": "core.mvnDeps\n", "show": `{"core.mvnDeps":["org.slf4j:slf4j-api:2.0.9"]}`, "meta": `{}`,
			"stderr-plugin": "[error] read " + millSecrets + "\n", "plugin": "ERROR"}, false, false},
		{"stopped", map[string]string{"version": "Mill Build Tool version 1.4.1\n", "stderr-resolve": "[error] read " + millSecrets + "\n[error] cut Mill-Val", "hang-resolve": ""}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			dir := t.TempDir()
			writeFiles(t, dir, millBuild)
			setMillSecrets(t)
			bin, _ := scripted(t, tc.answers)
			ctx := t.Context()
			if tc.stopped {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
			}
			var log strings.Builder
			_, err := Extractor{}.Extract(ctx, dir, extract.Options{Command: bin, Log: &log})
			if tc.fails != (err != nil) {
				t.Fatalf("error %v", err)
			}
			const masked = "[error] read *** *** *** *** ***\n"
			if err != nil && (strings.Contains(err.Error(), "Valu3") || strings.Contains(err.Error(), "-Prop-") || strings.Contains(err.Error(), "Mill-Val")) {
				t.Errorf("error %v", err)
			}
			// A failed run's error ends with the note; a stopped run's is one
			// line that keeps the deadline, and its note is in the log (#83).
			if err != nil && !tc.stopped && !strings.HasSuffix(err.Error(), strings.TrimSuffix(extract.UnreportedNote("Mill", false), "\n")) {
				t.Errorf("error %v", err)
			}
			if err != nil && tc.stopped && (!errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "\n")) {
				t.Errorf("error %v", err)
			}
			l := log.String()
			if !strings.Contains(l, masked) || strings.Contains(l, "Valu3-76") || !strings.HasSuffix(l, extract.UnreportedNote("Mill", tc.stopped)) {
				t.Errorf("log %q", l)
			}
		})
	}
}

// A run that failed before the plugin reported is no reason for the note
// when the plugin reported later (#76).
func TestReportedRunHasNoNote(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{"version": "Mill Build Tool version 1.4.1\n", "fallback": `{"core.mvnDeps":["org.slf4j:slf4j-api:2.0.9"]}`, "meta": `{}`})
	var log strings.Builder
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: bin, Log: &log}); err != nil {
		t.Fatal(err)
	}
	if l := log.String(); !strings.Contains(l, "failed: --no-daemon --ticker false resolve __") || strings.Contains(l, "jvmup: Mill") {
		t.Errorf("log %q", l)
	}
}
