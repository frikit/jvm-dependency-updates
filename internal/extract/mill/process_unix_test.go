//go:build unix

package mill

import (
	"errors"
	"syscall"
	"testing"
	"time"
)

// processEnds reports whether the process pid, not a child of this one, ends
// within d. Its new parent reaps it at once.
func processEnds(pid int, d time.Duration) bool {
	for end := time.Now().Add(d); ; time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// treeStopsAfterExit reports whether killTree stops the processes of a
// command once its launcher has exited: on Unix, by their process group.
func treeStopsAfterExit(*testing.T) bool { return true }
