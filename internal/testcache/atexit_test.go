package testcache

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// What was registered is removed, last registered first; "." is the folder
// itself, and nothing outside the matches goes.
func TestRemoveAfter(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	private := filepath.Join(dir, "jvmup-coursier-1")
	mkdirs(t, filepath.Join(out, "mill-daemon"), filepath.Join(out, "other"), filepath.Join(private, "cache", "https"))
	for _, f := range []string{filepath.Join(out, "mill-daemon", "processId"), filepath.Join(out, "other", "kept"), filepath.Join(dir, "kept")} {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var in strings.Builder
	enc := json.NewEncoder(&in)
	for _, e := range []atExitEntry{{Dir: private, Pattern: "."}, {Dir: out, Pattern: "*/processId"}, {Dir: filepath.Join(dir, "missing"), Pattern: "."}} {
		enc.Encode(e)
	}
	in.WriteString("not json")
	removeAfter(strings.NewReader(in.String()), time.Millisecond)
	if exists(private) || exists(filepath.Join(out, "mill-daemon", "processId")) {
		t.Error("kept what was registered")
	}
	if !exists(filepath.Join(out, "other", "kept")) || !exists(filepath.Join(dir, "kept")) {
		t.Error("removed what was not registered")
	}
}

// What cannot be removed costs one pass after the tests' cleanups have run
// (Done), and a bounded number of pauses after a process that ended early.
func TestRemoveAfterGivesUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only folder does not keep its entries on Windows")
	}
	dir := t.TempDir()
	stuck := filepath.Join(dir, "locked", "stuck")
	mkdirs(t, stuck)
	if err := os.Chmod(filepath.Dir(stuck), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Dir(stuck), 0o755) })
	if os.Remove(stuck) == nil {
		t.Skip("a read-only folder keeps nothing here (root)")
	}
	line, _ := json.Marshal(atExitEntry{Dir: filepath.Dir(stuck), Pattern: "stuck"})
	for _, tc := range []struct {
		in       string
		pause    time.Duration
		min, max time.Duration
	}{
		{string(line) + "\n{\"Done\":true}\n", time.Hour, 0, time.Second},
		{string(line) + "\n", 10 * time.Millisecond, 290 * time.Millisecond, 5 * time.Second},
	} {
		start := time.Now()
		removeAfter(strings.NewReader(tc.in), tc.pause)
		if took := time.Since(start); took < tc.min || took > tc.max {
			t.Errorf("%q: took %v", tc.in, took)
		}
	}
	if !exists(stuck) {
		t.Fatal("removed from a read-only folder")
	}
}

// After a process that ended early, matches that show up again within a few
// pauses (a Mill daemon that was starting) are removed too.
func TestRemoveAfterWatchesAWhile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a", "processId")
	mkdirs(t, filepath.Dir(f))
	line, _ := json.Marshal(atExitEntry{Dir: dir, Pattern: "*/processId"})
	r, w := io.Pipe()
	finished := make(chan struct{})
	go func() {
		removeAfter(r, 50*time.Millisecond)
		close(finished)
	}()
	w.Write(append(line, '\n'))
	w.Close()
	time.Sleep(60 * time.Millisecond)
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	<-finished
	if exists(f) {
		t.Error("kept a match written after the first pass")
	}
}

func TestRemoveAtExitBadPattern(t *testing.T) {
	for _, pattern := range []string{"[", "../x", "/abs", ""} {
		if err := RemoveAtExit(t.TempDir(), pattern); err == nil {
			t.Errorf("%q: no error", pattern)
		}
	}
	StopAtExit()
}

// RemoveAtExit's child removes what was registered when the tests have run
// (StopAtExit), and only then.
func TestStopAtExit(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a", "processId")
	mkdirs(t, filepath.Dir(f))
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAtExit(dir, "*/processId"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !exists(f) {
		t.Fatal("removed while the process runs")
	}
	StopAtExit()
	if exists(f) {
		t.Fatal("kept after StopAtExit")
	}
	StopAtExit()
}

// A go test -timeout panic skips done: the private cache a test process
// used goes once that process has ended (#60). The helper is this test
// binary run again with a short timeout.
func TestPrivateCacheAfterTimeout(t *testing.T) {
	base := plainDir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestPrivateCacheHelper$", "-test.timeout=3s")
	cmd.Env = append(os.Environ(), "JVMUP_TESTCACHE_HELPER="+base)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "test timed out") {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(base, "cache"))
	if err != nil {
		t.Fatalf("helper made no private cache: %v\n%s", err, out)
	}
	cache := string(data)
	if !strings.HasPrefix(cache, filepath.Join(base, "jvmup-coursier-")) {
		t.Fatalf("private cache %q not in %s", cache, base)
	}
	for end := time.Now().Add(20 * time.Second); exists(cache); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("private cache %s kept after the timeout", cache)
		}
	}
}

func TestPrivateCacheHelper(t *testing.T) {
	base := os.Getenv("JVMUP_TESTCACHE_HELPER")
	if base == "" {
		t.Skip("run by TestPrivateCacheAfterTimeout")
	}
	tempBases = func() []string { return []string{base} }
	env := map[string]string{}
	get, set := fakeEnv(env)
	// No user cache folder: a private cache.
	ok(use("", "", get, set, noSbt))
	cache := env["COURSIER_CACHE"]
	mkdirs(t, filepath.Join(cache, "https", "repo1.maven.org"))
	if err := os.WriteFile(filepath.Join(base, "cache"), []byte(filepath.Dir(cache)), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
}
