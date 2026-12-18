package mill

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

func TestMillCommand(t *testing.T) {
	dir := t.TempDir()
	if got := millCommand(dir, "", "linux"); got != "mill" {
		t.Errorf("no launcher: %s", got)
	}
	for _, f := range []string{"mill", "mill.bat"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ command, goos, want string }{
		{"", "linux", "./mill"},
		{"", "darwin", "./mill"},
		{"", "windows", filepath.Join(dir, "mill.bat")},
		{"/opt/mill", "windows", "/opt/mill"},
	} {
		if got := millCommand(dir, tc.command, tc.goos); got != tc.want {
			t.Errorf("%s %q: got %s, want %s", tc.goos, tc.command, got, tc.want)
		}
	}
}

// The test binary doubles as a fake Mill: JVMUP_FAKE_MILL=version prints a
// version and, like a Mill daemon, leaves a child holding stdout open.
func TestMain(m *testing.M) {
	switch os.Getenv("JVMUP_FAKE_MILL") {
	case "":
		code := testcache.Run(m)
		os.Exit(code)
	case "version":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "JVMUP_FAKE_MILL=sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		fmt.Println("Mill Build Tool version 1.4.1")
	case "probe":
		if len(os.Args) > 2 && os.Args[1] == "-i" && os.Args[2] == "--version" {
			fmt.Println("Mill Build Tool version " + os.Getenv("JVMUP_FAKE_VERSION"))
			os.Exit(0)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_MARKER"), nil, 0o600)
		os.Exit(1)
	case "detach":
		// A launcher that exits at once, leaving a child that holds its
		// output open.
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "JVMUP_FAKE_MILL=sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_PID"), []byte(strconv.Itoa(os.Getpid())+" "+strconv.Itoa(child.Process.Pid)), 0o600)
	case "tree":
		// Mill's launcher with the JVM it starts: a child that runs on.
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "JVMUP_FAKE_MILL=sleep")
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		child.Wait()
	case "sleep":
		time.Sleep(5 * time.Minute)
	case "script":
		os.Exit(scriptedMill(os.Args[1:]))
	}
	os.Exit(0)
}

func TestVersionProbeWithDaemonHoldingOutput(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_MILL", "version")
	t.Setenv("JVMUP_FAKE_PID", pidFile)
	saved := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() {
		waitDelay = saved
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(string(data)); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					p.Kill()
					p.Wait()
				}
			}
		}
	})
	done := make(chan string, 1)
	go func() { done <- probeMillVersion(t.Context(), os.Args[0], t.TempDir()) }()
	select {
	case got := <-done:
		if got != "1.4.1" {
			t.Errorf("version %q", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("probeMillVersion hung on a held pipe")
	}
}

// A cancelled run stops every process of the Mill command, not only the
// launcher: the JVM the launcher starts would run on, holding the lock on
// Mill's output folder, until its task ended (#83).
func TestCancelStopsTheLaunchersChildren(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_MILL", "tree")
	t.Setenv("JVMUP_FAKE_PID", pidFile)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := runMill(ctx, t.TempDir(), os.Args[0], nil, nil, "--no-daemon", "--ticker", "false", "resolve", "__")
		done <- err
	}()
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
		if err == nil {
			t.Error("a cancelled run succeeded")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runMill did not return after the cancel")
	}
	if !processEnds(pid, 20*time.Second) {
		t.Errorf("the launcher's child %d still runs after the cancel", pid)
	}
}

// A cancel after the launcher has exited, while a child of it still holds
// its output, fails the run at once and stops that child: exec no longer
// watches the context then (#99). On Windows the child is found in the
// launcher's Job Object (#128); where none can be used, taskkill /T no
// longer finds it, and the run fails after waitDelay.
func TestCancelWhileAChildHoldsTheOutput(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_MILL", "detach")
	t.Setenv("JVMUP_FAKE_PID", pidFile)
	saved := waitDelay
	waitDelay = time.Minute
	stops := treeStopsAfterExit(t)
	if !stops {
		waitDelay = 2 * time.Second
	}
	t.Cleanup(func() { waitDelay = saved })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		cmd := exec.CommandContext(ctx, os.Args[0])
		cmd.Stdout = io.Discard
		done <- run(ctx, cmd)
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
			t.Errorf("run = %v, want the cancel", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("run did not return after the cancel")
	}
	if !stops {
		t.Log("no Job Object here: the child is not stopped")
		return
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("run returned %v after the cancel, waiting for the held output", d)
	}
	if !processEnds(child, 20*time.Second) {
		t.Errorf("the launcher's child %d still runs after the cancel", child)
	}
}
