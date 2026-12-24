package metadata

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The mvn script sources /usr/local/etc/mavenrc (Homebrew's prefix in its
// script), /etc/mavenrc and ~/.mavenrc; mvn.cmd calls
// %USERPROFILE%\mavenrc_pre.bat and mavenrc_pre.cmd. jvmup reads their
// plain assignments (#44).
func TestReadMavenrc(t *testing.T) {
	for _, tc := range []struct {
		name, goos, system, user, bat, cmd string
		env                                map[string]string
		want                               map[string]string
		warnings                           []string
	}{
		{name: "export", user: "export MAVEN_OPTS=\"-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128\"\n", want: map[string]string{"MAVEN_OPTS": "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128"}},
		{name: "appends to the environment", env: map[string]string{"MAVEN_OPTS": "-Da=1"}, user: "MAVEN_OPTS=\"$MAVEN_OPTS -Db=2\"\nMAVEN_OPTS=\"${MAVEN_OPTS} -Dc='3'\"", want: map[string]string{"MAVEN_OPTS": "-Da=1 -Db=2 -Dc='3'"}},
		{name: "system file first, ~/.mavenrc wins", system: "MAVEN_OPTS=-Dsys=1\nJAVA_HOME=/opt/jdk", user: "MAVEN_OPTS=\"$MAVEN_OPTS -Duser=1\"", want: map[string]string{"MAVEN_OPTS": "-Dsys=1 -Duser=1", "JAVA_HOME": "/opt/jdk"}},
		{name: "quotes and escapes", user: `MAVEN_OPTS='-Da=$X'"-Db=\"$Y\"" # comment`, env: map[string]string{"Y": "/h"}, want: map[string]string{"MAVEN_OPTS": `-Da=$X-Db="/h"`}},
		{name: "several on a line", user: "A=1 MAVEN_ARGS=\"-s $A.xml\"; export MAVEN_ARGS", want: map[string]string{"A": "1", "MAVEN_ARGS": "-s 1.xml"}},
		{name: "MAVEN_SKIP_RC", env: map[string]string{"MAVEN_SKIP_RC": "true"}, user: "MAVEN_OPTS=-Da=1", want: map[string]string{}},
		{name: "a condition is skipped with a warning", user: "if [ -n \"$CI\" ]; then\n  MAVEN_OPTS=-Dci=1\nfi\nOTHER=1",
			want: map[string]string{"OTHER": "1"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 2"}},
		{name: "command substitution is skipped with a warning", user: "MAVEN_OPTS=\"$(cat /etc/opts)\"\nMAVEN_OPTS=`x`",
			want: map[string]string{}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1"}},
		{name: "source leaves the file unknown", user: "echo hi\numask 022\nsource ~/.other\n. ~/.x", want: map[string]string{}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 3"}},
		{name: "source naming MAVEN_OPTS warns", user: ". ~/MAVEN_OPTS.sh", want: map[string]string{}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1"}},
		{name: "Windows: mavenrc_pre.bat then .cmd", goos: "windows", env: map[string]string{"MAVEN_OPTS": "-Da=1"},
			bat: "@echo off\r\nrem proxy\r\nset MAVEN_OPTS=%MAVEN_OPTS% -Db=2\r\n", cmd: "@set \"MAVEN_OPTS=%maven_opts% -Dc=3\"\r\nset /p X=?\r\n",
			want: map[string]string{"MAVEN_OPTS": "-Da=1 -Db=2 -Dc=3"}, warnings: []string{"jvmup cannot tell what %USERPROFILE%\\mavenrc_pre.cmd line 2 (set /p)"}},
		// The values below are those /bin/sh gives sourcing each file
		// (printf of the variables after ". file", CI unset) (#44).
		{name: "here-documents are not read", user: "cat > /dev/null <<EOF\nMAVEN_OPTS=-Dheredoc=1\nEOF\nMAVEN_ARGS=-q\ncat > /dev/null <<-'END'\n\tMAVEN_OPTS=-Dtabbed=1\n\n# not a comment\n\tEND\ncat <<\"A\" <<B >/dev/null\nJAVA_HOME=/a\nA\nJAVA_HOME=/b\nB\nOTHER=1\n",
			want: map[string]string{"MAVEN_ARGS": "-q", "OTHER": "1"}},
		{name: "an empty here-document delimiter", user: "cat > /dev/null <<''\nMAVEN_OPTS=-Dheredoc=1\n\nMAVEN_ARGS=-q\ncat > /dev/null <<\"\" \nJAVA_HOME=/x\n\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}},
		{name: "case arms over several lines", user: "case $X in\ncorp)\n  MAVEN_OPTS=-Dcorp=1\n  ;;\n(other)\n  MAVEN_ARGS=-X\n  ( : )\n  ;;\nesac\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 3"}},
		{name: "a shift is not a here-document, arithmetic is unknown", user: "X=$((1<<2))\n(( Y = 1<<3 ))\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 2"}},
		{name: "if followed by a tab", user: "if\t[ -n \"$CI\" ]; then\n  MAVEN_OPTS=-Dci=1\nfi\nOTHER=1\n",
			want: map[string]string{"OTHER": "1"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 2"}},
		{name: "if on one line", user: "if [ -n \"$CI\" ]; then MAVEN_OPTS=-Dci=1; fi\nMAVEN_ARGS=-X\n",
			want: map[string]string{"MAVEN_ARGS": "-X"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1"}},
		{name: "function", user: "f() {\n  MAVEN_OPTS=-Df=1\n}\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"~/.mavenrc line 2 sets"}},
		// Function bodies are skipped: a return there ends the function,
		// not the file; a call of one, eval, source, or a return that may
		// not run leave the file unknown, taken as credentialScope=strict
		// (#44).
		{name: "a return in a function", user: "f() {\n  return 1\n}\nfunction g {\n  exit 2\n}\nMAVEN_OPTS=-Dmaven.repository.credentialScope=strict\n",
			want: map[string]string{"MAVEN_OPTS": "-Dmaven.repository.credentialScope=strict"}},
		{name: "a call of a function", user: "f() { MAVEN_OPTS=-Df=1; }\nf\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 2 (a call of the function f)"}},
		{name: "a return that may not run", user: "[ -n \"$CI\" ] || return 0\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1 (a return that may not run)"}},
		{name: "eval", user: "eval \"$(other --env)\"\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1 (eval)"}},
		{name: "after return", user: "MAVEN_ARGS=-q\nreturn 0\nMAVEN_OPTS=-Dafter=1\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"~/.mavenrc line 3 sets"}},
		{name: "case on one line", user: "case $X in a) MAVEN_OPTS=-Da=1;; esac\nMAVEN_ARGS=-q\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1"}},
		{name: "subshell", user: "( MAVEN_OPTS=-Dsub=1 )\nMAVEN_ARGS=\"-q -e\"; OTHER=x\n",
			want: map[string]string{"MAVEN_ARGS": "-q -e", "OTHER": "x"}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1"}},
		{name: "while and an escaped quote", user: "while false; do MAVEN_OPTS=-Dw=1; done\nOTHER=\"a\\\"b\"\n",
			want: map[string]string{"OTHER": `a"b`}, warnings: []string{"jvmup cannot tell what ~/.mavenrc line 1"}},
		{name: "Windows: a parenthesised if", goos: "windows", bat: "if defined CI (\r\n  set MAVEN_OPTS=-Dci=1\r\n)\r\nset MAVEN_ARGS=-q\r\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what %USERPROFILE%\\mavenrc_pre.bat line 1 (if)"}},
		// Each setlocal starts a scope that endlocal ends, nested; those
		// still open end with the file (cmd's setlocal documentation).
		{name: "Windows: the innermost scope first", goos: "windows", bat: "set A=1\r\nsetlocal\r\nset A=2\r\nset B=%A%\r\nendlocal\r\nset MAVEN_ARGS=-%A%\r\n",
			want: map[string]string{"A": "1", "MAVEN_ARGS": "-1"}},
		{name: "Windows: nested setlocal", goos: "windows", bat: "setlocal\r\nset A=1\r\nsetlocal\r\nset MAVEN_OPTS=-Dinner=%A%\r\nendlocal\r\nset MAVEN_OPTS=-Douter=%A%\r\nendlocal\r\nset MAVEN_ARGS=-q\r\nsetlocal\r\nsetlocal\r\nendlocal\r\nset JAVA_HOME=C:\\jdk\r\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}},
		{name: "Windows: setlocal", goos: "windows", env: map[string]string{"MAVEN_OPTS": "-Da=1"}, bat: "setlocal\r\nset X=2\r\nset MAVEN_OPTS=%MAVEN_OPTS% -Dx=%X%\r\nendlocal\r\nset MAVEN_ARGS=-q\r\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}},
		{name: "Windows: after goto", goos: "windows", bat: "set MAVEN_ARGS=-q\r\ngoto :end\r\nset MAVEN_OPTS=-Dskipped=1\r\n:end\r\n",
			want: map[string]string{"MAVEN_ARGS": "-q"}, warnings: []string{"jvmup cannot tell what %USERPROFILE%\\mavenrc_pre.bat line 2 (goto)"}},
		{name: "Windows: a set in a condition is unknown", goos: "windows", bat: "if defined CI set MAVEN_OPTS=-Dci=1", want: map[string]string{}, warnings: []string{"jvmup cannot tell what %USERPROFILE%\\mavenrc_pre.bat line 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, sys := t.TempDir(), t.TempDir()
			old := mavenrcSystemFiles
			mavenrcSystemFiles = func(string) []string { return []string{filepath.Join(sys, "missing"), filepath.Join(sys, "mavenrc")} }
			t.Cleanup(func() { mavenrcSystemFiles = old })
			files := map[string]string{}
			if tc.user != "" {
				files[".mavenrc"] = tc.user
			}
			if tc.bat != "" {
				files["mavenrc_pre.bat"] = tc.bat
			}
			if tc.cmd != "" {
				files["mavenrc_pre.cmd"] = tc.cmd
			}
			writeFiles(t, home, files)
			if tc.system != "" {
				writeFiles(t, sys, map[string]string{"mavenrc": tc.system})
			}
			vars := map[string]string{"HOME": home, "USERPROFILE": home}
			for k, v := range tc.env {
				vars[k] = v
			}
			goos := tc.goos
			if goos == "" {
				goos = "linux"
			}
			rc := readMavenrc(lookupEnv(vars), goos)
			if len(rc.vars) != len(tc.want) {
				t.Errorf("vars %q, want %q", rc.vars, tc.want)
			}
			for k, v := range tc.want {
				if rc.vars[k] != v {
					t.Errorf("%s = %q, want %q", k, rc.vars[k], v)
				}
			}
			if len(rc.warnings) != len(tc.warnings) {
				t.Fatalf("warnings %q, want %q", rc.warnings, tc.warnings)
			}
			for i, w := range tc.warnings {
				if !strings.HasPrefix(rc.warnings[i], w) {
					t.Errorf("warning %q, want %q...", rc.warnings[i], w)
				}
			}
			// MAVEN_OPTS, MAVEN_ARGS and JAVA_HOME reach Maven's reading.
			get := mavenrcGetenv(lookupEnv(vars), goos)
			for _, k := range []string{"MAVEN_OPTS", "MAVEN_ARGS", "JAVA_HOME"} {
				want, ok := tc.want[k]
				if !ok {
					want = vars[k]
				}
				if got := get(k); got != want {
					t.Errorf("getenv(%s) %q, want %q", k, got, want)
				}
			}
			if !slices.Contains([]string{"", "1"}, get("A")) {
				t.Errorf("getenv(A) %q: only Maven's variables come from the rc files", get("A"))
			}
		})
	}
}

// The environment Maven's JVM starts with tells a variable set empty from
// one not set: an rc file's variable reaches it when the file exports it or
// the environment already has it (checked with Maven 3.9.16 and
// ~/.mavenrc, #168). On Windows set NAME= removes the variable. When a
// file whose effect jvmup cannot tell names the variable, or may set any
// variable, the answer is maybe.
func TestMavenrcLookup(t *testing.T) {
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	type result struct {
		value string
		state tri
	}
	for _, tc := range []struct {
		name, goos, system, user, bat string
		env                           map[string]string
		want                          result // of version
	}{
		{name: "not set", want: result{"", no}},
		{name: "set empty", env: map[string]string{"version": ""}, want: result{"", yes}},
		{name: "export version=", user: "export version=\n", want: result{"", yes}},
		{name: "export of several", user: "export A=1 version=\n", want: result{"", yes}},
		{name: "version= alone", user: "version=\n", want: result{"", no}},
		{name: "export ends at ;", user: "export A=1; version=\n", want: result{"", no}},
		{name: "version= over the environment", user: "version=\n", env: map[string]string{"version": "1"}, want: result{"", yes}},
		{name: "assigned then exported", user: "version=2; export version\n", want: result{"2", yes}},
		{name: "exported, never assigned", user: "export version\n", want: result{"", no}},
		{name: "MAVEN_SKIP_RC", user: "export version=\n", env: map[string]string{"MAVEN_SKIP_RC": "1"}, want: result{"", no}},
		{name: "exported then unset", user: "export version=\nunset version\n", want: result{"", maybe}},
		{name: "exported in a condition", user: "if [ -n \"$X\" ]; then export version=; fi\n", want: result{"", maybe}},
		{name: "set -a", user: "set -a\nversion=\n", want: result{"", maybe}},
		{name: "eval", user: "eval \"$X\"\n", env: map[string]string{"version": "1"}, want: result{"", maybe}},
		{name: "an unknown file that does not name it", user: "if [ -n \"$X\" ]; then MAVEN_OPTS=-Da=1; fi\n", env: map[string]string{"version": "1"}, want: result{"1", yes}},
		// The files run in one shell: a function an earlier one defines
		// runs when a later one calls it (checked with Maven 3.9.16, #178).
		{name: "a function of the system file called in ~/.mavenrc", system: "setver() {\n  export version=\n}\n", user: "setver\n", want: result{"", maybe}},
		{name: "a called function that may set any variable", system: "f() {\n  eval \"$X\"\n}\n", user: "f\n", env: map[string]string{"version": "1"}, want: result{"", maybe}},
		{name: "through a function of another file", system: "setver() {\n  export version=\n}\nf() {\n  setver\n}\n", user: "f\n", want: result{"", maybe}},
		{name: "a function not called", system: "setver() {\n  export version=\n}\n", user: "OTHER=1\n", want: result{"", no}},
		{name: "a function called after an assignment", system: "setver() {\n  export version=\n}\n", user: "FOO=1 setver\n", want: result{"", maybe}},
		{name: "an unknown file that names no function", system: "setver() {\n  export version=\n}\n", user: "if [ -n \"$X\" ]; then OTHER=setverx; fi\n", want: result{"", no}},
		{name: "a function called, then redefined", system: "setver() {\n  export version=\n}\n", user: "setver\nsetver() {\n  OTHER=1\n}\n", want: result{"", maybe}},
		{name: "batch set", goos: "windows", bat: "set version=3\r\n", want: result{"3", yes}},
		{name: "batch set empty removes it", goos: "windows", bat: "set version=\r\n", env: map[string]string{"version": "1"}, want: result{"", no}},
		{name: "batch set in a condition", goos: "windows", bat: "if defined X set VERSION=1\r\n", want: result{"", maybe}},
		{name: "batch call", goos: "windows", bat: "call other.bat\r\n", want: result{"", maybe}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, sys := t.TempDir(), t.TempDir()
			files := map[string]string{}
			if tc.user != "" {
				files[".mavenrc"] = tc.user
			}
			if tc.bat != "" {
				files["mavenrc_pre.bat"] = tc.bat
			}
			writeFiles(t, home, files)
			writeFiles(t, sys, map[string]string{"mavenrc": tc.system})
			mavenrcSystemFiles = func(string) []string { return []string{filepath.Join(sys, "mavenrc")} }
			vars := map[string]string{"HOME": home, "USERPROFILE": home}
			for k, v := range tc.env {
				vars[k] = v
			}
			goos := tc.goos
			if goos == "" {
				goos = "linux"
			}
			v, state := mavenrcLookupOf(lookupEnv(vars), goos, "")("version")
			if got := (result{v, state}); got != tc.want {
				t.Errorf("version: %+v, want %+v", got, tc.want)
			}
			if strings.HasPrefix(tc.name, "an unknown file") && readMavenrcOf(lookupEnv(vars), goos, "").unknown == "" {
				t.Error("the file is not unknown")
			}
		})
	}
	// Without the lookup, as in tests, an empty value is not set.
	e := mavenEnv{getenv: env(map[string]string{"version": ""})}
	if _, state := e.jvmEnv("version"); state != no {
		t.Error("jvmEnv without lookup: set")
	}
}

// A proxy set in ~/.mavenrc carries the lookups of a Maven build, as it
// carries Maven's (#44).
func TestMavenrcProxy(t *testing.T) {
	clearProxyEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	// mvn sources ~/.mavenrc, mvn.cmd calls %USERPROFILE%\mavenrc_pre.bat.
	rc, warning := map[string]string{".mavenrc": "export MAVEN_OPTS=\"-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128\"\nif true; then MAVEN_OPTS=x; fi\n"}, "~/.mavenrc line 2"
	if runtime.GOOS == "windows" {
		rc, warning = map[string]string{"mavenrc_pre.bat": "set \"MAVEN_OPTS=-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128\"\r\nif exist %USERPROFILE%\\x.txt echo MAVEN_OPTS\r\n"}, "mavenrc_pre.bat line 2"
	}
	writeFiles(t, home, rc)
	s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.8.8", ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("http://repo.example/m2/")
	r, err := s.route(u, "corp")
	if err != nil || r.http == nil || r.http.proxy.Host != "p.example:3128" {
		t.Fatalf("route %+v, %v", r, err)
	}
	if !strings.Contains(r.http.source, "MAVEN_OPTS") {
		t.Errorf("source %q", r.http.source)
	}
	if len(s.warnings) != 1 || !strings.Contains(s.warnings[0], warning) {
		t.Errorf("warnings %q", s.warnings)
	}
}

// The system rc files are those the mvn script in use sources: Maven's
// own reads /usr/local/etc/mavenrc and /etc/mavenrc, Homebrew's
// $HOMEBREW_PREFIX/etc/mavenrc and /etc/mavenrc, through its bin/mvn that
// execs libexec/bin/mvn (checked with Homebrew's 3.10.3) (#44).
func TestMavenrcFilesOf(t *testing.T) {
	if runtime.GOOS == "windows" {
		// mvn.cmd reads none: readMavenrcOf reads the batch files there.
		t.Skip("the Unix mvn script")
	}
	dir := t.TempDir()
	rcBlock := "if [ -z \"$MAVEN_SKIP_RC\" ] ; then\n  if [ -f %[1]s ] ; then\n    . %[1]s\n  fi\n  if [ -f /etc/mavenrc ] ; then\n    . /etc/mavenrc\n  fi\n  if [ -f \"$HOME/.mavenrc\" ] ; then\n    . \"$HOME/.mavenrc\"\n  fi\nfi\n"
	libexec := filepath.Join(dir, "Cellar", "maven", "3.10.3", "libexec", "bin", "mvn")
	launcher := filepath.Join(dir, "Cellar", "maven", "3.10.3", "bin", "mvn")
	upstream := filepath.Join(dir, "apache-maven", "bin", "mvn")
	writeFiles(t, dir, map[string]string{
		"Cellar/maven/3.10.3/libexec/bin/mvn": "#!/bin/sh\n" + fmt.Sprintf(rcBlock, "/opt/homebrew/etc/mavenrc"),
		"Cellar/maven/3.10.3/bin/mvn":         "#!/bin/bash\nJAVA_HOME=\"${JAVA_HOME:-/opt/jdk}\" exec \"" + libexec + "\"  \"$@\"\n",
		"apache-maven/bin/mvn":                "#!/bin/sh\n" + fmt.Sprintf(rcBlock, "/usr/local/etc/mavenrc"),
	})
	link := filepath.Join(dir, "mvn")
	if err := os.Symlink(launcher, link); err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		name, script string
		want         []string
	}{
		{"Homebrew", link, []string{"/opt/homebrew/etc/mavenrc", "/etc/mavenrc"}},
		{"Maven's own", upstream, []string{"/usr/local/etc/mavenrc", "/etc/mavenrc"}},
		{"none on PATH", "", []string{"/usr/local/etc/mavenrc", "/etc/mavenrc"}},
		{"unreadable", filepath.Join(dir, "missing"), []string{"/usr/local/etc/mavenrc", "/etc/mavenrc"}},
	} {
		if got := mavenrcFilesOf(tc.script); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// When the Maven home of the build is known (mvn -v, or --command naming
// its bin/mvn), the system rc files are those its bin/mvn sources, not
// those of the mvn on PATH: a wrapper's distribution reads Maven's own
// (#44).
func TestMavenrcOfMavenHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Unix mvn script")
	}
	clearProxyEnv(t)
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(script string) []string {
		if script == "" {
			return nil // no mvn on PATH
		}
		return mavenrcFilesOf(script)
	}
	home, etc, mvnHome := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	rc := filepath.Join(etc, "mavenrc")
	writeFiles(t, etc, map[string]string{"mavenrc": "MAVEN_OPTS=\"-Dhttp.proxyHost=sys.example -Dhttp.proxyPort=3128\"\nif\tfalse; then\n MAVEN_OPTS=x\nfi\n"})
	writeFiles(t, mvnHome, map[string]string{"bin/mvn": "#!/bin/sh\nif [ -f " + rc + " ] ; then\n  . " + rc + "\nfi\n", "conf/settings.xml": "<settings/>"})
	u, _ := url.Parse("http://repo.example/m2/")
	for _, tc := range []struct {
		name, mavenHome, want string
		warnings              int
	}{
		{"the build's Maven home", mvnHome, "sys.example:3128", 1},
		{"not known", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.8.8", ProjectDir: t.TempDir(), Build: &model.BuildConfig{MavenHome: tc.mavenHome}})
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.route(u, "corp")
			got := ""
			if err == nil && r.http != nil {
				got = r.http.proxy.Host
			}
			if got != tc.want || len(s.warnings) != tc.warnings {
				t.Errorf("proxy %q, warnings %q; want %q", got, s.warnings, tc.want)
			}
		})
	}
}

// A JAR-based Maven wrapper's mvnw sources the rc files itself and passes
// MAVEN_CONFIG, not MAVEN_ARGS, to Maven: jvmup reads MAVEN_CONFIG from
// them, names it in its warnings, and takes the system files from that
// mvnw (maven-wrapper 3.3.2) (#54).
func TestMavenrcOfJARWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Unix mvnw script")
	}
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	var scripts []string
	mavenrcSystemFiles = func(script string) []string {
		scripts = append(scripts, script)
		return nil
	}
	dir, home := t.TempDir(), t.TempDir()
	mvnw := filepath.Join(dir, "mvnw")
	writeFiles(t, dir, map[string]string{"mvnw": "#!/bin/sh\nexec java org.apache.maven.wrapper.MavenWrapperMain $MAVEN_CONFIG \"$@\"\n"})
	writeFiles(t, home, map[string]string{".mavenrc": "MAVEN_CONFIG=\"-s rc.xml\"\nMAVEN_ARGS=\"-s args.xml\"\n"})
	vars := map[string]string{"HOME": home}
	base := env(vars)
	env := mavenEnv{getenv: base, base: base, goos: "linux", lookPath: func(string) (string, error) { return "", errors.New("not found") }}.forBuild(dir, MavenLauncher{})
	f := mavenSettingsFiles(true, dir, home, env)
	if f.user != filepath.Join(dir, "rc.xml") || f.userFrom != "MAVEN_CONFIG" {
		t.Errorf("user %q from %q", f.user, f.userFrom)
	}
	if len(scripts) == 0 || scripts[0] != mvnw {
		t.Errorf("system rc files of %q, want %q", scripts, mvnw)
	}
	if rc := readMavenrcOf(lookupEnv(vars), "linux", mvnw); !rc.config || !rc.mentions("export MAVEN_CONFIG") || rc.mentions("export MAVEN_ARGS") {
		t.Errorf("the JAR wrapper's rc files: %+v", rc)
	}
	if rc := readMavenrcOf(lookupEnv(vars), "linux", wrapperLauncher); rc.config || rc.mentions("export MAVEN_CONFIG") || !rc.mentions("export MAVEN_ARGS") {
		t.Errorf("bin/mvn's rc files: %+v", rc)
	}
	rc := mavenrc{config: true}
	if rc.warn("f", 3); len(rc.warnings) != 1 || !strings.Contains(rc.warnings[0], "sets MAVEN_OPTS, MAVEN_CONFIG, MAVEN_DEBUG_OPTS, JAVA_HOME or MAVEN_BASEDIR") {
		t.Errorf("warnings %q", rc.warnings)
	}
}

// On Windows the JAR-based wrapper's mvnw.cmd calls mavenrc_pre.bat and
// mavenrc_pre.cmd too, and passes the MAVEN_CONFIG they set (maven-wrapper
// 3.3.2, source); --command mvnw is the wrapper found on PATH (#54).
func TestJARWrapperRCAndCommand(t *testing.T) {
	const jar = "@REM\r\nset WRAPPER_LAUNCHER=org.apache.maven.wrapper.MavenWrapperMain\r\n"
	notFound := func(string) (string, error) { return "", errors.New("not found") }
	t.Run("mavenrc_pre.cmd", func(t *testing.T) {
		dir, profile := t.TempDir(), t.TempDir()
		writeFiles(t, dir, map[string]string{"mvnw.cmd": jar})
		writeFiles(t, profile, map[string]string{"mavenrc_pre.cmd": "set \"MAVEN_CONFIG=-s ci.xml\"\r\n"})
		base := func(k string) string { return map[string]string{"USERPROFILE": profile}[k] }
		env := mavenEnv{getenv: base, base: base, goos: "windows", lookPath: notFound}.forBuild(dir, MavenLauncher{})
		if f := mavenSettingsFiles(true, dir, t.TempDir(), env); f.user != filepath.Join(dir, "ci.xml") || f.userFrom != "MAVEN_CONFIG" {
			t.Errorf("user %q from %q", f.user, f.userFrom)
		}
	})
	t.Run("--command mvnw on PATH", func(t *testing.T) {
		dir, bin := t.TempDir(), t.TempDir()
		writeFiles(t, bin, map[string]string{"mvnw": jar})
		getenv := func(k string) string {
			return map[string]string{"MAVEN_CONFIG": "-s ci.xml", "MAVEN_ARGS": "-s args.xml"}[k]
		}
		onPath := func(string) (string, error) { return filepath.Join(bin, "mvnw"), nil }
		for _, tc := range []struct {
			lookPath func(string) (string, error)
			want     string
		}{{onPath, "MAVEN_CONFIG"}, {notFound, "MAVEN_ARGS"}} {
			env := mavenEnv{getenv: getenv, goos: "linux", lookPath: tc.lookPath}.forBuild(dir, MavenLauncher{Command: "mvnw"})
			if f := mavenSettingsFiles(true, dir, t.TempDir(), env); f.userFrom != tc.want {
				t.Errorf("user %q from %q, want from %q", f.user, f.userFrom, tc.want)
			}
		}
	})
}

// MAVEN_BASEDIR set in ~/.mavenrc names the folder whose .mvn Maven 3
// reads, over the process environment's (#155).
func TestMavenrcBaseDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc is read on Unix")
	}
	old := mavenrcSystemFiles
	t.Cleanup(func() { mavenrcSystemFiles = old })
	mavenrcSystemFiles = func(string) []string { return nil }
	dir, home, fromRC, fromEnv := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".mavenrc": "MAVEN_BASEDIR=" + fromRC + "\n"})
	base := func(k string) string { return map[string]string{"HOME": home, "MAVEN_BASEDIR": fromEnv}[k] }
	env := mavenEnv{getenv: base, base: base, goos: "linux", lookPath: func(string) (string, error) { return "", errors.New("not found") }}.forBuild(dir, MavenLauncher{})
	env.version = "3.9.16"
	if got := env.baseDir(dir); got != fromRC {
		t.Errorf("got %q, want %q", got, fromRC)
	}
}
