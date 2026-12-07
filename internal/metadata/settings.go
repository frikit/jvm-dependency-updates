package metadata

import (
	"bufio"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type server struct {
	ID       string `xml:"id"`
	Username string `xml:"username"`
	Password string `xml:"password"`
	// unresolved is the first ${...} expression that could not be expanded.
	unresolved string
	// source names where the credentials came from, for error messages.
	source string
	// file names the settings file of a settings.xml server, when it is not
	// ~/.m2/settings.xml.
	file string
	// passOnRedirect and httpsOnly are coursier's options of the same names.
	passOnRedirect, httpsOnly bool
}

type mirror struct {
	ID         string `xml:"id"`
	URL        string `xml:"url"`
	MirrorOf   string `xml:"mirrorOf"`
	unresolved string
}

var expression = regexp.MustCompile(`\$\{([^{}]*)\}`)

// interpolate expands ${env.NAME} and ${user.home} in the fields as Maven
// does when it reads settings.xml, and returns the first expression it could
// not expand. Unexpanded expressions are left in place.
func interpolate(home string, fields ...*string) string {
	var unresolved string
	for _, f := range fields {
		*f = expression.ReplaceAllStringFunc(*f, func(m string) string {
			name := m[2 : len(m)-1]
			if v, ok := property(name, home); ok {
				return v
			}
			if unresolved == "" {
				unresolved = m
			}
			return m
		})
	}
	return unresolved
}

func property(name, home string) (string, bool) {
	if env, ok := strings.CutPrefix(name, "env."); ok {
		return os.LookupEnv(env)
	}
	if name == "user.home" {
		return home, true
	}
	return "", false
}

type settings struct {
	Servers []server `xml:"servers>server"`
	Mirrors []mirror `xml:"mirrors>mirror"`
	hosts   map[string]server
	// coursier holds coursier's credentials, in coursier's order.
	coursier []coursierCredential
	// gradle holds the Gradle properties of a Gradle build; nil otherwise.
	gradle map[string]gradleProperty
	// notes explain credentials that were skipped; they are added to 401
	// and 403 errors when no credentials were sent.
	notes []string
}

func readSettings(opts Options) (settings, error) {
	var s settings
	home := opts.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return s, err
		}
	}
	// Unusable coursier or Gradle credentials never fail a lookup by
	// themselves: they are skipped, and a 401 or 403 says why.
	s.coursier, s.notes = readCoursier(runtime.GOOS, home, os.LookupEnv)
	if opts.Tool == "gradle" {
		var notes []string
		s.gradle, notes = readGradleProperties(opts.ProjectDir, home, os.Getenv, os.Environ())
		s.notes = append(s.notes, notes...)
	}
	files := mavenSettingsFiles(opts.Tool == "maven", opts.ProjectDir, home, defaultMavenEnv)
	user, err := readMavenSettings(files.user, home, !files.userDefault)
	if err != nil {
		return s, err
	}
	if !files.userDefault {
		for i := range user.Servers {
			user.Servers[i].file = files.user
		}
	}
	s.Servers, s.Mirrors = user.Servers, user.Mirrors
	if files.global != "" {
		global, err := readMavenSettings(files.global, home, false)
		if err != nil {
			return s, err
		}
		// As in Maven, the user settings win; global entries with the same
		// ID are dropped.
		for _, v := range global.Servers {
			if !slices.ContainsFunc(s.Servers, func(u server) bool { return u.ID == v.ID }) {
				v.file = files.global
				s.Servers = append(s.Servers, v)
			}
		}
		for _, m := range global.Mirrors {
			if !slices.ContainsFunc(s.Mirrors, func(u mirror) bool { return u.ID == m.ID }) {
				s.Mirrors = append(s.Mirrors, m)
			}
		}
	}
	dir := filepath.Join(home, ".sbt")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.hosts = make(map[string]server)
	for _, f := range entries {
		if f.IsDir() || !strings.Contains(f.Name(), "credentials") {
			continue
		}
		host, cred, err := readProperties(filepath.Join(dir, f.Name()))
		if err != nil {
			return s, err
		}
		if host != "" {
			cred.source = "sbt credentials file " + f.Name()
			s.hosts[strings.ToLower(host)] = cred
		}
	}
	return s, nil
}

// readMavenSettings reads one settings.xml and expands ${env.X} and
// ${user.home}. A missing file is empty unless required (named with -s).
func readMavenSettings(file, home string, required bool) (settings, error) {
	var s settings
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) && !required {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("Maven settings %s: %w", file, err)
	}
	if err := xml.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("invalid Maven settings %s", file)
	}
	for i := range s.Servers {
		v := &s.Servers[i]
		v.unresolved = interpolate(home, &v.ID, &v.Username, &v.Password)
	}
	for i := range s.Mirrors {
		m := &s.Mirrors[i]
		m.unresolved = interpolate(home, &m.ID, &m.URL, &m.MirrorOf)
	}
	return s, nil
}

func readProperties(path string) (string, server, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", server{}, err
	}
	defer f.Close()
	var host string
	var c server
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		i := strings.IndexAny(line, "=: \t")
		if i < 0 {
			continue
		}
		key := line[:i]
		val := strings.TrimSpace(line[i:])
		if strings.HasPrefix(val, "=") || strings.HasPrefix(val, ":") {
			val = strings.TrimSpace(val[1:])
		}
		switch key {
		case "host":
			host = val
		case "user":
			c.Username = val
		case "password":
			c.Password = val
		}
	}
	return host, c, sc.Err()
}

func mirrorMatches(pattern string, repo model.Repository) bool {
	match := false
	for _, entry := range strings.Split(pattern, ",") {
		entry = strings.TrimSpace(entry)
		switch {
		case entry == "!"+repo.ID:
			return false
		case entry == "*" || (entry != "" && entry == repo.ID):
			match = true
		case entry == "external:*":
			u, err := url.Parse(repo.URL)
			if err == nil && u.Scheme != "file" && u.Hostname() != "" && !strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback() {
				match = true
			}
		}
	}
	return match
}

// effective returns the repository that serves r: its mirror, if any. A
// mirror whose settings could not be expanded is an error; looking in r
// instead would bypass the mirror.
func (s *settings) effective(r model.Repository) (model.Repository, error) {
	// Maven mirrors only replace Maven-layout repositories.
	if r.Layout == "ivy" {
		return r, nil
	}
	use := func(m mirror) (model.Repository, error) {
		if m.unresolved != "" {
			return r, fmt.Errorf("settings.xml mirror %s: %s is not defined", m.ID, m.unresolved)
		}
		return model.Repository{ID: m.ID, URL: m.URL}, nil
	}
	// Maven gives an exact repository ID precedence over the first wildcard.
	for _, m := range s.Mirrors {
		if r.ID != "" && strings.TrimSpace(m.MirrorOf) == r.ID {
			return use(m)
		}
	}
	for _, m := range s.Mirrors {
		if mirrorMatches(m.MirrorOf, r) {
			return use(m)
		}
	}
	return r, nil
}

// credentials returns the credentials for repository id at u; a later
// source overrides an earlier one: sbt credentials files and coursier
// credentials (by host), settings.xml servers (by ID), Gradle properties (by
// ID, for repositories a Gradle build declared) and JVMUP_REPO_<ID>_*. The
// note explains a settings.xml server entry that was ignored.
func (s *settings) credentials(id string, u *url.URL, declared bool) (server, string) {
	c, ok := s.hosts[strings.ToLower(u.Host)]
	if !ok {
		c = s.hosts[strings.ToLower(u.Hostname())]
	}
	// Realm-bound coursier entries wait for a challenge naming the realm.
	if cc, ok := s.coursierFor(u, ""); ok {
		c = cc
	}
	var note string
	for _, v := range s.Servers {
		if v.ID == id {
			// An unexpanded ${env.X} is never sent: the entry is ignored.
			if v.unresolved != "" {
				note = fmt.Sprintf("settings.xml server %s ignored: %s is not defined", id, v.unresolved)
				if v.file != "" {
					note = fmt.Sprintf("settings.xml server %s (%s) ignored: %s is not defined", id, v.file, v.unresolved)
				}
			} else {
				c = v
				c.source = "settings.xml server " + id
				if v.file != "" {
					c.source += " (" + v.file + ")"
				}
			}
			break
		}
	}
	if s.gradle != nil && declared && gradleIdentity(id) {
		user, hasUser := s.gradle[id+"Username"]
		pass, hasPass := s.gradle[id+"Password"]
		// Empty placeholders never replace credentials from another source.
		if hasUser && hasPass && user.value != "" {
			c = server{Username: user.value, Password: pass.value, source: "Gradle properties " + id + "Username and " + id + "Password"}
		}
	}
	prefix := envPrefix(id)
	if user, ok := os.LookupEnv(prefix + "USERNAME"); ok {
		c.Username = user
		c.source = prefix + "USERNAME"
		c.passOnRedirect = false
	}
	if pass, ok := os.LookupEnv(prefix + "PASSWORD"); ok {
		c.Password = pass
		c.source = prefix + "PASSWORD"
		c.passOnRedirect = false
	}
	return c, note
}

// coursierFor returns the first coursier credential for u with this realm
// ("" for entries without a realm).
func (s *settings) coursierFor(u *url.URL, realm string) (server, bool) {
	for _, cc := range s.coursier {
		if cc.realm == realm && cc.matches(u) {
			return server{Username: cc.username, Password: cc.password, source: cc.source,
				passOnRedirect: cc.passOnRedirect, httpsOnly: cc.httpsOnly}, true
		}
	}
	return server{}, false
}

// envPrefix is JVMUP_REPO_<ID>_ for repository id.
func envPrefix(id string) string {
	return "JVMUP_REPO_" + strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToUpper(id)) + "_"
}

// authHint explains a 401 or 403: which credentials were sent, or why none
// were and how to provide them. It never contains a secret.
func (s *settings) authHint(status int, id string, sent server, note string) string {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return ""
	}
	if note != "" {
		return " (" + note + ")"
	}
	if sent.Username != "" {
		if status == http.StatusForbidden {
			return " (credentials from " + sent.source + " have no access)"
		}
		return " (credentials from " + sent.source + " were rejected)"
	}
	parts := slices.Clone(s.notes)
	if id != "" {
		hint := "no credentials found; set " + envPrefix(id) + "USERNAME and " + envPrefix(id) + "PASSWORD"
		if s.gradle != nil && gradleIdentity(id) {
			hint += ", or the Gradle properties " + id + "Username and " + id + "Password"
		}
		parts = append(parts, hint)
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}
