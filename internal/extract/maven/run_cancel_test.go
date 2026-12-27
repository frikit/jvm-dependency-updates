package maven

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// A cancelled export stops the processes that Maven's launcher started, not
// only the launcher (#286).
func TestCancelStopsTheLaunchersChildren(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(`<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version></project>`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "tree", "", "")
	t.Setenv("JVMUP_FAKE_VERSION", "3.10.3")
	extracttest.CancelStopsTree(t, func(ctx context.Context) error {
		_, err := Extractor{}.Extract(ctx, dir, extract.Options{Command: command})
		return err
	})
}
