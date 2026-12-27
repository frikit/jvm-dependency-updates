// Package extracttest holds helpers for the exporters' integration tests. Only
// test files import it.
package extracttest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// buildOutputs are directories that a build tool writes into a fixture; they
// are not copied.
var buildOutputs = map[string]bool{
	"out": true, "target": true, "build": true, ".gradle": true,
	".bsp": true, ".bloop": true, ".metals": true, ".idea": true,
}

// TempDir returns a new folder in the temporary folder, its name starting with
// prefix, for a test whose build tool may still write to it, or hold its
// files on Windows, when the test ends. The cleanup of t.TempDir then fails
// the test; this one is best effort: it tries for removeWait, and what is
// left goes once the test process has ended (testcache.RemoveAtExit), also
// when a go test -timeout panic or a signal skips the cleanup (#60, #199).
func TempDir(t *testing.T, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for end := time.Now().Add(removeWait); ; time.Sleep(50 * time.Millisecond) {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if time.Now().After(end) {
				t.Logf("%s is left until the test process ends: %v", dir, err)
				return
			}
		}
	})
	if err := testcache.RemoveAtExit(dir, "."); err != nil {
		t.Logf("%s is left if the test process ends early: %v", dir, err)
	}
	return dir
}

// removeWait is how long TempDir's cleanup tries to remove the folder.
var removeWait = 2 * time.Second

// GradleHome returns a new folder for a test to use as its Gradle user home
// (TempDir, StopGradle). Call it after t.TempDir: the project is then
// removed after its Gradle daemon has ended.
func GradleHome(t *testing.T) string {
	t.Helper()
	home := TempDir(t, "jvmup-gradle-home-")
	StopGradle(t, home)
	return home
}

// StopGradle has the test wait at its end for the Gradle daemons that ran
// with the Gradle user home home, a temporary one of the test's, never the
// developer's. Without a daemon (--no-daemon, org.gradle.daemon=false)
// Gradle still runs the build in a daemon of its own when the JVM options
// of the build, here the default ones, are not those of the gradle command.
// That daemon stops after the one build, but the command does not wait for
// it: it returns once it has the result, and only then does the daemon
// close and clean up its caches in the Gradle user home (#199). A daemon
// that has not ended after gradleWait is stopped (gradle --stop, which asks
// only the daemons of that home).
func StopGradle(t *testing.T, home string) {
	t.Helper()
	t.Cleanup(func() {
		if daemonsEnded(home, gradleWait) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := extract.Command(ctx, home, gradleCommand, "--gradle-user-home", home, "--stop")
		cmd.WaitDelay = 10 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("gradle --stop for %s: %v\n%s", home, err, out)
		}
		if !daemonsEnded(home, 30*time.Second) {
			t.Logf("a Gradle daemon of %s still runs", home)
		}
	})
}

// gradleWait is how long StopGradle waits for the daemons to end by
// themselves.
var gradleWait = 10 * time.Second

// gradleCommand is the Gradle that StopGradle runs, the one the tests run.
var gradleCommand = "gradle"

// daemonsEnded waits up to d for the Gradle daemons that ran with the Gradle
// user home home to end, and reports whether they have. Each has a log
// there named for its process ID, daemon/<version>/daemon-<pid>.out.log.
func daemonsEnded(home string, d time.Duration) bool {
	logs, _ := fs.Glob(os.DirFS(home), "daemon/*/daemon-*.out.log")
	for end := time.Now().Add(d); ; time.Sleep(20 * time.Millisecond) {
		logs = slices.DeleteFunc(logs, func(log string) bool {
			pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path.Base(log), "daemon-"), ".out.log"))
			return err != nil || !running(pid)
		})
		if len(logs) == 0 {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// running reports whether a process of this user's with the ID pid runs.
func running(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	// Windows finds only a process that is there, and takes no signal 0.
	return runtime.GOOS == "windows" || p.Signal(syscall.Signal(0)) == nil
}

// CopyWithSpaces copies the fixture directory src into a directory whose path
// contains spaces, points the temporary directory (where the exporters write
// their files) at another such directory, and returns the copy. Launchers such
// as gradlew.bat, mvnw.cmd, mill.bat and sbt.bat must pass these paths
// through unchanged.
//
// Cleanup is best effort (TempDir): a build tool daemon may still hold files
// in the copy, and Windows does not let us remove them.
func CopyWithSpaces(t *testing.T, src string) string {
	t.Helper()
	src, err := filepath.Abs(src)
	if err != nil {
		t.Fatal(err)
	}
	base := TempDir(t, "jvmup space ")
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

// BuildJvmup builds the jvmup command and returns its path, for a test that
// runs it as a user does, such as from a build tool's task.
func BuildJvmup(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "jvmup")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/frikit/jvm-dependency-updates/cmd/jvmup").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// RealMill prepares a test that runs the Mill command bin in dir: the
// daemon's state stays in dir/out (a MILL_OUTPUT_DIR of the developer's
// would share it with other builds), and a daemon started there is stopped
// when the test ends, before the folder is removed. The stop is bounded: a
// child of mill.bat that keeps the output open does not hold the suite.
// When no daemon was started there (no out/mill-daemon/processId, which
// every Mill 1.x daemon writes), nothing is run: mill shutdown would start
// a daemon, and compile the build, only to stop it (#83).
//
// A go test -timeout panic or a signal skips that stop (#55). So the daemon
// is also stopped once the test process has ended, and only then (#60): a
// test still running Mill near the deadline keeps its daemon. A daemon exits
// when its processId file (out/mill-daemon/processId in Mill 1.x) is gone,
// also in the middle of a command (a hung one is the usual cause of the
// timeout), and its launcher then ends with it; testcache.RemoveAtExit
// removes that file. A daemon left some other way stops itself once no
// client uses it (testcache sets MILL_SERVER_TIMEOUT_MILLIS); when the test
// process and that child are both killed, a later test process's child
// removes the file too.
func RealMill(t *testing.T, dir, bin string) {
	t.Setenv("MILL_OUTPUT_DIR", "")
	os.Unsetenv("MILL_OUTPUT_DIR")
	if err := testcache.RemoveAtExit(filepath.Join(dir, "out"), "*/processId"); err != nil {
		t.Logf("the Mill daemon in %s is not stopped if the test process ends early: %v", dir, err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(dir, "out", "mill-daemon", "processId")); errors.Is(err, fs.ErrNotExist) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := extract.Command(ctx, dir, bin, "shutdown")
		cmd.WaitDelay = 10 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("mill shutdown in %s: %v\n%s", dir, err, out)
		}
	})
}
