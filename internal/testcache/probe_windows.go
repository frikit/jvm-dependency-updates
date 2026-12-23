package testcache

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// How the processes that look at records open their entries files on
// Windows, so that a look tells a holder apart without keeping anyone else
// from opening the file (#133):
//
//   - A holder (holdRecord: the test process, its child at the start) and a
//     cleanup's claim (claimRecord) open with Go's os.OpenFile, which shares
//     reading and writing but not deleting.
//   - A reader (readShared) opens for reading and shares reading, writing
//     and deleting.
//   - A look (openElsewhere) opens for deleting only and shares reading,
//     writing and deleting.
//
// Windows opens a file only when the access asked for is shared by every
// handle open and the sharing offered covers their access. So a look fails
// while a holder or a claim has the file open, which does not share
// deleting, and not while a reader or another look does; a reader opens
// while a look has the file open, and a cleanup renames it (a claim, which
// needs deleting shared) while a reader has. Only a holder or a claim that
// opens at the moment of a look fails: the child retries its hold at the
// start, and claimRecord its open after the rename; a claim that cannot
// rename the file then is made by a later cleanup.

// deleteAccess is DELETE, the standard access right to delete the file.
const deleteAccess = 0x00010000

// shareAll shares reading, writing and deleting.
const shareAll = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE

// openElsewhere reports whether a holder or a claim has the file at path
// open, or whether that cannot be told; false when it is not there.
func openElsewhere(path string) bool {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	h, err := syscall.CreateFile(name, deleteAccess, shareAll, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		syscall.CloseHandle(h)
		return false
	}
	return err != syscall.ERROR_FILE_NOT_FOUND && err != syscall.ERROR_PATH_NOT_FOUND
}

// readShared reads the entries file at path, sharing it with everyone, so
// that a look (openElsewhere) does not take the reader for a holder.
func readShared(path string) ([]byte, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, shareAll, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return io.ReadAll(f)
}

// claimHeld reports whether a cleanup (a sweep, or a child removing what its
// test process registered) holds the claim of the entries file at path now:
// a claimed file (claimRecord) that is open.
func claimHeld(path string) bool {
	return strings.Contains(filepath.Base(path), ".claimed-") && openElsewhere(path)
}

// recordHeld reports whether a running test process or its child holds the
// entries file at path now, or whether that cannot be told. A record nobody
// holds, or that a cleanup has claimed (renamed), is of a test process that
// has ended with its child.
func recordHeld(path string) bool {
	return filepath.Base(path) == entriesFile && openElsewhere(path)
}
