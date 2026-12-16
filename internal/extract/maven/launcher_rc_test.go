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
	writeTree(t, etc, map[string]string{"mavenrc": "MAVEN_ARGS=\"-s " + other + "\"\nJAVA_HOME=/opt/other-jdk\n", "other-settings.xml": "<settings/>"})
	writeTree(t, onPath, map[string]string{filepath.Join("bin", "mvn"): "#!/bin/sh\n. " + rc + "\n", filepath.Join("conf", "settings.xml"): "<settings/>"})
	writeTree(t, selected, map[string]string{filepath.Join("bin", "mvn"): "#!/bin/sh\n", filepath.Join("conf", "settings.xml"): "<settings/>"})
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
}
