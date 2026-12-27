// Package bleep reads the dependencies a bleep.yaml declares, without
// running bleep.
package bleep

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
)

const buildFile = "bleep.yaml"

// buildModuleName names the module that holds bleep's own version.
const buildModuleName = "bleep build"

// Extractor reads bleep builds.
type Extractor struct{}

func (Extractor) Name() string { return "bleep" }

func (Extractor) Detect(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, buildFile))
	return err == nil && !info.IsDir()
}

func (e Extractor) Extract(_ context.Context, dir string, opts extract.Options) (*model.Project, error) {
	home, _ := os.UserHomeDir()
	return e.extract(dir, opts, runtime.GOOS, home, os.LookupEnv)
}

// extract reads the build with the given OS, user home and environment, so
// that tests do not depend on the machine's.
func (e Extractor) extract(dir string, opts extract.Options, goos, home string, lookupEnv func(string) (string, bool)) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(root, buildFile)
	data, err := readfile.Read(file)
	if err != nil {
		return nil, err
	}
	doc, err := yamlite.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if doc.Kind != yamlite.Map {
		return nil, fmt.Errorf("%s: line %d: expected a map", file, doc.Line)
	}
	b := &build{file: file, project: &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}}
	if err := b.read(doc); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	extract.AddScalafmt(b.project, root, buildModuleName, []model.Repository{model.MavenCentral})
	if !opts.SkipBuildConfig {
		b.addCredentials(configDir(goos, home, lookupEnv))
		b.privateTokens(lookupEnv)
	}
	return b.project, nil
}

type build struct {
	file      string
	version   string // $version, what ${BLEEP_VERSION} expands to
	repos     []model.Repository
	resolvers []resolver
	templates map[string]*yamlite.Node
	exploded  map[string]*project // exploded templates
	visiting  map[string]bool
	project   *model.Project
}

func (b *build) read(doc *yamlite.Node) error {
	b.version, _ = doc.Get("$version").Text()
	if err := b.readResolvers(doc.Get("resolvers")); err != nil {
		return err
	}
	b.templates = map[string]*yamlite.Node{}
	b.exploded = map[string]*project{}
	b.visiting = map[string]bool{}
	if t := doc.Get("templates"); !t.Null() {
		if t.Kind != yamlite.Map {
			return lineErr(t, "templates must be a map")
		}
		for _, e := range t.Entries {
			b.templates[e.Key] = e.Value
		}
	}
	projects := doc.Get("projects")
	if !projects.Null() && projects.Kind != yamlite.Map {
		return lineErr(projects, "projects must be a map")
	}
	if projects != nil {
		for _, e := range projects.Entries {
			if err := b.addProject(e.Key, e.Value); err != nil {
				return err
			}
		}
	}
	if len(b.project.Modules) == 0 {
		return fmt.Errorf("no projects declared")
	}
	b.addBleepVersion(doc)
	return nil
}

func lineErr(n *yamlite.Node, format string, args ...any) error {
	return fmt.Errorf("line %d: %s", n.Line, fmt.Sprintf(format, args...))
}

// Bleep resolves from the build's resolvers plus coursier's defaults: the
// local Ivy repository and Maven Central. Only Maven Central is remote.
func (b *build) readResolvers(n *yamlite.Node) error {
	items, err := list(n)
	if err != nil {
		return err
	}
	central := false
	for _, item := range items {
		var name, uri, layout string
		if s, ok := item.Text(); ok {
			uri = s
		} else if item.Kind == yamlite.Map {
			name, _ = item.Get("name").Text()
			uri, _ = item.Get("uri").Text()
			switch kind, _ := item.Get("type").Text(); kind {
			case "maven":
			case "ivy":
				// bleep uses coursier.ivy.Pattern.default, the same layout as
				// sbt's ivyStylePatterns
				layout = "ivy"
			case "maven-folder":
				path, _ := item.Get("path").Text()
				b.project.Warnings = append(b.project.Warnings, fmt.Sprintf("%s:%d: local resolver %s is not searched", b.file, item.Line, path))
				continue
			default:
				return lineErr(item, "resolver type %q is not maven, ivy or maven-folder", kind)
			}
		}
		scheme, location := privateScheme(uri)
		u, err := redact.Repository(location)
		if redact.Refused(err) {
			b.project.Warnings = append(b.project.Warnings, fmt.Sprintf("%s:%d: %v", b.file, item.Line, err))
			continue
		}
		if uri == "" || err != nil || u.Scheme == "" {
			return lineErr(item, "resolver needs a URI")
		}
		id := name
		switch {
		case id != "":
		case scheme != "":
			// The URI as written: the HTTPS address is bleep's, not the user's.
			id = redact.URL(strings.TrimSpace(uri))
		default:
			id = u.String()
		}
		bare := redact.RepositoryURL(location, u)
		central = central || strings.TrimSuffix(bare, "/") == strings.TrimSuffix(model.MavenCentral.URL, "/")
		b.repos = append(b.repos, model.Repository{ID: id, URL: extract.WithUserinfo(bare, location), Layout: layout})
		b.resolvers = append(b.resolvers, resolver{id: id, uri: uri, host: u.Host, scheme: scheme, line: item.Line})
	}
	if !central {
		b.repos = append(b.repos, model.MavenCentral)
	}
	return nil
}

// list accepts a list or a single element, as bleep's set fields do.
func list(n *yamlite.Node) ([]*yamlite.Node, error) {
	switch {
	case n.Null():
		return nil, nil
	case n.Kind == yamlite.List:
		return n.Items, nil
	}
	return []*yamlite.Node{n}, nil
}

// field is an optional scalar setting with the line it came from.
type field struct {
	value string
	line  int
}

func (f field) or(g field) field {
	if f.value != "" {
		return f
	}
	return g
}

// project holds the parts of a bleep project or template that decide what
// is looked up. union follows bleep's Project.union: lists are merged and
// the receiver's settings win.
type project struct {
	extends                             []string
	crossIDs                            []string
	cross                               map[string]*project
	deps, boms, plugins                 []*yamlite.Node
	scala, platform, js, native, kotlin field
	test                                field
}

func readField(n *yamlite.Node, path ...string) (field, error) {
	for _, key := range path {
		n = n.Get(key)
	}
	if n.Null() {
		return field{}, nil
	}
	v, ok := n.Text()
	if !ok {
		return field{}, lineErr(n, "%s must be a scalar", strings.Join(path, "."))
	}
	return field{v, n.Line}, nil
}

func readProject(n *yamlite.Node) (*project, error) {
	p := &project{cross: map[string]*project{}}
	if n.Null() {
		return p, nil
	}
	if n.Kind != yamlite.Map {
		return nil, lineErr(n, "expected a project map")
	}
	extends, err := list(n.Get("extends"))
	if err != nil {
		return nil, err
	}
	for _, e := range extends {
		id, ok := e.Text()
		if !ok {
			return nil, lineErr(e, "extends must name templates")
		}
		p.extends = append(p.extends, id)
	}
	if p.deps, err = list(n.Get("dependencies")); err != nil {
		return nil, err
	}
	if p.boms, err = list(n.Get("boms")); err != nil {
		return nil, err
	}
	if p.plugins, err = list(n.Get("scala").Get("compilerPlugins")); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		dst  *field
		path []string
	}{
		{&p.scala, []string{"scala", "version"}},
		{&p.platform, []string{"platform", "name"}},
		{&p.js, []string{"platform", "jsVersion"}},
		{&p.native, []string{"platform", "nativeVersion"}},
		{&p.kotlin, []string{"kotlin", "version"}},
		{&p.test, []string{"isTestProject"}},
	} {
		if *f.dst, err = readField(n, f.path...); err != nil {
			return nil, err
		}
	}
	if c := n.Get("cross"); !c.Null() {
		if c.Kind != yamlite.Map {
			return nil, lineErr(c, "cross must be a map")
		}
		for _, e := range c.Entries {
			cp, err := readProject(e.Value)
			if err != nil {
				return nil, err
			}
			p.crossIDs = append(p.crossIDs, e.Key)
			p.cross[e.Key] = cp
		}
	}
	return p, nil
}

func depKey(n *yamlite.Node) string {
	if s, ok := n.Text(); ok {
		return s
	}
	var parts []string
	for _, e := range n.Entries {
		v, _ := e.Value.Text()
		parts = append(parts, e.Key+"="+v)
	}
	return strings.Join(parts, ",")
}

func unionDeps(a, b []*yamlite.Node) []*yamlite.Node {
	seen := map[string]bool{}
	var out []*yamlite.Node
	for _, n := range append(append([]*yamlite.Node{}, a...), b...) {
		if k := depKey(n); !seen[k] {
			seen[k] = true
			out = append(out, n)
		}
	}
	return out
}

func (a *project) union(b *project) *project {
	p := &project{
		extends:  append(append([]string{}, a.extends...), b.extends...),
		cross:    map[string]*project{},
		deps:     unionDeps(a.deps, b.deps),
		boms:     unionDeps(a.boms, b.boms),
		plugins:  unionDeps(a.plugins, b.plugins),
		scala:    a.scala.or(b.scala),
		platform: a.platform.or(b.platform),
		js:       a.js.or(b.js),
		native:   a.native.or(b.native),
		kotlin:   a.kotlin.or(b.kotlin),
		test:     a.test.or(b.test),
	}
	for _, src := range []*project{a, b} {
		for _, id := range src.crossIDs {
			if c, ok := p.cross[id]; ok {
				p.cross[id] = c.union(src.cross[id])
			} else {
				p.crossIDs = append(p.crossIDs, id)
				p.cross[id] = src.cross[id]
			}
		}
	}
	return p
}

func (b *build) template(id string) (*project, error) {
	if p, ok := b.exploded[id]; ok {
		return p, nil
	}
	n, ok := b.templates[id]
	if !ok {
		return nil, fmt.Errorf("reference to non-existing template %s", id)
	}
	if b.visiting[id] {
		return nil, lineErr(n, "template %s extends itself", id)
	}
	b.visiting[id] = true
	defer delete(b.visiting, id)
	p, err := readProject(n)
	if err != nil {
		return nil, err
	}
	if p, err = b.explode(p); err != nil {
		return nil, err
	}
	b.exploded[id] = p
	return p, nil
}

func (b *build) explode(p *project) (*project, error) {
	acc := p
	for _, id := range p.extends {
		t, err := b.template(id)
		if err != nil {
			return nil, err
		}
		acc = acc.union(t)
	}
	return acc, nil
}

func (b *build) addProject(name string, n *yamlite.Node) error {
	p, err := readProject(n)
	if err != nil {
		return err
	}
	if p, err = b.explode(p); err != nil {
		return fmt.Errorf("project %s: %w", name, err)
	}
	if len(p.crossIDs) == 0 {
		return b.addModule(name, p)
	}
	base := *p
	base.crossIDs, base.cross = nil, map[string]*project{}
	for _, id := range p.crossIDs {
		cp, err := b.explode(p.cross[id])
		if err != nil {
			return fmt.Errorf("project %s@%s: %w", name, id, err)
		}
		if err := b.addModule(name+"@"+id, cp.union(&base)); err != nil {
			return err
		}
	}
	return nil
}

func (b *build) source(line int) *model.Source {
	return &model.Source{File: b.file, Line: line}
}

func (b *build) addModule(name string, p *project) error {
	m := model.Module{Name: name, Repositories: b.repos, Dependencies: []model.Dependency{}}
	if p.scala.value != "" {
		m.ScalaVersion = p.scala.value
		m.ScalaBinaryVersion = extract.ScalaBinary(p.scala.value)
		lib := model.Dependency{Group: "org.scala-lang", Artifact: "scala-library", Version: p.scala.value, Kind: model.KindScala, Source: b.source(p.scala.line)}
		if m.ScalaBinaryVersion == "3" {
			lib.Artifact, lib.Name = "scala3-library_3", "scala3-library"
		}
		m.Dependencies = append(m.Dependencies, lib)
	}
	if p.kotlin.value != "" {
		m.Dependencies = append(m.Dependencies, model.Dependency{Group: "org.jetbrains.kotlin", Artifact: "kotlin-stdlib", Version: p.kotlin.value, Kind: model.KindScala, Source: b.source(p.kotlin.line)})
	}
	scope := ""
	if p.test.value == "true" {
		scope = "test"
	}
	var managedBy []string
	for _, n := range p.boms {
		d, err := b.dependency(n, p, scope)
		if err != nil {
			return err
		}
		d.Kind = model.KindBOM
		managedBy = append(managedBy, d.Group+":"+d.Artifact)
		m.Dependencies = append(m.Dependencies, d)
	}
	for _, n := range p.deps {
		d, err := b.dependency(n, p, scope)
		if err != nil {
			return err
		}
		if d.Version == "" && d.UncheckedReason == "" {
			if len(managedBy) > 0 {
				d.ManagedBy = "bom " + strings.Join(managedBy, ", ")
			} else {
				d.UncheckedReason = "no version and no BOM"
			}
		}
		m.Dependencies = append(m.Dependencies, d)
	}
	jvm := *p
	jvm.platform = field{} // the compiler, and so its plugins, run on the JVM
	for _, n := range p.plugins {
		d, err := b.dependency(n, &jvm, "scala.compilerPlugins")
		if err != nil {
			return err
		}
		if d.Version == "" && d.UncheckedReason == "" {
			d.UncheckedReason = "no version"
		}
		m.Dependencies = append(m.Dependencies, d)
	}
	m.Dependencies = append(m.Dependencies, b.platformLibrary(p)...)
	b.project.Modules = append(b.project.Modules, m)
	return nil
}

// platformLibrary is the library whose version platform.jsVersion or
// platform.nativeVersion gives, which bleep adds to the project. Scala.js
// publishes it for Scala 2 alone; Scala 3 uses that of 2.13.
func (b *build) platformLibrary(p *project) []model.Dependency {
	binary := extract.ScalaBinary(p.scala.value)
	if binary == "" {
		return nil
	}
	d := model.Dependency{}
	switch {
	case p.platform.value == "js" && p.js.value != "":
		if binary == "3" {
			binary = "2.13"
		}
		d = model.Dependency{Group: "org.scala-js", Name: "scalajs-library", Version: p.js.value, Scope: "platform.jsVersion", Source: b.source(p.js.line)}
		d.Artifact = extract.ScalaArtifact(d.Name, binary, "binary", "")
	case p.platform.value == "native" && p.native.value != "":
		d = model.Dependency{Group: "org.scala-native", Name: "nativelib", Version: p.native.value, Scope: "platform.nativeVersion", Source: b.source(p.native.line)}
		d.Artifact = extract.ScalaArtifact(d.Name, binary, "binary", "native"+platformBinary(p.native.value))
	default:
		return nil
	}
	d.CrossVersion = "binary"
	return []model.Dependency{d}
}

// dependency converts one entry: a coordinate string or a map with module.
func (b *build) dependency(n *yamlite.Node, p *project, scope string) (model.Dependency, error) {
	var opts struct{ forceJvm, for3Use213, for213Use3, sbtPlugin bool }
	coordinate, ok := n.Text()
	if !ok {
		if n.Kind != yamlite.Map {
			return model.Dependency{}, lineErr(n, "dependency must be a string or a map")
		}
		if coordinate, ok = n.Get("module").Text(); !ok || coordinate == "" {
			return model.Dependency{}, lineErr(n, "dependency map needs module")
		}
		for key, dst := range map[string]*bool{"forceJvm": &opts.forceJvm, "for3Use213": &opts.for3Use213, "for213Use3": &opts.for213Use3, "isSbtPlugin": &opts.sbtPlugin} {
			v, _ := n.Get(key).Text()
			*dst = v == "true"
		}
		if c, _ := n.Get("configuration").Text(); c != "" {
			scope = c
		}
	}
	d := model.Dependency{Scope: scope, Source: b.source(n.Line)}
	parts := strings.Split(coordinate, ":")
	cross := ""
	switch {
	case len(parts) >= 4 && len(parts) <= 5 && parts[1] == "" && parts[2] == "":
		cross, parts = "full", []string{parts[0], parts[3], strings.Join(parts[4:], "")}
	case len(parts) >= 3 && len(parts) <= 4 && parts[1] == "":
		cross, parts = "binary", []string{parts[0], parts[2], strings.Join(parts[3:], "")}
	case len(parts) == 2 || len(parts) == 3:
		parts = append(parts, "")[:3]
	default:
		d.Artifact, d.UncheckedReason = coordinate, "not a valid dependency string"
		return d, nil
	}
	d.Group, d.Name, d.Version = parts[0], parts[1], parts[2]
	d.Artifact = d.Name
	if d.Group == "" || d.Name == "" {
		d.Artifact, d.UncheckedReason = coordinate, "not a valid dependency string"
		return d, nil
	}
	d.Version = b.expand(d.Version, p)
	if strings.Contains(d.Version, "${") {
		d.UncheckedReason = "unresolved placeholder in version " + d.Version
	}
	if opts.sbtPlugin {
		d.Kind = model.KindPlugin
		if d.UncheckedReason == "" {
			d.UncheckedReason = "sbt plugin artifact names are not computed"
		}
	}
	if cross == "" {
		d.Name = ""
		return d, nil
	}
	d.CrossVersion = cross
	if p.scala.value == "" {
		if d.UncheckedReason == "" {
			d.UncheckedReason = "Scala dependency in a project without a Scala version"
		}
		return d, nil
	}
	platform := ""
	if !opts.forceJvm {
		switch p.platform.value {
		case "", "jvm":
		case "js":
			if p.js.value == "" {
				d.UncheckedReason = "Scala.js project without platform.jsVersion"
				return d, nil
			}
			platform = "sjs" + platformBinary(p.js.value)
		case "native":
			if p.native.value == "" {
				d.UncheckedReason = "Scala Native project without platform.nativeVersion"
				return d, nil
			}
			platform = "native" + platformBinary(p.native.value)
		default:
			d.UncheckedReason = "unknown platform " + p.platform.value
			return d, nil
		}
	}
	binary := extract.ScalaBinary(p.scala.value)
	switch {
	case cross == "binary" && opts.for3Use213 && binary == "3":
		d.Artifact = extract.ScalaArtifact(d.Name, "2.13", "binary", platform)
	case cross == "binary" && opts.for213Use3 && binary == "2.13":
		d.Artifact = extract.ScalaArtifact(d.Name, "3", "binary", platform)
	default:
		d.Artifact = extract.ScalaArtifact(d.Name, p.scala.value, cross, platform)
	}
	return d, nil
}

// platformBinary is the binary version of Scala.js or Scala Native: 1 for
// 1.x, 0.4 for 0.4.x.
func platformBinary(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if parts[0] != "0" || len(parts) < 2 {
		return parts[0]
	}
	return "0." + parts[1]
}

// expand replaces the placeholders bleep itself fills in a version.
func (b *build) expand(v string, p *project) string {
	if !strings.Contains(v, "${") {
		return v
	}
	pairs := []string{}
	if b.version != "" {
		pairs = append(pairs, "${BLEEP_VERSION}", b.version)
	}
	if p.scala.value != "" {
		pairs = append(pairs, "${SCALA_VERSION}", p.scala.value, "${SCALA_BIN_VERSION}", extract.ScalaBinary(p.scala.value))
	}
	return strings.NewReplacer(pairs...).Replace(v)
}

// Bleep's jars, bleep-core among them, are published to Maven Central with
// the version a build pins in $version.
func (b *build) addBleepVersion(doc *yamlite.Node) {
	d := model.Dependency{Group: "build.bleep", Artifact: "bleep-core_3", Name: "bleep", Kind: model.KindBuildDep, Version: b.version, Source: b.source(1)}
	if n := doc.Get("$version"); n != nil {
		d.Source.Line = n.Line
	}
	switch {
	case b.version == "":
		d.UncheckedReason = "bleep.yaml has no $version"
	case !strings.ContainsAny(b.version[:1], "0123456789"):
		d.UncheckedReason = "$version is not a release number"
	}
	b.project.Modules = append(b.project.Modules, model.Module{
		Name: buildModuleName, Dependencies: []model.Dependency{d}, Repositories: []model.Repository{model.MavenCentral},
	})
}

// resolver is a remote resolver as bleep.yaml writes it: bleep looks its
// credentials up by this URI, before jvmup removes any user info.
type resolver struct {
	id, uri, host string
	// scheme is a private repository scheme (github, gitlab,
	// artifactregistry); line is where the resolver is written.
	scheme string
	line   int
}

// privateSchemes are bleep's PrivateRepoScheme values: the command that
// prints the token bleep sends, and the user name it sends it with.
var privateSchemes = map[string]struct{ command, user string }{
	"artifactregistry": {"gcloud auth print-access-token", "oauth2accesstoken"},
	"github":           {"gh auth token", "token"},
	"gitlab":           {"glab config get token --host <host>", "Private-Token"},
}

// privateScheme returns the private scheme of a resolver URI and the HTTPS
// URL bleep resolves it to (PrivateRepoScheme.toHttpsUri): github://owner/repo
// is https://maven.pkg.github.com/owner/repo, the others keep their host and
// path. Other URIs come back unchanged, with no scheme.
func privateScheme(uri string) (string, string) {
	// java.net.URI keeps the scheme's case, and bleep looks it up as is.
	scheme, rest, ok := strings.Cut(strings.TrimSpace(uri), "://")
	if _, private := privateSchemes[scheme]; !ok || !private {
		return "", uri
	}
	if scheme == "github" {
		return scheme, "https://maven.pkg.github.com/" + rest
	}
	return scheme, "https://" + rest
}

// configDir is the directory of bleep's user config.yaml, as bleep finds it.
func configDir(goos, home string, lookupEnv func(string) (string, bool)) string {
	switch goos {
	case "darwin":
		if home == "" {
			return ""
		}
		return filepath.Join(home, "Library", "Application Support", "build.bleep")
	case "windows":
		if appData, _ := lookupEnv("APPDATA"); appData != "" {
			return filepath.Join(appData, "bleep", "config")
		}
		return ""
	}
	if xdg, _ := lookupEnv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "bleep")
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "bleep")
}

// addCredentials reads the authentications of bleep's config.yaml and adds
// the user, password and headers of each whose URI is a resolver's. As in
// coursier, Basic authentication needs both a user and a password, and an
// Authorization header replaces it. A realm or optional: true holds them
// back until the repository asks, as coursier does. Resolvers with a private
// scheme take no authentications. A file jvmup cannot read is reported
// without the parser's message, which could quote a secret.
func (b *build) addCredentials(dir string) {
	if dir == "" || len(b.resolvers) == 0 {
		return
	}
	file := filepath.Join(dir, "config.yaml")
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	skip := fmt.Sprintf("%s cannot be read; its authentications are not used", file)
	if err != nil {
		b.project.Warnings = append(b.project.Warnings, skip)
		return
	}
	doc, err := yamlite.Parse(data)
	if e := (*yamlite.Error)(nil); errors.As(err, &e) {
		skip = fmt.Sprintf("%s: line %d cannot be read; its authentications are not used", file, e.Line)
	}
	if err != nil || (!doc.Null() && doc.Kind != yamlite.Map) {
		b.project.Warnings = append(b.project.Warnings, skip)
		return
	}
	auths := doc.Get("authentications")
	if auths.Null() || auths.Kind != yamlite.Map {
		return
	}
	for _, r := range b.resolvers {
		if r.scheme != "" {
			continue
		}
		for _, e := range auths.Entries {
			if !sameURI(e.Key, r.uri) {
				continue
			}
			where := fmt.Sprintf("%s: line %d: authentication for %s", file, e.Line, redact.URL(e.Key))
			user, hasUser := e.Value.Get("user").Text()
			pass, hasPass := e.Value.Get("password").Text()
			if hasUser != hasPass {
				b.project.Warnings = append(b.project.Warnings, where+" has a user or a password alone; bleep sends no Basic authentication")
				user, pass = "", ""
			}
			// coursier's Authentication drops them on a redirect unless
			// passOnRedirect, which bleep sets to true by default, as it sets
			// httpsOnly (bleep 1.0.0-RC1 and RC2, model.Authentications).
			c := model.Credential{RepositoryID: r.id, Host: r.host, Username: user, Password: pass,
				CoursierRedirects: true,
				Source:            "bleep config.yaml authentication for " + redact.URL(e.Key)}
			var ok bool
			if c.Realm, c.Optional, ok = b.holdBack(where, e.Value); !ok {
				break
			}
			if c.PassOnRedirect, ok = b.flag(where, e.Value, "passOnRedirect", true); !ok {
				break
			}
			if c.HTTPSOnly, ok = b.flag(where, e.Value, "httpsOnly", true); !ok {
				break
			}
			c.Headers = b.headers(where, e.Value.Get("headers"))
			extract.AddCredentials(b.project, c)
			break
		}
	}
}

// privateTokens warns about resolvers whose token bleep gets by running a
// command line tool (gcloud, gh or glab): jvmup runs no such tool, and says
// how to give the token instead, unless it is given.
func (b *build) privateTokens(lookupEnv func(string) (string, bool)) {
	for _, r := range b.resolvers {
		if s, ok := privateSchemes[r.scheme]; ok {
			prefix := extract.EnvPrefix(r.id)
			if _, set := lookupEnv(prefix + "PASSWORD"); set {
				continue
			}
			b.project.Warnings = append(b.project.Warnings, fmt.Sprintf("%s:%d: bleep sends resolver %s the token that `%s` prints, and jvmup does not run it; set %sUSERNAME=%s and %sPASSWORD to that token",
				b.file, r.line, r.id, s.command, prefix, s.user, prefix))
		}
	}
}

// holdBack reads an authentication's realm and optional, which make
// coursier hold it back until the repository asks for credentials. A value
// bleep cannot read makes bleep reject its config.yaml; jvmup skips the
// entry with a warning.
func (b *build) holdBack(where string, n *yamlite.Node) (realm string, optional bool, ok bool) {
	if r := n.Get("realm"); !r.Null() {
		if realm, ok = r.Text(); !ok {
			b.project.Warnings = append(b.project.Warnings, where+": realm is not a string; the authentication is not used")
			return "", false, false
		}
	}
	if optional, ok = b.flag(where, n, "optional", false); !ok {
		return "", false, false
	}
	return realm, optional, true
}

// flag reads an authentication's boolean option key, def when it is not
// set. A value that is not a boolean makes bleep reject its config.yaml;
// jvmup skips the entry with a warning.
func (b *build) flag(where string, n *yamlite.Node, key string, def bool) (value, ok bool) {
	o := n.Get(key)
	if o.Null() {
		return def, true
	}
	// YAML 1.2, which bleep reads, spells booleans in three cases.
	switch v, _ := o.Text(); v {
	case "true", "True", "TRUE":
		return true, true
	case "false", "False", "FALSE":
		return false, true
	}
	b.project.Warnings = append(b.project.Warnings, where+": "+key+" is not true or false; the authentication is not used")
	return false, false
}

// headers reads an authentication's headers map. A header that cannot be
// sent is skipped with a warning naming it, never its value.
func (b *build) headers(where string, n *yamlite.Node) map[string]string {
	if n.Null() {
		return nil
	}
	if n.Kind != yamlite.Map {
		b.project.Warnings = append(b.project.Warnings, where+": headers is not a map; no headers are sent")
		return nil
	}
	out := map[string]string{}
	for _, h := range n.Entries {
		value, ok := h.Value.Text()
		if !ok || !extract.ValidHeader(h.Key, value) {
			b.project.Warnings = append(b.project.Warnings, fmt.Sprintf("%s: header %q is not a valid HTTP header; it is not sent", where, h.Key))
			continue
		}
		// Header names ignore case; one spelling is kept.
		out[http.CanonicalHeaderKey(h.Key)] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sameURI compares URIs as java.net.URI.equals does, which is how bleep
// finds a resolver's authentication: scheme and host ignore case, the rest
// must match exactly, so a trailing slash matters.
func sameURI(a, b string) bool {
	if a == b {
		return true
	}
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host) && ua.Opaque == ub.Opaque &&
		ua.User.String() == ub.User.String() && ua.EscapedPath() == ub.EscapedPath() &&
		ua.RawQuery == ub.RawQuery && ua.EscapedFragment() == ub.EscapedFragment()
}
