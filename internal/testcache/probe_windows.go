package testcache

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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
//   - A listing of a folder of records or a record folder (readDirShared)
//     opens for reading and shares reading, writing and deleting. That of
//     os.ReadDir does not share deleting: it kept another cleanup from
//     removing the folder, and failed while one tried to (#199).
//
// Windows opens a file only when the access asked for is shared by every
// handle open and the sharing offered covers their access. So a look fails
// while a holder or a claim has the file open, which does not share
// deleting, and not while a reader or another look does; a reader opens
// while a look has the file open, and a cleanup renames it (a claim, which
// needs deleting shared) while a reader has. Only a holder or a claim that
// opens at the moment of a look fails: the child retries its hold at the
// start, claimRecord its open after the rename, and eachRecord a claim that
// could not rename the file.
//
// A file or folder marked for removal is denied to everyone until it is
// gone, a moment later: each of the last three tries again then (lookAgain).

// deleteAccess is DELETE, the standard access right to delete the file.
const deleteAccess = 0x00010000

// shareAll shares reading, writing and deleting.
const shareAll = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE

// openElsewhere reports whether a holder or a claim has the file at path
// open, or whether that cannot be told; false when it is not there.
func openElsewhere(path string) bool {
	held := false
	err := lookAgain(func() error {
		h, err := openShared(path, deleteAccess, syscall.FILE_ATTRIBUTE_NORMAL)
		if err == nil {
			return syscall.CloseHandle(h)
		}
		if held = errors.Is(err, errorSharingViolation); held {
			return nil
		}
		return err
	})
	return held || err != nil && !errors.Is(err, fs.ErrNotExist)
}

// openShared opens the file or, with FILE_FLAG_BACKUP_SEMANTICS in attrs,
// the folder at path for access, sharing it with everyone.
func openShared(path string, access, attrs uint32) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(name, access, shareAll, nil, syscall.OPEN_EXISTING, attrs, 0)
	if err != nil {
		return syscall.InvalidHandle, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}

// readShared reads the entries file at path, sharing it with everyone, so
// that a look (openElsewhere) does not take the reader for a holder.
func readShared(path string) ([]byte, error) {
	h, err := openShared(path, syscall.GENERIC_READ, syscall.FILE_ATTRIBUTE_NORMAL)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	return io.ReadAll(f)
}

// readDirShared is os.ReadDir, sharing dir with everyone, so that another
// cleanup can remove it meanwhile, and be about to when it is opened.
func readDirShared(dir string) ([]fs.DirEntry, error) {
	h, err := openShared(dir, syscall.GENERIC_READ, syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), dir)
	defer f.Close()
	des, err := f.ReadDir(-1)
	slices.SortFunc(des, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return des, err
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
