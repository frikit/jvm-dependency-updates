package metadata

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The expected arguments are those the scripts of Maven 4.0.0-rc-4 and
// rc-5 gave a java that printed its arguments, under macOS's sh and under
// dash, with X=val, E set empty, U not set and HOME=/h (#144).
func TestEvalArgsOperators(t *testing.T) {
	vars := func(name string) (string, bool, bool) {
		v, ok := map[string]string{"X": "val", "E": "", "HOME": "/h"}[name]
		return v, ok, true
	}
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{`-Dnote="${X:-a -s fake.xml}" -s real.xml`, []string{"-Dnote=val", "-s", "real.xml"}},
		{`-Dn="${U:-a -s fake.xml}" -s real.xml`, []string{"-Dn=a -s fake.xml", "-s", "real.xml"}},
		{`${U:-a -s f.xml} ${E:-e} ${E-e} ${U-u} ${X:+p q} ${U:+no} ${X#v} ${X%l} ${#X} ${U:=as} $U ${E:=z} $E ${E=y}`,
			[]string{"a", "-s", "f.xml", "e", "u", "p", "q", "al", "va", "3", "as", "as", "z", "z", "z"}},
		{`${X##*a} ${X%%a*} "${X#"v"}" ${U:-"$X"x} ${U:-~} ${V:-${X}y} "${U:-a b}" ${X+"a b"}`,
			[]string{"l", "v", "al", "valx", "/h", "valy", "a b", "a b"}},
		{`"${U:-'a'}" ${U:-'a b'} ~/x -Dx=~/y ~ a~ "~"`, []string{"'a'", "a b", "/h/x", "-Dx=~/y", "/h", "a~", "~"}},
		{`"${U:-"a b"}" ${X#"${X%l}"} ${U:-a\ b} "${U:-\$X}" ${U:-a}b"c d"`, []string{"a b", "l", "a b", "$X", "abc d"}},
		{`${X:-$(echo hi)} ${X:-'}'} ${U:-x}}`, []string{"val", "val", "x}"}},
		{`${X#} ${X%"a"*} ${X#[uv]} ${U:-}x $? $! "$!"`, []string{"val", "v", "al", "x", "0", ""}},
		// What jvmup does not evaluate is one word, kept as written, up to
		// where the shell ends it: the shell gave x, [one], [two three],
		// and the user's home.
		{`-Dx="${U:-$(cmd) -s fake.xml}" -s real.xml`, []string{`-Dx="${U:-$(cmd) -s fake.xml}"`, "-s", "real.xml"}},
		{`"$1 -s fake.xml" ${U:-` + "`echo x`" + `} '$@' "$@" ~root/z`, []string{`"$1 -s fake.xml"`, "${U:-`echo x`}", "$@", `"$@"`, "~root/z"}},
	} {
		args, stop, _ := evalArgs(tc.in, vars, t.TempDir())
		var got []string
		for _, a := range args {
			got = append(got, a.value)
		}
		if !slices.Equal(got, tc.want) || stop.text != "" {
			t.Errorf("%s:\n got %q (stop %+v)\nwant %q", tc.in, got, stop, tc.want)
		}
	}
}

// ${NAME:?word} and ${NAME?word} stop the shell when NAME is not set (or,
// with the colon, empty): the script exits before Maven starts (sh:
// "parameter null or not set", dash: "parameter not set").
func TestEvalArgsStops(t *testing.T) {
	vars := envVars(func(name string) string { return map[string]string{"X": "val"}[name] })
	for _, tc := range []struct{ in, text, reason string }{
		{`${U:?msg} -s x`, `${U:?msg}`, "parameter null or not set"},
		{`${X:?msg} ${U?} -s x`, `${U?}`, "parameter not set"},
		{`${X?} -s x`, "", ""},
	} {
		args, stop, _ := evalArgs(tc.in, vars, t.TempDir())
		if stop.text != tc.text || stop.reason != tc.reason {
			t.Errorf("%s: stop %+v", tc.in, stop)
		}
		if n := len(args); args[n-1].value != "x" || args[n-2].value != "-s" {
			t.Errorf("%s: args %q", tc.in, args)
		}
	}
}

// The warning about the stop shows a ${...} that holds a name, never one
// that may be a part of a password, nor an operator's word (#132).
func TestEvalStopShown(t *testing.T) {
	const hidden = "a ${...} (not shown, as it may be a part of a password)"
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	for _, tc := range []struct{ word, want string }{
		{`-Dx=${a.b}`, "${a.b}"},
		{`-Dx=${}`, "${}"},
		{`-Dx=${U?}`, "${U?}"},
		{`-Drepo=https://u:pw@repo.example/${session.topDirectory}`, "${session.topDirectory}"},
		{`-Dx=${U:?Zq9secret}`, "${U:?...}"},
		{`-Dx=${U?Zq9secret}`, "${U?...}"},
		{`-Drepo.password=${repo.pw:-Zq9secret}`, hidden},
		{`-Drepo.password=ab${Zq9secret.x}`, hidden},
		{`-Drepo.password=${Zq9secret:?x}`, hidden},
		{`"-Drepo.password=a b${Zq9secret.x}"`, hidden},
		{`-Drepo.password="ab${Zq9!secret}"`, hidden},
		{`repo.token=ab${Zq9secret.x}`, hidden},
		{`-Drepo=https://u:ab${Zq9secret.x}@repo.example/m2`, hidden},
		{`-Drepo=https://ab${Zq9secret.x}:pw@repo.example/m2`, hidden},
		{`-Dx=ab${Zq9!secret}`, hidden},
		{`-Dx=${U:-${Zq9!secret}}`, hidden},
	} {
		for _, name := range []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_DEBUG_OPTS", ".mvn/jvm.config", ".mavenrc"} {
			for _, version := range []string{"4.0.0-rc-5", "4.0.0-rc-7"} {
				dir, home, vars, in := t.TempDir(), t.TempDir(), map[string]string{}, name
				switch name {
				case ".mvn/jvm.config":
					// The script takes double quotes off first.
					if strings.Contains(tc.word, `"`) {
						continue
					}
					writeFiles(t, dir, map[string]string{name: tc.word + "\n"})
				case ".mavenrc":
					in = "MAVEN_OPTS"
					writeFiles(t, home, map[string]string{name: "MAVEN_OPTS='" + tc.word + "'\n"})
				case "MAVEN_ARGS":
					// rc-7 does not run it through eval.
					if version == "4.0.0-rc-7" {
						continue
					}
					fallthrough
				default:
					vars[name] = tc.word
				}
				vars["HOME"] = home
				base := func(k string) string { return vars[k] }
				env := mavenEnv{getenv: base, base: base, goos: "linux", lookPath: func(string) (string, error) { return "", errors.New("not found") }}.forBuild(dir, MavenLauncher{})
				env.version = version
				f := mavenSettingsFiles(true, dir, home, env)
				if len(f.warnings) != 1 || !strings.Contains(f.warnings[0], " for "+tc.want+" in "+in) || strings.Contains(f.warnings[0], "Zq9") {
					t.Errorf("%s in %s, %s: %q, want %q", tc.word, name, version, f.warnings, tc.want)
				}
			}
		}
	}
}

// The script's own variables, which it sets after reading its rc files:
// CLASSWORLDS_CONF, JAVACMD, LAUNCHER_CLASS, MAVEN_MAIN_CLASS, LAUNCHER_JAR,
// cygwin, MAVEN_OPTS with the space the script adds; a variable set empty
// in the environment is set; MAVEN_HOME without a known script is not
// known, and so is MAVEN_OPTS with a .mvn/jvm.config jvmup does not follow.
func TestEvalScriptVariables(t *testing.T) {
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	dir, home, maven, java := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "", "conf/ci.xml": "<settings/>"})
	writeFiles(t, maven, map[string]string{"bin/mvn": "#!/bin/sh\n", "boot/plexus-classworlds-2.9.0.jar": ""})
	writeFiles(t, java, map[string]string{"bin/java": "#!/bin/sh\n"})
	const args = `-s conf/ci.xml -Dc=$CLASSWORLDS_CONF -Dj=$JAVACMD -Dl=$LAUNCHER_CLASS -Dm=$MAVEN_MAIN_CLASS -Dk=$LAUNCHER_JAR -Do="$MAVEN_OPTS" -Dw=$cygwin -De=${E-unset}`
	vars := map[string]string{"HOME": home, "MAVEN_ARGS": args, "JAVA_HOME": java, "MAVEN_OPTS": "-Xmx1g", "E": ""}
	base := func(k string) string { return vars[k] }
	lookup := func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
	notFound := func(string) (string, error) { return "", errors.New("not found") }
	for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
		env := mavenEnv{getenv: base, base: base, lookupEnv: lookup, goos: "linux", lookPath: notFound}.forBuild(dir, MavenLauncher{Home: maven})
		env.version = version
		f := mavenSettingsFiles(true, dir, home, env)
		want := []string{"-Dc=" + maven + "/bin/m2.conf", "-Dj=" + java + "/bin/java", "-Dl=org.codehaus.plexus.classworlds.launcher.Launcher",
			"-Dm=org.apache.maven.cling.MavenCling", "-Dk=" + filepath.Join(maven, "boot", "plexus-classworlds-2.9.0.jar"), "-Do=-Xmx1g ", "-Dw=false", "-De="}
		for i, w := range want {
			want[i] = shellQuote(w)
		}
		if got := f.rest; got != strings.Join(want, " ") {
			t.Errorf("%s: rest\n got %s\nwant %s", version, got, strings.Join(want, " "))
		}
	}
	// MAVEN_OPTS with the text the script adds from .mvn/jvm.config (rc-4
	// and rc-5 gave -Do=-Xmx1g -Xss2m  x, two spaces) (#177); MAVEN_HOME
	// not known: kept as written.
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Xss2m\n"})
	vars["MAVEN_ARGS"] = `-s conf/ci.xml "-Do=$MAVEN_OPTS x" -Dh=$MAVEN_HOME`
	env := mavenEnv{getenv: base, base: base, lookupEnv: lookup, goos: "linux", lookPath: notFound}.forBuild(dir, MavenLauncher{})
	env.version = "4.0.0-rc-5"
	if f := mavenSettingsFiles(true, dir, home, env); f.rest != `'-Do=-Xmx1g -Xss2m  x' -Dh=$MAVEN_HOME` || f.user != filepath.Join(dir, "conf", "ci.xml") {
		t.Errorf("rest %s, user %s", f.rest, f.user)
	}
	// Not known when jvmup does not follow the file: kept as written.
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Xss2m 'a\\b'\n"})
	if f := mavenSettingsFiles(true, dir, home, env); f.rest != `"-Do=$MAVEN_OPTS x" -Dh=$MAVEN_HOME` {
		t.Errorf("rest %s", f.rest)
	}
}

// The warning for a ${NAME:?word} names the expansion alone, without its
// word, and what the shell reports.
func TestEvalStopWarning(t *testing.T) {
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	dir, home := t.TempDir(), t.TempDir()
	base := func(k string) string {
		return map[string]string{"HOME": home, "MAVEN_ARGS": `-Drepo=https://u:s3cret-74@repo.example.com/${CI_TOKEN:?set CI_TOKEN}`}[k]
	}
	env := mavenEnv{getenv: base, base: base, goos: "linux", lookPath: func(string) (string, error) { return "", errors.New("not found") }}.forBuild(dir, MavenLauncher{})
	env.version = "4.0.0-rc-4"
	f := mavenSettingsFiles(true, dir, home, env)
	if len(f.warnings) != 1 || !strings.Contains(f.warnings[0], `"parameter null or not set" for ${CI_TOKEN:?...} in MAVEN_ARGS`) || strings.Contains(f.warnings[0], "s3cret") {
		t.Errorf("warnings %q", f.warnings)
	}
}

// executable is what [ -x ] holds for a file.
func TestExecutable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "java")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if executable(path) || executable(filepath.Join(dir, "none")) || executable(dir) {
		t.Error("not executable")
	}
}

// Review cases (#144): an assignment jvmup cannot evaluate leaves its
// variable unknown, also in a word kept as written; a ` nested in ` with
// a backslash ends no word; a failing pattern with many * stays cheap; a
// pattern reads a character of several bytes whole.
func TestEvalArgsEdges(t *testing.T) {
	long := strings.Repeat("a", 200)
	vars := func(name string) (string, bool, bool) {
		v, ok := map[string]string{"X": "café/ci.xml", "L": long}[name]
		return v, ok, true
	}
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{`${C:=$(pwd)} -s "$C/s.xml"`, []string{`${C:=$(pwd)}`, "-s", `"$C/s.xml"`}},
		{`$(x)${D:=y} $D`, []string{`$(x)${D:=y}`, `$D`}},
		{"-Dx=`echo \\`echo -s fake.xml\\`` -s real.xml", []string{"-Dx=`echo \\`echo -s fake.xml\\``", "-s", "real.xml"}},
		{`${L#*b*b*b*b*b*b*b*b*b*b*b*b*z}`, []string{long}},
		{`${X#café/} ${X%.x?l}`, []string{"ci.xml", "café/ci"}},
	} {
		args, _, _ := evalArgs(tc.in, vars, t.TempDir())
		var got []string
		for _, a := range args {
			got = append(got, a.value)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

// The script of rc-4 and rc-5 puts its own arguments through its eval in
// double quotes, so a settings path holding a $ stays in MAVEN_ARGS, single
// quoted, rather than becoming one of them (#144).
func TestEvalSettingsPathKeptInMavenArgs(t *testing.T) {
	dir := t.TempDir()
	env := mavenEnv{getenv: func(k string) string {
		return map[string]string{"MAVEN_ARGS": `-s ${CONF:-'cfg/$CI.xml'} -B`}[k]
	}, lookPath: func(string) (string, error) { return "", errors.New("not found") }, version: "4.0.0-rc-5", goos: "linux"}
	f := mavenSettingsFiles(true, dir, t.TempDir(), env)
	if f.user != filepath.Join(dir, "cfg", "$CI.xml") || len(f.args) != 0 || f.rest != `'-s' 'cfg/$CI.xml' '-B'` {
		t.Errorf("user %q args %q rest %s", f.user, f.args, f.rest)
	}
}

// The script's eval of MAVEN_ARGS without its -s no longer makes the
// assignments of a word jvmup gave back single-quoted, or took out: a later
// word kept as written then reads the variable unset (the scripts of rc-4
// and rc-5 under macOS's sh and dash gave -Dy=x -Dz=conf/ci.xml for the
// variable as written, -Dy= -Dz= for '-Dx=x' -Dy=$(echo $U) -Dz=$(echo $S)
// and -s passed on its own). MAVEN_ARGS then stays as written, with its
// -s; an assignment that only evaluated words follow, or that a kept word
// makes itself, still lets jvmup pass -s (#154).
func TestEvalAssignmentBeforeWordKeptAsWritten(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"conf/ci.xml": "<settings/>"})
	user := filepath.Join(dir, "conf", "ci.xml")
	for _, tc := range []struct {
		args  string
		whole bool
		rest  string
	}{
		{`-s ${S:=conf/ci.xml} -Dx=${U:=x} -Dy=$(echo $U) -Dz=$(echo $S)`, true, ""},
		{`-s ${S:=conf/ci.xml} -Dz="$(echo $S)"`, true, ""},
		{`-Dx=${U:=x} -s conf/ci.xml -Dy=$(echo $U)`, true, ""},
		// An assignment in a word kept as written, taken out as a second
		// -s: the scripts gave -Dx=other.xml as written, -Dx= without it.
		{`-s conf/ci.xml -s ${U:=$(printf other.xml)} -Dx=$U`, true, ""},
		{`-s ${S:=conf/ci.xml} -Dz=$S`, false, `'-Dz=conf/ci.xml'`},
		{`-Dy=$(echo $U) -s ${S:=conf/ci.xml} -Dx=${U:=x}`, false, `-Dy=$(echo $U) '-Dx=x'`},
		{`-s conf/ci.xml ${U:=x}$(echo $U)`, false, `${U:=x}$(echo $U)`},
	} {
		for _, version := range []string{"4.0.0-rc-4", "4.0.0-rc-5"} {
			env := mavenEnv{getenv: func(k string) string { return map[string]string{"MAVEN_ARGS": tc.args}[k] },
				lookPath: func(string) (string, error) { return "", errors.New("not found") }, version: version, goos: "linux"}
			f := mavenSettingsFiles(true, dir, t.TempDir(), env)
			if f.user != user {
				t.Errorf("%s %s: user %q", version, tc.args, f.user)
			}
			if tc.whole && len(f.args) != 0 || !tc.whole && (!slices.Equal(f.args, []string{"-s", user}) || f.rest != tc.rest) {
				t.Errorf("%s %s: args %q rest %s", version, tc.args, f.args, f.rest)
			}
			if _, _, whole := evalArgs(tc.args, envVars(func(string) string { return "" }), dir); whole != tc.whole {
				t.Errorf("%s: whole %v", tc.args, whole)
			}
		}
	}
	// Maven 3 and rc-7 do not eval MAVEN_ARGS.
	env := mavenEnv{getenv: func(k string) string {
		return map[string]string{"MAVEN_ARGS": `-s conf/ci.xml -Dx=${U:=x} $(echo $U)`}[k]
	}, lookPath: func(string) (string, error) { return "", errors.New("not found") }, version: "4.0.0-rc-7", goos: "linux"}
	if f := mavenSettingsFiles(true, dir, t.TempDir(), env); !slices.Equal(f.args, []string{"-s", user}) {
		t.Errorf("rc-7: args %q", f.args)
	}
}

// Positional and special parameters are kept as written: under the
// scripts of rc-4 and rc-5 they are the arguments jvmup runs mvn with ($1
// is -v for the version probe, -q for the export run; $# and $@ differ
// between the effective-pom and effective-settings runs and hold the -s
// this parse decides), $0 the script's path, $$ its process, and $- the
// shell's flags (hB under macOS's sh, empty under dash) (#154).
func TestEvalArgsPositionalKeptAsWritten(t *testing.T) {
	words := []string{`$0`, `$$`, `$-`, `$*`, `${1}`, `${#}`, `${10}`, `${1:-x}`, `-D1=$1`, `"$@"`, `$#`, `${#1}`, `${@}`}
	args, stop, _ := evalArgs(strings.Join(words, " "), envVars(func(string) string { return "x" }), t.TempDir())
	var got []string
	for _, a := range args {
		if a.raw != a.value {
			t.Errorf("%s: raw %s", a.value, a.raw)
		}
		got = append(got, a.value)
	}
	if !slices.Equal(got, words) || stop.text != "" {
		t.Errorf("got %q (stop %+v), want %q", got, stop, words)
	}
}
