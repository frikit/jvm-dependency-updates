package testcache

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func mkdirs(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(root, p string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
	return err == nil
}

// Clean removes what the run added under test hosts and placeholder groups,
// keeps what was there before, keeps everything else, and keeps the entry of
// a test server that is still listening (another package's).
func TestClean(t *testing.T) {
	home, cache, xdg := t.TempDir(), t.TempDir(), t.TempDir()
	env := map[string]string{"COURSIER_CACHE": cache, "XDG_CACHE_HOME": xdg, "LOCALAPPDATA": xdg}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, live, _ := net.SplitHostPort(l.Addr().String())
	mkdirs(t, cache,
		"http/127.0.0.1%3A1", "https/repo1.maven.org", ".structure.lock")
	mkdirs(t, home,
		".m2/repository/com/example/old", ".m2/repository/org/apache")
	s := take(func(k string) string { return env[k] }, home)
	mkdirs(t, cache,
		"http/127.0.0.1%3A2/m2", "http/u%40127.0.0.1%3A3", "http/localhost%3A4", "https/repo.example",
		"http/marker.example.invalid", "http/127.0.0.1%3A"+live, "https/repo.maven.apache.org")
	mkdirs(t, home,
		".m2/repository/com/example/new", ".m2/repository/org/e2e/lib", ".m2/repository/org/apache/new",
		".ivy2/cache/com.example", ".ivy2/local/org.e2e", ".gradle/caches/modules-2/files-2.1/com.example",
		".gradle/caches/modules-2/metadata-2.107/descriptors/org.e2e")
	s.Clean()
	for _, p := range []string{"http/127.0.0.1%3A1", "https/repo1.maven.org", "http/127.0.0.1%3A" + live, "https/repo.maven.apache.org"} {
		if !exists(cache, p) {
			t.Errorf("removed %s", p)
		}
	}
	for _, p := range []string{"http/127.0.0.1%3A2", "http/u%40127.0.0.1%3A3", "http/localhost%3A4", "https/repo.example", "http/marker.example.invalid"} {
		if exists(cache, p) {
			t.Errorf("kept %s", p)
		}
	}
	for _, p := range []string{".m2/repository/com/example/old", ".m2/repository/org/apache/new"} {
		if !exists(home, p) {
			t.Errorf("removed ~/%s", p)
		}
	}
	for _, p := range []string{".m2/repository/com/example/new", ".m2/repository/org/e2e", ".ivy2/cache/com.example", ".ivy2/local/org.e2e",
		".gradle/caches/modules-2/files-2.1/com.example", ".gradle/caches/modules-2/metadata-2.107/descriptors/org.e2e"} {
		if exists(home, p) {
			t.Errorf("kept ~/%s", p)
		}
	}
}

// The default coursier cache of each OS, and GRADLE_USER_HOME.
func TestDefaultLocations(t *testing.T) {
	home, gradle, xdg := t.TempDir(), t.TempDir(), t.TempDir()
	env := map[string]string{"GRADLE_USER_HOME": gradle, "XDG_CACHE_HOME": xdg, "LOCALAPPDATA": xdg}
	def := map[string]string{
		"darwin":  filepath.Join(home, "Library", "Caches", "Coursier", "v1"),
		"windows": filepath.Join(xdg, "Coursier", "cache", "v1"),
	}[runtime.GOOS]
	if def == "" {
		def = filepath.Join(xdg, "coursier", "v1")
	}
	s := take(func(k string) string { return env[k] }, home)
	if got := s.coursierCaches(); !slices.Equal(got, []string{def}) {
		t.Fatalf("caches %q, want %q", got, def)
	}
	mkdirs(t, def, "http/127.0.0.1%3A9")
	mkdirs(t, gradle, "caches/modules-2/files-2.1/com.example")
	mkdirs(t, home, ".gradle/caches/modules-2/files-2.1/com.example")
	s.Clean()
	if exists(def, "http/127.0.0.1%3A9") || exists(gradle, "caches/modules-2/files-2.1/com.example") {
		t.Error("kept entries of the default cache or GRADLE_USER_HOME")
	}
	if !exists(home, ".gradle/caches/modules-2/files-2.1/com.example") {
		t.Error("removed ~/.gradle although GRADLE_USER_HOME is set")
	}
}

// Without JVMUP_INTEGRATION, or on CI, nothing is recorded or removed.
func TestTakeOnlyForLocalIntegrationRuns(t *testing.T) {
	t.Setenv("JVMUP_INTEGRATION", "")
	if Take() != nil {
		t.Error("snapshot without JVMUP_INTEGRATION")
	}
	t.Setenv("JVMUP_INTEGRATION", "1")
	t.Setenv("CI", "true")
	if Take() != nil {
		t.Error("snapshot on CI")
	}
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	if s := Take(); s == nil {
		t.Error("no snapshot for a local integration run")
	}
	var none *Snapshot
	none.Clean()
}

func TestTestHost(t *testing.T) {
	for name, want := range map[string]bool{
		"127.0.0.1%3A18322": true, "u%40127.0.0.1%3A18323": true, "u%25C3%25A9%3Ap%40localhost%3A1": true,
		"%5B%3A%3A1%5D%3A8443": true, "repo.example": true, "marker.example.invalid": true, "repo.example.test": true,
		"repo1.maven.org": false, "localhost.corp.net": false, "example.com": false,
	} {
		if got := testHost(name); got != want {
			t.Errorf("testHost(%q) = %v", name, got)
		}
	}
	if strings.Contains(groups[0], "/") {
		t.Fatal("groups are dotted")
	}
}
