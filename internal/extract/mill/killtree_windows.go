package mill

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// kernel32.dll is one of the system's known DLLs, always loaded from the
// system directory.
var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
	procThread32First            = kernel32.NewProc("Thread32First")
	procThread32Next             = kernel32.NewProc("Thread32Next")
	procOpenThread               = kernel32.NewProc("OpenThread")
	procResumeThread             = kernel32.NewProc("ResumeThread")
)

const (
	createSuspended     = 0x00000004 // CREATE_SUSPENDED
	processSetQuota     = 0x0100     // PROCESS_SET_QUOTA
	processTerminate    = 0x0001     // PROCESS_TERMINATE
	threadSuspendResume = 0x0002     // THREAD_SUSPEND_RESUME
	snapThread          = 0x00000004 // TH32CS_SNAPTHREAD
)

// threadEntry32 is THREADENTRY32.
type threadEntry32 struct {
	size           uint32
	usage          uint32
	threadID       uint32
	ownerProcessID uint32
	basePri        int32
	deltaPri       int32
	flags          uint32
}

// killTree makes a cancelled context end cmd's whole process tree:
// mill.bat runs through cmd.exe, which starts Mill's launcher, which starts
// the JVM that runs the build; a kill of cmd.exe alone leaves them running.
//
// cmd starts suspended and runs once it is in a Job Object of its own, so
// that every process it starts is in the job too (unless it asks to leave
// it), even after cmd has exited: ending the job ends them all, which stop
// does too once the launcher has exited. Closing the job ends nothing: a
// daemon that Mill 1.0.0 to 1.0.4 start on Windows (see taskArgs) stays, as
// on Unix. The command line extract.Command set (SysProcAttr) is kept.
//
// When the job cannot be made, or cmd cannot be put in it, taskkill /T
// ends the tree from cmd while it still runs (taskkillTree).
func killTree(cmd *exec.Cmd) processTree {
	r, _, _ := procCreateJobObjectW.Call(0, 0)
	if r == 0 {
		return taskkillTree(cmd)
	}
	job := syscall.Handle(r)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createSuspended
	var inJob atomic.Bool
	terminate := func() bool {
		r, _, _ := procTerminateJobObject.Call(uintptr(job), 1)
		return r != 0
	}
	cmd.Cancel = func() error {
		if inJob.Load() && terminate() {
			return nil
		}
		// Not in the job: taskkill /T, as without one. Before started has
		// put cmd in it, cmd is still suspended and has no child.
		return taskkill(cmd)
	}
	return processTree{
		started: func() error {
			if h, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid)); err == nil {
				r, _, _ := procAssignProcessToJobObject.Call(uintptr(job), uintptr(h))
				syscall.CloseHandle(h)
				inJob.Store(r != 0)
			}
			return resume(cmd.Process.Pid)
		},
		stop: func() {
			if inJob.Load() {
				terminate()
			}
		},
		release: func() { syscall.CloseHandle(job) },
	}
}

// resume starts the main thread of the suspended process pid. Go closes the
// thread's handle once the process is made, so the thread is found by its
// process.
func resume(pid int) error {
	snap, err := syscall.CreateToolhelp32Snapshot(snapThread, 0)
	if err != nil {
		return fmt.Errorf("resume process %d: CreateToolhelp32Snapshot: %w", pid, err)
	}
	defer syscall.CloseHandle(snap)
	entry := threadEntry32{size: uint32(unsafe.Sizeof(threadEntry32{}))}
	r, _, err := procThread32First.Call(uintptr(snap), uintptr(unsafe.Pointer(&entry)))
	for ; r != 0; r, _, err = procThread32Next.Call(uintptr(snap), uintptr(unsafe.Pointer(&entry))) {
		if entry.ownerProcessID != uint32(pid) {
			continue
		}
		h, _, err := procOpenThread.Call(threadSuspendResume, 0, uintptr(entry.threadID))
		if h == 0 {
			return fmt.Errorf("resume process %d: OpenThread: %w", pid, err)
		}
		n, _, err := procResumeThread.Call(h)
		syscall.CloseHandle(syscall.Handle(h))
		if uint32(n) == 0xFFFFFFFF {
			return fmt.Errorf("resume process %d: ResumeThread: %w", pid, err)
		}
		return nil
	}
	return fmt.Errorf("resume process %d: no thread found: %v", pid, err)
}

// taskkillTree makes a cancelled context end cmd's process tree with
// taskkill /T, which follows the tree from the process jvmup started while
// that still runs. It stops nothing once the launcher has exited: taskkill
// no longer finds its tree then, and its process ID may belong to another
// process.
func taskkillTree(cmd *exec.Cmd) processTree {
	cmd.Cancel = func() error { return taskkill(cmd) }
	return processTree{}
}

// taskkill ends the process tree of cmd, or cmd alone when taskkill fails.
func taskkill(cmd *exec.Cmd) error {
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	if os.Getenv("SystemRoot") == "" {
		taskkill = "taskkill.exe"
	}
	// Go waits for the launcher (WaitDelay) only once Cancel returns.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	kill := exec.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	if err := kill.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
