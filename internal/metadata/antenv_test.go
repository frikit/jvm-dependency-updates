package metadata

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Ant's launcher sources /etc/ant.conf (only without ANT_HOME, or with
// /usr/share/ant), ~/.ant/ant.conf and ~/.antrc on Unix, and calls
// antrc_pre.bat in each home folder once on Windows; what they set for
// ANT_OPTS, ANT_ARGS, ANT_HOME and CLASSPATH is what Ant starts with
// (observed with Ant 1.10.15: ANT_OPTS in ~/.antrc, ANT_ARGS in
// ~/.ant/ant.conf) (#115).
func TestReadAntrc(t *testing.T) {
	writeFile := func(t *testing.T, path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	system := filepath.Join(dir, "etc", "ant.conf")
	old := antSystemConf
	antSystemConf = system
	t.Cleanup(func() { antSystemConf = old })
	writeFile(t, system, "ANT_OPTS=\"-Da=1\"\n")
	writeFile(t, filepath.Join(home, ".ant", "ant.conf"), "ANT_OPTS=\"$ANT_OPTS -Db=2\"\nOTHER=x\n")
	writeFile(t, filepath.Join(home, ".antrc"), "export ANT_ARGS='-lib extra'\n")
	for _, tc := range []struct {
		antHome, opts string
	}{
		// /etc/ant.conf replaces the environment's ANT_OPTS; ant.conf adds
		// to the value before it.
		{"", "-Da=1 -Db=2"},
		{"/usr/share/ant", "-Da=1 -Db=2"},
		{"/opt/ant", "-Dz=0 -Db=2"},
	} {
		env := map[string]string{"HOME": home, "ANT_HOME": tc.antHome, "ANT_OPTS": "-Dz=0", "OTHER": "env"}
		getenv, warnings := AntGetenv(func(n string) string { return env[n] }, "linux")
		if got := getenv("ANT_OPTS"); got != tc.opts {
			t.Errorf("ANT_HOME %q: ANT_OPTS %q, want %q", tc.antHome, got, tc.opts)
		}
		if got := getenv("ANT_ARGS"); got != "-lib extra" {
			t.Errorf("ANT_ARGS %q", got)
		}
		if got := getenv("OTHER"); got != "env" {
			t.Errorf("OTHER %q: only Ant's own variables come from the files", got)
		}
		if len(warnings) > 0 {
			t.Errorf("warnings %q", warnings)
		}
	}

	// A line jvmup cannot follow gets a warning naming it.
	writeFile(t, filepath.Join(home, ".antrc"), "if [ -d /x ]; then\n  ANT_OPTS=-Dc=3\nfi\n")
	_, warnings := AntGetenv(func(n string) string { return map[string]string{"HOME": home, "ANT_HOME": "/opt/ant"}[n] }, "linux")
	if len(warnings) != 1 || !strings.Contains(warnings[0], "~/.antrc line 2") || !strings.Contains(warnings[0], "Ant's") {
		t.Errorf("warnings %q", warnings)
	}

	// Windows: antrc_pre.bat in %HOME%, %HOMEDRIVE%%HOMEPATH% and
	// %USERPROFILE%, a folder named twice read once.
	profile := filepath.Join(dir, "profile")
	writeFile(t, filepath.Join(profile, "antrc_pre.bat"), "@echo off\r\nset ANT_OPTS=%ANT_OPTS% -Dc=3\r\nset \"CLASSPATH=C:\\lib\\x.jar\"\r\n")
	env := map[string]string{"USERPROFILE": profile, "HOMEDRIVE": filepath.Dir(profile), "HOMEPATH": string(filepath.Separator) + "profile", "ANT_OPTS": "-Dz=0"}
	if runtime.GOOS == "windows" {
		env["HOMEDRIVE"], env["HOMEPATH"] = filepath.VolumeName(profile), strings.TrimPrefix(profile, filepath.VolumeName(profile))
	}
	getenv, _ := AntGetenv(func(n string) string { return env[n] }, "windows")
	if got := getenv("ANT_OPTS"); got != "-Dz=0 -Dc=3" {
		t.Errorf("Windows ANT_OPTS %q", got)
	}
	if got := getenv("CLASSPATH"); got != `C:\lib\x.jar` {
		t.Errorf("Windows CLASSPATH %q", got)
	}
}

// The JVM's proxy and redirect properties take ANT_OPTS from Ant's rc
// files, and so do the build's system properties (#115).
func TestAntOptsFromAntrc(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"ANT_HOME": dir, "HOME": dir, "USERPROFILE": dir, "JAVA_TOOL_OPTIONS": "-Dt=1"}
	file, text := filepath.Join(dir, ".antrc"), "ANT_OPTS=\"-Dhttp.maxRedirects=3 -Dant.reuse.loader\"\n"
	if runtime.GOOS == "windows" {
		file, text = filepath.Join(dir, "antrc_pre.bat"), "set ANT_OPTS=-Dhttp.maxRedirects=3 -Dant.reuse.loader\r\n"
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	getenv := func(n string) string { return env[n] }
	if p := jvmProxyProperties("ant", "", dir, getenv)["http.maxRedirects"]; p.value != "3" || p.source != "ANT_OPTS" {
		t.Errorf("http.maxRedirects %+v", p)
	}
	props := AntSystemProperties(getenv)
	if v, ok := props["ant.reuse.loader"]; !ok || v != "" || props["t"] != "1" {
		t.Errorf("system properties %q", props)
	}
}
