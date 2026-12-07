package maven

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// The test binary doubles as a fake build tool, so exec tests need no shell
// and never reach a real build tool on PATH. JVMUP_FAKE_TOOL selects the mode.
func TestMain(m *testing.M) {
	switch os.Getenv("JVMUP_FAKE_TOOL") {
	case "":
		os.Exit(m.Run())
	case "fail":
		fmt.Println("early-message")
		os.Stdout.Write(make([]byte, 16384))
		fmt.Fprintln(os.Stderr, "late-message")
		os.Exit(7)
	case "write":
		os.Exit(fakeWrite())
	case "sleep":
		time.Sleep(5 * time.Minute)
	case "mvn-with-settings":
		cmd := extract.Command(context.Background(), "", "mvn", append([]string{"-s", os.Getenv("JVMUP_TEST_SETTINGS")}, os.Args[1:]...)...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(0)
}

// fakeWrite writes JVMUP_FAKE_CONTENT to the path in the argument that starts
// with JVMUP_FAKE_PREFIX and prints the path. With JVMUP_FAKE_LEAK set, it
// first starts a child that keeps stdout open and writes its PID there.
func fakeWrite() int {
	prefix := os.Getenv("JVMUP_FAKE_PREFIX")
	for _, arg := range os.Args[1:] {
		if out, ok := strings.CutPrefix(arg, prefix); ok {
			if err := os.WriteFile(out, []byte(os.Getenv("JVMUP_FAKE_CONTENT")), 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			fmt.Println(out)
			if pidFile := os.Getenv("JVMUP_FAKE_LEAK"); pidFile != "" {
				child := exec.Command(os.Args[0])
				child.Env = append(os.Environ(), "JVMUP_FAKE_TOOL=sleep")
				child.Stdout, child.Stderr = os.Stdout, os.Stderr
				if err := child.Start(); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
				os.WriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid)), 0600)
			}
			return 0
		}
	}
	fmt.Fprintln(os.Stderr, "no argument with prefix", prefix)
	return 1
}

// fakeTool makes the test binary the build tool for one test.
func fakeTool(t *testing.T, mode, prefix, content string) string {
	t.Helper()
	t.Setenv("JVMUP_FAKE_TOOL", mode)
	t.Setenv("JVMUP_FAKE_PREFIX", prefix)
	t.Setenv("JVMUP_FAKE_CONTENT", content)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// leakOutput makes the fake tool leave a child holding its output open and
// shortens waitDelay; it kills the child when the test ends. Create the
// project directory before calling it, so the child is killed before the
// directory is removed.
func leakOutput(t *testing.T) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_LEAK", pidFile)
	saved := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() {
		waitDelay = saved
		killLeaked(pidFile)
	})
}

func killLeaked(pidFile string) {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	if pid, err := strconv.Atoi(string(data)); err == nil {
		if p, err := os.FindProcess(pid); err == nil {
			p.Kill()
			// Windows cannot delete a temporary directory while the child
			// runs in it. Elsewhere Wait fails at once: it is not our child.
			p.Wait()
		}
	}
}

// within fails the test when f does not return in time, for example because
// Wait is blocked on a pipe that a leaked child holds open.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		killLeaked(os.Getenv("JVMUP_FAKE_LEAK"))
		<-done
		t.Fatalf("did not return within %s", d)
	}
}
