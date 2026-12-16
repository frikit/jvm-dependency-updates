//go:build unix

package testcache

import (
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
