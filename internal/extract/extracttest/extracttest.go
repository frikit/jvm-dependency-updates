// Package extracttest holds helpers for the exporters' integration tests. Only
// test files import it.
package extracttest

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// buildOutputs are directories that a build tool writes into a fixture; they
// are not copied.
var buildOutputs = map[string]bool{
	"out": true, "target": true, "build": true, ".gradle": true,
	".bsp": true, ".bloop": true, ".metals": true, ".idea": true,
}

// CopyWithSpaces copies the fixture directory src into a directory whose path
// contains spaces, points the temporary directory (where the exporters write
// their files) at another such directory, and returns the copy. Launchers such
// as gradlew.bat, mvnw.cmd, mill.bat and sbt.bat must pass these paths
// through unchanged.
//
// Cleanup is best effort: a build tool daemon may still hold files in the
// copy, and Windows does not let us remove them.
func CopyWithSpaces(t *testing.T, src string) string {
	t.Helper()
	src, err := filepath.Abs(src)
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp("", "jvmup space ")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	// Build tools report canonical paths (/private/var on macOS, long names
	// instead of RUNNER~1 on Windows).
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(base, "tmp dir")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(v, tmp)
	}
	dst := filepath.Join(base, "build dir", filepath.Base(src))
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir() && buildOutputs[d.Name()]:
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		case !d.Type().IsRegular():
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// RealMill prepares a test that runs the Mill command bin in dir: the
// daemon's state stays in dir/out (a MILL_OUTPUT_DIR of the developer's
// would share it with other builds), and the daemon is stopped when the test
// ends, before the folder is removed. The stop is bounded: a child of
// mill.bat that keeps the output open does not hold the suite. A go test
// -timeout panic skips the stop; that daemon stops itself once idle
// (testcache sets MILL_SERVER_TIMEOUT_MILLIS).
func RealMill(t *testing.T, dir, bin string) {
	t.Setenv("MILL_OUTPUT_DIR", "")
	os.Unsetenv("MILL_OUTPUT_DIR")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := extract.Command(ctx, dir, bin, "shutdown")
		cmd.WaitDelay = 10 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("mill shutdown in %s: %v\n%s", dir, err, out)
		}
	})
}
