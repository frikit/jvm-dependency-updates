package testcache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMavenBase(t *testing.T) {
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(k, t.TempDir())
	}
	// t.TempDir takes GOTMPDIR before the temporary folder.
	t.Setenv("GOTMPDIR", t.TempDir())
	t.Setenv("MAVEN_BASEDIR", "/elsewhere")
	cleanup, err := MavenBase()
	if err != nil {
		t.Fatal(err)
	}
	root := os.Getenv("TMPDIR")
	if st, err := os.Stat(filepath.Join(root, ".mvn")); err != nil || !st.IsDir() {
		t.Errorf(".mvn in %s: %v", root, err)
	}
	if _, set := os.LookupEnv("MAVEN_BASEDIR"); set || os.Getenv("TMP") != root || os.Getenv("TEMP") != root || os.Getenv("GOTMPDIR") != root {
		t.Error("environment not set")
	}
	cleanup()
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("%s left: %v", root, err)
	}
	// A temporary folder that cannot hold it changes nothing.
	t.Setenv("TMPDIR", filepath.Join(root, "missing"))
	t.Setenv("TMP", filepath.Join(root, "missing"))
	t.Setenv("TEMP", filepath.Join(root, "missing"))
	t.Setenv("MAVEN_BASEDIR", "/elsewhere")
	if cleanup, err := MavenBase(); err == nil {
		cleanup()
		t.Error("no error")
	} else if os.Getenv("MAVEN_BASEDIR") != "/elsewhere" {
		t.Error("environment changed")
	}
	cleanup()
}
