package testcache

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	base := filepath.Join(t.TempDir(), atExitName)
	old := atExitBase
	atExitBase = func() string { return base }
	t.Cleanup(func() {
		StopAtExit()
		atExitBase = old
	})
	return base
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
		runChild(rec, strings.NewReader(string(line)+"\n{\"Done\":true}\n"), time.Millisecond)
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
	runChild(rec, strings.NewReader(""), time.Millisecond)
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

	sweep(base, ownRec, now)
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

	sweep(base, own, now)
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
	sweep(base, own, now)
	if exists(shared) || exists(reused) {
		t.Errorf("kept %s (%v) or its record (%v)", shared, exists(shared), exists(reused))
	}
}

// A sweep checks and removes under the lock that a registration takes
// (#102): a path registered while the sweep waits for the lock is seen, and
// a registration waits for a sweep. Past lockWait the sweep keeps the
// record, and the registration is written anyway.
func TestSweepLock(t *testing.T) {
	base := useBase(t)
	// This process's child: its own sweep finds the record below too young.
	if err := RemoveAtExit(t.TempDir(), "."); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * sweepGrace)
	target := filepath.Join(t.TempDir(), "fixed")
	mkdirs(t, target)
	dead := filepath.Join(base, "dead")
	mkdirs(t, dead)
	line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
	if err := os.WriteFile(filepath.Join(dead, entriesFile), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	unlock, ok := lockBase(base)
	if !ok {
		t.Fatal("no lock")
	}
	swept := make(chan struct{})
	go func() {
		sweep(base, "", time.Now().Add(2*sweepGrace))
		close(swept)
	}()
	time.Sleep(100 * time.Millisecond)
	if !exists(target) {
		unlock()
		t.Fatal("removed without the lock")
	}
	// A record listing the same path, made while the sweep waits.
	live := filepath.Join(base, "live")
	mkdirs(t, live)
	if err := os.WriteFile(filepath.Join(live, entriesFile), append(line, '\n'), 0o600); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	<-swept
	if !exists(target) || !exists(dead) {
		t.Fatalf("removed the path listed meanwhile (%v) or its ended record (%v)", !exists(target), !exists(dead))
	}
	os.RemoveAll(live)

	// A registration waits for a sweep.
	unlock, ok = lockBase(base)
	if !ok {
		t.Fatal("no lock")
	}
	registered := make(chan error)
	go func() { registered <- RemoveAtExit(t.TempDir(), ".") }()
	select {
	case <-registered:
		t.Error("registered while a sweep holds the lock")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if err := <-registered; err != nil {
		t.Fatal(err)
	}

	// Past lockWait.
	saved := lockWait
	lockWait = 50 * time.Millisecond
	defer func() { lockWait = saved }()
	unlock, ok = lockBase(base)
	if !ok {
		t.Fatal("no lock")
	}
	defer unlock()
	if _, ok := lockBase(base); ok {
		t.Fatal("locked twice")
	}
	other := t.TempDir()
	if err := RemoveAtExit(other, "."); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(atExit.rec, entriesFile))
	if want, _ := json.Marshal(atExitEntry{Dir: other, Pattern: "."}); err != nil || !strings.Contains(string(data), string(want)) {
		t.Errorf("record %q %v", data, err)
	}
	StopAtExit()
	// Many ended records wait once, not once each.
	var gone []string
	for i := range 20 {
		target := filepath.Join(t.TempDir(), "gone")
		mkdirs(t, target)
		rec := filepath.Join(base, fmt.Sprintf("dead%d", i))
		mkdirs(t, rec)
		line, _ := json.Marshal(atExitEntry{Dir: target, Pattern: "."})
		if err := os.WriteFile(filepath.Join(rec, entriesFile), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(rec, old, old)
		gone = append(gone, target, rec)
	}
	start := time.Now()
	sweep(base, "", time.Now())
	if took := time.Since(start); took > time.Second {
		t.Errorf("sweep took %v without the lock", took)
	}
	for _, p := range gone {
		if !exists(p) {
			t.Errorf("swept %s without the lock", p)
		}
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
	if inUse(base, nil, link) {
		t.Error("a link into a path in use is in use")
	}
	if !inUse(base, nil, filepath.Join(link, "sub")) {
		t.Error("a path in use through a link is not")
	}
	if inUse(base, map[string]bool{filepath.Join(base, "live"): true}, dest) {
		t.Error("a claimed record keeps its path")
	}
	// Both records list the link.
	live(link)
	if !inUse(base, nil, link) {
		t.Error("a link that a record lists is not in use")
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
	if !inUse(base, nil, t.TempDir()) {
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
	if !inUse(base, nil, t.TempDir()) {
		t.Error("a record folder that cannot be listed lists nothing")
	}
	if !inUse(filepath.Join(base, "missing"), nil, t.TempDir()) {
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
	if !inUse(t.TempDir(), nil, filepath.Join(locked, "in", "x")) {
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
