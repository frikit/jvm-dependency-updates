//go:build !unix

package testcache

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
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

// claimRecord renames a record's entries file (or one a sweep claimed but
// did not finish), which Windows refuses while the test process, its child
// or another sweep has it open, and opens it: they have ended. The open is
// tried for a moment, while another process looks at the file
// (openElsewhere); one that fails leaves the file claimed but not held,
// which a later cleanup claims again. The new name keeps the file's own
// before any claim (unclaimedName): a record handed over stays one (#146).
// Elsewhere records are never claimed.
func claimRecord(path string) (*os.File, bool) {
	if runtime.GOOS != "windows" {
		return nil, false
	}
	claimed := filepath.Join(filepath.Dir(path), fmt.Sprintf("%s.claimed-%d-%d", unclaimedName(filepath.Base(path)), os.Getpid(), time.Now().UnixNano()))
	if os.Rename(path, claimed) != nil {
		return nil, false
	}
	for end := time.Now().Add(200 * time.Millisecond); ; time.Sleep(5 * time.Millisecond) {
		f, err := os.Open(claimed)
		if err == nil {
			return f, true
		}
		if time.Now().After(end) {
			return nil, false
		}
	}
}

// canClaim is whether records can be claimed here: a child removes what
// its test process registered under a claim, and a sweep runs.
const canClaim = runtime.GOOS == "windows"

// startHome is the user's profile folder when the process started: tests
// point USERPROFILE at folders of their own.
var startHome, _ = os.UserHomeDir()

// childEnv is the environment of the child of RemoveAtExit: the test
// process's own, with the profile folder it started with, which owned takes
// in the child too (a test may have pointed USERPROFILE elsewhere).
func childEnv(env []string) []string {
	if startHome == "" {
		return env
	}
	return append(env, "USERPROFILE="+startHome)
}

// owned reports whether dir is in this user's profile folder, which only
// the user may write to: Windows has no file owner os.FileInfo shows, and a
// temp folder (TEMP) may be pointed elsewhere, such as at a shared folder.
func owned(dir string, _ os.FileInfo) bool {
	home := startHome
	if home == "" {
		return false
	}
	// Long names for short ones (RUNNER~1), and links resolved.
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return false
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return false
	}
	rel, err := filepath.Rel(home, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
