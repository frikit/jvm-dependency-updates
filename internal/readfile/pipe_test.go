//go:build unix

package readfile

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReadNamedPipe(t *testing.T) {
	dir := t.TempDir()
	pipe, link := filepath.Join(dir, "pipe"), filepath.Join(dir, "module.yaml")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(pipe, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pipe, link} {
		if _, err := Read(path); err == nil || err.Error() != path+": not a regular file" {
			t.Errorf("%s: %v", path, err)
		}
	}
	if err := Check(link); err == nil {
		t.Error("Check passes a pipe")
	}
	if err := CheckIn(dir, "none", filepath.Base(link)); err == nil {
		t.Error("CheckIn passes a pipe")
	}
	if err := CheckIn(dir, "none", "."); err != nil {
		t.Error(err)
	}
	for _, path := range []string{dir, filepath.Join(dir, "none"), os.DevNull} {
		if err := Check(path); err != nil {
			t.Error(err)
		}
	}
	// What <(command) names is read.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	if _, err := pw.WriteString("from a command"); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	if data, err := Read(fmt.Sprintf("/dev/fd/%d", pr.Fd())); err != nil || string(data) != "from a command" {
		t.Errorf("the shell's pipe: %q, %v", data, err)
	}
	null := filepath.Join(dir, "null")
	if err := os.Symlink(os.DevNull, null); err != nil {
		t.Fatal(err)
	}
	if data, err := Read(null); err != nil || len(data) != 0 {
		t.Errorf("link to the null device: %q, %v", data, err)
	}
}
