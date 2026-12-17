package maven

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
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

// The lookups learn the Java version mvn -v reported, as Java 8 ignores
// JDK_JAVA_OPTIONS (#110).
func TestBuildConfigJavaVersion(t *testing.T) {
	root := t.TempDir()
	rt := &mavenRuntime{version: "3.9.16", javaVersion: "1.8.0_514", javaHome: filepath.Join(root, "jdk", "jre")}
	if b := buildConfig(nil, rt, root, "mvn"); b == nil || b.MavenJavaVersion != "1.8.0_514" || b.ProxyProperties["java.home"] != rt.javaHome {
		t.Errorf("build config %+v", b)
	}
	t.Setenv("JAVA_HOME", "")
	t.Setenv("MAVEN_SKIP_RC", "1")
	if b := buildConfig(nil, nil, root, "mvn"); b != nil && b.MavenJavaVersion != "" {
		t.Errorf("without mvn -v: %q", b.MavenJavaVersion)
	}
}
