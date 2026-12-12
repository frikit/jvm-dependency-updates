package metadata

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func def(scheme, hostport, nonProxy string) proxyDef {
	return proxyDef{scheme: scheme, proxy: &url.URL{Scheme: "http", Host: hostport}, nonProxy: splitNonProxyHosts(nonProxy), source: hostport}
}

// The Maven cases were checked against Maven 3.10.3 with logging proxies.
func TestProxySelection(t *testing.T) {
	central, _ := url.Parse("https://repo.maven.apache.org/maven2/x")
	plain, _ := url.Parse("http://repo.example.com/x")
	cases := []struct {
		name         string
		defs         []proxyDef
		u            *url.URL
		httpForHTTPS bool
		want         string // proxy host:port, "" for direct
	}{
		{"maven: http proxy serves https", []proxyDef{def("http", "a:1", "")}, central, true, "a:1"},
		{"jvm: http.proxyHost does not serve https", []proxyDef{def("http", "a:1", "")}, central, false, ""},
		{"https proxy preferred over an earlier http one", []proxyDef{def("http", "a:1", ""), def("https", "b:2", "")}, central, true, "b:2"},
		{"nonProxyHosts skips only that proxy", []proxyDef{def("http", "a:1", "repo.maven.apache.org"), def("http", "b:2", "")}, central, true, "b:2"},
		{"wildcard nonProxyHosts", []proxyDef{def("http", "a:1", "*.apache.org|other")}, central, true, ""},
		{"a comma does not split nonProxyHosts", []proxyDef{def("https", "a:1", "foo,repo.maven.apache.org")}, central, true, "a:1"},
		{"http repository", []proxyDef{def("https", "b:2", ""), def("http", "a:1", "")}, plain, true, "a:1"},
		{"no proxies", nil, plain, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			if d := proxyFor(tc.defs, tc.u, tc.httpForHTTPS); d != nil {
				got = d.proxy.Host
			}
			if got != tc.want {
				t.Errorf("proxy %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNonProxyHost(t *testing.T) {
	for _, tc := range []struct {
		patterns, host string
		want           bool
	}{
		{"localhost|127.*|[::1]", "127.0.0.1", true},
		{"localhost|127.*|[::1]", "::1", true},
		{"LOCALHOST", "localhost", true},
		{"*.example.com", "repo.example.com", true},
		{"*.example.com", "example.org", false},
		{"10.*", "10.1.2.3", true},
		{"*internal*", "a.internal.b", true},
		{"repo*.example.com", "repo2.example.com", true},
		{"repo*.example.com", "repo2.example.org", false},
		{"a*b*c", "axxbyyc", true},
		{"a*b*c", "axxc", false},
		{"localhost|127.*|[::1]|0.0.0.0|[::0]", "0.0.0.0", true},
		{"*", "anything", true},
		{"|  |", "x", false},
		{"repo.example.com", "repo.example.com.evil", false},
	} {
		if got := nonProxyHost(splitNonProxyHosts(tc.patterns), tc.host); got != tc.want {
			t.Errorf("nonProxyHost(%q, %q) = %v", tc.patterns, tc.host, got)
		}
	}
}

func TestJVMArgs(t *testing.T) {
	got := jvmArgs(` -Xmx1g  -Dhttps.proxyHost=p.example.com "-Dhttp.nonProxyHosts=a|b c" '-Dx=y z'` + "\t-J-Dhttps.proxyPort=3128\n")
	want := []string{"-Xmx1g", "-Dhttps.proxyHost=p.example.com", "-Dhttp.nonProxyHosts=a|b c", "-Dx=y z", "-J-Dhttps.proxyPort=3128"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	props := map[string]jvmProperty{}
	addJVMProperties(props, append(got, "-D=nokey", "-Dflag", "-Dhttps.proxyHost=later"), "X")
	if props["https.proxyHost"].value != "later" || props["https.proxyPort"].value != "3128" || props["flag"].value != "" || props["https.proxyHost"].source != "X" {
		t.Errorf("props %v", props)
	}
	if _, ok := props[""]; ok {
		t.Error("empty name kept")
	}
}

func TestJVMProxyProperties(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{
		".jvmopts":          "# comment\n-Dhttps.proxyHost=jvmopts.example\n",
		".sbtopts":          "-J-Dhttps.proxyPort=1111\n",
		".mill-jvm-opts":    "-Dhttps.proxyHost=mill.example\n",
		"gradle.properties": "systemProp.https.proxyHost=project.example\nsystemProp.https.proxyPort=2222\norg.gradle.jvmargs=-Xmx1g\n",
	})
	writeFiles(t, home, map[string]string{".gradle/gradle.properties": "systemProp.https.proxyHost=userhome.example\n"})
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	get := func(tool, key string) jvmProperty { return jvmProxyProperties(tool, dir, home, getenv)[key] }

	if p := get("sbt", "https.proxyHost"); p.value != "jvmopts.example" || p.source != ".jvmopts" {
		t.Errorf("sbt .jvmopts: %v", p)
	}
	if p := get("sbt", "https.proxyPort"); p.value != "1111" {
		t.Errorf("sbt .sbtopts: %v", p)
	}
	env["SBT_OPTS"] = "-Dhttps.proxyHost=sbtopts.example"
	if p := get("sbt", "https.proxyHost"); p.value != "sbtopts.example" || p.source != "SBT_OPTS" {
		t.Errorf("SBT_OPTS wins: %v", p)
	}
	if p := get("mill", "https.proxyHost"); p.value != "mill.example" {
		t.Errorf("mill: %v", p)
	}
	if p := get("gradle", "https.proxyHost"); p.value != "userhome.example" || p.source != "Gradle user home gradle.properties" {
		t.Errorf("gradle user home wins: %v", p)
	}
	if p := get("gradle", "https.proxyPort"); p.value != "2222" {
		t.Errorf("gradle project: %v", p)
	}
	env["GRADLE_USER_HOME"] = t.TempDir()
	if p := get("gradle", "https.proxyHost"); p.value != "project.example" {
		t.Errorf("GRADLE_USER_HOME without properties: %v", p)
	}
	// JAVA_TOOL_OPTIONS reaches every JVM. (Maven's transport ignores JVM
	// proxy properties; jvmup uses its settings.xml proxies instead.)
	env["JAVA_TOOL_OPTIONS"] = "-Dhttps.proxyHost=tool.example"
	if p := get("bazel", "https.proxyHost"); p.value != "tool.example" || p.source != "JAVA_TOOL_OPTIONS" {
		t.Errorf("JAVA_TOOL_OPTIONS: %v", p)
	}
	if p := jvmProxyProperties("sbt", "", "", getenv)["https.proxyHost"]; p.value != "sbtopts.example" {
		t.Errorf("no project dir: %v", p)
	}
}

// org.gradle.jvmargs starts the build JVM, whose -D options Gradle's
// dependency resolution uses; the user home's replaces the project's as a
// whole, and systemProp.* is set after the JVM started.
func TestGradleJVMArgs(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	getenv := func(string) string { return "" }
	writeFiles(t, dir, map[string]string{"gradle.properties": "org.gradle.jvmargs=-Xmx1g -Dhttps.proxyHost=jvmargs.example -Dhttps.proxyPort=3128 \\\n  -Dhttp.nonProxyHosts=*.corp\n"})
	props := jvmProxyProperties("gradle", dir, home, getenv)
	if p := props["https.proxyHost"]; p.value != "jvmargs.example" || p.source != "org.gradle.jvmargs in the project's gradle.properties" {
		t.Errorf("project jvmargs: %v", p)
	}
	if props["https.proxyPort"].value != "3128" || props["http.nonProxyHosts"].value != "*.corp" {
		t.Errorf("continued line: %v", props)
	}
	writeFiles(t, home, map[string]string{".gradle/gradle.properties": "org.gradle.jvmargs=-Xmx2g -Dhttp.proxyHost=home.example\n"})
	props = jvmProxyProperties("gradle", dir, home, getenv)
	if _, ok := props["https.proxyHost"]; ok || props["http.proxyHost"].value != "home.example" {
		t.Errorf("user home jvmargs replace the project's: %v", props)
	}
	writeFiles(t, dir, map[string]string{"gradle.properties": "systemProp.http.proxyHost=system.example\n"})
	if p := jvmProxyProperties("gradle", dir, home, getenv)["http.proxyHost"]; p.value != "system.example" {
		t.Errorf("systemProp wins: %v", p)
	}
	if _, ok := jvmProxyProperties("sbt", dir, home, getenv)["http.proxyHost"]; ok {
		t.Error("gradle.properties read for sbt")
	}
}

// The sbt launcher reads one machine-wide sbtopts file before .sbtopts, and
// only without one its installation's conf/sbtopts.
func TestGlobalSbtopts(t *testing.T) {
	home, etc, sbtHome := t.TempDir(), t.TempDir(), t.TempDir()
	saved, savedLook := etcSbtopts, lookPath
	t.Cleanup(func() { etcSbtopts, lookPath = saved, savedLook })
	etcSbtopts = []string{filepath.Join(etc, "missing"), filepath.Join(etc, "sbtopts")}
	lookPath = func(name string) (string, error) { return filepath.Join(sbtHome, "bin", name), nil }
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	dist := filepath.Join(sbtHome, "conf", "sbtopts")
	writeFiles(t, sbtHome, map[string]string{"conf/sbtopts": "-Dhttps.proxyHost=dist.example # the default\n", "conf/sbtconfig.txt": "-Dhttps.proxyHost=bat.example\n"})
	check := func(goos string, want ...string) {
		t.Helper()
		if got := globalSbtopts(home, getenv, goos); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q, want %q", goos, got, want)
		}
	}
	check("linux", dist)
	check("windows", filepath.Join(sbtHome, "conf", "sbtconfig.txt"))
	writeFiles(t, etc, map[string]string{"sbtopts": "-Dhttps.proxyHost=etc.example\n"})
	check("linux", filepath.Join(etc, "sbtopts"))
	writeFiles(t, home, map[string]string{".config/sbt/sbtopts": "-Dhttps.proxyHost=config.example\n"})
	check("darwin", filepath.Join(home, ".config", "sbt", "sbtopts"))
	xdg := t.TempDir()
	env["XDG_CONFIG_HOME"] = xdg
	check("darwin", filepath.Join(etc, "sbtopts"))
	env["SBT_ETC_FILE"] = filepath.Join(etc, "missing")
	check("darwin", filepath.Join(etc, "sbtopts"))
	env["SBT_ETC_FILE"] = filepath.Join(home, ".config", "sbt", "sbtopts")
	check("darwin", env["SBT_ETC_FILE"])
	// SBT_HOME names the installation.
	home = t.TempDir()
	env = map[string]string{"SBT_HOME": t.TempDir()}
	etcSbtopts = nil
	check("linux")
	env["SBT_HOME"] = sbtHome
	check("linux", dist)

	// The file is read first, a # comment after white space dropped; the
	// project's files win over it.
	dir := t.TempDir()
	props := jvmProxyProperties("sbt", dir, home, getenv)
	wantHost, wantFile := "dist.example", dist
	if runtime.GOOS == "windows" {
		wantHost, wantFile = "bat.example", filepath.Join(sbtHome, "conf", "sbtconfig.txt")
	}
	if p := props["https.proxyHost"]; p.value != wantHost || p.source != wantFile {
		t.Errorf("global sbtopts: %v", p)
	}
	writeFiles(t, dir, map[string]string{".sbtopts": "-Dhttps.proxyHost=project.example\t# here\n"})
	if p := jvmProxyProperties("sbt", dir, home, getenv)["https.proxyHost"]; p.value != "project.example" {
		t.Errorf(".sbtopts wins: %v", p)
	}
}

func TestJVMProxies(t *testing.T) {
	props := map[string]jvmProperty{
		"https.proxyHost":     {"p.example.com", "SBT_OPTS"},
		"https.proxyUser":     {"u", "SBT_OPTS"},
		"https.proxyPassword": {"s3cret", "SBT_OPTS"},
		"http.proxyHost":      {"h.example.com", ".jvmopts"},
		"http.proxyPort":      {"3128", ".jvmopts"},
	}
	if defs := jvmProxies(props, "sbt"); defs[0].proxy.User != nil {
		t.Errorf("no auth outside Gradle: %s", defs[0].proxy)
	}
	defs := jvmProxies(props, "gradle")
	if len(defs) != 2 {
		t.Fatalf("defs %v", defs)
	}
	if d := defs[0]; d.scheme != "https" || d.proxy.String() != "http://u:s3cret@p.example.com:443" || d.source != "-Dhttps.proxyHost (SBT_OPTS)" {
		t.Errorf("https: %+v %s", d, d.proxy)
	}
	if d := defs[1]; d.scheme != "http" || d.proxy.String() != "http://h.example.com:3128" {
		t.Errorf("http: %s", d.proxy)
	}
	if !nonProxyHost(defs[0].nonProxy, "localhost") || nonProxyHost(defs[0].nonProxy, "repo.example.com") {
		t.Errorf("JDK default nonProxyHosts: %v", defs[0].nonProxy)
	}
	// Since JDK 11 the defaults are added to a non-empty http.nonProxyHosts.
	props["http.nonProxyHosts"] = jvmProperty{"*.corp", "x"}
	props["http.proxyPort"] = jvmProperty{"not a port", "x"}
	defs = jvmProxies(props, "gradle")
	if len(defs) != 1 || !nonProxyHost(defs[0].nonProxy, "localhost") || !nonProxyHost(defs[0].nonProxy, "a.corp") || nonProxyHost(defs[0].nonProxy, "b.example") {
		t.Errorf("explicit nonProxyHosts, bad port dropped: %v", defs)
	}
	props["http.nonProxyHosts"] = jvmProperty{"", "x"}
	if defs = jvmProxies(props, "gradle"); nonProxyHost(defs[0].nonProxy, "localhost") {
		t.Errorf("empty nonProxyHosts: %v", defs[0].nonProxy)
	}
	if defs := jvmProxies(map[string]jvmProperty{"https.proxyHost": {"", "x"}}, "gradle"); len(defs) != 0 {
		t.Errorf("empty host: %v", defs)
	}
}

// The fallbacks of the JDK's DefaultProxySelector (checked with its JDK 11,
// 17 and 21 sources): https.proxyHost, else proxyHost, else socksProxyHost.
func TestJVMProxyFallbacks(t *testing.T) {
	central, _ := url.Parse("https://repo.maven.apache.org/maven2/x")
	plain, _ := url.Parse("http://repo.example.com/x")
	local, _ := url.Parse("https://localhost:8443/x")
	for _, tc := range []struct {
		name       string
		props      map[string]string
		tool       string
		u          *url.URL
		want, from string // proxy URL and source; "" for direct
	}{
		{"https.proxyPort missing: proxyPort", map[string]string{"https.proxyHost": "a", "proxyPort": "81"}, "sbt", central, "http://a:81", "-Dhttps.proxyHost (X)"},
		{"legacy proxyHost serves https", map[string]string{"proxyHost": "legacy", "proxyPort": "3128"}, "sbt", central, "http://legacy:3128", "-DproxyHost (X)"},
		{"legacy proxyHost serves http", map[string]string{"proxyHost": "legacy"}, "sbt", plain, "http://legacy:80", "-DproxyHost (X)"},
		{"legacy proxyHost on https, port from https.proxyPort", map[string]string{"proxyHost": "legacy", "https.proxyPort": "8443"}, "gradle", central, "http://legacy:8443", "-DproxyHost (X)"},
		{"legacy proxy has no auth", map[string]string{"proxyHost": "legacy", "https.proxyUser": "u", "https.proxyPassword": "p"}, "gradle", central, "http://legacy:443", "-DproxyHost (X)"},
		{"scheme property wins over legacy", map[string]string{"proxyHost": "legacy", "https.proxyHost": "a"}, "sbt", central, "http://a:443", "-Dhttps.proxyHost (X)"},
		{"legacy wins over SOCKS", map[string]string{"proxyHost": "legacy", "socksProxyHost": "s"}, "sbt", central, "http://legacy:443", "-DproxyHost (X)"},
		{"SOCKS", map[string]string{"socksProxyHost": "s", "socksProxyPort": "1081"}, "sbt", central, "socks5://s:1081", "-DsocksProxyHost (X)"},
		{"SOCKS default port", map[string]string{"socksProxyHost": "s"}, "gradle", plain, "socks5://s:1080", "-DsocksProxyHost (X)"},
		{"SOCKS keeps localhost direct", map[string]string{"socksProxyHost": "s"}, "sbt", local, "", ""},
		// coursier's URLConnection goes direct only for hosts in both lists.
		{"sbt: http.nonProxyHosts alone keeps SOCKS", map[string]string{"socksProxyHost": "s", "http.nonProxyHosts": "*.apache.org"}, "sbt", central, "socks5://s:1080", "-DsocksProxyHost (X)"},
		{"sbt: socksNonProxyHosts alone keeps SOCKS", map[string]string{"socksProxyHost": "s", "socksNonProxyHosts": "*.apache.org"}, "sbt", central, "socks5://s:1080", "-DsocksProxyHost (X)"},
		{"sbt: both lists go direct", map[string]string{"socksProxyHost": "s", "http.nonProxyHosts": "*.apache.org", "socksNonProxyHosts": "repo.*"}, "sbt", central, "", ""},
		{"sbt: empty socksNonProxyHosts never goes direct", map[string]string{"socksProxyHost": "s", "socksNonProxyHosts": ""}, "sbt", local, "socks5://s:1080", "-DsocksProxyHost (X)"},
		{"Gradle: socksNonProxyHosts for SOCKS", map[string]string{"socksProxyHost": "s", "http.nonProxyHosts": "*.apache.org"}, "gradle", central, "socks5://s:1080", "-DsocksProxyHost (X)"},
		{"Gradle: socksNonProxyHosts", map[string]string{"socksProxyHost": "s", "socksNonProxyHosts": "*.apache.org"}, "gradle", central, "", ""},
		{"bad SOCKS port", map[string]string{"socksProxyHost": "s", "socksProxyPort": "x"}, "sbt", central, "", ""},
		{"blank host", map[string]string{"proxyHost": " "}, "sbt", central, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			props := map[string]jvmProperty{}
			for k, v := range tc.props {
				props[k] = jvmProperty{v, "X"}
			}
			got, from := "", ""
			if d := proxyFor(jvmProxies(props, tc.tool), tc.u, false); d != nil {
				got, from = d.proxy.String(), d.source
			}
			if got != tc.want || from != tc.from {
				t.Errorf("proxy %q from %q, want %q from %q", got, from, tc.want, tc.from)
			}
		})
	}
}

// The properties of the build tool's JVM replace those jvmup reads from
// files, and messages name that JVM; Maven keeps its settings.xml proxies.
func TestBuildProxyProperties(t *testing.T) {
	for _, k := range proxyEnvVars {
		t.Setenv(k, "")
	}
	dir, home := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{"gradle.properties": "systemProp.https.proxyHost=file.example\nsystemProp.https.proxyPort=1111\n"})
	u, _ := url.Parse("https://repo.maven.apache.org/maven2/x")
	for _, tc := range []struct {
		name, tool string
		build      *model.BuildConfig
		want       string
	}{
		{"files without an export", "gradle", nil, " (through proxy file.example:1111 from -Dhttps.proxyHost (the project's gradle.properties))"},
		{"exporter reported none", "gradle", &model.BuildConfig{ProxyProperties: model.JVMProperties{}}, ""},
		{"Gradle's JVM", "gradle", &model.BuildConfig{ProxyProperties: model.JVMProperties{
			"https.proxyHost": "jvm.example", "https.proxyPort": "2222", "https.proxyUser": "u", "https.proxyPassword": "pw-secret"}},
			" (through proxy jvm.example:2222 from -Dhttps.proxyHost (Gradle's JVM))"},
		{"sbt's JVM", "sbt", &model.BuildConfig{ProxyProperties: model.JVMProperties{"socksProxyHost": "socks.example"}},
			" (through proxy socks.example:1080 from -DsocksProxyHost (sbt's JVM))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := readSettings(Options{HomeDir: home, Tool: tc.tool, ProjectDir: dir, Build: tc.build})
			if err != nil {
				t.Fatal(err)
			}
			if got := s.proxyHint(u); got != tc.want || strings.Contains(got, "pw-secret") {
				t.Errorf("hint %q, want %q", got, tc.want)
			}
			if tc.name == "Gradle's JVM" {
				p, _ := s.proxy(&http.Request{URL: u})
				if p == nil || p.User.Username() != "u" {
					t.Errorf("proxy %v", p)
				}
			}
		})
	}
}

func TestMavenProxies(t *testing.T) {
	s := settings{Proxies: []mavenProxy{
		{ID: "off", Active: "false", Host: "off.example"},
		{ID: "env", Host: "${env.JVMUP_TEST_UNDEFINED_PROXY}", unresolved: "${env.JVMUP_TEST_UNDEFINED_PROXY}"},
		{ID: "enc", Host: "enc.example", Username: "u", Password: testSecretEncrypted},
		{ID: "noport", Host: "a.example"},
		{ID: "badport", Host: "b.example", Port: "x"},
		{ID: "full", Active: "TRUE", Protocol: "HTTPS", Host: "c.example", Port: "3128", Username: "u", Password: "p", NonProxyHosts: "*.corp|localhost"},
	}}
	s.decryptPasswords(&mavenMaster{file: filepath.Join(t.TempDir(), "settings-security.xml")})
	defs := s.mavenProxies()
	if len(defs) != 2 {
		t.Fatalf("defs %v", defs)
	}
	if d := defs[0]; d.scheme != "http" || d.proxy.Host != "a.example:8080" || d.source != "settings.xml proxy noport" {
		t.Errorf("defaults: %+v", d)
	}
	if d := defs[1]; d.scheme != "https" || d.proxy.String() != "http://u:p@c.example:3128" || !nonProxyHost(d.nonProxy, "x.corp") {
		t.Errorf("full: %+v", d)
	}
	notes := strings.Join(s.proxyNotes, "\n")
	if !strings.Contains(notes, "proxy env ignored: ${env.JVMUP_TEST_UNDEFINED_PROXY} is not defined") || !strings.Contains(notes, "proxy enc ignored: its password is encrypted") || strings.Contains(notes, "4BZF22") {
		t.Errorf("notes %q", notes)
	}
}

func TestProxyHint(t *testing.T) {
	u, _ := url.Parse("https://repo.example.com/x")
	s := settings{proxies: []proxyDef{def("https", "p.example:3128", "")}}
	s.proxies[0].proxy.User = url.UserPassword("u", "s3cret")
	s.proxies[0].source = "settings.xml proxy corp"
	if got := s.proxyHint(u); got != " (through proxy p.example:3128 from settings.xml proxy corp)" {
		t.Errorf("hint %q", got)
	}
	s = settings{proxyNotes: []string{"settings.xml proxy x ignored: why"}}
	if got := s.proxyHint(u); got != " (no proxy: settings.xml proxy x ignored: why)" {
		t.Errorf("notes hint %q", got)
	}
	if got := (&settings{}).proxyHint(u); got != "" {
		t.Errorf("none: %q", got)
	}
	// Go reads the environment's proxy once per process; this test only
	// checks that the environment branch never names a build proxy.
	s = settings{proxyEnv: true, proxies: []proxyDef{def("https", "p.example:3128", "")}}
	if got := s.proxyHint(u); strings.Contains(got, "p.example") {
		t.Errorf("env hint %q", got)
	}
	if !proxyFromEnvironment(func(k string) (string, bool) { return "http://x:1", k == "https_proxy" }) {
		t.Error("https_proxy set: want the environment")
	}
	if proxyFromEnvironment(func(k string) (string, bool) { return "", true }) {
		t.Error("empty variables: want the build's proxy")
	}
}

// proxyServer is an HTTP proxy for http:// repositories: it answers the
// absolute-URI requests it gets with metadata, and records them.
func proxyServer(t *testing.T, status int) (*httptest.Server, *[]string) {
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := ""
		if a := r.Header.Get("Proxy-Authorization"); a != "" {
			b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
			auth = " " + string(b)
		}
		seen = append(seen, r.Method+" "+r.URL.String()+auth)
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`))
	}))
	t.Cleanup(s.Close)
	return s, &seen
}

func clearProxyEnv(t *testing.T) {
	for _, k := range proxyEnvVars {
		t.Setenv(k, "")
	}
}

func TestClientUsesBuildProxy(t *testing.T) {
	clearProxyEnv(t)
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	t.Run("maven settings.xml proxy with credentials", func(t *testing.T) {
		p, seen := proxyServer(t, http.StatusOK)
		pu, _ := url.Parse(p.URL)
		home, dir := t.TempDir(), t.TempDir()
		writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>corp</id><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>pu</username><password>ps</password></proxy></proxies></settings>`})
		c := NewClient(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
		vs, err := c.Versions(context.Background(), repo, "g", "a")
		if err != nil || len(vs) != 2 {
			t.Fatalf("versions %v, %v", vs, err)
		}
		if want := []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml pu:ps"}; !reflect.DeepEqual(*seen, want) {
			t.Errorf("proxy saw %q", *seen)
		}
	})
	t.Run("gradle systemProp proxy rejects: 407 names it", func(t *testing.T) {
		p, seen := proxyServer(t, http.StatusProxyAuthRequired)
		pu, _ := url.Parse(p.URL)
		home, dir := t.TempDir(), t.TempDir()
		writeFiles(t, dir, map[string]string{"gradle.properties": "systemProp.http.proxyHost=" + pu.Hostname() + "\nsystemProp.http.proxyPort=" + pu.Port() + "\nsystemProp.http.nonProxyHosts=none\n"})
		t.Setenv("GRADLE_USER_HOME", t.TempDir())
		c := NewClient(Options{HomeDir: home, Tool: "gradle", ProjectDir: dir})
		_, err := c.Versions(context.Background(), repo, "g", "a")
		if err == nil || !strings.Contains(err.Error(), "HTTP 407 (through proxy "+pu.Host+" from -Dhttp.proxyHost (the project's gradle.properties))") {
			t.Errorf("error %v", err)
		}
		if len(*seen) == 0 {
			t.Error("proxy not used")
		}
	})
	t.Run("a dead proxy is named in the error", func(t *testing.T) {
		p, _ := proxyServer(t, http.StatusOK)
		addr := strings.TrimPrefix(p.URL, "http://")
		p.Close()
		home, dir := t.TempDir(), t.TempDir()
		writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>dead</id><host>` + strings.Split(addr, ":")[0] + `</host><port>` + strings.Split(addr, ":")[1] + `</port><password>never-shown</password><username>u</username></proxy></proxies></settings>`})
		c := NewClient(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
		_, err := c.Versions(context.Background(), repo, "g", "a")
		if err == nil || !strings.Contains(err.Error(), "(through proxy "+addr+" from settings.xml proxy dead)") || strings.Contains(err.Error(), "never-shown") {
			t.Errorf("error %v", err)
		}
	})
}
