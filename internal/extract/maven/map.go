package maven

import (
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Maven distinguishes managed dependencies by group, artifact, type and classifier.
type entryKey struct {
	group, artifact, packaging, classifier string
}

func (e entry) key(kind string, props properties) entryKey {
	group := props.expand(e.Group)
	if kind == model.KindPlugin {
		group = first(group, "org.apache.maven.plugins")
	}
	return entryKey{group, props.expand(e.Artifact), first(props.expand(e.Type), "jar"), props.expand(e.Classifier)}
}

func (m modulePOM) export(local map[coordinate]bool, byGAV map[coordinate]modulePOM) model.Module {
	raw, eff := m.raw, m.effective
	owners := m.versionOrigins(byGAV)
	module := model.Module{
		Name:               eff.Artifact,
		Dependencies:       []model.Dependency{},
		Repositories:       repositories(eff.Repositories),
		PluginRepositories: repositories(eff.PluginRepositories),
	}
	// row maps one declaration to a dependency; scope, if set, replaces the
	// declared scope. It returns false for a reactor project.
	row := func(e, match entry, kind, scope string) (model.Dependency, bool) {
		key := e.key(kind, m.props)
		version := strings.TrimSpace(e.Version)
		if version == "" || strings.Contains(version, "${") {
			version = first(match.Version, m.props.expand(version))
		}
		if local[coordinate{key.group, key.artifact, version}] {
			return model.Dependency{}, false
		}
		d := model.Dependency{
			Group: key.group, Artifact: key.artifact, Version: version, Kind: kind,
			Scope:  first(scope, first(m.props.expand(e.Scope), first(match.Scope, "compile"))),
			Source: &model.Source{File: m.path, Line: e.pos.startLine(m.data)},
		}
		if prop, ok := propertyName(e.Version); ok {
			d.ManagedBy = "property " + prop
			d.Source = m.propertySource(prop, byGAV, d.Source)
		} else if strings.TrimSpace(e.Version) == "" && (kind == model.KindLibrary || kind == model.KindPlugin) {
			d.ManagedBy = owners.managedBy(kind, match.origin)
		}
		if kind == model.KindPlugin {
			d.Scope = ""
		}
		// The external parent POM owns other versions but is itself an
		// upgradable declaration, so it is never "managed".
		if kind == model.KindBOM && d.Scope != "import" {
			d.Scope = "parent"
		}
		switch {
		case d.Scope == "system":
			d.UncheckedReason = "system-scoped dependency uses a local file"
		case version == "":
			d.UncheckedReason = "effective POM has no version"
		case strings.Contains(version, "${") || strings.Contains(key.group, "${") || strings.Contains(key.artifact, "${"):
			d.UncheckedReason = "unresolved Maven property"
		}
		return d, true
	}
	var add func(declared, effective []entry, kind, scope string)
	// nested adds what a declared plugin brings: its own dependencies, which
	// Maven resolves from the plugin repositories, and the compiler plugin's
	// annotation processor paths, which it resolves from the project's.
	nested := func(plugin, match entry) {
		add(plugin.Deps, match.Deps, model.KindBuildDep, m.props.expand(plugin.Artifact))
		key := plugin.key(model.KindPlugin, m.props)
		if key.group != "org.apache.maven.plugins" || key.artifact != "maven-compiler-plugin" {
			return
		}
		type pathKey struct {
			execution string
			entryKey
		}
		index := make(map[pathKey]entry, len(match.Paths))
		for _, p := range match.Paths {
			index[pathKey{p.execution, p.key(model.KindLibrary, m.props)}] = p
		}
		managed := make(map[entryKey]entry, len(eff.Managed))
		for _, e := range eff.Managed {
			managed[e.key(model.KindLibrary, m.props)] = e
		}
		for _, p := range plugin.Paths {
			key := p.key(model.KindLibrary, m.props)
			pathMatch := index[pathKey{p.execution, key}]
			// The compiler plugin takes a missing version from dependency
			// management; the effective POM leaves it empty.
			fromManagement := strings.TrimSpace(p.Version) == "" && strings.TrimSpace(pathMatch.Version) == ""
			if fromManagement {
				pathMatch = managed[key]
			}
			d, ok := row(p, pathMatch, model.KindLibrary, "annotationProcessor")
			if !ok {
				continue
			}
			if fromManagement {
				d.ManagedBy = ""
				d.UncheckedReason = "annotation processor path has no version and no dependencyManagement entry"
				if pathMatch.Version != "" {
					d.ManagedBy = owners.managedBy(model.KindLibrary, pathMatch.origin)
					d.UncheckedReason = ""
				}
			}
			module.Dependencies = append(module.Dependencies, d)
		}
	}
	add = func(declared, effective []entry, kind, scope string) {
		if len(declared) == 0 {
			return
		}
		index := make(map[entryKey]entry, len(effective))
		for _, e := range effective {
			index[e.key(kind, m.props)] = e
		}
		for _, e := range declared {
			match := index[e.key(kind, m.props)]
			if d, ok := row(e, match, kind, scope); ok {
				module.Dependencies = append(module.Dependencies, d)
			}
			if kind == model.KindPlugin {
				nested(e, match)
			}
		}
	}
	if raw.Parent.Artifact != "" {
		add([]entry{raw.Parent}, []entry{eff.Parent}, model.KindBOM, "")
	}
	add(raw.Dependencies, eff.Dependencies, model.KindLibrary, "")
	// Imports are expanded out of the effective POM. Their original coordinates
	// and property references survive only in the raw declaration.
	var managed, imports []entry
	for _, e := range raw.Managed {
		if m.props.expand(e.Scope) == "import" {
			imports = append(imports, e)
		} else {
			managed = append(managed, e)
		}
	}
	add(managed, eff.Managed, model.KindLibrary, "")
	add(imports, nil, model.KindBOM, "")
	add(raw.Plugins, eff.Plugins, model.KindPlugin, "")
	add(raw.ManagedPlugins, eff.ManagedPlugins, model.KindPlugin, "")
	add(raw.Extensions, eff.Extensions, model.KindBuildDep, "")
	add(versioned(raw.Reporting), eff.Reporting, model.KindPlugin, "")
	for _, p := range raw.Profiles {
		a := m.activeProfile(p)
		add(a.Dependencies, eff.Dependencies, model.KindLibrary, "")
		add(a.Managed, eff.Managed, model.KindLibrary, "")
		add(a.imports, nil, model.KindBOM, "")
		add(a.Plugins, eff.Plugins, model.KindPlugin, "")
		add(a.ManagedPlugins, eff.ManagedPlugins, model.KindPlugin, "")
		add(versioned(a.Reporting), eff.Reporting, model.KindPlugin, "")
	}
	return module
}

// versioned returns the <reporting> plugins that give a version. The site
// plugin takes that of the others from <build> or, failing that, the newest
// one; the effective POM has none.
func versioned(reporting []entry) []entry {
	return slices.DeleteFunc(slices.Clone(reporting), func(e entry) bool { return strings.TrimSpace(e.Version) == "" })
}

// activeProfile returns the declarations of a profile that are in the
// effective POM, with its BOM imports apart from the other managed entries.
func (m modulePOM) activeProfile(p profile) (active struct {
	profile
	imports []entry
}) {
	eff := m.effective
	var managed, imports []entry
	for _, e := range p.Managed {
		if m.props.expand(e.Scope) == "import" {
			imports = append(imports, e)
		} else {
			managed = append(managed, e)
		}
	}
	active.ID = p.ID
	active.Dependencies = m.activeEntries(p.Dependencies, eff.Dependencies, model.KindLibrary)
	active.Managed = m.activeEntries(managed, eff.Managed, model.KindLibrary)
	active.Plugins = m.activeEntries(p.Plugins, eff.Plugins, model.KindPlugin)
	active.ManagedPlugins = m.activeEntries(p.ManagedPlugins, eff.ManagedPlugins, model.KindPlugin)
	active.Reporting = m.activeEntries(p.Reporting, eff.Reporting, model.KindPlugin)
	evidence := len(active.Dependencies)+len(active.Managed)+len(active.Plugins)+len(active.ManagedPlugins)+len(active.Reporting) > 0
	active.imports = m.activeImports(imports, evidence)
	return active
}

// activeEntries returns the declarations of a profile that Maven merged into
// the effective POM: the verbose effective POM gives each entry's origin, and
// an entry of an active profile comes from this POM at the line of its own
// <artifactId>. Entries of inactive profiles are not in the effective POM.
func (m modulePOM) activeEntries(declared, effective []entry, kind string) []entry {
	from := make(map[entryKey]origin, len(effective))
	for _, e := range effective {
		from[e.key(kind, m.props)] = e.declared
	}
	var active []entry
	for _, e := range declared {
		o, ok := from[e.key(kind, m.props)]
		if ok && o.line == e.artifactLine && m.declares(o) {
			active = append(active, e)
		}
	}
	return active
}

// declares reports whether an origin's POM id names this module.
func (m modulePOM) declares(o origin) bool {
	parts := strings.Split(o.id, ":")
	return len(parts) == 3 && parts[0] == m.effective.Group && parts[1] == m.effective.Artifact
}

// activeImports returns a profile's BOM imports when the profile is active.
// Imports are expanded out of the effective POM, so a profile with nothing
// else is taken to be active when an imported entry names the BOM as origin.
func (m modulePOM) activeImports(imports []entry, active bool) []entry {
	if active {
		return imports
	}
	origins := make(map[string]bool, len(m.effective.Managed))
	for _, e := range m.effective.Managed {
		origins[e.origin] = true
	}
	var found []entry
	for _, e := range imports {
		if origins[m.props.expand(e.coordinate.id())] {
			found = append(found, e)
		}
	}
	return found
}

func propertyName(version string) (string, bool) {
	v := strings.TrimSpace(version)
	if !strings.HasPrefix(v, "${") || expr.FindString(v) != v {
		return "", false
	}
	return v[2 : len(v)-1], true
}

func (m modulePOM) propertySource(name string, byGAV map[coordinate]modulePOM, declaration *model.Source) *model.Source {
	for {
		for _, p := range m.raw.Properties.Entries {
			if p.XMLName.Local == name {
				return &model.Source{File: m.path, Line: p.pos.startLine(m.data)}
			}
		}
		parent, ok := byGAV[m.effective.Parent.coordinate]
		if !ok {
			return declaration
		}
		m = parent
	}
}

type versionOrigins struct {
	parent                      coordinate
	reactor, imports, inherited map[string]bool
}

func (m modulePOM) versionOrigins(reactor map[coordinate]modulePOM) versionOrigins {
	o := versionOrigins{reactor: map[string]bool{}, imports: map[string]bool{}, inherited: map[string]bool{}}
	for {
		o.reactor[m.effective.coordinate.id()] = true
		imports := slices.Clone(m.raw.Managed)
		for _, p := range m.raw.Profiles {
			imports = append(imports, m.activeProfile(p).imports...)
		}
		for _, e := range imports {
			if m.props.expand(e.Scope) == "import" {
				o.imports[m.props.expand(e.coordinate.id())] = true
			}
		}
		parent := m.effective.Parent.coordinate
		next, ok := reactor[parent]
		if !ok {
			o.parent = parent
			// Imported BOMs cannot supply plugins. Origins in plugin management
			// therefore identify ancestors even when the project also imports BOMs.
			for _, e := range m.effective.ManagedPlugins {
				o.inherited[e.origin] = true
			}
			return o
		}
		m = next
	}
}

func (o versionOrigins) managedBy(kind, origin string) string {
	management := "dependencyManagement"
	if kind == model.KindPlugin {
		management = "pluginManagement"
	}
	if o.parent.Artifact == "" || origin == "" || o.reactor[origin] ||
		strings.HasSuffix(origin, ":super-pom") || strings.HasSuffix(origin, ":default-lifecycle-bindings") {
		return management
	}
	if kind == model.KindLibrary && len(o.imports) > 0 {
		// For nested BOMs effective-pom preserves the originating POM but
		// flattens the import chain. Name a parent only when we can identify it.
		if o.imports[origin] || (origin != o.parent.id() && !o.inherited[origin]) {
			return management
		}
	}
	return "parent " + o.parent.Group + ":" + o.parent.Artifact
}

func (c coordinate) id() string {
	return strings.TrimSpace(c.Group) + ":" + strings.TrimSpace(c.Artifact) + ":" + strings.TrimSpace(c.Version)
}
