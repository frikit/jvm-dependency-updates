package metadata

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The text each script of rc-4 to rc-7 gives its eval from .mvn/jvm.config,
// as the eval then reads it: the arguments java got from the scripts under
// macOS's sh and dash, with a java that printed them (#177).
func TestEvalJVMConfig(t *testing.T) {
	const home = "/home/u"
	for _, tc := range []struct {
		name, config string
		// want are the arguments of rc-4, rc-5 and rc-6/rc-7; nil when
		// jvmup does not follow the file.
		rc4, rc5, rc67 []string
	}{
		{name: "variables and quotes", config: "-Da=$HOME\n\"-Db=x y\"\n-Dc='p q'\n",
			rc4: []string{"-Da=/home/u", "-Db=x y", "-Dc=p q"}, rc5: []string{"-Da=/home/u", "-Db=x y", "-Dc=p q"}, rc67: []string{"-Da=/home/u", "-Db=x y", "-Dc=p q"}},
		// echo reads \b, \t and the like, not \q or \$, which reach the eval.
		{name: "a backslash echo reads", config: "'-Dj=x\\bq'\n"},
		{name: "other backslashes", config: "'-Dw=a\\qb' -Dv=\\q '-Dy=a\\$b'\n",
			rc4: []string{"-Dw=aqb", "-Dv=q", "-Dy=a$b"}, rc5: []string{"-Dw=a\\qb", "-Dv=q", "-Dy=a\\$b"}, rc67: []string{"-Dw=a\\qb", "-Dv=\\q", "-Dy=a$b"}},
		{name: "white space", config: "  -Df=lead  -Dff=2  \n",
			rc4: []string{"-Df=lead", "-Dff=2"}, rc5: []string{"-Df=lead", "-Dff=2"}, rc67: []string{"-Df=lead", "-Dff=2"}},
		{name: "assignments", config: "-Dg=${U:=gg} -Dh=$U\n-Di=$U\n",
			rc4: []string{"-Dg=gg", "-Dh=gg", "-Di=gg"}, rc5: []string{"-Dg=gg", "-Dh=gg", "-Di=gg"}, rc67: []string{"-Dg=gg", "-Dh=gg", "-Di=gg"}},
		{name: "a variable in single quotes", config: "-Dk='a $HOME'\n",
			rc4: []string{"-Dk=a /home/u"}, rc5: []string{"-Dk=a $HOME"}, rc67: []string{"-Dk=a /home/u"}},
		{name: "already in double quotes", config: "'\"-Dl=a b\"'\n",
			rc4: []string{"-Dl=a b"}, rc5: []string{`"-Dl=a b"`}, rc67: []string{"-Dl=a", "b"}},
		{name: "comments", config: "-Dm=a#b\n# only\n-Dn=1 # tail\n",
			rc4: []string{"-Dm=a", "-Dn=1"}, rc5: []string{"-Dm=a", "-Dn=1"}, rc67: []string{"-Dm=a", "-Dn=1"}},
		{name: "a tab in quotes", config: "\"-Do=a\tb\"\n",
			rc4: []string{"-Do=a", "b"}, rc5: []string{"-Do=a\tb"}, rc67: []string{"-Do=a\tb"}},
		{name: "CR and CRLF", config: "-Dt=1\r\n-Du=2\r-Dv=3",
			rc4: []string{"-Dt=1", "-Du=2", "-Dv=3"}, rc5: []string{"-Dt=1", "-Du=2", "-Dv=3"}, rc67: []string{"-Dt=1", "-Du=2", "-Dv=3"}},
		{name: "an echo option", config: "-n\n-Dw=1\n", rc67: []string{"-n", "-Dw=1"}},
		{name: "empty quotes", config: "\"\"\n-Dw=2\n", rc4: []string{"-Dw=2"}, rc5: []string{"", "-Dw=2"}, rc67: []string{"-Dw=2"}},
		{name: "tilde", config: "-Dw=~/x ~/y\n",
			rc4: []string{"-Dw=~/x", "/home/u/y"}, rc5: []string{"-Dw=~/x", "/home/u/y"}, rc67: []string{"-Dw=~/x", "~/y"}},
		// rc-4's xargs stops at it (java got -Dx=1), rc-5's eval fails on it
		// (jvmup keeps the word as written), rc-7's parser drops it.
		{name: "an unterminated quote", config: "-Dx=1 'a\n", rc5: []string{"-Dx=1", "'a "}, rc67: []string{"-Dx=1", "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mvn/jvm.config": tc.config})
			for version, want := range map[string][]string{"4.0.0-rc-4": tc.rc4, "4.0.0-rc-5": tc.rc5, "4.0.0-rc-6": tc.rc67, "4.0.0-rc-7": tc.rc67} {
				m := evalEnv(version, map[string]string{"HOME": home}).evalScript("", dir)
				var got []string
				for _, a := range m.config.args {
					got = append(got, a.value)
				}
				if m.configUnread != (want == nil) || want != nil && !slices.Equal(got, want) {
					t.Errorf("%s: %q (unread %v), want %q", version, got, m.configUnread, want)
				}
			}
		})
	}
	// MAVEN_PROJECTBASEDIR: sed (rc-4, rc-5) and the parser replace it, in
	// single quotes too. A Windows folder has backslashes, which echo reads.
	if runtime.GOOS == "windows" {
		return
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Di=${MAVEN_PROJECTBASEDIR}/x -Dj=$MAVEN_PROJECTBASEDIR '-Dk=$MAVEN_PROJECTBASEDIR'\n"})
	for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5", "4.0.0-rc-7"} {
		m := evalEnv(version, nil).evalScript("", dir)
		var got []string
		for _, a := range m.config.args {
			got = append(got, a.value)
		}
		if want := []string{"-Di=" + dir + "/x", "-Dj=" + dir, "-Dk=" + dir}; !slices.Equal(got, want) {
			t.Errorf("%s: %q", version, got)
		}
	}
}

// The script stops on a ${...} in .mvn/jvm.config, which no quoting jvmup
// can suggest for every script avoids: rc-4's xargs takes single quotes and
// backslashes off (the scripts gave "bad substitution" for -Dx=${a.b},
// -Dx='${a.b}' (rc-4, rc-7) and -Dx=\${a.b} (rc-4), and -Dx=${a.b} for
// -Dx='${a.b}' (rc-5), -Dx=\${a.b} (rc-5, rc-7) and -Dx="'${a.b}'" (rc-4)).
// Maven never starts: no secret warning (#177).
func TestEvalJVMConfigStop(t *testing.T) {
	for version, advice := range map[string]string{"4.0.0-rc-4": `write it as "'${...}'"`, "4.0.0-rc-5": `put it in single quotes`, "4.0.0-rc-7": `write it as \${...}`} {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Drepo.password=$(printf dummy-177) -Dx=${a.b}\n"})
		env := evalEnv(version, nil)
		f := mavenSettingsFiles(true, dir, t.TempDir(), env)
		if len(f.warnings) != 1 || !strings.Contains(f.warnings[0], `"bad substitution" for ${a.b} in .mvn/jvm.config`) || !strings.Contains(f.warnings[0], advice) {
			t.Errorf("%s: %q", version, f.warnings)
		}
		if got := env.unmaskedSecrets(dir); got != nil {
			t.Errorf("%s: %q", version, got)
		}
	}
}

// The scripts of rc-6 and rc-7 put MAVEN_OPTS, .mvn/jvm.config and
// MAVEN_DEBUG_OPTS through their eval too, not MAVEN_ARGS (the scripts gave
// -Dx.password=v for MAVEN_OPTS='-Dx.password=$(printf v)' and
// MAVEN_DEBUG_OPTS alike, and -Da=$(printf z) as written for MAVEN_ARGS)
// (#177).
func TestEvalRC7(t *testing.T) {
	dir := t.TempDir()
	for _, version := range []string{"4.0.0-rc-6", "4.0.0-rc-7"} {
		env := evalEnv(version, map[string]string{"MAVEN_OPTS": "-Dx.password=$(printf dummy-177) \"-Dy=a b\"", "MAVEN_DEBUG_OPTS": "-Dhttps.proxyHost=$PROXY", "PROXY": "proxy.example.com",
			"MAVEN_ARGS": "-Da.password=$(printf dummy-177) -s $C/s.xml"})
		got := env.unmaskedSecrets(dir)
		if len(got) != 1 || !strings.Contains(got[0], "Maven "+version+" runs MAVEN_OPTS through eval, which gives -Dx.password a value") {
			t.Errorf("%s: %q", version, got)
		}
		if p := mavenJVMProperties(dir, env); p["y"].value != "a b" || p["https.proxyHost"].value != "proxy.example.com" || p["https.proxyHost"].source != "MAVEN_DEBUG_OPTS" {
			t.Errorf("%s: %v", version, p)
		}
		if f := mavenSettingsFiles(true, dir, t.TempDir(), env); f.user != filepath.Join(dir, "$C", "s.xml") || len(f.warnings) != 0 {
			t.Errorf("%s: user %q warnings %q", version, f.user, f.warnings)
		}
	}
	// rc-3 does not eval.
	if got := evalEnv("4.0.0-rc-3", map[string]string{"MAVEN_OPTS": "-Dx.password=$(printf dummy-177)"}).unmaskedSecrets(dir); got != nil {
		t.Errorf("rc-3: %q", got)
	}
}

// Every launcher puts MAVEN_DEBUG_OPTS on java's command line after
// MAVEN_OPTS and .mvn/jvm.config: its -D options are JVM properties, for
// proxies and settings.security too (the scripts of Maven 3.8.8, 3.9.9,
// 3.10.3, 4.0.0-alpha-13 and rc-3 to rc-7, and maven-wrapper 3.3.2's mvnw)
// (#177). Under the eval of rc-4 to rc-7 the lines of .mvn/jvm.config are
// cut at # for them too.
func TestMavenDebugOptsProperties(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Dhttps.proxyHost=config.example.com#x\n-Dhttp.proxyHost=config.example.com\n"})
	vars := map[string]string{"MAVEN_OPTS": "-Dhttp.proxyHost=opts.example.com", "MAVEN_DEBUG_OPTS": "-Dhttp.proxyHost=debug.example.com -Dsettings.security=/s/sec.xml"}
	wrapper := evalEnv("3.9.9", vars)
	wrapper.config = true
	for _, env := range []mavenEnv{evalEnv("3.8.8", vars), evalEnv("3.9.9", vars), evalEnv("", vars), evalEnv("4.0.0-rc-3", vars), evalEnv("4.0.0-rc-5", vars), evalEnv("4.0.0-rc-7", vars), wrapper} {
		p := mavenJVMProperties(dir, env)
		if p["http.proxyHost"].value != "debug.example.com" || p["http.proxyHost"].source != "MAVEN_DEBUG_OPTS" {
			t.Errorf("%s (wrapper %v): %v", env.version, env.config, p["http.proxyHost"])
		}
		if got := mavenSecurityFile(true, dir, t.TempDir(), env); got != "/s/sec.xml" && runtime.GOOS != "windows" {
			t.Errorf("%s (wrapper %v): settings.security %q", env.version, env.config, got)
		}
		// The static fallback's too.
		if inv := readMavenInvocation(dir, env); inv.JVMProperties["http.proxyHost"] != "debug.example.com" {
			t.Errorf("%s (wrapper %v): invocation %q", env.version, env.config, inv.JVMProperties)
		}
		cut := evalsJVMOptions(env.version)
		if got := p["https.proxyHost"].value; (got == "config.example.com") != cut {
			t.Errorf("%s (wrapper %v): https.proxyHost %q", env.version, env.config, got)
		}
	}
}

// A word jvmup keeps as written that may expand to arguments of their own,
// one of them a password-like -D option, gets a warning: an unquoted
// command substitution, which the shell splits, "$@", or a quoted one with
// nothing before it (the scripts of rc-4 and rc-5 gave
// -Dname=x -Drepo.password=v for -Dname=$(printf 'x -Drepo.password=v')
// and -Drepo.password=v for "$(cat args)") (#177).
func TestMavenUnmaskedSecretsExpandedWords(t *testing.T) {
	for _, tc := range []struct {
		args string
		warn bool
	}{
		{`$(cat args)`, true},
		{`"$(cat args)"`, true},
		{`"$@"`, true},
		{`-Dname=$(printf 'x -Drepo.password=v')`, true},
		{"`cat args`", true},
		{`-$(printf D)repo.password=v`, true},
		{`"-Dname=$(printf x)"`, false},
		{`"-s$(printf x)"`, false},
		{`-Dname=x -B`, false},
	} {
		for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
			got := evalEnv(version, map[string]string{"MAVEN_ARGS": tc.args}).unmaskedSecrets(t.TempDir())
			if warned := len(got) == 1 && strings.Contains(got[0], "runs MAVEN_ARGS through eval, which expands a word there"); warned != tc.warn || !tc.warn && len(got) != 0 {
				t.Errorf("%s %s: %q", version, tc.args, got)
			}
		}
	}
	// So do MAVEN_OPTS, also under rc-7, and .mvn/jvm.config.
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "$(cat jvm-args)\n"})
	got := evalEnv("4.0.0-rc-7", map[string]string{"MAVEN_OPTS": "$(cat opts)"}).unmaskedSecrets(dir)
	if len(got) != 2 || !strings.Contains(got[0], "runs MAVEN_OPTS through eval, which expands") || !strings.Contains(got[1], "runs .mvn/jvm.config through eval, which expands") {
		t.Errorf("%q", got)
	}
}

// A file sourced by . that is not a regular one, such as a named pipe, is
// not read, which would not end: it counts as a line jvmup does not read
// (#177).
func TestMavenrcSourcedPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	_, home, project := rcEvalEnv(t, "3.9.9", ". ~/.pipe\nMAVEN_ARGS=-B\n", nil)
	if err := exec.Command("mkfifo", filepath.Join(home, ".pipe")).Run(); err != nil {
		t.Skip(err)
	}
	env := defaultMavenEnv.forBuild(project, MavenLauncher{})
	env.version = "3.9.9"
	if got := env.unmaskedSecrets(project); len(got) != 1 || !strings.Contains(got[0], "line 1 may set MAVEN_OPTS or MAVEN_DEBUG_OPTS in a way jvmup does not read (.)") {
		t.Errorf("%q", got)
	}
}

// A script that stops before Maven starts prints no secret: no warning
// then. A ${NAME:?} on a variable a line jvmup does not read may set may
// not stop it (#177).
func TestMavenUnmaskedSecretsStop(t *testing.T) {
	vars := map[string]string{"MAVEN_ARGS": "-Drepo.password=$(printf dummy-177) ${a.b}"}
	for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
		if got := evalEnv(version, vars).unmaskedSecrets(t.TempDir()); got != nil {
			t.Errorf("%s: %q", version, got)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	env, _, project := rcEvalEnv(t, "4.0.0-rc-5", "eval \"$(cat ~/.other)\"\nMAVEN_OPTS=\nMAVEN_DEBUG_OPTS=\nMAVEN_ARGS='-Drepo.password=$(printf dummy-177) ${N:?}'\n", map[string]string{".other": "N=1\n"})
	if got := env.unmaskedSecrets(project); len(got) == 0 || !strings.Contains(got[0], "gives -Drepo.password a value") {
		t.Errorf("%q", got)
	}
}

// A line of the rc files that jvmup does not read, which sets MAVEN_OPTS,
// MAVEN_ARGS or MAVEN_DEBUG_OPTS with what jvmup does not know, gets a
// warning for every Maven: the scripts of Maven 3.8.8, 3.10.3 and
// 4.0.0-rc-7 sourced ~/.mavenrc with MAVEN_OPTS="-Dx.password=$(printf v)"
// and gave java -Dx.password=v. jvmup reads a sourced file (a value from
// one gave -Dd.token in MAVEN_DEBUG_OPTS), and masks a plain value of a
// line it does not read (#177).
func TestMavenUnmaskedSecretsRCLines(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	for _, tc := range []struct {
		name, rc string
		files    map[string]string
		// want is the start of the one warning, "" for none; eval that of
		// rc-7, whose eval reads MAVEN_OPTS and MAVEN_DEBUG_OPTS, when it
		// differs.
		want, eval string
	}{
		{name: "command substitution", rc: "MAVEN_OPTS=\"-Dx.password=$(printf dummy-177)\"\n", want: "~/.mavenrc line 1 may set MAVEN_OPTS in a way jvmup does not read (a command substitution)"},
		{name: "MAVEN_ARGS from a command", rc: "MAVEN_ARGS=$(cat ~/args)\n", want: "~/.mavenrc line 1 may set MAVEN_ARGS in a way jvmup does not read (a command substitution)"},
		{name: "read", rc: "read -r MAVEN_DEBUG_OPTS < ~/opts\n", want: "~/.mavenrc line 1 may set MAVEN_DEBUG_OPTS in a way jvmup does not read (read)"},
		// The variables jvmup reads are expanded there, the value masked.
		{name: "in a condition", rc: "PW=readable-177\nif true; then MAVEN_OPTS=\"-Drepo.password=$PW\"; fi\n"},
		// The forms of MAVEN_ARGS, and a variable that holds the option.
		{name: "--define in a condition", rc: "if true; then MAVEN_ARGS=\"--define repo.password=def-177 -D a.password=sp-177 --define=k.token=eq-177\"; fi\n"},
		{name: "an option in a variable", rc: "CRED=-Drepo.password=cred-177\nif true; then MAVEN_OPTS=\"$MAVEN_OPTS $CRED\"; fi\n"},
		{name: "an option in a variable jvmup does not know", rc: "if true; then CRED=-Drepo.password=$(cat ~/pw); fi\nif true; then MAVEN_OPTS=\"$CRED\"; fi\n",
			want: "~/.mavenrc line 2 may set MAVEN_OPTS in a way jvmup does not read (a line jvmup does not read)"},
		// The whole word: the script of Maven 3 splits it at white space
		// only; rc-7's eval would read the ; again.
		{name: "a value with ;", rc: "if true; then MAVEN_OPTS=\"-Drepo.password=a;semi-177\"; fi\n",
			eval: "~/.mavenrc line 1 may set MAVEN_OPTS in a way jvmup does not read (a line jvmup does not read)"},
		{name: "from a variable jvmup does not know", rc: "P=$(cat ~/pw)\nMAVEN_OPTS=\"-Drepo.password=$P\"\n", want: "~/.mavenrc line 2 may set MAVEN_OPTS in a way jvmup does not read (from a variable jvmup does not know)",
			eval: "the mvn script of Maven 4.0.0-rc-7 runs MAVEN_OPTS through eval, which gives -Drepo.password a value jvmup cannot evaluate"},
		{name: "a sourced file jvmup does not read", rc: "eval \"$(cat ~/x)\"\nMAVEN_ARGS=-B\n", want: "~/.mavenrc line 1 may set MAVEN_OPTS or MAVEN_DEBUG_OPTS in a way jvmup does not read (eval)"},
		{name: "a plain value in a condition", rc: "if true; then MAVEN_OPTS=\"-Drepo.password=plain-177 -Xmx1g\"; fi\n"},
		{name: "set again", rc: "MAVEN_OPTS=$(cat ~/opts)\nMAVEN_OPTS=-Xmx1g\n"},
		// Text for Maven 3; rc-7's eval expands it, unquoted.
		{name: "single quotes", rc: "P=$(cat ~/pw)\nMAVEN_OPTS='-Dx=$P'\n", eval: "the mvn script of Maven 4.0.0-rc-7 runs MAVEN_OPTS through eval, which expands a word there"},
		{name: "a sourced file", rc: ". ~/.secrets\nMAVEN_DEBUG_OPTS=\"-Dd.token=$DT\"\n", files: map[string]string{".secrets": "DT=sourced-177\n"}},
		// A return there ends only that file (the scripts of 3.10.3, rc-4
		// and rc-5 gave -Dr=1 and the parent's later values).
		{name: "a return in a sourced file", rc: ". ~/.ret\nif true; then MAVEN_OPTS=\"-Drepo.password=after-177\"; fi\n", files: map[string]string{".ret": "R=1\nreturn\nR=2\n"}},
		// dash has no source: it says "source: not found" and goes on.
		{name: "source", rc: "source ~/.secrets\nMAVEN_ARGS=-B\n", files: map[string]string{".secrets": "DT=1\n"},
			want: "~/.mavenrc line 1 may set MAVEN_OPTS or MAVEN_DEBUG_OPTS in a way jvmup does not read (source)"},
		{name: "a quoted plain value in a condition", rc: "if true; then MAVEN_OPTS=\"-Drepo.password=adjacent-177\"; MAVEN_DEBUG_OPTS='-Dd.token=single-177'; fi\n"},
		{name: "a value with a space in a condition", rc: "if true; then MAVEN_OPTS='-Drepo.password=\"a b\"'; fi\n",
			eval: "~/.mavenrc line 1 may set MAVEN_OPTS in a way jvmup does not read (a line jvmup does not read)"},
		{name: "a missing file after a test", rc: "[ -f ~/.none ] && . ~/.none\nMAVEN_OPTS=-Xmx1g\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, version := range []string{"3.8.8", "3.9.9", "4.0.0-rc-7"} {
				env, home, project := rcEvalEnv(t, version, tc.rc, tc.files)
				got := env.unmaskedSecrets(project)
				want := tc.want
				if tc.eval != "" && evalsJVMOptions(version) {
					want = tc.eval
				}
				if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], want)) || slices.ContainsFunc(got, func(w string) bool { return strings.Contains(w, "177") }) {
					t.Errorf("%s: %q, want %s", version, got, want)
				}
				RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: version})
			}
		})
	}
	if got := redact.Text("x plain-177 sourced-177 after-177 adjacent-177 single-177 readable-177 def-177 sp-177 eq-177 cred-177 a;semi-177 y"); got != "x *** *** *** *** *** *** *** *** *** *** *** y" {
		t.Errorf("%q", got)
	}
}

// After a line of the rc files that may set any variable (eval, a sourced
// file jvmup does not read), a settings path in MAVEN_ARGS that they set,
// even as text they expand themselves, is jvmup's guess: the scripts of
// Maven 3.10.3 and 4.0.0-rc-7 sourced ~/.mavenrc with C=/plain, eval
// "$(cat f)" setting C=/other and MAVEN_ARGS="-s $C/s.xml" and gave -s
// /other/s.xml (rc-4 and rc-5 too with MAVEN_ARGS='-s $C/s.xml'), 3.8.8
// no -s. Maven 3.9 and later read MAVEN_ARGS as the shell leaves it,
// so jvmup leaves the path there and warns; Maven before 3.9 takes jvmup's
// -s (#177).
func TestMavenSettingsPathAfterUnreadLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	const rc = "C=/plain\neval \"$(cat ~/.o)\"\nMAVEN_ARGS=\"-s $C/s.xml -B\"\n"
	for version, keep := range map[string]bool{"3.8.8": false, "3.9.9": true, "3.10.3": true, "": true, "4.0.0-rc-5": true, "4.0.0-rc-7": true} {
		env, home, project := rcEvalEnv(t, version, rc, map[string]string{".o": "C=/other\n"})
		f := mavenSettingsFiles(true, project, home, env)
		warned := len(f.warnings) == 1 && strings.HasPrefix(f.warnings[0], "MAVEN_ARGS holds a settings path, and ~/.mavenrc line 2 (eval) may set it")
		if f.user != "/plain/s.xml" || warned != keep || (len(f.args) == 0) != keep || keep && !strings.Contains(f.rest, "/plain/s.xml") {
			t.Errorf("%s: user %q args %q rest %q warnings %q", version, f.user, f.args, f.rest, f.warnings)
		}
	}
	// A line jvmup reads after it sets MAVEN_ARGS from what it knows.
	env, home, project := rcEvalEnv(t, "3.10.3", "eval \"$(cat ~/.o)\"\nMAVEN_ARGS=\"-s /plain/s.xml\"\n", map[string]string{".o": "C=/other\n"})
	if f := mavenSettingsFiles(true, project, home, env); len(f.warnings) != 0 || len(f.args) == 0 {
		t.Errorf("certain: args %q warnings %q", f.args, f.warnings)
	}
	// A JAR-based wrapper passes MAVEN_CONFIG on itself: a warning only.
	env, home, project = rcEvalEnv(t, "3.9.9", "C=/plain\neval \"$(cat ~/.o)\"\nMAVEN_CONFIG=\"-s $C/s.xml\"\n", map[string]string{".o": "C=/other\n"})
	mvnw := filepath.Join(project, "mvnw")
	writeFiles(t, project, map[string]string{"mvnw": "exec java " + wrapperMainClass + "\n"})
	env.config = true
	wrc := readMavenrcOf(os.LookupEnv, "linux", mvnw)
	env.rc = &wrc
	env.getenv = func(k string) string {
		if v, ok := wrc.vars[k]; ok {
			return v
		}
		return os.Getenv(k)
	}
	if f := mavenSettingsFiles(true, project, home, env); len(f.warnings) != 1 || !strings.HasPrefix(f.warnings[0], "MAVEN_CONFIG holds a settings path") || f.user != "/plain/s.xml" {
		t.Errorf("wrapper: user %q warnings %q", f.user, f.warnings)
	}
}

// Single quotes inside double quotes are text: the shell expands $P in
// MAVEN_OPTS="-Drepo.password='$P'", also in "it's $P" (#177).
func TestMavenUnmaskedSecretsQuoteInDoubleQuotes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	for _, version := range []string{"3.9.9", "4.0.0-rc-5", "4.0.0-rc-7"} {
		env, _, project := rcEvalEnv(t, version, "P=$(cat ~/pw)\nMAVEN_OPTS=\"-Drepo.password='$P'\"\n", nil)
		if got := env.unmaskedSecrets(project); len(got) != 1 || !strings.Contains(got[0], "MAVEN_OPTS") || !strings.Contains(got[0], "a way jvmup does not read") && !strings.Contains(got[0], "-Drepo.password a value jvmup cannot evaluate") {
			t.Errorf("%s: %q", version, got)
		}
		// After a line that may set any variable.
		env, _, project = rcEvalEnv(t, version, "eval \"$(cat ~/x)\"\nMAVEN_OPTS=\"-Drepo.password='$P'\"\n", nil)
		got := env.unmaskedSecrets(project)
		if !slices.ContainsFunc(got, func(w string) bool {
			return strings.Contains(w, "may set MAVEN_OPTS") || strings.Contains(w, "gives -Drepo.password the value of a variable that ~/.mavenrc line 1 (eval) may set")
		}) {
			t.Errorf("%s after eval: %q", version, got)
		}
	}
	// A lone ' in double quotes.
	env, _, project := rcEvalEnv(t, "3.9.9", "P=$(cat ~/pw)\nMAVEN_OPTS=\"-Ddesc=it's -Drepo.password=$P\"\n", nil)
	if got := env.unmaskedSecrets(project); len(got) != 1 || !strings.Contains(got[0], "line 2 may set MAVEN_OPTS") {
		t.Errorf("%q", got)
	}
	for line, want := range map[string][]string{
		`"-Dp='$P'"`:    {"P"},
		`"it's $P"`:     {"P"},
		`'$A' "$B" \$C`: {"B"},
		`"\$A $B"`:      {"B"},
		`$'x $A' $B`:    {"B"},
		`'open $A`:      {"A"},
	} {
		if got := shellExpandedNames(line); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", line, got, want)
		}
	}
}

// A script that stops on a word a line of the rc files that jvmup does not
// read may replace may not stop: the warnings stay, and the stop is one
// that may happen (#177).
func TestMavenUnmaskedSecretsUncertainStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	args := "MAVEN_ARGS='-Drepo.password=$(printf v)'\n"
	for name, tc := range map[string]struct {
		rc, opts string
		warnings int
	}{
		"an if block":           {rc: "MAVEN_OPTS='-Dx=${a.b}'\nif [ -n \"$CI\" ]; then MAVEN_OPTS=-Xmx1g; fi\n" + args, warnings: 1},
		"a password in the if":  {rc: "MAVEN_OPTS='-Dx=${a.b}'\nif [ -n \"$CI\" ]; then MAVEN_OPTS=\"-Drepo.password=$(cat ~/pw)\"; fi\n" + args, warnings: 2},
		"the environment, eval": {rc: "eval \"$(cat ~/x)\"\n" + args, opts: "-Dx=${a.b}", warnings: 2},
	} {
		env, home, project := rcEvalEnv(t, "4.0.0-rc-5", tc.rc, nil)
		t.Setenv("MAVEN_OPTS", tc.opts)
		env = defaultMavenEnv.forBuild(project, MavenLauncher{})
		env.version = "4.0.0-rc-5"
		got := env.unmaskedSecrets(project)
		if len(got) != tc.warnings || !slices.ContainsFunc(got, func(w string) bool {
			return strings.Contains(w, "MAVEN_ARGS through eval, which gives -Drepo.password")
		}) {
			t.Errorf("%s: %q", name, got)
		}
		f := mavenSettingsFiles(true, project, home, env)
		if !slices.ContainsFunc(f.warnings, func(w string) bool { return strings.Contains(w, "may stop before Maven starts") }) || slices.ContainsFunc(f.warnings, func(w string) bool { return strings.Contains(w, " stops before Maven starts") }) {
			t.Errorf("%s: %q", name, f.warnings)
		}
	}
}

// The rc line's own warning is left out only when the eval's warnings name
// each password-like option it names: one for another option does not
// hide it (#177).
func TestMavenUnmaskedSecretsRCLineOtherOption(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	_, _, project := rcEvalEnv(t, "4.0.0-rc-7", "MAVEN_OPTS=\"$MAVEN_OPTS -Dnew.token=$(cat ~/t)\"\n", nil)
	t.Setenv("MAVEN_OPTS", "-Dold.password=$(printf x)")
	env := defaultMavenEnv.forBuild(project, MavenLauncher{})
	env.version = "4.0.0-rc-7"
	got := env.unmaskedSecrets(project)
	if len(got) != 2 || !strings.Contains(got[0], "-Dold.password") || !strings.HasPrefix(got[1], "~/.mavenrc line 1 may set MAVEN_OPTS") {
		t.Errorf("%q", got)
	}
}

// [ -r FILE ] on a pipe is true, and the shell then reads it: jvmup neither
// opens nor reads it, and does not wait (#177).
func TestMavenrcReadableTestOnPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	_, home, project := rcEvalEnv(t, "3.9.9", "[ -r ~/.pipe ] && . ~/.pipe\nMAVEN_ARGS=-B\n", nil)
	if err := exec.Command("mkfifo", filepath.Join(home, ".pipe")).Run(); err != nil {
		t.Skip(err)
	}
	done := make(chan []string, 1)
	go func() {
		env := defaultMavenEnv.forBuild(project, MavenLauncher{})
		env.version = "3.9.9"
		done <- env.unmaskedSecrets(project)
	}()
	select {
	case got := <-done:
		if len(got) != 1 || !strings.Contains(got[0], "line 1 may set MAVEN_OPTS or MAVEN_DEBUG_OPTS in a way jvmup does not read") {
			t.Errorf("%q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("jvmup waits on the pipe")
	}
}

// A sourced file's name is given without its quotes (#177).
func TestMavenrcSourcedNameWithoutQuotes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	env, _, project := rcEvalEnv(t, "3.9.9", ". \"$HOME/.s\"\n", map[string]string{".s": "MAVEN_OPTS=\"-Dx.password=$(cat ~/pw)\"\n"})
	if got := env.unmaskedSecrets(project); len(got) != 1 || !strings.HasPrefix(got[0], "$HOME/.s line 1 may set MAVEN_OPTS") {
		t.Errorf("%q", got)
	}
}
