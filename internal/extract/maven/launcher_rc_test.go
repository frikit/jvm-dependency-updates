package maven

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The Maven that --command names reads its own system rc files, not those
// of the mvn on PATH (Homebrew's sources $HOMEBREW_PREFIX/etc/mavenrc):
// MAVEN_ARGS and JAVA_HOME set there belong to the other Maven, for the
// command jvmup runs, the static fallback and the build's JDK (#44).
func TestLauncherRCFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Unix mvn script")
	}
	root, home, etc, onPath, selected := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MAVEN_SKIP_RC", "")
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("JAVA_HOME", "")
	rc := filepath.Join(etc, "mavenrc")
	other := filepath.Join(etc, "other-settings.xml")
	selectedRC := filepath.Join(etc, "selected-mavenrc")
	writeTree(t, etc, map[string]string{"mavenrc": "MAVEN_ARGS=\"-s " + other + "\"\nJAVA_HOME=/opt/other-jdk\nMAVEN_OPTS=-Dlib.version=2\n", "other-settings.xml": "<settings/>",
		"selected-mavenrc": "MAVEN_OPTS=-Dlib.version=1\n"})
	writeTree(t, onPath, map[string]string{filepath.Join("bin", "mvn"): "#!/bin/sh\n. " + rc + "\n", filepath.Join("conf", "settings.xml"): "<settings/>"})
	writeTree(t, selected, map[string]string{filepath.Join("bin", "mvn"): "#!/bin/sh\n. " + selectedRC + "\n", filepath.Join("conf", "settings.xml"): "<settings/>"})
	if err := os.Chmod(filepath.Join(onPath, "bin", "mvn"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(onPath, "bin"))
	command := filepath.Join(selected, "bin", "mvn")
	user := filepath.Join(home, ".m2", "settings.xml")

	if got := findSettings(root, home, "3.9.9", nil, command); got.User != user || len(got.Args) != 0 {
		t.Errorf("settings for --command: %+v, want %s", got, user)
	}
	if got := findSettings(root, home, "3.9.9", nil, "mvn"); got.User != other {
		t.Errorf("settings for the mvn on PATH: %+v, want %s", got, other)
	}
	if env := defaultSessionEnv(root, "3.9.9", nil, command); env.settingsFiles[1] != user || env.javaHome != "" {
		t.Errorf("static fallback: settings %q, JAVA_HOME %q", env.settingsFiles, env.javaHome)
	}
	if b := buildConfig(nil, nil, root, command); b == nil || b.ProxyProperties["java.home"] != "" {
		t.Errorf("build config %+v", b)
	}
	if b := buildConfig(nil, nil, root, "mvn"); b == nil || b.ProxyProperties["java.home"] != "/opt/other-jdk" {
		t.Errorf("build config of the mvn on PATH %+v", b)
	}
	// The static fallback reads MAVEN_OPTS of the same rc files (#44).
	if s := newSession(root, "3.9.9", defaultSessionEnv(root, "3.9.9", nil, command)); s.system["lib.version"] != "1" {
		t.Errorf("static fallback: lib.version %q, want 1", s.system["lib.version"])
	}
	// A wrapper's Maven (mvnw, then Apache Maven's bin/mvn) sources Apache
	// Maven's rc files, not those of the mvn on PATH, also when mvn -v did
	// not run (a pinned wrapper) (#44).
	wrapped := t.TempDir()
	writeTree(t, wrapped, map[string]string{"mvnw": "#!/bin/sh\n", filepath.Join(".mvn", "wrapper", "maven-wrapper.properties"): "distributionUrl=https://repo.example/apache-maven-3.9.9-bin.zip\n"})
	if got := findSettings(wrapped, home, "3.9.9", nil, "./mvnw"); got.User != user || len(got.Args) != 0 {
		t.Errorf("settings for the wrapper: %+v, want %s", got, user)
	}
	if s := newSession(wrapped, "3.9.9", defaultSessionEnv(wrapped, "3.9.9", nil, "./mvnw")); s.system["lib.version"] != "" {
		t.Errorf("wrapper's static fallback: lib.version %q", s.system["lib.version"])
	}
	// --command naming another launcher in a wrapper project: its own rc
	// files, also when it is not bin/mvn of an installation (#44).
	shim := filepath.Join(etc, "shim", "mvn")
	writeTree(t, etc, map[string]string{filepath.Join("shim", "mvn"): "#!/bin/sh\n. " + rc + "\n"})
	if got := findSettings(wrapped, home, "3.9.9", nil, shim); got.User != other {
		t.Errorf("settings for --command %s: %+v, want %s", shim, got, other)
	}
	// The wrapper's distribution, once installed: its bin/mvn's rc files.
	userHome := t.TempDir()
	t.Setenv("MAVEN_USER_HOME", userHome)
	writeTree(t, userHome, map[string]string{
		filepath.Join("wrapper", "dists", "apache-maven-3.9.9", "abc", "conf", "settings.xml"): "<settings/>",
		filepath.Join("wrapper", "dists", "apache-maven-3.9.9", "abc", "bin", "mvn"):           "#!/bin/sh\n. " + selectedRC + "\n",
	})
	if s := newSession(wrapped, "3.9.9", defaultSessionEnv(wrapped, "3.9.9", nil, "./mvnw")); s.system["lib.version"] != "1" {
		t.Errorf("installed wrapper distribution: lib.version %q, want 1", s.system["lib.version"])
	}
}

// --command may be a link with another name to an installation's bin/mvn
// (/opt/bin/mvn-corp): the installation is the link's target, and the
// command stays in the model's build config even when neither the Maven
// home nor JAVA_HOME is known, so the lookups read its rc files (#44).
func TestCommandLinkToInstallation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	t.Setenv("JAVA_HOME", "")
	t.Setenv("MAVEN_SKIP_RC", "true")
	root, install, links := t.TempDir(), t.TempDir(), t.TempDir()
	writeTree(t, install, map[string]string{filepath.Join("bin", "mvn"): "#!/bin/sh\n", filepath.Join("conf", "settings.xml"): "<settings/>"})
	link := filepath.Join(links, "mvn-corp")
	if err := os.Symlink(filepath.Join(install, "bin", "mvn"), link); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(install)
	if got := mavenHome(nil, root, link); got != want {
		t.Errorf("Maven home of the link %q, want %q", got, want)
	}
	other := filepath.Join(links, "mvn-other")
	writeTree(t, links, map[string]string{"mvn-other": "#!/bin/sh\n"})
	if b := StaticBuildConfig(root, other); b == nil || b.MavenCommand != other || b.MavenHome != "" {
		t.Errorf("build config %+v, want the command kept", b)
	}
}

// A build whose Maven runs on a Java before 17 is read as any other, with
// one project warning, by the version mvn -v said, also when Maven fails,
// or, for a wrapper that names the Maven version, by the release file of
// JAVA_HOME (#203).
func TestOldJavaWarning(t *testing.T) {
	warnings := func(p *model.Project) int {
		n := 0
		for _, w := range p.Warnings {
			if strings.Contains(w, "jvmup supports Java 17 and later") {
				n++
			}
		}
		return n
	}
	for v, want := range map[string]int{"1.8.0_514": 1, "11.0.25": 1, "16": 1, "17.0.2": 0, "17-ea": 0, "21.0.13.1": 0, "25+36": 0, "": 0, "x": 0} {
		for _, tc := range []struct {
			fail   string
			export bool // jvmup export: no build config, the same warning (#222)
		}{{"", false}, {"[ERROR] failed\n", false}, {"", true}, {"[ERROR] failed\n", true}} {
			fail := tc.fail
			root, command, _ := fakeMavenBuild(t, nil)
			t.Setenv("JVMUP_FAKE_VERSION", "3.9.16")
			t.Setenv("JVMUP_FAKE_SETTINGS", "<settings/>")
			t.Setenv("JVMUP_FAKE_HOME", "/opt/maven\nJava version: "+v+", vendor: Example, runtime: /jdk")
			t.Setenv("JVMUP_FAKE_FAIL", fail)
			p, err := (Extractor{}).Extract(t.Context(), root, extract.Options{Command: command, SkipBuildConfig: tc.export})
			var partial *extract.PartialError
			if errors.As(err, &partial) == (fail == "") {
				t.Fatalf("Java %q, failure %q: %v", v, fail, err)
			}
			if partial != nil {
				p = partial.Project
			}
			if n := warnings(p); n != want || (p.Build == nil) != tc.export || p.Build != nil && p.Build.MavenJavaVersion != v {
				t.Errorf("Java %q, failure %q, export %v: %d warnings, want %d; build config %v; %q", v, fail, tc.export, n, want, p.Build, p.Warnings)
			}
		}
	}

	root, jdk := t.TempDir(), t.TempDir()
	writeTree(t, jdk, map[string]string{"release": "JAVA_VERSION=\"1.8.0_514\"\n"})
	t.Setenv("JAVA_HOME", jdk)
	if w := oldJavaWarning(nil, root, "3.9.16", "./mvnw"); len(w) != 1 || !strings.Contains(w[0], "Java 1.8.0_514;") {
		t.Errorf("wrapper: %q", w)
	}
}
