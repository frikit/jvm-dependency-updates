//go:build !unix

package testcache

import (
	"os"
	"runtime"
)

// Without flock (Windows) the shared cache is used but never pruned: the
// test servers' entries stay in the tests' own folder, which nothing else
// reads.
func lock(path string) (*os.File, error) { return nil, nil }

func tryExclusive(*os.File) bool { return false }

func shared(*os.File) error { return nil }

func unlock(*os.File) {}

// holdRecord opens a record's entries file and keeps it open while this
// process runs: on Windows a file that is open (os.OpenFile does not share
// delete access) cannot be renamed, so a sweep cannot claim it.
func holdRecord(path string, flag int) (*os.File, error) {
	return os.OpenFile(path, flag, 0o600)
}

// claimRecord renames a record's entries file, which Windows refuses while
// the test process or its child has it open, and opens it: both have ended.
// Elsewhere records are never claimed.
func claimRecord(path string) (*os.File, bool) {
	if runtime.GOOS != "windows" {
		return nil, false
	}
	claimed := path + ".claimed"
	if os.Rename(path, claimed) != nil {
		return nil, false
	}
	f, err := os.Open(claimed)
	return f, err == nil
}

// owned: the temp folder is the user's own on Windows.
func owned(os.FileInfo) bool { return true }
