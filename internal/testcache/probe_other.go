//go:build !unix && !windows

package testcache

import (
	"io/fs"
	"os"
)

// Records are never claimed here (canClaim): no cleanup holds a claim, and a
// record may be held by anyone.

func claimHeld(string) bool { return false }

func readShared(path string) ([]byte, error) { return os.ReadFile(path) }

func readDirShared(dir string) ([]fs.DirEntry, error) { return os.ReadDir(dir) }

func recordHeld(string) bool { return true }
