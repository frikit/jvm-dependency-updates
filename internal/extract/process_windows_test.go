package extract

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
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

// treeStopsAfterExit reports whether killTree stops the processes of a
// command once its launcher has exited: whether this process can put a
// child in a Job Object of its own. Otherwise taskkill /T is used, which
// no longer finds them then.
func treeStopsAfterExit(t *testing.T) bool {
	t.Helper()
	job, _, _ := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return false
	}
	defer syscall.CloseHandle(syscall.Handle(job))
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "JVMUP_FAKE_TOOL=sleep")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	h, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	ok, _, _ := procAssignProcessToJobObject.Call(job, uintptr(h))
	return ok != 0
}
