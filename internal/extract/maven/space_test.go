package maven

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// The project, its wrapper (mvnw.cmd on Windows) and the effective POM output
// all live under paths with spaces.
func TestIntegrationWrapperInPathWithSpaces(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 for real Maven")
	}
	dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", "maven-boot"))
	gen := exec.Command("mvn", "-q", "-B", "wrapper:wrapper")
	gen.Dir = dir
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("mvn wrapper:wrapper: %v\n%s", err, out)
	}
	if runtime.GOOS == "windows" {
		if got, want := mavenCommand(dir, "", runtime.GOOS), filepath.Join(dir, "mvnw.cmd"); got != want {
			t.Fatalf("command %q, want %q", got, want)
		}
	} else if got := mavenCommand(dir, "", runtime.GOOS); got != "./mvnw" {
		t.Fatalf("command %q, want ./mvnw", got)
	}
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != dir || len(p.Modules) != 1 {
		t.Fatalf("incorrect model: %+v", p)
	}
	var artifacts []string
	for _, d := range p.Modules[0].Dependencies {
		artifacts = append(artifacts, d.Artifact)
	}
	for _, want := range []string{"spring-boot-starter-web", "apache-maven"} {
		if !slices.Contains(artifacts, want) {
			t.Errorf("%s missing from %v", want, artifacts)
		}
	}
}
