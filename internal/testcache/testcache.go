// Package testcache keeps integration tests from leaving entries in the
// developer's dependency caches. Integration tests run real sbt, Mill, Maven
// and Leiningen against local test servers, and those tools cache what they
// fetch under the test server's address (coursier: http/127.0.0.1%3A<port>,
// also with the test user in front) and under the placeholder groups the
// tests publish (com.example, org.e2e). Take records what exists before the
// tests run; Clean removes what the run added and nothing else.
//
// Test packages run in parallel, so Clean leaves a coursier entry whose test
// server is still listening: another package is using it and cleans it up
// when it ends. It does nothing on CI, whose machines are thrown away.
package testcache

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Snapshot is the set of matching entries that existed before the tests.
type Snapshot struct {
	env    func(string) string
	home   string
	before map[string]bool
}

// Take records the matching entries of the user's caches. It returns nil
// unless JVMUP_INTEGRATION is set, or when CI is set.
func Take() *Snapshot {
	if os.Getenv("JVMUP_INTEGRATION") == "" || os.Getenv("CI") != "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return take(os.Getenv, home)
}

func take(env func(string) string, home string) *Snapshot {
	s := &Snapshot{env: env, home: home, before: map[string]bool{}}
	for _, p := range s.entries() {
		s.before[p] = true
	}
	return s
}

// Clean removes the matching entries that were not there when s was taken.
// A nil Snapshot does nothing.
func (s *Snapshot) Clean() {
	if s == nil {
		return
	}
	for _, p := range s.entries() {
		if s.before[p] || listening(filepath.Base(p)) {
			continue
		}
		os.RemoveAll(p)
	}
}

// entries lists the cache entries a test run can create: coursier entries for
// loopback hosts and placeholder hosts, and the placeholder groups in the
// Maven, Ivy and Gradle caches.
func (s *Snapshot) entries() []string {
	var out []string
	for _, cache := range s.coursierCaches() {
		for _, scheme := range []string{"http", "https"} {
			des, _ := os.ReadDir(filepath.Join(cache, scheme))
			for _, de := range des {
				if testHost(de.Name()) {
					out = append(out, filepath.Join(cache, scheme, de.Name()))
				}
			}
		}
	}
	gradle := s.env("GRADLE_USER_HOME")
	if gradle == "" {
		gradle = filepath.Join(s.home, ".gradle")
	}
	for _, g := range groups {
		out = append(out,
			filepath.Join(append([]string{s.home, ".m2", "repository"}, strings.Split(g, ".")...)...),
			filepath.Join(s.home, ".ivy2", "cache", g),
			filepath.Join(s.home, ".ivy2", "local", g),
			filepath.Join(gradle, "caches", "modules-2", "files-2.1", g))
		descriptors, _ := filepath.Glob(filepath.Join(gradle, "caches", "modules-2", "metadata-*", "descriptors", g))
		out = append(out, descriptors...)
	}
	// A group that existed before keeps its entries; artifacts the tests add
	// inside it are entries of their own.
	var existing []string
	for _, p := range out {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		existing = append(existing, p)
		if !isGroup(p) {
			continue
		}
		des, _ := os.ReadDir(p)
		for _, de := range des {
			existing = append(existing, filepath.Join(p, de.Name()))
		}
	}
	return existing
}

// groups are the placeholder groups the tests publish to their servers.
var groups = []string{"com.example", "org.e2e"}

// isGroup reports whether p is a placeholder group folder (not a coursier
// host folder).
func isGroup(p string) bool {
	for _, g := range groups {
		if filepath.Base(p) == g || strings.HasSuffix(p, filepath.Join(strings.Split(g, ".")...)) {
			return true
		}
	}
	return false
}

// coursierCaches are the cache folders coursier uses: COURSIER_CACHE, and the
// default of this OS.
func (s *Snapshot) coursierCaches() []string {
	var out []string
	if c := s.env("COURSIER_CACHE"); c != "" {
		out = append(out, c)
	}
	switch runtime.GOOS {
	case "darwin":
		out = append(out, filepath.Join(s.home, "Library", "Caches", "Coursier", "v1"))
	case "windows":
		if l := s.env("LOCALAPPDATA"); l != "" {
			out = append(out, filepath.Join(l, "Coursier", "cache", "v1"))
		}
	default:
		xdg := s.env("XDG_CACHE_HOME")
		if xdg == "" {
			xdg = filepath.Join(s.home, ".cache")
		}
		out = append(out, filepath.Join(xdg, "coursier", "v1"))
	}
	return out
}

// testHost reports whether a coursier cache folder name (host, %3A port,
// optionally user%40 in front) names a loopback or placeholder host.
func testHost(name string) bool {
	host, _ := hostPort(name)
	return host == "127.0.0.1" || host == "localhost" || host == "%5B%3A%3A1%5D" ||
		strings.HasSuffix(host, ".example") || strings.HasSuffix(host, ".invalid") || strings.HasSuffix(host, ".test")
}

// hostPort splits a coursier cache folder name into host and port.
func hostPort(name string) (host, port string) {
	if i := strings.LastIndex(name, "%40"); i >= 0 {
		name = name[i+len("%40"):]
	}
	if strings.HasPrefix(name, "%5B") {
		if i := strings.Index(name, "%5D"); i >= 0 {
			host, rest := name[:i+len("%5D")], name[i+len("%5D"):]
			return host, strings.TrimPrefix(rest, "%3A")
		}
	}
	host, port, _ = strings.Cut(name, "%3A")
	return host, port
}

// listening reports whether a test server still answers on the loopback
// port a cache folder names.
func listening(name string) bool {
	host, port := hostPort(name)
	if port == "" || (host != "127.0.0.1" && host != "localhost") {
		return false
	}
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
