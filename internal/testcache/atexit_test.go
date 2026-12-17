package testcache

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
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

// hold keeps file from being removed until release: on Windows, where a
// process that is ending may hold a registered file open past the retry
// window, it is held open (#72); elsewhere its folder is made read-only.
func hold(t *testing.T, file string) (release func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return func() { f.Close() }
	}
	if os.Geteuid() == 0 {
		t.Skip("a read-only folder keeps nothing from root")
	}
	dir := filepath.Dir(file)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	return func() { os.Chmod(dir, 0o755) }
}

// heldFile is a registered file that hold keeps, and its entry.
func heldFile(t *testing.T) (string, []byte) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "locked")
	mkdirs(t, dir)
	file := filepath.Join(dir, "stuck")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(atExitEntry{Dir: dir, Pattern: "stuck"})
	return file, line
}

// What cannot be removed, such as a file another process keeps open on
// Windows, costs one pass after the tests' cleanups have run (Done), and a
// bounded number of pauses after a process that ended early; it stays.
func TestRemoveAfterGivesUp(t *testing.T) {
	file, line := heldFile(t)
	hold(t, file)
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
	if !exists(file) {
		t.Fatal("removed a file that is held")
	}
}

// A file held for part of the retry window is removed once it is let go.
func TestRemoveAfterOutlastsAHold(t *testing.T) {
	file, line := heldFile(t)
	release := hold(t, file)
	time.AfterFunc(120*time.Millisecond, release)
	removeAfter(strings.NewReader(string(line)+"\n"), 50*time.Millisecond)
	if exists(file) {
		t.Fatal("kept a file let go within the retry window")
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

// useBase points the record folders at a temporary folder of the test's
// and returns it; the test's child is stopped at the end.
func useBase(t *testing.T) string {
	t.Helper()
	StopAtExit()
	base := filepath.Join(t.TempDir(), "at-exit")
	old := atExitBase
	atExitBase = func() string { return base }
	t.Cleanup(func() {
		StopAtExit()
		atExitBase = old
	})
	return base
}

// records returns the record folders in base.
func records(t *testing.T, base string) []string {
	t.Helper()
	des, err := os.ReadDir(base)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var recs []string
	for _, de := range des {
		recs = append(recs, filepath.Join(base, de.Name()))
	}
	return recs
}

// RemoveAtExit's child removes what was registered when the tests have run
// (StopAtExit), and only then; the record of what was registered goes too.
func TestStopAtExit(t *testing.T) {
	base := useBase(t)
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
	recs := records(t, base)
	if len(recs) != 1 {
		t.Fatalf("records %v", recs)
	}
	data, err := os.ReadFile(filepath.Join(recs[0], entriesFile))
	if want, _ := json.Marshal(atExitEntry{Dir: dir, Pattern: "*/processId"}); err != nil || string(data) != string(want)+"\n" {
		t.Errorf("record %q %v", data, err)
	}
	StopAtExit()
	if exists(f) {
		t.Fatal("kept after StopAtExit")
	}
	if recs := records(t, base); len(recs) != 0 {
		t.Errorf("kept records %v", recs)
	}
	StopAtExit()
}

// The records stay in the temp folder the process started with, also when
// a test points TMPDIR at a folder of its own, and their folder is the
// user's own.
func TestAtExitBase(t *testing.T) {
	want := atExitBase()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, t.TempDir())
	}
	if got := atExitBase(); got != want || filepath.Dir(got) != filepath.Clean(startTemp) {
		t.Errorf("record folder %s, want %s in %s", got, want, startTemp)
	}
	if uid := os.Getuid(); uid >= 0 && filepath.Base(want) != "jvmup-at-exit-"+strconv.Itoa(uid) {
		t.Errorf("record folder %s is not per user", want)
	}
}

// The record folder is only this user's: a sweep removes what the records
// in it list.
func TestRemoveAtExitForeignBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the temp folder is the user's own on Windows")
	}
	base := useBase(t)
	mkdirs(t, base)
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAtExit(t.TempDir(), "."); err == nil {
		t.Fatal("no error for a record folder others may write to")
	}
}

// On Windows the child runs from a copy of the test binary in its record
// folder, not from go test's work folder, which go test could then not
// remove after a timeout; the copy goes with the record (#72).
func TestRemoveAtExitCopiesTestBinary(t *testing.T) {
	base := useBase(t)
	copyTestBinary = true
	t.Cleanup(func() { copyTestBinary = runtime.GOOS == "windows" })
	dir := t.TempDir()
	if err := RemoveAtExit(dir, "."); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	child := atExit.cmd.Path
	if recs := records(t, base); len(recs) != 1 || child != filepath.Join(recs[0], filepath.Base(exe)) {
		t.Fatalf("child %s, records %v", child, recs)
	}
	StopAtExit()
	if exists(dir) || exists(child) {
		t.Fatal("kept what was registered or the copy")
	}
}

// A sweep removes what the records of ended test processes list, once, and
// the records; a record still held, made a moment ago or its own stays.
func TestSweep(t *testing.T) {
	base := t.TempDir()
	targets := t.TempDir()
	now := time.Now()
	old := now.Add(-2 * sweepGrace)
	record := func(name string, mtime time.Time, lines ...string) (rec, target string) {
		rec = filepath.Join(base, name)
		target = filepath.Join(targets, name)
		mkdirs(t, rec, target)
		line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
		data := string(line) + "\n" + strings.Join(lines, "")
		if err := os.WriteFile(filepath.Join(rec, entriesFile), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(rec, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return rec, target
	}
	deadRec, deadTarget := record("dead", old, `{"Dir":"`) // cut short by a kill
	heldRec, heldTarget := record("held", old)
	f, err := holdRecord(filepath.Join(heldRec, entriesFile), os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	youngRec, youngTarget := record("young", now)
	ownRec, ownTarget := record("own", old)
	// A child on Windows could not remove the copy of the test binary it
	// ran, only its entries.
	leftRec := filepath.Join(base, "left")
	mkdirs(t, leftRec)
	os.Chtimes(leftRec, old, old)

	sweep(base, ownRec, now)
	for _, gone := range []string{deadRec, deadTarget, leftRec} {
		if exists(gone) {
			t.Errorf("kept %s", gone)
		}
	}
	for _, kept := range []string{heldRec, heldTarget, youngRec, youngTarget, ownRec, ownTarget} {
		if !exists(kept) {
			t.Errorf("removed %s", kept)
		}
	}
}

// When the test process and its child are both killed, what they
// registered stays, and the child of the next test process removes it
// (#72). The helper is this test binary run again; it runs its child from
// a copy of the test binary, as on Windows.
func TestBothKilled(t *testing.T) {
	base := useBase(t)
	work := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBothKilledHelper$", "-test.timeout=10m")
	cmd.Env = append(os.Environ(), "JVMUP_TESTCACHE_KILLED="+work, "JVMUP_TESTCACHE_KILLED_BASE="+base)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	var pid int
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		data, err := os.ReadFile(filepath.Join(work, "child"))
		if err == nil {
			if pid, err = strconv.Atoi(string(data)); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("the helper started no child")
		}
	}
	child, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	// The child first: it would clean up after the helper.
	if err := child.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	waitGone(t, child)
	target := filepath.Join(work, "target")
	recs := records(t, base)
	if !exists(target) || len(recs) != 1 {
		t.Fatalf("target kept %v, records %v", exists(target), recs)
	}
	// Older than a sweep's grace.
	old := time.Now().Add(-2 * sweepGrace)
	if err := os.Chtimes(recs[0], old, old); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Fatal(err)
	}
	StopAtExit()
	// Windows may hold the killed child's copy of the test binary a moment
	// longer: a record without entries is removed by the sweep after.
	if exists(target) || exists(filepath.Join(recs[0], entriesFile)) || runtime.GOOS != "windows" && exists(recs[0]) {
		t.Fatalf("the next child kept the target (%v) or the record (%v)", exists(target), exists(recs[0]))
	}
}

// waitGone waits until p, killed, has ended.
func waitGone(t *testing.T, p *os.Process) {
	t.Helper()
	if runtime.GOOS == "windows" {
		p.Wait()
		return
	}
	for end := time.Now().Add(20 * time.Second); p.Signal(syscall.Signal(0)) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("process %d still runs", p.Pid)
		}
	}
}

func TestBothKilledHelper(t *testing.T) {
	work := os.Getenv("JVMUP_TESTCACHE_KILLED")
	if work == "" {
		t.Skip("run by TestBothKilled")
	}
	atExitBase = func() string { return os.Getenv("JVMUP_TESTCACHE_KILLED_BASE") }
	copyTestBinary = true
	target := filepath.Join(work, "target")
	mkdirs(t, target)
	if err := RemoveAtExit(target, "."); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "child"), []byte(strconv.Itoa(atExit.cmd.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
}

// A go test -timeout panic skips done: the private cache a test process
// used goes once that process has ended (#60), and so do the child's record
// and the copy of the test binary it runs on Windows (#72). The helper is
// this test binary run again with a short timeout.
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
	// The child removes its record, except, on Windows, the copy of the
	// test binary it runs: that goes once the child has ended.
	recBase := filepath.Join(base, "at-exit")
	kept := func() bool {
		if exists(cache) {
			return true
		}
		for _, rec := range records(t, recBase) {
			if runtime.GOOS != "windows" || exists(filepath.Join(rec, entriesFile)) || os.RemoveAll(rec) != nil {
				return true
			}
		}
		return false
	}
	for end := time.Now().Add(20 * time.Second); kept(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("private cache %s (%v) or records %v kept after the timeout", cache, exists(cache), records(t, recBase))
		}
	}
}

func TestPrivateCacheHelper(t *testing.T) {
	base := os.Getenv("JVMUP_TESTCACHE_HELPER")
	if base == "" {
		t.Skip("run by TestPrivateCacheAfterTimeout")
	}
	tempBases = func() []string { return []string{base} }
	atExitBase = func() string { return filepath.Join(base, "at-exit") }
	copyTestBinary = true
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
