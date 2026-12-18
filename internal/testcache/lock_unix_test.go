//go:build unix

package testcache

import (
	"os"
	"path/filepath"
	"testing"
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
