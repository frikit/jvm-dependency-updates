//go:build unix

package testcache

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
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
// have ended.
func claimRecord(path string) (*os.File, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	if !tryExclusive(f) {
		f.Close()
		return nil, false
	}
	return f, true
}

// lockBase takes the exclusive lock of the record folders in base, waiting
// up to lockWait; unlock releases it. A process that is killed releases it.
func lockBase(base string) (unlock func(), ok bool) {
	f, err := os.OpenFile(filepath.Join(base, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false
	}
	for end := time.Now().Add(lockWait); ; time.Sleep(10 * time.Millisecond) {
		if tryExclusive(f) {
			return func() { f.Close() }, true
		}
		if time.Now().After(end) {
			f.Close()
			return nil, false
		}
	}
}

// owned reports whether this user owns dir (fi) and nobody else may write
// to it.
func owned(dir string, fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && fi.Mode().Perm()&0o022 == 0
}
