package extracttest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// fakePID names the file FakeTree writes its child's process ID to.
const fakePID = "JVMUP_FAKE_PID"

// FakeTree is a build tool's launcher that starts the process of the build
// as its child and waits for it, as a wrapper script does that does not
// replace itself: this test binary, which sleeps with the environment
// variable sleep ("NAME=value").
func FakeTree(sleep string) {
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), sleep)
	if err := child.Start(); err != nil {
		os.Exit(1)
	}
	os.WriteFile(os.Getenv(fakePID), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
	child.Wait()
}

// CancelStopsTree fails the test unless export, which runs FakeTree as its
// build tool, fails with the cancel when its context is cancelled, and the
// launcher's child ends too (#286).
func CancelStopsTree(t *testing.T, export func(context.Context) error) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv(fakePID, pidFile)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- export(ctx) }()
	pid := 0
	for end := time.Now().Add(30 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if data, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(string(data))
		}
		if pid == 0 && time.Now().After(end) {
			t.Fatal("the fake launcher started no child")
		}
	}
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			p.Kill()
			p.Release()
		}
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error %v, want the cancel", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the export did not return after the cancel")
	}
	if !ProcessEnds(pid, 20*time.Second) {
		t.Errorf("the launcher's child %d still runs after the cancel", pid)
	}
}
