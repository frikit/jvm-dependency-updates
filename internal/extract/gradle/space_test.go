package gradle

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// The project, its wrapper (gradlew.bat on Windows) and the init script all
// live under paths with spaces.
func TestIntegrationWrapperInPathWithSpaces(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", "gradle-groovy"))
	gen := exec.Command("gradle", "--no-daemon", "-q", "wrapper")
	gen.Dir = dir
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gradle wrapper: %v\n%s", err, out)
	}
	wrapper := filepath.Join(dir, "gradlew")
	if runtime.GOOS == "windows" {
		wrapper += ".bat"
	}
	if got, _ := gradleCommand(dir, "", runtime.GOOS); got != wrapper {
		t.Fatalf("command %q, want %q", got, wrapper)
	}
	// The tests' Gradle user home (isolateHome) has no distribution.
	seedWrapper(t, dir, os.Getenv("GRADLE_USER_HOME"))
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != dir {
		t.Errorf("root %q, want %q", p.Root, dir)
	}
	for _, m := range p.Modules {
		if m.Name == ":" {
			wantDependency(t, m, "com.google.guava", "guava", "32.0.0-jre", "api,testImplementation", "library")
			return
		}
	}
	t.Errorf("no root module in %+v", p.Modules)
}
