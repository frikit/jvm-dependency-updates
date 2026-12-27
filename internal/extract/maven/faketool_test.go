package maven

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// The test binary doubles as a fake build tool, so exec tests need no shell
// and never reach a real build tool on PATH. JVMUP_FAKE_TOOL selects the mode.
func TestMain(m *testing.M) {
	switch os.Getenv("JVMUP_FAKE_TOOL") {
	case "":
		// The developer's ~/.mavenrc stays out of the tests, and so do a
		// .mvn folder above a test's folder and MAVEN_BASEDIR (#179).
		os.Setenv("MAVEN_SKIP_RC", "1")
		mavenBase, err := testcache.MavenBase()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		// Real Maven runs with a user home and local repository of the
		// tests' own, never the developer's ~/.m2 (#141).
		done, err := testcache.Use()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		code := m.Run()
		done()
		mavenBase()
		// Ends the child process extracttest.CopyWithSpaces starts to
		// remove its copies after a timeout (testcache.RemoveAtExit).
		testcache.StopAtExit()
		os.Exit(code)
	case "fail":
		fmt.Println("early-message")
		os.Stdout.Write(make([]byte, 16384))
		fmt.Fprintln(os.Stderr, "late-message")
		os.Exit(7)
	case "write":
		os.Exit(fakeWrite())
	case "maven":
		os.Exit(fakeMaven())
	case "tree":
		if slices.Contains(os.Args, "-v") {
			os.Exit(fakeMaven())
		}
		extracttest.FakeTree("JVMUP_FAKE_TOOL=sleep")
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
				// One line per run: a check starts Maven twice.
				if f, err := os.OpenFile(pidFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); err == nil {
					fmt.Fprintln(f, child.Process.Pid)
					f.Close()
				}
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
	for _, line := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(line); err == nil {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
				// Windows cannot delete a temporary directory while the child
				// runs in it. Elsewhere Wait fails at once: it is not our child.
				p.Wait()
			}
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

// fakeMaven stands in for Maven. It appends its arguments and MAVEN_ARGS to
// JVMUP_FAKE_RECORD as one JSON line, with the mode of the -Doutput file
// before it writes it. -v prints JVMUP_FAKE_VERSION as Maven 3.6.3 does, in
// bold, with JVMUP_FAKE_HOME (default /opt/maven) as Maven home, or fails
// when the version is "fail". effective-pom prints JVMUP_FAKE_FAIL
// and fails when that is set, else writes JVMUP_FAKE_CONTENT;
// effective-settings writes JVMUP_FAKE_SETTINGS, or fails printing it when
// JVMUP_FAKE_SETTINGS_FAIL is set.
func fakeMaven() int {
	var output string
	for _, arg := range os.Args[1:] {
		if out, ok := strings.CutPrefix(arg, "-Doutput="); ok {
			output = out
		}
	}
	mode := "absent"
	if st, err := os.Stat(output); err == nil {
		mode = st.Mode().Perm().String()
	}
	mavenArgs, set := os.LookupEnv("MAVEN_ARGS")
	if !set {
		mavenArgs = "<unset>"
	}
	line, _ := json.Marshal(map[string]any{"args": os.Args[1:], "mavenArgs": mavenArgs, "mode": mode})
	if record := os.Getenv("JVMUP_FAKE_RECORD"); record != "" {
		f, err := os.OpenFile(record, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		f.Write(append(line, '\n'))
		f.Close()
	}
	if slices.Contains(os.Args, "-v") {
		v := os.Getenv("JVMUP_FAKE_VERSION")
		if v == "fail" {
			return 1
		}
		home := os.Getenv("JVMUP_FAKE_HOME")
		if home == "" {
			home = "/opt/maven"
		}
		fmt.Printf("\x1b[1mApache Maven %s (cecedd343002696d0abb50b32b541b8a6ba2883f)\x1b[m\nMaven home: %s\n", v, home)
		return 0
	}
	content := os.Getenv("JVMUP_FAKE_CONTENT")
	if slices.ContainsFunc(os.Args, func(a string) bool { return strings.HasSuffix(a, ":effective-settings") }) {
		content = os.Getenv("JVMUP_FAKE_SETTINGS")
		if os.Getenv("JVMUP_FAKE_SETTINGS_FAIL") != "" {
			fmt.Println(content)
			return 1
		}
	} else if fail := os.Getenv("JVMUP_FAKE_FAIL"); fail != "" {
		fmt.Print(fail)
		return 1
	}
	if err := os.WriteFile(output, []byte(content), 0644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
