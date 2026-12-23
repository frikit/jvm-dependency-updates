//go:build unix

package testcache

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A claim is of the entries file at the path now: one replaced (handed
// over) or removed after it was opened is not claimed (#156).
func TestClaimRecordReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, entriesFile)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !samePath(f, path) {
		t.Fatal("the file opened is not the one at its path")
	}
	next := filepath.Join(dir, "next")
	if err := os.WriteFile(next, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if samePath(f, path) {
		t.Error("a file replaced since it was opened counts as the one at its path")
	}
	os.Remove(path)
	if samePath(f, path) {
		t.Error("a file removed since it was opened counts as the one at its path")
	}
	if c, ok := claimRecord(path); ok {
		c.Close()
		t.Error("claimed a file that is not there")
	}
}

// A cleanup that opens an entries file while another cleanup holds its
// claim, and locks it once that cleanup has handed the record over (a new
// file at the path) or removed it and let go, has not claimed it: that lock
// would be a claim nobody else sees. The file handed over can be claimed
// (#165).
func TestClaimRecordRace(t *testing.T) {
	for _, removed := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, entriesFile)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		other, ok := claimRecord(path)
		if !ok {
			t.Fatal("no claim")
		}
		opened := false
		claimOpened = func(p string) {
			if p != path || opened {
				return
			}
			opened = true
			if removed {
				os.Remove(path)
			} else {
				next := filepath.Join(dir, ".handing")
				if err := os.WriteFile(next, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(next, path); err != nil {
					t.Fatal(err)
				}
			}
			other.Close()
		}
		f, ok := claimRecord(path)
		claimOpened = func(string) {}
		if !opened {
			t.Fatal("the hook did not run")
		}
		if ok {
			f.Close()
			t.Errorf("removed=%v: claimed the file let go after it was replaced or removed", removed)
		}
		if removed {
			continue
		}
		f, ok = claimRecord(path)
		if !ok {
			t.Fatal("the file handed over cannot be claimed")
		}
		f.Close()
	}
}

// unreadable makes the record folder rec one that cannot be listed, though
// what is in it can be opened, as Windows denies it while it is being
// removed; release ends that.
func unreadable(t *testing.T, rec string) (release func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	if err := os.Chmod(rec, 0o300); err != nil {
		t.Fatal(err)
	}
	release = func() { os.Chmod(rec, 0o700) }
	t.Cleanup(release)
	return release
}

// A record folder that cannot be listed for a moment, because its cleanup is
// removing it, does not keep the paths of an ended test process, which would
// stay with its record, handed over: the listing is tried again (#199).
func TestSweepListingDenied(t *testing.T) {
	saved := deniedWait
	t.Cleanup(func() { deniedWait = saved })
	deniedWait = time.Hour
	base, target := ownBase(t), t.TempDir()
	dead := writeRecord(t, filepath.Join(base, "dead"), atExitEntry{Dir: target, Pattern: "."})
	own := writeRecord(t, filepath.Join(base, "own"), atExitEntry{Dir: t.TempDir(), Pattern: "."})
	release := unreadable(t, own)
	pauses := onTryPause(t, func(int) { release() })
	sweep([]string{base}, own, time.Now().Add(2*sweepGrace))
	if exists(target) || exists(dead) || pauses() != 1 {
		t.Errorf("kept the path (%v) or the record (%v), after %d pauses, want 1", exists(target), exists(dead), pauses())
	}
}

// A record that cannot be listed is not taken for one without entries, which
// a sweep removes and a child has nothing to do for (#199).
func TestEntriesDenied(t *testing.T) {
	now := time.Now().Add(2 * sweepGrace)
	for _, tc := range []struct {
		name string
		run  func(base string)
	}{
		{"sweep", func(base string) { sweep([]string{base}, "", now) }},
		{"old folder", func(base string) {
			moved := ownBase(t)
			adoptLegacy(base, moved, now)
			sweep([]string{moved}, "", now)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, target := ownBase(t), t.TempDir()
			rec := writeRecord(t, filepath.Join(base, "rec"), atExitEntry{Dir: target, Pattern: "."})
			release := unreadable(t, rec)
			pauses := onTryPause(t, func(int) { time.Sleep(time.Millisecond) })
			tc.run(base)
			if !exists(target) || !exists(rec) || pauses() != 0 {
				t.Errorf("removed the path (%v) or the record (%v), or tried to (%d pauses)", !exists(target), !exists(rec), pauses())
			}
			release()
			tc.run(base)
			if exists(target) || exists(rec) {
				t.Errorf("kept the path (%v) or the record (%v) once it can be listed", exists(target), exists(rec))
			}
		})
	}
	t.Run("child", func(t *testing.T) {
		base, target := ownBase(t), t.TempDir()
		e := atExitEntry{Dir: target, Pattern: "."}
		rec := writeRecord(t, filepath.Join(base, "rec"), e)
		time.AfterFunc(50*time.Millisecond, unreadable(t, rec))
		removeOwn([]string{base}, rec, []atExitEntry{e}, true, time.Hour)
		if exists(target) || exists(rec) {
			t.Errorf("kept the path (%v) or the record (%v)", exists(target), exists(rec))
		}
	})
}
