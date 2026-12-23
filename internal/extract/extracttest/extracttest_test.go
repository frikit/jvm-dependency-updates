package extracttest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a fake Mill: JVMUP_EXTRACTTEST_FAKE_MILL names
// the file it writes its arguments to; and as a fake Gradle (fakeGradle),
// with JVMUP_EXTRACTTEST_FAKE_GRADLE the folder of its files.
func TestMain(m *testing.M) {
	if work := os.Getenv("JVMUP_EXTRACTTEST_FAKE_GRADLE"); work != "" && len(os.Args) > 2 && !strings.HasPrefix(os.Args[1], "-test.") {
		os.Exit(fakeGradle(work, os.Args[1:]))
	}
	if marker := os.Getenv("JVMUP_EXTRACTTEST_FAKE_MILL"); marker != "" {
		if err := os.WriteFile(marker, []byte(strings.Join(os.Args[1:], " ")), 0o600); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// RealMill's cleanup runs mill shutdown only where a daemon was started:
// where none was, it would start one only to stop it (#83).
func TestRealMillStopsOnlyAStartedDaemon(t *testing.T) {
	for _, started := range []bool{false, true} {
		dir := t.TempDir()
		marker := filepath.Join(t.TempDir(), "ran")
		t.Run(fmt.Sprint("daemon started ", started), func(t *testing.T) {
			t.Setenv("JVMUP_EXTRACTTEST_FAKE_MILL", marker)
			RealMill(t, dir, os.Args[0])
			if !started {
				return
			}
			id := filepath.Join(dir, "out", "mill-daemon", "processId")
			if err := os.MkdirAll(filepath.Dir(id), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(id, []byte("1"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
		args, err := os.ReadFile(marker)
		switch {
		case !started && err == nil:
			t.Errorf("no daemon started, but the cleanup ran mill %s", args)
		case started && (err != nil || string(args) != "shutdown"):
			t.Errorf("daemon started: mill %q, %v; want mill shutdown", args, err)
		}
	}
}

// A go test -timeout panic skips the test's cleanups: the Mill daemon's
// processId file is removed once the test process has ended, which stops
// the daemon (#55), and not before, so a test still running Mill near the
// deadline keeps its daemon (#60); the fixture's copy is removed then too.
// The helper is this test binary run again with a short timeout; it reports
// a file gone while it still runs.
func TestRealMillStopsTheDaemonAfterTimeout(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture", "build.mill"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRealMillHelper$", "-test.timeout=3s")
	cmd.Env = append(os.Environ(), "JVMUP_EXTRACTTEST_HELPER="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "test timed out") {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "running")); err != nil {
		t.Fatalf("helper did not start: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "early")); err == nil {
		t.Fatal("processId file removed while the test process still ran")
	}
	id := filepath.Join(dir, "out", "mill-daemon", "processId")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(id); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("processId file kept after the test process ended")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "other")); err != nil {
		t.Errorf("removed more than the processId files: %v", err)
	}
	copied, err := os.ReadFile(filepath.Join(dir, "copy"))
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(filepath.Dir(string(copied)))
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(base); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			os.RemoveAll(base)
			t.Fatalf("fixture copy %s kept after the test process ended", base)
		}
	}
}

func TestRealMillHelper(t *testing.T) {
	dir := os.Getenv("JVMUP_EXTRACTTEST_HELPER")
	if dir == "" {
		t.Skip("run by TestRealMillStopsTheDaemonAfterTimeout")
	}
	copied := CopyWithSpaces(t, filepath.Join(dir, "fixture"))
	if err := os.WriteFile(filepath.Join(dir, "copy"), []byte(copied), 0o644); err != nil {
		t.Fatal(err)
	}
	// Its shutdown cleanup never runs: the timeout ends the process first.
	RealMill(t, dir, "mill")
	id := filepath.Join(dir, "out", "mill-daemon", "processId")
	for _, d := range []string{filepath.Dir(id), filepath.Join(dir, "out", "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{id, filepath.Join(dir, "running")} {
		if err := os.WriteFile(f, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for {
		if _, err := os.Stat(id); err != nil {
			os.WriteFile(filepath.Join(dir, "early"), nil, 0o644)
			time.Sleep(time.Hour)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// fakeGradle is gradle --stop, which writes its arguments to work/args and
// has the daemon end (work/stop); or, as "daemon home", a daemon: it writes to
// caches in home until work/stop or work/ending is there, a while longer,
// and then work/ended. It gives up after a minute.
func fakeGradle(work string, args []string) int {
	put := func(name, content string) { os.WriteFile(filepath.Join(work, name), []byte(content), 0o644) }
	if args[0] != "daemon" {
		put("args", strings.Join(args, "\n"))
		put("stop", "")
		return 0
	}
	caches := filepath.Join(args[1], "caches", "9.9.4")
	last := time.Now().Add(time.Minute)
	for n, ending := 0, false; time.Now().Before(last); time.Sleep(time.Millisecond) {
		n++
		os.MkdirAll(caches, 0o755)
		os.WriteFile(filepath.Join(caches, fmt.Sprint(n%50)), nil, 0o644)
		put("running", "")
		for _, name := range []string{"stop", "ending"} {
			if _, err := os.Stat(filepath.Join(work, name)); err == nil && !ending {
				ending, last = true, time.Now().Add(300*time.Millisecond)
			}
		}
	}
	put("ended", "")
	return 0
}

// The cleanup of a temporary Gradle user home waits for the daemon that
// still writes there after the gradle command has returned, stops one that
// does not end by itself, by its Gradle user home, and then removes the
// folder (#199).
func TestGradleHomeOutlivedByDaemon(t *testing.T) {
	savedWait, savedCommand := gradleWait, gradleCommand
	t.Cleanup(func() { gradleWait, gradleCommand = savedWait, savedCommand })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gradleCommand = exe
	for _, ends := range []bool{true, false} {
		work := t.TempDir()
		has := func(name string) bool {
			_, err := os.Stat(filepath.Join(work, name))
			return err == nil
		}
		home := ""
		ok := t.Run(fmt.Sprint("daemon ends by itself ", ends), func(t *testing.T) {
			t.Setenv("JVMUP_EXTRACTTEST_FAKE_GRADLE", work)
			home = GradleHome(t)
			cmd := exec.Command(exe, "daemon", home)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			// Reaped at once: an ended child that is not still counts as
			// running.
			reaped := make(chan struct{})
			go func() {
				cmd.Wait()
				close(reaped)
			}()
			log := filepath.Join(home, "daemon", "9.9.4", fmt.Sprintf("daemon-%d.out.log", cmd.Process.Pid))
			if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(log, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(20 * time.Second); !has("running"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					cmd.Process.Kill()
					<-reaped
					t.Fatal("the fake daemon did not start")
				}
			}
			if ends {
				gradleWait = time.Minute
				if err := os.WriteFile(filepath.Join(work, "ending"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			gradleWait = 50 * time.Millisecond
		})
		if !ok {
			t.Fatal("the subtest failed")
		}
		if ends && (!has("ended") || has("args")) {
			t.Errorf("did not wait for the daemon (ended %v), or stopped one that was ending (%v)", has("ended"), has("args"))
		}
		if !ends {
			args, err := os.ReadFile(filepath.Join(work, "args"))
			if want := "--gradle-user-home\n" + home + "\n--stop"; err != nil || string(args) != want {
				t.Errorf("gradle %q (%v), want %q", args, err, want)
			}
		}
		if _, err := os.Stat(home); !os.IsNotExist(err) {
			t.Errorf("Gradle user home kept: %v", err)
		}
	}
}

// A folder that cannot be removed does not fail its test (#199).
func TestTempDirKept(t *testing.T) {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		t.Skip("a read-only folder keeps nothing from root")
	}
	saved := removeWait
	removeWait = 0
	t.Cleanup(func() { removeWait = saved })
	dir, release := "", func() {}
	ok := t.Run("held", func(t *testing.T) {
		dir = TempDir(t, "jvmup-held-")
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(locked, "file"))
		if err != nil {
			t.Fatal(err)
		}
		// Windows removes no open file; elsewhere its folder is read-only.
		release = func() {
			f.Close()
			os.Chmod(locked, 0o755)
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(locked, 0o555); err != nil {
				t.Fatal(err)
			}
		}
	})
	_, err := os.Stat(dir)
	release()
	os.RemoveAll(dir)
	if !ok || err != nil {
		t.Errorf("the test passed: %v; its folder: %v, want it kept", ok, err)
	}
}
