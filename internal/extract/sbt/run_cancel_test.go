package sbt

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// A cancelled export stops the processes that sbt's launcher started, not
// only the launcher (#286).
func TestCancelStopsTheLaunchersChildren(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "build.sbt"), []byte(`name := "x"`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "tree", "", "")
	extracttest.CancelStopsTree(t, func(ctx context.Context) error {
		_, err := Extractor{}.Extract(ctx, dir, extract.Options{Command: command})
		return err
	})
}
