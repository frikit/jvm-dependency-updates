package metadata

import (
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
			want: map[string]string{"OTHER": "1"}, warnings: []string{"~/.mavenrc line 2 sets MAVEN_OPTS"}},
		{name: "command substitution is skipped with a warning", user: "MAVEN_OPTS=\"$(cat /etc/opts)\"\nMAVEN_OPTS=`x`",
			want: map[string]string{}, warnings: []string{"~/.mavenrc line 1 sets", "~/.mavenrc line 2 sets"}},
		{name: "other commands are skipped quietly", user: "echo hi\numask 022\nsource ~/.other\n. ~/.x", want: map[string]string{}},
		{name: "source naming MAVEN_OPTS warns", user: ". ~/MAVEN_OPTS.sh", want: map[string]string{}, warnings: []string{"~/.mavenrc line 1"}},
		{name: "Windows: mavenrc_pre.bat then .cmd", goos: "windows", env: map[string]string{"MAVEN_OPTS": "-Da=1"},
			bat: "@echo off\r\nrem proxy\r\nset MAVEN_OPTS=%MAVEN_OPTS% -Db=2\r\n", cmd: "@set \"MAVEN_OPTS=%maven_opts% -Dc=3\"\r\nset /p X=?\r\n",
			want: map[string]string{"MAVEN_OPTS": "-Da=1 -Db=2 -Dc=3"}},
		{name: "Windows: other lines warn", goos: "windows", bat: "if defined CI set MAVEN_OPTS=-Dci=1", want: map[string]string{}, warnings: []string{`%USERPROFILE%\mavenrc_pre.bat line 1`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, sys := t.TempDir(), t.TempDir()
			old := mavenrcSystemFiles
			mavenrcSystemFiles = []string{filepath.Join(sys, "missing"), filepath.Join(sys, "mavenrc")}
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
			rc := readMavenrc(env(vars), goos)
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
			get := mavenrcGetenv(env(vars), goos)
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

// A proxy set in ~/.mavenrc carries the lookups of a Maven build, as it
// carries Maven's (#44).
func TestMavenrcProxy(t *testing.T) {
	clearProxyEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	writeFiles(t, home, map[string]string{".mavenrc": "export MAVEN_OPTS=\"-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128\"\nif true; then MAVEN_OPTS=x; fi\n"})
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
	if len(s.warnings) != 1 || !strings.Contains(s.warnings[0], "~/.mavenrc line 2") {
		t.Errorf("warnings %q", s.warnings)
	}
}
