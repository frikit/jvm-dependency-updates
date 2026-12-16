// Package testcache keeps integration tests from leaving entries in the
// developer's dependency caches. Integration tests run real sbt, Mill, Maven
// and Leiningen against local test servers. The JVM takes user.home from the
// system user, not from $HOME, so those tools cache what they fetch in the
// developer's real caches: coursier files the test server's responses under
// http/127.0.0.1%3A<port> (also with the test user in front), and Maven can
// leave empty folders of the placeholder groups the tests use.
//
// Take records what exists before the tests run; Clean removes only what is
// provably the tests' own:
//   - coursier entries for a loopback host, or a host under a name reserved
//     for examples (repo.example, *.invalid), that the run created, once nothing
//     listens on that port (test packages run in parallel: a server that still
//     listens belongs to another package, which cleans up when it ends); in a
//     loopback entry that existed before, only the files the run added;
//   - empty placeholder-group folders (com.example, org.e2e) the run created
//     in the Maven, Ivy and Gradle caches. A folder with anything in it is
//     left, so no artifact of the developer's is ever removed.
//
// A folder that cannot be read when Take runs is left alone. Nothing happens
// unless JVMUP_INTEGRATION=1, the setting that runs the integration tests,
// and nothing happens on CI, whose machines are thrown away.
package testcache

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Snapshot is what the caches held before the tests.
type Snapshot struct {
	env  func(string) string
	home string
	// before holds the loopback entries and placeholder folders that
	// existed, and the files inside those loopback entries.
	before map[string]bool
	// unread holds folders that could not be read: nothing under them is
	// removed.
	unread []string
}

// Take records the caches. It returns nil unless JVMUP_INTEGRATION=1, and on
// CI.
func Take() *Snapshot {
	if os.Getenv("JVMUP_INTEGRATION") != "1" || os.Getenv("CI") != "" {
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
	for _, p := range s.loopbackEntries(true) {
		s.before[p] = true
		filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
			if err != nil {
				s.unread = append(s.unread, f)
				return fs.SkipDir
			}
			s.before[f] = true
			return nil
		})
	}
	for _, p := range s.groupFolders() {
		s.before[p] = true
	}
	return s
}

// Clean removes what the run added, as the package comment says. A nil
// Snapshot does nothing.
func (s *Snapshot) Clean() {
	if s == nil {
		return
	}
	for _, p := range s.loopbackEntries(false) {
		if s.underUnread(p) || listening(filepath.Base(p)) {
			continue
		}
		if !s.before[p] {
			os.RemoveAll(p)
			continue
		}
		// An entry that existed before (a port used again): only the files
		// the run added, deepest first.
		var added []string
		filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
			if err == nil && !s.before[f] {
				added = append(added, f)
			}
			return nil
		})
		for i := len(added) - 1; i >= 0; i-- {
			os.Remove(added[i])
		}
	}
	for _, p := range s.groupFolders() {
		if !s.before[p] && !s.underUnread(p) {
			os.Remove(p) // only an empty folder is removed
		}
	}
}

func (s *Snapshot) underUnread(p string) bool {
	for _, u := range s.unread {
		if p == u || strings.HasPrefix(p, u+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// loopbackEntries lists the coursier cache entries of loopback hosts. When
// record is set, a cache folder that exists but cannot be read is noted.
func (s *Snapshot) loopbackEntries(record bool) []string {
	var out []string
	for _, cache := range s.coursierCaches() {
		for _, scheme := range []string{"http", "https"} {
			dir := filepath.Join(cache, scheme)
			des, err := os.ReadDir(dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) && record {
				s.unread = append(s.unread, dir)
			}
			for _, de := range des {
				if loopback(de.Name()) {
					out = append(out, filepath.Join(dir, de.Name()))
				}
			}
		}
	}
	return out
}

// groups are the placeholder groups the tests use.
var groups = []string{"com.example", "org.e2e"}

// groupFolders lists the placeholder-group folders that exist in the Maven,
// Ivy and Gradle caches.
func (s *Snapshot) groupFolders() []string {
	gradle := s.env("GRADLE_USER_HOME")
	if gradle == "" {
		gradle = filepath.Join(s.home, ".gradle")
	}
	modules := filepath.Join(gradle, "caches", "modules-2")
	var candidates []string
	for _, g := range groups {
		candidates = append(candidates,
			filepath.Join(append([]string{s.home, ".m2", "repository"}, strings.Split(g, ".")...)...),
			filepath.Join(s.home, ".ivy2", "cache", g),
			filepath.Join(s.home, ".ivy2", "local", g),
			filepath.Join(modules, "files-2.1", g))
		// Read the folder rather than glob it: the Gradle home may hold
		// characters a pattern would read as syntax.
		des, _ := os.ReadDir(modules)
		for _, de := range des {
			if de.IsDir() && strings.HasPrefix(de.Name(), "metadata-") {
				candidates = append(candidates, filepath.Join(modules, de.Name(), "descriptors", g))
			}
		}
	}
	var out []string
	for _, p := range candidates {
		if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

// coursierCaches are the cache folders the build tools use: COURSIER_CACHE,
// -Dcoursier.cache and sbt's -Dsbt.coursier.home (<home>/cache) in the JVM
// options of the environment, and the default of this OS.
func (s *Snapshot) coursierCaches() []string {
	var out []string
	if c := s.env("COURSIER_CACHE"); c != "" {
		out = append(out, c)
	}
	for _, v := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "JAVA_OPTS", "SBT_OPTS"} {
		for _, f := range strings.Fields(s.env(v)) {
			if c, ok := strings.CutPrefix(f, "-Dcoursier.cache="); ok && c != "" {
				out = append(out, c)
			}
			if h, ok := strings.CutPrefix(f, "-Dsbt.coursier.home="); ok && h != "" {
				out = append(out, filepath.Join(h, "cache"))
			}
		}
	}
	switch runtime.GOOS {
	case "darwin":
		out = append(out, filepath.Join(s.home, "Library", "Caches", "Coursier", "v1"))
	case "windows":
		local := s.env("LOCALAPPDATA")
		if local == "" {
			local = filepath.Join(s.home, "AppData", "Local")
		}
		out = append(out, filepath.Join(local, "Coursier", "cache", "v1"))
	default:
		xdg := s.env("XDG_CACHE_HOME")
		if xdg == "" {
			xdg = filepath.Join(s.home, ".cache")
		}
		out = append(out, filepath.Join(xdg, "coursier", "v1"))
	}
	return out
}

// loopback reports whether a coursier cache folder name (host, %3A port,
// optionally user%40 in front) names a test host: a loopback host with a
// port, or a host under a name reserved for tests and examples (RFC 2606),
// which is never a real repository.
func loopback(name string) bool {
	host, port := hostPort(name)
	if port != "" && (host == "127.0.0.1" || host == "localhost" || host == "%5B%3A%3A1%5D") {
		return true
	}
	for _, tld := range []string{".example", ".invalid", ".test"} {
		if strings.HasSuffix(host, tld) {
			return true
		}
	}
	return false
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

// listening reports whether a server still answers on the loopback port a
// cache folder names.
func listening(name string) bool {
	host, port := hostPort(name)
	if port == "" || (host != "127.0.0.1" && host != "localhost" && host != "%5B%3A%3A1%5D") {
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
