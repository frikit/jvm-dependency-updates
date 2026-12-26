package metadata

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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
	env = mavenEnv{getenv: mavenrcGetenv(lookupEnv(all), "windows"), base: get, goos: "windows",
		lookPath: func(string) (string, error) { return "", errors.New("not found") }}
	return env.forBuild(project, MavenLauncher{Home: home}), project
}

// jvmup reads a Windows batch rc file only where it is certain of it:
// blank lines, rem, ::, echo off, plain top-level set NAME=value and set
// "NAME=value" with %NAME% only, and setlocal and endlocal alone. Any other
// line gives every launcher variable that no later line sets for certain
// the cannot-mask warning, naming that line, and every password-like value
// written in the file is masked, with %NAME% expanded to each value the
// variable held. From the batch language's rules and the text of mvn.cmd
// of Maven 3.9.9, 4.0.0-rc-5 and rc-7 (call "%USERPROFILE%\
// mavenrc_pre.bat" %*, then %MAVEN_OPTS% on java's command line); not run
// on Windows (#188).
func TestMavenUnmaskedSecretsBatchLines(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const file = `%USERPROFILE%\mavenrc_pre.bat`
	const all = " may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read"
	for _, tc := range []struct {
		name, bat string
		// warn is the start of the one warning, "" for none.
		warn string
	}{
		{name: "plain lines only", bat: "@echo off\r\nrem x\r\n:: y\r\n\r\nset \"MAVEN_OPTS=-Drepo.password=plain-188\"\r\nsetlocal\r\nset A=%B%\r\nendlocal\r\n"},
		{name: "a plain value in a condition", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=bat-plain-188\"\r\n", warn: file + " line 1" + all + " (if)"},
		{name: "set /p", bat: "set /p MAVEN_OPTS=<pw.txt\r\n", warn: file + " line 1" + all + " (set /p)"},
		{name: "set/p without a space", bat: "set/p MAVEN_OPTS=<pw.txt\r\n", warn: file + " line 1" + all + " (set /p)"},
		{name: "set/a without a space", bat: "set/a N=1\r\n", warn: file + " line 1" + all + " (set /a)"},
		{name: "a variable from set /p", bat: "set /p PW=<pw.txt\r\nset \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n", warn: file + " line 1" + all + " (set /p)"},
		{name: "for /f", bat: "for /f %%i in (pw.txt) do set \"MAVEN_OPTS=-Drepo.password=%%i\"\r\n", warn: file + " line 1" + all + " (for)"},
		{name: "call", bat: "call other.cmd\r\n", warn: file + " line 1" + all + " (call)"},
		{name: "set again after a call", bat: "call other.cmd\r\nset MAVEN_OPTS=-Xmx1g\r\nset MAVEN_ARGS=-B\r\nset MAVEN_DEBUG_OPTS=\r\n"},
		{name: "one set again after a call", bat: "call other.cmd\r\nset MAVEN_OPTS=-Xmx1g\r\n", warn: file + " line 1 may set MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (call)"},
		{name: "a block", bat: "set PW=block-188\r\nif defined CI (\r\n  set PW=other\r\n  set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n)\r\n", warn: file + " line 2" + all + " (if)"},
		{name: "endlocal & set", bat: "setlocal\r\nset PW=local-188\r\nendlocal & set \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\n", warn: file + " line 3" + all + " (endlocal)"},
		{name: "endlocal&set", bat: "endlocal&set \"MAVEN_OPTS=-Drepo.password=amp2-188\"\r\n", warn: file + " line 1" + all},
		{name: "endlocal in a block", bat: "setlocal\r\nif defined CI (endlocal)\r\nset \"MAVEN_OPTS=-Xmx1g\"\r\n", warn: file + " line 2" + all + " (if)"},
		{name: "more than one command", bat: "set A=1 & set MAVEN_ARGS=-Drepo.password=amp-188\r\n", warn: file + " line 1" + all + " (set)"},
		{name: "after a goto", bat: "goto :next\r\n:next\r\nset \"MAVEN_OPTS=-Drepo.password=goto-188\"\r\nset MAVEN_ARGS=-B\r\nset MAVEN_DEBUG_OPTS=\r\n", warn: file + " line 1" + all + " (goto)"},
		// A goto or exit in a condition may skip every later line.
		{name: "if with goto", bat: "if defined CI goto skip\r\nset MAVEN_OPTS=-Xmx1g\r\nset MAVEN_ARGS=-B\r\nset MAVEN_DEBUG_OPTS=\r\n:skip\r\n", warn: file + " line 1" + all + " (if)"},
		{name: "if with exit", bat: "if defined CI exit /b\r\nset MAVEN_OPTS=-Xmx1g\r\nset MAVEN_ARGS=-B\r\nset MAVEN_DEBUG_OPTS=\r\n", warn: file + " line 1" + all + " (if)"},
		{name: "a goto loop", bat: ":top\r\nset \"MAVEN_OPTS=-Drepo.password=%PW%\"\r\nset PW=loop-188\r\nif not defined DONE (set DONE=1& goto top)\r\n", warn: file + " line 1" + all},
		{name: "a substring", bat: "set \"MAVEN_OPTS=-Drepo.password=%PW:~0,4%\"\r\n", warn: file + " line 1" + all + " (set)"},
		{name: "a replacement", bat: "set \"MAVEN_OPTS=-Drepo.password=%PW:a=b%\"\r\n", warn: file + " line 1" + all + " (set)"},
		{name: "a caret continuation", bat: "set \"MAVEN_OPTS=-Xmx1g\" ^\r\n& set MAVEN_ARGS=-Drepo.password=caret-188\r\n", warn: file + " line 1" + all + " (set)"},
		{name: "delayed expansion", bat: "set \"MAVEN_OPTS=-Drepo.password=!PW!\"\r\n", warn: file + " line 1" + all + " (set)"},
		{name: "a parameter", bat: "set \"MAVEN_OPTS=-Drepo.password=%1\"\r\n", warn: file + " line 1" + all + " (set)"},
		{name: "inside setlocal", bat: "setlocal\r\nset /p MAVEN_OPTS=<pw.txt\r\nendlocal\r\n", warn: file + " line 2" + all + " (set /p)"},
		{name: "after an exit", bat: "exit /b\r\nset /p MAVEN_OPTS=<pw.txt\r\n", warn: file + " line 1" + all + " (exit)"},
		{name: "the environment", bat: "if defined CI set \"MAVEN_OPTS=-Drepo.password=%ENVVALUE%\"\r\nset ENVVALUE=later-188\r\n", warn: file + " line 1" + all + " (if)"},
		{name: "a quoted value", bat: "if defined CI set MAVEN_OPTS=\"-Drepo.password=quoted 188\"\r\n", warn: file + " line 1" + all + " (if)"},
	} {
		env, _, project := batchEnv(t, tc.bat, map[string]string{"ENVVALUE": "env-win-188"})
		got := env.unmaskedSecrets(project)
		if tc.warn == "" && len(got) != 0 || tc.warn != "" && (len(got) != 1 || !strings.HasPrefix(got[0], tc.warn) || !strings.Contains(got[0], "after the last line jvmup does not read for certain")) {
			t.Errorf("%s: %q, want %s", tc.name, got, tc.warn)
		}
		for _, d := range env.rc.sets {
			for _, def := range env.rcMaskDefs(d) {
				redact.Property(def[0], def[1])
			}
		}
		for _, v := range []string{"MAVEN_OPTS", "MAVEN_ARGS"} {
			redact.JVMOptions(env.getenv(v))
		}
	}
	const values = "plain-188 bat-plain-188 block-188 local-188 amp2-188 amp-188 goto-188 loop-188 caret-188 env-win-188 later-188"
	if got := redact.Text("x " + values + " y"); got != "x "+strings.Repeat("*** ", len(strings.Fields(values)))+"y" {
		t.Errorf("%q", got)
	}
	if got := redact.Text("quoted 188"); got != "***" {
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
		if warned := len(got) == 1 && strings.HasPrefix(got[0], `%USERPROFILE%\mavenrc.cmd line 2 may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (set /p)`); warned != tc.warn || !tc.warn && len(got) != 0 {
			t.Errorf("%s: %q", tc.name, got)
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
	// What follows an exit never runs: no warning, but its values are
	// masked all the same.
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	env1, home1, project1 := rcEvalEnv(t, "3.9.9", "exit 0\nPW=dead-188\nMAVEN_OPTS=\"-Drepo.password=$PW\"\n", nil)
	if got := env1.unmaskedSecrets(project1); len(got) != 0 {
		t.Errorf("after exit: %q", got)
	}
	RegisterSecrets(Options{HomeDir: home1, ProjectDir: project1, Tool: "maven", ToolVersion: "3.9.9"})
	if got := redact.Text("dead-188"); got != "***" {
		t.Errorf("after exit: %q", got)
	}
	// exit in a system file: ~/.mavenrc is not read.
	_, home, _ := rcEvalEnv(t, "3.9.9", "MAVEN_ARGS=-B\n", nil)
	sys := filepath.Join(t.TempDir(), "mavenrc")
	writeFiles(t, filepath.Dir(sys), map[string]string{"mavenrc": "exit 0\n"})
	mavenrcSystemFiles = func(string) []string { return []string{sys} }
	rc := readMavenrc(lookupEnv(map[string]string{"HOME": home}), "linux")
	if _, ok := rc.vars["MAVEN_ARGS"]; ok || !rc.ended {
		t.Errorf("%q", rc.vars)
	}
	for line, want := range map[string][2]bool{
		"exec":                        {true, false},
		"exec 3>/dev/null":            {true, false},
		"exec 2> log >&1":             {true, false},
		"exec <&-":                    {true, false},
		"exec 2>&1":                   {true, false},
		`exec 2>> "$HOME/mvn rc.log"`: {true, false},
		"exec 2>>'a b' 3<> x # c":     {true, false},
		"exec java -version":          {false, true},
		"exec 2>/dev/null java":       {false, true},
		`exec "$JAVA"`:                {false, false},
		"exec 2>":                     {false, false},
		"exec <<EOF":                  {false, false},
		"exec >x; MAVEN_OPTS=1":       {false, false},
		`exec 2> "open`:               {false, false},
		"exit":                        {false, false},
		"execx":                       {false, false},
	} {
		if r, c := shellExecKind(line); r != want[0] || c != want[1] {
			t.Errorf("%s: %v %v, want %v", line, r, c, want)
		}
	}
}

// A line that looks like a top-level exit or exec but may not run, or does
// not end the script, does not end the rc files: jvmup reads on, masks the
// later value and warns that the file may end there. The scripts of Maven
// 3.9.9 and 4.0.0-rc-7 under sh and dash, with these lines in ~/.mavenrc
// and X unset, gave java -Drepo.password=after-188 from the if line that
// follows (#188).
func TestMavenrcExitThatMayNotRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const after = "if true; then MAVEN_OPTS=\"-Drepo.password=after-188\"; fi\n"
	for name, rc := range map[string]string{
		"a continued test":         "[ -n \"$X\" ] && \\\nexit 0\n",
		"&& at the end":            "false &&\nexit\n",
		"a backslash continuation": "echo a \\\nexit 0\n",
		"in double quotes":         "X=\"a\nexit 0\nb\"\n",
		"in a substitution":        "X=$(\nexit 0\n)\n",
		"in backquotes":            "X=`\nexit 0\n`\n",
		"exec of a quoted target":  "exec 2>> \"$HOME/mvn rc.log\"\n",
		"exec 2>&1":                "exec 2>&1\n",
		"a continued . of a file":  "[ -n \"$X\" ] && \\\n. ~/.s\n",
		"a . after a test":         "[ -n \"$X\" ] && . ~/.s\n",
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", rc+after, map[string]string{".s": "exit 0\n"})
		if env.rc.ended {
			t.Errorf("%s: ended", name)
		}
		if got := env.unmaskedSecrets(project); len(got) != 0 {
			t.Errorf("%s: %q", name, got)
		}
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("after-188"); got != "***" {
			t.Errorf("%s: %q", name, got)
		}
		redact.ForgetSecrets()
	}
	for line, want := range map[string]bool{"a \\": true, "a && ": true, "a | # c": true, "x='a": true, "x=\"$(a": true, "x=`a": true,
		"a # 'b": false, "x='a\\' b": false, "x=\"$(a)\"": false, "x=$((1+2))": false, "a || b": false} {
		if got := shellOpenAtEnd(line); got != want {
			t.Errorf("%s: %v", line, got)
		}
	}
}

// A line that runs at another time, as a function body, may read any value
// its variables held: jvmup masks each, also the one a later line gives
// (fix-177 masked the value at the end of the files) (#188).
func TestMavenrcFunctionBodyMasked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	_, home, project := rcEvalEnv(t, "3.9.9", "PW=early-188\nsetopts() { MAVEN_OPTS=\"-Drepo.password=$PW\"; }\nPW=S3cr3tValue-188\nsetopts\nPW=late-188\n", nil)
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
	if got := redact.Text("early-188 S3cr3tValue-188 late-188"); got != "*** *** ***" {
		t.Errorf("%q", got)
	}
}

// : ${NAME:=word} and ${NAME=word} give the variable word when it is not
// set (or empty, with the colon), as macOS's sh and dash did for each of
// these lines: jvmup reads them, and masks the password (#216). One the
// environment holds empty is set for = (#223).
func TestMavenrcDefaultAssignments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	t.Cleanup(redact.ForgetSecrets)
	for _, tc := range []struct {
		name, rc, env string
		// empty is whether the environment holds MAVEN_OPTS set to nothing.
		empty bool
		// opts is MAVEN_OPTS after the file, secret what is masked in it.
		opts, secret string
	}{
		{name: "the issue's line", rc: ": ${MAVEN_OPTS:=-Drepo.password=s3cret}\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "without a colon", rc: ": ${MAVEN_OPTS=-Drepo.password=s3cret}\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "in double quotes", rc: ": \"${MAVEN_OPTS:=-Drepo.password=s3cret -Xmx1g}\"\n", opts: "-Drepo.password=s3cret -Xmx1g", secret: "s3cret"},
		{name: "a space without quotes", rc: ": ${MAVEN_OPTS:=-Xmx1g -Drepo.password=s3cret}\n", opts: "-Xmx1g -Drepo.password=s3cret", secret: "s3cret"},
		{name: "a quoted word", rc: ": ${MAVEN_OPTS:=\"-Drepo.password=s3cret\"} # note\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "a separator in the word", rc: ": ${MAVEN_OPTS:=-Drepo.password=s3c;ret}\n", opts: "-Drepo.password=s3c;ret", secret: "s3c;ret"},
		{name: "from variables of the line", rc: ": ${PW:=s3cret} ${PW2:=x} \"${MAVEN_OPTS:=-Drepo.password=$PW}\"; export MAVEN_OPTS\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "a variable of another line", rc: ": ${PW:=s3cret}\nMAVEN_OPTS=\"-Drepo.password=$PW\"\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "a nested default", rc: ": ${MAVEN_OPTS:=${NONE:--Drepo.password=s3cret}}\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "set before", rc: ": ${MAVEN_OPTS:=-Drepo.password=s3cret}\n", env: "-Xmx2g", opts: "-Xmx2g"},
		{name: "exported empty, without a colon", rc: ": ${MAVEN_OPTS=-Drepo.password=s3cret}\n", empty: true, opts: ""},
		{name: "exported empty, with the colon", rc: ": ${MAVEN_OPTS:=-Drepo.password=s3cret}\n", empty: true, opts: "-Drepo.password=s3cret", secret: "s3cret"},
		{name: "set to nothing before", rc: "MAVEN_OPTS=\n: ${MAVEN_OPTS=-Drepo.password=s3cret}\n", opts: ""},
		{name: "empty before, with the colon", rc: "MAVEN_OPTS=\n: ${MAVEN_OPTS:=-Drepo.password=s3cret}\n", opts: "-Drepo.password=s3cret", secret: "s3cret"},
		// Not read as the variable's value, as the line may not run: masked.
		{name: "in a condition", rc: "if [ -n \"$CI\" ]; then : ${MAVEN_OPTS:=-Drepo.password=s3cret}; fi\n", secret: "s3cret"},
		{name: "a quoted word in a condition", rc: "if true; then : ${MAVEN_OPTS:=\"-Drepo.password=s3cret\"}; fi\n", secret: "s3cret"},
		{name: "in another command", rc: "[ -n \"${MAVEN_OPTS:=-Drepo.password=s3cret}\" ]\n", secret: "s3cret"},
		{name: "in an assignment", rc: "export FOO=\"${MAVEN_OPTS:=-Drepo.password=s3cret}\"\n", secret: "s3cret"},
		{name: "after a line that may set it", rc: "if true; then MAVEN_OPTS=$X; fi\n: ${MAVEN_OPTS:=-Drepo.password=s3cret}\n", secret: "s3cret"},
		{name: "after exit", rc: "exit 0\n: ${MAVEN_OPTS:=-Drepo.password=s3cret}\n", secret: "s3cret"},
		{name: "a parenthesis in the word", rc: ": ${MAVEN_OPTS:=-Drepo.password=s3)cret}\n", secret: "s3)cret"},
		{name: "an element of an array", rc: "MAVEN_OPTS[0]=-Drepo.password=s3cret\n", secret: "s3cret"},
	} {
		for _, version := range []string{"3.9.9", "4.0.0-rc-7"} {
			redact.ForgetSecrets()
			env, home, project := rcEvalEnv(t, version, tc.rc, nil)
			t.Setenv("MAVEN_OPTS", tc.env)
			if tc.env == "" && !tc.empty {
				os.Unsetenv("MAVEN_OPTS")
			}
			env = defaultMavenEnv.forBuild(project, MavenLauncher{})
			env.version = version
			if got := env.getenv("MAVEN_OPTS"); got != tc.opts {
				t.Errorf("%s: MAVEN_OPTS %q, want %q", tc.name, got, tc.opts)
			}
			RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: version})
			if got := redact.Text("the value is " + tc.secret); tc.secret != "" && got != "the value is ***" {
				t.Errorf("%s, %s: %q", tc.name, version, got)
			}
			// The eval of rc-7 reads the ; again; an exit before it counts too.
			if got := env.unmaskedSecrets(project); len(got) != 0 && !(version == "4.0.0-rc-7" && strings.ContainsAny(tc.secret, ";)")) {
				t.Errorf("%s, %s: %q", tc.name, version, got)
			}
		}
	}
}

// The forms that set MAVEN_OPTS to what jvmup does not read, or through a
// name it does not read, get the cannot-mask warning, and lines that read
// like them do not. Of macOS's sh, dash and bash 5 each form that gets the
// warning gave MAVEN_OPTS the value in one at least (#216, #223).
func TestMavenUnmaskedSecretsIndirectSets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	const one, all = " may set MAVEN_OPTS in a way jvmup does not read (", " may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read ("
	for rc, want := range map[string]string{
		": ${MAVEN_OPTS:=-Drepo.password=$(cat pw)}\n":                  "1" + one + "a command substitution)",
		": \"${MAVEN_OPTS:=`cat args`}\"\n":                             "1" + one + "a command substitution)",
		"read PW <pw\n: ${MAVEN_OPTS:=-Drepo.password=$PW}\n":           "2" + one + "a line jvmup does not read)",
		"f() { : ${MAVEN_OPTS:=-Drepo.password=$PW}; }\nPW=s3cret\n":    "1" + one + "a line jvmup does not read)",
		": \"${MAVEN_OPTS:='-Drepo.password=s3}cret'}\"\n":              "1" + one + "a line jvmup does not read)",
		"X=1; : \"${MAVEN_OPTS:=-Drepo.password=s3\\}cret}\"\n":         "1" + one + "a line jvmup does not read)",
		"printf -v MAVEN_OPTS '%s' \"-Drepo.password=s3cret\"\n":        "1" + one + "printf -v)",
		"printf -vMAVEN_OPTS %s -Drepo.password=s3cret\n":               "1" + one + "printf -v)",
		"if true; then printf -v \"MAVEN_OPTS\" %s \"$X\"; fi\n":        "1" + one + "printf -v)",
		"N=MAVEN_OPTS; printf -v \"$N\" %s -Drepo.password=s3cret\n":    "1" + all + "printf -v)",
		"N=MAVEN_OPTS\nexport $N=-Drepo.password=s3cret\n":              "2" + all + "export with a name jvmup does not read)",
		"N=MAVEN_OPTS; export \"${N}=-Drepo.password=s3cret\"\n":        "1" + all + "export with a name jvmup does not read)",
		"true && export A=1 `echo MAVEN_OPTS`=-Drepo.password=s3cret\n": "1" + all + "export with a name jvmup does not read)",
		"export $(cat .env)\n":                                          "1" + all + "export with a name jvmup does not read)",
		"readonly \"$N=x\"\n":                                           "1" + all + "readonly with a name jvmup does not read)",
		"declare -x $N=x\n":                                             "1" + all + "declare with a name jvmup does not read)",
		"read -r -p \"$MSG\" $N\n":                                      "1" + all + "read with a name jvmup does not read)",
		"export MAVEN_\"OPTS=-Drepo.password=s3cret\"\n":                "1" + one + "export with a name jvmup does not read)",
		// The command stands behind something, or is quoted or a variable.
		"A=1 export $N=x\n":                   "1" + all + "export with a name jvmup does not read)",
		">/dev/null export $N=x\n":            "1" + all + "export with a name jvmup does not read)",
		"time export $N=x\n":                  "1" + all + "export with a name jvmup does not read)",
		"if true; then \"export\" $N=x; fi\n": "1" + all + "export with a name jvmup does not read)",
		"\\export $N=x\n":                     "1" + all + "export with a name jvmup does not read)",
		"E=export\n$E $N=x\n":                 "2" + all + "export)",
		"$(cat cmd) MAVEN_OPTS=x\n":           "1" + all + "a command jvmup does not know)",
		"alias e=export\ne $N=x\n":            "2" + all + "a call of the function e)",
		"exec env \"MAVEN_OPTS=-Drepo.password=$(cat pw)\" mvn \"$@\"\n": "1" + one + "a command that names it)",
		// The line goes on on the next one.
		"export \\\n$N=x\n":                          "1" + all + "export with a name jvmup does not read)",
		"X='a\nb'; export $N=x\n":                    "1" + all + "export with a name jvmup does not read)",
		"X=\"a\nit's\"\nexport $N=x\n":               "3" + all + "export with a name jvmup does not read)",
		"printf \\\n-v MAVEN_OPTS %s \"$X\"\n":       "1" + one + "printf -v)",
		"MAVEN\\\n_OPTS=-Drepo.password=$(cat pw)\n": "1" + one + "a command substitution)",
		"X='a\n": "1" + all + "a quote that does not end)",
		// The name is made in another way.
		"export {A,MAVEN_OPTS}=x\n":                          "1" + all + "export with a name jvmup does not read)",
		"N=MAVEN_OPTS\n: ${!N:=x}\n":                         "2" + all + "${!NAME:=...})",
		"mapfile $N <args\n":                                 "1" + all + "mapfile with a name jvmup does not read)",
		"mapfile \"MAVEN_OPTS\" <args\n":                     "1" + one + "mapfile with a name jvmup does not read)",
		"select MAVEN_OPTS in $(cat args); do break; done\n": "1" + one + "read)",
		// These hold for the lines after them.
		"declare -n R=MAVEN_OPTS\nR=x\nMAVEN_OPTS=\nMAVEN_ARGS=\nMAVEN_DEBUG_OPTS=\n": "1" + all + "declare with an option jvmup does not follow)",
		"typeset -l MAVEN_OPTS\nMAVEN_OPTS=-Drepo.password=S3CRET\n":                  "1" + all + "typeset with an option jvmup does not follow)",
		"trap 'MAVEN_OPTS=$X' DEBUG\nMAVEN_OPTS=\nMAVEN_ARGS=\nMAVEN_DEBUG_OPTS=\n":   "1" + all + "trap)",
		// A password read into a variable of the shell.
		"read <pw\nMAVEN_OPTS=\"-Drepo.password=$REPLY\"\n":      "2" + one + "from a variable jvmup does not know)",
		"mapfile <pw\nMAVEN_OPTS=\"-Drepo.password=$MAPFILE\"\n": "2" + one + "from a variable jvmup does not know)",
		"for i in 1 2; do MAVEN_OPTS+=$i; done\n":                "1" + one + "read)",
		// A later line sets it for certain.
		"export $N=x\nMAVEN_OPTS=-Xmx1g\nMAVEN_ARGS=-B\nMAVEN_DEBUG_OPTS=\n": "",
		"printf -v MAVEN_OPTS x\nMAVEN_OPTS=-Xmx1g\n":                        "",
		// None of these sets a launcher variable.
		"printf -v NOW '%s' x\n":                                        "",
		"printf '%s' -v MAVEN_OPTS\n":                                   "",
		"echo \"export $N=x\"\n":                                        "",
		"echo \"MAVEN_OPTS=$MAVEN_OPTS\"\n":                             "",
		"export A=\"$N=x\" '$N'\n":                                      "",
		"[ -n \"$X\" ] && export \"MAVEN_OPTS\"\n":                      "",
		"[ -n \"$X\" ] && read -p \"$MSG\" -r A && export A=$(cat f)\n": "",
		"f() { export $N=x; }\n":                                        "",
		// Lines that go on on the next one, and quotes in them.
		"MAVEN_OPTS=\"-Xmx1g \\\n  -Da=b\"\n":                                     "",
		"X='it is\n\"export $N=x'\n":                                              "",
		"# don't\necho \"it's $MAVEN_OPTS\"\nexport A=1 # it's $N=x\n":            "",
		"cat <<X >f\nexport $N=it's\nX\n":                                         "",
		"export A=1 \\\n  B=2\n":                                                  "",
		"declare -x MAVEN_OPTS=-Xmx1g\ndeclare -a X=(a $N b)\n":                   "",
		"alias ll='ls -l'\nexport MAVEN_OPTS=-Xmx1g\n":                            "",
		"JAVA=/opt/jdk/bin/java\n$JAVA -version\n\"$JAVA_HOME/bin/java\" -h\n":    "",
		"grep -q MAVEN_OPTS f || printenv MAVEN_OPTS >&2\n":                       "",
		"echo \"MAVEN_OPTS=$MAVEN_OPTS\" '$N=x' >&2\n":                            "",
		"trap 'rm -f /tmp/x' EXIT\nMAVEN_OPTS=\nMAVEN_ARGS=\nMAVEN_DEBUG_OPTS=\n": "",
		"case $X in \"$Y\"|$Z) MAVEN_OPTS=-Xmx1g ;; esac\n":                       "",
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, nil)
		got := env.unmaskedSecrets(project)
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "~/.mavenrc line "+want) || strings.Contains(got[0], "s3cret")) {
			t.Errorf("%q: %q, want %q", rc, got, want)
		}
	}
}

// Forms of a line that gives MAVEN_OPTS a password jvmup reads and masks:
// macOS's sh or bash 5 gave MAVEN_OPTS the value for each of them (#223).
func TestMavenrcFormsMasked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	t.Cleanup(redact.ForgetSecrets)
	for _, tc := range []struct {
		rc string
		// opts is MAVEN_OPTS after the file, "" when jvmup is not certain
		// of it.
		opts string
	}{
		{"export \"MAVEN_OPTS=-Xmx1g -Drepo.password=s3cret\"\n", "-Xmx1g -Drepo.password=s3cret"},
		{"export 'MAVEN_OPTS=-Xmx1g -Drepo.password=s3cret'\n", "-Xmx1g -Drepo.password=s3cret"},
		{"PW=s3cret\nexport A=1 \"MAVEN_OPTS=-Drepo.password=$PW\" B=2\n", "-Drepo.password=s3cret"},
		{"if true; then export \"MAVEN_OPTS=-Drepo.password=s3cret\"; fi\n", ""},
		{"if true; then export 'MAVEN_OPTS=-Drepo.password=s3cret'; fi\n", ""},
		{"readonly \"MAVEN_OPTS=-Drepo.password=s3cret\"\n", ""},
		{": ${MAVEN_OPTS:=\\\n-Drepo.password=s3cret}\n", "-Drepo.password=s3cret"},
		// The environment holds MAVEN_OPTS empty here.
		{"unset MAVEN_OPTS\n: ${MAVEN_OPTS=-Drepo.password=s3cret}\n", ""},
		{": ${MAVEN_OPTS[0]:=-Drepo.password=s3cret}\n", ""},
		{": \"${MAVEN_OPTS[0]:=-Drepo.password=s3cret}\"\n", ""},
		{"export MAVEN_OPTS=\"-Xmx1g \\\n  -Drepo.password=s3cret \\\n  -Da=b\"\n", "-Xmx1g   -Drepo.password=s3cret   -Da=b"},
		{"MAVEN_OPTS='-Xmx1g\n-Drepo.password=s3cret'\n", "-Xmx1g\n-Drepo.password=s3cret"},
		{"MAVEN_OPTS=-Drepo.password=s3c\\\nret\n", "-Drepo.password=s3cret"},
		{"MAVEN_OPTS=-Drepo.password=s3\nMAVEN_OPTS+=cret\n", ""},
	} {
		redact.ForgetSecrets()
		env, home, project := rcEvalEnv(t, "3.9.9", tc.rc, nil)
		if got := env.getenv("MAVEN_OPTS"); tc.opts != "" && got != tc.opts {
			t.Errorf("%q: MAVEN_OPTS %q, want %q", tc.rc, got, tc.opts)
		}
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret"); got != "the value is ***" {
			t.Errorf("%q: %q", tc.rc, got)
		}
		if got := env.unmaskedSecrets(project); len(got) != 0 {
			t.Errorf("%q: %q", tc.rc, got)
		}
	}
}

// A Maven whose version jvmup does not know may be one whose mvn script
// runs the options through eval: a value that gives is masked, and one
// jvmup cannot evaluate gets the warning, as does a line of the rc files
// (#223).
func TestMavenUnmaskedSecretsUnknownVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	t.Cleanup(redact.ForgetSecrets)
	_, home, project := rcEvalEnv(t, "", "V=s3cret-223\nexport MAVEN_ARGS='-Drepo.password=$V -Dcorp.token=$(cat f)'\nif true; then MAVEN_OPTS=$(cat f); fi\n", nil)
	got := MavenUnmaskedSecrets(project, "", MavenLauncher{})
	if len(got) != 2 || !strings.HasPrefix(got[0], "~/.mavenrc line 3 may set") || !strings.Contains(got[1], "if it is 4.0.0-rc-5, its mvn script runs MAVEN_ARGS through eval, which gives -Dcorp.token a value jvmup cannot evaluate") {
		t.Errorf("%q", got)
	}
	redact.ForgetSecrets()
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven"})
	if got := redact.Text("the value is s3cret-223"); got != "the value is ***" {
		t.Errorf("%q", got)
	}
}

// With another IFS the shell splits the options elsewhere than jvmup does:
// Maven 3.9.16 got -Drepo.password=s3cret from the first of these files.
// One for a command, or without a password, gets no warning (#223).
func TestMavenUnmaskedSecretsIFS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	for rc, want := range map[string]string{
		"IFS=,\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n":                        "1 sets IFS, at whose characters the shell then splits MAVEN_OPTS,",
		"MAVEN_ARGS=-B:-Drepo.password=s3cret\nif true; then IFS=\":\"; fi\n":      "2 sets IFS, at whose characters the shell then splits MAVEN_ARGS,",
		"IFS=,; if true; then MAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret; fi\n":      "1 sets IFS, at whose characters the shell then splits MAVEN_OPTS,",
		"while IFS= read -r l; do :; done <f\nMAVEN_OPTS=-Drepo.password=s3cret\n": "",
		"IFS=, read A B <f\nMAVEN_OPTS=-Drepo.password=s3cret\n":                   "",
		"IFS=:\nMAVEN_OPTS=-Xmx1g\n":                                               "",
		// Other words on the line, and other ways to set it.
		"IFS=, X=1\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n":        "1 sets IFS,",
		"IFS=, MAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n":             "1 sets IFS,",
		"X=1 IFS=, Y=\"a b\" # c\nMAVEN_OPTS=-Drepo.password=s3cret\n": "1 sets IFS,",
		"IFS+=,\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n":           "1 sets IFS,",
		"IFS=, :\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n":          "1 sets IFS,",
		"IFS=, export X=1\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n": "1 sets IFS,",
		"export \"IFS=,\"\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n": "1 sets IFS,",
		"export X=1 'IFS=,'\nMAVEN_OPTS=-Drepo.password=s3cret\n":      "1 sets IFS,",
		"IFS=, X=1 read A B <f\nMAVEN_OPTS=-Drepo.password=s3cret\n":   "",
		"IFS=, Y=2 true; X=1\nMAVEN_OPTS=-Drepo.password=s3cret\n":     "",
		"echo \"IFS=,\"\nMAVEN_OPTS=-Drepo.password=s3cret\n":          "",
		"read IFS <f\nMAVEN_OPTS=-Xmx1g,-Drepo.password=s3cret\n":      "1 sets IFS,",
		"unset IFS\nMAVEN_OPTS=-Drepo.password=s3cret\n":               "",
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, nil)
		got := env.unmaskedSecrets(project)
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "~/.mavenrc line "+want) || strings.Contains(got[0], "s3cret")) {
			t.Errorf("%q: %q, want %q", rc, got, want)
		}
	}
}

// The password in a file that a line sources after other commands or words, on
// one line or two, is masked, and gets no cannot-mask warning (0.58.0 masked
// it only on two lines). macOS's sh, dash and bash 5 source it in each of
// these but those not masked (#223).
func TestMavenrcSourcedAfterOtherWords(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	for rc, masked := range map[string]bool{
		"[ -n \"$HOME\" ] && \\\n. ~/.s\n":             true,
		"[ -n \"$HOME\" ] && . ~/.s\n":                 true,
		"[ -n \"$HOME\" ] &&\n. ~/.s\n":                true,
		"[ -z \"$HOME\" ] || . ~/.s # mine\n":          true,
		"true && \\\n. ~/.s\n":                         true,
		"Y=1 \\\n. ~/.s\n":                             true,
		"Y=1; . ~/.s\n":                                true,
		"[ -d ~/ ] && [ -r ~/.s ] && . ~/.s\n":         true,
		"[ -n \"$HOME\" ] && \\\n[ 1 ] && . ~/.s\n":    true,
		"[ -n \"$HOME\" ] &&\\\n. ~/.s\n":              true,
		"true&&\\\n. ~/.s\n":                           true,
		"true;. ~/.s\n":                                true,
		"Y=\"a b\" \\\n. ~/.s\n":                       true,
		"Y='a b' . ~/.s\n":                             true,
		"Y=$(echo a b) \\\n. ~/.s\n":                   true,
		"2>/dev/null \\\n. ~/.s\n":                     true,
		"{\\\n\t. ~/.s\n}\n":                           true,
		"true && {\\\n\t[ -f ~/.s ] &&\\\n. ~/.s\n}\n": true,
		"echo \"a; X=1\" . ~/.s\n":                     false,
		": hi # x && . ~/.s\n":                         false,
		"X=\"a\n && . ~/.s\"\n":                        false,
		"# x && . ~/.s\n":                              false,
		"grep . ~/.s\n":                                false,
		"grep \\. ~/.s\n":                              false,
		"cat f | grep . ~/.s\n":                        false,
		"true && grep -c . ~/.s\n":                     false,
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{".s": "MAVEN_OPTS=-Drepo.password=s3cret-223\n"})
		if got := env.unmaskedSecrets(project); masked && len(got) != 0 {
			t.Errorf("%q: %q", rc, got)
		}
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-223"); (got == "the value is ***") != masked {
			t.Errorf("%q: %q", rc, got)
		}
		redact.ForgetSecrets()
	}
}

// Lines that change a variable in the name of a sourced file, HOME for ~: the
// password in the file the shell reads is masked, or gets the cannot-mask
// warning (#223).
func TestMavenrcSourcedNameChangedOnTheLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	for rc, masked := range map[string]bool{
		"F=.a\nF=.s; . \"$HOME/$F\"\n":                         true,
		"F=.a\nexport F=.s; . \"$HOME/$F\"\n":                  true,
		"F=.a\nF=.s && . \"$HOME/$F\"\n":                       false,
		"F=.a\nF=.s && \\\n. \"$HOME/$F\"\n":                   false,
		"F=.s\nF=.a . \"$HOME/$F\"\n":                          true,
		"F=.a\nF=$(echo .s); . \"$HOME/$F\"\n":                 false,
		"F=.a\n[ -n \"$HOME\" ] && F=.s; . \"$HOME/$F\"\n":     false,
		"F=.s; . \"$HOME/$F\"\n":                               true,
		": ${F:=.s} && . \"$HOME/$F\"\n":                       false,
		"F=.a\ntrue&&read F < ~/.n; . \"$HOME/$F\"\n":          false,
		"HOME=\"$HOME/alt\" && . ~/.b\n":                       false,
		"export HOME=\"$HOME/alt\" && . ~/.b\n":                false,
		"[ -n \"$HOME\" ] && HOME=\"$HOME/alt\"; . ~/.b\n":     false,
		"if true; then HOME=\"$HOME/alt\"; fi; . ~/.b\n":       false,
		"HOME=\"$HOME/alt\" || true; . ~/.b\n":                 false,
		"HOME=\"$HOME/alt\" && true\n. ~/.b\n":                 false,
		"true && \\\nHOME=\"$HOME/alt\"\n. \"$HOME/.b\"\n":     true,
		"if [ -n \"$HOME\" ]; then\nX=1\nfi; \\\n. ~/.s\n":     true,
		"if [ -n \"$HOME\" ]; then\n. ~/.a\nfi &&\\\n. ~/.s\n": true,
		"F=.a\nF=.a . \"$HOME/$F\"\n. $HOME/.s\n":              true,
		"f() {\ntrue; . \"$HOME/$F\"\n}\nF=.a\nF=.s\nf\n":      false,
		"F=.a\nread F < ~/.n; . \"$HOME/$F\"\n":                false,
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{
			".a": "Z=1\n", ".b": "Z=1\n", ".n": ".s\n", ".s": "MAVEN_OPTS=-Drepo.password=s3cret-223\n", "alt/.b": "MAVEN_OPTS=-Drepo.password=s3cret-223\n"})
		warned := len(env.unmaskedSecrets(project)) > 0
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		got := redact.Text("the value is s3cret-223") == "the value is ***"
		if masked && !got || !got && !warned {
			t.Errorf("%q: masked %v, warned %v", rc, got, warned)
		}
		redact.ForgetSecrets()
	}
}

// The other ways to write a line that sources a file: \. (as nvm's installer
// does) or the . in quotes, a test that the file is not empty, redirections
// that cannot fail. Its password is masked, without the cannot-mask warning.
// The shells read the file in each (macOS's sh, dash and bash 5) (#232).
func TestMavenrcSourcedOtherForms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	for _, rc := range []string{
		"\\. ~/.s\n",
		"\".\" ~/.s\n",
		"'.' \"$HOME/.s\"\n",
		"[ -s \"$HOME/.s\" ] && \\. \"$HOME/.s\"  # This loads it\n",
		"test -s ~/.s && . ~/.s\n",
		"[ -n \"$HOME\" ] && \\. ~/.s\n",
		"Y=1 \\. ~/.s\n",
		". ~/.s >/dev/null\n",
		". ~/.s 2> /dev/null # quiet\n",
		". ~/.s >/dev/null 2>&1\n",
		">/dev/null . ~/.s </dev/null\n",
		"true && . ~/.s >/dev/null\n",
		"[ -f ~/.s ] && \\. ~/.s 2>/dev/null\n",
		". \"$HOME/my file\"\n",
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{
			".s": "MAVEN_OPTS=-Drepo.password=s3cret-232\n", "my file": "MAVEN_OPTS=-Drepo.password=s3cret-232\n"})
		if got := env.unmaskedSecrets(project); len(got) != 0 {
			t.Errorf("%q: %q", rc, got)
		}
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-232"); got != "the value is ***" {
			t.Errorf("%q: %q", rc, got)
		}
		redact.ForgetSecrets()
	}
	// An empty file fails the test -s, and nothing is sourced.
	env, _, _ := rcEvalEnv(t, "3.9.9", "MAVEN_OPTS=-Xmx1g\n[ -s ~/.e ] && . ~/.e\n", map[string]string{".e": ""})
	if env.rc.unknown != "" || env.rc.vars["MAVEN_OPTS"] != "-Xmx1g" {
		t.Errorf("empty file: %q, %q", env.rc.unknown, env.rc.vars["MAVEN_OPTS"])
	}
}

// A line that sources a file and that jvmup does not read for certain: the
// password in the file it knows is masked, and the line gets the cannot-mask
// warning. What the file sets is not used for the lookups (#232).
func TestMavenrcSourcedInBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const secret = "P=s3cret-232\nMAVEN_OPTS=\"-Drepo.password=$P\"\nMAVEN_ARGS=-Dx=y\n"
	for rc, masked := range map[string]bool{
		// The shell expands $F before the assignment on the line.
		"F=$(echo .s)\nF=.a . \"$HOME/$F\"\n":               false,
		"read F < ~/.n\nF=.a . ~/$F\n":                      false,
		"P=$(echo $HOME/.s)\nP=$HOME/.a \\. \"$P\"\n":       false,
		"if [ -f ~/.s ]; then\n  . ~/.s\nfi\n":              true,
		"if [ -f ~/.s ]; then . ~/.s; fi\n":                 true,
		"if true; then\n:\nelse\n\\. ~/.s >/dev/null\nfi\n": true,
		"for f in 1; do\n. ~/.s\ndone\n":                    true,
		"case $HOME in\n/*) . ~/.s ;;\nesac\n":              true,
		"{ . ~/.s; }\n":                                     true,
		"{\n. ~/.s\n}\n":                                    true,
		"f() {\n. ~/.s\n}\nf\n":                             true,
		"f() { command . ~/.s; }; f\n":                      true,
		". ~/.s; true\n":                                    true,
		". ~/.s || true\n":                                  true,
		". ~/.s >/nodir/log\n":                              true,
		". ~/.s word\n":                                     true,
		"if true; then\n. ~/.o\nfi\n":                       true,
		// zsh and bash's lastpipe run the last command of a pipeline in the
		// shell itself.
		"cat f | . ~/.s\n": true,
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{".a": "Z=1\n", ".n": ".s\n", ".s": secret, ".o": "true && . ~/.s\n"})
		if got := env.unmaskedSecrets(project); len(got) == 0 || strings.Contains(strings.Join(got, ""), "s3cret") {
			t.Errorf("%q: warnings %q", rc, got)
		}
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-232"); (got == "the value is ***") != masked {
			t.Errorf("%q: %q, want masked %v", rc, got, masked)
		}
		redact.ForgetSecrets()
	}
	// In a block, as an assignment there: masked, not used.
	env, _, _ := rcEvalEnv(t, "3.9.9", "MAVEN_ARGS=-B\nif false; then\n. ~/.s\nfi\n", map[string]string{".s": secret})
	if got := env.rc.vars["MAVEN_ARGS"]; got != "-B" {
		t.Errorf("MAVEN_ARGS %q", got)
	}
	// A function that is never called gets no warning for the file it names.
	env, _, project := rcEvalEnv(t, "3.9.9", "f() {\n. ~/.s\n}\n", map[string]string{".s": "MAVEN_OPTS=$(cat f)\n"})
	if got := env.unmaskedSecrets(project); len(got) != 0 || env.rc.unknown != "" {
		t.Errorf("function not called: %q, %q", got, env.rc.unknown)
	}
	// A file that sources itself in a block ends.
	rcEvalEnv(t, "3.9.9", "if true; then\n. ~/.r\n. ~/.r\nfi\n", map[string]string{".r": "if true; then\n. ~/.r\n. ~/.r\nfi\n. ~/.r\n. ~/.r\n"})
}

// Files that rc files source have one limit for all reads, those of a file
// that sources itself included; the . past it gets the cannot-mask warning. A
// file sourced again with the same variables is not read again (#236).
func TestMavenrcSourcedReadsLimited(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	block := func(s string) string { return "if true; then\n" + s + "fi\n" }
	again := strings.Repeat(". ~/.r\n", 16)
	big := strings.Repeat("# "+strings.Repeat("x", 61)+"\n", 4096)
	masked := func(home, project string) bool {
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		defer redact.ForgetSecrets()
		return redact.Text("the value is s3cret-236") == "the value is ***"
	}
	const secret = "MAVEN_OPTS=-Drepo.password=s3cret-236\n"
	for _, tc := range []struct {
		name, rc    string
		files       map[string]string
		least, most int
		masked      bool
	}{
		// 256 KiB, 272 reads before.
		{"large, sources itself", block(again), map[string]string{".r": big[:256<<10-len(again)] + again}, 2, 5, false},
		{"sources itself in a block", block(again), map[string]string{".r": block(again) + secret}, 1, 1, true},
		{"sourced in many blocks", strings.Repeat(block(". ~/.a\n"), 40) + block(". ~/.s\n"), map[string]string{".a": "Z=1\n", ".s": secret}, 2, 2, true},
		{"other variables each time", strings.Repeat("N=x$N\n"+block(". ~/.a\n"), 70) + block(". ~/.s\n"), map[string]string{".a": "Z=1\n", ".s": secret}, maxRCReads, maxRCReads, false},
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", tc.rc, tc.files)
		if n := env.rc.reads.files; n < tc.least || n > tc.most || env.rc.reads.bytes > maxRCReadBytes {
			t.Errorf("%s: %d files read, %d bytes", tc.name, n, env.rc.reads.bytes)
		}
		if got := env.unmaskedSecrets(project); len(got) == 0 {
			t.Errorf("%s: no warning", tc.name)
		}
		if got := masked(home, project); got != tc.masked {
			t.Errorf("%s: masked %v", tc.name, got)
		}
	}
	// Large files read once do not count, in a block or not; past the limit a
	// line outside any block gets the warning too.
	large := strings.Repeat("#", 1<<20)
	for _, tc := range []struct {
		rc            string
		files, warned int
		masked        bool
	}{
		{". ~/.a\n. ~/.b\n. ~/.s\n", 3, 0, true},
		{block(". ~/.a\n. ~/.b\n. ~/.s\n"), 3, 3, true},
		{". ~/.a\n. ~/.a\n. ~/./.a\n. ~/.s\n", 3, 1, true},
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", tc.rc, map[string]string{".a": large, ".b": large, ".s": secret})
		if got := env.unmaskedSecrets(project); len(got) != tc.warned || env.rc.reads.files != tc.files || masked(home, project) != tc.masked {
			t.Errorf("%q: %d files, %q", tc.rc, env.rc.reads.files, got)
		}
	}
}

// Reading a line that sources a file in a block takes as long however many
// variables the lines before it set: this took minutes when each such line
// wrote them all out (#236).
func TestMavenrcManySourcingLines(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	var rc strings.Builder
	for i := range 12000 {
		fmt.Fprintf(&rc, "V%d=1\n", i)
	}
	rc.WriteString("if true; then\n" + strings.Repeat(". ~/.a\n", 18000) + "fi\n")
	start := time.Now()
	env, _, _ := rcEvalEnv(t, "3.9.9", rc.String(), map[string]string{".a": "Z=1\n"})
	if d := time.Since(start); d > 20*time.Second || env.rc.reads.files != 1 {
		t.Errorf("%v, %d files read", d, env.rc.reads.files)
	}
	// The state tells the variables apart, not the way they got their values.
	one, two := &mavenrc{vars: map[string]string{}, functions: map[string]bool{}}, &mavenrc{vars: map[string]string{}, functions: map[string]bool{}}
	one.setVar("A", "1")
	one.setVar("B", "2")
	two.setVar("A", "2")
	two.setVar("B", "1")
	if one.state == two.state {
		t.Error("A=1 B=2 and A=2 B=1 have the same state")
	}
	two.setVar("B", "2")
	two.setVar("A", "1")
	if one.state != two.state {
		t.Error("the same variables have two states")
	}
	two.addFunction("A")
	two.addFunction("A")
	if one.state == two.state {
		t.Error("a function does not change the state")
	}
}

// What a function that is never called sets, and what stands as text after
// true or echo, leaves the name of a sourced file as it is: no cannot-mask
// warning. A call of the function, or a line that may be one, keeps it, also
// when later lines set Maven's variables (#236).
func TestMavenrcSourcedNameKept(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const set = "MAVEN_OPTS=\nMAVEN_ARGS=\nMAVEN_DEBUG_OPTS=\n"
	for rc, warned := range map[string]bool{
		"f() {\n. ~/.x\n}\n. ~/.s\n":                                                   false,
		"f() {\nHOME=\"$HOME/alt\"\n}\n. ~/.s\n":                                       false,
		"f() {\nif true; then\nexport HOME=\"$HOME/alt\"\nfi\n}\n. \"$HOME/.s\"\n":     false,
		"true \\\nF=.s\n. \"$HOME/$F\"\n":                                              false,
		"echo F=.s\n. \"$HOME/$F\"\n":                                                  false,
		"f() {\n. ~/.x\n}\nf\n" + set + ". ~/.s\n":                                     true,
		"f() {\nHOME=\"$HOME/alt\"\n}\nf\n" + set + ". ~/.s\n":                         true,
		"f() {\nHOME=\"$HOME/alt\"\n}\ntime f\n" + set + ". \"$HOME/.s\"\n":            true,
		"f() {\n:\n}\ng() { HOME=\"$HOME/alt\"; }\n. ~/.s\n":                           true,
		"my+f() {\nHOME=\"$HOME/alt\"\n}\nmy+f\n" + set + ". ~/.s\n":                   true,
		"my+f() {\n. ~/.x\n}\nmy+f\n" + set + ". ~/.s\n":                               true,
		"test() {\nHOME=\"$HOME/alt\"\n}\ntest -f ~/.s && . ~/.s\n" + set + ". ~/.s\n": true,
		"command() {\nHOME=\"$HOME/alt\"\n}\ncommand -v java\n" + set + ". ~/.s\n":     true,
		"command() {\n. ~/.x\n}\ncommand -V java\n" + set + ". ~/.s\n":                 true,
		"if true; then\n. ~/.x\nfi\n" + set + ". ~/.s\n":                               true,
		"f() {\n. ~/.x\n}\nif true; then\n. ~/.x\nfi\n" + set + ". ~/.s\n":             true,
		"true() { F=.s; }\ntrue F=.a\n" + set + ". \"$HOME/$F\"\n":                     true,
		"true && F=.s\n. \"$HOME/$F\"\n":                                               true,
		"HOME=\"$HOME/alt\"\n. ~/.s\n":                                                 true,
		"f() {\n. ~/.x\n}\neval f\n" + set + "[ -n \"$HOME\" ] && . ~/.s\n":            true,
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", "F=.a\n"+rc, map[string]string{
			".a": "Z=1\n", ".s": "Z=1\n", ".x": "HOME=\"$HOME/alt\"\n", "alt/.s": "MAVEN_OPTS=-Drepo.password=s3cret-236\n"})
		if got := env.unmaskedSecrets(project); len(got) > 0 != warned {
			t.Errorf("%q: %q", rc, got)
		}
	}
}

// A password that a file sourced in a block gives a variable is masked where a
// later line gives it to Maven, as is one in a file sourced through \command;
// both keep the warning (#236).
func TestMavenrcSourcedVariableMasked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	for _, rc := range []string{
		"if true; then\n. ~/.p\nfi\nMAVEN_OPTS=-Drepo.password=$P\n",
		"P=x\nif true; then\n. ~/.p\nfi\nexport MAVEN_OPTS=\"$MAVEN_OPTS -Drepo.password=$P\"\n",
		"f() {\n. ~/.p\n}\nf\nMAVEN_OPTS=-Drepo.password=$P\n",
		"{ . ~/.p; }\nexport REPO_PASSWORD=$P\n",
		"\\command . ~/.s\n",
		"\"command\" -p \\. ~/.s\n",
		"if true; then\n. ~/.p\nfi\nQ=$P\nMAVEN_OPTS=-Drepo.password=$Q\n",
		"if true; then\n. ~/.p\nfi\nQ=-Drepo.password=$P\nR=\"-B $Q\"\nexport MAVEN_OPTS=\"$R\"\n",
	} {
		env, home, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{".p": "P=s3cret-236\n", ".s": "MAVEN_OPTS=-Drepo.password=s3cret-236\n"})
		if got := env.unmaskedSecrets(project); len(got) == 0 || strings.Contains(strings.Join(got, ""), "s3cret") {
			t.Errorf("%q: warnings %q", rc, got)
		}
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-236"); got != "the value is ***" {
			t.Errorf("%q: %q", rc, got)
		}
		redact.ForgetSecrets()
	}
}

// A file that jvmup may not read as the shell does gets the warning that
// jvmup cannot mask what it sets, though no line it reads would give Maven a
// password: a function whose name is unusual or that of a command jvmup reads
// as the shell's own, a command after the end of a function, or a block whose
// end jvmup does not find. Each form gives Maven the password in one of sh,
// dash and bash (#238).
func TestMavenrcNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const set = "MAVEN_OPTS=\nMAVEN_ARGS=\nMAVEN_DEBUG_OPTS=\n"
	for rc, warned := range map[string]bool{
		"my+f() {\neval \". ~/.s\"\n}\nmy+f\n":                          true,
		"function my+f {\neval \". ~/.s\"\n}\nmy+f\n":                   true,
		"@f() {\neval \". ~/.s\"\n}\n@f\n":                              true,
		"1f() {\neval \". ~/.s\"\n}\n1f\n":                              true,
		"if true; then g() { eval \". ~/.s\"; }; fi\ng\n":               true,
		"read F < ~/.n\nf() (\n:\n); \\command . \"$HOME/$F\"\n":        true,
		"read F < ~/.n\nf() {\n:\n}; \\command . \"$HOME/$F\"\n":        true,
		"f() {\n:\nif true; then :; fi }\nHOME=\"$HOME/alt\"\n. ~/.a\n": true,
		"f() {\nfor i in 1; do :; done }\nHOME=\"$HOME/alt\"\n. ~/.a\n": true,
		"f() {\ncase a in b) ;; esac }\nHOME=\"$HOME/alt\"\n. ~/.a\n":   true,
		"f() {\n( : ) }\nHOME=\"$HOME/alt\"\n. ~/.a\n":                  true,
		"f() {\n{ :; } }\nHOME=\"$HOME/alt\"\n. ~/.a\n":                 true,
		"command() {\n. ~/.h\n}\ncommand -v java\n. \"$HOME/.a\"\n":     true,
		"command() {\n. ~/.s\n}\n" + set + "command -v java\n":          true,
		"test() {\n. ~/.h\n}\ntest -f x\n. \"$HOME/.a\"\n":              true,
		"alias [=\". ~/.s; :\"\n" + set + "[ -f /x ]\n":                 true,
		"if true; then\n. ~/.g\nfi\n" + set + "g\n":                     true,
		". ~/.g; true\n" + set + "g\n":                                  true,
		"if true; then\n. ~/.c\nfi\n" + set + "command -v java\n":       true,
		"F=.s\n(\nX=$(echo)\nF=.a\n)\n. \"$HOME/$F\"\n":                 true,
		"alias test=\". ~/.s\"\n" + set + "test -f ~/.a && . ~/.a\n":    true,

		"F=.s\nf(){\nF=.a\n}\n. \"$HOME/$F\"\n":                                       true,
		"die(){\necho \"$1\"\nexit 1\n}\neval \". ~/.s\"\n":                           true,
		"f() { echo $${x; }\nMAVEN_OPTS=-Xmx1g\n":                                     false,
		"log(){ echo \"$@\" >&2; }\nMAVEN_OPTS=-Xmx1g\n":                              false,
		"log(){\necho \"$@\" >&2\n}\nMAVEN_OPTS=-Xmx1g\n":                             false,
		"cp /x/a{,.$(date +%F)}\nMAVEN_OPTS=-Xmx1g\n":                                 false,
		"echo Using $(which java) for Maven\nMAVEN_OPTS=-Xmx1g\n":                     false,
		"echo \"usage; test() runs\" # (exit() is not called)\nMAVEN_OPTS=-Xmx1g\n":   false,
		"f() {\nif true; then :; fi\n}\n. ~/.a\n":                                     false,
		"f() { if true; then :; fi; }\n. ~/.a\n":                                      false,
		"f() (\n:\n)\nMAVEN_OPTS=-Xmx1g\n":                                            false,
		"my-f() {\necho x\n}\nMAVEN_OPTS=-Xmx1g\n":                                    false,
		"f () {\necho x\n}\nX=$(echo a)\nMAVEN_OPTS=-Xmx1g\n":                         false,
		"case $X in\na) echo a ;;\nb|c) echo b ;;\nesac\nMAVEN_OPTS=-Xmx1g\n":         false,
		"cat <<E\nif {\nE\nMAVEN_OPTS=-Xmx1g\n":                                       false,
		"for i in 1 2; do\nif [ $i = 1 ]; then echo a; fi\ndone\nMAVEN_OPTS=-Xmx1g\n": false,
		"while true; do\ncase x in\n(x) break ;;\nesac\ndone\nMAVEN_OPTS=-Xmx1g\n":    false,
		"if true; then\necho \"a }\" ')'\nfi\nA=x # fi }\nMAVEN_OPTS=-Xmx1g\n":        false,
		"cat <<<\"$X\" >/dev/null\nf() {\n:\n}\nMAVEN_OPTS=-Xmx1g\n":                  false,
		"cat <<<\"$X\" >/dev/null\neval \". ~/.s\"\n":                                 true,
		"f() {\nlocal A=()\nA=()\n}\n[ -d /x ] || {\necho a\n}\nMAVEN_OPTS=-Xmx1g\n":  false,
		"[ -d /x ] || {\necho a\n}\n(\ncd /\n)\nMAVEN_OPTS=-Xmx1g\n":                  false,
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{
			".a": "Z=1\n", ".n": ".s\n", ".h": "HOME=\"$HOME/alt\"\n", ".g": "g() {\neval \". ~/.s\"\n}\n", ".c": "command() {\n. ~/.s\n}\n",
			".s": "MAVEN_OPTS=-Drepo.password=s3cret-238\n", "alt/.a": "MAVEN_OPTS=-Drepo.password=s3cret-238\n"})
		if got := env.unmaskedSecrets(project); len(got) > 0 != warned {
			t.Errorf("%q: %q", rc, got)
		}
	}
	// The lines after a here-string are read.
	env, home, project := rcEvalEnv(t, "3.9.9", "cat <<<\"$X\"\nMAVEN_OPTS=-Drepo.password=s3cret-238\n", nil)
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
	if got := redact.Text("the value is s3cret-238"); got != "the value is ***" || len(env.unmaskedSecrets(project)) != 0 {
		t.Errorf("here-string: %q", got)
	}
	// $$ is the shell's process ID: $${ opens nothing.
	redact.ForgetSecrets()
	env, home, project = rcEvalEnv(t, "3.9.9", "f() { echo $${x; }\nP=s3cret-238\nMAVEN_OPTS=-Drepo.password=$P\n", nil)
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
	if got := redact.Text("the value is s3cret-238"); got != "the value is ***" || len(env.unmaskedSecrets(project)) != 0 {
		t.Errorf("$${: %q", got)
	}
	// What a function written name(){ sets is masked, with a warning.
	for _, rc := range []string{
		"setpw(){\nP=s3cret-238\n}\nsetpw\nMAVEN_OPTS=-Drepo.password=$P\n",
		"F=.a\npick(){\nF=.s\n}\npick\n. \"$HOME/$F\"\n",
		"up(){\nHOME=\"$HOME/alt\"\n}\nup\n. ~/.a\n",
	} {
		redact.ForgetSecrets()
		env, home, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{
			".a": "Z=1\n", ".s": "MAVEN_OPTS=-Drepo.password=s3cret-238\n", "alt/.a": "MAVEN_OPTS=-Drepo.password=s3cret-238\n"})
		RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		if got := redact.Text("the value is s3cret-238"); got != "the value is ***" || len(env.unmaskedSecrets(project)) == 0 {
			t.Errorf("%q: %q", rc, got)
		}
	}
	// Many values of a variable, copied many times: quick.
	var many strings.Builder
	for i := range 700 {
		fmt.Fprintf(&many, "P=a%d\n", i)
	}
	many.WriteString("if true; then\n. ~/.a\nfi\n" + strings.Repeat("Q=$P\n", 700))
	start := time.Now()
	rcEvalEnv(t, "3.9.9", many.String(), map[string]string{".a": "Z=1\n"})
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("copies: %v", d)
	}
	// One warning, however many lines.
	env, _, project = rcEvalEnv(t, "3.9.9", strings.Repeat("fi\n", 50), nil)
	if got := env.unmaskedSecrets(project); len(got) != 1 || !strings.Contains(got[0], "line 1 ") {
		t.Errorf("%q", got)
	}
}

// Where a function written name(){ ends, what a file sourced in a function or
// with source defines, and a $(...) over several lines in a ( ) group: each
// form with a warning gives Maven the password in one of sh, dash and bash
// (#244).
func TestMavenrcFunctionEnds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	const set, last = "MAVEN_OPTS=\nMAVEN_ARGS=\nMAVEN_DEBUG_OPTS=\n", "eval \". ~/.s\"\n"
	for rc, warned := range map[string]bool{
		"ld() {\n. ~/.c\n}\nld\n" + set + "command -v java\n":                 true,
		"ld() {\n. ~/.c\n}\nh() {\nld\n}\nh\n" + set + "command -v java\n":    true,
		"ld() {\n. ~/.l\n}\nld\n" + set + "[ -f /x ]\n":                       true,
		"source ~/.g\n" + set + "g\n":                                         true,
		"if true; then\nsource ~/.c\nfi\n" + set + "command -v java\n":        true,
		"F=.s\n(\nX=$(\necho\n)\nF=.a\n)\n. \"$HOME/$F\"\n":                   true,
		"F=.s\n(\nX=$(case x in x) echo 1;; esac)\nF=.a\n)\n. \"$HOME/$F\"\n": true,
		"f(){ { :; }\nreturn\n}\n" + last:                                     true,
		"f(){ { :; }\nexit 1\n}\n" + last:                                     true,
		"{f() {\n" + last + "}\n{f\n":                                         true,
		"function die(){\necho \"$1\"\nexit 1\n}\n" + last:                    true,
		"function die(){\nreturn\n}\n" + last:                                 true,
		"a(){ :; }; die(){\nexit 1\n}\n" + last:                               true,
		"a(){ :; }; b(){ :; }; die(){\nexit 1\n}\n" + last:                    true,
		"a(){\nX={a,$(echo b)}\nexit 1\n}\n" + last:                           true,
		"a() {\nX={a,$(echo b)}\nexit 1\n}\n" + last:                          true,
		"g() {\nf(){\n:\n}\nexit 1\n}\n" + last:                               true,
		"g() {\nf(){ :; }\nexit 1\n}\n" + last:                                true,
		"false && {\nf(){\n:\n}\nexit 1\n}\n" + last:                          true,
		"false && {\na(){ :; }; f(){ :; }\nreturn\n}\n" + last:                true,
		"false && { \\\nf(){\n:\n}\nexit 1\n}\n" + last:                       true,
		"a(){\nif true; then :; fi\n{ :; }\nexit 1\n}\n" + last:               true,

		"f() { echo ${1:-$(pwd)}; }\nMAVEN_OPTS=-Xmx1g\n":                                        false,
		"{ X=${X:-$(pwd)}; }\nMAVEN_OPTS=-Xmx1g\n":                                               false,
		"[ -n \"$J\" ] || { export J=${J:-$(date)}; }\nMAVEN_OPTS=-Xmx1g\n":                      false,
		"if true; then { J=${J:-$(date)}; } fi\nMAVEN_OPTS=-Xmx1g\n":                             false,
		"f() { X=$(date); }\nMAVEN_OPTS=-Xmx1g\n":                                                false,
		"f() {\nX=$(date)\n}\nMAVEN_OPTS=-Xmx1g\n":                                               false,
		"f() {\n{ X=$(date) ; }\n[ -d \"$(pwd)\" ] && { echo $(date); }\n}\nMAVEN_OPTS=-Xmx1g\n": false,
		"f() {\nX=(\na\nb\n)\nY=$(\necho a\n)\n}\nMAVEN_OPTS=-Xmx1g\n":                           false,
		"function log(){\necho \"$@\" >&2\n}\nMAVEN_OPTS=-Xmx1g\n":                               false,
		"function log(){ echo \"$@\" >&2; }\nMAVEN_OPTS=-Xmx1g\n":                                false,
		"log(){ { echo \"$@\"; } >&2; }\nMAVEN_OPTS=-Xmx1g\n":                                    false,
		"log(){ { echo a; }\necho b\n}\nMAVEN_OPTS=-Xmx1g\n":                                     false,
		"a(){ :; }; log(){\necho b\n}\nMAVEN_OPTS=-Xmx1g\n":                                      false,
		"a(){ :; }; b(){ echo b; }\nMAVEN_OPTS=-Xmx1g\n":                                         false,
		"a(){\n:\n}; b(){\necho b\n}\nMAVEN_OPTS=-Xmx1g\n":                                       false,
		"die(){ echo \"$1\" >&2; exit 1; }\nMAVEN_OPTS=-Xmx1g\n":                                 false,
		"X=$(\necho\n)\nMAVEN_OPTS=-Xmx1g\n":                                                     false,
		"echo JAVA=$(which java) for Maven\nMAVEN_OPTS=-Xmx1g\n":                                 false,
		"X=$(echo a)\nif [ -n \"$X\" ]; then echo $(echo b); fi\nMAVEN_OPTS=-Xmx1g\n":            false,
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, map[string]string{
			".a": "Z=1\n", ".g": "g() {\neval \". ~/.s\"\n}\n", ".c": "command() { eval \". ~/.s\"; }\n", ".l": "alias [='eval . ~/.s; :'\n",
			".s": "MAVEN_OPTS=-Drepo.password=s3cret-244\n"})
		if got := env.unmaskedSecrets(project); len(got) > 0 != warned {
			t.Errorf("%q: %q", rc, got)
		}
	}
	// The warning names a function only for a line in one (#247).
	const inFunction, inBlock, after = "(in a function, which may not run)", "(in a condition, loop, subshell or { } group, which may not run)", "(after a function whose end jvmup may misplace)"
	for rc, want := range map[string]string{
		"true && { \\\nlog(){\necho \"$@\"\n}\nMAVEN_OPTS=-Xmx1g\n}\n": "line 5 " + inBlock,
		"{\nlog(){\necho \"$@\"\n}\nMAVEN_OPTS=-Xmx1g\n}\n":            "line 5 " + inBlock,
		"{\nlog(){ echo \"$@\"; }\nMAVEN_OPTS=-Xmx1g\n}\n":             "line 3 " + inBlock,
		"log(){\nMAVEN_OPTS=-Xmx1g\n}\n":                               "line 2 " + inFunction,
		"g() {\nf(){\n:\n}\nexit 1\n}\n":                               "line 5 " + inFunction,
		"g()\n{\nf(){\n:\n}\nMAVEN_OPTS=-Xmx1g\n}\n":                   "line 6 " + inFunction,
		"function g # c\n\n{\nf(){ :; }\nexit 1\n}\n":                  "line 5 " + inFunction,
		"h() { :; }\n{\nf(){\n:\n}\nexit 1\n}\n":                       "line 6 " + inBlock,
		"{\nf(){\n:\n}\nk(){\nMAVEN_OPTS=-Xmx1g\n}\n}\n":               "line 6 " + inFunction,
		"(\na(){ :; }; f(){\n{ \\\n:\n}\n}\n)\nMAVEN_OPTS=-Xmx1g\n":    "line 8 " + after,
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, nil)
		if got := env.unmaskedSecrets(project); len(got) != 1 || !strings.Contains(got[0], want) && !strings.Contains(got[0], strings.Replace(want, " (", " may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read (", 1)) {
			t.Errorf("%q: %q, want %s", rc, got, want)
		}
	}
	// A copy of a variable with many values is masked.
	var many strings.Builder
	for i := range 100 {
		fmt.Fprintf(&many, "P=a%d\n", i)
	}
	many.WriteString("if true; then\n. ~/.p\nfi\nQ=$P\nMAVEN_OPTS=-Drepo.password=$Q\n")
	_, home, project := rcEvalEnv(t, "3.9.9", many.String(), map[string]string{".p": "P=s3cret-244\n"})
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
	if got := redact.Text("the value is s3cret-244"); got != "the value is ***" {
		t.Errorf("copy: %q", got)
	}
}

// inLoop names the words that open a loop itself: they are those that done
// ends (#250).
func TestInLoopWords(t *testing.T) {
	for w := range shellBlockWords {
		if got, want := inLoop([]string{"{", w, "("}, nil), slices.Contains(shellOpeners["done"], w); got != want {
			t.Errorf("%s: in a loop %v, want %v", w, got, want)
		}
	}
}
