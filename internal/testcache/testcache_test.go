package testcache

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func fakeEnv(env map[string]string) (func(string) string, func(string, string) error) {
	return func(k string) string { return env[k] },
		func(k, v string) error { env[k] = v; return nil }
}

// ok returns use's done function; a test that expects an error calls use
// itself.
func ok(done func(), err error) func() {
	if err != nil {
		panic(err)
	}
	return done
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

// plainDir is a temp folder with no space in its path, as the shared cache
// needs; a TMPDIR with a space falls back to /tmp.
func plainDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if !strings.ContainsAny(dir, " \t") {
		return dir
	}
	if runtime.GOOS == "windows" {
		t.Skip("temp folder has a space")
	}
	dir, err := os.MkdirTemp("/tmp", "testcache-")
	if err != nil {
		t.Skip("no space-free temp folder:", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// The tools get the tests' own cache, sbt pinned to it too; the test
// servers' entries there are pruned, at the start (a killed run's) and at
// the end, where file locks exist.
func TestUse(t *testing.T) {
	root := plainDir(t)
	home := filepath.Join(root, "coursier")
	cache := filepath.Join(home, "cache")
	stale := filepath.Join(cache, "http", "127.0.0.1%3A1")
	mkdirs(t, stale)
	env := map[string]string{"SBT_OPTS": "-Xmx1g"}
	get, set := fakeEnv(env)
	done := ok(use(root, runtime.GOOS, get, set, noSbt))
	if env["COURSIER_ARCHIVE_CACHE"] != filepath.Join(home, "arc") {
		t.Errorf("COURSIER_ARCHIVE_CACHE %q", env["COURSIER_ARCHIVE_CACHE"])
	}
	sbtPins := " -Dsbt.boot.directory=" + filepath.Join(home, "sbt-boot") + " -Dsbt.ivy.home=" + filepath.Join(home, "ivy2") + " -Dsbt.global.base=" + filepath.Join(home, "sbt-global")
	if env["COURSIER_CACHE"] != cache || env["SBT_OPTS"] != "-Xmx1g -Dsbt.coursier.home="+home+" -Dcoursier.cache="+cache+" -Dmaven.repo.local="+filepath.Join(home, "m2")+sbtPins ||
		env["GRADLE_OPTS"] != "-Dorg.gradle.daemon=false" || env["MILL_SERVER_TIMEOUT_MILLIS"] != "60000" {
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

// Maven gets a user home and local repository of the process's own, in
// MAVEN_OPTS over the developer's, and ./mvnw a MAVEN_USER_HOME there; the
// folder is removed at the end (#141).
func TestUsePinsMaven(t *testing.T) {
	root := plainDir(t)
	env := map[string]string{"MAVEN_OPTS": `-Xmx1g -Duser.home=/home/dev "-Dmaven.repo.local=/home/dev/repo"`, "MAVEN_USER_HOME": "/home/dev/.m2",
		"_JAVA_OPTIONS": "-Xss2m -Duser.home=/home/dev", "MAVEN_ARGS": "-B -Dmaven.repo.local=/home/dev/.m2/repository -Dx=1"}
	get, set := fakeEnv(env)
	done := ok(use(root, runtime.GOOS, get, set, noSbt))
	m2 := env["MAVEN_USER_HOME"]
	dir := filepath.Dir(m2)
	if filepath.Base(m2) != ".m2" || !strings.HasPrefix(filepath.Base(dir), "jvmup-maven-") || !exists(dir) ||
		env["MAVEN_OPTS"] != "-Xmx1g -Duser.home="+dir+" -Dmaven.repo.local="+filepath.Join(m2, "repository") {
		t.Fatalf("env %v", env)
	}
	// _JAVA_OPTIONS and MAVEN_ARGS would win over MAVEN_OPTS, ~/.mavenrc
	// would set them again.
	if env["_JAVA_OPTIONS"] != "-Xss2m" || env["MAVEN_ARGS"] != "-B -Dx=1" || env["MAVEN_SKIP_RC"] != "1" {
		t.Errorf("env %v", env)
	}
	done()
	if exists(dir) {
		t.Errorf("%s left behind", dir)
	}
}

// A cache the developer chose is used as it is and never pruned.
func TestUseReplacesTheDevelopersCache(t *testing.T) {
	mine := filepath.Join(t.TempDir(), "my cache")
	root := plainDir(t)
	env := map[string]string{"COURSIER_CACHE": mine, "_JAVA_OPTIONS": `-Dorg.gradle.daemon=true "-Dcoursier.cache=` + mine + `" -Dmill.server_timeout=86400000`,
		"JAVA_OPTS": "-Xmx1g -Dmill.server_timeout=86400000", "MILL_SERVER_TIMEOUT_MILLIS": "86400000"}
	get, set := fakeEnv(env)
	mkdirs(t, filepath.Join(mine, "http", "127.0.0.1%3A2"))
	done := ok(use(root, runtime.GOOS, get, set, noSbt))
	if env["COURSIER_CACHE"] != filepath.Join(root, "coursier", "cache") || env["_JAVA_OPTIONS"] != "" {
		t.Errorf("env %v", env)
	}
	if env["GRADLE_OPTS"] != "-Dorg.gradle.daemon=false" {
		t.Errorf("GRADLE_OPTS %q", env["GRADLE_OPTS"])
	}
	// A daemon of the developer's idle time would outlive a run whose
	// cleanups were skipped.
	if env["MILL_SERVER_TIMEOUT_MILLIS"] != "60000" || env["JAVA_OPTS"] != "-Xmx1g" {
		t.Errorf("MILL_SERVER_TIMEOUT_MILLIS %q, JAVA_OPTS %q", env["MILL_SERVER_TIMEOUT_MILLIS"], env["JAVA_OPTS"])
	}
	done()
	if !exists(filepath.Join(mine, "http", "127.0.0.1%3A2")) {
		t.Error("touched the developer's cache")
	}
}

// An argument file in JDK_JAVA_OPTIONS may choose another cache: the tests
// stop rather than edit it.
func TestUseStopsOnArgumentFile(t *testing.T) {
	for _, opts := range []string{"@java.options", "-Xmx1g '@my options'"} {
		env := map[string]string{"JDK_JAVA_OPTIONS": opts}
		get, set := fakeEnv(env)
		if _, err := use(plainDir(t), runtime.GOOS, get, set, noSbt); err == nil || !strings.Contains(err.Error(), "argument file") {
			t.Errorf("%q: %v", opts, err)
		}
		if env["COURSIER_CACHE"] != "" || env["SBT_OPTS"] != "" {
			t.Errorf("%q: env %v", opts, env)
		}
	}
}

// TempRoot makes the temporary folder a new one holding the empty files it
// is given, so that a search upwards from a test's folder ends there, and
// removes it at the end; it leaves nothing when a file cannot be made (#69).
func TestTempRoot(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, base)
	}
	// t.TempDir takes GOTMPDIR before the temporary folder.
	t.Setenv("GOTMPDIR", t.TempDir())
	done, err := TempRoot(".bazelversion", ".bazeliskrc")
	if err != nil {
		t.Fatal(err)
	}
	root := os.TempDir()
	if filepath.Dir(root) != base {
		t.Fatalf("temporary folder %q, not in %q", root, base)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		if os.Getenv(name) != root {
			t.Errorf("%s=%q", name, os.Getenv(name))
		}
	}
	for _, name := range []string{".bazelversion", ".bazeliskrc"} {
		if data, err := os.ReadFile(filepath.Join(root, name)); err != nil || len(data) != 0 {
			t.Errorf("%s: %q %v", name, data, err)
		}
	}
	done()
	if exists(root) {
		t.Error("kept the folder")
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, base)
	}
	if _, err := TempRoot("missing/file"); err == nil {
		t.Error("no error for a file that cannot be made")
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
}

// Only JVMUP_INTEGRATION=1 changes anything.
func TestUseOnlyForLocalIntegrationRuns(t *testing.T) {
	base := plainDir(t)
	userCacheDir = func() (string, error) { return base, nil }
	defer func() { userCacheDir = os.UserCacheDir }()
	t.Setenv("COURSIER_CACHE", "")
	t.Setenv("SBT_OPTS", "")
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	for _, v := range []string{"", "0", "true"} {
		t.Setenv("JVMUP_INTEGRATION", v)
		ok(Use())()
		if os.Getenv("COURSIER_CACHE") != "" {
			t.Errorf("JVMUP_INTEGRATION=%q set COURSIER_CACHE", v)
		}
	}
	// CI too: its runs are isolated like any other.
	t.Setenv("JVMUP_INTEGRATION", "1")
	t.Setenv("CI", "true")
	ok(Use())()
	if os.Getenv("COURSIER_CACHE") != filepath.Join(base, "jvmup-integration-tests", "coursier", "cache") {
		t.Errorf("COURSIER_CACHE %q", os.Getenv("COURSIER_CACHE"))
	}
}

// A process uses a private cache, removed at the end, when the shared one is
// reached through a link or junction, is not a folder, has a space in its
// path or cannot be locked, or when there is no user cache folder.
func TestPrivateCache(t *testing.T) {
	mine := t.TempDir()
	mkdirs(t, filepath.Join(mine, "127.0.0.1%3A2"))
	// The private cache goes in a folder without a space, as on a machine
	// whose temporary folder has none (TestUseFailsWithoutASafeCache).
	base := plainDir(t)
	saved := tempBases
	tempBases = func() []string { return []string{base} }
	defer func() { tempBases = saved }()
	// A go test -timeout panic skips done: the private cache goes once the
	// process has ended (TestPrivateCacheAfterTimeout).
	var registered []string
	removeAtExit = func(dir, pattern string) error {
		registered = append(registered, filepath.Join(dir, pattern))
		return nil
	}
	defer func() { removeAtExit = RemoveAtExit }()
	roots := map[string]func(t *testing.T) string{
		"m2 link": func(t *testing.T) string {
			root := plainDir(t)
			mkdirs(t, filepath.Join(root, "coursier"))
			if err := os.Symlink(mine, filepath.Join(root, "coursier", "m2")); err != nil {
				t.Skip("no symbolic links:", err)
			}
			return root
		},
		"Ivy home link": func(t *testing.T) string {
			root := plainDir(t)
			mkdirs(t, filepath.Join(root, "coursier"))
			if err := os.Symlink(mine, filepath.Join(root, "coursier", "ivy2")); err != nil {
				t.Skip("no symbolic links:", err)
			}
			return root
		},
		"link": func(t *testing.T) string {
			root := plainDir(t)
			mkdirs(t, filepath.Join(root, "coursier", "cache"))
			if err := os.Symlink(mine, filepath.Join(root, "coursier", "cache", "http")); err != nil {
				t.Skip("no symbolic links:", err)
			}
			return root
		},
		"junction": func(t *testing.T) string {
			if runtime.GOOS != "windows" {
				t.Skip("Windows")
			}
			root := plainDir(t)
			mkdirs(t, filepath.Join(root, "coursier", "cache"))
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "coursier", "cache", "http"), mine).CombinedOutput(); err != nil {
				t.Fatalf("mklink: %v\n%s", err, out)
			}
			return root
		},
		"not a folder": func(t *testing.T) string {
			root := plainDir(t)
			mkdirs(t, filepath.Join(root, "coursier"))
			if err := os.WriteFile(filepath.Join(root, "coursier", "cache"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return root
		},
		"space": func(t *testing.T) string { return filepath.Join(t.TempDir(), "with space") },
		"locked": func(t *testing.T) string {
			if runtime.GOOS == "windows" {
				t.Skip("no file locks")
			}
			root := plainDir(t)
			mkdirs(t, filepath.Join(root, "lock"))
			return root
		},
		"no user cache folder": func(*testing.T) string { return "" },
	}
	for name, makeRoot := range roots {
		t.Run(name, func(t *testing.T) {
			root := makeRoot(t)
			env := map[string]string{}
			get, set := fakeEnv(env)
			done := ok(use(root, runtime.GOOS, get, set, noSbt))
			cache := env["COURSIER_CACHE"]
			if root != "" && strings.HasPrefix(cache, root) || cache == "" || !strings.HasPrefix(env["SBT_OPTS"], "-Dsbt.coursier.home=") {
				t.Fatalf("env %v", env)
			}
			if len(registered) == 0 || registered[len(registered)-1] != filepath.Dir(cache) {
				t.Errorf("registered %q for removal at exit, want %q", registered, filepath.Dir(cache))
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
	root := plainDir(t)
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
	ok(use(root, runtime.GOOS, get, set, noSbt))()
	if !exists(entry) {
		t.Fatal("pruned while another process used the cache")
	}
	unlock(other)
	get, set = fakeEnv(map[string]string{})
	ok(use(root, runtime.GOOS, get, set, noSbt))()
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
	pin := " -Dsbt.coursier.home=/h -Dcoursier.cache=" + filepath.Join("/h", "cache") + " -Dmaven.repo.local=" + filepath.Join("/h", "m2") +
		" -Dsbt.boot.directory=" + filepath.Join("/h", "sbt-boot") + " -Dsbt.ivy.home=" + filepath.Join("/h", "ivy2") + " -Dsbt.global.base=" + filepath.Join("/h", "sbt-global")
	otherHome := t.TempDir()
	mkdirs(t, filepath.Join(otherHome, "conf"))
	if err := os.WriteFile(filepath.Join(otherHome, "conf", "sbtconfig.txt"), []byte("-Dfrom=sbt_home\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ goos, opts, sbtHome, want string }{
		{"windows", "", "", "-Dhttp.proxyHost=p.example -Xmx1g -Xss4m" + pin},
		{"windows", "", otherHome, "-Dfrom=sbt_home" + pin},
		{"windows", "-Dx=1", "", "-Dx=1" + pin},
		{"linux", "", "", pin[1:]},
		{"linux", "-Dsbt.coursier.home=/mine -Xmx1g", "", "-Xmx1g" + pin},
		// The developer's own boot, Ivy and global folders go (#155).
		{"linux", "-Dsbt.boot.directory=/mine/boot -Dsbt.ivy.home=/mine/ivy -Xmx1g -Dsbt.global.base=/mine/g", "", "-Xmx1g" + pin},
	} {
		env := map[string]string{"SBT_OPTS": tc.opts, "SBT_HOME": tc.sbtHome}
		get, set := fakeEnv(env)
		pinSbt("/h", tc.goos, get, set, look)
		if env["SBT_OPTS"] != tc.want {
			t.Errorf("%s %q: SBT_OPTS %q, want %q", tc.goos, tc.opts, env["SBT_OPTS"], tc.want)
		}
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

// JVM options of the developer's that choose another cache are left out,
// each whole argument as HotSpot reads it; the others stay as written.
func TestUseDropsCacheOptions(t *testing.T) {
	env := map[string]string{
		"JAVA_TOOL_OPTIONS": `-Dsbt.coursier.home="/tmp/My Cache" -Xmx1g`, "JDK_JAVA_OPTIONS": `"-Dcoursier.cache=/mine"`,
		"_JAVA_OPTIONS": "-Dcoursier.cache=/mine  -Da='x  y'", "JAVA_OPTS": "-Dhttp.proxyHost=p  -Xss4m",
	}
	get, set := fakeEnv(env)
	ok(use(plainDir(t), runtime.GOOS, get, set, noSbt))()
	if env["JAVA_TOOL_OPTIONS"] != "-Xmx1g" || env["JDK_JAVA_OPTIONS"] != "" || env["_JAVA_OPTIONS"] != "-Da='x  y'" ||
		env["JAVA_OPTS"] != "-Dhttp.proxyHost=p  -Xss4m" {
		t.Errorf("env %q", env)
	}
	if got := jvmArgs(" -Da=\"b c\"\t'-Dd=e f'x -g "); !slices.Equal(got, []string{`-Da="b c"`, `'-Dd=e f'x`, "-g"}) {
		t.Errorf("jvmArgs %q", got)
	}
}

// With no folder for a cache of the tests' own, Use fails: the tools would
// write to the developer's.
func TestUseFailsWithoutASafeCache(t *testing.T) {
	spaced := filepath.Join(t.TempDir(), "with space")
	mkdirs(t, spaced)
	saved := tempBases
	tempBases = func() []string { return []string{spaced} }
	defer func() { tempBases = saved }()
	env := map[string]string{}
	get, set := fakeEnv(env)
	if _, err := use(filepath.Join(spaced, "root"), runtime.GOOS, get, set, noSbt); err == nil || env["COURSIER_CACHE"] != "" {
		t.Errorf("err %v, env %v", err, env)
	}
}

type fakeM struct{ ran bool }

func (m *fakeM) Run() int { m.ran = true; return 3 }

func TestRun(t *testing.T) {
	t.Setenv("JVMUP_INTEGRATION", "")
	m := &fakeM{}
	if Run(m) != 3 || !m.ran {
		t.Error("did not run the tests")
	}
	base := filepath.Join(t.TempDir(), "with space")
	userCacheDir = func() (string, error) { return base, nil }
	saved := tempBases
	tempBases = func() []string { return []string{base} }
	defer func() {
		userCacheDir = os.UserCacheDir
		tempBases = saved
	}()
	t.Setenv("JVMUP_INTEGRATION", "1")
	t.Setenv("COURSIER_CACHE", "")
	t.Setenv("SBT_OPTS", "")
	t.Setenv("CI", "")
	os.Unsetenv("CI")
	m = &fakeM{}
	if Run(m) != 1 || m.ran {
		t.Error("ran the tests without a safe cache")
	}
}

func TestEnvWithoutProperties(t *testing.T) {
	t.Setenv("_JAVA_OPTIONS", "-Duser.home=/elsewhere -Xmx1g")
	t.Setenv("JAVA_TOOL_OPTIONS", "-Xss4m")
	t.Setenv("JDK_JAVA_OPTIONS", "")
	t.Setenv("JAVA_OPTS", "-Dsbt.ivy.home=/x")
	got := EnvWithoutProperties("-Duser.home=", "-Dsbt.ivy.home=")
	want := map[string]string{"_JAVA_OPTIONS": "-Xmx1g", "JAVA_OPTS": ""}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWithoutPropertiesIn(t *testing.T) {
	opts := `-Xmx1g -Dgradle.user.home="/tmp/My Cache" -D"gradle.user.home"=/mine '-Duser.home=/h' -Duser.homely=x -Dfoo=1`
	got := WithoutPropertiesIn(opts, "-Dgradle.user.home=", "-Duser.home=")
	if want := "-Xmx1g -Duser.homely=x -Dfoo=1"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := WithoutPropertiesIn("-Xmx1g", "-Duser.home="); got != "-Xmx1g" {
		t.Errorf("%q", got)
	}
}
