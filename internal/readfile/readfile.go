// Package readfile reads the files of a build jvmup did not write. A build
// may come from anyone: a named pipe or a link to a device would hang jvmup,
// and a large file fill the memory, as the parsers need many times its size
// (#284).
package readfile

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// Max is the size a build file may have, far above those people write.
const Max = 4 << 20

// Read is os.ReadFile for a build file: it fails for one that is no regular
// file (links followed) or is larger than Max.
func Read(path string) ([]byte, error) { return Limit(path, Max) }

// Head is Read, but gives the first Max bytes of a larger file: for sources,
// which may be generated, and declare what jvmup reads at their start.
func Head(path string) ([]byte, error) { return head(path, Max) }

func head(path string, n int64) ([]byte, error) {
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// shellPipe is what a shell passes for <(command), as in
// NETRC=<(pass show netrc): a pipe that something writes to. A build that
// names one waits only for what the caller of jvmup left open; 0 to 2 may be
// a terminal.
var shellPipe = regexp.MustCompile(`^/dev/fd/(?:[3-9]|[1-9][0-9]+)$`)

// Open is os.Open, but fails for a pipe or a device, which it could wait
// for without end. The null device is an empty file.
func Open(path string) (*os.File, error) {
	if err := Check(path); err != nil {
		return nil, err
	}
	return os.Open(path)
}

// CheckIn is the first error of Check for the files in dir.
func CheckIn(dir string, files ...string) error {
	for _, f := range files {
		if err := Check(filepath.Join(dir, f)); err != nil {
			return err
		}
	}
	return nil
}

// Check is Open's error for a pipe or a device, for a file that a build tool
// jvmup runs is about to read; nil for any other path, also one with no file.
func Check(path string) error {
	info, err := os.Stat(path)
	if err != nil || info.Mode().IsRegular() || info.IsDir() || shellPipe.MatchString(path) {
		return nil
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(info, null) {
		return nil
	}
	return fmt.Errorf("%s: not a regular file", path)
}

// Limit is Read with another size, for generated files such as lock files.
func Limit(path string, limit int64) ([]byte, error) {
	data, err := head(path, limit+1)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: larger than %d MiB", path, limit>>20)
	}
	return data, nil
}
