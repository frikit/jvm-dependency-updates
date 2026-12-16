package testcache

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fakeEnv(env map[string]string) (func(string) string, func(string, string) error) {
	return func(k string) string { return env[k] },
		func(k, v string) error { env[k] = v; return nil }
}

func noSbt(string) (string, error) { return "", errors.New("no sbt") }

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// The tools get the tests' own cache, sbt pinned to it too; the test
// servers' entries there are pruned, at the start (a killed run's) and at
// the end, where file locks exist.
func TestUse(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "coursier")
	cache := filepath.Join(home, "cache")
	stale := filepath.Join(cache, "http", "127.0.0.1%3A1")
	mkdirs(t, stale)
	env := map[string]string{"SBT_OPTS": "-Xmx1g"}
	get, set := fakeEnv(env)
	done := use(root, runtime.GOOS, get, set, noSbt)
	if env["COURSIER_CACHE"] != cache || env["SBT_OPTS"] != "-Xmx1g -Dsbt.coursier.home="+home {
		t.Fatalf("env %v", env)
	}
	prunes := runtime.GOOS != "windows"
	if exists(stale) == prunes {
		t.Errorf("killed run's entry: kept %v on %s", exists(stale), runtime.GOOS)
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
		mkdirs(t, filepath.Join(cache, filepath.FromSlash(p), "a"))
	}
	done()
	for _, p := range keep {
		if !exists(filepath.Join(cache, filepath.FromSlash(p))) {
			t.Errorf("removed %s", p)
		}
	}
	for _, p := range gone {
		if exists(filepath.Join(cache, filepath.FromSlash(p))) == prunes {
			t.Errorf("%s: kept %v on %s", p, !prunes, runtime.GOOS)
		}
	}
}

// A cache the developer chose is used as it is and never pruned.
func TestUseKeepsTheDevelopersChoice(t *testing.T) {
	mine := t.TempDir()
	env := map[string]string{"COURSIER_CACHE": mine}
	get, set := fakeEnv(env)
	mkdirs(t, filepath.Join(mine, "http", "127.0.0.1%3A2"))
	use(t.TempDir(), runtime.GOOS, get, set, noSbt)()
	if env["COURSIER_CACHE"] != mine || env["SBT_OPTS"] != "" || !exists(filepath.Join(mine, "http", "127.0.0.1%3A2")) {
		t.Fatalf("env %v", env)
	}
}

// Only JVMUP_INTEGRATION=1 off CI changes anything.
func TestUseOnlyForLocalIntegrationRuns(t *testing.T) {
	base := t.TempDir()
	userCacheDir = func() (string, error) { return base, nil }
	defer func() { userCacheDir = os.UserCacheDir }()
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
	t.Setenv("JVMUP_INTEGRATION", "1")
	t.Setenv("CI", "true")
	Use()()
	if os.Getenv("COURSIER_CACHE") != "" {
		t.Error("CI set COURSIER_CACHE")
	}
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	Use()()
	if os.Getenv("COURSIER_CACHE") != filepath.Join(base, "jvmup-integration-tests", "coursier", "cache") {
		t.Errorf("COURSIER_CACHE %q", os.Getenv("COURSIER_CACHE"))
	}
}

// A process uses a private cache, removed at the end, when the shared one is
// reached through a link, has a space in its path or cannot be locked.
func TestPrivateCache(t *testing.T) {
	mine := t.TempDir()
	mkdirs(t, filepath.Join(mine, "127.0.0.1%3A2"))
	linkedRoot := t.TempDir()
	mkdirs(t, filepath.Join(linkedRoot, "coursier", "cache"))
	if err := os.Symlink(mine, filepath.Join(linkedRoot, "coursier", "cache", "http")); err != nil {
		t.Skip("no symbolic links:", err)
	}
	unlockable := t.TempDir()
	mkdirs(t, filepath.Join(unlockable, "lock"))
	for name, root := range map[string]string{
		"link":   linkedRoot,
		"space":  filepath.Join(t.TempDir(), "with space"),
		"locked": unlockable,
	} {
		if name == "locked" && runtime.GOOS == "windows" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			env := map[string]string{}
			get, set := fakeEnv(env)
			done := use(root, runtime.GOOS, get, set, noSbt)
			cache := env["COURSIER_CACHE"]
			if strings.HasPrefix(cache, root) || !strings.HasPrefix(env["SBT_OPTS"], "-Dsbt.coursier.home=") {
				t.Fatalf("env %v", env)
			}
			done()
			if exists(filepath.Dir(cache)) {
				t.Error("kept the private cache")
			}
			if !exists(filepath.Join(mine, "127.0.0.1%3A2")) {
				t.Error("pruned through a link")
			}
		})
	}
}

// Nothing is pruned while another test process holds the cache.
func TestPruneOnlyAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file locks: never pruned")
	}
	root := t.TempDir()
	entry := filepath.Join(root, "coursier", "cache", "http", "127.0.0.1%3A1")
	mkdirs(t, entry)
	other, err := lock(filepath.Join(root, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := shared(other); err != nil {
		t.Fatal(err)
	}
	get, set := fakeEnv(map[string]string{})
	use(root, runtime.GOOS, get, set, noSbt)()
	if !exists(entry) {
		t.Fatal("pruned while another process used the cache")
	}
	unlock(other)
	get, set = fakeEnv(map[string]string{})
	use(root, runtime.GOOS, get, set, noSbt)()
	if exists(entry) {
		t.Fatal("kept the entry when alone")
	}
}

// sbt.bat reads conf/sbtconfig.txt only when SBT_OPTS is not set: its
// options go in front of the pin.
func TestPinSbtWindows(t *testing.T) {
	sbtHome := t.TempDir()
	mkdirs(t, filepath.Join(sbtHome, "bin"), filepath.Join(sbtHome, "conf"))
	if err := os.WriteFile(filepath.Join(sbtHome, "conf", "sbtconfig.txt"), []byte("# proxy\r\n-Dhttp.proxyHost=p.example\r\n\r\n-Xmx1g -Xss4m\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	look := func(name string) (string, error) { return filepath.Join(sbtHome, "bin", name), nil }
	for _, tc := range []struct{ goos, opts, want string }{
		{"windows", "", "-Dhttp.proxyHost=p.example -Xmx1g -Xss4m -Dsbt.coursier.home=/h"},
		{"windows", "-Dx=1", "-Dx=1 -Dsbt.coursier.home=/h"},
		{"linux", "", "-Dsbt.coursier.home=/h"},
	} {
		env := map[string]string{"SBT_OPTS": tc.opts}
		get, set := fakeEnv(env)
		pinSbt("/h", tc.goos, get, set, look)
		if env["SBT_OPTS"] != tc.want {
			t.Errorf("%s %q: SBT_OPTS %q, want %q", tc.goos, tc.opts, env["SBT_OPTS"], tc.want)
		}
	}
	env := map[string]string{}
	get, set := fakeEnv(env)
	pinSbt("/with space", "linux", get, set, look)
	if _, ok := env["SBT_OPTS"]; ok {
		t.Error("pinned a path with a space")
	}
	if sbtConfig(filepath.Join(sbtHome, "missing")) != "" {
		t.Error("options from a missing file")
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
