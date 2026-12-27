//go:build unix

package extract

import (
	"errors"
	"os/exec"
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

// The tool gets a session of its own, not only a process group: a build that
// reads the terminal would be stopped in one, and jvmup would hang (#286).
func TestKillTreeSession(t *testing.T) {
	cmd := exec.Command("true")
	killTree(cmd)
	if a := cmd.SysProcAttr; a == nil || !a.Setsid || a.Setpgid {
		t.Errorf("SysProcAttr %+v, want Setsid alone", a)
	}
}
