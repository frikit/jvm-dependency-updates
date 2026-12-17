package extracttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
