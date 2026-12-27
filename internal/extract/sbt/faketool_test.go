package sbt

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// The test binary doubles as a fake build tool, so exec tests need no shell
// and never reach a real build tool on PATH. JVMUP_FAKE_TOOL selects the mode.
func TestMain(m *testing.M) {
	switch os.Getenv("JVMUP_FAKE_TOOL") {
	case "":
		code := testcache.Run(m)
		os.Exit(code)
	case "fail":
		fmt.Println("early-message")
		os.Stdout.Write(make([]byte, 16384))
		fmt.Fprintln(os.Stderr, "late-message")
		os.Exit(7)
	case "write":
		os.Exit(fakeWrite())
	case "tree":
		extracttest.FakeTree("JVMUP_FAKE_TOOL=sleep")
	case "sleep":
		time.Sleep(5 * time.Minute)
	case "credentials":
		os.Exit(fakeCredentials())
	}
	os.Exit(0)
}

// fakeCredentials is a build that resolves a repository password and
// prints it: like the plugin, it fills credentials.json next to the model
// with JVMUP_FAKE_CONTENT when jvmup created the file, then prints
// JVMUP_FAKE_PREFIX and exits with JVMUP_FAKE_EXIT; with JVMUP_FAKE_SLEEP
// set it sleeps first, for jvmup to stop it. Empty content leaves the file
// empty, as a build that failed before the plugin ran.
func fakeCredentials() int {
	for _, arg := range os.Args[1:] {
		if out, ok := strings.CutPrefix(arg, "jvmupExport "); ok {
			file := filepath.Join(filepath.Dir(out), "credentials.json")
			if _, err := os.Stat(file); err == nil {
				os.WriteFile(file, []byte(os.Getenv("JVMUP_FAKE_CONTENT")), 0600)
			}
			project := filepath.Join(filepath.Dir(out), "project-credentials.json")
			if _, err := os.Stat(project); err == nil {
				os.WriteFile(project, []byte(os.Getenv("JVMUP_FAKE_PROJECT_CONTENT")), 0600)
			}
		}
	}
	fmt.Print(os.Getenv("JVMUP_FAKE_PREFIX"))
	if os.Getenv("JVMUP_FAKE_SLEEP") != "" {
		time.Sleep(5 * time.Minute)
	}
	code, _ := strconv.Atoi(os.Getenv("JVMUP_FAKE_EXIT"))
	return code
}

// fakeWrite writes JVMUP_FAKE_CONTENT to the path in the argument that starts
// with JVMUP_FAKE_PREFIX, and JVMUP_FAKE_PROXY, when set, to the proxy file
// next to it, and prints the path. With JVMUP_FAKE_LEAK set, it
// first starts a child that keeps stdout open and writes its PID there.
func fakeWrite() int {
	prefix := os.Getenv("JVMUP_FAKE_PREFIX")
	for _, arg := range os.Args[1:] {
		if out, ok := strings.CutPrefix(arg, prefix); ok {
			if err := os.WriteFile(out, []byte(os.Getenv("JVMUP_FAKE_CONTENT")), 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if proxy := os.Getenv("JVMUP_FAKE_PROXY"); proxy != "" {
				if err := os.WriteFile(filepath.Join(filepath.Dir(out), "proxy.json"), []byte(proxy), 0600); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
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

// fakeTool makes the test binary the build tool for one test. Extract
// also reads the build's definition, the global settings and the
// credentials files sbt would load, and the launcher options: the test
// gets a home folder of its own and none of the developer's sbt
// environment (hermetic), so set those variables after calling fakeTool.
func fakeTool(t *testing.T, mode, prefix, content string) string {
	t.Helper()
	hermetic(t)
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

// hermetic gives the test an empty home folder (~/.sbt) and clears the
// variables that point sbt, and so readBuild and registerCredentialsFiles,
// at the developer's settings, credentials and system properties.
func hermetic(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"SBT_CREDENTIALS", "SBT_OPTS", "JAVA_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS",
		"SBT_CONFIG_HOME", "XDG_CONFIG_HOME", "LOCALAPPDATA"} {
		t.Setenv(name, "")
	}
}
