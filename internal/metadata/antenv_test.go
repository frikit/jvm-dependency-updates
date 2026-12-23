package metadata

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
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

	// jvmup follows a sourced file only in Maven's rc files, whose scripts
	// it checked: here the line is one it cannot follow (#177).
	writeFile(t, filepath.Join(home, ".antrc"), ". ~/.more\n")
	writeFile(t, filepath.Join(home, ".more"), "ANT_OPTS=-Dmore=1\n")
	sourced, warnings := AntGetenv(func(n string) string { return map[string]string{"HOME": home, "ANT_HOME": "/opt/ant"}[n] }, "linux")
	if strings.Contains(sourced("ANT_OPTS"), "-Dmore=1") || len(warnings) != 1 || !strings.Contains(warnings[0], "~/.antrc line 1") {
		t.Errorf("ANT_OPTS %q, warnings %q", sourced("ANT_OPTS"), warnings)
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

// Groovy Grape's JVM starts with JAVA_OPTS, which ~/.groovy/startup may
// set: its proxies and http.maxRedirects hold for the repositories read
// through Ivy, not for the scripts tool's others (observed with Groovy
// 6.0.1) (#115).
func TestGrapeJavaOpts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("http_proxy", "")
	t.Setenv("JAVA_OPTS", "-Dhttp.proxyHost=grape-proxy.example -Dhttp.proxyPort=3128 -Dhttp.maxRedirects=3")
	u := &url.URL{Scheme: "http", Host: "repo.example", Path: "/m2/"}
	s, err := readSettings(Options{Tool: "scripts", HomeDir: home, ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.routeVia(u, model.Repository{Client: model.ClientIvy}); err != nil || r.http == nil || r.http.proxy.Host != "grape-proxy.example:3128" {
		t.Errorf("Grape's route %+v, %v", r, err)
	}
	if r, err := s.routeVia(u, model.Repository{}); err != nil || r.http != nil {
		t.Errorf("another script's route %+v, %v: JAVA_OPTS is Groovy's", r, err)
	}
	if s.jdkRedirects == nil || *s.jdkRedirects != 3 {
		t.Errorf("redirect limit %v", s.jdkRedirects)
	}
	if !strings.Contains(s.proxyHintFor(u, model.Repository{Client: model.ClientIvy}), "grape-proxy.example") {
		t.Errorf("hint %q", s.proxyHintFor(u, model.Repository{Client: model.ClientIvy}))
	}
	// JAVA_OPTS clears the proxy of JAVA_TOOL_OPTIONS for Grape.
	t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.proxyHost=tool-proxy.example -Dhttp.proxyPort=3128")
	t.Setenv("JAVA_OPTS", "-Dhttp.proxyHost=")
	s, err = readSettings(Options{Tool: "scripts", HomeDir: home, ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.routeVia(u, model.Repository{Client: model.ClientIvy}); r.http != nil {
		t.Errorf("Grape's route %+v: JAVA_OPTS cleared the proxy", r.http.proxy)
	}
	// JBang and Kotlin scripts take no proxy from the JVM's options (#142).
	if r, _ := s.routeVia(u, model.Repository{}); r.http != nil {
		t.Errorf("another script's route %+v", r.http.proxy)
	}
	t.Setenv("JAVA_OPTS", "")
	s, err = readSettings(Options{Tool: "scripts", HomeDir: home, ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.routeVia(u, model.Repository{Client: model.ClientIvy}); r.http == nil || r.http.proxy.Host != "tool-proxy.example:3128" {
		t.Errorf("Grape's route %+v without JAVA_OPTS", r)
	}
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.MkdirAll(filepath.Join(home, ".groovy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".groovy", "startup"), []byte("JAVA_OPTS=\"-Dhttp.maxRedirects=2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = readSettings(Options{Tool: "scripts", HomeDir: home, ProjectDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.routeVia(u, model.Repository{Client: model.ClientIvy}); r.http != nil {
		t.Errorf("route %+v: ~/.groovy/startup replaced JAVA_OPTS", r)
	}
	if *s.jdkRedirects != 2 {
		t.Errorf("redirect limit %d", *s.jdkRedirects)
	}
}

// Grape's SOCKS proxy and the direct route of another script's repository
// to the same host do not share connections: requests through a SOCKS
// proxy get a transport of their own per proxy (#115).
func TestSOCKSTransports(t *testing.T) {
	base := &http.Transport{}
	r := routing{c: &Client{}, t: base}
	a := &proxyDef{scheme: "socket", proxy: &url.URL{Host: "socks-a.example:1080"}}
	b := &proxyDef{scheme: "socket", proxy: &url.URL{Host: "socks-b.example:1080"}}
	if r.transport(route{}) != base {
		t.Error("a direct request has a transport of its own")
	}
	ta := r.transport(route{socks: a})
	if ta == base || r.transport(route{socks: a}) != ta || r.transport(route{socks: b}) == ta {
		t.Error("SOCKS transports are not one per proxy")
	}
}
