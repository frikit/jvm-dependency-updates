package ant

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// Stock files under ${ivy.default.settings.dir} that bring in the "public"
// resolver, an ibiblio resolver on Maven Central.
var stockCentral = map[string]bool{
	"ivysettings.xml":               true,
	"ivysettings-public.xml":        true,
	"ivysettings-main-chain.xml":    true,
	"ivysettings-default-chain.xml": true,
}

// m2Pattern is the artifact pattern of an m2compatible ibiblio resolver.
const m2Pattern = "[organisation]/[module]/[revision]/[artifact]-[revision](-[classifier]).[ext]"

type ivySettings struct {
	props    *props
	repos    []model.Repository
	warnings []string
	visited  map[string]bool
	// skipCredentials leaves <credentials> unread (jvmup export).
	skipCredentials bool
	credentials     []model.Credential
	// named holds the resolvers by name, ibiblio the repository of each
	// ibiblio resolver jvmup can read, for following a chain (follow).
	named   map[string]located
	ibiblio map[*node]model.Repository
	// stock is set when the settings include Ivy's stock settings, whose
	// resolvers end in Maven Central; routed when <modules> sends some
	// modules to a resolver of their own.
	stock, routed bool
}

// read collects the Maven-layout repositories an ivysettings file declares.
// Other resolver types use Ivy patterns the model cannot express.
func (s *ivySettings) read(file string) error {
	if s.visited[file] || len(s.visited) > 20 {
		return nil
	}
	s.visited[file] = true
	root, err := readXML(file)
	if err != nil {
		return err
	}
	s.walk(file, root, false)
	return nil
}

func (s *ivySettings) walk(file string, n *node, inResolvers bool) {
	for _, c := range n.children {
		if name := c.attr("name"); inResolvers && name != "" && c.name != "resolver" {
			if s.named == nil {
				s.named = map[string]located{}
			}
			s.named[name] = located{file, c}
		}
		switch {
		case c.name == "modules":
			for _, m := range c.children {
				if m.name == "module" && m.attr("resolver") != "" {
					s.routed = true
				}
			}
		case c.name == "property":
			if name := c.attr("name"); name != "" {
				v, _ := s.props.expandExact(c.attr("value"))
				s.props.define(name, v)
			}
		case c.name == "properties":
			if f := c.attr("file"); f != "" {
				f, _ = s.props.expand(f)
				s.props.addFile(resolvePath(file, f))
			}
		case c.name == "include":
			s.include(file, c)
		case c.name == "credentials" && !inResolvers && !s.skipCredentials:
			s.credential(file, c)
		case c.name == "resolvers" || inResolvers && (c.name == "chain" || c.name == "dual"):
			s.walk(file, c, true)
		case inResolvers && c.name == "resolver":
			// a reference to a resolver declared elsewhere
		case inResolvers && c.name == "ibiblio":
			s.readIbiblio(file, c)
		case inResolvers:
			s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: Ivy resolver %q (%s) uses a layout jvmup cannot read; dependencies only available there are reported as not found",
				file, c.line, c.attr("name"), c.name))
		}
	}
}

func (s *ivySettings) include(file string, n *node) {
	raw := n.attr("file")
	if raw == "" {
		raw = n.attr("url")
	}
	if strings.Contains(raw, "${ivy.default.settings.dir}") {
		if stockCentral[path.Base(raw)] {
			s.repos = addRepository(s.repos, model.MavenCentral)
			s.stock = true
		}
		return
	}
	target, unresolved := s.props.expand(raw)
	if unresolved != "" {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: cannot read included Ivy settings %s: unresolved %s", file, n.line, raw, unresolved))
		return
	}
	if n.attr("url") != "" {
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "file" {
			s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: included Ivy settings %s were not read", file, n.line, target))
			return
		}
		target = fileURLPath(u, runtime.GOOS)
	}
	target = resolvePath(file, target)
	if _, err := os.Stat(target); err != nil {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: included Ivy settings %s not found", file, n.line, target))
		return
	}
	if err := s.read(target); err != nil {
		s.warnings = append(s.warnings, err.Error())
	}
}

func (s *ivySettings) readIbiblio(file string, n *node) {
	if r, ok := s.ibiblioRepo(file, n); ok {
		s.repos = addRepository(s.repos, r)
		if s.ibiblio == nil {
			s.ibiblio = map[*node]model.Repository{}
		}
		s.ibiblio[n] = r
	}
}

// follow returns the repositories of the resolver name, following chains,
// duals and resolver references in order, as Ivy asks them; ok is false
// when there is no resolver of that name.
func (s *ivySettings) follow(name string) (repos []model.Repository, ok bool) {
	seen := map[string]bool{}
	var walk func(name string) bool
	var resolver func(n *node)
	resolver = func(n *node) {
		switch n.name {
		case "ibiblio":
			if r, ok := s.ibiblio[n]; ok {
				repos = addRepository(repos, r)
			}
		case "chain", "dual":
			for _, c := range n.children {
				resolver(c)
			}
		case "resolver":
			walk(n.attr("ref"))
		}
	}
	walk = func(name string) bool {
		if seen[name] {
			return true
		}
		seen[name] = true
		l, ok := s.named[name]
		if !ok {
			// A resolver of Ivy's stock settings ends in Maven Central.
			if s.stock {
				repos = addRepository(repos, model.MavenCentral)
			}
			return s.stock
		}
		resolver(l.n)
		return true
	}
	ok = walk(name)
	return repos, ok
}

// ibiblioRepo returns the repository of an ibiblio resolver, with a
// warning when jvmup cannot read it.
func (s *ivySettings) ibiblioRepo(file string, n *node) (model.Repository, bool) {
	if n.attr("m2compatible") != "true" {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: Ivy resolver %q uses the Maven 1 layout; jvmup cannot read it", file, n.line, n.attr("name")))
		return model.Repository{}, false
	}
	if p := n.attr("pattern"); p != "" && p != m2Pattern {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: Ivy resolver %q uses a custom pattern; jvmup cannot read it", file, n.line, n.attr("name")))
		return model.Repository{}, false
	}
	root, unresolved := s.props.expand(n.attr("root"))
	if root == "" {
		return model.MavenCentral, true
	}
	r, err := repository(n.attr("name"), root)
	if redact.Refused(err) {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: %v", file, n.line, err))
		return model.Repository{}, false
	}
	if unresolved != "" || err != nil {
		if !strings.HasPrefix(root, "file:") {
			s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: Ivy resolver %q has a root jvmup cannot use: %s", file, n.line, n.attr("name"), redact.URL(root)))
		}
		return model.Repository{}, false
	}
	return r, true
}

// credential reads <credentials host="h" realm="r" username="u" passwd="p"/>.
// Ivy keeps one entry per realm and host, the last one read, and sends it,
// on any port of that host, only after a 401 whose challenge names exactly
// that realm (an entry without a realm answers a challenge that names none;
// observed with Ivy 2.5.3 and 2.6.0, and with Groovy 6.0.1's Grape).
func (s *ivySettings) credential(file string, n *node) {
	if n.attr("host") == "" || n.attr("username") == "" {
		return
	}
	values := map[string]string{}
	for _, attr := range []string{"host", "realm", "username", "passwd"} {
		v, unresolved := s.props.expandExact(n.attr(attr))
		if unresolved != "" {
			// The partly expanded value may hold a secret: name the property only.
			s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: Ivy credentials not used: %s of host %q has unresolved %s",
				file, n.line, attr, redact.URL(n.attr("host")), unresolved))
			return
		}
		values[attr] = v
	}
	host := strings.ToLower(strings.TrimSpace(values["host"]))
	if host == "" || values["username"] == "" {
		return
	}
	realm := values["realm"]
	s.credentials = slices.DeleteFunc(s.credentials, func(c model.Credential) bool { return c.Host == host && c.Realm == realm })
	source := filepath.Base(file) + " credentials for host " + host
	if realm != "" {
		source += " and realm " + strconv.Quote(realm)
	}
	s.credentials = append(s.credentials, model.Credential{Host: host, Realm: realm, Username: values["username"], Password: values["passwd"],
		Ivy: true, Source: source})
}

// readIvy returns the dependencies of an ivy.xml file.
func readIvy(file string, p *props) ([]model.Dependency, error) {
	root, err := readXML(file)
	if err != nil {
		return nil, err
	}
	if root.name != "ivy-module" {
		return nil, fmt.Errorf("%s:%d: expected <ivy-module>, found <%s>", file, root.line, root.name)
	}
	org := ""
	var deps []model.Dependency
	for _, c := range root.children {
		switch c.name {
		case "info":
			org = c.attr("organisation")
		case "dependencies":
			for _, d := range c.children {
				if d.name != "dependency" {
					continue // exclude, override, conflict
				}
				conf := d.attr("conf")
				if conf == "" {
					var names []string
					for _, cc := range d.children {
						if cc.name == "conf" && cc.attr("name") != "" {
							names = append(names, cc.attr("name"))
						}
					}
					conf = strings.Join(names, ",")
				}
				if conf == "" {
					conf = c.attr("defaultconf")
				}
				group := d.attr("org")
				if group == "" {
					group = org
				}
				deps = append(deps, ivyDependency(file, d.line, group, d.attr("name"), d.attr("rev"), conf, p))
			}
		}
	}
	return deps, nil
}

func ivyDependency(file string, line int, group, name, rev, conf string, p *props) model.Dependency {
	var bad []string
	for _, f := range []*string{&group, &name, &rev} {
		var unresolved string
		*f, unresolved = p.expand(*f)
		if unresolved != "" {
			bad = append(bad, unresolved)
		}
	}
	d := model.Dependency{Group: group, Artifact: name, Version: rev, Scope: masterConfs(conf),
		Source: &model.Source{File: file, Line: line}}
	switch {
	case len(bad) > 0:
		d.UncheckedReason = "unresolved property " + bad[0]
	case dynamicRevision(rev):
		d.UncheckedReason = "dynamic version"
	}
	return d
}

// masterConfs turns an Ivy conf mapping such as "compile->default;test->*"
// into the module's own configurations: "compile,test".
func masterConfs(conf string) string {
	var out []string
	for _, mapping := range strings.Split(conf, ";") {
		master, _, _ := strings.Cut(mapping, "->")
		for _, c := range strings.Split(master, ",") {
			if c = strings.TrimSpace(c); c != "" {
				out = append(out, c)
			}
		}
	}
	return strings.Join(out, ",")
}

func resolvePath(from, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(filepath.Dir(from), p)
}

// fileURLPath is the local path a file: URL names. On Windows the path of
// file:///C:/x is /C:/x, which names C:\x.
func fileURLPath(u *url.URL, goos string) string {
	p := u.Path
	if goos == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}
