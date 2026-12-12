package metadata

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// coursierMirror is one mirror of coursier's mirror.properties (see
// coursier's paths/Mirror.java and params/{Maven,Tree}Mirror.scala).
type coursierMirror struct {
	name string
	from []string // without a trailing /; "*" (maven only) is every repository
	to   string   // without a trailing /
	tree bool     // tree: a prefix match that keeps the rest of the path
	file string   // for messages
}

// coursierTools are the build tools that resolve with coursier and so use
// its mirrors.
var coursierTools = map[string]bool{"sbt": true, "mill": true, "scala-cli": true, "bleep": true, "pants": true}

// readCoursierMirrors reads coursier's mirror files, as CoursierEnv does:
// the file named by COURSIER_MIRRORS, else mirror.properties in each config
// directory (COURSIER_CONFIG_DIR, or the OS's), plus the file named by
// COURSIER_EXTRA_MIRRORS. Entries that cannot be used are skipped with a
// warning.
func readCoursierMirrors(goos, home string, getenv func(string) string) ([]coursierMirror, []string) {
	var files []string
	if f := getenv("COURSIER_MIRRORS"); f != "" {
		files = append(files, f)
	} else {
		for _, dir := range coursierConfigDirs(goos, home, getenv) {
			files = append(files, filepath.Join(dir, "mirror.properties"))
		}
	}
	if f := getenv("COURSIER_EXTRA_MIRRORS"); f != "" {
		files = append(files, f)
	}
	var mirrors []coursierMirror
	var warnings []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			warnings = append(warnings, "coursier mirror file "+f+" cannot be read")
			continue
		}
		m, w := parseCoursierMirrors(string(data), f)
		mirrors = append(mirrors, m...)
		warnings = append(warnings, w...)
	}
	return mirrors, warnings
}

// parseCoursierMirrors reads <name>.from (URLs separated by ;), <name>.to and
// <name>.type (tree, the default, or maven). coursier reads the names in
// hash order; jvmup sorts them, so overlapping mirrors may pick another
// mirror than coursier does.
func parseCoursierMirrors(text, file string) ([]coursierMirror, []string) {
	props := parseProperties(text)
	var names []string
	for k := range props {
		if name, ok := strings.CutSuffix(k, ".to"); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out []coursierMirror
	var warnings []string
	for _, name := range names {
		m := coursierMirror{name: name, to: strings.TrimSuffix(strings.TrimSpace(props[name+".to"]), "/"), file: file}
		for _, f := range strings.Split(props[name+".from"], ";") {
			if f = strings.TrimSuffix(strings.TrimSpace(f), "/"); f != "" {
				m.from = append(m.from, f)
			}
		}
		switch t := strings.TrimSpace(props[name+".type"]); t {
		case "", "tree":
			m.tree = true
		case "maven":
		default:
			warnings = append(warnings, "coursier mirror "+name+" in "+file+" not used: unknown type "+t)
			continue
		}
		u, err := url.Parse(m.to)
		if len(m.from) == 0 || err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			warnings = append(warnings, "coursier mirror "+name+" in "+file+" not used: it needs a .from and an http(s) .to without credentials")
			continue
		}
		out = append(out, m)
	}
	return out, warnings
}

// replace returns the repository the mirror serves r from, if it mirrors r.
// A maven mirror replaces a Maven repository whose root is one of from (or
// any, for *); a tree mirror replaces a root equal to or under one of from,
// keeping the rest of its path, for Ivy repositories too. The mirror is
// named by its host, like other repositories the build does not name.
func (m coursierMirror) replace(r model.Repository) (model.Repository, bool) {
	root := strings.TrimSuffix(r.URL, "/")
	for _, f := range m.from {
		var to string
		switch {
		case m.tree && (root == f || strings.HasPrefix(root, f+"/")):
			to = m.to + root[len(f):]
		case !m.tree && r.Layout != "ivy" && (f == "*" || root == f):
			to = m.to
		default:
			continue
		}
		u, _ := url.Parse(m.to)
		host, port := u.Hostname(), u.Port()
		id := host
		if port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
			id = net.JoinHostPort(host, port)
		}
		return model.Repository{ID: id, URL: to, Layout: r.Layout, Content: r.Content}, true
	}
	return r, false
}
