package extracttest

import (
	"os"
	"time"
)

// ProcessEnds reports whether the process pid, not a child of this one, ends
// within d.
func ProcessEnds(pid int, d time.Duration) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		// No such process: it has ended.
		return true
	}
	ended := make(chan struct{})
	go func() {
		p.Wait()
		p.Release()
		close(ended)
	}()
	select {
	case <-ended:
		return true
	case <-time.After(d):
		return false
	}
}
