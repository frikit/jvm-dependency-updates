package testcache

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// atExitEnv marks the child process of RemoveAtExit: the test binary run
// again, which does the removals and exits before any test runs.
const atExitEnv = "JVMUP_TESTCACHE_AT_EXIT"

func init() {
	if os.Getenv(atExitEnv) != "1" {
		return
	}
	// Ctrl-C reaches the whole process group: the child outlives the test
	// process it waits for.
	signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	removeAfter(os.Stdin, time.Second)
	os.Exit(0)
}

// atExitEntry is what RemoveAtExit sends its child: the matches of Pattern
// in Dir. StopAtExit sends Done: the tests' cleanups have run.
type atExitEntry struct {
	Dir, Pattern string
	Done         bool `json:",omitempty"`
}

var atExit struct {
	sync.Mutex
	w   *os.File
	cmd *exec.Cmd
}

// RemoveAtExit removes the matches of pattern (fs.Glob, slash-separated,
// "." for dir itself) in dir once this test process has ended, however it
// ends: a go test -timeout panic or a signal skips the tests' cleanups. A
// child process, started by the first call, holds the read end of a pipe
// whose write end only this process has; when the pipe closes (this process
// has ended, or StopAtExit was called) the child removes the matches, last
// registered first, and exits.
func RemoveAtExit(dir, pattern string) error {
	if _, err := path.Match(pattern, ""); err != nil || !fs.ValidPath(pattern) {
		return fmt.Errorf("testcache: bad pattern %q", pattern)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	line, err := json.Marshal(atExitEntry{Dir: dir, Pattern: pattern})
	if err != nil {
		return err
	}
	atExit.Lock()
	defer atExit.Unlock()
	if atExit.w == nil {
		if err := startAtExit(); err != nil {
			return fmt.Errorf("testcache: start the process that cleans up after this one: %w", err)
		}
	}
	_, err = atExit.w.Write(append(line, '\n'))
	return err
}

func startAtExit() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), atExitEnv+"=1")
	cmd.Stdin = r
	// No stdout or stderr: go test waits for every process that holds the
	// test binary's.
	if err := cmd.Start(); err != nil {
		w.Close()
		return err
	}
	atExit.w, atExit.cmd = w, cmd
	return nil
}

// StopAtExit does what RemoveAtExit registered now, when the tests have
// run, and waits for it.
func StopAtExit() {
	atExit.Lock()
	defer atExit.Unlock()
	if atExit.w == nil {
		return
	}
	atExit.w.Write([]byte(`{"Done":true}` + "\n"))
	atExit.w.Close()
	atExit.cmd.Wait()
	atExit.w, atExit.cmd = nil, nil
}

// removeAfter reads what to remove from r until it closes, then removes it,
// last registered first: a test's Mill daemons stop before the cache they
// use goes. After the tests' cleanups have run (Done), once: what is left is
// what they could not remove either. Else the matches are removed again
// after each pause, for at least 4 pauses and up to 29 while some are left:
// a process that is ending may still hold them open, which Windows does not
// let go, or write them (a Mill daemon that was starting).
func removeAfter(r io.Reader, pause time.Duration) {
	var entries []atExitEntry
	done := false
	dec := json.NewDecoder(r)
	for {
		var e atExitEntry
		if dec.Decode(&e) != nil {
			break
		}
		if e.Done {
			done = true
			continue
		}
		entries = append(entries, e)
	}
	for pass := 1; ; pass++ {
		left := false
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			matches, _ := fs.Glob(os.DirFS(e.Dir), e.Pattern)
			for _, m := range matches {
				left = true
				os.RemoveAll(filepath.Join(e.Dir, filepath.FromSlash(m)))
			}
		}
		if done || pass >= 30 || pass >= 5 && !left {
			return
		}
		time.Sleep(pause)
	}
}
