package testcache

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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

// onTryPause has f run at each pause between two tries of what another
// cleanup may be in the way of (tryPause), instead of the wait: n counts them
// from 1. pauses returns how many there were.
func onTryPause(t *testing.T, f func(n int)) (pauses func() int) {
	t.Helper()
	n := 0
	saved := tryPause
	t.Cleanup(func() { tryPause = saved })
	tryPause = func(time.Duration) {
		n++
		f(n)
	}
	return func() int { return n }
}

// onPause has f run at each pause between two passes of a removal, instead of
// the wait: n counts the pauses from 1, d is how long each would be. What a
// test does between two passes then falls there however slow the machine is
// (#199). pauses returns how many there were.
func onPause(t *testing.T, f func(n int, d time.Duration)) (pauses func() int) {
	t.Helper()
	n := 0
	saved := pauseFor
	t.Cleanup(func() { pauseFor = saved })
	pauseFor = func(d time.Duration) {
		n++
		f(n, d)
	}
	return func() int { return n }
}

// What cannot be removed, such as a file another process keeps open on
// Windows, costs one pass after the tests' cleanups have run (Done), and a
// bounded number of pauses after a process that ended early; it stays.
func TestRemoveAfterGivesUp(t *testing.T) {
	file, line := heldFile(t)
	hold(t, file)
	for _, tc := range []struct {
		in     string
		pauses int
	}{
		{string(line) + "\n{\"Done\":true}\n", 0},
		{string(line) + "\n", 29},
	} {
		pauses := onPause(t, func(_ int, d time.Duration) {
			if d != time.Hour {
				t.Errorf("%q: a pause of %v", tc.in, d)
			}
		})
		removeAfter(strings.NewReader(tc.in), time.Hour)
		if got := pauses(); got != tc.pauses {
			t.Errorf("%q: %d pauses, want %d", tc.in, got, tc.pauses)
		}
	}
	if !exists(file) {
		t.Fatal("removed a file that is held")
	}
}

// A file held for part of the retry window, here until its last pause, is
// removed once it is let go.
func TestRemoveAfterOutlastsAHold(t *testing.T) {
	file, line := heldFile(t)
	release := hold(t, file)
	onPause(t, func(n int, _ time.Duration) {
		if n == 29 {
			release()
		}
	})
	removeAfter(strings.NewReader(string(line)+"\n"), time.Hour)
	if exists(file) {
		t.Fatal("kept a file let go within the retry window")
	}
}

// After a process that ended early, matches that show up within the first
// four pauses (a Mill daemon that was starting) are removed too, also when
// the passes before found nothing; by the child of a process with a record
// (removeOwn) as by one without.
func TestRemoveAfterWatchesAWhile(t *testing.T) {
	for _, record := range []bool{false, true} {
		if record && !canClaim {
			continue
		}
		// 0: nothing shows up, and the child does not watch for longer.
		for at := range 5 {
			dir := t.TempDir()
			f := filepath.Join(dir, "a", "processId")
			mkdirs(t, filepath.Dir(f))
			pauses := onPause(t, func(n int, _ time.Duration) {
				if n == at {
					if err := os.WriteFile(f, nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			})
			e := atExitEntry{Dir: dir, Pattern: "*/processId"}
			if record {
				base := ownBase(t)
				removeOwn([]string{base}, writeRecord(t, filepath.Join(base, "own"), e), []atExitEntry{e}, false, time.Hour)
			} else {
				line, _ := json.Marshal(e)
				removeAfter(strings.NewReader(string(line)+"\n"), time.Hour)
			}
			if got := pauses(); got < 4 || at == 0 && got != 4 {
				t.Errorf("record %v, a match written at pause %d: %d pauses, want 4, or more after a late match", record, at, got)
			}
			if exists(f) {
				t.Errorf("record %v: kept a match written at pause %d", record, at)
			}
		}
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

// The tests of this package, and the helpers they run, keep off the old
// records in the temp folder; those that look at such a folder set
// legacyBase.
func init() { legacyBase = func() string { return "" } }

// realLegacyBase is legacyBase as the tests found it.
var realLegacyBase = legacyBase

// useBase points the record folders at a temporary folder of the test's
// and returns it; the test's child is stopped at the end.
func useBase(t *testing.T) string {
	t.Helper()
	StopAtExit()
	base := filepath.Join(t.TempDir(), atExitName)
	old := atExitBase
	atExitBase = func() string { return base }
	t.Cleanup(func() {
		StopAtExit()
		atExitBase = old
	})
	return base
}

// filesOf are the entries files of the record rec (entriesFiles).
func filesOf(rec string) []string {
	files, _ := entriesFiles(rec)
	return files
}

// records returns the record folders in base, not its lock file.
func records(t *testing.T, base string) []string {
	t.Helper()
	des, err := os.ReadDir(base)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var recs []string
	for _, de := range des {
		if de.IsDir() {
			recs = append(recs, filepath.Join(base, de.Name()))
		}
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

// The records are in the user cache folder the process started with: the
// same for a test process started with another temp folder, whose records a
// sweep must see too (#116), and when a test points HOME or TMPDIR at a
// folder of its own. Their folder is per user.
func TestAtExitBase(t *testing.T) {
	want := atExitBase()
	if uid := os.Getuid(); uid >= 0 && filepath.Base(want) != "jvmup-at-exit-"+strconv.Itoa(uid) {
		t.Errorf("record folder %s is not per user", want)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("no user cache folder, so the temp folder: %v", err)
	}
	if filepath.Dir(want) != filepath.Clean(cache) {
		t.Errorf("record folder %s, want it in %s", want, cache)
	}
	out := filepath.Join(t.TempDir(), "base")
	cmd := exec.Command(os.Args[0], "-test.run=^TestAtExitBaseHelper$", "-test.timeout=10m")
	cmd.Env = append(os.Environ(), "JVMUP_TESTCACHE_BASE_OUT="+out)
	other := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		cmd.Env = append(cmd.Env, name+"="+other)
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, b)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != want {
		t.Errorf("a test process started with TMPDIR %s keeps its records in %q (%v), want %s", other, got, err, want)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "HOME", "XDG_CACHE_HOME", "LocalAppData"} {
		t.Setenv(name, t.TempDir())
	}
	if got := atExitBase(); got != want {
		t.Errorf("record folder %s after the test moved HOME and TMPDIR, want %s", got, want)
	}
}

func TestAtExitBaseHelper(t *testing.T) {
	out := os.Getenv("JVMUP_TESTCACHE_BASE_OUT")
	if out == "" {
		t.Skip("run by TestAtExitBase")
	}
	if err := os.WriteFile(out, []byte(atExitBase()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// touch makes the file p, whole, for a process that waits for it.
func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p+".new", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p+".new", p); err != nil {
		t.Fatal(err)
	}
}

// waitFile waits up to d for the file p.
func waitFile(t *testing.T, p string, d time.Duration) {
	t.Helper()
	for end := time.Now().Add(d); !exists(p); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s after %v", p, d)
		}
	}
}

// helperWait is how long a helper waits to be told to go on.
const helperWait = 2 * time.Minute

// helper starts this test binary again to run the test named run, with env,
// and stops it, by its process, when the test ends. One that a timeout
// panic leaves running ends within helperWait.
func helper(t *testing.T, run string, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+run+"$", fmt.Sprintf("-test.timeout=%v", helperWait+time.Minute))
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd
}

// The child sweeps and removes only a record it can hold in a folder named
// for this user's records: a stray or old JVMUP_TESTCACHE_AT_EXIT value
// ("1") removes nothing next to it.
func TestRunChildForeignRecord(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * sweepGrace)
	sibling := filepath.Join(dir, "unrelated")
	mkdirs(t, sibling)
	os.Chtimes(sibling, old, old)
	target := filepath.Join(dir, "target")
	mkdirs(t, target)
	line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
	t.Chdir(dir)
	for _, rec := range []string{"1", filepath.Join(dir, "rec")} {
		mkdirs(t, filepath.Join(dir, "rec"))
		runChild(rec, "", strings.NewReader(string(line)+"\n{\"Done\":true}\n"), time.Millisecond)
		if !exists(sibling) || !exists(filepath.Join(dir, "rec")) {
			t.Fatalf("%q: removed a folder next to it or the record", rec)
		}
		if exists(target) {
			t.Errorf("%q: kept what was registered", rec)
		}
		mkdirs(t, target)
	}
	// A record of this user's is swept next to and removed.
	base := filepath.Join(dir, atExitName)
	rec := filepath.Join(base, "rec")
	mkdirs(t, rec)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rec, entriesFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(base, "stale")
	mkdirs(t, stale)
	os.Chtimes(stale, old, old)
	runChild(rec, "", strings.NewReader(""), time.Millisecond)
	if exists(rec) || exists(stale) {
		t.Errorf("kept the record (%v) or a stale one (%v)", exists(rec), exists(stale))
	}
}

// The record folder is only this user's: a sweep removes what the records
// in it list. Without one, the child still cleans up after the test
// process; only a sweep cannot.
func TestRemoveAtExitForeignBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("folder permissions do not say who may write on Windows")
	}
	base := useBase(t)
	mkdirs(t, base)
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := RemoveAtExit(dir, "."); err != nil {
		t.Fatal(err)
	}
	if atExit.rec != "" || len(records(t, base)) != 0 {
		t.Fatalf("a record %q in a folder others may write to", atExit.rec)
	}
	StopAtExit()
	if exists(dir) {
		t.Fatal("kept what was registered")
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
	// A sweep that was killed after it claimed the entries file.
	claimedRec, claimedTarget := record("claimed", old)
	if err := os.Rename(filepath.Join(claimedRec, entriesFile), filepath.Join(claimedRec, entriesFile+".claimed-1-1")); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(claimedRec, old, old)
	// A child on Windows could not remove the copy of the test binary it
	// ran, only its entries.
	leftRec := filepath.Join(base, "left")
	mkdirs(t, leftRec)
	os.Chtimes(leftRec, old, old)

	sweep([]string{base}, ownRec, now)
	for _, gone := range []string{deadRec, deadTarget, leftRec, claimedRec, claimedTarget} {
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

// A path listed by an ended test process's record may be in use again by a
// running one that registered the same fixed path (#102): a sweep leaves
// what a record it did not claim lists (held, made a moment ago or its own),
// and what holds or lies in it, and keeps the ended record for a later sweep.
// Other matches of that record go, and ended records listing the same path
// do not keep each other's.
func TestSweepPathInUse(t *testing.T) {
	base := t.TempDir()
	targets := t.TempDir()
	now := time.Now()
	old := now.Add(-2 * sweepGrace)
	target := func(elems ...string) string {
		p := filepath.Join(append([]string{targets}, elems...)...)
		mkdirs(t, p)
		return p
	}
	record := func(name string, mtime time.Time, entries ...atExitEntry) string {
		rec := filepath.Join(base, name)
		mkdirs(t, rec)
		var data strings.Builder
		enc := json.NewEncoder(&data)
		for _, e := range entries {
			enc.Encode(e)
		}
		if err := os.WriteFile(filepath.Join(rec, entriesFile), []byte(data.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(rec, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	shared, free := target("shared"), target("free")
	outer := target("outer")
	inner := target("outer", "inner", "out", "mill-daemon")
	millDaemon, other := target("m", "out", "mill-daemon"), target("m", "other")
	twin := target("twin")

	heldRec := record("held", old, atExitEntry{Dir: shared, Pattern: "."})
	f, err := holdRecord(filepath.Join(heldRec, entriesFile), os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	record("young", now, atExitEntry{Dir: filepath.Join(targets, "outer", "inner", "out"), Pattern: "*/processId"})
	own := record("own", old, atExitEntry{Dir: filepath.Join(targets, "m"), Pattern: "out/*"})
	reused := record("reused", old, atExitEntry{Dir: shared, Pattern: "."}, atExitEntry{Dir: free, Pattern: "."})
	holds := record("holds", old, atExitEntry{Dir: outer, Pattern: "."})
	in := record("in", old, atExitEntry{Dir: millDaemon, Pattern: "."}, atExitEntry{Dir: other, Pattern: "."})
	twin1 := record("twin1", old, atExitEntry{Dir: twin, Pattern: "."})
	twin2 := record("twin2", old, atExitEntry{Dir: twin, Pattern: "."})

	sweep([]string{base}, own, now)
	for _, kept := range []string{shared, inner, millDaemon, reused, holds, in} {
		if !exists(kept) {
			t.Errorf("removed %s", kept)
		}
	}
	for _, rec := range []string{reused, holds, in} {
		if entries, _ := filepath.Glob(filepath.Join(rec, entriesFile+"*")); len(entries) != 1 {
			t.Errorf("%s keeps entries %v", rec, entries)
		}
	}
	for _, gone := range []string{free, other, twin, twin1, twin2} {
		if exists(gone) {
			t.Errorf("kept %s", gone)
		}
	}

	// Once the path is no longer listed, a later sweep finishes the record.
	f.Close()
	if err := os.RemoveAll(heldRec); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(reused, old, old)
	sweep([]string{base}, own, now)
	if exists(shared) || exists(reused) {
		t.Errorf("kept %s (%v) or its record (%v)", shared, exists(shared), exists(reused))
	}
}

// Two running test processes may register the same fixed path (#116): the
// child of the one that ends first leaves it, as the other's record lists
// it, and keeps its own record for a later sweep; the child of the other
// removes it, as no record held lists it any more, also when both end
// together. The helpers are this test binary run again.
func TestRemoveAtExitSharedPath(t *testing.T) {
	base := useBase(t)
	work := t.TempDir()
	shared := filepath.Join(t.TempDir(), "fixed")
	mkdirs(t, shared)
	start := func(name string) *exec.Cmd {
		cmd := helper(t, "TestRemoveAtExitSharedPathHelper", "JVMUP_TESTCACHE_SHARED="+work, "JVMUP_TESTCACHE_SHARED_NAME="+name,
			"JVMUP_TESTCACHE_SHARED_BASE="+base, "JVMUP_TESTCACHE_SHARED_PATH="+shared)
		waitFile(t, filepath.Join(work, name+".ready"), 20*time.Second)
		return cmd
	}
	stop := func(name string, cmd *exec.Cmd) {
		touch(t, filepath.Join(work, name+".stop"))
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %s: %v", name, err)
		}
	}
	a, b := start("a"), start("b")
	stop("a", a)
	if !exists(shared) {
		t.Fatal("the first child removed a path the other process uses")
	}
	recs := records(t, base)
	if len(recs) != 2 {
		t.Fatalf("records %v, want the first one kept and the other's", recs)
	}
	if !slices.ContainsFunc(recs, func(rec string) bool { return handedOver(filesOf(rec)) }) {
		t.Errorf("records %v, want the first one handed over", recs)
	}
	stop("b", b)
	if exists(shared) {
		t.Fatal("kept a path no running process lists")
	}
	// The first child handed its record over, more than keptWait before the
	// other process ended: the other's child finishes it (#146).
	if recs := records(t, base); len(recs) != 0 {
		t.Fatalf("records %v left", recs)
	}
	// Two that end together: the child that checks last removes the path,
	// whatever the other's child is doing.
	mkdirs(t, shared)
	c, d := start("c"), start("d")
	touch(t, filepath.Join(work, "c.stop"))
	touch(t, filepath.Join(work, "d.stop"))
	for _, cmd := range []*exec.Cmd{c, d} {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	if exists(shared) {
		t.Error("both ended together, and the path was kept")
	}
	// And neither record stays, listing a path already gone (#133).
	if recs := records(t, base); len(recs) != 0 {
		t.Errorf("records %v left after both ended together", recs)
	}
}

// A record that a cleanup has claimed is of a test process that has ended:
// it keeps nothing from the child of another that ends with it (#116).
func TestRemoveOwnClaimedRecord(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base := filepath.Join(t.TempDir(), atExitName)
	shared := t.TempDir()
	line, _ := json.Marshal(atExitEntry{Dir: shared, Pattern: "."})
	rec := func(name string) string {
		rec := filepath.Join(base, name)
		mkdirs(t, rec)
		if err := os.WriteFile(filepath.Join(rec, entriesFile), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	other, own := rec("other"), rec("own")
	f, ok := claimRecord(filepath.Join(other, entriesFile))
	if !ok {
		t.Fatal("no claim")
	}
	defer f.Close()
	if recordHeld(f.Name()) {
		t.Error("a claimed record counts as held by a running test process")
	}
	removeOwn([]string{base}, own, []atExitEntry{{Dir: shared, Pattern: "."}}, true, time.Millisecond)
	if exists(shared) || exists(own) {
		t.Errorf("kept the path (%v) or the record (%v) for a record claimed", exists(shared), exists(own))
	}
	// One that a running test process holds keeps it.
	saved := keptWait
	keptWait = 100 * time.Millisecond
	t.Cleanup(func() { keptWait = saved })
	mkdirs(t, shared)
	own = rec("own")
	held, err := holdRecord(filepath.Join(rec("live"), entriesFile), os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if !recordHeld(filepath.Join(base, "live", entriesFile)) {
		t.Error("a held record does not count as held")
	}
	removeOwn([]string{base}, own, []atExitEntry{{Dir: shared, Pattern: "."}}, true, time.Millisecond)
	if !exists(shared) || !exists(own) {
		t.Errorf("removed the path (%v) or the record (%v) that a running process lists", !exists(shared), !exists(own))
	}
}

func TestRemoveAtExitSharedPathHelper(t *testing.T) {
	work := os.Getenv("JVMUP_TESTCACHE_SHARED")
	if work == "" {
		t.Skip("run by TestRemoveAtExitSharedPath")
	}
	atExitBase = func() string { return os.Getenv("JVMUP_TESTCACHE_SHARED_BASE") }
	name := os.Getenv("JVMUP_TESTCACHE_SHARED_NAME")
	if err := RemoveAtExit(os.Getenv("JVMUP_TESTCACHE_SHARED_PATH"), "."); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(work, name+".ready"))
	waitFile(t, filepath.Join(work, name+".stop"), helperWait)
	StopAtExit()
}

// blockedSweep has a helper, this test binary run again, sweep base, where a
// record of an ended test process lists entries; the helper stops just
// before it removes block, until release. wait waits for it to end.
func blockedSweep(t *testing.T, base, block string, entries ...atExitEntry) (release, wait func()) {
	t.Helper()
	return blockedLegacySweep(t, base, "", block, entries...)
}

// blockedLegacySweep is blockedSweep with legacy as the old folder of
// records ("" for none).
func blockedLegacySweep(t *testing.T, base, legacy, block string, entries ...atExitEntry) (release, wait func()) {
	t.Helper()
	dead := filepath.Join(base, "dead")
	mkdirs(t, dead)
	var data strings.Builder
	enc := json.NewEncoder(&data)
	for _, e := range entries {
		enc.Encode(e)
	}
	// Made a moment ago: the sweep of this process's own child leaves it.
	if err := os.WriteFile(filepath.Join(dead, entriesFile), []byte(data.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	cmd := helper(t, "TestBlockedSweepHelper", "JVMUP_TESTCACHE_BLOCKED="+work, "JVMUP_TESTCACHE_BLOCKED_BASE="+base,
		"JVMUP_TESTCACHE_BLOCKED_LEGACY="+legacy, "JVMUP_TESTCACHE_BLOCKED_AT="+block)
	waitFile(t, filepath.Join(work, "removing"), 20*time.Second)
	return func() { touch(t, filepath.Join(work, "go")) }, func() {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper: %v", err)
		}
	}
}

func TestBlockedSweepHelper(t *testing.T) {
	work := os.Getenv("JVMUP_TESTCACHE_BLOCKED")
	if work == "" {
		t.Skip("run by blockedSweep")
	}
	block := os.Getenv("JVMUP_TESTCACHE_BLOCKED_AT")
	removeAll = func(p string) error {
		if p == block {
			touch(t, filepath.Join(work, "removing"))
			waitFile(t, filepath.Join(work, "go"), helperWait)
		}
		return os.RemoveAll(p)
	}
	// The record is as old as an ended test process's.
	base := os.Getenv("JVMUP_TESTCACHE_BLOCKED_BASE")
	sweep(recordBases(base, os.Getenv("JVMUP_TESTCACHE_BLOCKED_LEGACY")), "", time.Now().Add(2*sweepGrace))
}

// A cleanup holds the claim of a record while it removes the record's
// matches, a while for a large cache, and only a registration of a path it
// may remove waits for that (#116): a path in what it is removing,
// registered meanwhile and used once registered, stays. Other registrations
// do not wait.
func TestSweepClaimWait(t *testing.T) {
	base := useBase(t)
	// This process's record, older than the sweep's claim.
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	mkdirs(t, filepath.Join(gone, "in"))
	release, wait := blockedSweep(t, base, gone, atExitEntry{Dir: gone, Pattern: "."})
	start := time.Now()
	for range 20 {
		if err := RemoveAtExit(t.TempDir(), "."); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > claimWait/2 {
		t.Errorf("20 registrations of other paths took %v during a removal", took)
	}
	used := filepath.Join(gone, "in", "used")
	registered := make(chan error, 1)
	go func() {
		err := RemoveAtExit(filepath.Join(gone, "in"), "*")
		if err == nil {
			err = os.MkdirAll(used, 0o755)
		}
		registered <- err
	}()
	select {
	case err := <-registered:
		release()
		wait()
		t.Fatalf("a registration of a path the sweep is removing did not wait (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	// Meanwhile another registration of this process does not wait.
	start = time.Now()
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Error(err)
	}
	if took := time.Since(start); took > claimWait/2 {
		t.Errorf("a registration of another path waited %v for one that waits", took)
	}
	release()
	if err := <-registered; err != nil {
		t.Error(err)
	}
	wait()
	if !exists(used) {
		t.Errorf("the sweep removed %s, registered and then used", used)
	}
}

// A cleanup that does not go on (a test run suspended in the middle of one)
// holds up a registration of a path it may remove for claimWait, once: the
// next ones do not wait for it again (#116). They report what it may still
// remove.
func TestSweepClaimStuck(t *testing.T) {
	base := useBase(t)
	saved := claimWait
	claimWait = 1500 * time.Millisecond
	t.Cleanup(func() { claimWait = saved })
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Fatal(err)
	}
	fixed, gone := filepath.Join(t.TempDir(), "fixed"), filepath.Join(t.TempDir(), "gone")
	mkdirs(t, fixed, gone)
	release, wait := blockedSweep(t, base, gone, atExitEntry{Dir: fixed, Pattern: "."}, atExitEntry{Dir: gone, Pattern: "."})
	start := time.Now()
	if err := RemoveAtExit(fixed, "."); err == nil || !strings.Contains(err.Error(), "may still be removed") {
		t.Errorf("no error for a path a stuck cleanup may remove: %v", err)
	}
	if took := time.Since(start); took < claimWait {
		t.Errorf("waited %v, less than claimWait", took)
	}
	start = time.Now()
	for range 5 {
		if err := RemoveAtExit(filepath.Join(fixed, "sub"), "."); err == nil {
			t.Error("no error for a path a stuck cleanup may remove")
		}
	}
	if took := time.Since(start); took > claimWait {
		t.Errorf("waited again for a stuck cleanup: %v", took)
	}
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Error(err)
	}
	release()
	wait()
	if exists(gone) || !exists(fixed) {
		t.Errorf("after the sweep: %s kept %v, %s kept %v", gone, exists(gone), fixed, exists(fixed))
	}
}

// A child whose own record a sweep has claimed leaves the removal to that
// sweep, and the record.
func TestRemoveOwnRecordClaimed(t *testing.T) {
	base := filepath.Join(t.TempDir(), atExitName)
	rec := filepath.Join(base, "rec")
	mkdirs(t, rec)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
	if err := os.WriteFile(filepath.Join(rec, entriesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	f, ok := claimRecord(filepath.Join(rec, entriesFile))
	if !ok {
		t.Fatal("no claim")
	}
	defer f.Close()
	saved := claimOwnWait
	claimOwnWait = 100 * time.Millisecond
	t.Cleanup(func() { claimOwnWait = saved })
	removeOwn([]string{base}, rec, []atExitEntry{{Dir: target, Pattern: "."}}, true, time.Millisecond)
	if !exists(target) || !exists(rec) {
		t.Errorf("removed what a sweep has claimed (%v) or the record (%v)", !exists(target), !exists(rec))
	}
}

// What removing a path takes with it, against what an entry may match.
func TestOverlaps(t *testing.T) {
	abs := func(p string) string { return filepath.Join(string(filepath.Separator), filepath.FromSlash(p)) }
	for _, tc := range []struct {
		p, dir, pattern string
		want            bool
	}{
		{"a/b", "a/b", ".", true},
		{"a", "a/b", "x", true},
		{"a/b/c", "a/b", ".", true},
		{"a/b/out/x", "a/b", "out/*", true},
		{"a/b/out/x/y", "a/b", "out/*", true},
		{"a/b/out", "a/b", "out/*/processId", true},
		{"a/b/other", "a/b", "out/*", false},
		{"a/b/out/x/kept", "a/b", "*/processId", false},
		{"a/c", "a/b", ".", false},
		{"a/bc", "a/b", ".", false},
		{"A/B", "a/b", ".", foldCase},
		{"a/b/a", "a/b", "[^A]", true},
		{"a/b/OUT/x", "a/b", "out/*", foldCase},
		{"A/B/out/x", "a/b", "out/*", foldCase},
	} {
		if got := overlaps(abs(tc.p), abs(tc.dir), tc.pattern); got != tc.want {
			t.Errorf("overlaps(%s, %s, %q) = %v", tc.p, tc.dir, tc.pattern, got)
		}
	}
}

func everyRecord(string, string) bool { return true }

// Paths are compared with links resolved, as far as they exist; a link is
// what removing it takes, not what it leads to, unless a record lists that
// link itself.
func TestInUseLinks(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "real")
	mkdirs(t, dest)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dest, link); err != nil {
		t.Skipf("no links: %v", err)
	}
	canonDest, err := canonical(dest)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := canonical(filepath.Join(link, "missing", "x")); err != nil || got != filepath.Join(canonDest, "missing", "x") {
		t.Errorf("canonical %s %v, want %s", got, err, filepath.Join(canonDest, "missing", "x"))
	}
	base := filepath.Join(dir, "base")
	live := func(dir string) {
		t.Helper()
		mkdirs(t, filepath.Join(base, "live"))
		line, _ := json.Marshal(atExitEntry{Dir: dir, Pattern: "."})
		if err := os.WriteFile(filepath.Join(base, "live", entriesFile), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live(dest)
	if inUse([]string{base}, everyRecord, link) {
		t.Error("a link into a path in use is in use")
	}
	if !inUse([]string{base}, everyRecord, filepath.Join(link, "sub")) {
		t.Error("a path in use through a link is not")
	}
	if inUse([]string{base}, func(rec, _ string) bool { return rec != filepath.Join(base, "live") }, dest) {
		t.Error("a claimed record keeps its path")
	}
	// Both records list the link.
	live(link)
	if !inUse([]string{base}, everyRecord, link) {
		t.Error("a link that a record lists is not in use")
	}
}

// A match may be a link to a folder elsewhere: what a record lists is
// compared also as written and by the matches there are now (#116).
func TestInUseLinkInMatch(t *testing.T) {
	dir := t.TempDir()
	out, elsewhere := filepath.Join(dir, "out"), filepath.Join(dir, "elsewhere")
	mkdirs(t, out, elsewhere)
	if err := os.Symlink(elsewhere, filepath.Join(out, "daemon")); err != nil {
		t.Skipf("no links: %v", err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "processId"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "base")
	mkdirs(t, filepath.Join(base, "live"))
	shared := atExitEntry{Dir: out, Pattern: "*/processId"}
	line, _ := json.Marshal(shared)
	if err := os.WriteFile(filepath.Join(base, "live", entriesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if !inUse([]string{base}, everyRecord, filepath.Join(out, "daemon", "processId")) {
		t.Error("a match through a link in it, which the record lists too, is not in use")
	}
	if !inUse([]string{base}, everyRecord, elsewhere) {
		t.Error("the folder a listed match leads into is not in use")
	}
	if !entriesOverlap(atExitEntry{Dir: elsewhere, Pattern: "."}, shared) || !entriesOverlap(shared, atExitEntry{Dir: elsewhere, Pattern: "."}) {
		t.Error("an entry and the folder its match leads into do not overlap")
	}
}

// Which entries a claim makes a registration wait for: those whose matches
// may be, hold or lie in each other's (#116). In one folder, patterns that
// cannot match the same name do not (#133).
func TestEntriesOverlap(t *testing.T) {
	dir := t.TempDir()
	at := func(p string) string { return filepath.Join(dir, filepath.FromSlash(p)) }
	for _, tc := range []struct {
		a, pa, b, pb string
		want         bool
	}{
		{"out", "*/processId", "out/daemon/logs", ".", false},
		{"out", "*/processId", "out/daemon", ".", true},
		{"out", "*/processId", "out/daemon/processId/x", ".", true},
		{"out", ".", "out/daemon", ".", true},
		{"out", ".", "other", ".", false},
		{"out/a", "*", "out/b", "*", false},
		// One folder.
		{"out", "a", "out", "b", false},
		{"out", "a", "out", "a", true},
		{"out", "a", "out", "a/b", true},
		{"out", "a/x", "out", "a/y", false},
		{"out", ".", "out", "b", true},
		{"out", "a", "out", "*", true},
		{"out", "[ab]", "out", "c", false},
		{"out", "[ab]", "out", "b/x", true},
		{"out", "*.jar", "out", "*.pom", true}, // two wildcards: may
		{"out", `\*`, "out", "b", false},
		{"out", `\*`, "out", "[*]", true}, // two patterns: may
		{"out", "a", "out", "A", foldCase},
		// One in the other: the names between, then the pattern.
		{"out/a", "x", "out", "a/y", false},
		{"out/a", "x", "out", "a/x/z", true},
		{"out/a", "x", "out", "b/x", false},
		{"out/a", "x", "out", "*/x", true},
		{"out/a", "x", "out", "*/y", false},
	} {
		a, b := atExitEntry{Dir: at(tc.a), Pattern: tc.pa}, atExitEntry{Dir: at(tc.b), Pattern: tc.pb}
		if got := entriesOverlap(a, b); got != tc.want {
			t.Errorf("entriesOverlap(%s %s, %s %s) = %v", tc.a, tc.pa, tc.b, tc.pb, got)
		}
		if got := entriesOverlap(b, a); got != tc.want {
			t.Errorf("entriesOverlap(%s %s, %s %s) = %v", tc.b, tc.pb, tc.a, tc.pa, got)
		}
	}
}

// A record folder that cannot be read may hold a claim: a registration
// waits for it, and then reports it (#116).
func TestOverlappingClaimsUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not keep this user from reading")
	}
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	mkdirs(t, locked)
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	e := atExitEntry{Dir: t.TempDir(), Pattern: "."}
	if got := overlappingClaims([]string{base}, "", e); len(got) != 1 || got[0] != locked {
		t.Errorf("claims %v, want %s", got, locked)
	}
	if got := overlappingClaims([]string{filepath.Join(base, "missing")}, "", e); len(got) != 0 {
		t.Errorf("claims %v in a folder of records not made yet", got)
	}
}

// The child runs with the profile folder the test process started with, in
// which its record folder is on Windows (#116).
func TestChildEnv(t *testing.T) {
	env := childEnv([]string{"A=1"})
	if runtime.GOOS != "windows" {
		if len(env) != 1 {
			t.Errorf("env %v", env)
		}
		return
	}
	if home, err := os.UserHomeDir(); err == nil && env[len(env)-1] != "USERPROFILE="+home {
		t.Errorf("env %v, want USERPROFILE=%s last", env, home)
	}
}

// The user cache folder may have pattern characters in its name: the child
// still finds its own record, and a sweep the others' (#116).
func TestRunChildBaseWithPatternChars(t *testing.T) {
	base := filepath.Join(t.TempDir(), "cache[1]", atExitName)
	mkdirs(t, base)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	target, staleTarget := t.TempDir(), t.TempDir()
	record := func(name string, e atExitEntry) string {
		rec := filepath.Join(base, name)
		mkdirs(t, rec)
		line, _ := json.Marshal(e)
		if err := os.WriteFile(filepath.Join(rec, entriesFile), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	stale := record("stale", atExitEntry{Dir: staleTarget, Pattern: "."})
	old := time.Now().Add(-2 * sweepGrace)
	os.Chtimes(stale, old, old)
	rec := record("rec", atExitEntry{Dir: target, Pattern: "."})
	line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
	runChild(rec, "", strings.NewReader(string(line)+"\n{\"Done\":true}\n"), time.Millisecond)
	// The child's own sweep may find stale held by its check a moment.
	sweep([]string{base}, "", time.Now())
	for _, p := range []string{target, rec, staleTarget, stale} {
		if exists(p) {
			t.Errorf("kept %s", p)
		}
	}
}

// The record of an ended test process that cannot be claimed because another
// cleanup looks at it this moment is claimed once it is let go, in the
// folder of records and in the old one, and not left to a sweep a minute
// later; one that stays held or claimed is left (#199). holdRecord and
// claimEntries stand in for the look: they hold the file against a claim
// everywhere, a look only for a moment nothing can hit on purpose. Except on
// Windows, a look (recordHeld) takes the lock of the one and then that of
// the other, and a sweep that met the second left the record (#243).
func TestRecordLookedAt(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	savedLook, savedDenied := lookWait, deniedWait
	t.Cleanup(func() { lookWait, deniedWait = savedLook, savedDenied })
	deniedWait = 0 // Only the claim pauses.
	for _, where := range []string{"records", "old folder"} {
		for _, how := range []string{"let go", "held", "claim let go", "claimed"} {
			t.Run(where+" "+how, func(t *testing.T) {
				base, target := ownBase(t), t.TempDir()
				rec := writeRecord(t, filepath.Join(base, "rec"), atExitEntry{Dir: target, Pattern: "."})
				var f *os.File
				if strings.HasPrefix(how, "claim") {
					var ok bool
					if f, ok = claimEntries(filesOf(rec)); !ok {
						t.Fatal("not claimed")
					}
				} else {
					var err error
					if f, err = holdRecord(filepath.Join(rec, entriesFile), os.O_RDONLY); err != nil {
						t.Fatal(err)
					}
				}
				defer f.Close()
				kept := how == "held" || how == "claimed"
				lookWait = time.Hour
				if kept {
					lookWait = 10 * time.Millisecond
				}
				pauses := onTryPause(t, func(int) {
					if kept {
						time.Sleep(time.Millisecond)
					} else {
						f.Close()
					}
				})
				now := time.Now().Add(2 * sweepGrace)
				if where == "records" {
					sweep([]string{base}, "", now)
				} else {
					moved := ownBase(t)
					adoptLegacy(base, moved, now)
					sweep([]string{moved}, "", now)
				}
				if exists(target) != kept || exists(rec) != kept {
					t.Errorf("kept the path (%v) and the record (%v), want %v", exists(target), exists(rec), kept)
				}
				if n := pauses(); !kept && n != 1 || kept && n == 0 {
					t.Errorf("%d pauses", n)
				}
			})
		}
	}
}

// A record folder that another cleanup reads at the moment it is removed,
// which on Windows keeps the folder but not what is in it, is removed once
// it is let go: a child's own record, one a sweep has claimed, one in the old
// folder, and one without entries (#199). hold stands in for the reader:
// elsewhere a read-only folder of records keeps the record folder in the
// same way.
func TestRecordFolderHeld(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	savedEmpty, savedLook, savedDenied := emptyWait, lookWait, deniedWait
	t.Cleanup(func() { emptyWait, lookWait, deniedWait = savedEmpty, savedLook, savedDenied })
	// Only the removal of the folder pauses.
	lookWait, deniedWait = 0, 0
	for _, tc := range []struct {
		name string
		run  func(base, rec string, e atExitEntry)
		bare bool // a record without entries
	}{
		{"child", func(base, rec string, e atExitEntry) {
			removeOwn([]string{base}, rec, []atExitEntry{e}, true, time.Hour)
		}, false},
		{"sweep", func(base, _ string, _ atExitEntry) { sweep([]string{base}, "", time.Now().Add(2*sweepGrace)) }, false},
		// Moved to another folder of records, which a sweep then sweeps.
		{"old folder", func(base, _ string, _ atExitEntry) {
			now, moved := time.Now().Add(2*sweepGrace), ownBase(t)
			adoptLegacy(base, moved, now)
			sweep([]string{moved}, "", now)
			if recs := records(t, moved); len(recs) != 0 {
				t.Errorf("records %v left", recs)
			}
		}, false},
		{"old folder without entries", func(base, _ string, _ atExitEntry) {
			adoptLegacy(base, ownBase(t), time.Now().Add(2*sweepGrace))
		}, true},
		{"sweep without entries", func(base, _ string, _ atExitEntry) { sweep([]string{base}, "", time.Now().Add(2*sweepGrace)) }, true},
	} {
		// let go at the first pause; never; and with another file in it.
		for _, how := range []string{"let go", "kept", "not empty"} {
			t.Run(tc.name+" "+how, func(t *testing.T) {
				base, target := ownBase(t), t.TempDir()
				e := atExitEntry{Dir: target, Pattern: "."}
				rec := writeRecord(t, filepath.Join(base, "rec"), e)
				if tc.bare {
					if err := os.Remove(filepath.Join(rec, entriesFile)); err != nil {
						t.Fatal(err)
					}
				}
				release := func() {}
				if how == "not empty" {
					// The copy of the test binary, which Windows keeps
					// while the child runs it.
					copied := filepath.Join(rec, "copy", "test.exe")
					mkdirs(t, filepath.Dir(copied))
					if err := os.WriteFile(copied, nil, 0o644); err != nil {
						t.Fatal(err)
					}
					release = hold(t, copied)
				} else {
					release = hold(t, rec)
				}
				emptyWait = time.Hour
				if how == "kept" {
					emptyWait = -1
				}
				pauses := onTryPause(t, func(int) { release() })
				tc.run(base, rec, e)
				if !tc.bare && exists(target) {
					t.Error("kept what the record lists")
				}
				want := 0
				if how == "let go" {
					want = 1
				}
				if exists(rec) != (how != "let go") || pauses() != want {
					t.Errorf("record kept: %v, after %d pauses, want %d", exists(rec), pauses(), want)
				}
				if files := filesOf(rec); len(files) != 0 {
					t.Errorf("entries files %v left", files)
				}
				release()
			})
		}
	}
}

// The record is written before the child is sent an entry: when the test
// process ends in between, the child removes what its record lists too.
func TestRunChildRecordListsMore(t *testing.T) {
	base := filepath.Join(t.TempDir(), atExitName)
	rec := filepath.Join(base, "rec")
	mkdirs(t, rec)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	sent, unsent := t.TempDir(), t.TempDir()
	a, _ := json.Marshal(atExitEntry{Dir: sent, Pattern: "."})
	b, _ := json.Marshal(atExitEntry{Dir: unsent, Pattern: "."})
	if err := os.WriteFile(filepath.Join(rec, entriesFile), []byte(string(a)+"\n"+string(b)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runChild(rec, "", strings.NewReader(string(a)+"\n"), time.Millisecond)
	if exists(sent) || exists(unsent) || exists(rec) && canClaim {
		t.Errorf("kept what was sent (%v), what the record lists only (%v) or the record (%v)", exists(sent), exists(unsent), exists(rec))
	}
}

// A record whose entries cannot be read may list anything.
func TestInUseUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes do not keep this user from reading")
	}
	base := t.TempDir()
	mkdirs(t, filepath.Join(base, "live"))
	if err := os.WriteFile(filepath.Join(base, "live", entriesFile), nil, 0o000); err != nil {
		t.Fatal(err)
	}
	if !inUse([]string{base}, everyRecord, t.TempDir()) {
		t.Error("an unreadable record lists nothing")
	}
	// Nor a record folder that cannot be listed, or the folder of records.
	if err := os.Remove(filepath.Join(base, "live", entriesFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(base, "live"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(base, "live"), 0o700) })
	if !inUse([]string{base}, everyRecord, t.TempDir()) {
		t.Error("a record folder that cannot be listed lists nothing")
	}
	if !inUse([]string{filepath.Join(base, "missing")}, everyRecord, t.TempDir()) {
		t.Error("a folder of records that cannot be read lists nothing")
	}
	// Nor a path whose folder cannot be read.
	os.Chmod(filepath.Join(base, "live"), 0o700)
	locked := filepath.Join(t.TempDir(), "locked")
	mkdirs(t, filepath.Join(locked, "in"))
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	if !inUse([]string{t.TempDir()}, everyRecord, filepath.Join(locked, "in", "x")) {
		t.Error("a path whose folder cannot be read is not in use")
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
	for end := time.Now().Add(20 * time.Second); !exists(filepath.Join(work, "ready")); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the helper did not kill its child")
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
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
	// The child first, as it would clean up after the helper; waited for,
	// so that it has ended before the helper is killed.
	if err := atExit.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	atExit.cmd.Wait()
	ready := filepath.Join(work, "ready")
	if err := os.WriteFile(ready+".new", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ready+".new", ready); err != nil {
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
	recBase := filepath.Join(base, atExitName)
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
	atExitBase = func() string { return filepath.Join(base, atExitName) }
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

// writeRecord makes the record folder rec, its entries file listing
// entries, and returns rec.
func writeRecord(t *testing.T, rec string, entries ...atExitEntry) string {
	t.Helper()
	mkdirs(t, rec)
	var data strings.Builder
	enc := json.NewEncoder(&data)
	for _, e := range entries {
		enc.Encode(e)
	}
	if err := os.WriteFile(filepath.Join(rec, entriesFile), []byte(data.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return rec
}

// ownBase makes a folder of records of this user's in a temporary folder.
func ownBase(t *testing.T) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), atExitName)
	mkdirs(t, base)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	return base
}

// A child that keeps a path, as a running test process's record lists it,
// checks again a while: when that process ends meanwhile, the path and the
// child's record go, and the record does not stay listing a path already
// gone (#133). Past keptWait both stay for a later sweep.
func TestRemoveOwnChecksKeptAgain(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base := ownBase(t)
	shared := t.TempDir()
	e := atExitEntry{Dir: shared, Pattern: "."}
	own := writeRecord(t, filepath.Join(base, "own"), e)
	live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), e), entriesFile)
	held, err := holdRecord(live, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	saved := keptWait
	keptWait = time.Hour
	t.Cleanup(func() { keptWait = saved })
	pauses := onPause(t, func(int, time.Duration) { held.Close() })
	removeOwn([]string{base}, own, []atExitEntry{e}, true, time.Millisecond)
	if exists(shared) || exists(own) {
		t.Errorf("the other process ended in time, and the path (%v) or the record (%v) stayed", exists(shared), exists(own))
	}
	if got := pauses(); got != 1 {
		t.Errorf("checked again after %d pauses, want 1", got)
	}
	// One that runs on.
	keptWait = 200 * time.Millisecond
	mkdirs(t, shared)
	own = writeRecord(t, own, e)
	held, err = holdRecord(live, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	// What the first pass removed, made again meanwhile, is not this
	// child's to remove: only what was kept is checked again.
	mine := t.TempDir()
	m := atExitEntry{Dir: mine, Pattern: "."}
	own = writeRecord(t, own, e, m)
	onPause(t, func(n int, d time.Duration) {
		if n == 1 {
			if exists(mine) {
				t.Error("the first pass kept what only this child lists")
			}
			mkdirs(t, mine)
		}
		time.Sleep(d)
	})
	removeOwn([]string{base}, own, []atExitEntry{e, m}, true, time.Millisecond)
	if !exists(shared) || !exists(own) {
		t.Errorf("removed the path (%v) or the record (%v) that a running process lists", !exists(shared), !exists(own))
	}
	if !exists(mine) {
		t.Error("removed again what was made after the last pass")
	}
}

// A child that cannot hold its record at the start (on Windows another
// process may have it open a moment) still leaves what a running test
// process's record lists, and removes the rest (#133).
func TestRunChildNotHeld(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	saved := holdStart
	holdStart = func(string) (*os.File, error) { return nil, fmt.Errorf("held elsewhere") }
	savedWait := keptWait
	keptWait = 100 * time.Millisecond
	t.Cleanup(func() { holdStart, keptWait = saved, savedWait })
	base := ownBase(t)
	shared, mine := t.TempDir(), t.TempDir()
	es := []atExitEntry{{Dir: shared, Pattern: "."}, {Dir: mine, Pattern: "."}}
	rec := writeRecord(t, filepath.Join(base, "rec"), es...)
	live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), es[0]), entriesFile)
	held, err := holdRecord(live, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	var in strings.Builder
	enc := json.NewEncoder(&in)
	for _, e := range es {
		enc.Encode(e)
	}
	enc.Encode(atExitEntry{Done: true})
	runChild(rec, "", strings.NewReader(in.String()), time.Millisecond)
	if !exists(shared) || exists(mine) {
		t.Errorf("removed what a running process lists (%v), or kept what only this one does (%v)", !exists(shared), exists(mine))
	}
}

// In one folder, a registration whose pattern cannot match what a cleanup
// is removing does not wait for it (#133).
func TestSweepClaimSameFolder(t *testing.T) {
	base := useBase(t)
	saved := claimWait
	claimWait = 5 * time.Second
	t.Cleanup(func() { claimWait = saved })
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gone := filepath.Join(dir, "a")
	mkdirs(t, gone)
	release, wait := blockedSweep(t, base, gone, atExitEntry{Dir: dir, Pattern: "a"})
	start := time.Now()
	err := RemoveAtExit(dir, "b")
	took := time.Since(start)
	release()
	wait()
	if err != nil || took > 2*time.Second {
		t.Errorf("a registration of b waited %v (%v) for a cleanup removing a in the same folder", took, err)
	}
	if exists(gone) {
		t.Error("the sweep kept what it removes")
	}
}

// The child also takes over the records that test binaries before #116 kept
// in the temp folder (#133): those of ended test processes move into its
// own folder, shared by all test processes whatever their temp folder,
// where its sweep removes what they list, unless a record still held, in
// either folder, lists it too. The old folder stays.
func TestRunChildLegacy(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base, legacy := ownBase(t), ownBase(t)
	if err := os.WriteFile(filepath.Join(legacy, ".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * sweepGrace)
	target, shared, sharedOld := t.TempDir(), t.TempDir(), t.TempDir()
	dead := writeRecord(t, filepath.Join(legacy, "dead"), atExitEntry{Dir: target, Pattern: "."}, atExitEntry{Dir: shared, Pattern: "."})
	// A running test process of either layout keeps what it lists.
	live := writeRecord(t, filepath.Join(base, "live"), atExitEntry{Dir: shared, Pattern: "."})
	held, err := holdRecord(filepath.Join(live, entriesFile), os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	liveOld := writeRecord(t, filepath.Join(legacy, "live"), atExitEntry{Dir: sharedOld, Pattern: "."})
	heldOld, err := holdRecord(filepath.Join(liveOld, entriesFile), os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer heldOld.Close()
	deadNew := writeRecord(t, filepath.Join(base, "dead"), atExitEntry{Dir: sharedOld, Pattern: "."})
	young := writeRecord(t, filepath.Join(legacy, "young"), atExitEntry{Dir: t.TempDir(), Pattern: "."})
	for _, d := range []string{dead, live, liveOld, deadNew} {
		os.Chtimes(d, old, old)
	}
	rec := writeRecord(t, filepath.Join(base, "rec"))
	runChild(rec, legacy, strings.NewReader(""), time.Millisecond)
	if exists(target) || exists(dead) {
		t.Errorf("kept what an old record lists (%v), or that record in the old folder (%v)", exists(target), exists(dead))
	}
	if !exists(shared) || !exists(sharedOld) || !exists(liveOld) || !exists(young) {
		t.Errorf("removed what a running test process lists: %v %v, its old record %v, or one made a moment ago %v", !exists(shared), !exists(sharedOld), !exists(liveOld), !exists(young))
	}
	// The old record that keeps shared is now in base.
	if recs := records(t, base); len(recs) != 3 {
		t.Errorf("records %v, want the running one, the one it keeps and the old one moved", recs)
	}
	// Once those processes have ended, a later child finishes. The old
	// folder stays.
	held.Close()
	heldOld.Close()
	for _, d := range append(records(t, base), records(t, legacy)...) {
		os.Chtimes(d, old, old)
	}
	rec = writeRecord(t, filepath.Join(base, "rec"))
	runChild(rec, legacy, strings.NewReader(""), time.Millisecond)
	if exists(shared) || exists(sharedOld) || !exists(legacy) {
		t.Errorf("kept %v %v, or removed the old folder %v", exists(shared), exists(sharedOld), !exists(legacy))
	}
	if recs := append(records(t, base), records(t, legacy)...); len(recs) != 0 {
		t.Errorf("records %v left", recs)
	}
}

// Only a folder named for this user's records, of this user's only, not a
// link, is taken over as the old folder, and it is not made.
func TestLegacyFolder(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, atExitName)
	if legacyFolder(base) || exists(base) {
		t.Error("a folder that is not there, or it was made")
	}
	mkdirs(t, base)
	os.Chmod(base, 0o700)
	if !legacyFolder(base) {
		t.Error("this user's folder is not one")
	}
	if legacyFolder(filepath.Join(dir, "other")) || legacyFolder(atExitName) {
		t.Error("another name, or a relative path, is one")
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), atExitName)
		if err := os.Symlink(base, link); err != nil {
			t.Fatal(err)
		}
		if legacyFolder(link) {
			t.Error("a link is one")
		}
		os.Chmod(base, 0o777)
		if legacyFolder(base) {
			t.Error("a folder others may write to is one")
		}
	}
	// The default: in the temp folder the process started with.
	if got, want := realLegacyBase(), filepath.Join(startTemp, atExitName); want != atExitBase() && got != want {
		t.Errorf("old folder %q, want %s", got, want)
	}
}

// An old folder that is not there holds no record that keeps a path.
func TestInUseLegacyMissing(t *testing.T) {
	if inUse(recordBases(t.TempDir(), filepath.Join(t.TempDir(), "missing")), everyRecord, t.TempDir()) {
		t.Error("an old folder that is not there keeps a path")
	}
}

// The test process names the old folder to its child, which takes over its
// records.
func TestRemoveAtExitLegacy(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	useBase(t)
	legacy := ownBase(t)
	legacyBase = func() string { return legacy }
	t.Cleanup(func() { legacyBase = func() string { return "" } })
	target := t.TempDir()
	dead := writeRecord(t, filepath.Join(legacy, "dead"), atExitEntry{Dir: target, Pattern: "."})
	old := time.Now().Add(-2 * sweepGrace)
	os.Chtimes(dead, old, old)
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Fatal(err)
	}
	StopAtExit()
	if exists(target) || exists(dead) {
		t.Errorf("kept what an old record lists (%v) or the record (%v)", exists(target), exists(dead))
	}
}

// A child that still keeps a path past keptWait hands its record over: it
// lists only what was kept, and a cleanup that ends later, such as the
// child of the test process whose record kept it, finishes it at once, not
// a sweep a minute later (#146). A record not handed over, whose child may
// be between its passes, is left to the sweep; one handed over stays while
// a record still held lists what it lists.
func TestRemoveOwnHandsOver(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	saved := keptWait
	keptWait = 100 * time.Millisecond
	t.Cleanup(func() { keptWait = saved })
	base := ownBase(t)
	bases := []string{base}
	shared, mine, between := t.TempDir(), t.TempDir(), t.TempDir()
	es := []atExitEntry{{Dir: shared, Pattern: "."}, {Dir: mine, Pattern: "."}}
	own := writeRecord(t, filepath.Join(base, "own"), es...)
	live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), es[0]), entriesFile)
	held, err := holdRecord(live, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	// A child between its passes: its record is neither held nor claimed.
	passing := writeRecord(t, filepath.Join(base, "passing"), atExitEntry{Dir: between, Pattern: "."})
	removeOwn(bases, own, es, true, time.Millisecond)
	if !exists(shared) || exists(mine) {
		t.Fatalf("removed what a running process lists (%v), or kept what only this one does (%v)", !exists(shared), exists(mine))
	}
	files := filesOf(own)
	if !handedOver(files) {
		t.Fatalf("entries files %v, want the record handed over", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := readEntries(strings.NewReader(string(data))); len(list) != 1 || !matchesOnly(list[0], shared) {
		t.Errorf("handed over %v, want only %s", list, shared)
	}
	if !exists(passing) || !exists(between) {
		t.Errorf("a record not handed over (%v) or what it lists (%v) went", !exists(passing), !exists(between))
	}
	// A third test process that runs on keeps the record handed over.
	third := filepath.Join(writeRecord(t, filepath.Join(base, "third"), es[0]), entriesFile)
	heldThird, err := holdRecord(third, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer heldThird.Close()
	held.Close()
	os.RemoveAll(filepath.Dir(live))
	sweepHanded(bases)
	if !exists(shared) || !exists(own) {
		t.Errorf("removed what a running process lists (%v), or the record handed over that lists it (%v)", !exists(shared), !exists(own))
	}
	// Once it has ended too, the next cleanup to end finishes the record,
	// and leaves the one of the child between its passes.
	heldThird.Close()
	os.RemoveAll(filepath.Dir(third))
	sweepHanded(bases)
	if exists(shared) || exists(own) {
		t.Errorf("kept the path (%v) or the record handed over (%v)", exists(shared), exists(own))
	}
	if !exists(passing) || !exists(between) {
		t.Errorf("a record not handed over (%v) or what it lists (%v) went", !exists(passing), !exists(between))
	}
}

// matchesOnly reports whether p is e's only match.
func matchesOnly(e atExitEntry, p string) bool {
	ms, err := fs.Glob(os.DirFS(e.Dir), e.Pattern)
	return err == nil && len(ms) == 1 && filepath.Join(e.Dir, filepath.FromSlash(ms[0])) == p
}

// A record handed over is swept however young, and a name with pattern
// characters is listed as itself.
func TestSweepHandedYoung(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base := ownBase(t)
	dir := t.TempDir()
	name := "a[b]*?"
	if runtime.GOOS == "windows" {
		name = "a[b]"
	}
	odd, other := filepath.Join(dir, name), filepath.Join(dir, "ab")
	mkdirs(t, odd, other)
	rec := filepath.Join(base, "rec")
	mkdirs(t, rec)
	var data strings.Builder
	json.NewEncoder(&data).Encode(atExitEntry{Dir: dir, Pattern: quoteMeta(name)})
	if err := os.WriteFile(filepath.Join(rec, handedFile), []byte(data.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	sweep([]string{base}, "", time.Now())
	if exists(odd) || exists(rec) || !exists(other) {
		t.Errorf("kept %v or the record %v, or removed another name %v", exists(odd), exists(rec), !exists(other))
	}
}

// A cleanup checks and removes each match under the lock of the old folder
// of records, which test binaries of #102 take while they write to their
// record and wait for, but for no claim (#146): one that registers the path
// meanwhile waits until it is removed. While the lock cannot be taken, the
// match and its record stay.
func TestSweepLegacyLock(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base, legacy := ownBase(t), ownBase(t)
	gone := t.TempDir()
	release, wait := blockedLegacySweep(t, base, legacy, gone, atExitEntry{Dir: gone, Pattern: "."})
	if unlock, ok, err := lockFileNow(filepath.Join(legacy, lockFile)); ok || err != nil {
		unlock()
		t.Errorf("took the lock (%v, %v) while a cleanup removes", ok, err)
	}
	release()
	wait()
	unlock, ok, err := lockFileNow(filepath.Join(legacy, lockFile))
	if !ok || err != nil {
		t.Fatalf("the lock stayed (%v)", err)
	}
	if exists(gone) {
		t.Error("the sweep kept what it removes")
	}
	// Held, as by a sweep of a #102 binary that removes a large cache.
	t.Cleanup(func() { legacyLockStuck.Store(false) })
	savedWait := legacyLockWait
	legacyLockWait = 50 * time.Millisecond
	t.Cleanup(func() { legacyLockWait = savedWait })
	target := t.TempDir()
	dead := writeRecord(t, filepath.Join(base, "dead"), atExitEntry{Dir: target, Pattern: "."})
	old := time.Now().Add(-2 * sweepGrace)
	os.Chtimes(dead, old, old)
	bases := recordBases(base, legacy)
	sweep(bases, "", time.Now())
	if !exists(target) || !exists(dead) {
		t.Errorf("removed the path (%v) or its record (%v) without the lock", !exists(target), !exists(dead))
	}
	if !legacyLockStuck.Load() {
		t.Error("a failed wait does not count")
	}
	unlock()
	legacyLockStuck.Store(false)
	sweep(bases, "", time.Now())
	if exists(target) || exists(dead) {
		t.Errorf("kept the path (%v) or its record (%v) with the lock free", exists(target), exists(dead))
	}
	// An old folder no longer there needs no lock.
	if unlock, ok := lockBase(filepath.Join(t.TempDir(), "missing")); !ok {
		t.Error("no lock for a folder not there")
	} else {
		unlock()
	}
}

// The child's own removal takes the lock of the old folder too (#146).
func TestRemoveOwnLegacyLock(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	t.Cleanup(func() { legacyLockStuck.Store(false) })
	savedWait, savedKept := legacyLockWait, keptWait
	legacyLockWait, keptWait = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { legacyLockWait, keptWait = savedWait, savedKept })
	base, legacy := ownBase(t), ownBase(t)
	bases := recordBases(base, legacy)
	target := t.TempDir()
	e := atExitEntry{Dir: target, Pattern: "."}
	own := writeRecord(t, filepath.Join(base, "own"), e)
	unlock, ok, err := lockFileNow(filepath.Join(legacy, lockFile))
	if !ok || err != nil {
		t.Fatalf("no lock: %v", err)
	}
	removeOwn(bases, own, []atExitEntry{e}, true, time.Millisecond)
	if !exists(target) || !handedOver(filesOf(own)) {
		t.Errorf("removed the path (%v) without the lock, or did not hand over its record (%v)", !exists(target), filesOf(own))
	}
	unlock()
	legacyLockStuck.Store(false)
	sweepHanded(bases)
	if exists(target) || exists(own) {
		t.Errorf("kept the path (%v) or the record (%v) with the lock free", exists(target), exists(own))
	}
}

// handedList returns what the record rec handed over lists.
func handedList(t *testing.T, rec string) []atExitEntry {
	t.Helper()
	files := filesOf(rec)
	if !handedOver(files) {
		t.Fatalf("entries files %v, want the record handed over", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	list, _ := readEntries(strings.NewReader(string(data)))
	return list
}

// A record handed over lists what was kept in the order it was registered,
// and a cleanup that keeps only some of it hands it over again listing only
// those: a match it removed and that is made again later is not the
// record's (#146).
func TestHandedOverKeepsOnlyWhatIsKept(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	saved := keptWait
	keptWait = 50 * time.Millisecond
	t.Cleanup(func() { keptWait = saved })
	base := ownBase(t)
	bases := []string{base}
	a, b := t.TempDir(), t.TempDir()
	es := []atExitEntry{{Dir: a, Pattern: "."}, {Dir: b, Pattern: "."}}
	own := writeRecord(t, filepath.Join(base, "own"), es...)
	holdA := filepath.Join(writeRecord(t, filepath.Join(base, "holdA"), es[0]), entriesFile)
	heldA, err := holdRecord(holdA, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer heldA.Close()
	holdB := filepath.Join(writeRecord(t, filepath.Join(base, "holdB"), es[1]), entriesFile)
	heldB, err := holdRecord(holdB, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer heldB.Close()
	removeOwn(bases, own, es, true, time.Millisecond)
	if list := handedList(t, own); len(list) != 2 || !matchesOnly(list[0], a) || !matchesOnly(list[1], b) {
		t.Fatalf("handed over %v, want %s then %s", list, a, b)
	}
	heldB.Close()
	os.RemoveAll(filepath.Dir(holdB))
	sweepHanded(bases)
	if !exists(a) || exists(b) {
		t.Fatalf("removed what a running process lists (%v), or kept what none does (%v)", !exists(a), exists(b))
	}
	if list := handedList(t, own); len(list) != 1 || !matchesOnly(list[0], a) {
		t.Fatalf("handed over %v, want only %s", list, a)
	}
	// Made again, b is not the record's any more.
	mkdirs(t, b)
	heldA.Close()
	os.RemoveAll(filepath.Dir(holdA))
	sweepHanded(bases)
	if exists(a) || exists(own) || !exists(b) {
		t.Errorf("kept %v or the record %v, or removed what was made again %v", exists(a), exists(own), !exists(b))
	}
}

// A sweep that keeps only some matches of an ended test process's record,
// as a running one's record lists them, hands the record over listing only
// those (#156), as one adopted from the old folder of records: a match it
// removed and that is made again later is not the record's, and the next
// cleanup to end finishes it once no running test process lists the rest.
func TestSweepPartlyKept(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	for _, adopted := range []bool{false, true} {
		t.Run(fmt.Sprint("adopted=", adopted), func(t *testing.T) {
			base := ownBase(t)
			bases := []string{base}
			shared, free, pats := t.TempDir(), t.TempDir(), t.TempDir()
			keep, gone := filepath.Join(pats, "keep"), filepath.Join(pats, "gone")
			mkdirs(t, keep, gone)
			es := []atExitEntry{{Dir: shared, Pattern: "."}, {Dir: free, Pattern: "."}, {Dir: pats, Pattern: "*"}}
			now := time.Now()
			var dead string
			if adopted {
				if err := adoptRecord(base, es, now); err != nil {
					t.Fatal(err)
				}
				recs := records(t, base)
				if len(recs) != 1 {
					t.Fatalf("records %v, want the adopted one", recs)
				}
				dead = recs[0]
			} else {
				dead = writeRecord(t, filepath.Join(base, "dead"), es...)
				old := now.Add(-2 * sweepGrace)
				os.Chtimes(dead, old, old)
			}
			live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), es[0], atExitEntry{Dir: pats, Pattern: "keep"}), entriesFile)
			held, err := holdRecord(live, os.O_RDONLY)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			sweep(bases, "", now)
			if !exists(shared) || !exists(keep) || exists(free) || exists(gone) {
				t.Fatalf("removed what a running process lists (%v, %v), or kept what none does (%v, %v)", !exists(shared), !exists(keep), exists(free), exists(gone))
			}
			if list := handedList(t, dead); len(list) != 2 || !matchesOnly(list[0], shared) || !matchesOnly(list[1], keep) {
				t.Fatalf("handed over %v, want only %s then %s", list, shared, keep)
			}
			// Made again, free and gone are not the record's any more.
			mkdirs(t, free, gone)
			held.Close()
			os.RemoveAll(filepath.Dir(live))
			sweepHanded(bases)
			if exists(shared) || exists(keep) || exists(dead) {
				t.Errorf("kept %v, %v or the record %v", exists(shared), exists(keep), exists(dead))
			}
			if !exists(free) || !exists(gone) {
				t.Errorf("removed what was made again (%v, %v)", !exists(free), !exists(gone))
			}
		})
	}
}

// A sweep may hand over the record of a child between its passes (#156):
// the child goes on under a claim of the record handed over with only what
// it lists, as a registration waits only for that, and hands it over again
// listing what it keeps. What the sweep removed and another test process
// has made again stays.
func TestRemoveOwnAfterSweepHandedOver(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	saved := keptWait
	keptWait = 50 * time.Millisecond
	t.Cleanup(func() { keptWait = saved })
	base := ownBase(t)
	bases := []string{base}
	shared, mine := t.TempDir(), t.TempDir()
	es := []atExitEntry{{Dir: shared, Pattern: "."}, {Dir: mine, Pattern: "."}}
	own := writeRecord(t, filepath.Join(base, "own"), es...)
	now := time.Now()
	old := now.Add(-2 * sweepGrace)
	os.Chtimes(own, old, old)
	live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), es[0]), entriesFile)
	held, err := holdRecord(live, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	sweep(bases, "", now)
	if list := handedList(t, own); len(list) != 1 || !matchesOnly(list[0], shared) {
		t.Fatalf("handed over %v, want only %s", list, shared)
	}
	// Made again by a test process that registered it once the record no
	// longer listed it, and that has not written its record yet.
	mkdirs(t, mine)
	removeOwn(bases, own, es, true, time.Millisecond)
	if !exists(shared) || !exists(mine) {
		t.Fatalf("removed what a running process lists (%v), or what the record no longer lists (%v)", !exists(shared), !exists(mine))
	}
	if list := handedList(t, own); len(list) != 1 || !matchesOnly(list[0], shared) {
		t.Errorf("handed over %v, want only %s", list, shared)
	}
}

// A cleanup killed while it handed a record over, after it wrote the list
// of what it kept but before it removed the entries file that list
// replaced, leaves both: only the list handed over counts (#156).
func TestHandedOverStaleEntries(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base := ownBase(t)
	kept, remade := t.TempDir(), t.TempDir()
	rec := writeRecord(t, filepath.Join(base, "rec"), atExitEntry{Dir: kept, Pattern: "."}, atExitEntry{Dir: remade, Pattern: "."})
	line, _ := json.Marshal(atExitEntry{Dir: kept, Pattern: "."})
	if err := os.WriteFile(filepath.Join(rec, handedFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if files := filesOf(rec); !handedOver(files) {
		t.Fatalf("entries files %v, want only the one handed over", files)
	}
	sweepHanded([]string{base})
	if exists(kept) || exists(rec) || !exists(remade) {
		t.Errorf("kept %v or the record %v, or removed what it no longer lists %v", exists(kept), exists(rec), !exists(remade))
	}
}

// A record handed over that another cleanup has claimed is tried again
// once that cleanup lets it go, up to handedWait (#146).
func TestSweepHandedContested(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	base := ownBase(t)
	target := t.TempDir()
	rec := filepath.Join(base, "rec")
	mkdirs(t, rec)
	line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
	if err := os.WriteFile(filepath.Join(rec, handedFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	f, ok := claimRecord(filepath.Join(rec, handedFile))
	if !ok {
		t.Fatal("no claim")
	}
	pauses := onPause(t, func(int, time.Duration) { f.Close() })
	sweepHanded([]string{base})
	if exists(target) || exists(rec) || pauses() != 1 {
		t.Errorf("kept the path (%v) or the record (%v) let go at the first of %d pauses", exists(target), exists(rec), pauses())
	}
}

// The old folder of records is made when it is not there yet, so that its
// lock is taken (a test binary of #102 started later makes it and registers
// under it), and its lock is taken also when it is the folder of records
// itself, with no user cache folder (#146).
func TestLegacyLockPlaces(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	legacy := filepath.Join(t.TempDir(), atExitName)
	if !prepareLegacy(legacy) || !legacyFolder(legacy) {
		t.Fatal("the old folder was not made")
	}
	if prepareLegacy(filepath.Join(t.TempDir(), "other")) {
		t.Error("a folder of another name is one")
	}
	t.Cleanup(func() { legacyLockStuck.Store(false) })
	savedWait, savedKept := legacyLockWait, keptWait
	legacyLockWait, keptWait = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { legacyLockWait, keptWait = savedWait, savedKept })
	base := ownBase(t)
	bases := recordBases(base, base)
	if l := legacyLock(bases); l == nil {
		t.Fatal("no lock when the old folder is the folder of records")
	}
	unlock, ok, err := lockFileNow(filepath.Join(base, lockFile))
	if !ok || err != nil {
		t.Fatalf("no lock: %v", err)
	}
	target := t.TempDir()
	e := atExitEntry{Dir: target, Pattern: "."}
	own := writeRecord(t, filepath.Join(base, "own"), e)
	removeOwn(bases, own, []atExitEntry{e}, true, time.Millisecond)
	if !exists(target) {
		t.Error("removed the path without the lock of the folder of records")
	}
	unlock()
	legacyLockStuck.Store(false)
	sweepHanded(bases)
	if exists(target) || exists(own) {
		t.Errorf("kept the path (%v) or the record (%v) with the lock free", exists(target), exists(own))
	}
}

// writeHanded writes the handed file name of the record rec, listing
// entries, as written at mtime.
func writeHanded(t *testing.T, rec, name string, mtime time.Time, entries ...atExitEntry) string {
	t.Helper()
	mkdirs(t, rec)
	var data strings.Builder
	enc := json.NewEncoder(&data)
	for _, e := range entries {
		enc.Encode(e)
	}
	p := filepath.Join(rec, name)
	if err := os.WriteFile(p, []byte(data.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

// A record may have two handed files: on Windows a cleanup that hands over
// again a record it claimed (renamed) is killed before it removes the file
// it claimed, and the next may be killed after it claimed the new one. It
// is still handed over, so the next cleanup to end finishes it at once, by
// the newest list: what the older lists and the newest does not was
// removed, and made again is not the record's. Its stale file goes, and a
// record handed over again has one handed file (#165).
func TestHandedTwice(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	stale, newer := handedFile+".claimed-1-1", handedFile
	for _, tc := range []struct {
		name         string
		stale, newer string
	}{
		{"claimed and not", stale, newer},
		{"both claimed", handedFile + ".claimed-2-2", handedFile + ".claimed-9-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := ownBase(t)
			bases := []string{base}
			kept, remade, shared := t.TempDir(), t.TempDir(), t.TempDir()
			now := time.Now()
			rec := filepath.Join(base, "rec")
			writeHanded(t, rec, tc.stale, now.Add(-time.Hour), atExitEntry{Dir: kept, Pattern: "."}, atExitEntry{Dir: remade, Pattern: "."}, atExitEntry{Dir: shared, Pattern: "."})
			newest := writeHanded(t, rec, tc.newer, now.Add(-time.Minute), atExitEntry{Dir: kept, Pattern: "."}, atExitEntry{Dir: shared, Pattern: "."})
			files := filesOf(rec)
			if !handedOver(files) || len(files) != 2 || files[0] != newest {
				t.Fatalf("entries files %v, want the record handed over, %s first", files, newest)
			}
			// A running test process still lists shared: the record is
			// handed over again.
			live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), atExitEntry{Dir: shared, Pattern: "."}), entriesFile)
			held, err := holdRecord(live, os.O_RDONLY)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			sweepHanded(bases)
			if exists(kept) || !exists(remade) || !exists(shared) {
				t.Fatalf("kept %v, or removed what the record no longer lists (%v) or what a running process lists (%v)", exists(kept), !exists(remade), !exists(shared))
			}
			if files := filesOf(rec); len(files) != 1 {
				t.Errorf("entries files %v, want only the one handed over again", files)
			}
			if list := handedList(t, rec); len(list) != 1 || !matchesOnly(list[0], shared) {
				t.Errorf("handed over %v, want only %s", list, shared)
			}
			held.Close()
			os.RemoveAll(filepath.Dir(live))
			sweepHanded(bases)
			if exists(shared) || exists(rec) || !exists(remade) {
				t.Errorf("kept %v or the record %v, or removed what it no longer lists %v", exists(shared), exists(rec), !exists(remade))
			}
		})
	}
	// A cleanup that holds a stale handed file has the record: the next
	// waits until it lets go (sweepHanded), and then finishes it.
	base := ownBase(t)
	kept := t.TempDir()
	rec := filepath.Join(base, "rec")
	old := writeHanded(t, rec, stale, time.Now().Add(-time.Hour), atExitEntry{Dir: kept, Pattern: "."})
	writeHanded(t, rec, newer, time.Now().Add(-time.Minute), atExitEntry{Dir: kept, Pattern: "."})
	f, ok := claimRecord(old)
	if !ok {
		t.Fatal("no claim")
	}
	if g, ok := claimEntries(filesOf(rec)); ok {
		g.Close()
		t.Fatal("claimed a record whose stale handed file another cleanup holds")
	}
	onPause(t, func(int, time.Duration) { f.Close() })
	sweepHanded([]string{base})
	if exists(kept) || exists(rec) {
		t.Errorf("kept the path (%v) or the record (%v) let go", exists(kept), exists(rec))
	}
}

// A match whose removal fails, such as a file held open on Windows, is kept
// as one in use is: a sweep hands its record over listing it, and a child
// tries it again for keptWait and then hands its record over, so the next
// cleanup to end tries again, not the record dropped with it (#165).
func TestFailedRemovalKept(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	savedWait, savedRemove := keptWait, removeAll
	keptWait = 100 * time.Millisecond
	t.Cleanup(func() { keptWait, removeAll = savedWait, savedRemove })
	stuck, other := t.TempDir(), t.TempDir()
	fails := 0 // removals of stuck that fail; -1: all
	removeAll = func(p string) error {
		if p == stuck && fails != 0 {
			fails--
			return fmt.Errorf("held open")
		}
		return os.RemoveAll(p)
	}
	es := []atExitEntry{{Dir: stuck, Pattern: "."}, {Dir: other, Pattern: "."}}
	base := ownBase(t)
	bases := []string{base}
	check := func(what, rec string) {
		t.Helper()
		if !exists(stuck) || exists(other) {
			t.Fatalf("%s: removed what fails (%v), or kept the rest (%v)", what, !exists(stuck), exists(other))
		}
		if list := handedList(t, rec); len(list) != 1 || !matchesOnly(list[0], stuck) {
			t.Fatalf("%s: handed over %v, want only %s", what, list, stuck)
		}
		fails = 0
		sweepHanded(bases)
		if exists(stuck) || exists(rec) {
			t.Fatalf("%s: a later cleanup kept the path (%v) or the record (%v)", what, exists(stuck), exists(rec))
		}
	}
	// A sweep of an ended test process's record.
	now := time.Now()
	dead := writeRecord(t, filepath.Join(base, "dead"), es...)
	os.Chtimes(dead, now.Add(-2*sweepGrace), now.Add(-2*sweepGrace))
	fails = -1
	sweep(bases, "", now)
	check("sweep", dead)
	// A child's own removal.
	mkdirs(t, stuck, other)
	own := writeRecord(t, filepath.Join(base, "own"), es...)
	fails = -1
	removeOwn(bases, own, es, true, time.Millisecond)
	check("child", own)
	// One that fails a moment only is removed within keptWait, and the
	// record with it.
	keptWait = time.Hour
	mkdirs(t, stuck, other)
	own = writeRecord(t, filepath.Join(base, "own"), es...)
	fails = 2
	removeOwn(bases, own, es, true, time.Millisecond)
	if exists(stuck) || exists(other) || exists(own) {
		t.Errorf("kept %v %v or the record %v", exists(stuck), exists(other), exists(own))
	}
}

// A sweep may hand over the record of a child that is checking its kept
// matches again (keptWait): the child then checks only those the record
// still lists, and leaves the others, which a registration no longer waits
// for (#156, #165).
func TestRemoveOwnKeptHandedOver(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	saved := keptWait
	keptWait = 10 * time.Second
	t.Cleanup(func() { keptWait = saved })
	base := ownBase(t)
	bases := []string{base}
	a, b, mine := t.TempDir(), t.TempDir(), t.TempDir()
	// Removed last registered first: mine, then b and a, kept.
	es := []atExitEntry{{Dir: a, Pattern: "."}, {Dir: b, Pattern: "."}, {Dir: mine, Pattern: "."}}
	own := writeRecord(t, filepath.Join(base, "own"), es...)
	live := filepath.Join(writeRecord(t, filepath.Join(base, "live"), es[:2]...), entriesFile)
	held, err := holdRecord(live, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		removeOwn(bases, own, es, true, time.Millisecond)
	}()
	// The child's pass is under its claim: once mine is gone, the next
	// claim is the test's, between the child's checks again.
	end := time.Now().Add(20 * time.Second)
	for exists(mine) {
		if time.Now().After(end) {
			t.Fatal("the child did not remove its own path")
		}
		time.Sleep(5 * time.Millisecond)
	}
	var f *os.File
	for {
		var ok bool
		if f, ok = claimEntries(filesOf(own)); ok {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no claim of the child's record")
		}
		time.Sleep(time.Millisecond)
	}
	handOver(f, own, []string{a})
	held.Close()
	<-finished
	if exists(a) || exists(own) {
		t.Errorf("kept the path the record lists (%v), or the record (%v)", exists(a), exists(own))
	}
	if !exists(b) {
		t.Error("removed a path the record handed over no longer lists")
	}
}

// A cleanup that read a record's handed files before another claimed
// (renamed, on Windows) the newest, and so took it for a stale one, finds
// it gone once it holds the stale one: the record is contested, not
// claimed, so that no cleanup works from the stale list (#165). A later
// claim takes the newest.
func TestClaimEntriesNewestClaimedMeanwhile(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	rec := filepath.Join(t.TempDir(), "rec")
	gone, kept := t.TempDir(), t.TempDir()
	stale := writeHanded(t, rec, handedFile+".claimed-1-1", time.Now().Add(-time.Hour), atExitEntry{Dir: gone, Pattern: "."}, atExitEntry{Dir: kept, Pattern: "."})
	newest := writeHanded(t, rec, handedFile, time.Now().Add(-time.Minute), atExitEntry{Dir: kept, Pattern: "."})
	// Read while the newest was being renamed: it sorted last.
	seen := []string{stale, newest}
	if err := os.Rename(newest, newest+".claimed-2-2"); err != nil {
		t.Fatal(err)
	}
	if f, ok := claimEntries(seen); ok {
		f.Close()
		t.Fatal("claimed a record by its stale handed file while its newest was claimed meanwhile")
	}
	if files := filesOf(rec); len(files) != 2 {
		t.Fatalf("entries files %v, want both still there", files)
	}
	f, ok := claimEntries(filesOf(rec))
	if !ok {
		t.Fatal("no claim once the record is let go")
	}
	defer f.Close()
	if list, _ := readEntries(f); len(list) != 1 || list[0].Dir != kept {
		t.Errorf("claimed with %v, want the newest list", list)
	}
}

// Claims made while the clock stands still get names of their own (#220).
func TestClaimedName(t *testing.T) {
	saved := lastClaim.Load()
	defer lastClaim.Store(saved)
	// A clock that has not reached the last claim's time.
	at := time.Now().Add(time.Hour).UnixNano()
	lastClaim.Store(at)
	rec := t.TempDir()
	for i := int64(1); i <= 3; i++ {
		want := filepath.Join(rec, fmt.Sprintf("%s.claimed-%d-%d", handedFile, os.Getpid(), at+i))
		if got := claimedName(filepath.Join(rec, handedFile+".claimed-1-1")); got != want {
			t.Errorf("name %s, want %s", got, want)
		}
	}
}

// Of two handed files written at once, the one not claimed is the newest:
// handOver writes it last. One that cannot be read comes last.
func TestNewestFirstTie(t *testing.T) {
	rec := t.TempDir()
	at := time.Now().Add(-time.Minute)
	claimed := writeHanded(t, rec, handedFile+".claimed-1-1", at)
	plain := writeHanded(t, rec, handedFile, at)
	missing := filepath.Join(rec, handedFile+".claimed-3-3")
	got := newestFirst([]string{missing, claimed, plain})
	if want := []string{plain, claimed, missing}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

// A removal that reports an error but leaves nothing behind is no failure:
// the record goes, not handed over listing a path already gone (#165).
func TestFailedRemovalGone(t *testing.T) {
	if !canClaim {
		t.Skip("records are not claimed here")
	}
	saved := removeAll
	t.Cleanup(func() { removeAll = saved })
	target := t.TempDir()
	removeAll = func(p string) error {
		os.RemoveAll(p)
		return fmt.Errorf("reported anyway")
	}
	base := ownBase(t)
	now := time.Now()
	dead := writeRecord(t, filepath.Join(base, "dead"), atExitEntry{Dir: target, Pattern: "."})
	os.Chtimes(dead, now.Add(-2*sweepGrace), now.Add(-2*sweepGrace))
	sweep([]string{base}, "", now)
	if exists(target) || exists(dead) {
		t.Errorf("kept the path (%v) or the record (%v)", exists(target), exists(dead))
	}
}
