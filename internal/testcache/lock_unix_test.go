//go:build unix

package testcache

import (
	"os"
	"path/filepath"
	"testing"
)

// A claim is of the entries file at the path now: one replaced (handed
// over) or removed after it was opened is not claimed (#156).
func TestClaimRecordReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, entriesFile)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !samePath(f, path) {
		t.Fatal("the file opened is not the one at its path")
	}
	next := filepath.Join(dir, "next")
	if err := os.WriteFile(next, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if samePath(f, path) {
		t.Error("a file replaced since it was opened counts as the one at its path")
	}
	os.Remove(path)
	if samePath(f, path) {
		t.Error("a file removed since it was opened counts as the one at its path")
	}
	if c, ok := claimRecord(path); ok {
		c.Close()
		t.Error("claimed a file that is not there")
	}
}
