package ant

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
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
	props *props
	// uncertain holds, by name, why the value of an Ivy variable is not
	// certain: it is set under a condition on a variable jvmup cannot see
	// (Ivy also reads Java's system properties), or from one.
	uncertain map[string]string
	repos     []model.Repository
	warnings  []string
	visited   map[string]bool
	// skipCredentials leaves <credentials> unread (jvmup export).
	skipCredentials bool
	credentials     []model.Credential
	// named holds the resolvers by name, ibiblio the repository of each
	// ibiblio resolver jvmup can read and unreadable those it warned
	// about, for following a chain (follow).
	named      map[string]located
	ibiblio    map[*node]model.Repository
	unreadable map[*node]bool
	// routes are the <modules> rules that send modules to a resolver;
	// unread names an included settings file jvmup could not read, whose
	// rules may send any module elsewhere.
	routes []moduleRoute
	unread string
}

// moduleRoute is one <module> of Ivy's <modules>: modules that match go to
// resolver.
type moduleRoute struct {
	organisation, name, revision, matcher, resolver string
	// unresolved is the first property of the attributes that is not
	// defined: the rule may match any module (IvySettings.Route).
	unresolved string
}

// matches reports whether the rule applies to group:artifact:version. A
// missing attribute is "*", which matches anything; the default matcher
// is exactOrRegexp. A matcher jvmup does not know, or a pattern Go cannot
// compile (Java's lookahead), may match, so it matches.
func (r moduleRoute) matches(group, artifact, version string) bool {
	match := func(pattern, value string) bool {
		if pattern == "" || pattern == "*" {
			return true
		}
		switch r.matcher {
		case "exact":
			return pattern == value
		case "", "exactOrRegexp", "regexp":
			if r.matcher != "regexp" && pattern == value {
				return true
			}
			re, err := regexp.Compile(`^(?:` + pattern + `)$`)
			return err != nil || re.MatchString(value)
		case "glob":
			ok, err := path.Match(pattern, value)
			return err != nil || ok
		}
		return true
	}
	return match(r.organisation, group) && match(r.name, artifact) && match(r.revision, version)
}

// rank is the pass in which Ivy's MatcherLookup (2.5.3) offers the rule for
// group:artifact: rules of other matchers first, then exact rules for
// exactly this organisation and module, then exact rules with a "*" in
// either; -1 when it does not offer it. Within a pass, in the order
// written.
func (r moduleRoute) rank(group, artifact string) int {
	if r.matcher != "exact" {
		return 0
	}
	any := func(v string) bool { return v == "" || v == "*" }
	if any(r.organisation) || any(r.name) {
		return 2
	}
	if r.organisation == group && r.name == artifact {
		return 1
	}
	return -1
}

// stockResolvers are the resolvers of Ivy's stock settings files under
// ${ivy.default.settings.dir}, by file (Ivy 2.5.3): public is an ibiblio
// resolver on Maven Central, shared and local are folders on disk, main
// chains shared and public, default chains local and main.
var stockResolvers = map[string][]string{
	"ivysettings.xml":               {"public", "shared", "local", "main", "default"},
	"ivysettings-public.xml":        {"public"},
	"ivysettings-shared.xml":        {"shared"},
	"ivysettings-local.xml":         {"local"},
	"ivysettings-main-chain.xml":    {"main"},
	"ivysettings-default-chain.xml": {"default"},
}

func stockResolver(name string) *node {
	ref := func(to string) *node { return &node{name: "resolver", attrs: map[string]string{"ref": to}} }
	switch name {
	case "public":
		return &node{name: "ibiblio", attrs: map[string]string{"name": name, "m2compatible": "true"}}
	case "main":
		return &node{name: "chain", attrs: map[string]string{"name": name}, children: []*node{ref("shared"), ref("public")}}
	case "default":
		return &node{name: "chain", attrs: map[string]string{"name": name}, children: []*node{ref("local"), ref("main")}}
	}
	return &node{name: "filesystem", attrs: map[string]string{"name": name}}
}

// read collects the Maven-layout repositories an ivysettings file declares.
// Other resolver types use Ivy patterns the model cannot express.
func (s *ivySettings) read(file string) error {
	if s.visited[file] {
		return nil
	}
	if len(s.visited) > 20 {
		s.unreadInclude(file)
		return nil
	}
	s.visited[file] = true
	root, err := readXML(file)
	if err != nil {
		return err
	}
	s.warnings = append(s.warnings, root.warnings...)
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
				if m.name != "module" || m.attr("resolver") == "" {
					continue
				}
				// Ivy expands properties in the attributes
				// (XmlSettingsParser.startElement).
				var r moduleRoute
				for _, a := range []struct {
					to   *string
					name string
				}{{&r.organisation, "organisation"}, {&r.name, "name"}, {&r.revision, "revision"}, {&r.matcher, "matcher"}, {&r.resolver, "resolver"}} {
					v, unresolved := s.props.expand(m.attr(a.name))
					*a.to = v
					if r.unresolved != "" {
						continue
					}
					if why := s.uncertainIn(m.attr(a.name)); why != "" {
						r.unresolved = why
					} else if unresolved != "" {
						r.unresolved = unresolved + ", which is not defined"
					}
				}
				s.routes = append(s.routes, r)
			}
		case c.name == "property":
			// Ivy's variables: a later value replaces an earlier one
			// unless override="false", and ifset and unlessset name
			// variables that must be set or not
			// (XmlSettingsParser.propertyStarted, IvySettings.setVariable).
			name := c.attr("name")
			if name == "" {
				continue
			}
			allowed, unseen := s.setAllowed(c)
			if unseen != "" {
				s.markUncertain(name, "${"+name+"}, which is set depending on "+unseen+", which jvmup cannot see")
				continue
			}
			if !allowed {
				continue
			}
			override := c.attr("override") == "" || strings.EqualFold(c.attr("override"), "true")
			v, unresolved := s.props.expandExact(c.attr("value"))
			switch why := s.uncertainIn(c.attr("value")); {
			case why != "":
				s.markUncertain(name, why)
			case unresolved != "":
				s.markUncertain(name, "${"+name+"}, whose value uses "+unresolved+", which is not defined")
			case override:
				delete(s.uncertain, name)
			}
			s.props.set(name, v, override)
		case c.name == "properties":
			if f := c.attr("file"); f != "" {
				f, _ = s.props.expand(f)
				s.props.addFileOverride(resolvePath(file, f), c.attr("override") == "" || strings.EqualFold(c.attr("override"), "true"))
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

// setAllowed reports whether the ifset and unlessset of a <property> let
// it be set; unseen names a variable they test that jvmup does not know,
// which Java's system properties may set.
func (s *ivySettings) setAllowed(n *node) (allowed bool, unseen string) {
	allowed = true
	if v := n.attr("ifset"); v != "" {
		if _, ok := s.props.lookup(v, true); !ok {
			return false, v
		}
	}
	if v := n.attr("unlessset"); v != "" {
		if _, ok := s.props.lookup(v, true); ok {
			return false, ""
		}
		return false, v
	}
	return allowed, ""
}

func (s *ivySettings) markUncertain(name, why string) {
	if s.uncertain == nil {
		s.uncertain = map[string]string{}
	}
	s.uncertain[name] = why
}

// uncertainIn returns why a ${name} in raw has no certain value, or "".
func (s *ivySettings) uncertainIn(raw string) string {
	for rest := raw; ; {
		i := strings.Index(rest, "${")
		if i < 0 {
			return ""
		}
		j := strings.IndexByte(rest[i:], '}')
		if j < 0 {
			return ""
		}
		if why, ok := s.uncertain[rest[i+2:i+j]]; ok {
			return why
		}
		rest = rest[i+j+1:]
	}
}

// unreadInclude records an included settings file jvmup could not read:
// its <modules> may send any module to another resolver.
func (s *ivySettings) unreadInclude(file string) {
	if s.unread == "" {
		s.unread = redact.URL(file)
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
		}
		for _, name := range stockResolvers[path.Base(raw)] {
			if s.named == nil {
				s.named = map[string]located{}
			}
			n := stockResolver(name)
			s.named[name] = located{"Ivy's " + path.Base(raw), n}
			if n.name == "ibiblio" {
				if s.ibiblio == nil {
					s.ibiblio = map[*node]model.Repository{}
				}
				s.ibiblio[n] = model.MavenCentral
			}
		}
		return
	}
	target, unresolved := s.props.expand(raw)
	if unresolved != "" {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: cannot read included Ivy settings %s: unresolved %s", file, n.line, raw, unresolved))
		s.unreadInclude(raw)
		return
	}
	if n.attr("url") != "" {
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "file" {
			s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: included Ivy settings %s were not read", file, n.line, target))
			s.unreadInclude(target)
			return
		}
		target = fileURLPath(u, runtime.GOOS)
	}
	target = resolvePath(file, target)
	if _, err := os.Stat(target); err != nil {
		s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: included Ivy settings %s not found", file, n.line, target))
		s.unreadInclude(target)
		return
	}
	if err := s.read(target); err != nil {
		s.warnings = append(s.warnings, err.Error())
		s.unreadInclude(target)
	}
}

func (s *ivySettings) readIbiblio(file string, n *node) {
	warned := len(s.warnings)
	r, ok := s.ibiblioRepo(file, n)
	if !ok {
		if len(s.warnings) > warned {
			if s.unreadable == nil {
				s.unreadable = map[*node]bool{}
			}
			s.unreadable[n] = true
		}
		return
	}
	s.repos = addRepository(s.repos, r)
	if s.ibiblio == nil {
		s.ibiblio = map[*node]model.Repository{}
	}
	s.ibiblio[n] = r
}

// follow returns the repositories of the resolver name as Ivy asks them
// for module descriptors: a chain's resolvers in order, the first resolver
// of a dual (its descriptor side; the second gives only artifacts), and
// resolver references. ok is false when there is no resolver of that name;
// incomplete says why Ivy may also ask what jvmup cannot read: a resolver
// jvmup cannot read, or a reference to a resolver nobody defines. Folders
// on disk (filesystem, an ibiblio on file:) are not searched.
func (s *ivySettings) follow(name string) (repos []model.Repository, ok bool, incomplete string) {
	seen := map[string]bool{}
	gap := func(format string, args ...any) {
		if incomplete == "" {
			incomplete = fmt.Sprintf(format, args...)
		}
	}
	var walk func(name string) bool
	var resolver func(n *node)
	resolver = func(n *node) {
		switch n.name {
		case "ibiblio":
			if r, ok := s.ibiblio[n]; ok {
				repos = addRepository(repos, r)
			} else if s.unreadable[n] {
				gap("Ivy resolver %q in the chain uses a layout or root jvmup cannot read", n.attr("name"))
			}
		case "chain":
			for _, c := range n.children {
				resolver(c)
			}
		case "dual":
			for _, c := range n.children {
				resolver(c)
				break
			}
		case "resolver":
			if ref := n.attr("ref"); !walk(ref) {
				gap("the chain refers to Ivy resolver %q, which the settings do not define", ref)
			}
		case "filesystem":
		default:
			gap("Ivy resolver %q (%s) in the chain uses a layout jvmup cannot read", n.attr("name"), n.name)
		}
	}
	walk = func(name string) bool {
		if seen[name] {
			return true
		}
		seen[name] = true
		l, ok := s.named[name]
		if !ok {
			return false
		}
		resolver(l.n)
		return true
	}
	ok = walk(name)
	return repos, ok, incomplete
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
	// Ivy keys its entries by the host as written, case and all
	// (CredentialsStore), and looks a URL's host up that way (#111).
	host := strings.TrimSpace(values["host"])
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
	if len(root.warnings) > 0 {
		return nil, errors.New(root.warnings[0])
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
