package metadata

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// useLauncherRC gives a test a system file of Ant's launcher of its own.
func useLauncherRC(t *testing.T) {
	t.Helper()
	conf := antSystemConf
	antSystemConf = filepath.Join(t.TempDir(), "ant.conf")
	t.Cleanup(func() { antSystemConf = conf })
}

// Ant's bin/ant sources /etc/ant.conf (when ANT_HOME is not set or is
// /usr/share/ant), ~/.ant/ant.conf and then ~/.antrc, which may set
// ANT_OPTS; Groovy's startGroovy sources ~/.groovy/startup, which may set
// JAVA_OPTS (checked with Ant 1.10.15 and Groovy 6.0.1 through a logging
// proxy) (#142).
func TestLauncherRCUnix(t *testing.T) {
	useLauncherRC(t)
	home := t.TempDir()
	vars := map[string]string{"HOME": home, "ANT_OPTS": "-Xmx1g"}
	getenv := env(vars)
	writeFiles(t, filepath.Dir(antSystemConf), map[string]string{"ant.conf": `ANT_OPTS="$ANT_OPTS -Dhttp.proxyHost=etc.example"` + "\n"})
	if got := launcherOptsValue("ant", getenv, "linux"); got != "-Xmx1g -Dhttp.proxyHost=etc.example" {
		t.Errorf("/etc/ant.conf: %q", got)
	}
	writeFiles(t, home, map[string]string{
		".ant/ant.conf": "ANT_OPTS=\"$ANT_OPTS -Dhttp.proxyPort=1\"\n",
		".antrc":        "# comment\nexport ANT_OPTS=\"$ANT_OPTS -Dhttp.proxyPort=2\"\n",
	})
	if got := launcherOptsValue("ant", getenv, "linux"); got != "-Xmx1g -Dhttp.proxyHost=etc.example -Dhttp.proxyPort=1 -Dhttp.proxyPort=2" {
		t.Errorf("~/.antrc after ~/.ant/ant.conf: %q", got)
	}
	p := jvmProxyProperties("ant", "", home, getenv)
	if runtime.GOOS != "windows" && (p["http.proxyPort"].value != "2" || p["http.proxyHost"].value != "etc.example" || p["http.proxyPort"].source != "ANT_OPTS") {
		t.Errorf("Ant's proxy properties: %v", p)
	}
	// /etc/ant.conf only without an ANT_HOME of its own.
	vars["ANT_HOME"] = "/opt/ant"
	if got := launcherOptsValue("ant", getenv, "linux"); strings.Contains(got, "etc.example") {
		t.Errorf("ANT_HOME set: %q", got)
	}
	vars["ANT_HOME"] = "/usr/share/ant"
	if got := launcherOptsValue("ant", getenv, "linux"); !strings.Contains(got, "etc.example") {
		t.Errorf("ANT_HOME /usr/share/ant: %q", got)
	}
	// Groovy reads ~/.groovy/startup, Ant does not, and neither reads the
	// other's files.
	vars["JAVA_OPTS"] = "-Xss1m"
	writeFiles(t, home, map[string]string{".groovy/startup": "JAVA_OPTS=\"$JAVA_OPTS -Dhttp.proxyHost=groovy.example\"\n"})
	if got := launcherOptsValue("grape", getenv, "linux"); got != "-Xss1m -Dhttp.proxyHost=groovy.example" {
		t.Errorf("~/.groovy/startup: %q", got)
	}
	if got := readLauncherRC("ant", getenv, "linux").vars["JAVA_OPTS"]; got != "" {
		t.Errorf("Ant took JAVA_OPTS from ~/.groovy/startup: %q", got)
	}
	// What jvmup cannot read gets a warning naming the file.
	writeFiles(t, home, map[string]string{".antrc": "if [ -n \"$CORP\" ]; then\n  ANT_OPTS=\"-Dhttp.proxyHost=corp.example\"\nfi\n"})
	rc := readLauncherRC("ant", getenv, "linux")
	if len(rc.warnings) != 1 || !strings.Contains(rc.warnings[0], "~/.antrc line 2") || !strings.Contains(rc.warnings[0], "from Ant's") {
		t.Errorf("warnings %q", rc.warnings)
	}
	writeFiles(t, home, map[string]string{".groovy/startup": "eval \"$CORP_OPTS\"\n"})
	rc = readLauncherRC("grape", getenv, "linux")
	if len(rc.warnings) != 1 || !strings.Contains(rc.warnings[0], "cannot tell what ~/.groovy/startup line 1") || !strings.Contains(rc.warnings[0], "from Groovy's") {
		t.Errorf("warnings %q", rc.warnings)
	}
}

// The launchers' rc files may set the JVM's own variables too: java sees
// them when the shell file exports them, or they were in the environment
// already; a batch file's set always reaches it (checked with Ant 1.10.15
// through a logging proxy: an exported _JAVA_OPTIONS in ~/.antrc is used)
// (#142).
func TestLauncherRCJavaVariables(t *testing.T) {
	useLauncherRC(t)
	home := t.TempDir()
	vars := map[string]string{"HOME": home, "USERPROFILE": home}
	getenv := env(vars)
	writeFiles(t, home, map[string]string{
		".antrc":          "export _JAVA_OPTIONS=-Dhttp.proxyHost=java.example\nJDK_JAVA_OPTIONS=-Dhttp.proxyPort=1\nJAVA_TOOL_OPTIONS=-Dhttp.proxyPort=2\nexport JAVA_TOOL_OPTIONS\n",
		".groovy/startup": "JDK_JAVA_OPTIONS=-Dhttp.proxyHost=groovy.example; export JDK_JAVA_OPTIONS\n",
		"antrc_pre.bat":   "set JDK_JAVA_OPTIONS=-Dhttp.proxyHost=bat.example\r\n",
	})
	e := launcherEnv("ant", getenv, "linux")
	if got := e("_JAVA_OPTIONS"); got != "-Dhttp.proxyHost=java.example" {
		t.Errorf("exported _JAVA_OPTIONS: %q", got)
	}
	if got := e("JDK_JAVA_OPTIONS"); got != "" {
		t.Errorf("JDK_JAVA_OPTIONS not exported: %q", got)
	}
	if got := e("JAVA_TOOL_OPTIONS"); got != "-Dhttp.proxyPort=2" {
		t.Errorf("JAVA_TOOL_OPTIONS exported later: %q", got)
	}
	// Already in the environment, the assignment reaches java.
	vars["JDK_JAVA_OPTIONS"] = "-Dx=1"
	if got := launcherEnv("ant", getenv, "linux")("JDK_JAVA_OPTIONS"); got != "-Dhttp.proxyPort=1" {
		t.Errorf("JDK_JAVA_OPTIONS of the environment: %q", got)
	}
	delete(vars, "JDK_JAVA_OPTIONS")
	if got := launcherEnv("grape", getenv, "linux")("JDK_JAVA_OPTIONS"); got != "-Dhttp.proxyHost=groovy.example" {
		t.Errorf("Groovy's JDK_JAVA_OPTIONS: %q", got)
	}
	if got := launcherEnv("ant", getenv, "windows")("JDK_JAVA_OPTIONS"); got != "-Dhttp.proxyHost=bat.example" {
		t.Errorf("antrc_pre.bat's JDK_JAVA_OPTIONS: %q", got)
	}
	if runtime.GOOS != "windows" {
		p := jvmProxyProperties("ant", "", home, getenv)
		if p["http.proxyHost"].value != "java.example" || p["http.proxyHost"].source != "_JAVA_OPTIONS" || p["http.proxyPort"].value != "2" {
			t.Errorf("Ant's proxy properties: %v", p)
		}
	}
	// A line jvmup cannot read that names one of them gets a warning.
	writeFiles(t, home, map[string]string{".antrc": "[ -n \"$CORP\" ] && export _JAVA_OPTIONS=-Dhttp.proxyHost=corp.example\n"})
	if rc := readLauncherRC("ant", getenv, "linux"); len(rc.warnings) != 1 || !strings.Contains(rc.warnings[0], "~/.antrc line 1") {
		t.Errorf("warnings %q", rc.warnings)
	}
}

// ant.bat calls antrc_pre.bat in %HOME%, %HOMEDRIVE%%HOMEPATH% and
// %USERPROFILE%, each folder once; startGroovy.bat calls preinit.bat,
// init.bat and postinit.bat in %USERPROFILE%\.groovy (from the scripts of
// Ant 1.10.15 and Groovy 6.0.1) (#142).
func TestLauncherRCWindows(t *testing.T) {
	useLauncherRC(t)
	home, profile := t.TempDir(), t.TempDir()
	drive, path := filepath.Dir(profile), filepath.Base(profile)
	vars := map[string]string{"HOME": home, "HOMEDRIVE": drive, "HOMEPATH": string(filepath.Separator) + path, "USERPROFILE": profile}
	getenv := env(vars)
	writeFiles(t, home, map[string]string{"antrc_pre.bat": "@echo off\r\nset ANT_OPTS=-Dhttp.proxyHost=home.example\r\n"})
	writeFiles(t, profile, map[string]string{
		"antrc_pre.bat":       "set ANT_OPTS=%ANT_OPTS% -Dhttp.proxyPort=1\r\n",
		".groovy/preinit.bat": "set JAVA_OPTS=-Dhttp.proxyHost=pre.example\r\n",
		".groovy/init.bat":    "set JAVA_OPTS=%JAVA_OPTS% -Dhttp.proxyPort=2\r\n",
	})
	// %HOMEDRIVE%%HOMEPATH% names the profile too: its file runs once.
	if got := launcherOptsValue("ant", getenv, "windows"); got != "-Dhttp.proxyHost=home.example -Dhttp.proxyPort=1" {
		t.Errorf("antrc_pre.bat: %q", got)
	}
	if got := launcherOptsValue("grape", getenv, "windows"); got != "-Dhttp.proxyHost=pre.example -Dhttp.proxyPort=2" {
		t.Errorf("Groovy's init files: %q", got)
	}
	// The Unix files are not read there.
	writeFiles(t, home, map[string]string{".antrc": "ANT_OPTS=-Dunix=1\n"})
	if got := launcherOptsValue("ant", getenv, "windows"); strings.Contains(got, "unix") {
		t.Errorf("~/.antrc on Windows: %q", got)
	}
}

// The java launcher on Windows splits its command line, where ant.bat and
// startGroovy.bat put ANT_OPTS and JAVA_OPTS, as cmdtoargs.c (JDK 21) does
// (#142).
func TestWindowsArgs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"  -Da=1\t-Db=2  ", []string{"-Da=1", "-Db=2"}},
		{`-Da="x y" "-Db=x y"`, []string{"-Da=x y", "-Db=x y"}},
		// Single quotes are plain characters.
		{`'-Da=x' y`, []string{"'-Da=x'", "y"}},
		// Backslashes are literal except before a double quote.
		{`-Dd=C:\tmp\ -Dh=p`, []string{`-Dd=C:\tmp\`, "-Dh=p"}},
		{`-Da=\"x\" -Db="a\\" c`, []string{`-Da="x"`, `-Db=a\`, "c"}},
		{`-Da=x\\\"y`, []string{`-Da=x\"y`}},
		// A doubled quote inside quotes is a literal one.
		{`"-Da=x""y"`, []string{`-Da=x"y`}},
		{`"" -Da`, []string{"", "-Da"}},
		{`-Da=x\`, []string{`-Da=x\`}},
	} {
		if got := windowsArgs(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("windowsArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got, want := groovyOptsWords(`"-Da=x y"`, "windows"), []string{"-Da=x y"}; !slices.Equal(got, want) {
		t.Errorf("Groovy on Windows: %q", got)
	}
	if got, want := groovyOptsWords(`"-Da=x y"`, "linux"), []string{`"-Da=x`, `y"`}; !slices.Equal(got, want) {
		t.Errorf("Groovy on Unix: %q", got)
	}
}

// What an rc file sets that jvmup cannot read is a warning of the build's
// lookups: Ant's files for an Ant build, Groovy's for a scripts build.
func TestLauncherRCWarnings(t *testing.T) {
	useLauncherRC(t)
	clearProxyEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOMEDRIVE", "")
	t.Setenv("HOMEPATH", "")
	writeFiles(t, home, map[string]string{
		".antrc":              "eval \"$CORP\"\n",
		"antrc_pre.bat":       "call corp.bat\r\n",
		".groovy/startup":     "eval \"$CORP\"\n",
		".groovy/preinit.bat": "call corp.bat\r\n",
	})
	for tool, file := range map[string]string{"ant": "antrc", "scripts": "groovy"} {
		w := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool}).Warnings()
		if !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "jvmup cannot tell what") && strings.Contains(s, file) }) {
			t.Errorf("%s: warnings %q, want one for its rc file", tool, w)
		}
	}
	if w := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven"}).Warnings(); slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "antrc") || strings.Contains(s, "groovy") }) {
		t.Errorf("maven: warnings %q", w)
	}
}
