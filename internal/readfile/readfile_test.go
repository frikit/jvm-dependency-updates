package readfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "module.yaml")
	if err := os.WriteFile(file, []byte(strings.Repeat("x", 1<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := Read(file); err != nil || len(data) != 1<<20 {
		t.Errorf("%d bytes, %v", len(data), err)
	}
	if data, err := Limit(file, 1<<20); err != nil || len(data) != 1<<20 {
		t.Errorf("at the limit: %d bytes, %v", len(data), err)
	}
	if err := os.Truncate(file, Max+1); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(file); err == nil || err.Error() != file+": larger than 4 MiB" {
		t.Errorf("large file: %v", err)
	}
	if data, err := Head(file); err != nil || len(data) != Max {
		t.Errorf("head of a large file: %d bytes, %v", len(data), err)
	}
	if _, err := Read(filepath.Join(dir, "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	if _, err := Read(dir); err == nil {
		t.Error("a folder was read")
	}
	if data, err := Read(os.DevNull); err != nil || len(data) != 0 {
		t.Errorf("null device: %q, %v", data, err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0); err == nil && os.Getuid() > 0 {
		if _, err := Read(file); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("file without permission: %v", err)
		}
	}
}
