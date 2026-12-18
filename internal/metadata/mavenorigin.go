package metadata

import (
	"encoding/xml"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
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
// DefaultRepositorySystemSessionFactory): when Wagon is the transport
// (s.mavenTransport), it also sends the <httpConfiguration> headers of all
// and GET requests; for Maven 3.10, how server credentials are scoped to
// the origins declared for their ID. version is the Maven version, "" if
// not known (taken as a current Maven); env is the environment of the
// Maven that runs the build (forBuild), with that version.
func (s *settings) mavenSession(dir string, env mavenEnv) {
	version := env.version
	props := s.mavenProperties(dir, env)
	if s.mavenTransport.kind == transportWagon {
		for i := range s.Servers {
			s.Servers[i] = s.Servers[i].withWagon()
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
	s.repositoryOrigins = readsRepositoryOrigins(version)
	s.origins = s.declaredOrigins()
}

// originScoped reports whether the Maven of this version scopes server
// credentials to origins: Maven 3.10 (from 3.10.0; observed with 3.10.2
// and 3.10.3, not in 3.9.16) and Maven 4 from 4.0.0-rc-7 (observed with
// rc-7; the code is not in rc-6).
func originScoped(mavenVersion string) bool {
	if mavenVersion == "" {
		return true
	}
	if version.Compare(mavenVersion, "4.0.0-alpha") >= 0 {
		return version.Compare(mavenVersion, "4.0.0-rc-7") >= 0
	}
	return version.Compare(mavenVersion, "3.10.0-alpha") >= 0
}

// readsRepositoryOrigins reports whether the Maven of this version, which
// scopes credentials to origins, reads a server's <repositoryOrigins>:
// Maven 3.10 does; Maven 4.0.0-rc-7 has no such element (its settings
// builder reports a problem and goes on without it).
func readsRepositoryOrigins(mavenVersion string) bool {
	return mavenVersion == "" || version.Compare(mavenVersion, "4.0.0-alpha") < 0
}

// mavenProperties are the properties Maven's repository session reads its
// options from, a later source winning: the properties of the settings
// profiles that are requested (named in <activeProfiles> or with -P, or
// active by default and not turned off with -P), the -D options Maven's
// JVM starts with (mavenStartProperties), then those of .mvn/maven.config
// and MAVEN_ARGS. Without a project folder (a saved model without its
// root) only the environment's options are read.
func (s *settings) mavenProperties(dir string, env mavenEnv) map[string]string {
	inv := MavenInvocation{Args: env.envArgValues(""), JVMProperties: map[string]string{}}
	if dir != "" {
		inv = readMavenInvocation(dir, env)
	} else {
		for k, v := range mavenStartProperties("", env) {
			inv.JVMProperties[k] = v.value
		}
	}
	args := append(slices.Clone(inv.Config), inv.Args...)
	props := s.profileProperties(args, env.version)
	maps.Copy(props, inv.JVMProperties)
	for _, name := range []string{"maven.resolver.transport", "maven.repository.credentialScope"} {
		if v, ok := defineOption(args, name); ok {
			props[name] = v
		}
	}
	return props
}

// profileProperties are the properties of the settings profiles Maven's
// repository session takes its configuration from, a later profile
// winning: those named in <activeProfiles> or with -P in args, and those
// active by default that -P does not turn off (getPropertiesFromRequestedProfiles
// of Maven 3.10.3 and 4.0.0-rc-7). They come before the system
// properties and the -D options, which win. Maven 3.9 (mavenVersion
// before 3.10) takes no profile active by default, and no Maven takes a
// profile that a property activates, although both are active for the
// build (observed through a logging server: a maxRedirects option in
// such a profile was not followed by Maven 3.9.16, 3.10.3 and
// 4.0.0-rc-7 for <activation><property>, by 3.9.16 for
// <activeByDefault>, and was by 3.10.3 and 4.0.0-rc-7 for
// <activeByDefault> and by 3.9.16 for <activeProfiles>) (#153).
func (s *settings) profileProperties(args []string, mavenVersion string) map[string]string {
	byDefault := mavenVersion == "" || version.Compare(mavenVersion, "3.10.0-alpha") >= 0
	active, inactive := profileOptions(args)
	for _, id := range s.ActiveProfiles {
		active[strings.TrimSpace(id)] = true
	}
	props := map[string]string{}
	for _, p := range s.Profiles {
		id := strings.TrimSpace(p.ID)
		if !active[id] && (inactive[id] || !byDefault || strings.TrimSpace(p.Activation.ActiveByDefault) != "true") {
			continue
		}
		for _, e := range p.Properties.Entries {
			props[e.XMLName.Local] = strings.TrimSpace(e.Value)
		}
	}
	return props
}

// mavenProfileArgs are the arguments of .mvn/maven.config and MAVEN_ARGS
// as the Maven of that version reads them, for their -P options.
func mavenProfileArgs(dir string, env mavenEnv) []string {
	if dir == "" {
		return nil
	}
	inv := readMavenInvocation(dir, env)
	return append(slices.Clone(inv.Config), inv.Args...)
}

// resolverProfileProperties are the properties of the requested settings
// profiles (profileProperties) that configure Maven's resolver:
// aether.* and maven.resolver.transport. Maven 3.9, 3.10 and 4 read them
// there, below the system properties and -D options (observed with
// 3.9.11, 3.10.3 and 4.0.0-rc-7 for useSystemProperties and
// credentialEncoding).
func (s *settings) resolverProfileProperties(dir string, env mavenEnv) map[string]string {
	props := s.profileProperties(mavenProfileArgs(dir, env), env.version)
	maps.DeleteFunc(props, func(k, _ string) bool { return !resolverKey(k) })
	return props
}

// resolverKey reports whether a property configures maven-resolver in a
// way jvmup follows.
func resolverKey(k string) bool {
	return strings.HasPrefix(k, "aether.") || k == "maven.resolver.transport"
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
	if s.repositoryOrigins {
		for _, v := range s.Servers {
			for _, o := range v.RepositoryOrigins {
				add(v.ID, strings.TrimSpace(o))
			}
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

// originRefusal says why Maven 3.10 (or 4) does not send the username and
// password of server v to u, "" when it does.
func (s *settings) originRefusal(v server, u *url.URL) string {
	if s.credentialScope == "" || s.credentialScope == scopeID || v.Username == "" {
		return ""
	}
	target := requestOrigin(u)
	name := serverName(v)
	if declared := s.origins[v.ID]; len(declared) > 0 {
		if slices.Contains(declared, target) {
			return ""
		}
		fix := "add " + target + " to the server's <repositoryOrigins>, or set maven.repository.credentialScope=id"
		if !s.repositoryOrigins {
			fix = "set maven.repository.credentialScope=id (Maven 4 does not read <repositoryOrigins>)"
		}
		return name + ": Maven does not send its username and password to " + target + ", as the origins declared for this ID are " +
			strings.Join(declared, ", ") + "; " + fix
	}
	if s.credentialScope == scopeStrict {
		fix := "; add " + target + " to the server's <repositoryOrigins>"
		if !s.repositoryOrigins {
			fix = "; declare a repository or mirror with this ID in the settings (Maven 4 does not read <repositoryOrigins>)"
		}
		return name + ": Maven does not send its username and password to " + target + " with maven.repository.credentialScope=strict, as no origin is declared for this ID" + fix
	}
	return ""
}

// originWarning is the warning Maven 3.10 (or 4) logs when it sends the
// username and password of server v to u in its default origin scope, as
// no origin is declared for the server's ID; "" when it does not warn
// (observed with Maven 3.10.3 and 4.0.0-rc-7, once per ID and origin).
func (s *settings) originWarning(v server, u *url.URL) string {
	if s.credentialScope != scopeOrigin || v.Username == "" || len(s.origins[v.ID]) > 0 {
		return ""
	}
	target := requestOrigin(u)
	declared := "no repository or mirror with this ID is declared in the settings and the server declares no <repositoryOrigins>"
	fix := "add " + target + " to the server's <repositoryOrigins> to bind them there, or set maven.repository.credentialScope=strict to refuse them"
	if !s.repositoryOrigins {
		declared = "no repository or mirror with this ID is declared in the settings"
		fix = "set maven.repository.credentialScope=strict to refuse them"
	}
	return serverName(v) + ": Maven sends its username and password to " + target + " and warns, as " + declared + "; jvmup sends them too; " + fix
}

// serverName names settings.xml server v, and its file when known, in
// messages.
func serverName(v server) string {
	name := "settings.xml server " + v.ID
	if v.file != "" {
		name += " (" + v.file + ")"
	}
	return name
}

// withWagon is server v as Wagon reads it: Wagon sets the
// <httpConfiguration> headers after <httpHeaders>, a GET request's after
// those of all requests (observed with Maven 3.5.4, 3.6.x, 3.8.8 and
// 3.10.3 with maven.resolver.transport=wagon, and with 3.10.3 and
// 4.0.0-rc-7 for a repository whose URL has a query, which they read with
// Wagon: wagonReads) (#167).
func (v server) withWagon() server {
	if v.unresolved == "" {
		v.unresolved = v.wagonUnresolved
	}
	if len(v.wagonHeaders) == 0 {
		return v
	}
	headers := maps.Clone(v.headers)
	if headers == nil {
		headers = map[string]string{}
	}
	maps.Copy(headers, v.wagonHeaders)
	v.headers = headers
	if v.literal == "" {
		v.literal = v.wagonLiteral
	}
	return v
}

// wagonReads reports whether Maven reads repo with Wagon while its own
// transport is another one: a repository whose URL has a query or a
// fragment, which the native transport of Maven 3.10 and of Maven 4 from
// rc-6 refuses (mavenTransport.forURL, wire.forRepository) (#167).
func (s *settings) wagonReads(repo model.Repository) bool {
	q := s.mavenTransport.query
	return s.tool == "maven" && s.mavenTransport.kind != transportWagon && q != nil && q.kind == transportWagon && repoHasQuery(repo)
}
