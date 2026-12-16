package mill

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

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
	realMill(t, dir)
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

// stopDaemon asks the Mill daemon of dir to exit, so no daemon outlives the
// tests and the folder can be removed.
func stopDaemon(t *testing.T, dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := extract.Command(ctx, dir, millCommand(dir, "", runtime.GOOS), "shutdown").CombinedOutput(); err != nil {
		t.Logf("mill shutdown in %s: %v\n%s", dir, err, out)
	}
}

// fixture copies a Mill build of testdata to a folder of the test's own and
// stops the daemon the test starts there.
func fixture(t *testing.T, name string) string {
	dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", name))
	realMill(t, dir)
	return dir
}

// realMill prepares a test that runs the installed Mill in dir: the daemon's
// state stays in dir/out (a MILL_OUTPUT_DIR of the developer's would share it
// with other builds), and the daemon is stopped when the test ends.
func realMill(t *testing.T, dir string) {
	t.Setenv("MILL_OUTPUT_DIR", "")
	os.Unsetenv("MILL_OUTPUT_DIR")
	t.Cleanup(func() { stopDaemon(t, dir) })
}
