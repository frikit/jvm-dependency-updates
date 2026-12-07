package extract

import (
	"os"
	"path/filepath"
)

// TempDir creates a temporary directory like os.MkdirTemp("", pattern) and
// returns its canonical path: on Windows %TEMP% is often a short 8.3 path
// (C:\Users\RUNNER~1\...), and Gradle fails to reopen its own lock files
// under one ("Cannot delete file ... buildOutputCleanup.lock").
func TempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return canonical, nil
}
