package gradle

import (
	"encoding/json"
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
		noDaemon = os.Getenv("JVMUP_INTEGRATION") == "1"
		done, err := isolateHome()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		code := testcache.Run(m)
		done()
		os.Exit(code)
	case "fail":
		fmt.Println("early-message")
		os.Stdout.Write(make([]byte, 16384))
		// The line the tail cuts ends here.
		fmt.Println()
		fmt.Fprintln(os.Stderr, "late-message")
		os.Exit(7)
	case "write":
		os.Exit(fakeWrite())
	case "print":
		// Prints JVMUP_FAKE_CONTENT and fails.
		os.Stdout.WriteString(os.Getenv("JVMUP_FAKE_CONTENT"))
		os.Exit(1)
	case "args":
		// Prints its arguments, one a line, and fails.
		fmt.Println(strings.Join(os.Args[1:], "\n"))
		os.Exit(1)
	case "tree":
		extracttest.FakeTree("JVMUP_FAKE_TOOL=sleep")
	case "sleep":
		time.Sleep(5 * time.Minute)
	case "credentials":
		os.Exit(fakeCredentials())
	}
	os.Exit(0)
}

// fakeWrite writes JVMUP_FAKE_CONTENT to the path in the argument that starts
// with JVMUP_FAKE_PREFIX, and the files of JVMUP_FAKE_NESTED next to it, and
// prints the path. With JVMUP_FAKE_LEAK set, it
// first starts a child that keeps stdout open and writes its PID there. It
// exits with JVMUP_FAKE_EXIT, 0 by default.
func fakeWrite() int {
	prefix := os.Getenv("JVMUP_FAKE_PREFIX")
	for _, arg := range os.Args[1:] {
		if out, ok := strings.CutPrefix(arg, prefix); ok {
			if err := os.WriteFile(out, []byte(os.Getenv("JVMUP_FAKE_CONTENT")), 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			// JVMUP_FAKE_NESTED: more files next to it, as a JSON object of
			// file names and contents (the exports of nested builds).
			if nested := os.Getenv("JVMUP_FAKE_NESTED"); nested != "" {
				var files map[string]string
				if err := json.Unmarshal([]byte(nested), &files); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
				for name, content := range files {
					if err := os.WriteFile(filepath.Join(filepath.Dir(out), name), []byte(content), 0600); err != nil {
						fmt.Fprintln(os.Stderr, err)
						return 1
					}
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
			code, _ := strconv.Atoi(os.Getenv("JVMUP_FAKE_EXIT"))
			return code
		}
	}
	fmt.Fprintln(os.Stderr, "no argument with prefix", prefix)
	return 1
}

// fakeCredentials is a build whose script resolves a repository password
// and prints it: like the init script, it writes JVMUP_FAKE_CONTENT as
// credentials.json (or JVMUP_FAKE_FILE; "-" for none) and the proxy file
// next to -Djvmup.out unless -Djvmup.credentials=false, then prints
// JVMUP_FAKE_PREFIX and fails. With JVMUP_FAKE_UNREPORTED set it writes no
// file, as a build that failed before the init script wrote them; it
// writes JVMUP_FAKE_MODEL as the main build's export when set; with
// JVMUP_FAKE_SLEEP set it sleeps before failing, for jvmup to stop it;
// with JVMUP_FAKE_OK set it does not fail. JVMUP_FAKE_FILES, a JSON object
// of file names and contents, are written last, over the others.
func fakeCredentials() int {
	out := ""
	for _, arg := range os.Args[1:] {
		if arg == "-Djvmup.credentials=false" {
			out = ""
			break
		}
		if v, ok := strings.CutPrefix(arg, "-Djvmup.out="); ok {
			out = v
		}
	}
	if out != "" && os.Getenv("JVMUP_FAKE_UNREPORTED") == "" {
		files := map[string]string{"proxy.json": "{}"}
		switch name := os.Getenv("JVMUP_FAKE_FILE"); name {
		case "":
			files["credentials.json"] = os.Getenv("JVMUP_FAKE_CONTENT")
		case "-":
		default:
			files[name] = os.Getenv("JVMUP_FAKE_CONTENT")
		}
		if model := os.Getenv("JVMUP_FAKE_MODEL"); model != "" {
			files[filepath.Base(out)] = model
		}
		if extra := os.Getenv("JVMUP_FAKE_FILES"); extra != "" {
			if err := json.Unmarshal([]byte(extra), &files); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(filepath.Dir(out), name), []byte(content), 0600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
	}
	fmt.Print(os.Getenv("JVMUP_FAKE_PREFIX"))
	if os.Getenv("JVMUP_FAKE_SLEEP") != "" {
		time.Sleep(5 * time.Minute)
	}
	if os.Getenv("JVMUP_FAKE_OK") != "" {
		return 0
	}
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
