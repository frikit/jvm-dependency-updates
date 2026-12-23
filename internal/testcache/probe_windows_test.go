package testcache

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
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
