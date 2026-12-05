package metadata

import (
	"bufio"
	"encoding/xml"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type server struct {
	ID       string `xml:"id"`
	Username string `xml:"username"`
	Password string `xml:"password"`
}

type mirror struct {
	ID       string `xml:"id"`
	URL      string `xml:"url"`
	MirrorOf string `xml:"mirrorOf"`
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

func (s *settings) effective(r model.Repository) model.Repository {
	// Maven mirrors only replace Maven-layout repositories.
	if r.Layout == "ivy" {
		return r
	}
	// Maven gives an exact repository ID precedence over the first wildcard.
	for _, m := range s.Mirrors {
		if r.ID != "" && strings.TrimSpace(m.MirrorOf) == r.ID {
			return model.Repository{ID: m.ID, URL: m.URL}
		}
	}
	for _, m := range s.Mirrors {
		if mirrorMatches(m.MirrorOf, r) {
			return model.Repository{ID: m.ID, URL: m.URL}
		}
	}
	return r
}

func (s *settings) credentials(id string, u *url.URL) server {
	c, ok := s.hosts[strings.ToLower(u.Host)]
	if !ok {
		c = s.hosts[strings.ToLower(u.Hostname())]
	}
	for _, v := range s.Servers {
		if v.ID == id {
			c = v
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
	return c
}
