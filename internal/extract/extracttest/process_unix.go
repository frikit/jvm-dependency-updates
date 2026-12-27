//go:build unix

package extracttest

import (
	"errors"
	"syscall"
	"time"
)

// ProcessEnds reports whether the process pid, not a child of this one, ends
// within d. Its new parent reaps it at once.
func ProcessEnds(pid int, d time.Duration) bool {
	for end := time.Now().Add(d); ; time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}
