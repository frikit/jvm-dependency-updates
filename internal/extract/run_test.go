package extract

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A cancel after the launcher has exited, while a child of it still holds
// its output, fails the run at once and stops that child: exec no longer
// watches the context then (#99). On Windows the child is found in the
// launcher's Job Object (#128); where none can be used, taskkill /T no
// longer finds it, and the run fails after waitDelay.
func TestCancelWhileAChildHoldsTheOutput(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_TOOL", "detach")
	t.Setenv("JVMUP_FAKE_PID", pidFile)
	waitDelay := time.Minute
	stops := treeStopsAfterExit(t)
	if !stops {
		waitDelay = 2 * time.Second
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		cmd := exec.CommandContext(ctx, os.Args[0])
		cmd.Stdout = io.Discard
		done <- Run(ctx, cmd, waitDelay)
	}()
	var launcher, child int
	for end := time.Now().Add(30 * time.Second); child == 0; time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(pidFile); err == nil {
			if f := strings.Fields(string(data)); len(f) == 2 {
				launcher, _ = strconv.Atoi(f[0])
				child, _ = strconv.Atoi(f[1])
			}
		}
		if child == 0 && time.Now().After(end) {
			t.Fatal("the fake launcher started no child")
		}
	}
	t.Cleanup(func() {
		if p, err := os.FindProcess(child); err == nil {
			p.Kill()
			p.Release()
		}
	})
	if !processEnds(launcher, 30*time.Second) {
		t.Fatal("the fake launcher did not exit")
	}
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want the cancel", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after the cancel")
	}
	if !stops {
		t.Log("no Job Object here: the child is not stopped")
		return
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("Run returned %v after the cancel, waiting for the held output", d)
	}
	if !processEnds(child, 20*time.Second) {
		t.Errorf("the launcher's child %d still runs after the cancel", child)
	}
}

// A run that is not cancelled stops nothing: a child that holds the output
// open, as a daemon may, is left once waitDelay is over, and the run has
// succeeded.
func TestRunLeavesTheChildWithoutACancel(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_TOOL", "detach")
	t.Setenv("JVMUP_FAKE_PID", pidFile)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Stdout = io.Discard
	err := Run(ctx, cmd, 200*time.Millisecond)
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatal(readErr)
	}
	child, _ := strconv.Atoi(strings.Fields(string(data))[1])
	t.Cleanup(func() {
		if p, err := os.FindProcess(child); err == nil {
			p.Kill()
			p.Release()
		}
	})
	if err != nil {
		t.Errorf("Run = %v", err)
	}
	// A cancel after the run is over is too late to stop anything.
	cancel()
	if processEnds(child, 300*time.Millisecond) {
		t.Errorf("the child %d was stopped without a cancel", child)
	}
}

// A cancel while the launcher runs fails the run, and one that cannot start
// is an error.
func TestRunFails(t *testing.T) {
	if err := Run(t.Context(), exec.CommandContext(t.Context(), filepath.Join(t.TempDir(), "missing")), time.Second); err == nil {
		t.Error("a missing tool ran")
	}
	t.Setenv("JVMUP_FAKE_TOOL", "sleep")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := Run(ctx, exec.CommandContext(ctx, os.Args[0]), time.Second); err == nil {
		t.Error("a cancelled run succeeded")
	}
	if d := time.Since(start); d > time.Minute {
		t.Errorf("the cancelled run took %v", d)
	}
}

// A command that has started but cannot run (Windows: its suspended process
// cannot be resumed) is killed, and what killTree took is freed.
func TestRunTreeNotStarted(t *testing.T) {
	t.Setenv("JVMUP_FAKE_TOOL", "sleep")
	broken := errors.New("cannot resume")
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		released := false
		cmd := exec.Command(os.Args[0])
		err := runTree(ctx, cmd, processTree{
			started: func() error {
				if cancelled {
					cancel()
				}
				return broken
			},
			release: func() { released = true },
		})
		cancel()
		want := broken
		if cancelled {
			want = context.Canceled
		}
		if !errors.Is(err, want) || !released || cmd.ProcessState == nil {
			t.Errorf("cancelled %v: error %v, released %v, state %v; want %v", cancelled, err, released, cmd.ProcessState, want)
		}
	}
}
