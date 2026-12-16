//go:build !unix

package testcache

import "os"

// Without flock (Windows) the shared cache is used but never pruned: the
// test servers' entries stay in the tests' own folder, which nothing else
// reads.
func lock(path string) (*os.File, error) { return nil, nil }

func tryExclusive(*os.File) bool { return false }

func shared(*os.File) error { return nil }

func unlock(*os.File) {}
