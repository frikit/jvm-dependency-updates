package extract

import (
	"os"
	"path/filepath"
)

// WrapperDir returns the directory of the build-tool wrapper (gradlew, mvnw)
// that runs the build in dir: dir itself when it holds one of names, else
// the nearest ancestor that does, up to and including the repository root,
// the first directory above dir with a .git file or directory. A repository
// may keep several builds in subdirectories that share the wrapper at its
// root, each run as `./gradlew -p <dir>`. Outside a repository only dir
// counts: a wrapper in some parent directory, such as the home directory,
// need not belong to the build. It returns "" when there is no wrapper.
func WrapperDir(dir string, names ...string) string {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	has := func(d string) bool {
		for _, name := range names {
			if info, err := os.Stat(filepath.Join(d, name)); err == nil && info.Mode().IsRegular() {
				return true
			}
		}
		return false
	}
	if has(dir) {
		return dir
	}
	root := RepositoryRoot(dir)
	if root == "" {
		return ""
	}
	for d := dir; d != root; {
		d = filepath.Dir(d)
		if has(d) {
			return d
		}
	}
	return ""
}

// RepositoryRoot returns the nearest directory at or above dir that holds
// .git (a directory, or a file in a worktree or submodule), or "".
func RepositoryRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}
