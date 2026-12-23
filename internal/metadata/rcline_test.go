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
	rc := readMavenrc(env(map[string]string{"HOME": home}), "linux")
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
// these lines: jvmup reads them, and masks the password. One the
// environment holds empty, as here, counts as not set for = too, where the
// shells keep it: jvmup then reads more than Maven gets (#216).
func TestMavenrcDefaultAssignments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	t.Cleanup(redact.ForgetSecrets)
	for _, tc := range []struct {
		name, rc, env string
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
// name it does not read, get the cannot-mask warning. macOS's sh gave
// MAVEN_OPTS the value for each of them, dash for all but those of printf
// and declare (#216).
func TestMavenUnmaskedSecretsIndirectSets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	const one, all = " may set MAVEN_OPTS in a way jvmup does not read (", " may set MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS in a way jvmup does not read ("
	for rc, want := range map[string]string{
		": ${MAVEN_OPTS:=-Drepo.password=$(cat pw)}\n":                  "1" + one + "a command substitution)",
		": \"${MAVEN_OPTS:=`cat args`}\"\n":                             "1" + one + "a command substitution)",
		"read PW <pw\n: ${MAVEN_OPTS:=-Drepo.password=$PW}\n":           "2" + one + "a line jvmup does not read)",
		": ${MAVEN_OPTS:=\\\n-Drepo.password=s3cret}\n":                 "1" + one + "a line jvmup does not read)",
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
		"export \"MAVEN_OPTS=-Drepo.password=s3cret x\"\n":              "1" + one + "export with a name jvmup does not read)",
		"export 'MAVEN_OPTS=-Drepo.password=s3cret x'\n":                "1" + one + "export with a name jvmup does not read)",
		"export MAVEN_\"OPTS=-Drepo.password=s3cret\"\n":                "1" + one + "export with a name jvmup does not read)",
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
	} {
		env, _, project := rcEvalEnv(t, "3.9.9", rc, nil)
		got := env.unmaskedSecrets(project)
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "~/.mavenrc line "+want) || strings.Contains(got[0], "s3cret")) {
			t.Errorf("%q: %q, want %q", rc, got, want)
		}
	}
}
