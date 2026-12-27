package metadata

import (
	"cmp"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// The answers of maven-resolver's DefaultProxySelector (1.9 and 2.0).
func TestMavenNonProxyHosts(t *testing.T) {
	for _, tc := range []struct {
		patterns, host string
		want           bool
	}{
		{"localhost|127.*|[::1]", "127.0.0.1", true},
		{"localhost|127.*|[::1]", "::1", false},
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
		// Only the whole value is trimmed, and an entry is a regular expression.
		{"\n  repo.example.com  ", "repo.example.com", true},
		{"localhost | repo.example.com", "repo.example.com", false},
		{"localhost|\n  repo.example.com|\n  x", "repo.example.com", false},
		{"[r]epo.example.com", "repo.example.com", true},
	} {
		match, stops, unread := (&settings{}).mavenNonProxy(mavenProxy{NonProxyHosts: tc.patterns})
		if got := match != nil && match(tc.host); got != tc.want || stops != "" || unread != "" {
			t.Errorf("%q, %q: %v, %q, %q", tc.patterns, tc.host, got, stops, unread)
		}
	}
	// Maven stops at an entry that is no regular expression, and jvmup says
	// when it cannot read one. Neither shows the entry.
	s := &settings{tool: "maven", Proxies: []mavenProxy{{ID: "bad", Host: "p.example", NonProxyHosts: "localhost|(x"}, {ID: "java", Host: "q.example", NonProxyHosts: "localhost|(?=x)x"}}}
	defs := s.mavenProxies()
	if want := "Maven cannot read entry 2 of the nonProxyHosts of settings.xml proxy bad as a regular expression, so it stops"; len(defs) != 2 || defs[0].err != want || defs[0].bypasses("localhost") {
		t.Errorf("got %+v", defs)
	}
	if want := "entry 2 of the nonProxyHosts of settings.xml proxy java"; defs[1].unreadNonProxy != want || !defs[1].bypasses("localhost") || len(s.proxyNotes) != 1 || !strings.HasPrefix(s.proxyNotes[0], want) {
		t.Errorf("got %+v, notes %q", defs[1], s.proxyNotes)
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
	// sbt.bat takes SBT_OPTS only when .sbtopts gives no option ("if not
	// defined _SBT_OPTS if defined SBT_OPTS"), so that .jvmopts' host stays
	// next to this .sbtopts; without the file SBT_OPTS wins there too (from
	// the scripts of 1.9.7, 1.12.0 and 2.1.3) (#158).
	env["SBT_OPTS"] = "-Dhttps.proxyHost=sbtopts.example"
	want := jvmProperty{"sbtopts.example", "SBT_OPTS"}
	if runtime.GOOS == "windows" {
		want = jvmProperty{"jvmopts.example", ".jvmopts"}
	}
	if p := get("sbt", "https.proxyHost"); p != want {
		t.Errorf("SBT_OPTS with .sbtopts: %v, want %v", p, want)
	}
	if err := os.Remove(filepath.Join(dir, ".sbtopts")); err != nil {
		t.Fatal(err)
	}
	if p := get("sbt", "https.proxyHost"); p.value != "sbtopts.example" || p.source != "SBT_OPTS" {
		t.Errorf("SBT_OPTS wins: %v", p)
	}
	if p := get("mill", "https.proxyHost"); p.value != "mill.example" {
		t.Errorf("mill: %v", p)
	}
	// scala-cli applies .scala-jvmopts, JDK_JAVA_OPTIONS and JAVA_OPTS to
	// its own JVM (checked with scala-cli 1.19.0 and a logging proxy).
	writeFiles(t, dir, map[string]string{".scala-jvmopts": "-Dhttps.proxyHost=scala.example\n-Dhttps.proxyPort=3333\n"})
	if p := get("scala-cli", "https.proxyHost"); p.value != "scala.example" || p.source != ".scala-jvmopts" {
		t.Errorf("scala-cli .scala-jvmopts: %v", p)
	}
	env["JDK_JAVA_OPTIONS"] = "-Dhttps.proxyHost=jdk.example"
	if p := get("scala-cli", "https.proxyHost"); p.value != "jdk.example" {
		t.Errorf("scala-cli JDK_JAVA_OPTIONS: %v", p)
	}
	// JDK_JAVA_OPTIONS is applied after JAVA_OPTS (scala-cli 1.19.0,
	// through a logging proxy).
	env["JAVA_OPTS"] = "-Dhttps.proxyHost=opts.example"
	if p := get("scala-cli", "https.proxyHost"); p.value != "jdk.example" || get("scala-cli", "https.proxyPort").value != "3333" {
		t.Errorf("scala-cli JAVA_OPTS: %v", p)
	}
	delete(env, "JDK_JAVA_OPTIONS")
	delete(env, "JAVA_OPTS")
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
	// sbt's runner puts JAVA_TOOL_OPTIONS on java's command line after
	// SBT_OPTS (#142).
	if p := jvmProxyProperties("sbt", "", "", getenv)["https.proxyHost"]; p.value != "tool.example" || p.source != "JAVA_TOOL_OPTIONS" {
		t.Errorf("no project dir: %v", p)
	}
	// Pants runs coursier's native launcher with an empty environment;
	// bleep's native image does not read JAVA_TOOL_OPTIONS.
	for _, tool := range []string{"pants", "bleep"} {
		if p, ok := jvmProxyProperties(tool, dir, home, getenv)["https.proxyHost"]; ok {
			t.Errorf("%s: %v", tool, p)
		}
	}
	// rules_jvm_external: JDK_JAVA_OPTIONS, then COURSIER_OPTS split at
	// single spaces.
	env["JDK_JAVA_OPTIONS"] = "-Dhttps.proxyHost=jdk.example -Dhttps.proxyPort=1"
	env["COURSIER_OPTS"] = "-Dhttps.proxyHost=opts.example  -Xmx1g"
	if p := get("bazel", "https.proxyHost"); p.value != "opts.example" || p.source != "COURSIER_OPTS" || get("bazel", "https.proxyPort").value != "1" {
		t.Errorf("bazel COURSIER_OPTS: %v", p)
	}
	delete(env, "JDK_JAVA_OPTIONS")
	delete(env, "COURSIER_OPTS")
	// -Duser.name: Gradle takes it from JAVA_TOOL_OPTIONS only (its daemon
	// sets org.gradle.jvmargs' after the JVM started; checked with Gradle
	// 9.9.4 and a SOCKS4 proxy); the others from all their sources.
	env["JAVA_TOOL_OPTIONS"] = "-Duser.name=tool"
	env["GRADLE_OPTS"] = "-Duser.name=opts"
	writeFiles(t, dir, map[string]string{".mill-jvm-opts": "-Duser.name=mill\n"})
	if p := get("gradle", "user.name"); p.value != "tool" || p.source != "JAVA_TOOL_OPTIONS" {
		t.Errorf("gradle user.name: %v", p)
	}
	delete(env, "JAVA_TOOL_OPTIONS")
	if p, ok := jvmProxyProperties("gradle", dir, home, getenv)["user.name"]; ok {
		t.Errorf("gradle user.name from GRADLE_OPTS: %v", p)
	}
	if p := get("mill", "user.name"); p.value != "mill" {
		t.Errorf("mill user.name: %v", p)
	}
}

// Ant's JVM gets ANT_OPTS on its command line, after JDK_JAVA_OPTIONS and
// JAVA_TOOL_OPTIONS: the later wins (observed with Ant 1.10.15 and Ivy
// 2.5.3 on JDK 21, for http.maxRedirects and http.proxyHost) (#97).
func TestAntJVMProperties(t *testing.T) {
	env := map[string]string{
		"JAVA_TOOL_OPTIONS": "-Dhttp.maxRedirects=3 -Dhttp.proxyHost=tool.example",
		"JDK_JAVA_OPTIONS":  "-Dhttp.maxRedirects=4 -Dhttp.proxyPort=1",
		"ANT_OPTS":          `-Xmx1g -Dhttp.maxRedirects=25 -Dhttp.nonProxyHosts="a.example|b.example"`,
	}
	props := jvmProxyProperties("ant", t.TempDir(), t.TempDir(), func(k string) string { return env[k] })
	for k, want := range map[string]jvmProperty{
		"http.maxRedirects":  {"25", "ANT_OPTS"},
		"http.proxyHost":     {"tool.example", "JAVA_TOOL_OPTIONS"},
		"http.proxyPort":     {"1", "JDK_JAVA_OPTIONS"},
		"http.nonProxyHosts": {"a.example|b.example", "ANT_OPTS"},
	} {
		if props[k] != want {
			t.Errorf("%s: %v, want %v", k, props[k], want)
		}
	}
	if got := jdkRedirectLimit(props); got != 25 {
		t.Errorf("redirect limit %d", got)
	}
}

// The java launcher puts JDK_JAVA_OPTIONS between JAVA_TOOL_OPTIONS and its
// command line, and the JVM reads _JAVA_OPTIONS after the command line, so
// it wins (checked with JDK 21 and 25); Gradle sets org.gradle.jvmargs and
// systemProp.* once it runs, over all of them, and Maven .mvn/maven.config
// and MAVEN_ARGS (checked with Gradle 9.9.4 and Maven 3.10.3 through a
// logging proxy) (#142).
func TestJavaLauncherVariables(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	get := func(tool, key string) jvmProperty { return jvmProxyProperties(tool, dir, home, getenv)[key] }
	tools := []string{"sbt", "gradle", "mill", "ant", "grape"}
	env["JAVA_TOOL_OPTIONS"] = "-Dhttps.proxyHost=tool.example"
	env["JDK_JAVA_OPTIONS"] = "-Dhttps.proxyHost=jdk.example -Dhttps.proxyPort=1"
	for _, tool := range append(tools, "maven", "scripts") {
		got := get(tool, "https.proxyHost")
		if tool == "maven" {
			got = mavenJVMProperties(dir, mavenEnv{getenv: getenv})["https.proxyHost"]
		}
		if got.value != "jdk.example" || got.source != "JDK_JAVA_OPTIONS" {
			t.Errorf("%s: JDK_JAVA_OPTIONS over JAVA_TOOL_OPTIONS: %v", tool, got)
		}
	}
	// The tools' own options win over JDK_JAVA_OPTIONS, but for sbt,
	// whose runner (from 1.12.0) puts JAVA_TOOL_OPTIONS and
	// JDK_JAVA_OPTIONS on java's command line again after SBT_OPTS (from
	// the scripts) ...
	own := map[string]string{"sbt": "SBT_OPTS", "gradle": "GRADLE_OPTS", "mill": "JAVA_OPTS", "ant": "ANT_OPTS", "grape": "JAVA_OPTS", "maven": "MAVEN_OPTS"}
	for _, v := range own {
		env[v] = "-Dhttps.proxyHost=own.example"
	}
	for _, tool := range append(tools, "maven") {
		got := get(tool, "https.proxyHost")
		if tool == "maven" {
			got = mavenJVMProperties(dir, mavenEnv{getenv: getenv})["https.proxyHost"]
		}
		want := "own.example"
		if tool == "sbt" {
			want = "jdk.example"
		}
		if got.value != want {
			t.Errorf("%s: %s and JDK_JAVA_OPTIONS: %v, want %s", tool, own[tool], got, want)
		}
	}
	// ... and _JAVA_OPTIONS over them.
	env["_JAVA_OPTIONS"] = "-Dhttps.proxyHost=late.example"
	for _, tool := range append(tools, "maven", "scripts") {
		got := get(tool, "https.proxyHost")
		if tool == "maven" {
			got = mavenJVMProperties(dir, mavenEnv{getenv: getenv})["https.proxyHost"]
		}
		if got.value != "late.example" || got.source != "_JAVA_OPTIONS" {
			t.Errorf("%s: _JAVA_OPTIONS last: %v", tool, got)
		}
	}
	// Native images read none of them.
	for _, tool := range []string{"scala-cli", "pants", "bleep"} {
		if p := get(tool, "https.proxyHost"); p.source == "_JAVA_OPTIONS" {
			t.Errorf("%s: %v", tool, p)
		}
	}
	// Gradle's org.gradle.jvmargs and systemProp.* win over _JAVA_OPTIONS.
	writeFiles(t, dir, map[string]string{"gradle.properties": "org.gradle.jvmargs=-Dhttps.proxyHost=jvmargs.example -Dhttps.proxyPort=2\nsystemProp.https.proxyPort=3\n"})
	if p := get("gradle", "https.proxyHost"); p.value != "jvmargs.example" {
		t.Errorf("gradle org.gradle.jvmargs: %v", p)
	}
	if p := get("gradle", "https.proxyPort"); p.value != "3" {
		t.Errorf("gradle systemProp: %v", p)
	}
	// Maven's .mvn/maven.config wins over _JAVA_OPTIONS.
	writeFiles(t, dir, map[string]string{".mvn/maven.config": "-Dhttps.proxyHost=config.example\n"})
	if p := mavenJVMProperties(dir, mavenEnv{getenv: getenv})["https.proxyHost"]; p.value != "config.example" {
		t.Errorf("maven .mvn/maven.config: %v", p)
	}
	// Gradle's daemon starts with the user.name of the variables every
	// java launcher reads, not with GRADLE_OPTS'.
	env["GRADLE_OPTS"] = "-Duser.name=opts"
	for _, v := range []string{"JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"} {
		env[v] += " -Duser.name=" + v
		if p := get("gradle", "user.name"); p.value != v || p.source != v {
			t.Errorf("gradle user.name from %s: %v", v, p)
		}
	}
}

// Mill's launcher gives the JVM that resolves JDK_JAVA_OPTIONS and
// JAVA_OPTS through JDK_JAVA_OPTIONS, and .mill-jvm-opts on its command
// line; the JVM launcher adds its own system properties after them (checked
// with Mill 1.4.1's native launcher, Homebrew's JVM launcher and a logging
// proxy).
func TestMillJVMOptions(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	get := func(key string) jvmProperty { return jvmProxyProperties("mill", dir, home, getenv)[key] }

	env["JDK_JAVA_OPTIONS"] = "-Dhttps.proxyHost=jdk.example -Dhttps.proxyPort=1"
	if p := get("https.proxyHost"); p.value != "jdk.example" || p.source != "JDK_JAVA_OPTIONS" {
		t.Fatalf("JDK_JAVA_OPTIONS: %v", p)
	}
	env["JAVA_TOOL_OPTIONS"] = "-Dhttps.proxyHost=tool.example"
	if p := get("https.proxyHost"); p.value != "jdk.example" {
		t.Errorf("JDK_JAVA_OPTIONS wins over JAVA_TOOL_OPTIONS: %v", p)
	}
	env["JAVA_OPTS"] = "-Dhttps.proxyHost=opts.example"
	if p := get("https.proxyHost"); p.value != "opts.example" || get("https.proxyPort").value != "1" {
		t.Errorf("JAVA_OPTS wins over JDK_JAVA_OPTIONS: %v", p)
	}
	writeFiles(t, dir, map[string]string{".mill-jvm-opts": "-Dhttps.proxyHost=file.example\n-Djdk.http.auth.tunneling.disabledSchemes=Basic\n"})
	env["JDK_JAVA_OPTIONS"] = "-Djdk.http.auth.tunneling.disabledSchemes="
	// Without ./mill the launcher is a JVM: its properties win, but not jdk.*.
	if p := get("https.proxyHost"); p.value != "opts.example" || p.source != "JAVA_OPTS" {
		t.Errorf("JVM launcher: %v", p)
	}
	if p := get("jdk.http.auth.tunneling.disabledSchemes"); p.value != "Basic" {
		t.Errorf("JVM launcher keeps jdk.* of .mill-jvm-opts: %v", p)
	}
	writeFiles(t, dir, map[string]string{"mill": "#!/bin/sh\n", ".mill-version": "1.4.1\n"})
	want := "file.example"
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		want = "opts.example"
	}
	if p := get("https.proxyHost"); p.value != want {
		t.Errorf("native launcher on %s: %v, want %s", runtime.GOOS, p, want)
	}
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1-jvm\n"})
	if p := get("https.proxyHost"); p.value != "opts.example" {
		t.Errorf("-jvm version: %v", p)
	}
	env["MILL_VERSION"] = "1.4.1"
	if p := get("https.proxyHost"); p.value != want {
		t.Errorf("MILL_VERSION: %v", p)
	}
}

func TestPinnedMillVersion(t *testing.T) {
	for _, tc := range []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{".mill-version": "1.4.1-jvm\r\nx"}, "1.4.1-jvm"},
		{map[string]string{".config/mill-version": "1.3.1\n"}, "1.3.1"},
		{map[string]string{"build.mill.yaml": "extends: x\nmill-version: '1.4.1-jvm' # pinned\n"}, "1.4.1-jvm"},
		{map[string]string{"build.mill": "//| mill-version: \"1.4.1-jvm\"\npackage build\n"}, "1.4.1-jvm"},
		{map[string]string{"build.mill": "package build\n"}, ""},
	} {
		dir := t.TempDir()
		writeFiles(t, dir, tc.files)
		if got := pinnedMillVersion(dir); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.files, got, tc.want)
		}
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

	// The file is read, a # comment after white space dropped. The runner
	// reads .sbtopts before it, so the global file wins over .sbtopts, but
	// sbt.bat reads conf/sbtconfig.txt only without .sbtopts (#158).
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
	if runtime.GOOS == "windows" {
		wantHost = "project.example"
	}
	if p := jvmProxyProperties("sbt", dir, home, getenv)["https.proxyHost"]; p.value != wantHost {
		t.Errorf("with .sbtopts: %v, want %s", p, wantHost)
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
	if !defs[0].bypasses("localhost") || defs[0].bypasses("repo.example.com") {
		t.Errorf("JDK default nonProxyHosts: %v", defs[0].nonProxy)
	}
	// Since JDK 11 the defaults are added to a non-empty http.nonProxyHosts.
	// A port that is not a number is the default port, as in the JDK.
	props["http.nonProxyHosts"] = jvmProperty{"*.corp", "x"}
	props["http.proxyPort"] = jvmProperty{"not a port", "x"}
	defs = jvmProxies(props, "gradle")
	if len(defs) != 2 || !defs[0].bypasses("localhost") || !defs[0].bypasses("a.corp") || defs[0].bypasses("b.example") || defs[1].proxy.Host != "h.example.com:80" {
		t.Errorf("explicit nonProxyHosts, bad port: %v", defs)
	}
	props["http.nonProxyHosts"] = jvmProperty{"", "x"}
	if defs = jvmProxies(props, "gradle"); defs[0].bypasses("localhost") {
		t.Errorf("empty nonProxyHosts: %v", defs[0].nonProxy)
	}
	if defs := jvmProxies(map[string]jvmProperty{"https.proxyHost": {"", "x"}}, "gradle"); len(defs) != 0 {
		t.Errorf("empty host: %v", defs)
	}
}

// routeOf describes how a request to u goes with the JVM properties props
// under tool: "" for direct, the proxy URL, "<http> via <socks>" for an HTTP
// proxy reached through SOCKS, or "error: ..." when the JVM fails it.
func routeOf(props map[string]string, tool string, u *url.URL) string {
	p := map[string]jvmProperty{}
	for k, v := range props {
		p[k] = jvmProperty{v, "X"}
	}
	s := settings{proxies: jvmProxies(p, tool), socksForProxy: tool == "gradle"}
	r, err := s.route(u, "")
	switch {
	case err != nil:
		return "error: " + err.Error()
	case r.http != nil && r.socks != nil:
		return r.http.proxy.String() + " via " + r.socks.proxy.String()
	case r.http != nil:
		return r.http.proxy.String()
	case r.socks != nil:
		return r.socks.proxy.String()
	}
	return ""
}

// The fallbacks of the JDK's DefaultProxySelector (checked with its JDK 11,
// 17 and 21 sources and with a logging proxy): https.proxyHost, else
// proxyHost, else socksProxyHost; sockets go through socksProxyHost unless
// socksNonProxyHosts names the host.
func TestJVMProxyFallbacks(t *testing.T) {
	central, _ := url.Parse("https://repo.maven.apache.org/maven2/x")
	plain, _ := url.Parse("http://repo.example.com/x")
	local, _ := url.Parse("https://localhost:8443/x")
	for _, tc := range []struct {
		name  string
		props map[string]string
		tool  string
		u     *url.URL
		want  string
	}{
		{"https.proxyPort missing: proxyPort", map[string]string{"https.proxyHost": "a", "proxyPort": "81"}, "sbt", central, "http://a:81"},
		{"legacy proxyHost serves https", map[string]string{"proxyHost": "legacy", "proxyPort": "3128"}, "sbt", central, "http://legacy:3128"},
		{"legacy proxyHost serves http", map[string]string{"proxyHost": "legacy"}, "sbt", plain, "http://legacy:80"},
		{"legacy proxyHost on https, port from https.proxyPort", map[string]string{"proxyHost": "legacy", "https.proxyPort": "8443"}, "gradle", central, "http://legacy:8443"},
		{"legacy proxy has no auth", map[string]string{"proxyHost": "legacy", "https.proxyUser": "u", "https.proxyPassword": "p"}, "gradle", central, "http://legacy:443"},
		// Gradle scopes proxy credentials to the host and the port it reads
		// with Integer.parseInt, across schemes (checked with Gradle 9.9.4
		// through a logging proxy that asks for credentials).
		{"Gradle: decimal port", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "https.proxyUser": "u", "https.proxyPassword": "pw"}, "gradle", central, "http://u:pw@p:3128"},
		{"Gradle: hexadecimal port scopes the credentials to 443", map[string]string{"https.proxyHost": "p", "https.proxyPort": "0xC38", "https.proxyUser": "u", "https.proxyPassword": "pw"}, "gradle", central, "http://p:3128"},
		{"Gradle: # port", map[string]string{"https.proxyHost": "p", "https.proxyPort": "#C38", "https.proxyUser": "u"}, "gradle", central, "http://p:3128"},
		{"Gradle: octal port", map[string]string{"https.proxyHost": "p", "https.proxyPort": "06070", "https.proxyUser": "u"}, "gradle", central, "http://p:3128"},
		{"Gradle: hexadecimal 443 matches the default", map[string]string{"https.proxyHost": "p", "https.proxyPort": "0x1BB", "https.proxyUser": "u", "https.proxyPassword": "pw"}, "gradle", central, "http://u:pw@p:443"},
		{"Gradle: legacy proxyPort scopes to 443", map[string]string{"https.proxyHost": "p", "proxyPort": "3128", "https.proxyUser": "u"}, "gradle", central, "http://p:3128"},
		{"Gradle: trimmed user and port", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "https.proxyUser": " u ", "https.proxyPassword": " pw "}, "gradle", central, "http://u:pw@p:3128"},
		{"Gradle: http credentials at the same host and port", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "http.proxyHost": "P", "http.proxyPort": "3128", "http.proxyUser": "hu", "http.proxyPassword": "hpw"}, "gradle", central, "http://hu:hpw@p:3128"},
		{"Gradle: https credentials win at the same scope", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "https.proxyUser": "su", "http.proxyHost": "p", "http.proxyPort": "3128", "http.proxyUser": "hu"}, "gradle", plain, "http://su:@p:3128"},
		{"Gradle: legacy proxy at a scoped host and port", map[string]string{"proxyHost": "p", "proxyPort": "3128", "http.proxyHost": "q", "https.proxyHost": "p", "https.proxyPort": "3128", "https.proxyUser": "u"}, "gradle", plain, "http://q:3128"},
		{"Gradle: legacy proxy gets matching credentials", map[string]string{"proxyHost": "p", "proxyPort": "443", "https.proxyHost": "p", "https.proxyUser": "u", "https.proxyPassword": "pw"}, "gradle", plain, "http://u:pw@p:443"},
		{"scheme property wins over legacy", map[string]string{"proxyHost": "legacy", "https.proxyHost": "a"}, "sbt", central, "http://a:443"},
		{"legacy wins over SOCKS", map[string]string{"proxyHost": "legacy", "socksProxyHost": "s"}, "sbt", central, "http://legacy:443"},
		{"SOCKS", map[string]string{"socksProxyHost": "s", "socksProxyPort": "1081"}, "sbt", central, "socks5://s:1081"},
		{"SOCKS default port", map[string]string{"socksProxyHost": "s"}, "gradle", plain, "socks5://s:1080"},
		{"SOCKS keeps localhost direct", map[string]string{"socksProxyHost": "s"}, "sbt", local, ""},
		{"SOCKS4", map[string]string{"socksProxyHost": "s", "socksProxyVersion": "4"}, "sbt", central, "socks4://s:1080"},
		{"SOCKS4 in hexadecimal", map[string]string{"socksProxyHost": "s", "socksProxyVersion": "0x4"}, "gradle", central, "socks4://s:1080"},
		{"another socksProxyVersion is SOCKS5", map[string]string{"socksProxyHost": "s", "socksProxyVersion": "four"}, "sbt", central, "socks5://s:1080"},
		// coursier's URLConnection goes direct only for hosts in both lists.
		{"sbt: http.nonProxyHosts alone keeps SOCKS", map[string]string{"socksProxyHost": "s", "http.nonProxyHosts": "*.apache.org"}, "sbt", central, "socks5://s:1080"},
		{"sbt: socksNonProxyHosts alone keeps SOCKS", map[string]string{"socksProxyHost": "s", "socksNonProxyHosts": "*.apache.org"}, "sbt", central, "socks5://s:1080"},
		{"sbt: both lists go direct", map[string]string{"socksProxyHost": "s", "http.nonProxyHosts": "*.apache.org", "socksNonProxyHosts": "repo.*"}, "sbt", central, ""},
		{"sbt: empty socksNonProxyHosts never goes direct", map[string]string{"socksProxyHost": "s", "socksNonProxyHosts": ""}, "sbt", local, "socks5://s:1080"},
		{"Gradle: socksNonProxyHosts for SOCKS", map[string]string{"socksProxyHost": "s", "http.nonProxyHosts": "*.apache.org"}, "gradle", central, "socks5://s:1080"},
		{"Gradle: socksNonProxyHosts", map[string]string{"socksProxyHost": "s", "socksNonProxyHosts": "*.apache.org"}, "gradle", central, ""},
		{"bad SOCKS port is 1080, never proxyPort", map[string]string{"socksProxyHost": "s", "socksProxyPort": "x", "proxyPort": "9000"}, "sbt", central, "socks5://s:1080"},
		// The JVM keeps white space around a host, so it cannot resolve it
		// and the request fails (checked with JDK 21: UnknownHostException).
		{"blank host fails", map[string]string{"proxyHost": " "}, "sbt", central, "error: -DproxyHost (X) has white space in its host name, which the JVM keeps, so it cannot resolve the proxy and fails every request through it"},
		{"spaced host fails", map[string]string{"https.proxyHost": " a"}, "gradle", central, "error: -Dhttps.proxyHost (X) has white space in its host name, which the JVM keeps, so it cannot resolve the proxy and fails every request through it"},
		{"trailing new line fails", map[string]string{"https.proxyHost": "a\n"}, "mill", central, "error: -Dhttps.proxyHost (X) has white space in its host name, which the JVM keeps, so it cannot resolve the proxy and fails every request through it"},
		{"spaced SOCKS host fails", map[string]string{"socksProxyHost": "s "}, "gradle", central, "error: -DsocksProxyHost (X) has white space in its host name, which the JVM keeps, so it cannot resolve the proxy and fails every request through it"},
		{"empty host is not set", map[string]string{"https.proxyHost": "", "proxyHost": "legacy"}, "sbt", central, "http://legacy:443"},
		// -Duser.name is the SOCKS user (checked with JDK 21: SOCKS4 user
		// id and SOCKS5 user name); an HTTP proxy does not get it.
		// Basic proxy authentication: Gradle's Apache HttpClient ignores
		// the JDK's disabledSchemes (checked with Gradle 9.9.4 through a
		// logging proxy); coursier's URLConnection follows them.
		{"Gradle ignores tunneling.disabledSchemes", map[string]string{"https.proxyHost": "p", "https.proxyUser": "u", "https.proxyPassword": "pw", "jdk.http.auth.tunneling.disabledSchemes": "Basic"}, "gradle", central, "http://u:pw@p:443"},
		{"Mill: plain proxying sends Basic by default", map[string]string{"http.proxyHost": "p", "http.proxyUser": "u", "http.proxyPassword": "pw"}, "mill", plain, "http://u:pw@p:80"},
		{"Mill: proxying.disabledSchemes=Basic", map[string]string{"http.proxyHost": "p", "http.proxyUser": "u", "http.proxyPassword": "pw", "jdk.http.auth.proxying.disabledSchemes": "Basic"}, "mill", plain, "http://p:80"},
		{"-Duser.name is the SOCKS user", map[string]string{"socksProxyHost": "s", "user.name": "bob"}, "sbt", central, "socks5://bob@s:1080"},
		{"-Duser.name on a SOCKS4 socket proxy", map[string]string{"https.proxyHost": "p", "socksProxyHost": "s", "socksProxyVersion": "4", "user.name": "bob"}, "gradle", central, "http://p:443 via socks4://bob@s:1080"},
		{"empty -Duser.name", map[string]string{"socksProxyHost": "s", "user.name": ""}, "sbt", central, "socks5://@s:1080"},
		// An HTTP proxy and a SOCKS proxy together: hosts the HTTP proxy
		// skips go through SOCKS; Gradle also reaches the HTTP proxy
		// through it, coursier does not (checked with Gradle 9.9.4, sbt
		// 1.13.2 and a logging proxy).
		{"sbt: HTTP proxy direct", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "socksProxyHost": "s", "socksNonProxyHosts": ""}, "sbt", central, "http://p:3128"},
		{"Gradle: HTTP proxy through SOCKS", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "socksProxyHost": "s"}, "gradle", central, "http://p:3128 via socks5://s:1080"},
		{"Gradle: HTTP proxy in socksNonProxyHosts", map[string]string{"https.proxyHost": "p", "https.proxyPort": "3128", "socksProxyHost": "s", "socksNonProxyHosts": "p"}, "gradle", central, "http://p:3128"},
		{"sbt: bypassed host through SOCKS", map[string]string{"https.proxyHost": "p", "http.nonProxyHosts": "*.apache.org", "socksProxyHost": "s"}, "sbt", central, "socks5://s:1080"},
		{"Gradle: bypassed host through SOCKS4", map[string]string{"https.proxyHost": "p", "http.nonProxyHosts": "*.apache.org", "socksProxyHost": "s", "socksProxyVersion": "4"}, "gradle", central, "socks4://s:1080"},
		{"bypassed host in both lists goes direct", map[string]string{"https.proxyHost": "p", "http.nonProxyHosts": "*.apache.org", "socksProxyHost": "s", "socksNonProxyHosts": "*.apache.org"}, "sbt", central, ""},
		{"http repository with only https.proxyHost goes through SOCKS", map[string]string{"https.proxyHost": "p", "socksProxyHost": "s"}, "sbt", plain, "socks5://s:1080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := routeOf(tc.props, tc.tool, tc.u); got != tc.want {
				t.Errorf("route %q, want %q", got, tc.want)
			}
		})
	}
}

// Ports as the JDK reads them (Integer.decode, falling back to the other
// prefix and then the default; checked with JDK 21's ProxySelector).
func TestJVMProxyPorts(t *testing.T) {
	central, _ := url.Parse("https://repo.maven.apache.org/maven2/x")
	for _, tc := range []struct {
		props map[string]string
		want  string
	}{
		{map[string]string{"https.proxyPort": "abc"}, "http://p:443"},
		{map[string]string{"https.proxyPort": "abc", "proxyPort": "9000"}, "http://p:9000"},
		{map[string]string{"https.proxyPort": "0", "proxyPort": "9000"}, "http://p:9000"},
		{map[string]string{"https.proxyPort": "0x50"}, "http://p:80"},
		{map[string]string{"https.proxyPort": "010"}, "http://p:8"},
		{map[string]string{"https.proxyPort": "#51"}, "http://p:81"},
		{map[string]string{"https.proxyPort": "+81"}, "http://p:81"},
		{map[string]string{"https.proxyPort": " 3128"}, "http://p:443"},
		{map[string]string{"https.proxyPort": "99999999999"}, "http://p:443"},
		{map[string]string{"https.proxyPort": "99999", "proxyPort": "9000"}, "error: -Dhttps.proxyPort=99999 (X) is out of range, so the JVM fails every request through that proxy"},
		{map[string]string{"https.proxyPort": "-1"}, "error: -Dhttps.proxyPort=-1 (X) is out of range, so the JVM fails every request through that proxy"},
		// A proxy the URL does not use cannot fail it.
		{map[string]string{"https.proxyPort": "-1", "http.nonProxyHosts": "*.apache.org"}, ""},
	} {
		tc.props["https.proxyHost"] = "p"
		if got := routeOf(tc.props, "sbt", central); got != tc.want {
			t.Errorf("%v: route %q, want %q", tc.props, got, tc.want)
		}
	}
	props := map[string]string{"socksProxyHost": "s", "socksProxyPort": "70000"}
	if got := routeOf(props, "gradle", central); !strings.HasPrefix(got, "error: -DsocksProxyPort=70000") {
		t.Errorf("SOCKS port out of range: %q", got)
	}
	props["socksNonProxyHosts"] = "*.apache.org"
	if got := routeOf(props, "gradle", central); got != "" {
		t.Errorf("SOCKS port out of range, host direct: %q", got)
	}
}

func TestJVMInteger(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"80", 80, true}, {"0x50", 80, true}, {"0X50", 80, true}, {"#50", 80, true}, {"010", 8, true}, {"0", 0, true},
		{"+81", 81, true}, {"-1", -1, true}, {"-0x10", -16, true}, {"2147483647", 2147483647, true}, {"-2147483648", -2147483648, true},
		{"", 0, false}, {"abc", 0, false}, {" 80", 0, false}, {"80 ", 0, false}, {"0x", 0, false}, {"-+1", 0, false}, {"0x-1", 0, false},
		{"08", 0, false}, {"1_0", 0, false}, {"2147483648", 0, false}, {"0x80000000", 0, false}, {"1e3", 0, false},
	} {
		if n, ok := jvmInteger(tc.in); n != tc.want || ok != tc.ok {
			t.Errorf("jvmInteger(%q) = %d, %v, want %d, %v", tc.in, n, ok, tc.want, tc.ok)
		}
	}
}

// The JDK's nonProxyHosts patterns, checked with JDK 21's ProxySelector:
// * is a wildcard only at the start or the end, nothing is trimmed, and a
// CIDR range, as macOS sets, is a literal that names no host.
func TestJDKNonProxyHost(t *testing.T) {
	patterns := splitNonProxyHosts("*.local|169.254/16|a*b.example| spaced.example|10.*|*corp*|" + defaultNonProxyHosts)
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"169.254.1.1", false}, {"169.254/16", true}, {"x.local", true}, {"X.LOCAL", true}, {"aXb.example", false}, {"a*b.example", true},
		{"spaced.example", false}, {"10.1.2.3", true}, {"my.corp.example", true}, {"LOCALHOST", true}, {"::1", true}, {"[::1]", true},
		{"::2", false}, {"127.0.0.1", true}, {"0.0.0.0", true}, {"repo.example.com", false},
	} {
		if got := jdkNonProxyHost(patterns, tc.host); got != tc.want {
			t.Errorf("jdkNonProxyHost(%q) = %v", tc.host, got)
		}
	}
	if !jdkNonProxyHost([]string{"*"}, "any") || !jdkNonProxyHost([]string{"**"}, "any") || jdkNonProxyHost([]string{""}, "") {
		t.Error("* and empty patterns")
	}
	// An IPv6 pattern needs its brackets, as the JDK sees the host.
	if jdkNonProxyHost([]string{"::1"}, "::1") {
		t.Error("::1 without brackets matched")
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
			" (through SOCKS proxy socks.example:1080 from -DsocksProxyHost (sbt's JVM))"},
		{"SOCKS4 and an HTTP proxy in Gradle's JVM", "gradle", &model.BuildConfig{ProxyProperties: model.JVMProperties{
			"https.proxyHost": "jvm.example", "socksProxyHost": "socks.example", "socksProxyVersion": "4", "https.proxyPassword": "pw-secret"}},
			" (through proxy jvm.example:443 from -Dhttps.proxyHost (Gradle's JVM), reached through SOCKS4 proxy socks.example:1080 from -DsocksProxyHost (Gradle's JVM))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := readSettings(Options{HomeDir: home, Tool: tc.tool, ProjectDir: dir, Build: tc.build})
			if err != nil {
				t.Fatal(err)
			}
			if got := s.proxyHint(u, ""); got != tc.want || strings.Contains(got, "pw-secret") {
				t.Errorf("hint %q, want %q", got, tc.want)
			}
			if tc.name == "Gradle's JVM" {
				// The credentials stay with the route; net/http gets the
				// proxy without them, so that it does not encode them.
				rt, _ := s.route(u, "")
				if rt.http == nil || rt.http.proxy.User.Username() != "u" {
					t.Errorf("route %v", rt)
				}
				p, _ := s.proxy(&http.Request{URL: u})
				if p == nil || p.User != nil || p.Host != "jvm.example:2222" {
					t.Errorf("proxy %v", p)
				}
			}
		})
	}
}

// Gradle's daemon starts with the user.name of JAVA_TOOL_OPTIONS,
// JDK_JAVA_OPTIONS and _JAVA_OPTIONS only and sets the one of GRADLE_OPTS, org.gradle.jvmargs or systemProp.user.name
// later, so the exporter's value is not the JDK's SOCKS user (checked with
// Gradle 9.9.4 and a SOCKS proxy).
func TestGradleExportedUserName(t *testing.T) {
	for _, k := range proxyEnvVars {
		t.Setenv(k, "")
	}
	build := &model.BuildConfig{ProxyProperties: model.JVMProperties{"socksProxyHost": "socks.example", "user.name": "fromprop"}}
	user := func() string {
		s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "gradle", ProjectDir: t.TempDir(), Build: build})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range s.proxies {
			if d.scheme == "socket" {
				if d.proxy.User == nil {
					return "(login name)"
				}
				return d.proxy.User.Username()
			}
		}
		return "(no SOCKS proxy)"
	}
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	if got := user(); got != "(login name)" {
		t.Errorf("without JAVA_TOOL_OPTIONS: %s", got)
	}
	t.Setenv("JAVA_TOOL_OPTIONS", "-Duser.name=tool")
	if got := user(); got != "tool" {
		t.Errorf("JAVA_TOOL_OPTIONS: %s", got)
	}
	build.ProxyProperties["user.name"] = "tool"
	if got := user(); got != "tool" {
		t.Errorf("same value: %s", got)
	}
	// JDK_JAVA_OPTIONS and _JAVA_OPTIONS reach the daemon's JVM too, the
	// latter last (#142).
	t.Setenv("JDK_JAVA_OPTIONS", "-Duser.name=jdk")
	if got := user(); got != "jdk" {
		t.Errorf("JDK_JAVA_OPTIONS: %s", got)
	}
	t.Setenv("_JAVA_OPTIONS", "-Duser.name=late")
	if got := user(); got != "late" {
		t.Errorf("_JAVA_OPTIONS: %s", got)
	}
}

// A 407 says why Gradle did not send the credentials.
func TestGradleProxyAuthHint(t *testing.T) {
	props := map[string]jvmProperty{
		"https.proxyHost": {"p.example", "the project's gradle.properties"},
		"https.proxyPort": {"0xC38", "the project's gradle.properties"},
		"https.proxyUser": {"u", "the project's gradle.properties"},
	}
	s := settings{proxies: jvmProxies(props, "gradle"), socksForProxy: true}
	u, _ := url.Parse("https://repo.example.com/m2/x")
	want := " (through proxy p.example:3128 from -Dhttps.proxyHost (the project's gradle.properties); Gradle sends -Dhttps.proxyUser (the project's gradle.properties) only to p.example:443, as it reads -Dhttps.proxyPort as a decimal number)"
	if got := s.proxyHint(u, ""); got != want {
		t.Errorf("hint %q\nwant %q", got, want)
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
	if d := defs[1]; d.scheme != "https" || d.proxy.String() != "http://u:p@c.example:3128" || !d.bypasses("x.corp") {
		t.Errorf("full: %+v", d)
	}
	// A Maven proxy never becomes the JVM's socket SOCKS proxy.
	socket := settings{Proxies: []mavenProxy{{ID: "s", Protocol: "socket", Host: "s.example"}}}
	socket.proxies = socket.mavenProxies()
	if r, err := socket.route(&url.URL{Scheme: "https", Host: "repo.example.com"}, ""); err != nil || r.http != nil || r.socks != nil {
		t.Errorf("protocol socket: %+v, %v", r, err)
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
	if got := s.proxyHint(u, ""); got != " (through proxy p.example:3128 from settings.xml proxy corp)" {
		t.Errorf("hint %q", got)
	}
	s = settings{proxyNotes: []string{"settings.xml proxy x ignored: why"}}
	if got := s.proxyHint(u, ""); got != " (no proxy: settings.xml proxy x ignored: why)" {
		t.Errorf("notes hint %q", got)
	}
	if got := (&settings{}).proxyHint(u, ""); got != "" {
		t.Errorf("none: %q", got)
	}
	// Go reads the environment's proxy once per process; this test only
	// checks that the environment branch never names a build proxy.
	s = settings{proxyEnv: true, proxies: []proxyDef{def("https", "p.example:3128", "")}}
	if got := s.proxyHint(u, ""); strings.Contains(got, "p.example") {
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

// challengingProxy is proxyServer that answers 407 to a request without
// proxy credentials.
func challengingProxy(t *testing.T) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := ""
		a := r.Header.Get("Proxy-Authorization")
		if a != "" {
			b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "Basic "))
			auth = " " + string(b)
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.String()+auth)
		mu.Unlock()
		if a == "" {
			w.Header().Set("Proxy-Authenticate", `Basic realm="proxy"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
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
	// The launchers' variables that Ant and Groovy read (#127), and the one
	// every JVM reads last (#142).
	for _, k := range []string{"ANT_OPTS", "JAVA_OPTS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"} {
		t.Setenv(k, "")
	}
	// JBang's native binary reads only JBANG_JAVA_OPTIONS (#183).
	t.Setenv("JBANG_USE_NATIVE", "")
}

func TestClientUsesBuildProxy(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	clearProxyEnv(t)
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	t.Run("maven settings.xml proxy with credentials", func(t *testing.T) {
		p, seen := proxyServer(t, http.StatusOK)
		pu, _ := url.Parse(p.URL)
		home, dir := t.TempDir(), t.TempDir()
		writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>corp</id><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>pu</username><password>ps</password></proxy></proxies></settings>`})
		// Wagon sends them at once.
		c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.8.8", ProjectDir: dir})
		vs, err := c.Versions(context.Background(), repo, "g", "a")
		if err != nil || len(vs) != 2 {
			t.Fatalf("versions %v, %v", vs, err)
		}
		if want := []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml pu:ps"}; !reflect.DeepEqual(*seen, want) {
			t.Errorf("proxy saw %q", *seen)
		}
	})
	// JeKa's JVM takes JDK_JAVA_OPTIONS, then JEKA_OPTS as one argument
	// (checked with JeKa 0.11.79 and a logging proxy) (#153).
	t.Run("jeka: JEKA_OPTS and JDK_JAVA_OPTIONS", func(t *testing.T) {
		p, seen := proxyServer(t, http.StatusOK)
		pu, _ := url.Parse(p.URL)
		t.Setenv("JDK_JAVA_OPTIONS", "-Dhttp.proxyHost=jdk.example.invalid -Dhttp.proxyPort="+pu.Port())
		t.Setenv("JEKA_OPTS", "-Dhttp.proxyHost="+pu.Hostname())
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "jeka", ProjectDir: t.TempDir()})
		if vs, err := c.Versions(context.Background(), repo, "g", "a"); err != nil || len(vs) != 2 {
			t.Fatalf("versions %v, %v", vs, err)
		}
		if want := []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml"}; !reflect.DeepEqual(*seen, want) {
			t.Errorf("proxy saw %q", *seen)
		}
		// Two options in JEKA_OPTS are one host name.
		t.Setenv("JEKA_OPTS", "-Dhttp.proxyHost="+pu.Hostname()+" -Dhttp.proxyPort=1")
		if p := jvmProxyProperties("jeka", "", "", os.Getenv)["http.proxyHost"]; p.value != pu.Hostname()+" -Dhttp.proxyPort=1" || p.source != "JEKA_OPTS" {
			t.Errorf("JEKA_OPTS: %v", p)
		}
		// jdk.httpclient.disableRetryConnect from them turns off the JDK's
		// re-send of a refused connection.
		t.Setenv("JEKA_OPTS", "-Djdk.httpclient.disableRetryConnect=true")
		if r := defaultRetrier(Options{Tool: "jeka"}, &settings{}, ""); r.policy.connectAgain {
			t.Error("JEKA_OPTS: the JDK connects again")
		}
		t.Setenv("JEKA_OPTS", "")
		t.Setenv("JDK_JAVA_OPTIONS", "-Djdk.httpclient.disableRetryConnect")
		if r := defaultRetrier(Options{Tool: "jeka"}, &settings{}, ""); r.policy.connectAgain {
			t.Error("JDK_JAVA_OPTIONS: the JDK connects again")
		}
		// The native engine's JDK HttpClient does not take the JVM's SOCKS
		// proxy; the Ivy engine's HttpURLConnection does.
		t.Setenv("JDK_JAVA_OPTIONS", "-DsocksProxyHost=s.example")
		u, _ := url.Parse(repo.URL)
		for engine, want := range map[string]bool{"native": false, "": false, "ivy": true} {
			s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "jeka", JekaEngine: engine, ProjectDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if r, err := s.routeFor(u, model.Repository{ID: "corp"}); err != nil || (r.socks != nil) != want {
				t.Errorf("engine %q: SOCKS route %v (%v), want %v", engine, r.socks, err, want)
			}
		}
	})
	// The proxy of the conf/net.properties of the JDK JeKa runs on, below
	// the JVM options, its stock http.nonProxyHosts too (observed with
	// JeKa 0.11.79: a proxy set only there got the requests) (#181).
	t.Run("jeka: the JDK's net.properties", func(t *testing.T) {
		p, seen := proxyServer(t, http.StatusOK)
		pu, _ := url.Parse(p.URL)
		t.Setenv("JDK_JAVA_OPTIONS", "")
		t.Setenv("JEKA_OPTS", "")
		javaHome := t.TempDir()
		writeFiles(t, javaHome, map[string]string{"conf/net.properties": "http.proxyHost=" + pu.Hostname() + "\nhttp.proxyPort=" + pu.Port() +
			"\nhttp.nonProxyHosts=localhost|127.*|[::1]\njdk.http.auth.tunneling.disabledSchemes=Basic\n"})
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "jeka", ProjectDir: t.TempDir(), Build: &model.BuildConfig{JavaHome: javaHome}})
		if vs, err := c.Versions(context.Background(), repo, "g", "a"); err != nil || len(vs) != 2 {
			t.Fatalf("versions %v, %v", vs, err)
		}
		if want := []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml"}; !reflect.DeepEqual(*seen, want) {
			t.Errorf("proxy saw %q", *seen)
		}
		// A JVM option wins.
		t.Setenv("JEKA_OPTS", "-Dhttp.proxyHost=jeka.example.invalid")
		s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "jeka", ProjectDir: t.TempDir(), Build: &model.BuildConfig{JavaHome: javaHome}})
		if err != nil || len(s.proxies) == 0 || s.proxies[0].proxy.Hostname() != "jeka.example.invalid" {
			t.Errorf("proxies %+v, %v", s.proxies, err)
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

// Maven's HTTP client (transport-apache in Maven 3.10.3) opens plain
// sockets, so -DsocksProxyHost in MAVEN_OPTS or .mvn/jvm.config carries
// its connections, also those to a settings.xml proxy unless
// socksNonProxyHosts (by default localhost and 127.*) names it (checked
// with Maven 3.10.3 through a logging proxy).
func TestMavenSOCKS(t *testing.T) {
	clearProxyEnv(t)
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	for _, tc := range []struct {
		name, version, mavenOpts, jvmConfig, mavenConfig, mavenArgs, toolOpts, settings, want string
	}{
		{name: "MAVEN_OPTS", mavenOpts: "-DsocksProxyHost=s.example -DsocksProxyPort=1081", want: "socks5://s.example:1081"},
		{name: "Maven 3.10.3", version: "3.10.3", mavenOpts: "-DsocksProxyHost=s.example", want: "socks5://s.example:1080"},
		{name: "Maven 4's Apache HttpClient too", version: "4.0.0-rc-7", mavenOpts: "-DsocksProxyHost=s.example", want: "socks5://s.example:1080"},
		{name: ".mvn/jvm.config, MAVEN_OPTS wins", jvmConfig: "-DsocksProxyHost=j.example\n-DsocksProxyVersion=4", mavenOpts: "-DsocksProxyHost=s.example", want: "socks4://s.example:1080"},
		{name: "JAVA_TOOL_OPTIONS with -Duser.name", toolOpts: "-DsocksProxyHost=t.example -Duser.name=bob", want: "socks5://bob@t.example:1080"},
		{name: ".mvn/maven.config wins over MAVEN_OPTS", mavenConfig: "-DsocksProxyHost=c.example\n-DsocksProxyPort=1\n-Duser.name=bob", mavenOpts: "-DsocksProxyHost=s.example -DsocksProxyPort=2", want: "socks5://c.example:1"},
		{name: "MAVEN_ARGS wins over .mvn/maven.config", mavenConfig: "-DsocksProxyHost=c.example", mavenArgs: "-D socksProxyHost=a.example --define=socksProxyVersion=4", want: "socks4://a.example:1080"},
		{name: "socksNonProxyHosts", mavenOpts: "-DsocksProxyHost=s.example -DsocksNonProxyHosts=*.maven.org", want: ""},
		{name: "-Dhttps.proxyHost is still ignored", mavenOpts: "-Dhttps.proxyHost=h.example", want: ""},
		// The JVM's HTTP proxy, when the transport uses system properties
		// (checked with Maven 3.8.8, 3.9.11, 3.10.3 and 4.0.0-rc-7 through
		// logging proxies).
		{name: "Maven 3.8 (Wagon) uses -Dhttps.proxyHost", version: "3.8.8", mavenOpts: "-Dhttps.proxyHost=h.example -Dhttps.proxyPort=3128 -Dhttps.proxyUser=u -Dhttps.proxyPassword=p", want: "http://h.example:3128"},
		{name: "Wagon: http.nonProxyHosts", version: "3.8.8", mavenOpts: "-Dhttps.proxyHost=h.example -Dhttp.nonProxyHosts=*.maven.org", want: ""},
		{name: "Wagon: http.proxyHost does not serve https", version: "3.8.8", mavenOpts: "-Dhttp.proxyHost=h.example", want: ""},
		{name: "Wagon: a settings.xml proxy wins", version: "3.8.8", mavenOpts: "-Dhttps.proxyHost=h.example", settings: "<proxy><host>s.example</host><port>3128</port></proxy>", want: "http://s.example:3128"},
		{name: "Wagon: a settings.xml proxy that skips the host", version: "3.8.8", mavenOpts: "-Dhttps.proxyHost=h.example", settings: "<proxy><host>s.example</host><nonProxyHosts>*.maven.org</nonProxyHosts></proxy>", want: "http://h.example:443"},
		{name: "Maven 3.10 with the Wagon transport", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=h.example -Dmaven.resolver.transport=wagon", want: "http://h.example:443"},
		{name: "transport from .mvn/maven.config", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=h.example", mavenConfig: "-Dmaven.resolver.transport=wagon", want: "http://h.example:443"},
		// Wagon that cannot load leaves the native transport, which uses
		// no JVM proxy (observed with 3.9.16 and 3.10.3) (#110).
		{name: "Wagon that cannot load", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=h.example -Dmaven.resolver.transport=wagon -Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=", want: ""},
		{name: "Wagon that cannot load, Maven 3.9", version: "3.9.16", mavenOpts: "-Dhttps.proxyHost=h.example -Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=", mavenConfig: "-Dmaven.resolver.transport=wagon", want: ""},
		// Maven 3.9 and 3.10 take the transport as written (#110).
		{name: "WAGON is not Wagon", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=h.example -Dmaven.resolver.transport=WAGON", want: ""},
		{name: "-Dhttps.proxyHost in .mvn/maven.config", version: "3.8.8", mavenConfig: "-Dhttps.proxyHost=h.example", want: "http://h.example:443"},
		{name: "-Dhttps.proxyHost in MAVEN_ARGS wins over MAVEN_OPTS", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=o.example", mavenArgs: "-Dmaven.resolver.transport=wagon -Dhttps.proxyHost=a.example -Dhttps.proxyPort=3128", want: "http://a.example:3128"},
		{name: "-Dhttps.proxyHost in .mvn/maven.config, default transport", version: "3.10.3", mavenConfig: "-Dhttps.proxyHost=h.example", want: ""},
		{name: "Maven 3.9: aether.connector.http.useSystemProperties", version: "3.9.11", mavenOpts: "-Dhttps.proxyHost=h.example", mavenArgs: "-Daether.connector.http.useSystemProperties=true", want: "http://h.example:443"},
		{name: "Maven 3.9 ignores the apache key", version: "3.9.11", mavenOpts: "-Dhttps.proxyHost=h.example -Daether.transport.apache.useSystemProperties=true", want: ""},
		{name: "Maven 4: aether.transport.apache.useSystemProperties", version: "4.0.0-rc-7", mavenOpts: "-Dhttps.proxyHost=h.example -Daether.transport.apache.useSystemProperties=TRUE", want: "http://h.example:443"},
		{name: "Maven 3.10 ignores the 3.9 key", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=h.example -Daether.connector.http.useSystemProperties=true", want: ""},
		{name: "M3 the settings.xml proxy through SOCKS", mavenOpts: "-DsocksProxyHost=s.example -DsocksNonProxyHosts=", settings: "<proxy><host>127.0.0.1</host><port>3128</port></proxy>",
			want: "http://127.0.0.1:3128 via socks5://s.example:1080"},
		{name: "M4 127.0.0.1 stays direct by default", mavenOpts: "-DsocksProxyHost=s.example", settings: "<proxy><host>127.0.0.1</host><port>3128</port></proxy>", want: "http://127.0.0.1:3128"},
		{name: "a spaced host fails", mavenOpts: "'-DsocksProxyHost=s.example '", want: "error: -DsocksProxyHost (MAVEN_OPTS) has white space in its host name, which the JVM keeps, so it cannot resolve the proxy and fails every request through it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			t.Setenv("MAVEN_OPTS", tc.mavenOpts)
			t.Setenv("JAVA_TOOL_OPTIONS", tc.toolOpts)
			t.Setenv("MAVEN_ARGS", tc.mavenArgs)
			if tc.jvmConfig != "" {
				writeFiles(t, dir, map[string]string{".mvn/jvm.config": tc.jvmConfig})
			}
			if tc.mavenConfig != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.mavenConfig})
			}
			if tc.settings != "" {
				writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><proxies>" + tc.settings + "</proxies></settings>"})
			}
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: tc.version, ProjectDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			r, err := s.route(central, "")
			switch {
			case err != nil:
				got = "error: " + err.Error()
			case r.http != nil && r.socks != nil:
				got = r.http.proxy.String() + " via " + r.socks.proxy.String()
			case r.http != nil:
				got = r.http.proxy.String()
			case r.socks != nil:
				got = r.socks.proxy.String()
			}
			if got != tc.want {
				t.Errorf("route %q, want %q", got, tc.want)
			}
		})
	}
}

// Maven 3.10's native transport with
// aether.transport.apache.useSystemProperties=true answers a 407 from the
// JVM's proxy with -D<scheme>.proxyUser and -D<scheme>.proxyPassword when
// -D<scheme>.proxyHost and -D<scheme>.proxyPort name that proxy, else
// with the other prefix's; Wagon, Maven 3.9 and Maven 4.0.0-rc-7 send
// nothing (observed with 3.8.8, 3.9.11, 3.10.2, 3.10.3 and 4.0.0-rc-7
// through a logging proxy, for http:// and https:// repositories) (#35).
func TestMavenJVMProxyCredentials(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("MAVEN_ARGS", "")
	const both = "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128 -Dhttp.proxyUser=hu -Dhttp.proxyPassword=hp -Dhttps.proxyHost=p.example -Dhttps.proxyPort=3128 -Dhttps.proxyUser=su -Dhttps.proxyPassword=sp"
	const apache = " -Daether.transport.apache.useSystemProperties=true"
	profile := func(key string) string {
		return `<settings><profiles><profile><id>p</id><properties><` + key + `>true</` + key + `></properties></profile></profiles><activeProfiles><activeProfile>p</activeProfile></activeProfiles></settings>`
	}
	for _, tc := range []struct {
		name, version, mavenOpts, mavenConfig, mavenArgs, settings string
		// http and https are the proxies of an http:// and an https://
		// repository, with the credentials sent; "" when there is none.
		http, https string
		noAuth      string // the 407 hint of the http:// repository's proxy
	}{
		{name: "Maven 3.10.3", version: "3.10.3", mavenOpts: both + apache, http: "http://hu:hp@p.example:3128", https: "http://su:sp@p.example:3128"},
		{name: "Maven 3.10.2", version: "3.10.2", mavenOpts: both + apache, http: "http://hu:hp@p.example:3128", https: "http://su:sp@p.example:3128"},
		{name: "unknown version", mavenOpts: both + apache, http: "http://hu:hp@p.example:3128", https: "http://su:sp@p.example:3128"},
		{name: "useSystemProperties from a settings profile", version: "3.10.3", mavenOpts: both, settings: profile("aether.transport.apache.useSystemProperties"),
			http: "http://hu:hp@p.example:3128", https: "http://su:sp@p.example:3128"},
		{name: "useSystemProperties from .mvn/maven.config", version: "3.10.3", mavenOpts: both, mavenConfig: "-Daether.transport.apache.useSystemProperties=true",
			http: "http://hu:hp@p.example:3128", https: "http://su:sp@p.example:3128"},
		{name: "credentials in .mvn/maven.config", version: "3.10.3", mavenOpts: "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128 -Dhttp.proxyUser=ignored" + apache,
			mavenConfig: "-Dhttp.proxyUser=hu\n-Dhttp.proxyPassword=hp", http: "http://hu:hp@p.example:3128"},
		{name: "credentials in MAVEN_ARGS", version: "3.10.3", mavenOpts: "-Dhttps.proxyHost=p.example -Dhttps.proxyPort=3128" + apache,
			mavenArgs: "-Dhttps.proxyUser=su -Dhttps.proxyPassword=sp", https: "http://su:sp@p.example:3128"},
		{name: "the host's case is ignored", version: "3.10.3",
			mavenOpts: "-Dhttp.proxyHost=P.EXAMPLE -Dhttp.proxyPort=3128 -Dhttp.proxyUser=hu -Dhttps.proxyHost=p.example -Dhttps.proxyPort=3128 -Dhttps.proxyUser=su -Dhttps.proxyPassword=sp -Dhttp.proxyPassword=hp" + apache,
			http:      "http://hu:hp@P.EXAMPLE:3128", https: "http://su:sp@p.example:3128"},
		{name: "the other prefix when this one has no user", version: "3.10.3",
			mavenOpts: "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128 -Dhttps.proxyHost=p.example -Dhttps.proxyPort=3128 -Dhttps.proxyUser=su" + apache,
			http:      "http://su:@p.example:3128", https: "http://su:@p.example:3128"},
		{name: "the other prefix when this one names no proxy", version: "3.10.3",
			mavenOpts: "-DproxyHost=p.example -DproxyPort=3128 -Dhttps.proxyHost=p.example -Dhttps.proxyPort=3128 -Dhttps.proxyUser=su -Dhttps.proxyPassword=sp" + apache,
			http:      "http://su:sp@p.example:3128", https: "http://su:sp@p.example:3128"},
		{name: "default ports", version: "3.10.3", mavenOpts: "-Dhttp.proxyHost=p.example -Dhttp.proxyUser=hu -Dhttps.proxyHost=p.example -Dhttps.proxyUser=su" + apache,
			http: "http://hu:@p.example:80", https: "http://su:@p.example:443"},
		{name: "a port that is not decimal matches nothing", version: "3.10.3", mavenOpts: "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=0xC38 -Dhttp.proxyUser=hu" + apache,
			http: "http://p.example:3128"},
		{name: "Maven 3.9", version: "3.9.11", mavenOpts: both + " -Daether.connector.http.useSystemProperties=true",
			http: "http://p.example:3128", https: "http://p.example:3128", noAuth: "this Maven does not send -Dhttp.proxyUser (MAVEN_OPTS) to it; Maven 3.10 does"},
		{name: "Maven 3.9, from a settings profile", version: "3.9.11", mavenOpts: both, settings: profile("aether.connector.http.useSystemProperties"),
			http: "http://p.example:3128", https: "http://p.example:3128", noAuth: "this Maven does not send -Dhttp.proxyUser"},
		{name: "Maven 4.0.0-rc-7", version: "4.0.0-rc-7", mavenOpts: both + apache, http: "http://p.example:3128", https: "http://p.example:3128", noAuth: "this Maven does not send"},
		{name: "Maven 3.10 with Wagon", version: "3.10.3", mavenOpts: both + apache + " -Dmaven.resolver.transport=wagon", http: "http://p.example:3128", https: "http://p.example:3128", noAuth: "this Maven does not send"},
		{name: "Maven 3.8", version: "3.8.8", mavenOpts: both, http: "http://p.example:3128", https: "http://p.example:3128", noAuth: "this Maven does not send"},
		{name: "Maven 3.10 without useSystemProperties", version: "3.10.3", mavenOpts: both},
		{name: "a settings profile that is not active", version: "3.10.3", mavenOpts: both,
			settings: `<settings><profiles><profile><id>p</id><properties><aether.transport.apache.useSystemProperties>true</aether.transport.apache.useSystemProperties></properties></profile></profiles></settings>`},
		{name: "-D options win over a settings profile", version: "3.10.3", mavenOpts: both + " -Daether.transport.apache.useSystemProperties=false",
			settings: profile("aether.transport.apache.useSystemProperties")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			t.Setenv("MAVEN_OPTS", tc.mavenOpts)
			t.Setenv("MAVEN_ARGS", tc.mavenArgs)
			if tc.mavenConfig != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.mavenConfig})
			}
			if tc.settings != "" {
				writeFiles(t, home, map[string]string{".m2/settings.xml": tc.settings})
			}
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: tc.version, ProjectDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct{ repo, want string }{{"http://repo.example/m2/", tc.http}, {"https://repo.example/m2/", tc.https}} {
				u, _ := url.Parse(c.repo)
				r, err := s.route(u, "")
				got := ""
				if err != nil {
					got = "error: " + err.Error()
				} else if r.http != nil {
					got = r.http.proxy.String()
					if strings.HasPrefix(c.repo, "http:") && !strings.Contains(r.http.noAuth, tc.noAuth) {
						t.Errorf("%s: noAuth %q, want %q", c.repo, r.http.noAuth, tc.noAuth)
					}
				}
				if got != c.want {
					t.Errorf("%s: route %q, want %q", c.repo, got, c.want)
				}
			}
		})
	}
	// Encoded as credentialEncoding says, ISO-8859-1 by default (observed
	// with 3.10.3).
	for _, tc := range []struct{ name, args, want string }{
		{"sent to the proxy", "", "hu:h\xe4?"},
		{"sent to the proxy with credentialEncoding", " -Daether.transport.http.credentialEncoding=UTF-8", "hu:hä€"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, seen := challengingProxy(t)
			pu, _ := url.Parse(p.URL)
			t.Setenv("MAVEN_OPTS", "-Dhttp.proxyHost="+pu.Hostname()+" -Dhttp.proxyPort="+pu.Port()+" -Dhttp.nonProxyHosts=none -Dhttp.proxyUser=hu -Dhttp.proxyPassword=hä€"+apache+tc.args)
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3", ProjectDir: t.TempDir()})
			if _, err := c.Versions(context.Background(), model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}, "g", "a"); err != nil {
				t.Fatal(err)
			}
			const get = "GET http://repo.example.invalid/maven/g/a/maven-metadata.xml"
			if want := []string{get, get + " " + tc.want}; !reflect.DeepEqual(*seen, want) {
				t.Errorf("proxy saw %q, want %q", *seen, want)
			}
		})
	}
}

// The JDK takes the proxy settings that are not system properties from
// conf/net.properties in its java.home (checked with Gradle 9.9.4 and a
// copy of JDK 21 whose net.properties names a proxy, and Maven 3.8.8).
func TestNetProperties(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	javaHome := t.TempDir()
	writeFiles(t, javaHome, map[string]string{"conf/net.properties": "java.net.useSystemProxies=false\nhttp.nonProxyHosts=localhost|127.*|[::1]\njdk.http.auth.tunneling.disabledSchemes=Basic\nhttps.proxyHost=net.example\nhttps.proxyPort=3128\nhttp.proxyUser=ignored\n"})
	central, _ := url.Parse("https://repo1.maven.org/maven2/x")
	route := func(tool, version string, props model.JVMProperties) string {
		t.Helper()
		s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: tool, ToolVersion: version, ProjectDir: t.TempDir(), Build: &model.BuildConfig{ProxyProperties: props}})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.route(central, "")
		switch {
		case err != nil:
			return "error: " + err.Error()
		case r.http != nil:
			return r.http.proxy.String() + " from " + r.http.source
		}
		return ""
	}
	want := "http://net.example:3128 from -Dhttps.proxyHost (" + filepath.Join(javaHome, "conf", "net.properties") + ", the net.properties of the JDK)"
	if got := route("gradle", "", model.JVMProperties{"java.home": javaHome}); got != want {
		t.Errorf("gradle: %q\nwant %q", got, want)
	}
	if got := route("sbt", "", model.JVMProperties{"java.home": javaHome, "https.proxyHost": "sys.example"}); got != "http://sys.example:3128 from -Dhttps.proxyHost (sbt's JVM)" {
		t.Errorf("a system property wins: %q", got)
	}
	// Gradle scopes credentials with system properties only.
	if got := route("gradle", "", model.JVMProperties{"java.home": javaHome, "https.proxyUser": "u", "https.proxyPassword": "pw"}); got != want {
		t.Errorf("gradle credentials for a net.properties proxy: %q", got)
	}
	// Mill: the JVM it resolves in, as jvmup's plugin read it (checked
	// with Mill 1.0.6 and 1.4.1 on a copy of JDK 21 whose net.properties
	// names a proxy, with and without the daemon).
	if got := route("mill", "1.4.1", model.JVMProperties{"java.home": javaHome}); got != want {
		t.Errorf("mill: %q\nwant %q", got, want)
	}
	if got := route("mill", "1.0.6", model.JVMProperties{"java.home": javaHome, "https.proxyHost": "sys.example"}); got != "http://sys.example:3128 from -Dhttps.proxyHost (Mill's JVM)" {
		t.Errorf("mill, a system property wins: %q", got)
	}
	if got := route("gradle", "", model.JVMProperties{"java.home": filepath.Join(javaHome, "missing")}); got != "" {
		t.Errorf("no net.properties: %q", got)
	}
	// Maven's Wagon transport.
	if got := route("maven", "3.8.8", model.JVMProperties{"java.home": javaHome}); got != want {
		t.Errorf("maven 3.8.8: %q", got)
	}
	if got := route("maven", "3.10.3", model.JVMProperties{"java.home": javaHome}); got != "" {
		t.Errorf("maven 3.10.3: %q", got)
	}
}

// coursier's proxy setup clears jdk.http.auth.tunneling.disabledSchemes
// unless it is a system property; net.properties' Basic does not count.
func TestNetPropertiesTunneling(t *testing.T) {
	props := map[string]jvmProperty{"jdk.http.auth.tunneling.disabledSchemes": {"Basic", "/jdk/conf/net.properties, the " + netPropertiesSuffix}}
	allowBasicTunnelling(props, "coursier's proxy setup")
	if p := props["jdk.http.auth.tunneling.disabledSchemes"]; p.value != "" {
		t.Errorf("%v", p)
	}
	props = map[string]jvmProperty{"jdk.http.auth.tunneling.disabledSchemes": {"Basic", "JAVA_OPTS"}}
	allowBasicTunnelling(props, "coursier's proxy setup")
	if p := props["jdk.http.auth.tunneling.disabledSchemes"]; p.value != "Basic" {
		t.Errorf("%v", p)
	}
}

// maven-resolver reads useSystemProperties for the repository asked
// before the key itself: <key>.<repository ID>, the mirror's ID behind a
// settings.xml mirror (checked with Maven 3.9.11 and 3.10.3 through a
// logging proxy) (#44).
func TestMavenUseSystemPropertiesPerRepository(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	const proxy = "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128 -Dhttp.proxyUser=hu -Dhttp.proxyPassword=hp "
	const apache, connector = "aether.transport.apache.useSystemProperties", "aether.connector.http.useSystemProperties"
	for _, tc := range []struct {
		name, version, mavenOpts, mavenConfig, mavenArgs, settings string
		corp, other                                                string // the route of each repository
	}{
		{name: "for corp only", version: "3.10.3", mavenOpts: proxy + "-D" + apache + ".corp=true", corp: "http://hu:hp@p.example:3128"},
		{name: "corp off, the others on", version: "3.10.3", mavenOpts: proxy + "-D" + apache + ".corp=false -D" + apache + "=true", other: "http://hu:hp@p.example:3128"},
		{name: "only true is true", version: "3.10.3", mavenOpts: proxy + "-D" + apache + ".corp=yes -D" + apache + "=true", other: "http://hu:hp@p.example:3128"},
		{name: "from .mvn/maven.config", version: "3.10.3", mavenOpts: proxy, mavenConfig: "-D" + apache + ".corp=true", corp: "http://hu:hp@p.example:3128"},
		{name: ".mvn/maven.config wins over MAVEN_OPTS", version: "3.10.3", mavenOpts: proxy + "-D" + apache + ".corp=true", mavenConfig: "-D" + apache + ".corp=false"},
		{name: "MAVEN_ARGS wins over .mvn/maven.config", version: "3.10.3", mavenOpts: proxy, mavenConfig: "-D" + apache + ".corp=false", mavenArgs: "-D" + apache + ".corp=true", corp: "http://hu:hp@p.example:3128"},
		{name: "from a settings profile", version: "3.10.3", mavenOpts: proxy,
			settings: `<profiles><profile><id>p</id><properties><` + apache + `.corp>true</` + apache + `.corp></properties></profile></profiles><activeProfiles><activeProfile>p</activeProfile></activeProfiles>`,
			corp:     "http://hu:hp@p.example:3128"},
		{name: "Maven 3.9's key", version: "3.9.11", mavenOpts: proxy + "-D" + connector + ".corp=true", corp: "http://p.example:3128"},
		{name: "Maven 3.9 ignores the apache key", version: "3.9.11", mavenOpts: proxy + "-D" + apache + ".corp=true"},
		{name: "behind a mirror, the mirror's ID", version: "3.10.3", mavenOpts: proxy + "-D" + apache + ".mir=true",
			settings: `<mirrors><mirror><id>mir</id><mirrorOf>corp</mirrorOf><url>http://mirror.example/m2/</url></mirror></mirrors>`, corp: "http://hu:hp@p.example:3128"},
		{name: "behind a mirror, not the repository's", version: "3.10.3", mavenOpts: proxy + "-D" + apache + ".corp=true",
			settings: `<mirrors><mirror><id>mir</id><mirrorOf>corp</mirrorOf><url>http://mirror.example/m2/</url></mirror></mirrors>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			t.Setenv("MAVEN_OPTS", tc.mavenOpts)
			t.Setenv("MAVEN_ARGS", tc.mavenArgs)
			if tc.mavenConfig != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.mavenConfig})
			}
			writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings>" + tc.settings + "</settings>"})
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: tc.version, ProjectDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct{ id, want string }{{"corp", tc.corp}, {"other", tc.other}} {
				repo, err := s.effective(model.Repository{ID: c.id, URL: "http://repo.example/m2/"})
				if err != nil {
					t.Fatal(err)
				}
				u, _ := url.Parse(repo.URL)
				r, err := s.route(u, repo.ID)
				got := ""
				if err != nil {
					got = "error: " + err.Error()
				} else if r.http != nil {
					got = r.http.proxy.String()
				}
				if got != c.want {
					t.Errorf("%s: route %q, want %q", c.id, got, c.want)
				}
			}
		})
	}
}

// Maven 3.10 answers a 407 from a settings.xml proxy that has no
// credentials of its own with the JVM's for that host and port, when it
// uses system properties for the repository (observed with Maven 3.10.3
// through a logging proxy) (#44).
func TestMavenSettingsProxyJVMCredentials(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("MAVEN_ARGS", "")
	for _, tc := range []struct {
		name, version, props, port string
		want                       string
	}{
		{name: "Maven 3.10.3", version: "3.10.3", props: " -Daether.transport.apache.useSystemProperties=true", want: "http://hu:hp@p.example:3128"},
		{name: "for the repository", version: "3.10.3", props: " -Daether.transport.apache.useSystemProperties.corp=true", want: "http://hu:hp@p.example:3128"},
		{name: "without useSystemProperties", version: "3.10.3", want: "http://p.example:3128"},
		{name: "another port", version: "3.10.3", props: " -Daether.transport.apache.useSystemProperties=true", port: "8080", want: "http://p.example:8080"},
		{name: "Maven 3.9", version: "3.9.11", props: " -Daether.connector.http.useSystemProperties=true", want: "http://p.example:3128"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			t.Setenv("MAVEN_OPTS", "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128 -Dhttp.proxyUser=hu -Dhttp.proxyPassword=hp"+tc.props)
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>sp</id><host>p.example</host><port>` + cmp.Or(tc.port, "3128") + `</port></proxy></proxies></settings>`})
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ToolVersion: tc.version, ProjectDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse("http://repo.example/m2/")
			r, err := s.route(u, "corp")
			if err != nil || r.http == nil {
				t.Fatalf("route %v, %v", r, err)
			}
			if got := r.http.proxy.String(); got != tc.want {
				t.Errorf("route %q, want %q", got, tc.want)
			}
			if r.http.proxy.User != nil && r.http.challenge != challengeEach {
				t.Errorf("challenge %v, want challengeEach", r.http.challenge)
			}
		})
	}
}

// Maven 3.10's JVM proxy credentials answer every 407 anew and are never
// sent first; settings.xml proxy credentials answer the first 407 of a
// repository and then go with each of its requests (observed with Maven
// 3.10.3 through a logging proxy) (#44).
func TestMavenProxyChallenges(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	clearProxyEnv(t)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("MAVEN_ARGS", "")
	const meta = "GET http://repo.example.invalid/maven/g/"
	for _, tc := range []struct {
		name     string
		settings bool
		want     []string
	}{
		{name: "JVM credentials, each time", want: []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml hu:hp", meta + "b/maven-metadata.xml", meta + "b/maven-metadata.xml hu:hp"}},
		{name: "settings.xml credentials, once", settings: true, want: []string{meta + "a/maven-metadata.xml", meta + "a/maven-metadata.xml su:sp", meta + "b/maven-metadata.xml su:sp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, seen := challengingProxy(t)
			pu, _ := url.Parse(p.URL)
			home := t.TempDir()
			if tc.settings {
				t.Setenv("MAVEN_OPTS", "")
				writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>sp</id><host>` + pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>su</username><password>sp</password></proxy></proxies></settings>`})
			} else {
				t.Setenv("MAVEN_OPTS", "-Dhttp.proxyHost="+pu.Hostname()+" -Dhttp.proxyPort="+pu.Port()+" -Dhttp.nonProxyHosts=none -Dhttp.proxyUser=hu -Dhttp.proxyPassword=hp -Daether.transport.apache.useSystemProperties=true")
			}
			c := NewClient(Options{HomeDir: home, Tool: "maven", ToolVersion: "3.10.3", ProjectDir: t.TempDir(), Concurrency: 1})
			for _, a := range []string{"a", "b"} {
				if _, err := c.Versions(context.Background(), model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}, "g", a); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(*seen, tc.want) {
				t.Errorf("proxy saw %q, want %q", *seen, tc.want)
			}
		})
	}
}

// scala-cli's native launcher sets on itself .scala-jvmopts, then the
// java.properties of its configuration, then JDK_JAVA_OPTIONS and
// JAVA_OPTS; it does not read JAVA_TOOL_OPTIONS (checked with scala-cli
// 1.19.0 and coursier's retry delay through a logging repository) (#44).
func TestScalaCliJVMProperties(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	config := filepath.Join(t.TempDir(), "config.json")
	writeFiles(t, filepath.Dir(config), map[string]string{"config.json": `{"java":{"properties":["coursier.http-retry-backoff-initial-delay=3s","https.proxyHost=config.example"]}}`})
	env := map[string]string{"SCALA_CLI_CONFIG": config, "JAVA_TOOL_OPTIONS": "-Dcoursier.max-throttle-wait=1s"}
	getenv := func(k string) string { return env[k] }
	get := func(key string) jvmProperty { return jvmProxyProperties("scala-cli", dir, home, getenv)[key] }
	if p := get("coursier.http-retry-backoff-initial-delay"); p.value != "3s" || p.source != "java.properties in "+config {
		t.Errorf("config: %v", p)
	}
	if p := get("coursier.max-throttle-wait"); p.value != "" {
		t.Errorf("JAVA_TOOL_OPTIONS read: %v", p)
	}
	writeFiles(t, dir, map[string]string{".scala-jvmopts": "-Dcoursier.http-retry-backoff-initial-delay=2s\n"})
	if p := get("coursier.http-retry-backoff-initial-delay"); p.value != "3s" {
		t.Errorf("config wins over .scala-jvmopts: %v", p)
	}
	env["JAVA_OPTS"] = "-Dcoursier.http-retry-backoff-initial-delay=2s"
	if p := get("coursier.http-retry-backoff-initial-delay"); p.value != "2s" || p.source != "JAVA_OPTS" {
		t.Errorf("JAVA_OPTS wins over config: %v", p)
	}
	// The retry policy and coursier's mirrors read the same.
	p := retryPolicyFor("scala-cli", "1.19.0", func(string) (string, bool) { return "", false },
		map[string]string{"coursier.http-retry-backoff-initial-delay": get("coursier.http-retry-backoff-initial-delay").value}, "", true, "")
	if p.delay != 2*time.Second {
		t.Errorf("delay %v", p.delay)
	}
	if v := coursierEnv("scala-cli", dir, home, getenv)("COURSIER_MIRRORS"); v != "" {
		t.Errorf("mirrors %q", v)
	}
	writeFiles(t, filepath.Dir(config), map[string]string{"config.json": `{"java":{"properties":["coursier.mirrors=/m.properties"]}}`})
	if v := coursierEnv("scala-cli", dir, home, getenv)("COURSIER_MIRRORS"); v != "/m.properties" {
		t.Errorf("mirrors from config %q", v)
	}
}

// scala-cli 1.19.0 reads its own JVM options as ScalaCli.loadJavaProperties
// does: .scala-jvmopts lines that start with -D, whole; the configuration's
// java.properties with or without -D; then JAVA_OPTS and JDK_JAVA_OPTIONS,
// split on white space, each word with or without -D, JDK_JAVA_OPTIONS
// last (#44).
func TestScalaCliJVMPropertiesAsLoaded(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	config := filepath.Join(t.TempDir(), "config.json")
	writeFiles(t, filepath.Dir(config), map[string]string{"config.json": `{"java":{"properties":["-Dhttps.proxyHost=config.example","https.proxyPort=8443"]}}`})
	writeFiles(t, dir, map[string]string{".scala-jvmopts": "-Dhttp.nonProxyHosts=a.example b.example\n  -Dhttp.proxyHost=indented.example\n"})
	env := map[string]string{"SCALA_CLI_CONFIG": config, "JAVA_OPTS": "-Dhttp.proxyPort=1 socksProxyHost=s.example", "JDK_JAVA_OPTIONS": "-Dhttp.proxyPort=2"}
	got := jvmProxyProperties("scala-cli", dir, home, func(k string) string { return env[k] })
	for key, want := range map[string]jvmProperty{
		"https.proxyHost":    {"config.example", "java.properties in " + config},
		"https.proxyPort":    {"8443", "java.properties in " + config},
		"http.nonProxyHosts": {"a.example b.example", ".scala-jvmopts"},
		"http.proxyHost":     {},
		"http.proxyPort":     {"2", "JDK_JAVA_OPTIONS"},
		"socksProxyHost":     {"s.example", "JAVA_OPTS"},
	} {
		if got[key] != want {
			t.Errorf("%s: %v, want %v", key, got[key], want)
		}
	}
}

// The runner's version comes from the init_sbt_version line of the sbt
// (sbt.bat) on PATH, through one wrapper that execs another script, as
// Homebrew's bin/sbt does (#158).
func TestReadSbtRunnerVersion(t *testing.T) {
	saved := lookPath
	t.Cleanup(func() { lookPath = saved })
	dir := t.TempDir()
	real := filepath.Join(dir, "libexec", "sbt")
	writeFiles(t, dir, map[string]string{
		"released/sbt":     "#!/usr/bin/env bash\n\ndeclare init_sbt_version=1.11.7\n",
		"released/sbt.bat": "@REM sbt launcher script\r\nset init_sbt_version=1.12.0\r\n",
		"libexec/sbt":      "#!/usr/bin/env bash\ndeclare init_sbt_version=1.9.6\n",
		"wrapper/sbt":      "#!/bin/bash\nJAVA_HOME=\"${JAVA_HOME:-/opt/jdk}\" exec \"" + filepath.ToSlash(real) + "\"  \"$@\"\n",
		"loop/sbt":         "#!/bin/bash\nexec \"" + filepath.ToSlash(filepath.Join(dir, "loop", "sbt")) + "\" \"$@\"\n",
		"relative/sbt":     "#!/bin/bash\nexec \"libexec/sbt\" \"$@\"\n",
		"source/sbt":       "declare init_sbt_version=_to_be_replaced\n",
	})
	for _, tc := range []struct{ folder, goos, want string }{
		{"released", "linux", "1.11.7"},
		{"released", "windows", "1.12.0"},
		{"wrapper", "darwin", "1.9.6"},
		{"loop", "linux", ""},
		{"relative", "linux", ""},
		{"source", "linux", ""},
		{"missing", "linux", ""},
	} {
		lookPath = func(name string) (string, error) {
			p := filepath.Join(dir, tc.folder, name)
			if _, err := os.Stat(p); err != nil {
				return "", err
			}
			return p, nil
		}
		if got := readSbtRunnerVersion(tc.goos); got != tc.want {
			t.Errorf("%s on %s: %q, want %q", tc.folder, tc.goos, got, tc.want)
		}
	}
}

// sbt's runner puts JAVA_TOOL_OPTIONS on java's command line again after
// SBT_OPTS from 1.9.7, and JDK_JAVA_OPTIONS from 1.12.0 (from the scripts
// of 1.9.6, 1.9.7, 1.11.7 and 1.12.0); _JAVA_OPTIONS wins over all (#158).
func TestSbtRunnerOrder(t *testing.T) {
	saved := sbtRunnerVersion
	t.Cleanup(func() { sbtRunnerVersion = saved })
	env := map[string]string{
		"JAVA_TOOL_OPTIONS": "-Dhttps.proxyHost=tool.example -Dhttp.proxyHost=tool.example",
		"JDK_JAVA_OPTIONS":  "-Dhttps.proxyHost=jdk.example -Dhttp.proxyHost=jdk.example -Dhttp.proxyPort=1",
		"SBT_OPTS":          "-Dhttps.proxyHost=opts.example -Dhttp.proxyHost=opts.example -Dhttp.proxyPort=2",
		"_JAVA_OPTIONS":     "-Dhttp.proxyPort=3",
	}
	getenv := func(k string) string { return env[k] }
	for _, tc := range []struct{ runner, https, http, port string }{
		{"", "jdk.example", "jdk.example", "3"},
		{"2.1.3", "jdk.example", "jdk.example", "3"},
		{"1.12.0", "jdk.example", "jdk.example", "3"},
		{"1.11.7", "tool.example", "tool.example", "3"},
		{"1.9.7", "tool.example", "tool.example", "3"},
		{"1.9.6", "opts.example", "opts.example", "3"},
	} {
		sbtRunnerVersion = func(string) string { return tc.runner }
		props := jvmProxyProperties("sbt", t.TempDir(), t.TempDir(), getenv)
		if got := []string{props["https.proxyHost"].value, props["http.proxyHost"].value, props["http.proxyPort"].value}; !slices.Equal(got, []string{tc.https, tc.http, tc.port}) {
			t.Errorf("runner %q: %q, want %q", tc.runner, got, []string{tc.https, tc.http, tc.port})
		}
	}
}

// Leiningen's and the Clojure CLI's JVMs take their SOCKS proxy from the
// java launcher's variables and their scripts' own (#158).
func TestClojureJVMProperties(t *testing.T) {
	env := map[string]string{
		"JAVA_TOOL_OPTIONS": "-DsocksProxyHost=tool.example -DsocksProxyPort=1",
		"JDK_JAVA_OPTIONS":  "-DsocksProxyHost=jdk.example",
		"LEIN_JVM_OPTS":     "-Xmx1g  -DsocksProxyHost=lein.example",
		"CLJ_JVM_OPTS":      "-DsocksProxyHost=clj.example",
	}
	getenv := func(k string) string { return env[k] }
	for tool, want := range map[string]string{"leiningen": "lein.example", "clojure": "clj.example"} {
		props := jvmProxyProperties(tool, t.TempDir(), t.TempDir(), getenv)
		if p := props["socksProxyHost"]; p.value != want || props["socksProxyPort"].value != "1" {
			t.Errorf("%s: %v %v, want %s", tool, p, props["socksProxyPort"], want)
		}
	}
	env["_JAVA_OPTIONS"] = "-DsocksProxyHost=late.example"
	for _, tool := range []string{"leiningen", "clojure"} {
		if p := jvmProxyProperties(tool, t.TempDir(), t.TempDir(), getenv)["socksProxyHost"]; p.value != "late.example" || p.source != "_JAVA_OPTIONS" {
			t.Errorf("%s: _JAVA_OPTIONS wins: %v", tool, p)
		}
	}
}

// sbt's runner puts JAVA_OPTS first, with .jvmopts appended, then
// .sbtopts and SBT_OPTS (from the scripts of 1.9.6, 1.11.7 and 1.12.0);
// sbt.bat reads SBT_OPTS only without .sbtopts (#158).
func TestSbtOptionsOrder(t *testing.T) {
	saved := sbtRunnerVersion
	t.Cleanup(func() { sbtRunnerVersion = saved })
	sbtRunnerVersion = func(string) string { return "" }
	env := map[string]string{"JAVA_OPTS": "-Da=javaopts -Db=javaopts -Dc=javaopts"}
	getenv := func(k string) string { return env[k] }
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".jvmopts": "-Db=jvmopts -Dc=jvmopts\n"})
	props := jvmProxyProperties("sbt", dir, t.TempDir(), getenv)
	if got := props["a"].value + " " + props["b"].value; got != "javaopts jvmopts" {
		t.Errorf(".jvmopts over JAVA_OPTS: %q", got)
	}
	writeFiles(t, dir, map[string]string{".sbtopts": "-J-Dc=sbtopts\n"})
	env["SBT_OPTS"] = "-Dc=sbtoptsenv"
	want := "sbtoptsenv"
	if runtime.GOOS == "windows" {
		want = "sbtopts"
	}
	if got := jvmProxyProperties("sbt", dir, t.TempDir(), getenv)["c"].value; got != want {
		t.Errorf("SBT_OPTS and .sbtopts: %q, want %q", got, want)
	}
}

// sbt.bat takes the first word of each line of .jvmopts and .sbtopts, as
// its bare for /F does, skipping ";" and "#" lines (from the scripts of
// 1.9.7, 1.10.0, 1.11.7, 1.12.0 and 2.1.3; not run on Windows) (#183).
func TestSbtBatWords(t *testing.T) {
	data := "-Da=1 -Db=2\r\n\t -Dc=3\t-Dd=4\n\n   \n#-De=5\n  # -Df=6\n;-Dg=7\n-Dh=8 # x\n-J-Di=9"
	want := []string{"-Da=1", "-Dc=3", "-Dh=8", "-J-Di=9"}
	if got := sbtBatWords([]byte(data)); !slices.Equal(got, want) {
		t.Errorf("words %q, want %q", got, want)
	}
	if got := sbtBatWords([]byte("# only\n\n")); got != nil {
		t.Errorf("words %q, want none", got)
	}
}

// On Windows a .sbtopts without an option leaves SBT_OPTS in use, and only
// the first word of a .jvmopts line is read (#183).
func TestSbtBatOptionFiles(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("sbt.bat runs on Windows")
	}
	saved := sbtRunnerVersion
	t.Cleanup(func() { sbtRunnerVersion = saved })
	sbtRunnerVersion = func(string) string { return "" }
	env := map[string]string{"SBT_OPTS": "-Dc=sbtoptsenv"}
	getenv := func(k string) string { return env[k] }
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".jvmopts": "-Da=jvmopts -Db=jvmopts\n", ".sbtopts": "# -Dc=sbtopts\n"})
	props := jvmProxyProperties("sbt", dir, t.TempDir(), getenv)
	if props["a"].value != "jvmopts" || props["b"].value != "" || props["c"].value != "sbtoptsenv" {
		t.Errorf("properties %+v", props)
	}
}
