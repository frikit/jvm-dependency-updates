package metadata

import (
	"errors"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// A line of the rc files that jvmup does not read is read with the values
// its variables have there, not at the end of the files: the scripts of
// Maven 3.9.9, 4.0.0-rc-5 and rc-7 under macOS's sh and dash, with a java
// that printed its arguments, gave -Drepo.password=first-188 for
// PW=first-188, the if line and PW=other; the environment's value for a
// variable the files set only after the line; the command's value for one
// a command substitution set before it; and in a loop the value a later
// line of the loop sets (#188).
func TestMavenUnmaskedSecretsRCLineValues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("ENVVALUE", "env-188")
	for _, tc := range []struct {
		name, rc string
		// warn is the line the warning names, "" for none.
		warn string
	}{
		{name: "set again after the line", rc: "PW=first-188\nif [ -n \"$CI\" ]; then MAVEN_OPTS=\"$MAVEN_OPTS -Drepo.password=$PW\"; fi\nPW=other\n"},
		{name: "set only after the line", rc: "if true; then MAVEN_OPTS=\"-Drepo.password=$ENVVALUE\"; fi\nENVVALUE=later\n"},
		{name: "a command before the line", rc: "PW=$(printf cmd)\nif true; then MAVEN_OPTS=\"-Drepo.password=$PW\"; fi\nPW=plain\n", warn: "~/.mavenrc line 2 may set MAVEN_OPTS"},
		{name: "a loop", rc: "PW=first\nfor x in a b; do\n  MAVEN_OPTS=\"-Drepo.password=$PW\"\n  PW=second\ndone\n", warn: "~/.mavenrc line 3 may set MAVEN_OPTS"},
		{name: "a loop after the files set it", rc: "for x in a b; do\n  MAVEN_OPTS=\"-Drepo.password=$PW\"\ndone\nPW=later\n", warn: "~/.mavenrc line 2 may set MAVEN_OPTS"},
		// A variable the files never set is the environment's.
		{name: "a loop, the environment", rc: "for x in a b; do\n  MAVEN_OPTS=\"-Drepo.password=$ENVVALUE\"\ndone\n"},
	} {
		for _, version := range []string{"3.9.9", "4.0.0-rc-5", "4.0.0-rc-7"} {
			env, home, project := rcEvalEnv(t, version, tc.rc, nil)
			t.Setenv("ENVVALUE", "env-188")
			got := env.unmaskedSecrets(project)
			ok := len(got) == 0
			if tc.warn != "" {
				ok = slices.ContainsFunc(got, func(w string) bool {
					return strings.HasPrefix(w, tc.warn) || strings.Contains(w, "runs MAVEN_OPTS through eval, which gives -Drepo.password a value jvmup cannot evaluate")
				})
			}
			if !ok {
				t.Errorf("%s, %s: %q", tc.name, version, got)
			}
			RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: version})
		}
	}
	if got := redact.Text("x first-188 env-188 y"); got != "x *** *** y" {
		t.Errorf("%q", got)
	}
}

// batchEnv is the environment of a Maven on Windows whose
// %USERPROFILE%\mavenrc_pre.bat holds bat, with vars over it.
func batchEnv(t *testing.T, bat string, vars map[string]string) (env mavenEnv, profile, project string) {
	t.Helper()
	profile = t.TempDir()
	writeFiles(t, profile, map[string]string{"mavenrc_pre.bat": bat})
	env, project = batchEnvOf(t, profile, "", vars)
	return env, profile, project
}

// batchEnvOf is the environment of the Maven on Windows installed in home
// ("" for the mvn on PATH, whose mvn.cmd is Maven 3's) with
// %USERPROFILE% profile and vars over it.
func batchEnvOf(t *testing.T, profile, home string, vars map[string]string) (env mavenEnv, project string) {
	t.Helper()
	old := mavenrcBatchFiles
	t.Cleanup(func() { mavenrcBatchFiles = old })
	mavenrcBatchFiles = mavenrcBatchFilesOf
	project = t.TempDir()
	all := map[string]string{"USERPROFILE": profile}
	maps.Copy(all, vars)
	get := func(k string) string { return all[k] }
	env = mavenEnv{getenv: mavenrcGetenv(get, "windows"), base: get, goos: "windows",
		lookPath: func(string) (string, error) { return "", errors.New("not found") }}
	return env.forBuild(project, MavenLauncher{Home: home}), project
}

// The lines of the Windows batch rc files that jvmup does not read get the
// same warnings as those of ~/.mavenrc, and their plain values are masked:
// cmd expands %NAME% where a line, or the parenthesised block that holds
// it, starts, so a set earlier in the block is not seen; endlocal & set
// "NAME=%NAME%" takes the value of the scope it ends; a line after a goto
// may run at a label. From the batch language's rules and the text of
// mvn.cmd of Maven 3.9.9, 4.0.0-rc-5 and rc-7 (call "%USERPROFILE%\
// mavenrc_pre.bat" %*, then %MAVEN_OPTS% on java's command line); not run
// on Windows (#188).
func TestMavenUnmaskedSecretsBatchLines(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const file = `%USERPROFILE%\mavenrc_pre.bat`
	for _, tc := range []struct {
		name, bat string
		// warn is the start of the one warning, "" for none.
		warn string
	}{
		{name: "a plain value in a condition", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=bat-plain-188\"\r\n"},
		{name: "set /p", bat: "set /p MAVEN_OPTS=<pw.txt\r\n", warn: file + " line 1 may set MAVEN_OPTS in a way jvmup does not read (set /p)"},
		{name: "a variable from set /p", bat: "set /p PW=<pw.txt\r\nset \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n", warn: file + " line 2 may set MAVEN_OPTS in a way jvmup does not read (from a variable jvmup does not know)"},
		{name: "for /f", bat: "for /f %%i in (pw.txt) do set \"MAVEN_OPTS=-Drepo.password=%%i\"\r\n", warn: file + " line 1 may set MAVEN_OPTS in a way jvmup does not read (for /f)"},
		{name: "call", bat: "call other.cmd\r\n", warn: file + " line 1 may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (call)"},
		{name: "a call in a condition", bat: "if exist other.cmd call other.cmd\r\n", warn: file + " line 1 may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (call)"},
		{name: "set again after a call", bat: "call other.cmd\r\nset MAVEN_OPTS=-Xmx1g\r\nset MAVEN_ARGS=-B\r\nset MAVEN_DEBUG_OPTS=\r\n"},
		{name: "a block expands where it starts", bat: "set PW=block-188\r\nif defined CI (\r\n  set PW=other\r\n  set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n)\r\n"},
		{name: "set again after the block", bat: "set PW=again-188\r\nif defined CI set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\nset PW=other\r\n"},
		{name: "delayed expansion", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=!PW!\"\r\n", warn: file + " line 1 may set MAVEN_OPTS in a way jvmup does not read (a line jvmup does not read)"},
		{name: "a variable a block may set", bat: "if defined CI set PW=x\r\nif defined CI set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n", warn: file + " line 2 may set MAVEN_OPTS"},
		{name: "endlocal & set", bat: "setlocal\r\nset PW=local-188\r\nendlocal & set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n"},
		// cmd drops what changes inside setlocal when the file ends.
		{name: "inside setlocal", bat: "setlocal\r\nset /p MAVEN_OPTS=<pw.txt\r\ncall other.cmd\r\nendlocal\r\n"},
		{name: "set again after setlocal", bat: "setlocal\r\nset /p MAVEN_OPTS=<pw.txt\r\nendlocal\r\nset \"MAVEN_OPTS=%MAVEN_OPTS% -Dx=1\"\r\n"},
		{name: "endlocal & set of what set /p read", bat: "setlocal\r\nset /p PW=<pw.txt\r\nendlocal & set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n", warn: file + " line 3 may set MAVEN_OPTS in a way jvmup does not read (a line jvmup does not read)"},
		{name: "endlocal & set after a call", bat: "setlocal\r\ncall other.cmd\r\nendlocal & set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n", warn: file + " line 3 may set MAVEN_OPTS"},
		{name: "more than one command", bat: "set A=1 & set MAVEN_ARGS=-Drepo.password=amp-188\r\n"},
		{name: "after a goto", bat: "goto :next\r\n:next\r\nset \"MAVEN_OPTS=-Drepo.password=goto-188\"\r\n"},
		{name: "a value cmd reads again", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=a^b\"\r\n", warn: file + " line 1 may set MAVEN_OPTS"},
		{name: "a parameter", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=%1\"\r\n", warn: file + " line 1 may set MAVEN_OPTS"},
		// Nothing after an exit runs.
		{name: "after an exit", bat: "exit /b\r\nset /p MAVEN_OPTS=<pw.txt\r\n"},
		// The environment's value, for a variable the file sets later.
		{name: "the environment", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=%ENVVALUE%\"\r\nset ENVVALUE=later\r\n"},
	} {
		env, profile, project := batchEnv(t, tc.bat, map[string]string{"ENVVALUE": "env-win-188"})
		got := env.unmaskedSecrets(project)
		if tc.warn == "" && len(got) != 0 || tc.warn != "" && (len(got) != 1 || !strings.HasPrefix(got[0], tc.warn)) {
			t.Errorf("%s: %q, want %s", tc.name, got, tc.warn)
		}
		if tc.warn != "" && !strings.Contains(got[0], "set it in the environment") {
			t.Errorf("%s: %q", tc.name, got)
		}
		for _, d := range env.rc.sets {
			defs, _ := env.rcOptions(d)
			for _, def := range defs {
				redact.Property(def[0], def[1])
			}
		}
		_ = profile
	}
	if got := redact.Text("x bat-plain-188 block-188 again-188 local-188 amp-188 goto-188 env-win-188 y"); got != "x *** *** *** *** *** *** *** y" {
		t.Errorf("%q", got)
	}
}

// The mvn.cmd of Maven 4 (4.0.0-rc-5 and rc-7) calls
// %PROGRAMDATA%\mavenrc.cmd first and %USERPROFILE%\mavenrc.cmd last, after
// the mavenrc_pre files; that of Maven 3 calls neither. jvmup reads the
// files the mvn.cmd of the Maven that runs names (#188).
func TestMavenrcBatchFilesOfMaven4(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	// The lines of rc-7's mvn.cmd that call them.
	const maven4 = "@echo off\r\nif not \"%MAVEN_SKIP_RC%\"==\"\" goto skipRc\r\n" +
		"if exist \"%PROGRAMDATA%\\mavenrc.cmd\" call \"%PROGRAMDATA%\\mavenrc.cmd\" %*\r\n" +
		"if exist \"%USERPROFILE%\\mavenrc_pre.bat\" echo Warning: The mavenrc_pre.bat script is deprecated and will be removed in a future version. >&2\r\n" +
		"if exist \"%USERPROFILE%\\mavenrc_pre.bat\" call \"%USERPROFILE%\\mavenrc_pre.bat\" %*\r\n" +
		"if exist \"%USERPROFILE%\\mavenrc_pre.cmd\" call \"%USERPROFILE%\\mavenrc_pre.cmd\" %*\r\n" +
		"if exist \"%USERPROFILE%\\mavenrc.cmd\" call \"%USERPROFILE%\\mavenrc.cmd\" %*\r\n:skipRc\r\n" +
		"if exist \"%USERPROFILE%\\mavenrc_post.cmd\" call \"%USERPROFILE%\\mavenrc_post.cmd\"\r\n"
	const maven3 = "if exist \"%USERPROFILE%\\mavenrc_pre.bat\" call \"%USERPROFILE%\\mavenrc_pre.bat\" %*\r\n" +
		"if exist \"%USERPROFILE%\\mavenrc_pre.cmd\" call \"%USERPROFILE%\\mavenrc_pre.cmd\" %*\r\n"
	for _, tc := range []struct {
		name, script string
		opts         string
		warn         bool
	}{
		{name: "Maven 4", script: maven4, opts: "-Dsys=1 -Dpre=1 -Drepo.password=user-188", warn: true},
		{name: "Maven 3", script: maven3, opts: " -Dpre=1"},
	} {
		home, profile, data := t.TempDir(), t.TempDir(), t.TempDir()
		writeFiles(t, home, map[string]string{"bin/mvn.cmd": tc.script, "bin/mvn": "#!/bin/sh\n"})
		writeFiles(t, profile, map[string]string{
			"mavenrc_pre.bat": "set \"MAVEN_OPTS=%MAVEN_OPTS% -Dpre=1\"\r\n",
			"mavenrc.cmd":     "set \"MAVEN_OPTS=%MAVEN_OPTS% -Drepo.password=user-188\"\r\nset /p MAVEN_ARGS=<args.txt\r\n",
		})
		writeFiles(t, data, map[string]string{"mavenrc.cmd": "set \"MAVEN_OPTS=-Dsys=1\"\r\n"})
		env, project := batchEnvOf(t, profile, home, map[string]string{"PROGRAMDATA": data})
		if got := env.getenv("MAVEN_OPTS"); got != tc.opts {
			t.Errorf("%s: MAVEN_OPTS %q, want %q", tc.name, got, tc.opts)
		}
		got := env.unmaskedSecrets(project)
		if warned := len(got) == 1 && strings.HasPrefix(got[0], `%USERPROFILE%\mavenrc.cmd line 2 may set MAVEN_ARGS in a way jvmup does not read (set /p)`); warned != tc.warn || !tc.warn && len(got) != 0 {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

// The pieces of a batch line jvmup reads: the variables a line may set,
// the value of a set up to the end of its command, and the arguments
// java gets from mvn.cmd's command line (#188).
func TestBatchLineParts(t *testing.T) {
	for line, want := range map[string][]string{
		`set /a "N=1, M+=2" & set /p pw=<f`:      {"PW", "N", "M"},
		`if defined CI (set "A=1") else set B=2`: {"A", "B"},
		`setx C 1`:                               nil,
	} {
		if got := batchMaybeSet(line); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
	for _, tc := range []struct {
		text   string
		quoted bool
		want   string
	}{
		{text: `-Da=1 -Db=2  & echo x`, want: `-Da=1 -Db=2`},
		{text: `-Da="x & y" | more`, want: `-Da="x & y"`},
		{text: `-Da=1" & echo "x`, quoted: true, want: `-Da=1`},
		{text: `-Da=(1))`, want: `-Da=(1)`},
		{text: `-Da=a^&b`, want: `-Da=a^&b`},
		{text: `-Da=1`, quoted: true, want: `-Da=1`},
	} {
		if got := batchCommandText(tc.text, tc.quoted); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.text, got, tc.want)
		}
	}
	for s, want := range map[string][]string{
		`-Da=1  -Db="x y"`: {"-Da=1", "-Db=x y"},
		`"" -Dc=2	-Dd`:     {"", "-Dc=2", "-Dd"},
	} {
		if got, plain := windowsArgs(s); !slices.Equal(got, want) || plain {
			t.Errorf("%s: %q %v, want %q", s, got, plain, want)
		}
	}
	if _, plain := windowsArgs("-Da=1 -Db=2"); !plain {
		t.Error("plain")
	}
	for s, want := range map[string]bool{"a%%-b": true, "a%%b": false, "%~1": false, "%A:~0,2%": false, "50%": false, "%1": false} {
		if _, ok := batchExpandKnown(s, func(string) (string, bool) { return "", true }); ok != want {
			t.Errorf("%s: %v", s, ok)
		}
	}
}

// The Unix mvn script of Maven 3 and the JAR-based wrapper's mvnw join the
// lines of .mvn/jvm.config with tr and split them at white space, keeping
// their quotes: 3.9.9 under sh and dash gave java -Dz="e" for a line
// -Dz="e". mvn.cmd puts them on java's command line, which takes them off
// (#188).
func TestJVMConfigQuotesMaven3(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Dhttps.proxyHost=\"config.example.com\" -Dhttps.proxyPort='8443'\n"})
	wrapper := evalEnv("3.9.9", nil)
	wrapper.config = true
	windows := evalEnv("3.9.9", nil)
	windows.goos = "windows"
	for _, tc := range []struct {
		env        mavenEnv
		host, port string
	}{
		{evalEnv("3.9.9", nil), `"config.example.com"`, "'8443'"},
		{evalEnv("3.10.3", nil), `"config.example.com"`, "'8443'"},
		{wrapper, `"config.example.com"`, "'8443'"},
		{windows, "config.example.com", "8443"},
	} {
		got := mavenJVMProperties(dir, tc.env)
		if got["https.proxyHost"].value != tc.host || got["https.proxyPort"].value != tc.port {
			t.Errorf("%s (wrapper %v, %s): %q", tc.env.version, tc.env.config, tc.env.goos, got)
		}
	}
}

// exit in a file that ~/.mavenrc sources ends the mvn script, Maven never
// starts, and nothing after it runs (3.9.9 under sh and dash printed
// nothing); so does exit in a system rc file, before ~/.mavenrc. exec with
// redirections only goes on (the scripts of 3.9.9 and rc-7 under sh and
// dash gave java the value of a later $(...)) (#188).
func TestMavenrcExitAndExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	for _, tc := range []struct {
		name, rc string
		files    map[string]string
		warn     string
	}{
		{name: "exit in a sourced file", rc: ". ~/.s\nMAVEN_OPTS=\"-Dx.password=$(printf after)\"\n", files: map[string]string{".s": "A=1\nexit 0\n"}},
		{name: "exec of a command in a sourced file", rc: ". ~/.s\nMAVEN_OPTS=\"-Dx.password=$(printf after)\"\n", files: map[string]string{".s": "exec java -version\n"}},
		{name: "exec with redirections", rc: "exec 3>/dev/null 2> /dev/null # quiet\nMAVEN_OPTS=\"-Dx.password=$(printf v)\"\n", warn: "~/.mavenrc line 2 may set MAVEN_OPTS"},
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", tc.rc, tc.files)
		got := env.unmaskedSecrets(project)
		if tc.warn == "" && len(got) != 0 || tc.warn != "" && (len(got) != 1 || !strings.HasPrefix(got[0], tc.warn)) {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	// exit in a system file: ~/.mavenrc is not read.
	_, home, _ := rcEvalEnv(t, "3.9.9", "MAVEN_ARGS=-B\n", nil)
	sys := filepath.Join(t.TempDir(), "mavenrc")
	writeFiles(t, filepath.Dir(sys), map[string]string{"mavenrc": "exit 0\n"})
	mavenrcSystemFiles = func(string) []string { return []string{sys} }
	rc := readMavenrc(env(map[string]string{"HOME": home}), "linux")
	if _, ok := rc.vars["MAVEN_ARGS"]; ok || !rc.ended {
		t.Errorf("%q", rc.vars)
	}
	for line, want := range map[string]bool{"exec": true, "exec 3>/dev/null": true, "exec 2> log >&1": true, "exec <&-": true, "exec java": false, "exec 2>": false, "exit": false} {
		if got := shellRedirectsOnly(line); got != want {
			t.Errorf("%s: %v", line, got)
		}
	}
}
