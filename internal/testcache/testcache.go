// Package testcache gives the coursier-based build tools of a local
// integration run (sbt, Mill, scala-cli) a cache of the tests' own, so the
// tests never write to the developer's coursier cache (#47).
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
// split the pin) or is reached through a link (which could lead into a cache
// of the developer's), the process uses a private cache in the temp folder
// instead and removes it at the end. A COURSIER_CACHE the developer set is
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
	"strings"
	"time"
)

// userCacheDir is os.UserCacheDir; tests replace it.
var userCacheDir = os.UserCacheDir

// Use points the coursier-based tools at the tests' own cache and returns a
// function to call when the package's tests have run. Call it in TestMain.
func Use() (done func()) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" || os.Getenv("CI") != "" || os.Getenv("COURSIER_CACHE") != "" {
		return func() {}
	}
	base, err := userCacheDir()
	if err != nil {
		return func() {}
	}
	return use(filepath.Join(base, "jvmup-integration-tests"), runtime.GOOS, os.Getenv, os.Setenv, exec.LookPath)
}

func use(root, goos string, getenv func(string) string, setenv func(string, string) error, lookPath func(string) (string, error)) func() {
	if getenv("COURSIER_CACHE") != "" {
		return func() {}
	}
	home, release := choose(root)
	setenv("COURSIER_CACHE", filepath.Join(home, "cache"))
	pinSbt(home, goos, getenv, setenv, lookPath)
	return release
}

// choose returns the coursier home folder this process uses (its cache is
// home/cache), locked before anything points at it, and the function that
// releases it.
func choose(root string) (home string, release func()) {
	home = filepath.Join(root, "coursier")
	cache := filepath.Join(home, "cache")
	if !strings.ContainsAny(root, " \t") && os.MkdirAll(root, 0o755) == nil &&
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
				}
			}
			unlock(f)
		}
	}
	dir, err := os.MkdirTemp("", "jvmup-coursier-")
	if err != nil {
		return home, func() {}
	}
	return dir, func() { os.RemoveAll(dir) }
}

// pinSbt puts -Dsbt.coursier.home in SBT_OPTS: sbt takes it over
// COURSIER_CACHE, also from an SBT_ETC_FILE or sbtopts file, and SBT_OPTS
// over those (sbt 1.11 and 2.1). On Windows, sbt.bat reads its
// conf/sbtconfig.txt (proxies, say) only when SBT_OPTS is not set, so that
// file's options go in front, as sbt.bat would read them (one or more a
// line, # lines skipped).
func pinSbt(home, goos string, getenv func(string) string, setenv func(string, string) error, lookPath func(string) (string, error)) {
	if strings.ContainsAny(home, " \t") {
		fmt.Fprintf(os.Stderr, "testcache: %s has a space, which the sbt script would split: sbt's own cache settings are not overridden\n", home)
		return
	}
	opts := getenv("SBT_OPTS")
	if opts == "" && goos == "windows" {
		if bin, err := lookPath("sbt.bat"); err == nil {
			opts = sbtConfig(filepath.Join(filepath.Dir(filepath.Dir(bin)), "conf", "sbtconfig.txt"))
		}
	}
	setenv("SBT_OPTS", strings.TrimSpace(opts+" -Dsbt.coursier.home="+home))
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

// linked reports whether dir, or a folder between root and dir, is a link
// (or cannot be checked).
func linked(root, dir string) bool {
	for d := dir; ; d = filepath.Dir(d) {
		fi, err := os.Lstat(d)
		if err != nil && !os.IsNotExist(err) || err == nil && fi.Mode()&os.ModeSymlink != 0 {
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
