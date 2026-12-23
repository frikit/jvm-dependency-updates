//go:build unix

package testcache

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// lock opens the cache's lock file. Every test process holds it shared while
// it runs; the cache is pruned only under the exclusive lock, so never while
// another process's build tools may be using it.
func lock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

func tryExclusive(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func shared(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
}

func unlock(f *os.File) { f.Close() }

// holdRecord opens a record's entries file and holds it, shared, while this
// process runs: a sweep claims only records nobody holds.
func holdRecord(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// claimRecord opens a record's entries file under the exclusive lock, which
// it gets only when neither the test process nor its child holds it: both
// have ended. The file locked must still be the one at path: a cleanup
// that hands the record over (handOver) or removes it lets go of its
// claim only after the file is replaced or gone, and a lock of that file
// would be a claim nobody else sees (#156).
func claimRecord(path string) (*os.File, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	claimOpened(path)
	if !tryExclusive(f) || !samePath(f, path) {
		f.Close()
		return nil, false
	}
	return f, true
}

// claimOpened is called by claimRecord between the open of the entries
// file at path and its lock; tests replace it to hand the record over or
// remove it meanwhile (#165).
var claimOpened = func(path string) {}

// samePath reports whether f is the file at path now.
func samePath(f *os.File, path string) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	now, err := os.Stat(path)
	return err == nil && os.SameFile(fi, now)
}

// readShared reads the entries file at path.
func readShared(path string) ([]byte, error) { return os.ReadFile(path) }

// readDirShared reads the folder dir.
func readDirShared(dir string) ([]fs.DirEntry, error) { return os.ReadDir(dir) }

// canClaim is whether records can be claimed here: a child removes what
// its test process registered under a claim, and a sweep runs.
const canClaim = true

// claimHeld reports whether a cleanup (a sweep, or a child removing what its
// test process registered) holds the claim of the entries file at path now:
// the exclusive lock.
func claimHeld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		// Claimed under a new name, or that cannot be told.
		return !errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}

// recordHeld reports whether a running test process or its child holds the
// entries file at path now, or whether that cannot be told. A record nobody
// holds, or that a cleanup has claimed, is of a test process that has ended
// with its child.
func recordHeld(path string) bool {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	defer f.Close()
	fd := int(f.Fd())
	if syscall.Flock(fd, syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		// Claimed.
		return false
	}
	syscall.Flock(fd, syscall.LOCK_UN)
	return !tryExclusive(f)
}

// childEnv is the environment of the child of RemoveAtExit: the test
// process's own.
func childEnv(env []string) []string { return env }

// lockFileNow takes the exclusive lock of the lock file at path, as test
// binaries of #102 do (lockBase), trying once; unlock releases it, and a
// process that is killed releases it too.
func lockFileNow(path string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	if !tryExclusive(f) {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}

// owned reports whether this user owns dir (fi) and nobody else may write
// to it.
func owned(dir string, fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && fi.Mode().Perm()&0o022 == 0
}
