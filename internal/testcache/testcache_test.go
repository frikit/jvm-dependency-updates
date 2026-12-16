package testcache

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

func touch(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		f := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(root, p string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
	return err == nil
}

func check(t *testing.T, root string, keep, gone []string) {
	t.Helper()
	for _, p := range keep {
		if !exists(root, p) {
			t.Errorf("removed %s", p)
		}
	}
	for _, p := range gone {
		if exists(root, p) {
			t.Errorf("kept %s", p)
		}
	}
}

// Clean removes the test hosts' coursier entries the run created (not one
// whose server still listens: another package's), only the added files of a
// test-host entry that existed, and only empty placeholder-group folders.
// Everything else stays.
func TestClean(t *testing.T) {
	home, cache := t.TempDir(), t.TempDir()
	env := map[string]string{"COURSIER_CACHE": cache, "XDG_CACHE_HOME": t.TempDir(), "LOCALAPPDATA": t.TempDir()}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, live, _ := net.SplitHostPort(l.Addr().String())
	touch(t, cache, "http/127.0.0.1%3A1/m2/old.pom", "https/repo1.maven.org/a.pom")
	mkdirs(t, home, ".m2/repository/com/example/old", ".m2/repository/org/apache")
	s := take(func(k string) string { return env[k] }, home)

	touch(t, cache,
		"http/127.0.0.1%3A1/m2/new.pom", "http/127.0.0.1%3A2/m2/a.pom", "http/u%40127.0.0.1%3A3/a.pom",
		"http/localhost%3A4/a.pom", "https/repo.example/a.pom", "http/marker.example.invalid/a",
		"http/127.0.0.1%3A"+live+"/a.pom", "https/repo.maven.apache.org/a.pom", "http/localhost/a.pom")
	mkdirs(t, home, ".m2/repository/org/e2e", ".ivy2/cache/com.example", ".gradle/caches/modules-2/metadata-2.107/descriptors/org.e2e")
	touch(t, home, ".m2/repository/com/example/mine/1.0/mine-1.0.pom", ".ivy2/local/org.e2e/lib/ivy.xml")
	s.Clean()

	check(t, cache,
		[]string{"http/127.0.0.1%3A1/m2/old.pom", "https/repo1.maven.org/a.pom", "http/127.0.0.1%3A" + live + "/a.pom",
			"https/repo.maven.apache.org/a.pom", "http/localhost/a.pom"},
		[]string{"http/127.0.0.1%3A1/m2/new.pom", "http/127.0.0.1%3A2", "http/u%40127.0.0.1%3A3", "http/localhost%3A4",
			"https/repo.example", "http/marker.example.invalid"})
	check(t, home,
		[]string{".m2/repository/com/example/old", ".m2/repository/com/example/mine/1.0/mine-1.0.pom", ".ivy2/local/org.e2e/lib/ivy.xml"},
		[]string{".m2/repository/org/e2e", ".ivy2/cache/com.example", ".gradle/caches/modules-2/metadata-2.107/descriptors/org.e2e"})
}

// A cache folder that cannot be read at the start is left alone.
func TestUnreadFolderIsKept(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("permission bits")
	}
	home, cache := t.TempDir(), t.TempDir()
	env := map[string]string{"COURSIER_CACHE": cache}
	mkdirs(t, cache, "http")
	os.Chmod(filepath.Join(cache, "http"), 0o000)
	s := take(func(k string) string { return env[k] }, home)
	os.Chmod(filepath.Join(cache, "http"), 0o755)
	touch(t, cache, "http/127.0.0.1%3A5/a.pom")
	s.Clean()
	check(t, cache, []string{"http/127.0.0.1%3A5/a.pom"}, nil)
}

// The default coursier cache of each OS, -Dcoursier.cache and
// -Dsbt.coursier.home in the JVM options, and GRADLE_USER_HOME.
func TestLocations(t *testing.T) {
	home, gradle, xdg, sbtHome, csCache := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	env := map[string]string{"GRADLE_USER_HOME": gradle, "XDG_CACHE_HOME": xdg, "LOCALAPPDATA": xdg,
		"SBT_OPTS": "-Xmx1g -Dsbt.coursier.home=" + sbtHome, "JAVA_OPTS": "-Dcoursier.cache=" + csCache}
	def := map[string]string{
		"darwin":  filepath.Join(home, "Library", "Caches", "Coursier", "v1"),
		"windows": filepath.Join(xdg, "Coursier", "cache", "v1"),
	}[runtime.GOOS]
	if def == "" {
		def = filepath.Join(xdg, "coursier", "v1")
	}
	s := take(func(k string) string { return env[k] }, home)
	want := []string{csCache, filepath.Join(sbtHome, "cache"), def}
	if got := s.coursierCaches(); !slices.Equal(got, want) {
		t.Fatalf("caches %q, want %q", got, want)
	}
	if runtime.GOOS == "windows" {
		delete(env, "LOCALAPPDATA")
		if got := s.coursierCaches(); got[len(got)-1] != filepath.Join(home, "AppData", "Local", "Coursier", "cache", "v1") {
			t.Errorf("Windows fallback %q", got)
		}
		env["LOCALAPPDATA"] = xdg
	}
	for _, c := range want {
		mkdirs(t, c, "http/127.0.0.1%3A9")
	}
	mkdirs(t, gradle, "caches/modules-2/files-2.1/com.example")
	mkdirs(t, home, ".gradle/caches/modules-2/files-2.1/com.example")
	s.Clean()
	for _, c := range want {
		check(t, c, nil, []string{"http/127.0.0.1%3A9"})
	}
	check(t, gradle, nil, []string{"caches/modules-2/files-2.1/com.example"})
	check(t, home, []string{".gradle/caches/modules-2/files-2.1/com.example"}, nil)
}

// Only JVMUP_INTEGRATION=1 off CI records anything.
func TestTake(t *testing.T) {
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	for _, v := range []string{"", "0", "true"} {
		t.Setenv("JVMUP_INTEGRATION", v)
		if Take() != nil {
			t.Errorf("snapshot with JVMUP_INTEGRATION=%q", v)
		}
	}
	t.Setenv("JVMUP_INTEGRATION", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	if Take() == nil {
		t.Error("no snapshot for a local integration run")
	}
	t.Setenv("CI", "true")
	if Take() != nil {
		t.Error("snapshot on CI")
	}
	var none *Snapshot
	none.Clean()
}

func TestLoopback(t *testing.T) {
	for name, want := range map[string]bool{
		"127.0.0.1%3A18322": true, "u%40127.0.0.1%3A18323": true, "u%25C3%25A9%3Ap%40localhost%3A1": true,
		"%5B%3A%3A1%5D%3A8443": true, "repo.example": true, "marker.example.invalid": true, "repo.example.test": true,
		"localhost": false, "127.0.0.1": false, "repo1.maven.org": false, "localhost.corp.net": false, "example.com": false,
	} {
		if got := loopback(name); got != want {
			t.Errorf("loopback(%q) = %v", name, got)
		}
	}
	if listening("repo.example") || listening("127.0.0.1") {
		t.Error("listening without a loopback port")
	}
}
