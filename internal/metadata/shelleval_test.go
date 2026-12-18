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
		args, stop := evalArgs(tc.in, vars, t.TempDir())
		var got []string
		for _, a := range args {
			got = append(got, a.value)
		}
		if !slices.Equal(got, tc.want) || stop.text != "" {
			t.Errorf("%s:\n got %q (stop %q)\nwant %q", tc.in, got, stop, tc.want)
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
		args, stop := evalArgs(tc.in, vars, t.TempDir())
		if stop.text != tc.text || stop.reason != tc.reason {
			t.Errorf("%s: stop %q", tc.in, stop)
		}
		if n := len(args); args[n-1].value != "x" || args[n-2].value != "-s" {
			t.Errorf("%s: args %q", tc.in, args)
		}
	}
}

// The script's own variables, which it sets after reading its rc files:
// CLASSWORLDS_CONF, JAVACMD, LAUNCHER_CLASS, MAVEN_MAIN_CLASS, LAUNCHER_JAR,
// cygwin, MAVEN_OPTS with the space the script adds; a variable set empty
// in the environment is set; MAVEN_HOME without a known script is not
// known, and so is MAVEN_OPTS with a .mvn/jvm.config.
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
	// Not known: kept as written.
	writeFiles(t, dir, map[string]string{".mvn/jvm.config": "-Xss2m\n"})
	vars["MAVEN_ARGS"] = `-s conf/ci.xml "-Do=$MAVEN_OPTS x" -Dh=$MAVEN_HOME`
	env := mavenEnv{getenv: base, base: base, lookupEnv: lookup, goos: "linux", lookPath: notFound}.forBuild(dir, MavenLauncher{})
	env.version = "4.0.0-rc-5"
	if f := mavenSettingsFiles(true, dir, home, env); f.rest != `"-Do=$MAVEN_OPTS x" -Dh=$MAVEN_HOME` || f.user != filepath.Join(dir, "conf", "ci.xml") {
		t.Errorf("rest %s, user %s", f.rest, f.user)
	}
}

// The warning for a ${NAME:?word} names the expansion alone and what the
// shell reports.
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
	if len(f.warnings) != 1 || !strings.Contains(f.warnings[0], `"parameter null or not set" for ${CI_TOKEN:?set CI_TOKEN} in MAVEN_ARGS`) || strings.Contains(f.warnings[0], "s3cret") {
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
		args, _ := evalArgs(tc.in, vars, t.TempDir())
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
