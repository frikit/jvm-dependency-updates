package gradle

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// A system property the build reads is masked with the value the JVM
// sees: _JAVA_OPTIONS wins over GRADLE_OPTS, as the JVM reads it after
// its command line (#158).
func TestMaskBuildReadsJavaOptions(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir, userHome := t.TempDir(), t.TempDir()
	t.Setenv("GRADLE_USER_HOME", userHome)
	t.Setenv("JAVA_TOOL_OPTIONS", "")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("JAVA_OPTS", "")
	t.Setenv("GRADLE_OPTS", "-Dcorp.pw=Opts-Valu3-158")
	t.Setenv("_JAVA_OPTIONS", "-Dcorp.pw=Late-Valu3-158")
	if err := os.WriteFile(filepath.Join(dir, "build.gradle"), []byte(`def pw = System.getProperty("corp.pw")`), 0o644); err != nil {
		t.Fatal(err)
	}
	maskBuildReads(dir, dir)
	if got, want := redact.Values("Late-Valu3-158"), "***"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
