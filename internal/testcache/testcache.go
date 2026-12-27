// Package testcache gives the coursier-based build tools of a local
// integration run (sbt, Mill, scala-cli) a cache of the tests' own, so the
// tests never write to the developer's coursier cache, runs Gradle without a
// daemon, so none is left running (#47), and has Mill's daemons stop
// themselves after a minute without a client, so one whose test never
// stopped it does not keep running (#55), and gives Maven a user home and
// local repository of the process's own, so the tests never write to the
// developer's ~/.m2 (#141). RemoveAtExit removes what a test process
// leaves when a go test -timeout panic or a signal skips its cleanups
// (#60).
//
// Integration tests run those tools against local test servers. Left to
// their defaults, the tools would cache the servers' responses in the
// developer's cache (http/127.0.0.1%3A<port>, also with the test user in
// front); the JVM takes user.home from the system user, so pointing $HOME
// elsewhere does not move them. Use sets COURSIER_CACHE (and sbt's
// -Dsbt.coursier.home in SBT_OPTS) to
// <user cache dir>/jvmup-integration-tests/coursier instead. Public
// dependencies are downloaded there once and kept for later runs (the first
// run is slow); delete the folder to reclaim the space.
//
// Only that folder is ever pruned, and only while no other test process uses
// it: every test process holds a file lock on it, shared, and prunes under
// the exclusive lock. Without file locks (Windows) it is never pruned. When
// the folder cannot be locked, has a space in its path (the sbt script would
// split the pin) or is reached through a link or junction (which could lead
// into a cache of the developer's), the process uses a private cache in the
// temp folder instead and removes it at the end, or, when a go test -timeout
// panic or a signal ends the process before that, a child process removes it
// once the process has ended (RemoveAtExit); when that cache cannot be made
// either, Use fails and the integration tests do not run. JVM options of the
// developer's that choose another cache are left out of the test process's
// environment. A COURSIER_CACHE the developer set is
// used as it is and never pruned. Nothing happens unless JVMUP_INTEGRATION=1,
// the setting that runs the integration tests, or on CI, which sets up its
// own caches.
package testcache

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// userCacheDir is os.UserCacheDir; tests replace it.
var userCacheDir = os.UserCacheDir

// removeAtExit is RemoveAtExit; tests replace it.
var removeAtExit = RemoveAtExit

// tempBases are the folders a private cache may go in, in order.
var tempBases = func() []string {
	bases := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		bases = append(bases, "/tmp")
	}
	return bases
}

// cacheProperties are the JVM properties that choose a cache the tests pin:
// coursier's, the Maven local repository sbt may use, and sbt's boot, Ivy
// and global folders.
var cacheProperties = []string{"-Dsbt.coursier.home=", "-Dcoursier.cache=", "-Dcoursier.archive.cache=", "-Dmaven.repo.local=",
	"-Dsbt.boot.directory=", "-Dsbt.ivy.home=", "-Dsbt.global.base="}

// sbtFolders are the folders of the tests' coursier home that pinSbt gives
// sbt: its boot folder (the launcher's sbt and Scala, and sbt.boot.lock),
// its Ivy home (.sbt.ivy.lock, the local repository, Ivy's cache) and its
// global base (global settings and plugins), by default ~/.sbt/boot,
// ~/.ivy2 and ~/.sbt/1.0 (sbt 2: ~/.config/sbt/2) under the JVM's
// user.home (#155).
var sbtFolders = []struct{ property, dir string }{
	{"sbt.boot.directory", "sbt-boot"}, {"sbt.ivy.home", "ivy2"}, {"sbt.global.base", "sbt-global"},
}

// daemonProperties start a Gradle daemon, which outlives the tests.
var daemonProperties = []string{"-Dorg.gradle.daemon="}

// millDaemonProperties choose how long an idle Mill daemon runs, over
// MILL_SERVER_TIMEOUT_MILLIS (_JAVA_OPTIONS comes after the launcher's
// -Dmill.server_timeout).
var millDaemonProperties = []string{"-Dmill.server_timeout="}

// millIdleTimeout is the MILL_SERVER_TIMEOUT_MILLIS of the tests' Mill
// daemons: longer than the gap between two of jvmup's Mill runs in one
// export (a daemon that stopped in it is started again, only slower).
const millIdleTimeout = "60000"

// javaOptions are the environment variables the JVM tools take options from:
// the sbt launcher passes JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS after
// SBT_OPTS, HotSpot applies _JAVA_OPTIONS after the command line, and Mill,
// scala-cli and Gradle's scripts read them too.
var javaOptions = []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "JAVA_OPTS"}

// TempRoot points the temporary folder (TMPDIR, TMP and TEMP, which
// Windows reads, and GOTMPDIR, which t.TempDir reads first) at a new
// folder in it that holds an empty file for each of
// names, and returns a function that removes that folder. Code that looks
// for a file in the folders above its own, as Bazelisk does for
// .bazelversion and .bazeliskrc, then finds the empty file before one of
// the developer's above the temporary folder, such as a .bazeliskrc in the
// Windows user profile (#69). Call it in TestMain, before Run.
func TempRoot(names ...string) (done func(), err error) {
	root, err := os.MkdirTemp("", "jvmup-test-")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o644); err != nil {
			os.RemoveAll(root)
			return nil, err
		}
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} {
		os.Setenv(name, root)
	}
	return func() { os.RemoveAll(root) }, nil
}

// Use points the coursier-based tools at the tests' own cache and returns a
// function to call when the package's tests have run. Call it in TestMain,
// and stop when it returns an error: then no cache of the tests' own can be
// set up, and the tools would write to the developer's.
func Use() (done func(), err error) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		return func() {}, nil
	}
	// Without a user cache folder, a private cache (choose).
	root := ""
	if base, err := userCacheDir(); err == nil {
		root = filepath.Join(base, "jvmup-integration-tests")
	}
	release, err := use(root, runtime.GOOS, os.Getenv, os.Setenv, exec.LookPath)
	if err != nil {
		return nil, err
	}
	return func() {
		release()
		StopAtExit()
	}, nil
}

func use(root, goos string, getenv func(string) string, setenv func(string, string) error, lookPath func(string) (string, error)) (func(), error) {
	// Gradle leaves a daemon running in the developer's Gradle home after
	// each build; the tests' builds run without one, whatever the cache.
	strip(daemonProperties, getenv, setenv)
	setenv("GRADLE_OPTS", strings.TrimSpace(withoutProperties(getenv("GRADLE_OPTS"), daemonProperties)+" -Dorg.gradle.daemon=false"))
	// A Mill daemon stops itself once no client has used it for this long.
	// The tests stop theirs in a cleanup and before the go test deadline
	// (extracttest.RealMill); this bounds how long a daemon outlives a run
	// stopped some other way, such as by a signal (#55).
	strip(millDaemonProperties, getenv, setenv)
	setenv("MILL_SERVER_TIMEOUT_MILLIS", millIdleTimeout)
	// An argument file may choose another cache, and it is not ours to edit.
	if slices.ContainsFunc(jvmArgs(getenv("JDK_JAVA_OPTIONS")), func(arg string) bool { return strings.HasPrefix(unquote(arg), "@") }) {
		return nil, fmt.Errorf("testcache: JDK_JAVA_OPTIONS reads an argument file, which may choose another cache: unset it for integration tests")
	}
	// Maven gets a home of this process's own, downloaded afresh each run
	// as on CI: the test servers' artifacts it keeps by coordinate would
	// otherwise answer later runs.
	mavenDir, releaseMaven, ok := private("jvmup-maven-")
	if !ok {
		return nil, fmt.Errorf("testcache: no folder for Maven's user home could be made in %s: set TMPDIR to a folder without a space", strings.Join(tempBases(), " or "))
	}
	pinMaven(mavenDir, getenv, setenv)
	home, release, err := choose(root)
	if err != nil {
		releaseMaven()
		return nil, err
	}
	setenv("COURSIER_CACHE", filepath.Join(home, "cache"))
	// Archives (the JDKs the Mill and scala-cli launchers fetch) are unpacked
	// next to the cache they were downloaded to: with the default archive
	// folder, a fresh download unpacks again over a JDK that running daemons
	// hold open, which Windows refuses.
	setenv("COURSIER_ARCHIVE_CACHE", filepath.Join(home, "arc"))
	strip(cacheProperties, getenv, setenv)
	pinSbt(home, goos, getenv, setenv, lookPath)
	return func() {
		release()
		releaseMaven()
	}, nil
}

// EnvWithoutProperties drops the properties named (each "-Dname=") from the
// developer's JVM option variables, and returns the variables it changed
// with their new values, for a test that sets those properties itself:
// _JAVA_OPTIONS, for one, would override them.
func EnvWithoutProperties(properties ...string) map[string]string {
	changed := map[string]string{}
	for _, name := range javaOptions {
		if opts := os.Getenv(name); opts != "" {
			if kept := withoutProperties(opts, properties); kept != opts {
				changed[name] = kept
			}
		}
	}
	return changed
}

// WithoutPropertiesIn drops the properties named (each "-Dname=") from
// the JVM options opts, each whole argument as HotSpot reads it (quotes
// group, and do not hide a name: -D"name"=v), for a variable
// WithoutProperties does not cover, such as GRADLE_OPTS.
func WithoutPropertiesIn(opts string, properties ...string) string {
	return withoutProperties(opts, properties)
}

// strip drops properties from the developer's JVM options.
func strip(properties []string, getenv func(string) string, setenv func(string, string) error) {
	for _, name := range javaOptions {
		if opts := getenv(name); opts != "" {
			if kept := withoutProperties(opts, properties); kept != opts {
				setenv(name, kept)
			}
		}
	}
}

// withoutProperties drops properties from JVM options, each whole argument
// as HotSpot reads it (quotes group, as in "-Da=b c"), and keeps the other
// arguments as written; with none to drop, opts is returned unchanged.
func withoutProperties(opts string, properties []string) string {
	var kept []string
	dropped := false
	for _, arg := range jvmArgs(opts) {
		value := unquote(arg)
		if slices.ContainsFunc(properties, func(p string) bool { return strings.HasPrefix(value, p) }) {
			dropped = true
			continue
		}
		kept = append(kept, arg)
	}
	if !dropped {
		return opts
	}
	return strings.Join(kept, " ")
}

// unquote returns a JVM argument without its quotes, as the JVM reads it.
func unquote(arg string) string { return strings.NewReplacer(`"`, "", "'", "").Replace(arg) }

// jvmArgs splits JVM options from the environment as HotSpot does: at
// whitespace outside single or double quotes. Each argument is returned as
// written, quotes included.
func jvmArgs(opts string) []string {
	var args []string
	start, quote := -1, rune(0)
	for i, r := range opts {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
			if start < 0 {
				start = i
			}
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if start >= 0 {
				args = append(args, opts[start:i])
				start = -1
			}
		case start < 0:
			start = i
		}
	}
	if start >= 0 {
		args = append(args, opts[start:])
	}
	return args
}

// choose returns the coursier home folder this process uses (its cache is
// home/cache), locked before anything points at it, and the function that
// releases it.
func choose(root string) (home string, release func(), err error) {
	home = filepath.Join(root, "coursier")
	cache := filepath.Join(home, "cache")
	if root != "" && !strings.ContainsAny(root, " \t") && os.MkdirAll(root, 0o755) == nil &&
		!linked(root, filepath.Join(cache, "http")) && !linked(root, filepath.Join(cache, "https")) && !linked(root, filepath.Join(home, "m2")) &&
		!slices.ContainsFunc(sbtFolders, func(f struct{ property, dir string }) bool { return linked(root, filepath.Join(home, f.dir)) }) {
		if f, err := lock(filepath.Join(root, "lock")); err == nil {
			// Entries of an earlier run that was killed: the next run's
			// servers may get the same ports.
			if tryExclusive(f) {
				prune(root, cache)
			}
			if shared(f) == nil {
				return home, func() {
					if tryExclusive(f) {
						prune(root, cache)
					}
					unlock(f)
				}, nil
			}
			unlock(f)
		}
	}
	// A private cache, in a folder whose path the sbt script passes whole.
	if dir, release, ok := private("jvmup-coursier-"); ok {
		return dir, release, nil
	}
	return "", nil, fmt.Errorf("testcache: the shared cache %q cannot be used (no user cache folder, a link, a space in its path, or no lock) and no private cache could be made in %s: set TMPDIR to a folder without a space", root, strings.Join(tempBases(), " or "))
}

// private makes a folder of this process's own, named prefix and more, in
// the first of tempBases without a space in its path, which the sbt and mvn
// scripts pass whole, and returns the function that removes it; it is
// removed also when a go test -timeout panic or a signal skips that (#60).
func private(prefix string) (dir string, release func(), ok bool) {
	for _, base := range tempBases() {
		if strings.ContainsAny(base, " \t") {
			continue
		}
		if dir, err := os.MkdirTemp(base, prefix); err == nil {
			if err := removeAtExit(dir, "."); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			return dir, func() { os.RemoveAll(dir) }, true
		}
	}
	return "", nil, false
}

// mavenProperties are the JVM properties that choose Maven's user home,
// where it reads settings.xml and keeps its local repository, and the local
// repository itself.
var mavenProperties = []string{"-Duser.home=", "-Dmaven.repo.local="}

// pinMaven gives Maven, wherever it runs from (mvn, ./mvnw and the Maven
// jvmup starts), a user home of the tests' own, dir: the JVM takes
// user.home from the system user, so pointing $HOME elsewhere does not move
// ~/.m2, and Maven would refresh the metadata files of the developer's
// local repository (#141). MAVEN_OPTS names it and the local repository
// in it (a -D option of the build's .mvn/maven.config still wins),
// MAVEN_USER_HOME the folder ./mvnw downloads Maven to. Those options go
// from _JAVA_OPTIONS, which HotSpot applies after the command line, and
// from MAVEN_ARGS, which Maven 3.9 and later reads after MAVEN_OPTS; and
// MAVEN_SKIP_RC keeps the developer's ~/.mavenrc and the system mavenrc
// files from setting them again (a test that reads an rc file unsets it).
func pinMaven(dir string, getenv func(string) string, setenv func(string, string) error) {
	for _, name := range []string{"_JAVA_OPTIONS", "MAVEN_ARGS"} {
		if opts := getenv(name); opts != "" {
			if kept := withoutProperties(opts, mavenProperties); kept != opts {
				setenv(name, kept)
			}
		}
	}
	if getenv("MAVEN_SKIP_RC") == "" {
		setenv("MAVEN_SKIP_RC", "1")
	}
	m2 := filepath.Join(dir, ".m2")
	opts := withoutProperties(getenv("MAVEN_OPTS"), mavenProperties)
	setenv("MAVEN_OPTS", strings.TrimSpace(opts+" -Duser.home="+dir+" -Dmaven.repo.local="+filepath.Join(m2, "repository")))
	setenv("MAVEN_USER_HOME", m2)
}

// pinSbt puts -Dsbt.coursier.home, -Dcoursier.cache and -Dmaven.repo.local
// in SBT_OPTS, and sbt's boot, Ivy and global folders (sbtFolders), so that
// sbt touches nothing in the developer's ~/.sbt and ~/.ivy2: sbt
// takes them over COURSIER_CACHE, also from an SBT_ETC_FILE or sbtopts file,
// and SBT_OPTS over those (sbt 1.11 and 2.1). On Windows, sbt.bat reads
// conf/sbtconfig.txt of SBT_HOME, else of its own folder, (proxies, say) only
// when SBT_OPTS is not set, so that file's options go in front, as sbt.bat
// would read them (one or more a line, # lines skipped). home has no space
// (choose).
func pinSbt(home, goos string, getenv func(string) string, setenv func(string, string) error, lookPath func(string) (string, error)) {
	opts := withoutProperties(getenv("SBT_OPTS"), cacheProperties)
	if getenv("SBT_OPTS") == "" && goos == "windows" {
		sbtHome := getenv("SBT_HOME")
		if sbtHome == "" {
			if bin, err := lookPath("sbt.bat"); err == nil {
				sbtHome = filepath.Dir(filepath.Dir(bin))
			}
		}
		if sbtHome != "" {
			opts = sbtConfig(filepath.Join(sbtHome, "conf", "sbtconfig.txt"))
		}
	}
	// sbt's mavenLocal resolver, where a build adds one, reads
	// maven.repo.local.
	pins := " -Dsbt.coursier.home=" + home + " -Dcoursier.cache=" + filepath.Join(home, "cache") + " -Dmaven.repo.local=" + filepath.Join(home, "m2")
	for _, f := range sbtFolders {
		pins += " -D" + f.property + "=" + filepath.Join(home, f.dir)
	}
	setenv("SBT_OPTS", strings.TrimSpace(opts+pins))
}

// sbtConfig returns the options of an sbtconfig.txt file, joined as sbt.bat
// joins them.
func sbtConfig(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var opts []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			opts = append(opts, line)
		}
	}
	return strings.Join(opts, " ")
}

// prune removes the test servers' entries from the tests' own coursier cache
// once nothing listens on their port: test packages run in parallel, and a
// server that still listens belongs to a package that has not finished.
//
// A folder on the way that is a link is not followed: a developer who links
// the tests' cache to a cache of their own gets nothing removed from it.
func prune(root, cache string) {
	for _, scheme := range []string{"http", "https"} {
		if linked(root, filepath.Join(cache, scheme)) {
			continue
		}
		des, _ := os.ReadDir(filepath.Join(cache, scheme))
		for _, de := range des {
			if testHost(de.Name()) && !listening(de.Name()) {
				os.RemoveAll(filepath.Join(cache, scheme, de.Name()))
			}
		}
	}
}

// linked reports whether dir, or a folder between root and dir, is not a
// plain folder (or cannot be checked).
func linked(root, dir string) bool {
	for d := dir; ; d = filepath.Dir(d) {
		fi, err := os.Lstat(d)
		// A link, a junction (Windows: not a folder) or anything else.
		if err != nil && !os.IsNotExist(err) || err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
			return true
		}
		if d == root || d == filepath.Dir(d) {
			return false
		}
	}
}

// testHost reports whether a coursier cache folder name (host, %3A port,
// optionally user%40 in front) names a test server: a loopback host with a
// port, or a host under a name reserved for tests and examples (RFC 2606).
func testHost(name string) bool {
	host, port := hostPort(name)
	if port != "" && loopback(host) {
		return true
	}
	for _, tld := range []string{".example", ".invalid", ".test"} {
		if strings.HasSuffix(host, tld) {
			return true
		}
	}
	return false
}

func loopback(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "%5B%3A%3A1%5D"
}

// hostPort splits a coursier cache folder name into host and port.
func hostPort(name string) (host, port string) {
	if i := strings.LastIndex(name, "%40"); i >= 0 {
		name = name[i+len("%40"):]
	}
	if strings.HasPrefix(name, "%5B") {
		if i := strings.Index(name, "%5D"); i >= 0 {
			return name[:i+len("%5D")], strings.TrimPrefix(name[i+len("%5D"):], "%3A")
		}
	}
	host, port, _ = strings.Cut(name, "%3A")
	return host, port
}

// listening reports whether a server still answers on the loopback port a
// cache folder names.
func listening(name string) bool {
	host, port := hostPort(name)
	if port == "" || !loopback(host) {
		return false
	}
	addr := "127.0.0.1"
	if host == "%5B%3A%3A1%5D" {
		addr = "::1"
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort(addr, port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Run runs a package's tests with the tests' own cache (Use) and returns the
// exit code: 1 without running them when that cache cannot be set up.
func Run(m interface{ Run() int }) int {
	done, err := Use()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	code := m.Run()
	done()
	return code
}
