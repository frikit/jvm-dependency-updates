package mill

import (
	"os"
	"time"
)

// processEnds reports whether the process pid, not a child of this one, ends
// within d.
func processEnds(pid int, d time.Duration) bool {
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
