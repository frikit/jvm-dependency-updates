package testcache

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// openWith opens the file at path as CreateFile does with access and share;
// close closes it, once, and is called at the end of the test.
func openWith(t *testing.T, path string, access, share uint32) (close func()) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, access, share, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	close = func() { once.Do(func() { syscall.CloseHandle(h) }) }
	t.Cleanup(close)
	return close
}

// A look at a record tells a holder from a reader, and neither a reader nor
// another look from a holder; a reader opens while a holder or a look has
// the file open, and a cleanup claims a record a reader has open (#133).
func TestProbeSharing(t *testing.T) {
	path := filepath.Join(writeRecord(t, filepath.Join(t.TempDir(), "rec"), atExitEntry{Dir: t.TempDir(), Pattern: "."}), entriesFile)
	held, err := holdRecord(path, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	if !recordHeld(path) {
		t.Error("a held record does not count as held")
	}
	if _, err := readShared(path); err != nil {
		t.Errorf("a held record cannot be read: %v", err)
	}
	held.Close()
	closeLook := openWith(t, path, deleteAccess, shareAll)
	if _, err := readShared(path); err != nil {
		t.Errorf("a record being looked at cannot be read: %v", err)
	}
	if openElsewhere(path) {
		t.Error("a look counts as a holder")
	}
	closeLook()
	openWith(t, path, syscall.GENERIC_READ, shareAll)
	if recordHeld(path) {
		t.Error("a reader counts as a holder")
	}
	f, ok := claimRecord(path)
	if !ok {
		t.Fatal("a record a reader has open cannot be claimed")
	}
	defer f.Close()
	if !claimHeld(f.Name()) {
		t.Error("a claim does not count as held")
	}
}

// A listing of a record folder and its removal by another cleanup are not in
// each other's way (#199): the folder can be removed while a listing has it
// open, which os.ReadDir's would refuse, and be listed while a removal, one
// that fails since it is not empty, say, has it open.
func TestListingShared(t *testing.T) {
	rec := writeRecord(t, filepath.Join(t.TempDir(), "rec"), atExitEntry{Dir: t.TempDir(), Pattern: "."})
	h, err := openShared(rec, deleteAccess, syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(rec); err == nil {
		t.Log("os.ReadDir lists a folder being removed: only readDirShared was expected to")
	}
	des, err := readDirShared(rec)
	if err != nil || len(des) != 1 || des[0].Name() != entriesFile || des[0].IsDir() {
		t.Errorf("a folder being removed lists %v, %v", des, err)
	}
	syscall.CloseHandle(h)

	if err := os.Remove(filepath.Join(rec, entriesFile)); err != nil {
		t.Fatal(err)
	}
	if h, err = openShared(rec, syscall.GENERIC_READ, syscall.FILE_FLAG_BACKUP_SEMANTICS); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rec); err != nil {
		t.Errorf("a folder being listed is not removed: %v", err)
	}
	syscall.CloseHandle(h)
	if _, err := readRecords(rec); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a folder removed lists with %v", err)
	}
}

// A record that another cleanup looks at can be claimed, at the latest once
// it no longer does (#199).
func TestSweepLookedAt(t *testing.T) {
	saved := lookWait
	t.Cleanup(func() { lookWait = saved })
	lookWait = 5 * time.Second
	base, target := ownBase(t), t.TempDir()
	rec := writeRecord(t, filepath.Join(base, "rec"), atExitEntry{Dir: target, Pattern: "."})
	closeLook := openWith(t, filepath.Join(rec, entriesFile), deleteAccess, shareAll)
	time.AfterFunc(20*time.Millisecond, closeLook)
	sweep([]string{base}, "", time.Now().Add(2*sweepGrace))
	if exists(target) || exists(rec) {
		t.Errorf("kept the path (%v) or the record (%v)", exists(target), exists(rec))
	}
}
