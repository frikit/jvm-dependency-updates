package mill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	maskBuildReads(dir, "1.4.1")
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

// A folder of the build that cannot be listed, or a build file that cannot
// be read, is named in a line before the note, in the log and the error,
// since what its build code reads is not masked; the package.mill of a
// folder that cannot be listed is still read by name (#149). Before, the
// walk skipped them without a word.
func TestUnreportedRunNamesUnreadBuildFiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs folders and files the user cannot read")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mill-version":         "1.4.1\n",
		"build.mill":            "package build\nval a = sys.env(\"JVMUP_T_ROOT_PW\")\n",
		"hidden/package.mill":   "package build.hidden\nval a = sys.env(\"JVMUP_T_HIDDEN_PW\")\n",
		"named/package.mill":    "package build.named\nval a = sys.env(\"JVMUP_T_NAMED_PW\")\n",
		"named/extra.mill":      "val a = sys.env(\"JVMUP_T_EXTRA_PW\")\n",
		"locked/package.mill":   "package build.locked\nval a = sys.env(\"JVMUP_T_LOCKED_PW\")\n",
		".skipped/package.mill": "val a = sys.env(\"JVMUP_T_SKIPPED_PW\")\n",
	})
	for path, mode := range map[string]os.FileMode{"hidden": 0, "named": 0o300, "locked/package.mill": 0, ".skipped": 0} {
		path = filepath.Join(dir, path)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(path, 0o755) })
	}
	for _, k := range []string{"ROOT", "HIDDEN", "NAMED", "EXTRA", "LOCKED", "SKIPPED"} {
		t.Setenv("JVMUP_T_"+k+"_PW", k+"-Valu3-149")
	}
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		t.Setenv(k, "")
	}
	bin, _ := scripted(t, map[string]string{"version": "Mill Build Tool version 1.4.1\n", "stderr-resolve": "[error] read ROOT-Valu3-149 NAMED-Valu3-149 HIDDEN-Valu3-149\n",
		"stderr-fallback": "[error] read ROOT-Valu3-149 NAMED-Valu3-149 HIDDEN-Valu3-149\n"})
	var log strings.Builder
	_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin, Log: &log})
	if err == nil {
		t.Fatal("no error")
	}
	line := "jvmup: could not read these Mill build files or folders: hidden/, locked/package.mill, named/; what they read by name or set is not masked\n"
	note := extract.UnreportedNote("Mill", false)
	if l := log.String(); !strings.Contains(l, "[error] read *** *** HIDDEN-Valu3-149\n") || !strings.HasSuffix(l, line+note) {
		t.Errorf("log %q", l)
	}
	if !strings.HasSuffix(err.Error(), line+strings.TrimSuffix(note, "\n")) {
		t.Errorf("error %v", err)
	}
	// The extra .mill file of the folder that could not be listed is not
	// read; the hidden folder, which is skipped, is not named.
	if got := redact.Values("EXTRA-Valu3-149 LOCKED-Valu3-149 SKIPPED-Valu3-149"); got != "EXTRA-Valu3-149 LOCKED-Valu3-149 SKIPPED-Valu3-149" {
		t.Errorf("got %q", got)
	}
}

// A mill-jvm-opts or mill-opts file that exists but cannot be read is
// named with the unread build files, once, since the -D values it sets are
// not masked; a file that does not exist is not (#159). Before, it was
// skipped without a word. Mill 1.4.1's launcher fails on such a file
// (ClientUtil.readOptsFileLines reads any file that exists).
func TestMaskBuildReadsNamesUnreadOptionFiles(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs files the user cannot read")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mill-jvm-opts":        "-Dlocked.pw=Locked-Valu3-159\n",
		".config/mill-opts":     "-Dconfig.pw=Config-Valu3-159\n",
		"build.mill.yaml":       "mill-opts: [\"-Dyaml.pw=Yaml-Valu3-159\"]\n",
		"build.mill":            "package build\n",
		"core/package.mill":     "package build.core\nval a = sys.props(\"locked.pw\") + sys.props(\"config.pw\") + sys.props(\"yaml.pw\") + sys.props(\"open.pw\")\n",
		".config/mill-jvm-opts": "-Dopen.pw=Open-Valu3-159\n",
	})
	for _, f := range []string{".mill-jvm-opts", ".config/mill-opts", "build.mill.yaml", "build.mill"} {
		path := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(path, 0o644) })
	}
	unread := maskBuildReads(dir, "1.4.1")
	slices.Sort(unread)
	// A .config that is a file names nothing.
	other := t.TempDir()
	writeFiles(t, other, map[string]string{".config": "", "build.mill": "package build\n"})
	if got := maskBuildReads(other, "1.4.1"); len(got) != 0 {
		t.Errorf(".config file: unread %q", got)
	}
	// Nor does a .config folder that cannot be searched: Mill's launcher,
	// which asks Files.exists first, finds no file in it and goes on
	// (checked with Mill 1.4.1), as jvmup's lookups do (#169).
	hidden := t.TempDir()
	writeFiles(t, hidden, map[string]string{".config/mill-jvm-opts": "-Dhidden.pw=Hidden-Valu3-169\n", "build.mill": "package build\n"})
	folder := filepath.Join(hidden, ".config")
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(folder, 0o755) })
	if got := maskBuildReads(hidden, "1.4.1"); len(got) != 0 {
		t.Errorf("unsearchable .config: unread %q", got)
	}
	if want := []string{".config/mill-opts", ".mill-jvm-opts", "build.mill", "build.mill.yaml"}; !slices.Equal(unread, want) {
		t.Errorf("unread %q, want %q", unread, want)
	}
	// The file that can be read still is.
	if got := redact.Values("Open-Valu3-159"); got != "***" {
		t.Errorf("got %q", got)
	}
}

// At most five unread paths are named, each masked with the known secrets
// and with a control character shown as ?, as the line is not redacted
// with the output (#149).
func TestUnreadNote(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	redact.Secret("Path-Valu3-149")
	got := unreadNote([]string{"a/Path-Valu3-149/", "b\njvmup: fake/", "c/", "d/", "e/", "f/", "g/"})
	if want := "jvmup: could not read these Mill build files or folders: a/***/, b?jvmup: fake/, c/, d/, e/ and 2 more; what they read by name or set is not masked"; got != want {
		t.Errorf("got %q", got)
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

// The variables in mill-jvm-opts are replaced as Mill's launcher does
// before the values the build reads are masked: ${NAME} and $NAME from the
// environment, $$ for a $, WORKSPACE for the build's folder, and a value
// with \ or $ both as Java's appendReplacement makes it and as it is; -D
// in mill-opts too, which sets a system property for the build as well
// (Mill 1.4.1). A property the build does not read is not masked (#101).
func TestMaskBuildReadsInterpolated(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mill-jvm-opts": "-Dvar.pw=${JVMUP_T_JVM_PW}\n-Dbare.pw=pre-$JVMUP_T_BARE_PW-$$\n-Dws.dir=${WORKSPACE}\n-Dquirk.pw=${JVMUP_T_QUIRK_PW}\n-Dunread=${JVMUP_T_UNREAD}\n",
		".mill-opts":     "--ticker\nfalse\n-Dopts.pw=${JVMUP_T_JVM_PW}-opts\n",
		"build.mill":     "package build\nval q = sys.props(\"var.pw\") + sys.props(\"bare.pw\") + sys.props(\"ws.dir\") + sys.props(\"quirk.pw\") + sys.props(\"opts.pw\")\n",
	})
	for k, v := range map[string]string{"JVMUP_T_JVM_PW": "Jvm-Valu3-101", "JVMUP_T_BARE_PW": "Bare-Valu3-101", "JVMUP_T_QUIRK_PW": `Qu\irk$1-Valu3`,
		"JVMUP_T_UNREAD": "Unread-Valu3-101", "JAVA_OPTS": "", "JAVA_TOOL_OPTIONS": "", "JDK_JAVA_OPTIONS": ""} {
		t.Setenv(k, v)
	}
	maskBuildReads(dir, "1.4.1")
	in := "Jvm-Valu3-101-opts Jvm-Valu3-101 pre-Bare-Valu3-101-$ QuirkJVMUP_T_QUIRK_PW-Valu3 " + `Qu\irk$1-Valu3` + " | " + dir + " Unread-Valu3-101 Bare-Valu3-101"
	want := "*** *** *** *** *** | " + dir + " Unread-Valu3-101 Bare-Valu3-101"
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestLauncherInterpolation(t *testing.T) {
	t.Setenv("JVMUP_T_A", "a-value")
	t.Setenv("JVMUP_T_ESC", `x\y$2z`)
	t.Setenv("JVMUP_T_BAD", "x$y")
	// Not a real folder: on Windows, Java's appendReplacement would take the
	// \ out of one, which TestJavaReplacement covers.
	dir := "/build/ws"
	for _, tc := range []struct {
		opt  string
		want []string
	}{
		{"-Dx=plain", []string{"-Dx=plain"}},
		{"-Dx=${JVMUP_T_A}/$JVMUP_T_A/${$}/$$/$lower", []string{"-Dx=a-value/a-value/$/$/$lower"}},
		{"-Dx=${JVMUP_T_UNSET_101}!", []string{"-Dx=!"}},
		{"-Dx=${PWD}|$WORKSPACE|${MILL_VERSION}|$MILL_BIN_PLATFORM", []string{"-Dx=" + dir + "|" + dir + "|1.4.1|1"}},
		{"-Dx=${MILL_VERSION}", []string{"-Dx=1.4.1"}},
		{"-Dx=$JVMUP_T_ESC", []string{"-Dx=xyJVMUP_T_ESCz", `-Dx=x\y$2z`}},
		{"-Dx=${JVMUP_T_BAD}", []string{"-Dx=x$y"}},
	} {
		for _, version := range []string{"1.4.1", "1.4.1-jvm", "1.4.1-native"} {
			if got := launcherInterpolation(tc.opt, dir, version); !slices.Equal(got, tc.want) {
				t.Errorf("%q with %s: got %q, want %q", tc.opt, version, got, tc.want)
			}
		}
	}
	if got := launcherInterpolation("${PWD_URI}", dir, ""); len(got) != 1 || !strings.HasPrefix(got[0], "file:///") || !strings.HasSuffix(got[0], "/ws/") {
		t.Errorf("PWD_URI %q", got)
	}
	// An unknown version is not put in as "" (#117).
	if got := launcherInterpolation("-Dx=a${MILL_VERSION}b", dir, ""); !slices.Equal(got, []string{"-Dx=a" + unknownVersion + "b"}) {
		t.Errorf("unknown MILL_VERSION: %q", got)
	}
}

// When the version of the Mill that runs is unknown, a value the build
// reads with $MILL_VERSION in it is masked with any version in its place,
// and the text on each side of it on its own (#117), also when each part
// is shorter than redact.MinSecret, and where output cut short ends inside
// it; not a plain URL, a value the build does not read, or one whose parts
// are too short together (#130).
func TestMaskBuildReadsUnknownVersion(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mill-jvm-opts": "-Dsplit.pw=Head-Valu3-117/${MILL_VERSION}/Tail-Valu3-117\n-Dshort.pw=Abc12${MILL_VERSION}Xyz34\n" +
			"-Drepo.url=https://repo.example/mill/${MILL_VERSION}/\n-Dtiny.pw=ab${MILL_VERSION}cd\n-Dunread.pw=Def56${MILL_VERSION}Uvw78\n",
		"build.mill": "package build\nval q = sys.props(\"split.pw\") + sys.props(\"short.pw\") + sys.props(\"repo.url\") + sys.props(\"tiny.pw\")\n",
	})
	for _, k := range []string{"JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		t.Setenv(k, "")
	}
	maskBuildReads(dir, "")
	for in, want := range map[string]string{
		"Head-Valu3-117/1.4.1/Tail-Valu3-117 and /Tail-Valu3-117": "*** and ***",
		"pw Abc121.4.1Xyz34, Abc120.13.0-M1-28-c9e4f1Xyz34 end":   "pw ***, *** end",
		`{"pw":"Abc121.4.1Xyz34"}`:                                `{"pw":"***"}`,
		"Abc12 and Xyz34 alone":                                   "Abc12 and Xyz34 alone",
		"https://repo.example/mill/1.4.1/":                        "https://repo.example/mill/1.4.1/",
		"ab1.4.1cd Def561.4.1Uvw78":                               "ab1.4.1cd Def561.4.1Uvw78",
	} {
		if got := redact.Values(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"stopped at Abc121.4": "stopped at ***", "stopped at Abc12": "stopped at ***", "stopped at 1.4.1": "stopped at 1.4.1"} {
		if got := redact.Partial(in); got != want {
			t.Errorf("Partial %q: got %q, want %q", in, got, want)
		}
	}
}

// What Java's Matcher.appendReplacement appends for a replacement (#101).
func TestJavaReplacement(t *testing.T) {
	groups := []string{"${A}", "A", ""}
	for r, want := range map[string]string{
		"plain": "plain", `a\$b\\c`: `a$b\c`, "x$0y": "x${A}y", "x$1y": "xAy", "x$2y": "xy", "x$12": "xA2", "x$01": "xA",
	} {
		if got, ok := javaReplacement(r, groups); !ok || got != want {
			t.Errorf("%q: got %q %v, want %q", r, got, ok, want)
		}
	}
	for _, r := range []string{`end\`, "x$", "x$y", "x$3", "x${name}"} {
		if got, ok := javaReplacement(r, groups); ok {
			t.Errorf("%q: got %q, want a failure", r, got)
		}
	}
}
