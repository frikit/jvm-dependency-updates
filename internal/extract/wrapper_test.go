package extract

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWrapperDir(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string // relative paths; a trailing / makes a directory
		dir   string   // the build directory
		names []string
		want  string // "" for none
	}{
		{"in the build directory", []string{"b/gradlew"}, "b", []string{"gradlew"}, "b"},
		{"build directory wins over the repository root", []string{".git/", "gradlew", "app/gradlew"}, "app", []string{"gradlew"}, "app"},
		{"repository root", []string{".git/", "gradlew", "app/x/"}, "app/x", []string{"gradlew"}, "."},
		{"git file of a worktree", []string{".git", "gradlew", "app/"}, "app", []string{"gradlew"}, "."},
		{"nearest ancestor", []string{".git/", "gradlew", "a/gradlew", "a/b/c/"}, "a/b/c", []string{"gradlew"}, "a"},
		{"never above the repository root", []string{"gradlew", "repo/.git/", "repo/app/"}, "repo/app", []string{"gradlew"}, ""},
		{"no repository: the build directory only", []string{"gradlew", "app/"}, "app", []string{"gradlew"}, ""},
		{"Windows script", []string{".git/", "gradlew.bat", "app/"}, "app", []string{"gradlew.bat"}, "."},
		{"other platform's script is not used", []string{".git/", "gradlew.bat", "app/"}, "app", []string{"gradlew"}, ""},
		{"a directory is not a wrapper", []string{".git/", "gradlew/", "app/"}, "app", []string{"gradlew"}, ""},
		{"any of the names", []string{".git/", "mvnw.cmd", "app/"}, "app", []string{"mvnw", "mvnw.cmd"}, "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, f := range tc.files {
				path := filepath.Join(root, filepath.FromSlash(f))
				if f[len(f)-1] == '/' {
					if err := os.MkdirAll(path, 0700); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, nil, 0700); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if tc.want != "" {
				want = filepath.Join(root, filepath.FromSlash(tc.want))
			}
			if got := WrapperDir(filepath.Join(root, filepath.FromSlash(tc.dir)), tc.names...); got != want {
				t.Errorf("WrapperDir = %q, want %q", got, want)
			}
		})
	}
}
