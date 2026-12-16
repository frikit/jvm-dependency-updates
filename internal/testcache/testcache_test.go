package testcache

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func fakeEnv(env map[string]string) (func(string) string, func(string, string) error) {
	return func(k string) string { return env[k] },
		func(k, v string) error { env[k] = v; return nil }
}

// The build tools get the tests' own caches; the test servers' coursier
// entries are pruned there once their port is closed.
func TestUse(t *testing.T) {
	root := t.TempDir()
	env := map[string]string{}
	get, set := fakeEnv(env)
	cache := filepath.Join(root, "coursier", "cache")
	stale := filepath.Join(cache, "http", "127.0.0.1%3A1")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	env["SBT_OPTS"] = "-Xmx1g"
	done := use(root, get, set)
	if env["COURSIER_CACHE"] != cache || env["SBT_OPTS"] != "-Xmx1g -Dsbt.coursier.home="+filepath.Join(root, "coursier") {
		t.Fatalf("env %v", env)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("kept a killed run's entry")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, live, _ := net.SplitHostPort(l.Addr().String())
	keep := []string{"https/repo1.maven.org", "http/127.0.0.1%3A" + live, "http/localhost"}
	gone := []string{"http/127.0.0.1%3A2", "http/u%40127.0.0.1%3A3", "http/localhost%3A4", "https/repo.example", "http/marker.example.invalid"}
	for _, p := range append(keep, gone...) {
		if err := os.MkdirAll(filepath.Join(cache, filepath.FromSlash(p), "a"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	done()
	for _, p := range keep {
		if _, err := os.Stat(filepath.Join(cache, filepath.FromSlash(p))); err != nil {
			t.Errorf("removed %s", p)
		}
	}
	for _, p := range gone {
		if _, err := os.Stat(filepath.Join(cache, filepath.FromSlash(p))); err == nil {
			t.Errorf("kept %s", p)
		}
	}
}

// A cache the developer chose is used as it is and never pruned.
func TestUseKeepsTheDevelopersChoice(t *testing.T) {
	mine := t.TempDir()
	env := map[string]string{"COURSIER_CACHE": mine}
	get, set := fakeEnv(env)
	done := use(t.TempDir(), get, set)
	if env["COURSIER_CACHE"] != mine {
		t.Fatalf("env %v", env)
	}
	if err := os.MkdirAll(filepath.Join(mine, "http", "127.0.0.1%3A2"), 0o755); err != nil {
		t.Fatal(err)
	}
	done()
	if _, err := os.Stat(filepath.Join(mine, "http", "127.0.0.1%3A2")); err != nil {
		t.Error("pruned the developer's cache")
	}
}

// Only JVMUP_INTEGRATION=1 off CI changes anything.
func TestUseOnlyForLocalIntegrationRuns(t *testing.T) {
	t.Setenv("COURSIER_CACHE", "")
	t.Setenv("SBT_OPTS", "")
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	for _, v := range []string{"", "0", "true"} {
		t.Setenv("JVMUP_INTEGRATION", v)
		Use()()
		if os.Getenv("COURSIER_CACHE") != "" {
			t.Errorf("JVMUP_INTEGRATION=%q set COURSIER_CACHE", v)
		}
	}
	base := t.TempDir()
	userCacheDir = func() (string, error) { return base, nil }
	defer func() { userCacheDir = os.UserCacheDir }()
	t.Setenv("JVMUP_INTEGRATION", "1")
	t.Setenv("CI", "true")
	Use()()
	if os.Getenv("COURSIER_CACHE") != "" {
		t.Error("CI set COURSIER_CACHE")
	}
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	t.Setenv("COURSIER_CACHE", "")
	Use()()
	if os.Getenv("COURSIER_CACHE") != filepath.Join(base, "jvmup-integration-tests", "coursier", "cache") {
		t.Errorf("COURSIER_CACHE %q", os.Getenv("COURSIER_CACHE"))
	}
}

func TestTestHost(t *testing.T) {
	for name, want := range map[string]bool{
		"127.0.0.1%3A18322": true, "u%40127.0.0.1%3A18323": true, "u%25C3%25A9%3Ap%40localhost%3A1": true,
		"%5B%3A%3A1%5D%3A8443": true, "repo.example": true, "marker.example.invalid": true, "repo.example.test": true,
		"localhost": false, "127.0.0.1": false, "repo1.maven.org": false, "localhost.corp.net": false, "example.com": false,
	} {
		if got := testHost(name); got != want {
			t.Errorf("testHost(%q) = %v", name, got)
		}
	}
	if listening("repo.example") || listening("127.0.0.1") {
		t.Error("listening without a loopback port")
	}
}

// Nothing is pruned while another test process holds the cache, nor through
// a link to a cache of the developer's.
func TestPruneOnlyAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file locks: never pruned")
	}
	root := t.TempDir()
	entry := filepath.Join(root, "coursier", "cache", "http", "127.0.0.1%3A1")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	other, err := lock(filepath.Join(root, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := shared(other); err != nil {
		t.Fatal(err)
	}
	get, set := fakeEnv(map[string]string{})
	done := use(root, get, set)
	done()
	if _, err := os.Stat(entry); err != nil {
		t.Fatal("pruned while another process used the cache")
	}
	other.Close()
	get, set = fakeEnv(map[string]string{})
	use(root, get, set)()
	if _, err := os.Stat(entry); err == nil {
		t.Fatal("kept the entry when alone")
	}

	mine := t.TempDir()
	if err := os.MkdirAll(filepath.Join(mine, "127.0.0.1%3A2"), 0o755); err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "coursier", "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mine, filepath.Join(root, "coursier", "cache", "http")); err != nil {
		t.Fatal(err)
	}
	get, set = fakeEnv(map[string]string{})
	use(root, get, set)()
	if _, err := os.Stat(filepath.Join(mine, "127.0.0.1%3A2")); err != nil {
		t.Fatal("pruned through a link")
	}
	linkedRoot := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, linkedRoot); err != nil {
		t.Fatal(err)
	}
	if !linked(linkedRoot, filepath.Join(linkedRoot, "coursier", "cache", "https")) {
		t.Error("a linked root is not refused")
	}
}

// The sbt script splits SBT_OPTS at spaces: a cache path with one is not put
// there.
func TestUseSpaceInPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "with space")
	env := map[string]string{}
	get, set := fakeEnv(env)
	use(root, get, set)()
	if _, ok := env["SBT_OPTS"]; ok || env["COURSIER_CACHE"] != filepath.Join(root, "coursier", "cache") {
		t.Fatalf("env %v", env)
	}
}
