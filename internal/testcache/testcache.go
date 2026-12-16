// Package testcache gives the coursier-based build tools of a local
// integration run (sbt, Mill, scala-cli) a cache of the tests' own, so the
// tests never write to the developer's coursier cache (#47).
//
// Integration tests run those tools against local test servers. Left to
// their defaults, the tools would cache the servers' responses in the
// developer's cache (http/127.0.0.1%3A<port>, also with the test user in
// front); the JVM takes user.home from the system user, so pointing $HOME
// elsewhere does not move them. Use sets COURSIER_CACHE to
// <user cache dir>/jvmup-integration-tests/coursier instead. Public
// dependencies are downloaded there once and kept for later runs (the first
// run is slow); delete the folder to reclaim the space.
//
// Only that folder is ever pruned. A COURSIER_CACHE the developer set is used
// as it is and never pruned. Nothing happens unless JVMUP_INTEGRATION=1, the
// setting that runs the integration tests, or on CI, which sets up its own
// caches.
package testcache

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Use points the coursier-based tools at the tests' own cache and returns a
// function that prunes it when the package's tests have run. Call it in
// TestMain.
func Use() (done func()) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" || os.Getenv("CI") != "" {
		return func() {}
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return func() {}
	}
	return use(filepath.Join(base, "jvmup-integration-tests"), os.Getenv, os.Setenv)
}

func use(root string, getenv func(string) string, setenv func(string, string) error) func() {
	if getenv("COURSIER_CACHE") != "" {
		return func() {}
	}
	cache := filepath.Join(root, "coursier")
	setenv("COURSIER_CACHE", cache)
	// Entries of an earlier run that was killed: the next run's servers may
	// get the same ports.
	prune(cache)
	return func() { prune(cache) }
}

// prune removes the test servers' entries from the tests' own coursier cache
// once nothing listens on their port: test packages run in parallel, and a
// server that still listens belongs to a package that has not finished.
func prune(cache string) {
	for _, scheme := range []string{"http", "https"} {
		des, _ := os.ReadDir(filepath.Join(cache, scheme))
		for _, de := range des {
			if testHost(de.Name()) && !listening(de.Name()) {
				os.RemoveAll(filepath.Join(cache, scheme, de.Name()))
			}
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
