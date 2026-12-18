package testcache

import "syscall"

// errorSharingViolation is ERROR_SHARING_VIOLATION: another handle has the
// file open.
const errorSharingViolation syscall.Errno = 32

// lockFileNow takes the exclusive lock of the lock file at path, as test
// binaries of #102 do (lockBase), trying once: the file opened without
// sharing, which Windows lets no other handle open meanwhile. unlock
// releases it, and a process that is killed releases it too. Access is
// denied for a moment while another process closes it: that is not taken
// either.
func lockFileNow(path string) (unlock func(), ok bool, err error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		return func() { syscall.CloseHandle(h) }, true, nil
	}
	if err == errorSharingViolation || err == syscall.ERROR_ACCESS_DENIED {
		return nil, false, nil
	}
	return nil, false, err
}
