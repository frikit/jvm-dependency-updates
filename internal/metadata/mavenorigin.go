package metadata

import (
	"encoding/xml"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// settingsProfile is a settings.xml <profile>, as far as Maven's repository
// session uses it: its properties, and its repositories when
// <activeProfiles> names it.
type settingsProfile struct {
	ID         string `xml:"id"`
	Activation struct {
		ActiveByDefault string `xml:"activeByDefault"`
	} `xml:"activation"`
	Repositories       []settingsRepository `xml:"repositories>repository"`
	PluginRepositories []settingsRepository `xml:"pluginRepositories>pluginRepository"`
	Properties         struct {
		Entries []struct {
			XMLName xml.Name
			Value   string `xml:",chardata"`
		} `xml:",any"`
	} `xml:"properties"`
}

type settingsRepository struct {
	ID  string `xml:"id"`
	URL string `xml:"url"`
}

func (p *settingsProfile) interpolate(home string) {
	fields := []*string{&p.ID, &p.Activation.ActiveByDefault}
	for i := range p.Repositories {
		fields = append(fields, &p.Repositories[i].ID, &p.Repositories[i].URL)
	}
	for i := range p.PluginRepositories {
		fields = append(fields, &p.PluginRepositories[i].ID, &p.PluginRepositories[i].URL)
	}
	for i := range p.Properties.Entries {
		fields = append(fields, &p.Properties.Entries[i].Value)
	}
	interpolate(home, fields...)
}

// Values of maven.repository.credentialScope (Maven 3.10.0 and later).
const (
	scopeOrigin = "origin"
	scopeStrict = "strict"
	scopeID     = "id"
)

// mavenSession sets what Maven's repository session takes from the
// settings and the session's properties (Maven's
// DefaultRepositorySystemSessionFactory): whether Wagon is the transport,
// which then also sends the <httpConfiguration> headers of all and GET
// requests, and, for Maven 3.10, how server credentials are scoped to
// the origins declared for their ID. version is the Maven version, "" if
// not known (taken as a current Maven).
func (s *settings) mavenSession(dir, version string) {
	props := s.mavenProperties(dir, version)
	if wagonTransport(version, props["maven.resolver.transport"]) {
		for i := range s.Servers {
			v := &s.Servers[i]
			if v.unresolved == "" {
				v.unresolved = v.wagonUnresolved
			}
			if len(v.wagonHeaders) == 0 {
				continue
			}
			// Wagon sets the <httpConfiguration> headers after
			// <httpHeaders>, a GET request's after those of all requests
			// (observed with Maven 3.5.4, 3.6.x, 3.8.8 and 3.10.3 with
			// maven.resolver.transport=wagon).
			headers := maps.Clone(v.headers)
			if headers == nil {
				headers = map[string]string{}
			}
			maps.Copy(headers, v.wagonHeaders)
			v.headers = headers
			if v.literal == "" {
				v.literal = v.wagonLiteral
			}
		}
	}
	if !originScoped(version) {
		return
	}
	s.credentialScope = scopeOrigin
	switch scope := props["maven.repository.credentialScope"]; scope {
	case scopeStrict, scopeID:
		s.credentialScope = scope
	}
	s.origins = s.declaredOrigins()
}

// wagonTransport reports whether the Maven of this version reaches
// repositories with Wagon: Maven before 3.9 always does, Maven 3.9 and
// later when maven.resolver.transport is wagon.
func wagonTransport(mavenVersion, transport string) bool {
	if mavenVersion != "" && version.Compare(mavenVersion, "3.9.0") < 0 {
		return true
	}
	return transport == "wagon"
}

// originScoped reports whether the Maven of this version scopes server
// credentials to origins: Maven 3.10 (from 3.10.0; observed with 3.10.2
// and 3.10.3, not in 3.9.16). Maven 4 is not known to.
func originScoped(mavenVersion string) bool {
	if mavenVersion == "" {
		return true
	}
	return version.Compare(mavenVersion, "3.10.0-alpha") >= 0 && version.Compare(mavenVersion, "4.0.0-alpha") < 0
}

// mavenProperties are the properties Maven's repository session reads its
// options from, a later source winning: the properties of the settings
// profiles that are requested (named in <activeProfiles> or with -P, or
// active by default and not turned off with -P), the -D options of
// .mvn/jvm.config and MAVEN_OPTS, then those of .mvn/maven.config and
// MAVEN_ARGS.
func (s *settings) mavenProperties(dir, mavenVersion string) map[string]string {
	inv := MavenInvocation{JVMProperties: map[string]string{}}
	if dir != "" {
		env := defaultMavenEnv
		env.version = mavenVersion
		inv = readMavenInvocation(dir, env)
	}
	args := append(slices.Clone(inv.Config), inv.Args...)
	active, inactive := profileOptions(args)
	for _, id := range s.ActiveProfiles {
		active[strings.TrimSpace(id)] = true
	}
	props := map[string]string{}
	for _, p := range s.Profiles {
		id := strings.TrimSpace(p.ID)
		if !active[id] && (inactive[id] || strings.TrimSpace(p.Activation.ActiveByDefault) != "true") {
			continue
		}
		for _, e := range p.Properties.Entries {
			props[e.XMLName.Local] = strings.TrimSpace(e.Value)
		}
	}
	maps.Copy(props, inv.JVMProperties)
	for _, name := range []string{"maven.resolver.transport", "maven.repository.credentialScope"} {
		if v, ok := defineOption(args, name); ok {
			props[name] = v
		}
	}
	return props
}

// profileOptions returns the profile ids that -P turns on and off: a
// comma-separated list where ! or - turns a profile off and + or ? (an
// optional profile) turns it on.
func profileOptions(args []string) (active, inactive map[string]bool) {
	active, inactive = map[string]bool{}, map[string]bool{}
	for i := 0; i < len(args); i++ {
		list, inline, ok := mavenOption(args[i], "P", "activate-profiles")
		if !ok {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				continue
			}
			i++
			list = args[i]
		}
		for _, id := range strings.Split(list, ",") {
			id = strings.TrimSpace(id)
			switch {
			case id == "":
			case strings.HasPrefix(id, "!") || strings.HasPrefix(id, "-"):
				inactive[strings.TrimLeft(id[1:], "?")] = true
			default:
				active[strings.TrimLeft(strings.TrimPrefix(id, "+"), "?")] = true
			}
		}
	}
	return active, inactive
}

// centralURL is the repository Maven adds as central when the settings
// declare none.
const centralURL = "https://repo.maven.apache.org/maven2"

// declaredOrigins returns, per server ID, the origins Maven 3.10 binds its
// credentials to: those of the mirrors with that ID, of the repositories
// and plugin repositories of the settings profiles <activeProfiles> names
// (Maven adds central unless one of them is central), and the server's
// <repositoryOrigins>.
func (s *settings) declaredOrigins() map[string][]string {
	origins := map[string][]string{}
	add := func(id, u string) {
		if o := mavenOrigin(u); o != "" && id != "" && !slices.Contains(origins[id], o) {
			origins[id] = append(origins[id], o)
		}
	}
	for _, m := range s.Mirrors {
		if m.unresolved == "" {
			add(strings.TrimSpace(m.ID), strings.TrimSpace(m.URL))
		}
	}
	active := map[string]bool{}
	for _, id := range s.ActiveProfiles {
		active[strings.TrimSpace(id)] = true
	}
	var repos, pluginRepos []settingsRepository
	for _, p := range s.Profiles {
		if active[strings.TrimSpace(p.ID)] {
			repos = append(repos, p.Repositories...)
			pluginRepos = append(pluginRepos, p.PluginRepositories...)
		}
	}
	for _, list := range [][]settingsRepository{repos, pluginRepos} {
		central := false
		for _, r := range list {
			id := strings.TrimSpace(r.ID)
			central = central || id == "central"
			add(id, strings.TrimSpace(r.URL))
		}
		if !central {
			add("central", centralURL)
		}
	}
	for _, v := range s.Servers {
		for _, o := range v.RepositoryOrigins {
			add(v.ID, strings.TrimSpace(o))
		}
	}
	return origins
}

// mavenOrigin is the origin of u as Maven 3.10 compares it
// (OriginBoundAuthenticationSelector.originOf): scheme://host[:port] in
// lower case, without the default port of http and https; "" when u has no
// scheme or host.
func mavenOrigin(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Scheme == "" || p.Hostname() == "" {
		return ""
	}
	return requestOrigin(p)
}

func requestOrigin(p *url.URL) string {
	scheme, host, port := strings.ToLower(p.Scheme), strings.ToLower(p.Hostname()), p.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "" || scheme == "http" && port == "80" || scheme == "https" && port == "443" {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + port
}

// originRefusal says why Maven 3.10 does not send the username and
// password of server v to u, "" when it does.
func (s *settings) originRefusal(v server, u *url.URL) string {
	if s.credentialScope == "" || s.credentialScope == scopeID || v.Username == "" {
		return ""
	}
	target := requestOrigin(u)
	name := "settings.xml server " + v.ID
	if v.file != "" {
		name += " (" + v.file + ")"
	}
	if declared := s.origins[v.ID]; len(declared) > 0 {
		if slices.Contains(declared, target) {
			return ""
		}
		return name + ": Maven does not send its username and password to " + target + ", as the origins declared for this ID are " +
			strings.Join(declared, ", ") + "; add " + target + " to the server's <repositoryOrigins>, or set maven.repository.credentialScope=id"
	}
	if s.credentialScope == scopeStrict {
		return name + ": Maven does not send its username and password to " + target + " with maven.repository.credentialScope=strict, as no origin is declared for this ID; add " +
			target + " to the server's <repositoryOrigins>"
	}
	return ""
}
