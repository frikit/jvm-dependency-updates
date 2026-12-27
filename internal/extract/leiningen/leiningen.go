// Package leiningen reads the dependencies of a Leiningen project from its
// project.clj, without running lein. project.clj is code: only literal data
// and versions bound with a top-level (def name "string") are understood;
// anything else is reported as unchecked or as a warning.
package leiningen

import (
	"context"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"

	"github.com/frikit/jvm-dependency-updates/internal/edn"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/clojure"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const file = "project.clj"

// managedBy marks a dependency whose version comes from :managed-dependencies.
const managedBy = "managed-dependencies"

type Extractor struct{}

var _ extract.Extractor = Extractor{}

func (Extractor) Name() string { return "leiningen" }

func (Extractor) Detect(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, file))
	return err == nil && info.Mode().IsRegular()
}

type parser struct {
	path        string
	defs        map[string]edn.Value // top-level (def name value)
	module      model.Module
	pluginRepos []repo
	hasPlugin   bool // :plugin-repositories was declared
	replace     bool // :repositories ^:replace drops the defaults
	declared    []repo
	mirrors     []mirror
	warnings    []string
	// auth is the :auth profile's :repository-auth; gpg decrypts
	// credentials.clj.gpg when a repository asks for it.
	auth *authMap
	gpg  *gpgCredentials
}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, file)
	data, err := readfile.Read(path)
	if err != nil {
		return nil, err
	}
	forms, err := edn.ReadAll(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	p := &parser{path: path, defs: map[string]edn.Value{}}
	var project *edn.Value
	for i, f := range forms {
		if f.Kind != edn.List || len(f.Items) == 0 || f.Items[0].Kind != edn.Symbol {
			continue
		}
		switch f.Items[0].Str {
		case "def":
			if len(f.Items) == 3 && f.Items[1].Kind == edn.Symbol {
				p.defs[f.Items[1].Str] = f.Items[2]
			}
		case "defproject":
			if project == nil {
				project = &forms[i]
			}
		}
	}
	if project == nil {
		return nil, fmt.Errorf("%s: no defproject form", path)
	}
	items := project.Items
	if len(items) < 3 || (items[1].Kind != edn.Symbol && items[1].Kind != edn.String) {
		return nil, clojure.ErrorAt(path, project.Line, "defproject needs a name and a version")
	}
	if len(items)%2 == 0 {
		return nil, clojure.ErrorAt(path, project.Line, "defproject has a key without a value")
	}
	group, artifact := clojure.Lib(items[1].Str)
	p.module = model.Module{Name: artifact, Dependencies: []model.Dependency{}}
	if group != artifact {
		p.module.Name = group + "/" + artifact
	}
	for i := 3; i+1 < len(items); i += 2 {
		if err := p.key(items[i], items[i+1], ""); err != nil {
			return nil, err
		}
	}
	if len(p.module.Dependencies) == 0 {
		return nil, fmt.Errorf("%s: no dependencies, plugins or parent project declared", path)
	}
	var repos []repo
	if !p.replace {
		for _, r := range clojure.Defaults() {
			repos = append(repos, repo{Repository: r, raw: r.URL})
		}
	}
	repos = merge(repos, p.declared)
	var plugins []repo
	if p.hasPlugin {
		// Plugins are resolved from :repositories plus :plugin-repositories.
		plugins = merge(append([]repo(nil), repos...), p.pluginRepos)
	}
	// Mirrors replace repositories by ID, so they apply after the merge.
	repos, plugins = p.mirror(repos), p.mirror(plugins)
	p.module.Repositories = models(repos)
	if p.hasPlugin {
		p.module.PluginRepositories = models(plugins)
	}
	out := &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}
	if !opts.SkipBuildConfig {
		home := leinHome()
		p.auth = profileAuth(home, p.warn)
		p.gpg = &gpgCredentials{ctx: ctx, file: filepath.Join(home, "credentials.clj.gpg")}
		if creds := p.credentials(append(repos, plugins...)); len(creds) > 0 {
			out.Build = &model.BuildConfig{Credentials: creds}
		}
	}
	out.Modules, out.Warnings = []model.Module{p.module}, p.warnings
	return out, nil
}

func (p *parser) warnf(line int, format string, args ...any) {
	p.warnings = append(p.warnings, fmt.Sprintf("%s:%d: ", p.path, line)+fmt.Sprintf(format, args...))
}

// key handles one defproject or profile entry. profile is empty at the top level.
func (p *parser) key(k, v edn.Value, profile string) error {
	if k.Kind != edn.Keyword {
		return clojure.ErrorAt(p.path, k.Line, "expected a keyword, found "+k.String())
	}
	scope := ""
	if profile != "" {
		scope = "profile :" + profile
	}
	switch k.Str {
	case "dependencies":
		return p.dependencies(v, scope, model.KindLibrary)
	case "managed-dependencies":
		if scope != "" {
			scope += " "
		}
		return p.dependencies(v, scope+"managed", model.KindLibrary)
	case "plugins":
		return p.dependencies(v, scope, model.KindPlugin)
	case "repositories":
		if profile == "" && v.HasMeta("replace") {
			p.replace = true
		}
		p.declared = append(p.declared, p.repositories(v)...)
	case "plugin-repositories":
		p.hasPlugin = true
		p.pluginRepos = append(p.pluginRepos, p.repositories(v)...)
	case "parent-project":
		return p.parent(v)
	case "mirrors":
		p.readMirrors(v)
	case "profiles":
		if profile != "" {
			return nil
		}
		if v.Kind != edn.Map {
			p.warnf(v.Line, ":profiles is not a literal map; not read")
			return nil
		}
		for i := 0; i < len(v.Items); i += 2 {
			name, body := v.Items[i], v.Items[i+1]
			// A composite profile is a vector of profile names and maps.
			bodies := []edn.Value{body}
			if body.Kind == edn.Vector {
				bodies = body.Items
			}
			for _, b := range bodies {
				if b.Kind != edn.Map {
					continue
				}
				for j := 0; j < len(b.Items); j += 2 {
					if err := p.key(b.Items[j], b.Items[j+1], name.Str); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (p *parser) dependencies(v edn.Value, scope, kind string) error {
	if v.Kind != edn.Vector {
		p.warnf(v.Line, "dependencies computed by code are not read: %s", v)
		return nil
	}
	for _, dep := range v.Items {
		if dep.Kind != edn.Vector {
			p.warnf(dep.Line, "dependency is not a literal vector; not read: %s", dep)
			continue
		}
		d, err := p.dependency(dep, scope, kind)
		if err != nil {
			return err
		}
		p.module.Dependencies = append(p.module.Dependencies, d)
	}
	return nil
}

// dependency reads [group/name "version" & opts]. The version may be
// omitted or nil when :managed-dependencies supplies it.
func (p *parser) dependency(dep edn.Value, scope, kind string) (model.Dependency, error) {
	if len(dep.Items) == 0 || (dep.Items[0].Kind != edn.Symbol && dep.Items[0].Kind != edn.String) {
		return model.Dependency{}, clojure.ErrorAt(p.path, dep.Line, "dependency must start with a name: "+dep.String())
	}
	name := dep.Items[0]
	group, artifact := clojure.Lib(name.Str)
	if kind == model.KindLibrary {
		kind = clojure.Kind(group, artifact)
	}
	d := model.Dependency{Group: group, Artifact: artifact, Kind: kind, Scope: scope, Source: &model.Source{File: p.path, Line: name.Line}}
	opts := dep.Items[1:]
	// An odd number of elements after the name means a version (possibly nil)
	// comes first; otherwise only options follow.
	if len(opts)%2 == 1 && opts[0].Kind != edn.Nil {
		d.Version, d.UncheckedReason = p.version(opts[0])
	} else {
		d.ManagedBy = managedBy
		d.UncheckedReason = "version managed by :managed-dependencies"
	}
	if len(opts)%2 == 1 {
		opts = opts[1:]
	}
	for i := 0; i+1 < len(opts); i += 2 {
		if opts[i].Kind == edn.Keyword && opts[i].Str == "scope" && opts[i+1].Kind == edn.String && d.Scope == "" {
			d.Scope = opts[i+1].Str
		}
	}
	return d, nil
}

// version returns a literal version, or why it cannot be checked.
func (p *parser) version(v edn.Value) (string, string) {
	if head, arg, ok := v.Form(); ok && head == edn.Unquote && arg.Kind == edn.Symbol {
		if def, ok := p.defs[arg.Str]; ok && def.Kind == edn.String {
			return def.Str, ""
		}
		return "", "version " + v.String() + " is not a literal string"
	}
	if v.Kind == edn.String {
		return v.Str, ""
	}
	return "", "version is computed by code: " + v.String()
}

// repositories reads [["id" "url"] ["id" {:url "url"}] ...] (or a map of id
// to the same values). URLs come back without userinfo.
func (p *parser) repositories(v edn.Value) []repo {
	var pairs [][2]edn.Value
	switch v.Kind {
	case edn.Vector:
		for _, e := range v.Items {
			if e.Kind != edn.Vector || len(e.Items) != 2 {
				p.warnf(e.Line, "repository is not an [id url] vector; not used")
				continue
			}
			pairs = append(pairs, [2]edn.Value{e.Items[0], e.Items[1]})
		}
	case edn.Map:
		for i := 0; i < len(v.Items); i += 2 {
			pairs = append(pairs, [2]edn.Value{v.Items[i], v.Items[i+1]})
		}
	default:
		p.warnf(v.Line, "repositories are not literal data; not used")
		return nil
	}
	var out []repo
	for _, pair := range pairs {
		id, desc := pair[0], pair[1]
		var settings edn.Value
		if desc.Kind == edn.Map {
			settings = desc
			desc, _ = desc.Get("url")
		}
		if id.Kind != edn.String || desc.Kind != edn.String {
			if desc.Kind != edn.Nil {
				p.warnf(id.Line, "repository has no literal id and URL; not used")
			}
			continue
		}
		r, err := clojure.AddRepository(nil, id.Str, desc.Str)
		if err != nil {
			p.warnf(desc.Line, "%v", err)
			continue
		}
		out = append(out, repo{Repository: r[0], settings: settings, raw: desc.Str, line: id.Line})
	}
	return out
}

// parent reads lein-parent's :parent-project {:coords [g/a "v"] :path ".."}.
func (p *parser) parent(v edn.Value) error {
	if v.Kind == edn.Vector { // [:coords [...] :inherit [...]]
		v = edn.Value{Kind: edn.Map, Line: v.Line, Items: v.Items}
		if len(v.Items)%2 != 0 {
			return clojure.ErrorAt(p.path, v.Line, ":parent-project has a key without a value")
		}
	}
	if v.Kind != edn.Map {
		p.warnf(v.Line, ":parent-project is not literal data; not read")
		return nil
	}
	if coords, ok := v.Get("coords"); ok && coords.Kind == edn.Vector {
		d, err := p.dependency(coords, "parent-project", model.KindLibrary)
		if err != nil {
			return err
		}
		p.module.Dependencies = append(p.module.Dependencies, d)
	} else if path, ok := v.Get("path"); ok {
		p.warnf(path.Line, "parent project at %s is not read", path)
	}
	return nil
}
