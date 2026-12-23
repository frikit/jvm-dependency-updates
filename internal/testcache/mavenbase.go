package testcache

import (
	"os"
	"path/filepath"
)

// MavenBase keeps the developer's Maven setup out of a test process's
// search for the .mvn folder Maven reads (MAVEN_PROJECTBASEDIR, #179):
// it unsets MAVEN_BASEDIR and points the temporary folder (TMPDIR, TMP and
// TEMP, which Windows reads, and GOTMPDIR, as TempRoot) at a new folder that holds an empty .mvn, so the
// search from a test's temporary folder ends there, never at a .mvn of a
// folder above. Maven run by a test ends its search there too and reads
// nothing from it. cleanup removes the folder; err is set when it cannot be
// made, and nothing is changed then.
func MavenBase() (cleanup func(), err error) {
	root, err := os.MkdirTemp("", "jvmup-test-")
	if err != nil {
		return func() {}, err
	}
	if root, err = filepath.EvalSymlinks(root); err == nil {
		err = os.Mkdir(filepath.Join(root, ".mvn"), 0o755)
	}
	if err != nil {
		os.RemoveAll(root)
		return func() {}, err
	}
	os.Unsetenv("MAVEN_BASEDIR")
	for _, k := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		os.Setenv(k, root)
	}
	return func() { os.RemoveAll(root) }, nil
}
