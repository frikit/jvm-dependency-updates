package metadata

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// evalEnv is the environment of the mvn script of version, Unix, with vars
// as its variables.
func evalEnv(version string, vars map[string]string) mavenEnv {
	return mavenEnv{getenv: func(k string) string { return vars[k] },
		lookPath: func(string) (string, error) { return "", errors.New("not found") }, version: version, goos: "linux"}
}

// The eval of the scripts of rc-4 and rc-5 reads MAVEN_OPTS, then the lines
// of .mvn/jvm.config, then MAVEN_DEBUG_OPTS, before MAVEN_ARGS: what they
// assign, MAVEN_ARGS reads (both scripts under macOS's sh and dash, a java
// that printed its arguments: MAVEN_OPTS='-Dx=${U:=a}' MAVEN_ARGS='-s
// $U.xml' gave -Dx=a -s a.xml; MAVEN_DEBUG_OPTS='-Dy=${U:=d}' -s d.xml; U=pre
// in the environment -s pre.xml; a line -Dj=${U:=c} of .mvn/jvm.config -s
// c.xml, which jvmup reads since it evaluates that file) (#164, #177).
func TestEvalMavenOptsAssignments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		vars  map[string]string
		files map[string]string
		user  string
		// pass is whether jvmup passes -s itself.
		pass bool
	}{
		{name: "MAVEN_OPTS", vars: map[string]string{"MAVEN_OPTS": "-Dx=${U:=a}"}, user: "a.xml", pass: true},
		{name: "MAVEN_DEBUG_OPTS", vars: map[string]string{"MAVEN_DEBUG_OPTS": "-Dy=${U:=d}"}, user: "d.xml", pass: true},
		{name: "set in the environment", vars: map[string]string{"MAVEN_OPTS": "-Dx=${U:=a}", "U": "pre"}, user: "pre.xml", pass: true},
		{name: "MAVEN_OPTS first", vars: map[string]string{"MAVEN_OPTS": "-Dx=${U:=a}", "MAVEN_DEBUG_OPTS": "-Dy=${U:=d}"}, user: "a.xml", pass: true},
		// What jvmup cannot evaluate assigns a value it does not know: -s
		// then stays in MAVEN_ARGS, as written (#144).
		{name: "an assignment jvmup cannot evaluate", vars: map[string]string{"MAVEN_OPTS": "-Dx=${U:=$(printf a)}"}, user: "$U.xml"},
		{name: "a line of .mvn/jvm.config", files: map[string]string{".mvn/jvm.config": "-Dj=${U:=c}\n"}, user: "c.xml", pass: true},
		// A file jvmup does not follow (a backslash the echo of each script
		// reads) assigns what it does
		// not know.
		{name: "a line of .mvn/jvm.config jvmup does not follow", files: map[string]string{".mvn/jvm.config": "-Dj=${U:=c} -Dk='a\\b'\n"}, user: "$U.xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
				vars := map[string]string{"MAVEN_ARGS": "-s $U.xml -B"}
				for k, v := range tc.vars {
					vars[k] = v
				}
				f := mavenSettingsFiles(true, dir, t.TempDir(), evalEnv(version, vars))
				user := filepath.Join(dir, tc.user)
				if f.user != user {
					t.Errorf("%s: user %q, want %q", version, f.user, user)
				}
				if tc.pass && (!slices.Equal(f.args, []string{"-s", user}) || f.rest != "'-B'") || !tc.pass && (len(f.args) != 0 || f.rest != "'-s' $U.xml '-B'") {
					t.Errorf("%s: args %q rest %s", version, f.args, f.rest)
				}
			}
		})
	}
	// MAVEN_ARGS comes after MAVEN_OPTS: its assignment does not reach it
	// (the scripts gave -Dx= -s b.xml).
	env := evalEnv("4.0.0-rc-5", map[string]string{"MAVEN_OPTS": "-Dx=$U", "MAVEN_ARGS": "-s ${U:=b}.xml"})
	if got := env.mavenOptsArgs(t.TempDir()); !slices.Equal(got, []string{"-Dx="}) {
		t.Errorf("MAVEN_OPTS %q", got)
	}
	// Maven 3 and rc-7 do not eval MAVEN_OPTS.
	dir := t.TempDir()
	for _, version := range []string{"3.9.9", "4.0.0-rc-7"} {
		f := mavenSettingsFiles(true, dir, t.TempDir(), evalEnv(version, map[string]string{"MAVEN_OPTS": "-Dx=${U:=a}", "MAVEN_ARGS": "-s $U.xml"}))
		if f.user != filepath.Join(dir, "$U.xml") {
			t.Errorf("%s: user %q", version, f.user)
		}
	}
}

// The eval stops on a bad substitution in MAVEN_OPTS too, before Maven
// starts (the scripts of rc-4 and rc-5 under macOS's sh and dash:
// MAVEN_OPTS='-Dx=${a.b}'); the warning names MAVEN_OPTS (#164).
func TestEvalMavenOptsStop(t *testing.T) {
	for _, tc := range []struct{ name, in, text string }{
		{"MAVEN_OPTS", "-Dx=${a.b}", "${a.b}"},
		{"MAVEN_DEBUG_OPTS", "-Dy=${c.d}", "${c.d}"},
	} {
		for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
			f := mavenSettingsFiles(true, t.TempDir(), t.TempDir(), evalEnv(version, map[string]string{tc.name: tc.in, "MAVEN_ARGS": "-Dz=${e.f}"}))
			want := `"bad substitution" for ` + tc.text + " in " + tc.name
			if len(f.warnings) != 1 || !strings.Contains(f.warnings[0], want) {
				t.Errorf("%s %s: warnings %q, want one with %s", version, tc.name, f.warnings, want)
			}
		}
	}
}

// Under the eval MAVEN_OPTS is read as shell words, as MAVEN_ARGS is: quotes
// removed, $NAME replaced (observed with rc-4 and rc-5: '"-Dz=a b"
// -Dw=$HOME' gave -Dz=a b and the home folder); a word jvmup cannot
// evaluate is read as written. The JVM properties jvmup reads for Maven
// come from there (#164).
func TestEvalMavenOptsArgs(t *testing.T) {
	dir := t.TempDir()
	vars := map[string]string{"MAVEN_OPTS": `"-Dz=a b" -Dw=$HOME "-Dk=$(printf x y)" -Dhttps.proxyHost=$PROXY`, "HOME": "/home/u", "PROXY": "proxy.example.com"}
	got := evalEnv("4.0.0-rc-5", vars).mavenOptsArgs(dir)
	if want := []string{"-Dz=a b", "-Dw=/home/u", "-Dk=$(printf x y)", "-Dhttps.proxyHost=proxy.example.com"}; !slices.Equal(got, want) {
		t.Errorf("rc-5: %q, want %q", got, want)
	}
	if p := mavenJVMProperties(dir, evalEnv("4.0.0-rc-4", vars)); p["https.proxyHost"].value != "proxy.example.com" {
		t.Errorf("rc-4: proxy %q", p["https.proxyHost"].value)
	}
	got = evalEnv("3.9.9", vars).mavenOptsArgs(dir)
	if want := []string{"-Dz=a b", "-Dw=$HOME", "-Dk=$(printf x y)", "-Dhttps.proxyHost=$PROXY"}; !slices.Equal(got, want) {
		t.Errorf("3.9.9: %q, want %q", got, want)
	}
}

// Under the eval a -D option of MAVEN_OPTS or MAVEN_DEBUG_OPTS takes the
// value of a variable the rc files set without exporting it: that value is
// masked too, as for MAVEN_ARGS (#164).
func TestRegisterEvalOptsSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	home, project := t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".mavenrc": "P=optsPw164\nQ=debugPw164\nMAVEN_OPTS='-Drepo.password=$P'\nMAVEN_DEBUG_OPTS='-Dother.token=$Q'\n"})
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_DEBUG_OPTS", "")
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "4.0.0-rc-4"})
	if got := redact.Text("x optsPw164 debugPw164 y"); got != "x *** *** y" {
		t.Errorf("%q", got)
	}
}

// A password-like -D option whose value the eval of rc-4 and rc-5 makes
// with what jvmup does not evaluate (a command substitution, a positional
// parameter, a variable an assignment it could not evaluate sets) reaches
// Maven with a value jvmup does not know, and cannot mask: a warning names
// the option and the variable, never the word (#164).
func TestMavenUnmaskedSecrets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		vars  map[string]string
		files map[string]string
		// want are the option and variable of each warning; "?" for an
		// option whose name is not known.
		want [][2]string
	}{
		{name: "command substitution", vars: map[string]string{"MAVEN_ARGS": `-Drepo.password=$(printf dummy-164) -B`}, want: [][2]string{{"repo.password", "MAVEN_ARGS"}}},
		{name: "after an assignment (#154)", vars: map[string]string{"MAVEN_ARGS": `-Dx=${U:=dummy-164} -Drepo.password=$(echo "$U")`}, want: [][2]string{{"repo.password", "MAVEN_ARGS"}}},
		{name: "quoted, backquotes, --define, -D apart", vars: map[string]string{"MAVEN_ARGS": "\"-Da.password=$(printf dummy-164)\" -Db.token=`printf dummy-164` --define=c.secret=$1 -D d.apikey=$(printf dummy-164)"},
			want: [][2]string{{"a.password", "MAVEN_ARGS"}, {"b.token", "MAVEN_ARGS"}, {"c.secret", "MAVEN_ARGS"}, {"d.apikey", "MAVEN_ARGS"}}},
		{name: "a variable an assignment jvmup cannot evaluate sets", vars: map[string]string{"MAVEN_OPTS": `"-Dx=${V:=$(printf dummy-164)}"`, "MAVEN_ARGS": `-Drepo.password=$V`}, want: [][2]string{{"repo.password", "MAVEN_ARGS"}}},
		{name: "MAVEN_OPTS", vars: map[string]string{"MAVEN_OPTS": `-Dx.password=$(printf dummy-164)`}, want: [][2]string{{"x.password", "MAVEN_OPTS"}}},
		{name: "MAVEN_DEBUG_OPTS", vars: map[string]string{"MAVEN_DEBUG_OPTS": `-Dx.passwd=$(printf dummy-164)`}, want: [][2]string{{"x.passwd", "MAVEN_DEBUG_OPTS"}}},
		{name: ".mvn/jvm.config", files: map[string]string{".mvn/jvm.config": "-Dj.password=$(printf dummy-164)\n-Dk=1\n-Dl.token=$PW\n"}, want: [][2]string{{"j.password", ".mvn/jvm.config"}}},
		{name: ".mvn/jvm.config jvmup does not follow", files: map[string]string{".mvn/jvm.config": "-Dj.password=$(printf dummy-164)\n-Dk='1\\t2'\n-Dl.token=$PW\n"}, want: [][2]string{{"j.password", ".mvn/jvm.config"}, {"l.token", ".mvn/jvm.config"}}},
		{name: "a name jvmup cannot evaluate", vars: map[string]string{"MAVEN_ARGS": `-D$(printf a.password)=dummy-164`}, want: [][2]string{{"?", "MAVEN_ARGS"}}},
		{name: "the same option twice", vars: map[string]string{"MAVEN_ARGS": `-Drepo.password=$(printf dummy-164) -Drepo.password=$(printf dummy-164)`}, want: [][2]string{{"repo.password", "MAVEN_ARGS"}}},
		// jvmup knows these values, or they are no secrets.
		{name: "known values", vars: map[string]string{"MAVEN_OPTS": `-Dx.password=$P`, "MAVEN_ARGS": `-Drepo.password="$P" "-Dname=$(printf dummy-164)" -Dk.token=${W:=dummy-164}`, "P": "dummy-164"},
			files: map[string]string{".mvn/jvm.config": "-Dj.password=dummy-164 \"-Dk=$(printf dummy)\" -Dl.token=$P\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
				got := evalEnv(version, tc.vars).unmaskedSecrets(dir)
				if len(got) != len(tc.want) {
					t.Fatalf("%s: %q, want %d", version, got, len(tc.want))
				}
				for i, w := range tc.want {
					if strings.Contains(got[i], "dummy") || strings.Contains(got[i], "printf") || !strings.Contains(got[i], "Maven "+version+" runs "+w[1]+" through eval") {
						t.Errorf("%s: %q", version, got[i])
					}
					if unread := strings.Contains(tc.name, "not follow"); w[1] == ".mvn/jvm.config" && strings.Contains(got[i], "set the option in MAVEN_OPTS") != unread {
						t.Errorf("%s: %q", version, got[i])
					}
					if named := strings.Contains(got[i], "-D"+w[0]+" a value"); named != (w[0] != "?") {
						t.Errorf("%s: %q, want -D%s", version, got[i], w[0])
					}
				}
			}
		})
	}
	// Only the scripts of rc-4 and rc-5 eval; mvn.cmd and a JAR-based
	// wrapper do not.
	vars := map[string]string{"MAVEN_ARGS": `-Drepo.password=$(printf dummy-164)`}
	for _, env := range []mavenEnv{evalEnv("3.9.9", vars), evalEnv("4.0.0-rc-7", vars), evalEnv("", vars)} {
		if got := env.unmaskedSecrets(t.TempDir()); got != nil {
			t.Errorf("%s: %q", env.version, got)
		}
	}
	win := evalEnv("4.0.0-rc-5", vars)
	win.goos = "windows"
	wrapper := evalEnv("4.0.0-rc-5", vars)
	wrapper.config = true
	if win.unmaskedSecrets(t.TempDir()) != nil || wrapper.unmaskedSecrets(t.TempDir()) != nil {
		t.Error("warned for mvn.cmd or a JAR-based wrapper")
	}
}

// MavenUnmaskedSecrets reads the environment of the Maven that runs the
// build (#164).
func TestMavenUnmaskedSecretsEnvironment(t *testing.T) {
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("MAVEN_ARGS", `-Drepo.password=$(printf dummy-164)`)
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_DEBUG_OPTS", "")
	got := MavenUnmaskedSecrets(t.TempDir(), "4.0.0-rc-5", MavenLauncher{})
	if want := runtime.GOOS != "windows"; (len(got) == 1) != want {
		t.Errorf("%q", got)
	}
}

// Of a value jvmup does not know, the text as written is masked, whole:
// jvmup reads the option as written, and may print it as its value (#164).
func TestRegisterEvalKeptText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mvn.cmd does not eval")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("MAVEN_ARGS", `-Drepo.password=$(printf kept-164) "-Dother.token=$(printf a b)"`)
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_DEBUG_OPTS", "")
	RegisterSecrets(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5"})
	if got := redact.Text("x $(printf kept-164) $(printf a b) y"); got != "x *** *** y" {
		t.Errorf("%q", got)
	}
}

// rcEvalEnv is the environment of the mvn script of version for the build
// in project, its rc files ~/.mavenrc with rc (HOME in a temporary folder),
// as RegisterSecrets reads it.
func rcEvalEnv(t *testing.T, version, rc string, files map[string]string) (env mavenEnv, home, project string) {
	t.Helper()
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	home, project = t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".mavenrc": rc})
	writeFiles(t, home, files)
	t.Setenv("HOME", home)
	for _, k := range []string{"MAVEN_SKIP_RC", "MAVEN_ARGS", "MAVEN_OPTS", "MAVEN_DEBUG_OPTS", "P", "Q"} {
		t.Setenv(k, "")
	}
	env = defaultMavenEnv.forBuild(project, MavenLauncher{})
	env.version = version
	return env, home, project
}

// A variable that an rc file sets in a way jvmup does not read (a command
// substitution, a condition, read, a sourced file) has a value only the
// script's shell knows: the -D option that names it gets the warning
// (the scripts of rc-4 and rc-5 sourced ~/.mavenrc with
// P=$(printf v) and MAVEN_ARGS='-Drepo.password=$P', and with if true;
// then Q=w; fi, and gave java -Drepo.password=v and -Dq.token=w) (#164).
func TestMavenUnmaskedSecretsRCVariables(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	for _, tc := range []struct {
		name, version, rc string
		files             map[string]string
		from              string
		// doubt is set when jvmup reads a value that a line that may set
		// any variable may have changed: the warning names that line and
		// gives no advice to export a variable (#177).
		doubt bool
	}{
		{name: "command substitution", version: "4.0.0-rc-5", rc: "P=$(printf dummy-164)\nMAVEN_ARGS='-Drepo.password=$P'\n", from: "MAVEN_ARGS"},
		{name: "MAVEN_OPTS", version: "4.0.0-rc-4", rc: "P=$(printf dummy-164)\nMAVEN_OPTS='-Drepo.password=$P'\n", from: "MAVEN_OPTS"},
		{name: "in a condition", version: "4.0.0-rc-5", rc: "if true; then P=dummy-164; fi\nMAVEN_ARGS='-Drepo.password=$P'\n", from: "MAVEN_ARGS"},
		{name: "read", version: "4.0.0-rc-5", rc: "read -r P < ~/pw\nMAVEN_ARGS='-Drepo.password=$P'\n", files: map[string]string{"pw": "dummy-164\n"}, from: "MAVEN_ARGS"},
		{name: "export with backquotes", version: "4.0.0-rc-5", rc: "export P=`cat ~/pw`\nMAVEN_ARGS='-Drepo.password=$P'\n", files: map[string]string{"pw": "dummy-164\n"}, from: "MAVEN_ARGS"},
		{name: "a sourced file jvmup does not read", version: "4.0.0-rc-5", rc: "eval \"$(cat ~/.secrets)\"\nMAVEN_OPTS=\nMAVEN_DEBUG_OPTS=\nMAVEN_ARGS='-Drepo.password=$P'\n", files: map[string]string{".secrets": "P=dummy-164\n"}, from: "MAVEN_ARGS", doubt: true},
		{name: "a variable made from one", version: "4.0.0-rc-5", rc: "P=$(printf dummy-164)\nQ=\"x$P\"\nMAVEN_ARGS='-Drepo.password=$Q'\n", from: "MAVEN_ARGS"},
		{name: "double quotes", version: "4.0.0-rc-5", rc: "P=$(printf dummy-164)\nMAVEN_ARGS=\"-Drepo.password=$P\"\n", from: "MAVEN_ARGS"},
		{name: "double quotes in MAVEN_OPTS", version: "4.0.0-rc-4", rc: "P=$(printf dummy-164)\nMAVEN_OPTS=\"-Drepo.password=$P\"\n", from: "MAVEN_OPTS"},
		{name: "double quotes after a sourced file jvmup does not read", version: "4.0.0-rc-5", rc: "eval \"$(cat ~/.secrets)\"\nMAVEN_OPTS=\nMAVEN_DEBUG_OPTS=\nMAVEN_ARGS=\"-Drepo.password=$P\"\n", files: map[string]string{".secrets": "P=dummy-164\n"}, from: "MAVEN_ARGS", doubt: true},
		// jvmup reads a sourced file in place of the line (#177).
		{name: "a sourced file", version: "4.0.0-rc-5", rc: ". ~/.secrets\nMAVEN_ARGS='-Drepo.password=$P'\n", files: map[string]string{".secrets": "P=dummy-164\n"}},
		{name: "double quotes after a sourced file", version: "4.0.0-rc-5", rc: ". \"$HOME/.secrets\"\nMAVEN_ARGS=\"-Drepo.password=$P\"\n", files: map[string]string{".secrets": "P=dummy-164\n"}},
		{name: "a file sourced after a test", version: "4.0.0-rc-5", rc: "[ -f ~/.secrets ] && . ~/.secrets\n[ -r ~/.none ] && . ~/.none\nMAVEN_ARGS='-Drepo.password=$P'\n", files: map[string]string{".secrets": "P=dummy-164\n"}},
		{name: "read before a separator", version: "4.0.0-rc-5", rc: "read -r P< ~/pw; true\nMAVEN_ARGS='-Drepo.password=$P'\n", files: map[string]string{"pw": "dummy-164\n"}, from: "MAVEN_ARGS"},
		{name: "a sourced file, then set", version: "4.0.0-rc-5", rc: "eval \"$(cat ~/.secrets)\"\nP=dummy-164\nMAVEN_OPTS=-Xmx1g\nMAVEN_DEBUG_OPTS=\nMAVEN_ARGS='-Drepo.password=$P'\n"},
		{name: "set again", version: "4.0.0-rc-5", rc: "P=$(printf a)\nP=dummy-164\nMAVEN_ARGS='-Drepo.password=$P'\n"},
		{name: "Maven 3", version: "3.9.9", rc: "P=$(printf dummy-164)\nMAVEN_ARGS='-Drepo.password=$P'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, project := rcEvalEnv(t, tc.version, tc.rc, tc.files)
			got := env.unmaskedSecrets(project)
			if tc.from == "" {
				if len(got) != 0 {
					t.Errorf("%q", got)
				}
				return
			}
			want := "runs " + tc.from + " through eval, which gives -Drepo.password a value"
			if tc.doubt {
				want = "runs " + tc.from + " through eval, which gives -Drepo.password the value of a variable that ~/.mavenrc line 1 (eval) may set"
			}
			if len(got) != 1 || !strings.Contains(got[0], want) || strings.Contains(got[0], "dummy") || tc.doubt && strings.Contains(got[0], "export") {
				t.Errorf("%q", got)
			}
		})
	}
}

// Such a variable is not known for the settings path either: -s stays in
// MAVEN_ARGS as written, for the script's eval to read (#144). jvmup reads a
// sourced file; one a line it does not read may set (eval) is read as the
// lines jvmup reads leave it for jvmup's own reading, but -s stays in
// MAVEN_ARGS too, with a warning (#164, #177).
func TestEvalRCVariablesInSettingsPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	env, home, project := rcEvalEnv(t, "4.0.0-rc-5", "C=$(printf conf)\nMAVEN_ARGS='-s $C/ci.xml -B'\n", nil)
	if f := mavenSettingsFiles(true, project, home, env); len(f.args) != 0 || f.rest != "'-s' $C/ci.xml '-B'" {
		t.Errorf("args %q rest %s", f.args, f.rest)
	}
	for _, rc := range []string{". ~/.other\nC=conf\nMAVEN_ARGS='-s $C/ci.xml -B'\n", ". ~/.other\nD=conf\nC=$D\nMAVEN_ARGS='-s $C/ci.xml -B'\n",
		". ~/.other\nMAVEN_ARGS='-s $C/ci.xml -B'\n", "eval \"$(cat ~/.other)\"\nC=conf\nMAVEN_ARGS='-s $C/ci.xml -B'\n"} {
		env, home, project = rcEvalEnv(t, "4.0.0-rc-5", rc, map[string]string{".other": "X=1\nC=conf\n"})
		if f := mavenSettingsFiles(true, project, home, env); f.user != filepath.Join(project, "conf", "ci.xml") || len(f.args) != 2 || len(f.warnings) != 0 {
			t.Errorf("%s: user %q args %q warnings %q", rc, f.user, f.args, f.warnings)
		}
	}
	for _, rc := range []string{"eval \"$(cat ~/.other)\"\nMAVEN_ARGS='-s $C/ci.xml -B'\n", "eval \"$(cat ~/.other)\"\nD=$C\nMAVEN_ARGS='-s $D/ci.xml -B'\n"} {
		env, home, project = rcEvalEnv(t, "4.0.0-rc-5", rc, map[string]string{".other": "C=conf\n"})
		t.Setenv("C", "conf")
		f := mavenSettingsFiles(true, project, home, env)
		if f.user != filepath.Join(project, "conf", "ci.xml") || len(f.args) != 0 || !strings.HasPrefix(f.rest, "'-s' ") || len(f.warnings) != 1 || !strings.Contains(f.warnings[0], "~/.mavenrc line 1 (eval) may set") {
			t.Errorf("%s: user %q args %q rest %s warnings %q", rc, f.user, f.args, f.rest, f.warnings)
		}
	}
	// A variable made from one a sourced file jvmup does not read may set
	// is still read, but the value of a -D option made from it is not known.
	env, _, project = rcEvalEnv(t, "4.0.0-rc-5", "eval \"$(cat ~/.other)\"\nMAVEN_OPTS=\nMAVEN_DEBUG_OPTS=\nC=$P\nMAVEN_ARGS='-Drepo.password=$C'\n", map[string]string{".other": "P=dummy-164\n"})
	if got := env.unmaskedSecrets(project); len(got) != 1 {
		t.Errorf("%q", got)
	}
}

// The script cuts each line of .mvn/jvm.config at its first # and its eval
// reads the rest as shell words (rc-5 under macOS's sh and dash gave java
// -Drepo.password=ab&cdef164 for -Drepo.password=ab\&cdef164, -Dk.secret=abcdef
// for -Dk.secret=abcdef#ghi164, nothing for # -Dold.password=$(printf c), and
// a value of plain characters as written): jvmup masks the values the eval
// gives (#164, #177). Of a file it does not follow (an escape echo reads,
// \t), it masks what is left of a plain value, and warns for any other.
func TestJVMConfigUnderEval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mvn.cmd does not eval")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	config := "-Drepo.password=ab\\&cdef164\n-Dk.secret=abcdef#ghi164\n# -Dold.password=$(printf commented)\r\n-Dplain.token=Plain-1.2_x:y/z@w%v+u=t^s\n"
	env, home, project := rcEvalEnv(t, "4.0.0-rc-5", "", nil)
	writeFiles(t, project, map[string]string{".mvn/jvm.config": config})
	if got := env.unmaskedSecrets(project); got != nil {
		t.Errorf("%q", got)
	}
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "4.0.0-rc-5"})
	if got := redact.Text("x ab&cdef164 abcdef Plain-1.2_x:y/z@w%v+u=t^s y"); got != "x *** *** *** y" {
		t.Errorf("%q", got)
	}
	redact.ForgetSecrets()
	writeFiles(t, project, map[string]string{".mvn/jvm.config": strings.Replace(config, "\\&", "\\t", 1)})
	got := env.unmaskedSecrets(project)
	if len(got) != 1 || !strings.Contains(got[0], "-Drepo.password a value jvmup does not read there") {
		t.Errorf("%q", got)
	}
	RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "4.0.0-rc-5"})
	if got := redact.Text("x abcdef Plain-1.2_x:y/z@w%v+u=t^s y"); got != "x *** *** y" {
		t.Errorf("%q", got)
	}
}

// Maven 4's scripts put .mvn/jvm.config after MAVEN_OPTS on java's command
// line, so the file wins; Maven 3's, and a JAR-based wrapper, the other way
// round (the scripts of 3.10.3 and of 4.0.0-alpha-13 to rc-7) (#164).
func TestMavenJVMOptionsOrder(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Dhttps.proxyHost=config.example.com\n"})
	vars := map[string]string{"MAVEN_OPTS": "-Dhttps.proxyHost=opts.example.com"}
	wrapper := evalEnv("4.0.0-rc-7", vars)
	wrapper.config = true
	for _, tc := range []struct {
		env  mavenEnv
		want string
	}{
		{evalEnv("3.9.9", vars), "opts.example.com"},
		{evalEnv("", vars), "opts.example.com"},
		{evalEnv("4.0.0-rc-5", vars), "config.example.com"},
		{evalEnv("4.0.0-rc-7", vars), "config.example.com"},
		{wrapper, "opts.example.com"},
	} {
		if got := mavenJVMProperties(dir, tc.env)["https.proxyHost"]; got.value != tc.want {
			t.Errorf("%s (wrapper %v): %q", tc.env.version, tc.env.config, got.value)
		}
		if got := readMavenInvocation(dir, tc.env).JVMProperties["https.proxyHost"]; got != tc.want {
			t.Errorf("%s (wrapper %v): invocation %q", tc.env.version, tc.env.config, got)
		}
	}
}

func TestShellMaybeSet(t *testing.T) {
	for line, want := range map[string]string{
		"read P; echo":                  "P",
		"while read -r P Q; do :; done": "P Q",
		"read -r P<file":                "P",
		"export A=1 B":                  "A B",
		"x=$(cmd) && ${Y:=z}":           "x Y",
		"for i in a b; do :; done":      "i",
	} {
		if got := strings.Join(shellMaybeSet(line), " "); got != want {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}
