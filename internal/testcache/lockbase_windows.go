package testcache

import (
	"path/filepath"
	"syscall"
	"time"
)

// errorSharingViolation is ERROR_SHARING_VIOLATION: another handle has the
// file open.
const errorSharingViolation syscall.Errno = 32

// lockBase takes the exclusive lock of the record folders in base, waiting
// up to lockWait; unlock releases it. The lock is the lock file opened
// without sharing, which Windows lets no other handle open meanwhile; a
// process that is killed releases it.
func lockBase(base string) (unlock func(), ok bool) {
	name, err := syscall.UTF16PtrFromString(filepath.Join(base, lockFile))
	if err != nil {
		return nil, false
	}
	for end := time.Now().Add(lockWait); ; time.Sleep(10 * time.Millisecond) {
		h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			return func() { syscall.CloseHandle(h) }, true
		}
		// Access is denied for a moment while another process closes it.
		if err != errorSharingViolation && err != syscall.ERROR_ACCESS_DENIED || time.Now().After(end) {
			return nil, false
		}
	}
}
