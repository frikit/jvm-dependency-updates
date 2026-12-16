//go:build !unix

package testcache

import (
	"errors"
	"os"
)

// Without flock the cache is never pruned: the test servers' entries stay in
// the tests' own folder, which nothing else reads.
func lock(path string) (*os.File, error) { return nil, errors.New("no file locks") }

func tryExclusive(*os.File) bool { return false }

func shared(*os.File) error { return nil }
