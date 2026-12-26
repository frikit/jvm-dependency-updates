package scripts

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// JBang's repository aliases (DependencyUtil.aliasToRepos).
var jbangAliases = map[string]string{
	"mavencentral":             "https://repo.maven.apache.org/maven2/",
	"central":                  "https://repo.maven.apache.org/maven2/",
	"jbossorg":                 "https://repository.jboss.org/nexus/content/groups/public/",
	"redhat":                   "https://maven.repository.redhat.com/ga/",
	"jcenter":                  "https://jcenter.bintray.com/",
	"google":                   "https://maven.google.com/",
	"google-central":           "https://maven-central.storage-download.googleapis.com/maven2/",
	"jitpack":                  "https://jitpack.io/",
	"sponge":                   "https://repo.spongepowered.org/maven",
	"central-portal-snapshots": "https://central.sonatype.com/repository/maven-snapshots/",
	"sonatype-snapshots":       "https://oss.sonatype.org/content/repositories/snapshots",
	"s01sonatype-snapshots":    "https://s01.oss.sonatype.org/content/repositories/snapshots",
	"spring-snapshot":          "https://repo.spring.io/snapshot",
	"spring-milestone":         "https://repo.spring.io/milestone",
	"jogamp":                   "https://jogamp.org/deployment/maven",
	"mvnpm":                    "https://repo.mvnpm.org/maven2",
}

var centralURLs = map[string]bool{
	"https://repo1.maven.org/maven2":       true,
	"http://repo1.maven.org/maven2":        true,
	"https://repo.maven.apache.org/maven2": true,
	"http://repo.maven.apache.org/maven2":  true,
}

// errUnrecognised is repository's error for local or unknown locations.
var errUnrecognised = errors.New("unrecognised repository")

// repository builds a Maven repository without user information. It fails with
// errUnrecognised for local or unknown locations, and with a
// *redact.RefusedError for a URL whose host a password would give.
func repository(id, raw string) (model.Repository, error) {
	return repositoryAs(id, raw, true)
}

// repositoryAs is repository; asCentral false keeps a Maven Central URL as
// written, under id.
func repositoryAs(id, raw string, asCentral bool) (model.Repository, error) {
	u, err := redact.Repository(raw)
	if redact.Refused(err) {
		return model.Repository{}, err
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return model.Repository{}, errUnrecognised
	}
	if asCentral && centralURLs[strings.TrimSuffix(u.String(), "/")] {
		return model.MavenCentral, nil
	}
	if id == "" || strings.Contains(id, "@") || strings.Contains(id, "/") {
		id = extract.HostID(u)
	}
	return model.Repository{ID: id, URL: u.String()}, nil
}

// dynamic reports Ivy/Grape selectors that pick a version at resolution time.
func dynamic(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if v == "*" || strings.HasPrefix(v, "latest.") || strings.HasSuffix(v, "+") {
		return true
	}
	return strings.ContainsAny(v[:1], "[]()") || strings.ContainsAny(v[len(v)-1:], "[]()")
}

// --- JBang ---

// directiveLine follows JBang: the directive starts at column 0 and a
// trailing " // comment" is dropped.
var directiveLine = regexp.MustCompile(`^//(DEPS|REPOS)(?:\s+(.*?))?(?:\s//\s.*)?$`)

// tokens splits on spaces, tabs, commas and semicolons; quotes group.
var tokenPattern = regexp.MustCompile(`[^\s;,"']+|"([^"]*)"|'([^']*)'`)

func tokens(s string) []string {
	var out []string
	for _, m := range tokenPattern.FindAllStringSubmatch(s, -1) {
		switch {
		case m[1] != "":
			out = append(out, m[1])
		case m[2] != "":
			out = append(out, m[2])
		default:
			out = append(out, m[0])
		}
	}
	return out
}

var gavPattern = regexp.MustCompile(`^([a-zA-Z0-9_.-]*):([a-zA-Z0-9_.-]*)(?::([^:@]*)(?::([^@]*))?)?(?:@(.*))?$`)
var propertyRef = regexp.MustCompile(`\$\{[^}]*\}`)

func (s *script) jbang() error {
	urlDeps := false
	for i, line := range strings.Split(s.src, "\n") {
		m := directiveLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, tok := range tokens(m[2]) {
			if m[1] == "REPOS" {
				s.jbangRepo(tok, i+1)
			} else if s.jbangDep(tok, i+1) {
				urlDeps = true
			}
		}
	}
	// JBang also reads @Grab and @GrabResolver, with its own repository rules.
	sc := newScanner(s.src, !strings.HasSuffix(s.file, ".java") && !strings.HasSuffix(s.file, ".jsh"))
	anns, err := sc.annotations("Grab", "GrabResolver")
	if err != nil {
		return err
	}
	for _, a := range anns {
		if a.name == "GrabResolver" {
			name, root, ok := resolverOf(a)
			if !ok {
				continue
			}
			if name == root {
				s.jbangRepo(root, a.line)
			} else {
				s.jbangRepo(name+"="+root, a.line)
			}
			continue
		}
		c, tmpl := grabOf(a, "")
		s.coordinate(c, tmpl, a.line)
	}
	// Managed versions: JBang allows one BOM, declared first.
	bom := ""
	for _, d := range s.deps {
		if d.Kind == model.KindBOM && bom == "" {
			bom = d.Group + ":" + d.Artifact
		}
	}
	for i := range s.deps {
		d := &s.deps[i]
		if d.Version == "" && d.UncheckedReason == "" && bom != "" && d.Kind != model.KindBOM {
			d.ManagedBy = "bom " + bom
		}
	}
	if len(s.declaredRepos) == 0 {
		s.repos = append([]model.Repository{model.MavenCentral}, s.repos...)
	}
	if urlDeps {
		s.addRepo(model.Repository{ID: "jitpack", URL: jbangAliases["jitpack"]})
	}
	// JBang's JVM reads them, with the options of its launcher (#173),
	// through its own maven-resolver, which does not follow what Kotlin's
	// does (#181).
	for i := range s.repos {
		s.repos[i].Client = model.ClientJBang
	}
	return nil
}

// jbangDep adds one //DEPS entry; it reports whether it was a URL that
// JBang resolves through JitPack.
func (s *script) jbangDep(tok string, line int) bool {
	if strings.Contains(tok, "://") {
		s.deps = append(s.deps, model.Dependency{Artifact: redact.URL(tok), Source: s.source(line), UncheckedReason: "URL dependency resolved through JitPack"})
		return true
	}
	// ${prop:default} may contain colons: hide references while matching.
	refs := propertyRef.FindAllString(tok, -1)
	masked := propertyRef.ReplaceAllString(tok, "\x00")
	m := gavPattern.FindStringSubmatch(masked)
	if m == nil || m[1] == "" || m[2] == "" {
		s.deps = append(s.deps, model.Dependency{Artifact: tok, Source: s.source(line), UncheckedReason: "not a Maven coordinate"})
		return false
	}
	unmask := func(v string) string {
		for _, r := range refs {
			v = strings.Replace(v, "\x00", r, 1)
		}
		return v
	}
	c := coordinate{group: unmask(m[1]), artifact: unmask(m[2]), version: unmask(m[3]), ext: m[5]}
	s.coordinate(c, false, line)
	return false
}

func (s *script) jbangRepo(tok string, line int) {
	s.declaredRepos = append(s.declaredRepos, tok)
	id, ref := "", tok
	if eq := strings.IndexByte(tok, '='); eq > 0 {
		if proto := strings.Index(tok, "://"); proto < 0 || eq < proto {
			id, ref = tok[:eq], tok[eq+1:]
		}
	}
	if u, ok := jbangAliases[strings.ToLower(ref)]; ok {
		if id == "" {
			id = strings.ToLower(ref)
		}
		ref = u
	}
	if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../") || strings.HasPrefix(ref, "file:") {
		s.warn(line, "local repository %s is not checked", ref)
		return
	}
	// JBang sends the user and password written into the URL, unless a
	// settings.xml server gives the repository's (observed with JBang
	// 0.145.0), to the URL as written: a repository with them stays as
	// declared, also on a Maven Central URL, and extract.MoveUserinfo takes
	// them out of the model.
	_, _, _, hasUserinfo := redact.SplitUserinfo(strings.TrimSpace(ref))
	r, err := repositoryAs(id, ref, !hasUserinfo)
	if redact.Refused(err) {
		s.warn(line, "%v", err)
		return
	}
	if err != nil {
		s.warn(line, "unrecognised repository %s", redact.URL(ref))
		return
	}
	r.URL = extract.WithUserinfo(r.URL, ref)
	s.addRepo(r)
}

// --- shared coordinate handling ---

type coordinate struct{ group, artifact, version, classifier, ext string }

// coordinate adds a dependency. Selectors the core does not recognise as
// dynamic (Grape's "*", latest.milestone, ]1.0,2.0]) are marked here.
func (s *script) coordinate(c coordinate, template bool, line int) {
	d := model.Dependency{Group: c.group, Artifact: c.artifact, Version: c.version, Source: s.source(line)}
	if c.ext == "pom" {
		d.Kind = model.KindBOM
	}
	switch {
	case template:
		d.UncheckedReason = "coordinate uses string interpolation"
	case strings.Contains(c.group+c.artifact+c.version, "${"):
		d.UncheckedReason = "version uses a property: " + propertyRef.FindString(c.group+c.artifact+c.version)
	case dynamic(c.version) && !version.IsDynamic(c.version):
		d.UncheckedReason = "dynamic version"
	}
	s.deps = append(s.deps, d)
}

// grabOf reads @Grab('g:m:v'), @Grab('g#m;v') or the named form.
func grabOf(a annotation, defaultVersion string) (coordinate, bool) {
	template := false
	if lits := a.positional("value"); len(lits) > 0 {
		template = lits[0].template
		return parseGrab(lits[0].value, defaultVersion), template
	}
	var c coordinate
	for _, f := range []struct {
		field *string
		names []string
	}{
		{&c.group, []string{"group", "groupId", "organisation", "organization", "org"}},
		{&c.artifact, []string{"module", "artifactId", "artifact"}},
		{&c.version, []string{"version", "revision", "rev"}},
		{&c.classifier, []string{"classifier"}},
		{&c.ext, []string{"ext", "type"}},
	} {
		if l, ok := a.named(f.names...); ok {
			*f.field = l.value
			template = template || l.template
		}
	}
	if c.version == "" {
		c.version = defaultVersion
	}
	return c, template
}

var grabAttribute = regexp.MustCompile(`^[a-zA-Z0-9]+=[a-zA-Z0-9.*\[\]\-(),]*$`)

// parseGrab follows Groovy's GrapeUtil: trailing ;key=value attributes are
// dropped, the Ivy form group#module;version becomes group:module:version.
func parseGrab(s, defaultVersion string) coordinate {
	for {
		semi := strings.LastIndexByte(s, ';')
		if !grabAttribute.MatchString(s[semi+1:]) {
			break
		}
		if semi < 0 {
			s = ""
			break
		}
		s = s[:semi]
	}
	s = strings.NewReplacer("#", ":", ";", ":").Replace(s)
	var c coordinate
	s, c.ext, _ = strings.Cut(s, "@")
	parts := strings.Split(s, ":")
	c.version = defaultVersion
	for i, field := range []*string{&c.group, &c.artifact, &c.version, &c.classifier} {
		if i < len(parts) {
			*field = parts[i]
		}
	}
	return c
}

// resolverOf reads @GrabResolver('url') or @GrabResolver(name=, root=).
func resolverOf(a annotation) (name, root string, ok bool) {
	if lits := a.positional("value"); len(lits) > 0 && lits[0].value != "" {
		return lits[0].value, lits[0].value, true
	}
	n, _ := a.named("name")
	r, ok := a.named("root")
	if !ok {
		return "", "", false
	}
	if n.value == "" {
		n.value = r.value
	}
	return n.value, r.value, true
}

// --- Groovy Grape ---

func (s *script) grape(g *grapeState) error {
	anns, err := newScanner(s.src, true).annotations("Grab", "GrabResolver")
	if err != nil {
		return err
	}
	for _, a := range anns {
		if a.name == "GrabResolver" {
			name, root, ok := resolverOf(a)
			if !ok {
				continue
			}
			s.declaredRepos = append(s.declaredRepos, root)
			if v, ok := a.raw("m2Compatible"); ok && v == "false" {
				s.warn(a.line, "resolver %s uses the Ivy layout; jvmup cannot read it", redact.URL(root))
				continue
			}
			r, err := repository(name, root)
			if redact.Refused(err) {
				s.warn(a.line, "%v", err)
				continue
			}
			if err != nil {
				if !strings.HasPrefix(root, "file:") {
					s.warn(a.line, "unrecognised resolver root %s", redact.URL(root))
				}
				continue
			}
			s.addRepo(r)
			continue
		}
		// Grape takes the newest version when none is given.
		c, tmpl := grabOf(a, "*")
		s.coordinate(c, tmpl, a.line)
	}
	// @GrabResolver adds to the resolvers of Grape's settings: Maven
	// Central with Groovy's defaults (defaultGrapeConfig.xml), else those
	// of the user's settings file.
	base := g.repositories()
	for _, r := range base {
		s.repos = without(s.repos, r)
	}
	s.repos = append(base, s.repos...)
	s.incomplete = g.incomplete
	// A grab the settings' <modules> send to another resolver is asked of
	// that resolver alone, which jvmup does not follow.
	for i := range s.deps {
		d := &s.deps[i]
		if d.UncheckedReason != "" {
			continue
		}
		if g.engine != "" {
			d.UncheckedReason = g.engine
			continue
		}
		switch r, unknown := g.route(d.Group, d.Artifact, d.Version); {
		case unknown != "":
			d.UncheckedReason = "Grape's settings may send this module to another Ivy resolver: " + unknown
		case r != "":
			d.UncheckedReason = "Grape's settings send this module to Ivy resolver " + strconv.Quote(r) + " (<modules>), which jvmup does not follow"
		}
	}
	// Grape reads them through Ivy and the JDK's Basic authentication,
	// which follows the challenge's charset and sends no userinfo (observed
	// with Groovy 6.0.1, also with Apache HttpClient on its class path);
	// JBang and Kotlin scripts do neither.
	for i := range s.repos {
		s.repos[i].Client = model.ClientIvy
	}
	return nil
}

func without(list []model.Repository, r model.Repository) []model.Repository {
	var out []model.Repository
	for _, x := range list {
		if x != r {
			out = append(out, x)
		}
	}
	return out
}

// --- Kotlin scripting ---

func (s *script) kotlin() error {
	sc := newScanner(s.src, true)
	sc.kotlin = true
	anns, err := sc.annotations("DependsOn", "Repository")
	if err != nil {
		return err
	}
	urlRepos := false
	for _, a := range anns {
		var login kotlinLogin
		id := ""
		if a.name == "Repository" {
			id = kotlinRepositoryID(a)
			if s.logins != nil {
				login = kotlinLoginOf(a)
			}
		}
		for _, l := range a.positional("artifactsCoordinates", "repositoriesCoordinates") {
			if a.name == "Repository" {
				// MavenDependenciesResolver accepts anything java.net.URL
				// parses; any such repository replaces Maven Central.
				written := l.value
				l.value = strings.TrimFunc(written, func(r rune) bool { return r <= ' ' }) // as java.net.URL does (#245)
				u, err := url.Parse(l.value)
				if err != nil || u.Scheme == "" || len(u.Scheme) == 1 {
					if strings.Contains(l.value, "://") {
						s.warn(a.line, "jvmup cannot read the URL of this @file:Repository and does not ask it")
					}
					continue // a local directory, for the file-system resolver
				}
				urlRepos = true
				s.declaredRepos = append(s.declaredRepos, l.value)
				// Its resolver sends the user and password written into the
				// URL, as JBang's does (jbangRepo; observed with 2.5.0) (#240).
				_, _, _, hasUserinfo := redact.SplitUserinfo(strings.TrimSpace(l.value))
				login := login
				if r, err := repositoryAs("", l.value, !hasUserinfo && id == "" && login == kotlinLogin{}); err == nil && !l.template {
					if id != "" {
						r.ID = id
					} else if l.value != written && !hasUserinfo && login == (kotlinLogin{}) && r != model.MavenCentral {
						login.noServer = true
					}
					if login.why != "" {
						s.warn(a.line, "repository %s: %s%s", redact.URL(r.URL), noKotlinLogin, login.why)
					}
					s.logins.give(&r, login)
					r.URL = extract.WithUserinfo(r.URL, l.value)
					// The same URL with another ID is another lookup.
					if !slices.ContainsFunc(s.repos, func(have model.Repository) bool { return have.ID == r.ID && sameRepository(have, r) }) {
						s.repos = append(s.repos, r)
					}
				} else if redact.Refused(err) {
					s.warn(a.line, "%v", err)
				} else if u.Scheme != "file" {
					s.warn(a.line, "unrecognised repository %s", redact.URL(l.value))
				}
				continue
			}
			s.kotlinDep(l, a.line)
		}
	}
	if !urlRepos {
		s.repos = []model.Repository{model.MavenCentral}
	}
	// The JVM of Kotlin's script runner reads them, with the options of
	// its launcher (#173).
	for i := range s.repos {
		s.repos[i].Client = model.ClientKotlinScript
	}
	return nil
}

// kotlinDep reads Aether coordinates g:a[:ext[:classifier]]:v. Fewer than
// two colons means a local file or directory.
func (s *script) kotlinDep(l literal, line int) {
	parts := strings.Split(l.value, ":")
	if len(parts) < 3 {
		s.deps = append(s.deps, model.Dependency{Artifact: l.value, Source: s.source(line), UncheckedReason: "local file dependency"})
		return
	}
	if len(parts) > 5 {
		s.deps = append(s.deps, model.Dependency{Artifact: l.value, Source: s.source(line), UncheckedReason: "unrecognised coordinate"})
		return
	}
	c := coordinate{group: parts[0], artifact: parts[1], version: parts[len(parts)-1]}
	if len(parts) >= 4 {
		c.ext = parts[2]
	}
	s.coordinate(c, l.template, line)
}
