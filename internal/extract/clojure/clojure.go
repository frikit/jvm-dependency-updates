// Package clojure reads the dependencies of a Clojure CLI (tools.deps) project
// from its deps.edn, without running the clj tool.
package clojure

import (
	"context"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/edn"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

const file = "deps.edn"

type Extractor struct{}

var _ extract.Extractor = Extractor{}

func (Extractor) Name() string { return "clojure" }

func (Extractor) Detect(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, file))
	return err == nil && info.Mode().IsRegular()
}

// Alias keys that hold a deps map: extra deps, forced versions, and deps
// that replace the project's (:deps and :replace-deps are synonyms).
var aliasDepKeys = map[string]bool{"extra-deps": true, "override-deps": true, "replace-deps": true, "deps": true}

func (e Extractor) Extract(_ context.Context, dir string, _ extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, file)
	data, err := readfile.Read(path)
	if err != nil {
		return nil, err
	}
	doc, err := edn.ReadOne(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Kind != edn.Map {
		return nil, ErrorAt(path, doc.Line, "deps.edn must be a map, not a "+doc.Kind.String())
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}
	m := model.Module{Name: filepath.Base(root), Dependencies: []model.Dependency{}, Repositories: Defaults()}
	add := func(deps edn.Value, scope string) error {
		if deps.Kind == edn.Nil {
			return nil
		}
		if deps.Kind != edn.Map {
			return ErrorAt(path, deps.Line, "dependencies must be a map, not a "+deps.Kind.String())
		}
		for i := 0; i < len(deps.Items); i += 2 {
			d, err := dependency(path, deps.Items[i], deps.Items[i+1])
			if err != nil {
				return err
			}
			d.Scope = scope
			m.Dependencies = append(m.Dependencies, d)
		}
		return nil
	}
	if deps, ok := doc.Get("deps"); ok {
		if err := add(deps, ""); err != nil {
			return nil, err
		}
	}
	if aliases, ok := doc.Get("aliases"); ok && aliases.Kind == edn.Map {
		for i := 0; i < len(aliases.Items); i += 2 {
			name, alias := aliases.Items[i], aliases.Items[i+1]
			if name.Kind != edn.Keyword || alias.Kind != edn.Map {
				continue // e.g. an alias that is only a vector of paths
			}
			for j := 0; j < len(alias.Items); j += 2 {
				if k := alias.Items[j]; k.Kind == edn.Keyword && aliasDepKeys[k.Str] {
					if err := add(alias.Items[j+1], "alias :"+name.Str); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	var refused []string
	if repos, ok := doc.Get("mvn/repos"); ok {
		if repos.Kind != edn.Map {
			return nil, ErrorAt(path, repos.Line, ":mvn/repos must be a map")
		}
		for i := 0; i < len(repos.Items); i += 2 {
			id, desc := repos.Items[i], repos.Items[i+1]
			if id.Kind != edn.String {
				return nil, ErrorAt(path, id.Line, "repository name must be a string")
			}
			// tools.deps drops a repository whose descriptor is nil.
			if desc.Kind == edn.Nil {
				m.Repositories = RemoveRepository(m.Repositories, id.Str)
				continue
			}
			u, _ := desc.Get("url")
			if u.Kind != edn.String {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s:%d: repository %q has no literal :url; not used", path, id.Line, id.Str))
				continue
			}
			// tools.deps checks the URL as written, before it parses it.
			if refuseHTTP(u.Str) {
				refused = append(refused, fmt.Sprintf("%q (%s)", id.Str, redact.URL(u.Str)))
				continue
			}
			if m.Repositories, err = AddRepository(m.Repositories, id.Str, u.Str); err != nil {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s:%d: %v", path, u.Line, err))
			}
		}
	}
	if len(m.Dependencies) == 0 {
		return nil, fmt.Errorf("%s: no dependencies declared in :deps or :aliases", path)
	}
	p.Modules = []model.Module{m}
	refuse(p, &p.Modules[0], refused)
	RefuseHTTP(p)
	return p, nil
}

// refuseHTTP reports whether the Clojure CLI refuses the repository URL
// raw: one that starts with http: while CLOJURE_CLI_ALLOW_HTTP_REPO is not
// set (remote-repo in tools.deps' maven.clj).
func refuseHTTP(raw string) bool {
	_, allowed := os.LookupEnv("CLOJURE_CLI_ALLOW_HTTP_REPO")
	return !allowed && strings.HasPrefix(raw, "http:")
}

// refuse makes module m ask no repository, as the Clojure CLI asks none
// when it refuses the repositories refused, with a warning for each.
func refuse(p *model.Project, m *model.Module, refused []string) {
	if len(refused) == 0 {
		return
	}
	for _, r := range refused {
		p.Warnings = append(p.Warnings, "repository "+r+": the Clojure CLI refuses http repositories unless CLOJURE_CLI_ALLOW_HTTP_REPO is set, and fails before it asks any repository; jvmup asks none")
	}
	m.Repositories, m.PluginRepositories = nil, nil
	m.RepositoriesIncomplete = "the Clojure CLI refuses the http repository " + refused[0] + " unless CLOJURE_CLI_ALLOW_HTTP_REPO is set, and asks no repository"
}

// RefuseHTTP applies the Clojure CLI's refusal of http: repositories to a
// Clojure CLI model, exported or read with --model: tools.deps throws
// "Invalid repo url (http not supported)" for one unless
// CLOJURE_CLI_ALLOW_HTTP_REPO is set (remote-repo in tools.deps'
// maven.clj), and the CLI fails before it asks any repository. So jvmup asks
// none of the module's repositories or plugin repositories, with a warning
// per refused one, and what it would have looked up is unchecked. It runs
// before any lookup.
func RefuseHTTP(p *model.Project) {
	if p.Tool != "clojure" {
		return
	}
	for i := range p.Modules {
		m := &p.Modules[i]
		var refused []string
		for _, r := range slices.Concat(m.Repositories, m.PluginRepositories) {
			if refuseHTTP(r.URL) {
				refused = append(refused, fmt.Sprintf("%q (%s)", r.ID, redact.URL(r.URL)))
			}
		}
		refuse(p, m, refused)
	}
}

func dependency(path string, lib, coord edn.Value) (model.Dependency, error) {
	if lib.Kind != edn.Symbol {
		return model.Dependency{}, ErrorAt(path, lib.Line, "dependency name must be a symbol, not "+lib.String())
	}
	group, artifact := Lib(lib.Str)
	d := model.Dependency{Group: group, Artifact: artifact, Kind: Kind(group, artifact), Source: &model.Source{File: path, Line: lib.Line}}
	if coord.Kind != edn.Map {
		d.UncheckedReason = "coordinate is not a map: " + coord.String()
		return d, nil
	}
	has := func(k string) bool { _, ok := coord.Get(k); return ok }
	switch {
	case has("mvn/version"):
		v, _ := coord.Get("mvn/version")
		if v.Kind == edn.String {
			d.Version = v.Str
		} else {
			d.UncheckedReason = ":mvn/version is not a string: " + v.String()
		}
	case has("local/root"):
		root, _ := coord.Get("local/root")
		d.UncheckedReason = "local dependency " + root.String() + " (not followed)"
	case has("git/url") || has("git/sha") || has("git/tag") || has("sha"):
		d.UncheckedReason = "git dependency"
		if tag, ok := coord.Get("git/tag"); ok && tag.Kind == edn.String {
			d.Version = tag.Str
			d.UncheckedReason = "git dependency at tag " + tag.Str
		}
	default:
		d.UncheckedReason = "unknown coordinate type " + coord.String()
	}
	return d, nil
}

// Lib splits a Clojure lib name: org/name is group org and artifact name, a
// bare name is used for both, and a $classifier suffix is dropped.
func Lib(name string) (group, artifact string) {
	name, _, _ = strings.Cut(name, "$")
	if g, a, ok := strings.Cut(name, "/"); ok {
		return g, a
	}
	return name, name
}

// Kind is language for Clojure itself and library for everything else.
func Kind(group, artifact string) string {
	if group == "org.clojure" && artifact == "clojure" {
		return model.KindScala
	}
	return model.KindLibrary
}

// Defaults are the repositories every Clojure build tool uses unless told
// otherwise: Maven Central, then Clojars.
func Defaults() []model.Repository {
	return []model.Repository{model.MavenCentral, model.Clojars}
}

// AddRepository appends a repository, or replaces the URL of the one with the
// same ID in place. The user and password written into the URL stay, as
// written: Leiningen and the Clojure CLI send them (observed with
// Leiningen 2.13.1 and Clojure CLI 1.12.8.1686), and extract.MoveUserinfo
// takes them out of the model for the lookups.
func AddRepository(repos []model.Repository, id, raw string) ([]model.Repository, error) {
	u, err := redact.Repository(raw)
	if redact.Refused(err) {
		return repos, err
	}
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return repos, fmt.Errorf("repository %q: unsupported URL", id)
	}
	r := model.Repository{ID: id, URL: extract.WithUserinfo(u.String(), raw)}
	for i := range repos {
		if repos[i].ID == id {
			repos[i] = r
			return repos, nil
		}
	}
	return append(repos, r), nil
}

// RemoveRepository drops the repository with this ID.
func RemoveRepository(repos []model.Repository, id string) []model.Repository {
	out := repos[:0:0]
	for _, r := range repos {
		if r.ID != id {
			out = append(out, r)
		}
	}
	return out
}

// ErrorAt is an error located at a line of a file.
func ErrorAt(path string, line int, msg string) error {
	return fmt.Errorf("%s: %w", path, &edn.Error{Line: line, Msg: msg})
}
