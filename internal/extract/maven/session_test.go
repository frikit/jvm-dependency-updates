package maven

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// -D and -P as Maven's command line takes them: -Dk=v, -D k=v, --define,
// a name alone set to true; -P lists, with !id and -id to deactivate and
// +id and ?id to activate.
func TestCommandLine(t *testing.T) {
	defines, active, inactive := commandLine([]string{
		"-Drevision=1.0.0", "-D", "sha1=abc", "--define", "flag", "--define=a=b=c", "-D=x", "-B",
		"-Pci,!slow", "-P", " +fast , -old,?maybe,", "--activate-profiles", "x", "--activate-profiles=y", "-Dlast=1 -Dnot=2",
	})
	want := [][2]string{{"revision", "1.0.0"}, {"sha1", "abc"}, {"flag", "true"}, {"a", "b=c"}, {"last", "1 -Dnot=2"}}
	if !slices.Equal(defines, want) {
		t.Errorf("defines %q", defines)
	}
	if !slices.Equal(active, []string{"ci", "fast", "maybe", "x", "y"}) || !slices.Equal(inactive, []string{"slow", "old"}) {
		t.Errorf("active %q inactive %q", active, inactive)
	}
	// A dangling option takes nothing.
	if d, a, _ := commandLine([]string{"-D"}); d != nil || a != nil {
		t.Errorf("dangling: %q %q", d, a)
	}
	if _, a, _ := commandLine([]string{"-P"}); a != nil {
		t.Errorf("dangling -P: %q", a)
	}
}

const mvnV = `Apache Maven 3.10.3 (4234abdc589185140e07bdddc1df8641e20288df)
Maven home: /opt/maven
Java version: 21.0.13.1, vendor: Eclipse Adoptium, runtime: /jdk/21
Default locale: en_GB, platform encoding: UTF-8, time zone: Europe/London
OS name: "mac os x", version: "27.2.1", arch: "aarch64", family: "mac"
`

func TestParseRuntime(t *testing.T) {
	rt := parseRuntime([]byte(mvnV))
	want := mavenRuntime{version: "3.10.3", home: "/opt/maven", javaVersion: "21.0.13.1", javaHome: "/jdk/21", javaVendor: "Eclipse Adoptium", osName: "mac os x", osVersion: "27.2.1", osArch: "aarch64"}
	if rt == nil || *rt != want {
		t.Errorf("got %+v", rt)
	}
	// Windows line ends; -q prints the version line only.
	if rt := parseRuntime([]byte(strings.ReplaceAll(mvnV, "\n", "\r\n"))); rt == nil || rt.home != "/opt/maven" || rt.javaHome != "/jdk/21" {
		t.Errorf("CRLF: %+v", rt)
	}
	// A vendor with a comma in its name.
	if rt := parseRuntime([]byte(strings.Replace(mvnV, "Eclipse Adoptium", "Azul Systems, Inc.", 1))); rt == nil || rt.javaVendor != "Azul Systems, Inc." || rt.javaHome != "/jdk/21" {
		t.Errorf("vendor: %+v", rt)
	}
	if rt := parseRuntime([]byte("Apache Maven 3.9.9\n")); rt == nil || rt.version != "3.9.9" || rt.javaVersion != "" {
		t.Errorf("quiet: %+v", rt)
	}
	// Maven 3.6.3 prints the version line in bold, also with -B to a pipe.
	if rt := parseRuntime([]byte("\x1b[1mApache Maven 3.6.3 (cecedd343002696d0abb50b32b541b8a6ba2883f)\x1b[m\nMaven home: /opt/maven\n")); rt == nil || rt.version != "3.6.3" || rt.home != "/opt/maven" {
		t.Errorf("bold: %+v", rt)
	}
	// Maven 3.3.9 prints the Java home on a line of its own (#110).
	old := "Apache Maven 3.3.9 (bb52d8502b132ec0a5a3f4c09453c07478323dc5; 2015-11-10T16:41:47+00:00)\r\nMaven home: /opt/maven\r\nJava version: 1.8.0_402, vendor: Example\r\nJava home: /jdk/8/jre\r\n"
	if rt := parseRuntime([]byte(old)); rt == nil || rt.javaVersion != "1.8.0_402" || rt.javaHome != "/jdk/8/jre" {
		t.Errorf("Maven 3.3.9: %+v", rt)
	} else if b := buildConfig(nil, rt, t.TempDir(), "mvn"); b == nil || b.MavenJavaVersion != "1.8.0_402" {
		t.Errorf("Maven 3.3.9 build config: %+v", b)
	}
	if rt := parseRuntime([]byte("Error: JAVA_HOME is not defined correctly.")); rt != nil {
		t.Errorf("no Maven: %+v", rt)
	}
}

// The session reads -D and -P from .mvn/maven.config and MAVEN_ARGS (which
// wins), the JVM's properties from jvm.config and MAVEN_OPTS, the
// environment, and settings.xml: the local repository and the profiles.
func TestNewSession(t *testing.T) {
	// The JVM's options set user.home too; a developer's must not move
	// the default repository.
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	root := t.TempDir()
	home := t.TempDir()
	for _, k := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"} {
		t.Setenv(k, "")
	}
	writePOMs(t, root, map[string]string{
		".mvn/maven.config": "-Drevision=1.0.0\n-Dfrom.config=c\n-Dpath=${user.home}/x\n-Pci,!slow\n",
		".mvn/jvm.config":   "-Dfrom.jvm=j",
	})
	writePOMs(t, home, map[string]string{
		"global.xml": `<settings><localRepository>/global/repo</localRepository>
<profiles><profile><id>shared</id><properties><who>global</who></properties></profile><profile><id>g</id></profile></profiles>
<activeProfiles><activeProfile>g</activeProfile></activeProfiles></settings>`,
		"user.xml": `<settings><localRepository>${user.home}/repo</localRepository>
<profiles><profile><id>shared</id><properties><who>user</who><where>${env.JVMUP_WHERE}</where></properties>
<repositories><repository><id> r </id><url> https://r.example/${who} </url></repository></repositories></profile></profiles>
<activeProfiles><activeProfile>shared</activeProfile></activeProfiles></settings>`,
	})
	t.Setenv("MAVEN_ARGS", "-Dfrom.config=args -Psnap")
	optsHome := filepath.Join(home, "opts")
	t.Setenv("MAVEN_OPTS", "-Duser.home="+optsHome+" -Dfrom.opts=o")
	env := sessionEnv{home: home, goos: "linux", goarch: "amd64", environ: []string{"JVMUP_WHERE=here", "Path=/bin", "BROKEN"},
		settingsFiles: []string{filepath.Join(home, "global.xml"), filepath.Join(home, "user.xml"), filepath.Join(home, "missing.xml")},
		runtime:       parseRuntime([]byte(mvnV))}
	s := newSession(root, "", env)
	wantUser := properties{"revision": "1.0.0", "from.config": "args", "path": optsHome + "/x"}
	if !maps.Equal(s.user, wantUser) {
		t.Errorf("user %q", s.user)
	}
	for k, v := range map[string]string{
		"from.jvm": "j", "from.opts": "o", "user.home": optsHome, "env.JVMUP_WHERE": "here", "env.Path": "/bin",
		"java.version": "21.0.13.1", "java.home": "/jdk/21", "maven.version": "3.10.3", "maven.home": "/opt/maven",
		"revision": "1.0.0", "path.separator": ":", "user.dir": root,
	} {
		if s.system[k] != v {
			t.Errorf("system %s = %q, want %q", k, s.system[k], v)
		}
	}
	if s.env["JVMUP_WHERE"] != "here" || len(s.unknown) != 0 || s.os["os.name"] != "mac os x" || !s.started {
		t.Errorf("env %q unknown %v os %v", s.env, s.unknown, s.os)
	}
	if !maps.Equal(s.active, map[string]bool{"ci": true, "snap": true, "g": true, "shared": true}) || !maps.Equal(s.inactive, map[string]bool{"slow": true}) {
		t.Errorf("active %v inactive %v", s.active, s.inactive)
	}
	// The user file wins: its localRepository, and its profile over the
	// global one with the same id.
	if s.localRepo != optsHome+"/repo" {
		t.Errorf("local repository %q", s.localRepo)
	}
	var ids []string
	for _, p := range s.settingsProfiles {
		ids = append(ids, p.ID)
	}
	if !slices.Equal(ids, []string{"shared", "g"}) {
		t.Fatalf("profiles %q", ids)
	}
	shared := s.settingsProfiles[0]
	if len(shared.Properties.Entries) != 2 || shared.Properties.Entries[1].Value != "here" ||
		!slices.Equal(shared.Repositories, []repository{{ID: "r", URL: "https://r.example/${who}"}}) {
		t.Errorf("shared %+v", shared)
	}

	// -Dmaven.repo.local wins over settings.xml, and a relative path is the
	// project's; on Windows the environment's names are upper case.
	t.Setenv("MAVEN_ARGS", "-Dmaven.repo.local=repo")
	env.goos = "windows"
	s = newSession(root, "", env)
	if s.localRepo != filepath.Join(root, "repo") || s.system["env.PATH"] != "/bin" || s.pathSep != ";" || s.system["file.separator"] != `\` {
		t.Errorf("windows: repo %q env %q", s.localRepo, s.system["env.PATH"])
	}
	// MAVEN_OPTS sets it as a system property, and the default is
	// ~/.m2/repository.
	t.Setenv("MAVEN_ARGS", "")
	optsRepo := filepath.Join(home, "opts-repo")
	t.Setenv("MAVEN_OPTS", "-Dmaven.repo.local="+optsRepo)
	env.settingsFiles = nil
	if s := newSession(root, "", env); s.localRepo != optsRepo {
		t.Errorf("MAVEN_OPTS repo %q", s.localRepo)
	}
	t.Setenv("MAVEN_OPTS", "")
	if s := newSession(root, "", env); s.localRepo != filepath.Join(home, ".m2", "repository") {
		t.Errorf("default repo %q", s.localRepo)
	}
	// The JVM's own variables set system properties too, user.home among
	// them (#142).
	toolHome := filepath.Join(home, "tool-home")
	t.Setenv("JAVA_TOOL_OPTIONS", "-Duser.home="+toolHome)
	if s := newSession(root, "", env); s.localRepo != filepath.Join(toolHome, ".m2", "repository") {
		t.Errorf("JAVA_TOOL_OPTIONS user.home: repo %q", s.localRepo)
	}
}

// JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS set system properties of Maven's
// JVM, which activate profiles (observed with Maven 3.10.3); the Java that
// mvn -v reports decides whether JDK_JAVA_OPTIONS counts (#125).
func TestNewSessionJVMOptions(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_OPTS", "")
	t.Setenv("JAVA_TOOL_OPTIONS", "-Dfrom.tool=t")
	t.Setenv("JDK_JAVA_OPTIONS", "-Dfrom.jdk=j")
	env := sessionEnv{home: home, goos: "linux", goarch: "amd64", runtime: parseRuntime([]byte(mvnV))}
	s := newSession(root, "", env)
	if s.system["from.tool"] != "t" || s.system["from.jdk"] != "j" {
		t.Errorf("Java 21: %q, %q", s.system["from.tool"], s.system["from.jdk"])
	}
	env.runtime = parseRuntime([]byte(strings.Replace(mvnV, "21.0.13.1", "1.8.0_402", 1)))
	s = newSession(root, "", env)
	if s.system["from.tool"] != "t" || s.system["from.jdk"] != "" {
		t.Errorf("Java 8: %q, %q", s.system["from.tool"], s.system["from.jdk"])
	}
}

// Maven before 3.9 splits maven.config at white space and ignores
// MAVEN_ARGS; 3.9 and later, and an unknown version, read one option per
// line and take MAVEN_ARGS.
func TestNewSessionMavenConfigFormat(t *testing.T) {
	root := t.TempDir()
	writePOMs(t, root, map[string]string{".mvn/maven.config": "-Drevision=1.0.0 -Dsha1=abc\n"})
	t.Setenv("MAVEN_ARGS", "-Dargs=1")
	t.Setenv("MAVEN_OPTS", "")
	for _, tc := range []struct {
		maven, wrapper string
		want           properties
	}{
		{"3.10.3", "", properties{"revision": "1.0.0 -Dsha1=abc", "args": "1"}},
		{"3.8.8", "", properties{"revision": "1.0.0", "sha1": "abc"}},
		{"", "3.6.3", properties{"revision": "1.0.0", "sha1": "abc"}},
		{"", "", properties{"revision": "1.0.0 -Dsha1=abc", "args": "1"}},
	} {
		env := sessionEnv{home: t.TempDir(), goos: "linux"}
		if tc.maven != "" {
			env.runtime = &mavenRuntime{version: tc.maven}
		}
		if s := newSession(root, tc.wrapper, env); !maps.Equal(s.user, tc.want) || s.mavenVersion != first(tc.maven, tc.wrapper) {
			t.Errorf("%s/%s: %q", tc.maven, tc.wrapper, s.user)
		}
	}
}

// Without mvn -v, the Java version comes from $JAVA_HOME/release and the
// OS from the Go runtime where Java's names are known; the rest is unknown.
func TestFallbackRuntime(t *testing.T) {
	javaHome := t.TempDir()
	writePOMs(t, javaHome, map[string]string{"release": "IMPLEMENTOR=\"x\"\nJAVA_VERSION=\"17.0.9\"\n"})
	for _, tc := range []struct {
		goos, goarch string
		want         mavenRuntime
	}{
		{"darwin", "arm64", mavenRuntime{javaVersion: "17.0.9", javaHome: javaHome, osName: "mac os x", osArch: "aarch64"}},
		{"darwin", "amd64", mavenRuntime{javaVersion: "17.0.9", javaHome: javaHome, osName: "mac os x", osArch: "x86_64"}},
		{"linux", "amd64", mavenRuntime{javaVersion: "17.0.9", javaHome: javaHome, osName: "linux", osArch: "amd64"}},
		{"windows", "amd64", mavenRuntime{javaVersion: "17.0.9", javaHome: javaHome}},
	} {
		if got := fallbackRuntime(sessionEnv{javaHome: javaHome, goos: tc.goos, goarch: tc.goarch}); *got != tc.want {
			t.Errorf("%s/%s: %+v", tc.goos, tc.goarch, got)
		}
	}
	s := newSession(t.TempDir(), "3.9.9", sessionEnv{home: t.TempDir(), goos: "windows"})
	if !s.unknown["java.version"] || !s.unknown["os.name"] || !s.unknown["os.version"] || s.started || s.mavenVersion != "3.9.9" {
		t.Errorf("unknown %v started %v version %q", s.unknown, s.started, s.mavenVersion)
	}
}

// The POM reader takes the global settings of the Maven mvn -v ran, which
// --command may name instead of the build's wrapper (#23), unless -gs
// names a file.
func TestSessionGlobalSettingsFollowTheRunningMaven(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAVEN_ARGS", "")
	mavenHome := t.TempDir()
	conf := filepath.Join(mavenHome, "conf", "settings.xml")
	writeTree(t, mavenHome, map[string]string{filepath.Join("conf", "settings.xml"): "<settings/>"})
	env := defaultSessionEnv(root, "3.10.3", &mavenRuntime{version: "3.10.3", home: mavenHome}, "mvn")
	if env.settingsFiles[0] != conf {
		t.Errorf("global settings %q, want %q", env.settingsFiles[0], conf)
	}
	env = defaultSessionEnv(root, "3.10.3", &mavenRuntime{version: "3.10.3", home: t.TempDir()}, "mvn")
	if env.settingsFiles[0] != "" {
		t.Errorf("global settings %q of a Maven home without one", env.settingsFiles[0])
	}
	gs := filepath.Join(root, "g.xml")
	writeTree(t, root, map[string]string{"g.xml": "<settings/>", filepath.Join(".mvn", "maven.config"): "-gs\ng.xml\n"})
	env = defaultSessionEnv(root, "3.10.3", &mavenRuntime{version: "3.10.3", home: mavenHome}, "mvn")
	if env.settingsFiles[0] != gs {
		t.Errorf("global settings %q, want %q", env.settingsFiles[0], gs)
	}
}

// When the .mvn/maven.config Maven reads cannot be read, Maven stops before
// it reads any settings file: the POM reader that stands in for it reads
// none either, also not ~/.m2/settings.xml, and the settings are described
// so (#179).
func TestSessionReadsNoSettingsWhenMavenConfigIsUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file the user cannot read")
	}
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_BASEDIR", "")
	module := filepath.Join(root, "app")
	writeTree(t, home, map[string]string{filepath.Join(".m2", "settings.xml"): "<settings><activeProfiles><activeProfile>p</activeProfile></activeProfiles></settings>"})
	writeTree(t, root, map[string]string{filepath.Join(".mvn", "maven.config"): "", filepath.Join("app", "pom.xml"): "<project/>"})
	if env := defaultSessionEnv(module, "3.10.3", nil, "mvn"); len(env.settingsFiles) != 2 {
		t.Fatalf("readable: settings %q", env.settingsFiles)
	}
	config := filepath.Join(root, ".mvn", "maven.config")
	if err := os.Chmod(config, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(config, 0o644) })
	if env := defaultSessionEnv(module, "3.10.3", nil, "mvn"); len(env.settingsFiles) != 0 {
		t.Errorf("unreadable: settings %q", env.settingsFiles)
	}
	if s := newSession(module, "3.10.3", defaultSessionEnv(module, "3.10.3", nil, "mvn")); s.active["p"] {
		t.Error("unreadable: a profile of ~/.m2/settings.xml is active")
	}
	if d := describeSettings(findSettings(module, home, "3.10.3", nil, "mvn")); !strings.Contains(d, "Maven stops on "+config) {
		t.Errorf("described as %q", d)
	}
}

// The system properties a dependency's POM may name: what mvn -v shows
// exactly (it prints the OS in lower case, as Java does not name it), the
// specification and class versions of its Java version, and the
// separators of the system Maven ran on.
func TestRuntimeProperties(t *testing.T) {
	want := model.JVMProperties{"maven.version": "3.10.3", "maven.home": "/opt/maven", "java.version": "21.0.13.1", "java.home": "/jdk/21",
		"java.vendor": "Eclipse Adoptium", "java.specification.version": "21", "java.vm.specification.version": "21", "java.class.version": "65.0",
		"os.name": "Mac OS X", "os.version": "27.2.1", "os.arch": "aarch64", "file.separator": "/", "path.separator": ":", "line.separator": "\n"}
	if got := runtimeProperties(parseRuntime([]byte(mvnV)), "darwin"); !maps.Equal(got, want) {
		t.Errorf("macOS: %v", got)
	}
	linux := strings.Replace(mvnV, `OS name: "mac os x", version: "27.2.1"`, `OS name: "linux", version: "6.5.0-1025-azure"`, 1)
	got := runtimeProperties(parseRuntime([]byte(linux)), "linux")
	if got["os.name"] != "Linux" || got["os.version"] != "" {
		t.Errorf("Linux: %v", got)
	}
	windows := strings.Replace(mvnV, `OS name: "mac os x"`, `OS name: "windows 11"`, 1)
	got = runtimeProperties(parseRuntime([]byte(windows)), "windows")
	if got["os.name"] != "" || got["file.separator"] != `\` || got["path.separator"] != ";" || got["line.separator"] != "\r\n" {
		t.Errorf("Windows: %v", got)
	}
	if got := runtimeProperties(parseRuntime([]byte("Apache Maven 3.9.9\n")), "linux"); got["maven.version"] != "3.9.9" || got["java.version"] != "" {
		t.Errorf("quiet: %v", got)
	}
	// 25-ea and 25+36 are feature 25; Java 8 and older (1.8.0_402) and a
	// version that is not a number give no specification version.
	for v, spec := range map[string]string{"25-ea": "25", "25+36": "25", "25.0.5.1": "25", "1.8.0_402": "", "x": "", "09": ""} {
		rt := &mavenRuntime{javaVersion: v}
		if got := runtimeProperties(rt, "linux"); got["java.specification.version"] != spec || spec != "" && got["java.class.version"] != map[string]string{"25": "69.0"}[spec] {
			t.Errorf("%s: %v", v, got)
		}
	}
	if got := runtimeProperties(nil, "linux"); got != nil {
		t.Errorf("Maven did not run: %v", got)
	}
	if b := buildConfig(nil, parseRuntime([]byte(mvnV)), t.TempDir(), ""); b == nil || b.MavenSystemProperties["java.version"] != "21.0.13.1" {
		t.Errorf("build config: %+v", b)
	}
}

// java.runtime.version, java.vm.version and java.vendor.version come from
// the release file of the JDK Maven ran in, as long as its JAVA_VERSION is
// the one mvn -v printed (checked against java -XshowSettings:properties
// of Temurin 21 and Liberica 25, which writes no IMPLEMENTOR_VERSION and
// has no java.vendor.version, #155).
func TestRuntimeReleaseProperties(t *testing.T) {
	jdk := t.TempDir()
	if err := os.WriteFile(filepath.Join(jdk, "release"), []byte(`IMPLEMENTOR="Eclipse Adoptium"
IMPLEMENTOR_VERSION="Temurin-21.0.13.1+2"
JAVA_RUNTIME_VERSION="21.0.13.1+2-LTS"
JAVA_VERSION="21.0.13.1"
JVM_VERSION="21.0.13.1+2-LTS"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := &mavenRuntime{javaVersion: "21.0.13.1", javaHome: jdk}
	got := runtimeProperties(rt, "linux")
	if got["java.runtime.version"] != "21.0.13.1+2-LTS" || got["java.vm.version"] != "21.0.13.1+2-LTS" || got["java.vendor.version"] != "Temurin-21.0.13.1+2" {
		t.Errorf("release: %v", got)
	}
	// Another JDK's release file, or none, gives none of them.
	for _, rt := range []*mavenRuntime{{javaVersion: "21.0.12", javaHome: jdk}, {javaVersion: "21.0.13.1", javaHome: t.TempDir()}, {javaVersion: "21.0.13.1"}} {
		if got := runtimeProperties(rt, "linux"); got["java.runtime.version"] != "" || got["java.vm.version"] != "" || got["java.vendor.version"] != "" {
			t.Errorf("%+v: %v", rt, got)
		}
	}
	liberica := t.TempDir()
	if err := os.WriteFile(filepath.Join(liberica, "release"), []byte("IMPLEMENTOR=\"BellSoft\"\nJAVA_RUNTIME_VERSION=\"25.0.5.1+5-LTS\"\nJAVA_VERSION=\"25.0.5.1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got = runtimeProperties(&mavenRuntime{javaVersion: "25.0.5.1", javaHome: liberica}, "linux")
	if _, ok := got["java.vendor.version"]; ok || got["java.runtime.version"] != "25.0.5.1+5-LTS" || got["java.vm.version"] != "" {
		t.Errorf("Liberica: %v", got)
	}
}
