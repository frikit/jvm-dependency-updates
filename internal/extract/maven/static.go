package maven

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The static reader is the fallback for a build Maven cannot load, for
// example one whose parent POM is in a repository that cannot be reached.
// It reads pom.xml and its modules as files, with the parents that are on
// disk, and exports what they declare through the same mapping as the
// effective POM. What only Maven could add is missing: parents that are not
// on disk, profiles not active by default, properties from settings or the
// command line, and the super POM's plugin versions.

// noVersion is why a declaration without a version the POMs on disk give
// is unchecked: the version may come from a parent POM jvmup cannot read.
const noVersion = "no version in the POM files on disk; it may come from an imported BOM or a parent POM that was not read (Maven could not build the model)"

// mavenCentral is the repository Maven's super POM adds to every project,
// as the effective POM names it.
var mavenCentral = repository{ID: "central", URL: "https://repo.maven.apache.org/maven2"}

// staticPOM is one POM file read without Maven, with its parent if that is
// on disk.
type staticPOM struct {
	path   string
	data   []byte
	raw    pom // with the profiles active by default merged in
	parent *staticPOM
	// rawProps are the properties as written, the parents' overlaid by
	// this POM's; props adds project.* and expands them in this POM's
	// context, as Maven interpolates after inheritance.
	rawProps, props properties
	gav             coordinate
	// missing names the nearest parent that is not on disk, in this POM's
	// chain; empty when every parent was read.
	missing string
	// chains of inherited declarations, the farthest parent first.
	managed, managedPlugins          []entry
	repositories, pluginRepositories []repository
}

type staticReader struct {
	root  string
	poms  map[string]*staticPOM
	stack map[string]bool
}

// staticProject reads the build in root without Maven. It fails only when
// the root pom.xml cannot be read.
func staticProject(root string) (*model.Project, error) {
	r := &staticReader{root: root, poms: map[string]*staticPOM{}, stack: map[string]bool{}}
	project := &model.Project{Tool: "maven", Root: root, SchemaVersion: model.SchemaVersion}
	top, err := r.read(filepath.Join(root, "pom.xml"))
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
			m, err := r.read(path)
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
	}
	var missing []string
	for _, p := range reactor {
		module := p.modulePOM().export(local, p.chain())
		module.Name = first(module.Name, filepath.Base(filepath.Dir(p.path)))
		for i, d := range module.Dependencies {
			// The version may come from a parent jvmup could not read: never
			// guess it, and do not call it managed.
			if d.Version == "" && d.Scope != "system" {
				module.Dependencies[i].UncheckedReason = noVersion
				module.Dependencies[i].ManagedBy = ""
			}
		}
		project.Modules = append(project.Modules, module)
		if p.missing != "" && !slices.Contains(missing, p.missing) {
			missing = append(missing, p.missing)
		}
	}
	notOnDisk := ""
	if len(missing) > 0 {
		notOnDisk = " (" + strings.Join(missing, ", ") + ")"
	}
	project.Warnings = append([]string{"Maven could not build the model, so jvmup read the POM files itself (see errors). " +
		"Not included: declarations of parent POMs that are not on disk" + notOnDisk + ", of profiles not active by default, " +
		"properties set outside the POM files, and plugin versions from Maven's defaults; " +
		"a declaration left without a version is unchecked"}, project.Warnings...)

	wrapper, err := wrapperDependency(root)
	if err != nil {
		return nil, err
	}
	if wrapper != nil {
		project.Modules[0].Dependencies = append(project.Modules[0].Dependencies, *wrapper)
	}
	project.ToolVersion = mavenVersion(nil, wrapper)
	extensions, err := coreExtensions(root)
	if err != nil {
		project.Warnings = append(project.Warnings, err.Error())
	}
	project.Modules[0].Dependencies = append(project.Modules[0].Dependencies, extensions...)
	return project, nil
}

// read reads the POM at path and, through relativePath, its parents.
func (r *staticReader) read(path string) (*staticPOM, error) {
	path = filepath.Clean(path)
	if p, ok := r.poms[path]; ok {
		return p, nil
	}
	if r.stack[path] {
		return nil, fmt.Errorf("%s: parent cycle", relPath(r.root, path))
	}
	r.stack[path] = true
	defer delete(r.stack, path)

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: not found", relPath(r.root, path))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: cannot be read", relPath(r.root, path))
	}
	var raw pom
	if err := xml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", relPath(r.root, path), err)
	}
	if strings.TrimSpace(raw.Artifact) == "" {
		return nil, fmt.Errorf("%s: not a POM with an artifactId", relPath(r.root, path))
	}
	var extra struct {
		Parent struct {
			RelativePath *string `xml:"relativePath"`
		} `xml:"parent"`
		Profiles []struct {
			ActiveByDefault    string       `xml:"activation>activeByDefault"`
			Modules            []string     `xml:"modules>module"`
			Repositories       []repository `xml:"repositories>repository"`
			PluginRepositories []repository `xml:"pluginRepositories>pluginRepository"`
			Properties         struct {
				Entries []property `xml:",any"`
			} `xml:"properties"`
		} `xml:"profiles>profile"`
	}
	if err := xml.Unmarshal(data, &extra); err != nil {
		return nil, fmt.Errorf("%s: %w", relPath(r.root, path), err)
	}
	p := &staticPOM{path: path, data: data, raw: raw}

	// Profiles active by default are merged in; others are not evaluated.
	var profileProps []property
	for i, x := range extra.Profiles {
		if strings.TrimSpace(x.ActiveByDefault) != "true" || i >= len(raw.Profiles) {
			continue
		}
		a := raw.Profiles[i]
		p.raw.Modules = append(p.raw.Modules, x.Modules...)
		p.raw.Repositories = append(p.raw.Repositories, x.Repositories...)
		p.raw.PluginRepositories = append(p.raw.PluginRepositories, x.PluginRepositories...)
		p.raw.Dependencies = append(p.raw.Dependencies, a.Dependencies...)
		p.raw.Managed = append(p.raw.Managed, a.Managed...)
		p.raw.Plugins = append(p.raw.Plugins, a.Plugins...)
		p.raw.ManagedPlugins = append(p.raw.ManagedPlugins, a.ManagedPlugins...)
		profileProps = append(profileProps, x.Properties.Entries...)
	}
	p.raw.Profiles = nil

	// The parent: on disk when relativePath (default ../pom.xml) names a POM
	// with the same coordinates, as Maven checks it.
	if raw.Parent.Artifact != "" {
		rel := "../pom.xml"
		if rp := extra.Parent.RelativePath; rp != nil {
			rel = strings.TrimSpace(*rp)
		}
		if rel != "" {
			parentPath := filepath.Join(filepath.Dir(path), filepath.FromSlash(rel))
			if info, err := os.Stat(parentPath); err == nil && info.IsDir() {
				parentPath = filepath.Join(parentPath, "pom.xml")
			}
			if parent, err := r.read(parentPath); err == nil && parent.matches(raw.Parent) {
				p.parent = parent
			}
		}
	}

	p.rawProps = properties{}
	if p.parent != nil {
		maps.Copy(p.rawProps, p.parent.rawProps)
	}
	for _, prop := range slices.Concat(raw.Properties.Entries, profileProps) {
		p.rawProps[prop.XMLName.Local] = strings.TrimSpace(prop.Value)
	}
	props := maps.Clone(p.rawProps)
	group, version := first(raw.Group, raw.Parent.Group), first(raw.Version, raw.Parent.Version)
	dir := filepath.Dir(path)
	for k, v := range map[string]string{
		"project.groupId": group, "project.artifactId": raw.Artifact, "project.version": version,
		"project.parent.groupId": raw.Parent.Group, "project.parent.artifactId": raw.Parent.Artifact,
		"project.parent.version": raw.Parent.Version,
		"project.basedir":        dir, "basedir": dir,
	} {
		props[k] = strings.TrimSpace(v)
	}
	p.props = properties{}
	for k, v := range props {
		p.props[k] = props.expandAll(v)
	}
	props = p.props
	p.gav = coordinate{props.expand(group), props.expand(raw.Artifact), props.expand(version)}

	if p.parent != nil {
		p.missing = p.parent.missing
		p.managed = slices.Clone(p.parent.managed)
		p.managedPlugins = slices.Clone(p.parent.managedPlugins)
		p.repositories = slices.Clone(p.parent.repositories)
		p.pluginRepositories = slices.Clone(p.parent.pluginRepositories)
	} else if raw.Parent.Artifact != "" {
		p.missing = coordinate{props.expand(raw.Parent.Group), props.expand(raw.Parent.Artifact), props.expand(raw.Parent.Version)}.id()
	}
	for _, e := range p.raw.Managed {
		if props.expand(e.Scope) != "import" {
			p.managed = append(p.managed, e)
		}
	}
	p.managedPlugins = append(p.managedPlugins, p.raw.ManagedPlugins...)
	// A child's repository replaces an inherited one with the same id.
	p.repositories = mergeRepositories(p.raw.Repositories, p.repositories)
	p.pluginRepositories = mergeRepositories(p.raw.PluginRepositories, p.pluginRepositories)
	r.poms[path] = p
	return p, nil
}

// chain maps the coordinates of the POM and its parents on disk to them,
// for the mapping's walks from a POM to its parent. A chain whose
// coordinates lead back to a POM already seen (unexpanded properties can
// make two POMs look alike) gives an empty map, so no walk loops.
func (p *staticPOM) chain() map[coordinate]modulePOM {
	byGAV := map[coordinate]modulePOM{}
	for q := p; q != nil; q = q.parent {
		if _, ok := byGAV[q.gav]; !ok {
			byGAV[q.gav] = q.modulePOM()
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

// modulePOM gives the POM the shape the effective POM mapping takes: the
// declarations as written, and an "effective" POM built from them with
// properties expanded and missing versions taken from the dependency and
// plugin management of the POMs on disk.
func (p *staticPOM) modulePOM() modulePOM {
	props := p.props
	resolve := func(declared []entry, kind string, managed []entry) []entry {
		index := map[entryKey]entry{}
		for _, e := range managed {
			index[e.key(kind, props)] = e
		}
		out := make([]entry, 0, len(declared))
		for _, e := range declared {
			x := e
			x.origin, x.declared = "", origin{}
			x.Version = props.expand(e.Version)
			x.Scope = props.expand(e.Scope)
			if strings.TrimSpace(x.Version) == "" {
				if m, ok := index[e.key(kind, props)]; ok {
					x.Version = props.expand(m.Version)
					x.Scope = first(x.Scope, props.expand(m.Scope))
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
	eff.Dependencies = resolve(p.raw.Dependencies, model.KindLibrary, p.managed)
	eff.Managed = resolve(p.managed, model.KindLibrary, nil)
	eff.Plugins = resolve(p.raw.Plugins, model.KindPlugin, p.managedPlugins)
	eff.ManagedPlugins = resolve(p.raw.ManagedPlugins, model.KindPlugin, nil)
	eff.Extensions = resolve(p.raw.Extensions, model.KindBuildDep, nil)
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
