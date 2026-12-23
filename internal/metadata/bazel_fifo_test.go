//go:build unix

package metadata

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Bazel stops at the lock file before it downloads anything: with the
// lock file's stop jvmup does not read $NETRC, which could be a FIFO that
// no one writes (#118).
func TestBazelLockStopReadsNoNetrc(t *testing.T) {
	unsetEnv(t, "USE_BAZEL_FALLBACK_VERSION", "BAZELRC")
	t.Setenv("USE_BAZEL_VERSION", "9.3.3")
	fifo := filepath.Join(t.TempDir(), "netrc")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no FIFO:", err)
	}
	t.Setenv("NETRC", fifo)
	const lockStop = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel."
	done := make(chan error, 1)
	go func() {
		_, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: t.TempDir(), Stop: lockStop})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != lockStop {
			t.Errorf("error %v, want %q", err, lockStop)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("readSettings read $NETRC")
	}
}
