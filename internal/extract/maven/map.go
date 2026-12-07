package maven

import (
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
			d.Unchecked = "system-scoped dependency uses a local file"
		case version == "":
			d.Unchecked = "effective POM has no version"
		case strings.Contains(version, "${") || strings.Contains(key.group, "${") || strings.Contains(key.artifact, "${"):
			d.Unchecked = "unresolved Maven property"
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
				d.Unchecked = "annotation processor path has no version and no dependencyManagement entry"
				if pathMatch.Version != "" {
					d.ManagedBy = owners.managedBy(model.KindLibrary, pathMatch.origin)
					d.Unchecked = ""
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
	return module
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
		for _, e := range m.raw.Managed {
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
