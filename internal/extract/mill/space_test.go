package mill

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// The project and its launcher (mill.bat on Windows, copied from the Mill on
// PATH) live under a path with spaces.
func TestIntegrationLauncherInPathWithSpaces(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", "mill-basic"))
	installed, err := exec.LookPath("mill")
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "mill")
	if runtime.GOOS == "windows" {
		launcher += ".bat"
	}
	data, err := os.ReadFile(installed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if got := millCommand(dir, "", runtime.GOOS); got != launcher {
			t.Fatalf("command %q, want %q", got, launcher)
		}
	}
	t.Cleanup(func() { stopDaemon(dir) })
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != dir {
		t.Errorf("root %q, want %q", p.Root, dir)
	}
	got := map[string]string{}
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			got[d.Group+":"+d.Artifact] = d.Kind
		}
	}
	for coord, kind := range map[string]string{
		"org.typelevel:cats-core_2.13":     "library",
		"com.goyeau:mill-scalafix_mill1_3": "plugin",
	} {
		if got[coord] != kind {
			t.Errorf("%s: got kind %q, want %q", coord, got[coord], kind)
		}
	}
}

// stopDaemon asks the Mill daemon of dir to exit, so its files can be removed.
func stopDaemon(dir string) {
	cmd := exec.Command(millCommand(dir, "", runtime.GOOS), "shutdown")
	cmd.Dir = dir
	cmd.Run()
}
