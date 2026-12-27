package maven

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// The static reader is the fallback for a build Maven cannot load, for
// example one whose parent POM is in a repository that cannot be reached,
// or when Maven cannot be started. It reads pom.xml and its modules as
// files and builds each module's model as Maven 3.10.3 does, as far as the
// files on disk allow: parents through relativePath or from the local
// repository, profiles activated as Maven activates them (session.go,
// activation.go), properties from the POMs, the command line and the
// environment, and BOMs imported from the build or the local repository.
// It exports what the POMs declare through the same mapping as the
// effective POM. It never downloads anything. What only Maven could add is
// missing: parents and BOMs that are not on disk, and the super POM's
// plugin versions.

// noVersion is why a declaration without a version the POMs on disk give
// is unchecked: the version may come from a POM jvmup cannot read.
const noVersion = "no version in the POM files on disk; it may come from a parent POM or an imported BOM that is not on disk (Maven could not build the model)"

// mavenCentral is the repository Maven's super POM adds to every project,
// as the effective POM names it.
var mavenCentral = repository{ID: "central", URL: "https://repo.maven.apache.org/maven2"}

// rawPOM is a POM file as written.
type rawPOM struct {
	path         string
	data         []byte
	pom          pom // Profiles holds each profile's declarations
	relativePath *string
	packaging    string
	profiles     []rawProfile // in the order of pom.Profiles
}

// rawProfile is what a POM profile adds besides the declarations the
// mapping reads.
type rawProfile struct {
	ID                 string       `xml:"id"`
	Activation         *activation  `xml:"activation"`
	Modules            []string     `xml:"modules>module"`
	Repositories       []repository `xml:"repositories>repository"`
	PluginRepositories []repository `xml:"pluginRepositories>pluginRepository"`
	Properties         struct {
		Entries []property `xml:",any"`
	} `xml:"properties"`
}

// buildCtx is the build a POM is read for: a project of the build (its
// own POM and its parents, read with the project's directory and user
// properties), or a POM from the local repository (an imported BOM and its
// parents), which Maven reads with restricted properties and activation.
type buildCtx struct {
	dir      string // the project's directory; "" for a repository POM
	external bool
	// user are the user properties profile activation sees: the active
	// settings profiles' properties, -D, and the project's packaging with
	// Maven 3.9 and later (packagingProperty).
	user properties
	// settings are the active settings.xml profiles, which Maven adds to
	// the project's own POM.
	settings []settingsProfile
	key      string
	// packaging is the project's packaging; undecidedPackaging is it too
	// when the Maven version is not known and -D sets no packaging
	// (packagingProperty).
	packaging, undecidedPackaging string
}

// packagingUse is how a Maven version gives profile activation a
// project's packaging as a user property when -D sets none.
type packagingUse int

const (
	// noPackaging: none (Maven 3.8).
	noPackaging packagingUse = iota
	// packagingOverSettings: the packaging, over a packaging property of
	// an active settings.xml profile (Maven 3.9 and 3.10).
	packagingOverSettings
	// packagingUnderSettings: the packaging when no active settings.xml
	// profile sets one (Maven 4).
	packagingUnderSettings
)

// packagingProperty reports how the Maven that runs the build, of version
// mavenVersion, makes a project's packaging a user property when -D sets
// none: for profile activation (activation), also in the parents' and the
// settings.xml profiles, and for ${packaging} (interpolation, Maven 3.9 and
// 3.10), where it then wins over a property of that name (checked with
// Maven 3.8.8, 3.9.10, 3.9.16, 3.10.2, 3.10.3 and 4.0.0-rc-7, #178). known
// is false when the version is not known.
func packagingProperty(mavenVersion string) (activation packagingUse, interpolation, known bool) {
	if mavenVersion == "" {
		return noPackaging, false, false
	}
	if version.Compare(mavenVersion, "3.9.0") < 0 {
		return noPackaging, false, true
	}
	major, _, _ := strings.Cut(mavenVersion, ".")
	if version.Compare(major, "4") >= 0 {
		return packagingUnderSettings, false, true
	}
	return packagingOverSettings, true, true
}

// packagingUser returns user, the user properties profile activation sees
// with the active settings.xml profiles' properties, as the Maven version
// that uses the packaging as use adds packaging to them, unless -D sets
// one (set).
func packagingUser(user properties, packaging string, use packagingUse, set bool) properties {
	_, fromSettings := user["packaging"]
	if set || use == noPackaging || use == packagingUnderSettings && fromSettings {
		return user
	}
	return layer(user, properties{"packaging": packaging})
}

// staticPOM is one POM file read without Maven, in one build context, with
// its active profiles merged in and its parent, if that is on disk.
type staticPOM struct {
	path   string
	data   []byte
	raw    pom // with the active profiles merged in
	parent *staticPOM
	// rawProps are the properties as written, the parents' overlaid by
	// this POM's; props adds the user and system properties and project.*
	// and expands them in this POM's context, as Maven interpolates after
	// inheritance.
	rawProps, props properties
	gav             coordinate
	// missing names the nearest parent that is not on disk, in this POM's
	// chain; empty when every parent was read.
	missing string
	// chains of inherited declarations, the farthest parent first.
	managed, managedPlugins          []entry
	repositories, pluginRepositories []repository
	// imports are this POM's BOM imports, its active profiles' after its
	// own; the parents' are read through parent.
	imports []entry
}

type staticReader struct {
	root    string
	s       *session
	raws    map[string]*rawPOM
	poms    map[string]*staticPOM
	stack   map[string]bool
	reactor map[coordinate]*staticPOM
	// missingParents and missingBOMs name what is neither in the build nor
	// in the local repository; notes are other warnings.
	missingParents, missingBOMs, notes []string
}

// staticProject reads the build in root without Maven. It fails only when
// the root pom.xml cannot be read.
func staticProject(root string, s *session) (*model.Project, error) {
	r := &staticReader{root: root, s: s, raws: map[string]*rawPOM{}, poms: map[string]*staticPOM{}, stack: map[string]bool{}, reactor: map[coordinate]*staticPOM{}}
	project := &model.Project{Tool: "maven", Root: root, SchemaVersion: model.SchemaVersion}
	top, err := r.project(filepath.Join(root, "pom.xml"))
	if err != nil {
		return nil, err
	}
	// The reactor: the root POM and its modules, depth first, as Maven lists them.
	var reactor []*staticPOM
	seen := map[string]bool{}
	var visit func(p *staticPOM)
	visit = func(p *staticPOM) {
		if seen[p.path] {
			return
		}
		seen[p.path] = true
		reactor = append(reactor, p)
		for _, child := range p.raw.Modules {
			// A module names a folder with a pom.xml, or a POM file.
			path := filepath.Join(filepath.Dir(p.path), filepath.FromSlash(p.props.expand(child)))
			if info, err := os.Stat(path); err != nil || info.IsDir() {
				path = filepath.Join(path, "pom.xml")
			}
			m, err := r.project(path)
			if err != nil {
				project.Warnings = append(project.Warnings, err.Error()+"; skipped")
				continue
			}
			visit(m)
		}
	}
	visit(top)

	local := map[coordinate]bool{}
	for _, p := range reactor {
		local[p.gav] = true
		if _, ok := r.reactor[p.gav]; !ok {
			r.reactor[p.gav] = p
		}
	}
	for _, p := range reactor {
		module := r.modulePOM(p).export(local, r.chain(p))
		module.Name = first(module.Name, filepath.Base(filepath.Dir(p.path)))
		for i, d := range module.Dependencies {
			// The version may come from a POM jvmup could not read: never
			// guess it, and do not call it managed.
			if d.Version == "" && d.Scope != "system" {
				module.Dependencies[i].UncheckedReason = noVersion
				module.Dependencies[i].ManagedBy = ""
			}
		}
		project.Modules = append(project.Modules, module)
		r.addMissing(&r.missingParents, p.missing)
	}
	project.Warnings = append(r.warnings(), project.Warnings...)

	wrapper, err := wrapperDependency(root, runtime.GOOS)
	if err != nil {
		return nil, err
	}
	if wrapper != nil {
		project.Modules[0].Dependencies = append(project.Modules[0].Dependencies, *wrapper)
	}
	// The Maven that runs the build: the session knows it from mvn -v or,
	// when mvnw runs, from the wrapper.
	project.ToolVersion = s.mavenVersion
	extensions, warning, err := coreExtensions(root, s.base, s.mavenVersion)
	if err != nil {
		project.Warnings = append(project.Warnings, err.Error())
	}
	if warning != "" {
		project.Warnings = append(project.Warnings, warning)
	}
	project.Modules[0].Dependencies = append(project.Modules[0].Dependencies, extensions...)
	return project, nil
}

// warnings say that the model is partial and what it leaves out.
func (r *staticReader) warnings() []string {
	why := "Maven could not build the model, so jvmup read the POM files itself (see errors)."
	if !r.s.started {
		why = "Maven could not be started, so jvmup read the POM files itself (see errors)."
	}
	var left []string
	if len(r.missingParents) > 0 {
		left = append(left, "parent POMs that are neither on disk nor in the local repository ("+strings.Join(r.missingParents, ", ")+")")
	}
	if len(r.missingBOMs) > 0 {
		left = append(left, "imported BOMs that are neither in the build nor in the local repository ("+strings.Join(r.missingBOMs, ", ")+")")
	}
	left = append(left, "plugin versions from Maven's defaults")
	w := why + " Not included: " + strings.Join(left, ", ") + "; a declaration left without a version is unchecked"
	return append([]string{w}, r.notes...)
}

func (r *staticReader) addMissing(list *[]string, id string) {
	if id != "" && !slices.Contains(*list, id) {
		*list = append(*list, id)
	}
}

func (r *staticReader) note(n string) {
	if !slices.Contains(r.notes, n) {
		r.notes = append(r.notes, n)
	}
}

// project reads the POM at path as a project of the build: with its
// directory, the settings profiles active for it and its packaging.
func (r *staticReader) project(path string) (*staticPOM, error) {
	path = filepath.Clean(path)
	raw, err := r.parse(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	// Maven 3.9 and later add the packaging to the user properties when
	// they lack it (packagingProperty).
	_, set := r.s.user["packaging"]
	use, _, known := packagingProperty(r.s.mavenVersion)
	user, undecided := packagingUser(r.s.user, raw.packaging, use, set), ""
	if !known && !set {
		undecided = raw.packaging
	}
	ids := make([]string, len(r.s.settingsProfiles))
	acts := make([]*activation, len(r.s.settingsProfiles))
	for i, p := range r.s.settingsProfiles {
		ids[i], acts[i] = p.ID, p.Activation
	}
	ac := activationContext{s: r.s, user: user, dir: dir, undecidedPackaging: undecided}
	active, unevaluated := ac.selectProfiles(ids, acts, false)
	r.unevaluated(unevaluated, ids, "settings.xml")
	ctx := buildCtx{dir: dir, key: dir + "\x00" + raw.packaging, packaging: raw.packaging, undecidedPackaging: undecided}
	settingsProps := properties{}
	for _, i := range active {
		p := r.s.settingsProfiles[i]
		ctx.settings = append(ctx.settings, p)
		for _, e := range p.Properties.Entries {
			settingsProps[e.XMLName.Local] = e.Value
		}
	}
	ctx.user = packagingUser(layer(settingsProps, r.s.user), raw.packaging, use, set)
	return r.build(path, ctx, true)
}

func (r *staticReader) unevaluated(unevaluated map[int]string, ids []string, file string) {
	for i := range ids {
		if why, ok := unevaluated[i]; ok {
			r.note(fmt.Sprintf("profile %s in %s not evaluated: %s; it is taken as inactive", ids[i], file, why))
		}
	}
}

// parse reads a POM file once.
func (r *staticReader) parse(path string) (*rawPOM, error) {
	if raw, ok := r.raws[path]; ok {
		return raw, nil
	}
	data, err := readfile.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: not found", relPath(r.root, path))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: cannot be read", relPath(r.root, path))
	}
	raw := &rawPOM{path: path, data: data}
	if err := xml.Unmarshal(data, &raw.pom); err != nil {
		return nil, fmt.Errorf("%s: %w", relPath(r.root, path), err)
	}
	if strings.TrimSpace(raw.pom.Artifact) == "" {
		return nil, fmt.Errorf("%s: not a POM with an artifactId", relPath(r.root, path))
	}
	var extra struct {
		Packaging string `xml:"packaging"`
		Parent    struct {
			RelativePath *string `xml:"relativePath"`
		} `xml:"parent"`
		Profiles []rawProfile `xml:"profiles>profile"`
	}
	if err := xml.Unmarshal(data, &extra); err != nil {
		return nil, fmt.Errorf("%s: %w", relPath(r.root, path), err)
	}
	raw.relativePath = extra.Parent.RelativePath
	raw.packaging = first(extra.Packaging, "jar")
	raw.profiles = extra.Profiles
	for i := range raw.profiles {
		raw.profiles[i].ID = strings.TrimSpace(raw.profiles[i].ID)
	}
	r.raws[path] = raw
	return raw, nil
}

// build reads the POM at path in a build context and, through relativePath
// or the local repository, its parents. top is true for the project's own
// POM, which gets the active settings profiles.
func (r *staticReader) build(path string, ctx buildCtx, top bool) (*staticPOM, error) {
	path = filepath.Clean(path)
	key := fmt.Sprintf("%s\x00%s\x00%v", path, ctx.key, top)
	if p, ok := r.poms[key]; ok {
		return p, nil
	}
	if r.stack[key] {
		return nil, fmt.Errorf("%s: parent cycle", relPath(r.root, path))
	}
	r.stack[key] = true
	defer delete(r.stack, key)

	raw, err := r.parse(path)
	if err != nil {
		return nil, err
	}
	p := &staticPOM{path: path, data: raw.data, raw: raw.pom}
	p.raw.Profiles = nil

	// Active profiles are merged in, as Maven injects them before
	// inheritance: what they declare comes after the POM's own and wins.
	own := properties{}
	for _, prop := range raw.pom.Properties.Entries {
		own[prop.XMLName.Local] = strings.TrimSpace(prop.Value)
	}
	ac := activationContext{s: r.s, user: ctx.user, dir: ctx.dir, project: own, external: ctx.external, undecidedPackaging: ctx.undecidedPackaging}
	var ids []string
	var acts []*activation
	var index []int
	for i, x := range raw.profiles {
		// Maven does not evaluate file activation in repository POMs.
		if ctx.external && x.Activation != nil && x.Activation.File != nil {
			continue
		}
		ids, acts, index = append(ids, x.ID), append(acts, x.Activation), append(index, i)
	}
	active, unevaluated := ac.selectProfiles(ids, acts, true)
	r.unevaluated(unevaluated, ids, relPath(r.root, path))
	var profileProps []property
	for _, j := range active {
		i := index[j]
		x := raw.profiles[i]
		p.raw.Modules = slices.Concat(p.raw.Modules, x.Modules)
		p.raw.Repositories = mergeByID(p.raw.Repositories, x.Repositories)
		p.raw.PluginRepositories = mergeByID(p.raw.PluginRepositories, x.PluginRepositories)
		profileProps = append(profileProps, x.Properties.Entries...)
		if i < len(raw.pom.Profiles) {
			a := raw.pom.Profiles[i]
			p.raw.Dependencies = slices.Concat(p.raw.Dependencies, a.Dependencies)
			p.raw.Managed = slices.Concat(p.raw.Managed, a.Managed)
			p.raw.Plugins = slices.Concat(p.raw.Plugins, a.Plugins)
			p.raw.ManagedPlugins = slices.Concat(p.raw.ManagedPlugins, a.ManagedPlugins)
			p.raw.Reporting = slices.Concat(p.raw.Reporting, a.Reporting)
		}
	}
	if top {
		for _, sp := range ctx.settings {
			p.raw.Repositories = mergeByID(p.raw.Repositories, sp.Repositories)
			p.raw.PluginRepositories = mergeByID(p.raw.PluginRepositories, sp.PluginRepositories)
			profileProps = append(profileProps, sp.Properties.Entries...)
		}
	}

	// The parent: on disk when relativePath (default ../pom.xml) names a POM
	// with the same coordinates, as Maven checks it, else in the local
	// repository. A repository POM's parent is in the repository.
	if raw.pom.Parent.Artifact != "" {
		parentID := coordinate{
			strings.TrimSpace(raw.pom.Parent.Group), strings.TrimSpace(raw.pom.Parent.Artifact),
			layer(r.s.system, own, r.s.user).expandAll(strings.TrimSpace(raw.pom.Parent.Version)),
		}
		rel := "../pom.xml"
		if rp := raw.relativePath; rp != nil {
			rel = strings.TrimSpace(*rp)
		}
		if rel != "" && !r.inLocalRepo(path) {
			parentPath := filepath.Join(filepath.Dir(path), filepath.FromSlash(rel))
			if info, err := os.Stat(parentPath); err == nil && info.IsDir() {
				parentPath = filepath.Join(parentPath, "pom.xml")
			}
			if parent, err := r.build(parentPath, ctx, false); err == nil && parent.matches(raw.pom.Parent) {
				p.parent = parent
			}
		}
		if p.parent == nil {
			if file := r.repoPOM(parentID); file != "" {
				if parent, err := r.build(file, ctx, false); err == nil && parent.gav == parentID {
					p.parent = parent
				}
			}
		}
	}

	p.rawProps = properties{}
	if p.parent != nil {
		maps.Copy(p.rawProps, p.parent.rawProps)
	}
	for _, prop := range slices.Concat(raw.pom.Properties.Entries, profileProps) {
		p.rawProps[prop.XMLName.Local] = strings.TrimSpace(prop.Value)
	}
	p.props = r.interpolation(p, ctx)
	props := p.props
	group, version := first(raw.pom.Group, raw.pom.Parent.Group), first(raw.pom.Version, raw.pom.Parent.Version)
	p.gav = coordinate{props.expand(group), props.expand(raw.pom.Artifact), props.expand(version)}

	if p.parent != nil {
		p.missing = p.parent.missing
		p.managed = slices.Clone(p.parent.managed)
		p.managedPlugins = slices.Clone(p.parent.managedPlugins)
		p.repositories = slices.Clone(p.parent.repositories)
		p.pluginRepositories = slices.Clone(p.parent.pluginRepositories)
	} else if raw.pom.Parent.Artifact != "" {
		p.missing = coordinate{props.expand(raw.pom.Parent.Group), props.expand(raw.pom.Parent.Artifact), props.expand(raw.pom.Parent.Version)}.id()
	}
	// Managed entries name the POM that declares them, as the verbose
	// effective POM does, for managedBy.
	for _, e := range p.raw.Managed {
		e.origin = p.gav.id()
		if props.expand(e.Scope) == "import" {
			p.imports = append(p.imports, e)
		} else {
			p.managed = append(p.managed, e)
		}
	}
	for _, e := range p.raw.ManagedPlugins {
		e.origin = p.gav.id()
		p.managedPlugins = append(p.managedPlugins, e)
	}
	// A child's repository replaces an inherited one with the same id.
	p.repositories = mergeRepositories(p.raw.Repositories, p.repositories)
	p.pluginRepositories = mergeRepositories(p.raw.PluginRepositories, p.pluginRepositories)
	r.poms[key] = p
	return p, nil
}

// safeExternal are the properties Maven 3.10.3 still takes from the
// session for a repository POM: those of the JVM and Maven, and the
// CI-friendly version properties.
func safeExternal(name string) bool {
	return strings.HasPrefix(name, "java.") || strings.HasPrefix(name, "os.") || strings.HasPrefix(name, "maven.") ||
		name == "file.separator" || name == "path.separator" || name == "line.separator" ||
		name == "revision" || name == "changelist" || name == "sha1"
}

// interpolation returns the values ${...} takes in the POM, in Maven's
// order: project.* and the base directory, the user properties, the
// model's properties, the system properties, then the environment (as
// ${NAME} too). A repository POM gets only its own properties and the
// safe session properties.
func (r *staticReader) interpolation(p *staticPOM, ctx buildCtx) properties {
	user, system, env := r.s.user, r.s.system, r.s.env
	if ctx.external {
		safe := func(m properties) properties {
			out := properties{}
			for k, v := range m {
				if safeExternal(k) {
					out[k] = v
				}
			}
			return out
		}
		user, system, env = safe(user), safe(system), nil
	}
	// Maven 3.9 and 3.10 take the project's packaging over the
	// properties when -D sets none (packagingProperty); with the version
	// not known, a value of another source that differs leaves
	// ${packaging} unresolved.
	undecided := false
	if _, set := user["packaging"]; !set && !ctx.external && ctx.packaging != "" {
		switch _, interpolation, known := packagingProperty(r.s.mavenVersion); {
		case interpolation:
			user = layer(properties{"packaging": ctx.packaging}, user)
		case !known:
			v, ok := layer(env, system, p.rawProps)["packaging"]
			undecided = ok && v != ctx.packaging
		}
	}
	values := layer(env, system, p.rawProps, user)
	if undecided {
		delete(values, "packaging")
	}
	raw := p.raw
	for k, v := range map[string]string{
		"project.groupId": first(raw.Group, raw.Parent.Group), "project.artifactId": raw.Artifact,
		"project.version":        first(raw.Version, raw.Parent.Version),
		"project.parent.groupId": raw.Parent.Group, "project.parent.artifactId": raw.Parent.Artifact,
		"project.parent.version": raw.Parent.Version,
	} {
		values[k] = strings.TrimSpace(v)
	}
	if ctx.dir != "" {
		values["project.basedir"], values["basedir"] = ctx.dir, ctx.dir
	}
	out := properties{}
	for k, v := range values {
		out[k] = values.expandAll(v)
	}
	return out
}

// inLocalRepo reports whether path is a file of the local repository.
func (r *staticReader) inLocalRepo(path string) bool {
	rel, err := filepath.Rel(r.s.localRepo, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// repoPOM returns the POM file of c in the local repository, or "".
func (r *staticReader) repoPOM(c coordinate) string {
	if c.Group == "" || c.Artifact == "" || c.Version == "" || strings.ContainsAny(c.id(), "${}[](),/\\") || strings.Contains(c.id(), "..") {
		return ""
	}
	file := filepath.Join(r.s.localRepo, filepath.FromSlash(strings.ReplaceAll(c.Group, ".", "/")), c.Artifact, c.Version, c.Artifact+"-"+c.Version+".pom")
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return file
}

// bom returns the imported BOM c: a project of the build with these
// coordinates, which Maven builds as a project, else the POM in the local
// repository. nil when neither exists.
func (r *staticReader) bom(c coordinate) *staticPOM {
	if p, ok := r.reactor[c]; ok {
		return p
	}
	if file := r.repoPOM(c); file != "" {
		if p, err := r.build(file, buildCtx{external: true, key: "repository"}, true); err == nil && p.gav == c {
			r.addMissing(&r.missingParents, p.missing)
			return p
		}
	}
	r.addMissing(&r.missingBOMs, c.id())
	return nil
}

// importList returns the BOM imports of the POM and its parents in Maven's
// order: the POM's first, a parent's only when the POM does not import the
// same BOM (by group, artifact, type and classifier); within one POM a
// profile's import replaces the POM's own.
func (p *staticPOM) importList() []entry {
	var keys []entryKey
	byKey := map[entryKey]entry{}
	for q := p; q != nil; q = q.parent {
		level := map[entryKey]bool{}
		for _, e := range q.imports {
			k := e.key(model.KindLibrary, p.props)
			if _, ok := byKey[k]; ok && !level[k] {
				continue
			}
			if _, ok := byKey[k]; !ok {
				keys = append(keys, k)
			}
			byKey[k], level[k] = e, true
		}
	}
	out := make([]entry, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out
}

// imported returns the dependency management p imports from BOMs, each
// entry expanded in its BOM: the first BOM to manage a dependency wins.
// stack holds the BOMs being read, so that a cycle stops.
func (r *staticReader) imported(p *staticPOM, stack []string) []entry {
	var out []entry
	seen := map[entryKey]bool{}
	for _, e := range p.importList() {
		if first(p.props.expand(e.Type), "jar") != "pom" {
			continue
		}
		c := coordinate{p.props.expand(e.Group), p.props.expand(e.Artifact), p.props.expand(e.Version)}
		if strings.Contains(c.id(), "${") || c.Version == "" || slices.Contains(stack, c.id()) {
			continue
		}
		bom := r.bom(c)
		if bom == nil {
			continue
		}
		for _, m := range r.management(bom, append(stack, c.id())) {
			if k := m.key(model.KindLibrary, nil); !seen[k] {
				seen[k] = true
				out = append(out, m)
			}
		}
	}
	return out
}

// management returns the effective dependency management of a BOM: its
// own and its parents', expanded, then what it imports.
func (r *staticReader) management(p *staticPOM, stack []string) []entry {
	var out []entry
	index := map[entryKey]int{}
	for _, e := range resolveAll(p.managed, p.props) {
		e.Group, e.Artifact, e.Type, e.Classifier = p.props.expand(e.Group), p.props.expand(e.Artifact), p.props.expand(e.Type), p.props.expand(e.Classifier)
		k := e.key(model.KindLibrary, nil)
		if i, ok := index[k]; ok {
			out[i] = e
			continue
		}
		index[k] = len(out)
		out = append(out, e)
	}
	for _, e := range r.imported(p, stack) {
		if _, ok := index[e.key(model.KindLibrary, nil)]; !ok {
			out = append(out, e)
		}
	}
	return out
}

// chain maps the coordinates of the POM and its parents in the build to
// them, for the mapping's walks from a POM to its parent; a parent from
// the local repository ends it, as one outside the reactor ends the
// effective POM's. A chain whose coordinates lead back to a POM already
// seen (unexpanded properties can make two POMs look alike) gives an empty
// map, so no walk loops.
func (r *staticReader) chain(p *staticPOM) map[coordinate]modulePOM {
	byGAV := map[coordinate]modulePOM{}
	for q := p; q != nil && !r.inLocalRepo(q.path); q = q.parent {
		if _, ok := byGAV[q.gav]; !ok {
			byGAV[q.gav] = r.modulePOM(q)
		}
	}
	seen := map[coordinate]bool{}
	for m, ok := byGAV[p.gav], true; ok; m, ok = byGAV[m.effective.Parent.coordinate] {
		if seen[m.effective.coordinate] {
			return map[coordinate]modulePOM{}
		}
		seen[m.effective.coordinate] = true
	}
	return byGAV
}

// matches reports whether the POM is the parent a child declares.
func (p *staticPOM) matches(parent entry) bool {
	return p.gav.Group == strings.TrimSpace(parent.Group) && p.gav.Artifact == strings.TrimSpace(parent.Artifact) &&
		(p.gav.Version == strings.TrimSpace(parent.Version) || strings.Contains(parent.Version, "${"))
}

func mergeRepositories(own, inherited []repository) []repository {
	out := slices.Clone(own)
	for _, r := range inherited {
		if !slices.ContainsFunc(out, func(o repository) bool { return strings.TrimSpace(o.ID) == strings.TrimSpace(r.ID) }) {
			out = append(out, r)
		}
	}
	return out
}

// mergeByID merges a profile's repositories into a POM's, as Maven injects
// a profile (checked with Maven 3.10.3): the profile's come first, then
// the POM's whose id the profile does not use.
func mergeByID(target, profile []repository) []repository {
	return mergeRepositories(profile, target)
}

// modulePOM gives the POM the shape the effective POM mapping takes: the
// declarations as written, and an "effective" POM built from them with
// properties expanded and missing versions taken from the dependency and
// plugin management of the POMs on disk and the BOMs they import.
func (r *staticReader) modulePOM(p *staticPOM) modulePOM {
	props := p.props
	imported := r.imported(p, []string{p.gav.id()})
	resolve := func(declared []entry, kind string, managed, imported []entry) []entry {
		index := map[entryKey]entry{}
		for _, e := range imported {
			if k := e.key(kind, nil); !hasKey(index, k) {
				index[k] = e
			}
		}
		for _, e := range managed {
			x := e
			x.Version, x.Scope = props.expand(e.Version), props.expand(e.Scope)
			index[e.key(kind, props)] = x
		}
		out := make([]entry, 0, len(declared))
		for _, e := range declared {
			x := e
			x.origin, x.declared = "", origin{}
			x.Version = props.expand(e.Version)
			x.Scope = props.expand(e.Scope)
			if strings.TrimSpace(x.Version) == "" {
				if m, ok := index[e.key(kind, props)]; ok {
					x.Version, x.origin = m.Version, m.origin
					x.Scope = first(x.Scope, m.Scope)
				}
			}
			x.Deps = resolveAll(e.Deps, props)
			x.Paths = resolveAll(e.Paths, props)
			out = append(out, x)
		}
		return out
	}
	eff := pom{coordinate: p.gav}
	eff.Parent.coordinate = coordinate{props.expand(p.raw.Parent.Group), props.expand(p.raw.Parent.Artifact), props.expand(p.raw.Parent.Version)}
	eff.Dependencies = resolve(p.raw.Dependencies, model.KindLibrary, p.managed, imported)
	eff.Managed = resolve(p.managed, model.KindLibrary, nil, nil)
	// Imported entries are part of the effective dependency management,
	// after the POMs' own; the compiler plugin's processor paths take
	// versions from them.
	for _, e := range imported {
		k := e.key(model.KindLibrary, nil)
		if !slices.ContainsFunc(eff.Managed, func(m entry) bool { return m.key(model.KindLibrary, props) == k }) {
			x := e
			x.origin, x.declared = "", origin{}
			eff.Managed = append(eff.Managed, x)
		}
	}
	eff.Plugins = resolve(p.raw.Plugins, model.KindPlugin, p.managedPlugins, nil)
	eff.ManagedPlugins = resolve(p.raw.ManagedPlugins, model.KindPlugin, nil, nil)
	eff.Extensions = resolve(p.raw.Extensions, model.KindBuildDep, nil, nil)
	eff.Reporting = resolve(p.raw.Reporting, model.KindPlugin, nil, nil)
	for _, list := range []struct {
		from []repository
		to   *[]repository
	}{{p.repositories, &eff.Repositories}, {p.pluginRepositories, &eff.PluginRepositories}} {
		for _, r := range list.from {
			*list.to = append(*list.to, repository{ID: props.expand(r.ID), URL: props.expand(r.URL)})
		}
		if !slices.ContainsFunc(*list.to, func(r repository) bool { return r.ID == mavenCentral.ID }) {
			*list.to = append(*list.to, mavenCentral)
		}
	}
	return modulePOM{path: p.path, data: p.data, raw: p.raw, effective: eff, props: props}
}

func hasKey(m map[entryKey]entry, k entryKey) bool {
	_, ok := m[k]
	return ok
}

func resolveAll(entries []entry, props properties) []entry {
	out := make([]entry, 0, len(entries))
	for _, e := range entries {
		x := e
		x.Version = props.expand(e.Version)
		x.Scope = props.expand(e.Scope)
		out = append(out, x)
	}
	return out
}

// expandAll expands properties until nothing changes, so that a property
// defined through another one resolves; a cycle stops after a few rounds.
func (v properties) expandAll(s string) string {
	for range 10 {
		next := v.expand(s)
		if next == s {
			break
		}
		s = next
	}
	return s
}

// relPath names a file relative to the build root for messages.
func relPath(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}
