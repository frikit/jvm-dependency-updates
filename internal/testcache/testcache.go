// Package testcache gives the coursier-based build tools of a local
// integration run (sbt, Mill, scala-cli) a cache of the tests' own, so the
// tests never write to the developer's coursier cache, and runs Gradle
// without a daemon, so none is left running (#47).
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
// temp folder instead and removes it at the end; when that cannot be made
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

// tempBases are the folders a private cache may go in, in order.
var tempBases = func() []string {
	bases := []string{os.TempDir()}
	if runtime.GOOS != "windows" {
		bases = append(bases, "/tmp")
	}
	return bases
}

// cacheProperties are the JVM properties that choose a coursier cache.
var cacheProperties = []string{"-Dsbt.coursier.home=", "-Dcoursier.cache="}

// Use points the coursier-based tools at the tests' own cache and returns a
// function to call when the package's tests have run. Call it in TestMain,
// and stop when it returns an error: then no cache of the tests' own can be
// set up, and the tools would write to the developer's.
func Use() (done func(), err error) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" || os.Getenv("CI") != "" || os.Getenv("COURSIER_CACHE") != "" {
		return func() {}, nil
	}
	// Without a user cache folder, a private cache (choose).
	root := ""
	if base, err := userCacheDir(); err == nil {
		root = filepath.Join(base, "jvmup-integration-tests")
	}
	return use(root, runtime.GOOS, os.Getenv, os.Setenv, exec.LookPath)
}

func use(root, goos string, getenv func(string) string, setenv func(string, string) error, lookPath func(string) (string, error)) (func(), error) {
	if getenv("COURSIER_CACHE") != "" {
		return func() {}, nil
	}
	home, release, err := choose(root)
	if err != nil {
		return nil, err
	}
	setenv("COURSIER_CACHE", filepath.Join(home, "cache"))
	// JVM options of the developer's that choose another cache: the sbt
	// launcher passes JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS after SBT_OPTS,
	// HotSpot applies _JAVA_OPTIONS after the command line, and Mill and
	// scala-cli read them too.
	for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "JAVA_OPTS"} {
		if opts, ok := withoutCacheProperties(getenv(name)); ok {
			setenv(name, opts)
		}
	}
	pinSbt(home, goos, getenv, setenv, lookPath)
	// Gradle leaves a daemon running in the developer's Gradle home after
	// each build; the tests' builds run without one.
	setenv("GRADLE_OPTS", strings.TrimSpace(getenv("GRADLE_OPTS")+" -Dorg.gradle.daemon=false"))
	return release, nil
}

// withoutCacheProperties drops the cache properties from JVM options, each
// whole argument as HotSpot reads it (quotes group, as in "-Da=b c"), and
// keeps the other arguments as written; ok reports whether there were any.
func withoutCacheProperties(opts string) (string, bool) {
	var kept []string
	dropped := false
	for _, arg := range jvmArgs(opts) {
		value := strings.NewReplacer(`"`, "", "'", "").Replace(arg)
		if slices.ContainsFunc(cacheProperties, func(p string) bool { return strings.HasPrefix(value, p) }) {
			dropped = true
			continue
		}
		kept = append(kept, arg)
	}
	if !dropped {
		return opts, false
	}
	return strings.Join(kept, " "), true
}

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
		!linked(root, filepath.Join(cache, "http")) && !linked(root, filepath.Join(cache, "https")) {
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
	for _, base := range tempBases() {
		if strings.ContainsAny(base, " \t") {
			continue
		}
		if dir, err := os.MkdirTemp(base, "jvmup-coursier-"); err == nil {
			return dir, func() { os.RemoveAll(dir) }, nil
		}
	}
	return "", nil, fmt.Errorf("testcache: the shared cache %q cannot be used (no user cache folder, a link, a space in its path, or no lock) and no private cache could be made in %s: set TMPDIR to a folder without a space", root, strings.Join(tempBases(), " or "))
}

// pinSbt puts -Dsbt.coursier.home, -Dcoursier.cache and -Dmaven.repo.local
// in SBT_OPTS: sbt
// takes them over COURSIER_CACHE, also from an SBT_ETC_FILE or sbtopts file,
// and SBT_OPTS over those (sbt 1.11 and 2.1). On Windows, sbt.bat reads
// conf/sbtconfig.txt of SBT_HOME, else of its own folder, (proxies, say) only
// when SBT_OPTS is not set, so that file's options go in front, as sbt.bat
// would read them (one or more a line, # lines skipped). home has no space
// (choose).
func pinSbt(home, goos string, getenv func(string) string, setenv func(string, string) error, lookPath func(string) (string, error)) {
	opts, _ := withoutCacheProperties(getenv("SBT_OPTS"))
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
	// sbt also looks in its Maven local repository (~/.m2/repository) and
	// leaves folders of the tests' groups there.
	setenv("SBT_OPTS", strings.TrimSpace(opts+" -Dsbt.coursier.home="+home+" -Dcoursier.cache="+filepath.Join(home, "cache")+
		" -Dmaven.repo.local="+filepath.Join(home, "m2")))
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
