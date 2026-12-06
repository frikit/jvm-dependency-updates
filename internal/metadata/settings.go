package metadata

import (
	"bufio"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type server struct {
	ID       string `xml:"id"`
	Username string `xml:"username"`
	Password string `xml:"password"`
	// unresolved is the first ${...} expression that could not be expanded.
	unresolved string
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
}

func readSettings(home string) (settings, error) {
	var s settings
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return s, err
		}
	}
	maven := filepath.Join(home, ".m2", "settings.xml")
	data, err := os.ReadFile(maven)
	if err == nil {
		if err := xml.Unmarshal(data, &s); err != nil {
			return s, errors.New("invalid Maven settings.xml")
		}
		for i := range s.Servers {
			v := &s.Servers[i]
			v.unresolved = interpolate(home, &v.ID, &v.Username, &v.Password)
		}
		for i := range s.Mirrors {
			m := &s.Mirrors[i]
			m.unresolved = interpolate(home, &m.ID, &m.URL, &m.MirrorOf)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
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
			s.hosts[strings.ToLower(host)] = cred
		}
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

// credentials returns the credentials for repository id at u. The note
// explains a settings.xml server entry that was ignored.
func (s *settings) credentials(id string, u *url.URL) (server, string) {
	c, ok := s.hosts[strings.ToLower(u.Host)]
	if !ok {
		c = s.hosts[strings.ToLower(u.Hostname())]
	}
	var note string
	for _, v := range s.Servers {
		if v.ID == id {
			// An unexpanded ${env.X} is never sent: the entry is ignored.
			if v.unresolved != "" {
				note = fmt.Sprintf("settings.xml server %s ignored: %s is not defined", id, v.unresolved)
			} else {
				c = v
			}
			break
		}
	}
	envID := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToUpper(id))
	prefix := "JVMUP_REPO_" + envID + "_"
	if user, ok := os.LookupEnv(prefix + "USERNAME"); ok {
		c.Username = user
	}
	if pass, ok := os.LookupEnv(prefix + "PASSWORD"); ok {
		c.Password = pass
	}
	return c, note
}
