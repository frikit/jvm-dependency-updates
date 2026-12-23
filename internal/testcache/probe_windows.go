package testcache

import (
	"path/filepath"
	"strings"
	"syscall"
)

// openElsewhere reports whether another handle has the file at path open,
// or whether that cannot be told; false when it is not there. The file is
// opened without sharing, which Windows refuses meanwhile.
func openElsewhere(path string) bool {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		syscall.CloseHandle(h)
		return false
	}
	return err != syscall.ERROR_FILE_NOT_FOUND && err != syscall.ERROR_PATH_NOT_FOUND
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
