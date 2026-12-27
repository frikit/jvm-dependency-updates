// Package amper reads the dependencies of a Kotlin Toolchain project
// (formerly JetBrains Amper) from project.yaml, module.yaml, module
// templates and the project catalog, without running the toolchain.
package amper

import (
	"context"
	"errors"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
)

const (
	projectFile = "project.yaml"
	moduleFile  = "module.yaml"
)

// Default repositories, replaced or disabled by a repository with their id.
var (
	mavenCentral = model.Repository{ID: "mavenCentral", URL: "https://repo1.maven.org/maven2/"}
	mavenGoogle  = model.Repository{ID: "mavenGoogle", URL: "https://maven.google.com/"}
)

// Extractor reads Kotlin Toolchain (Amper) projects.
type Extractor struct{}

func (Extractor) Name() string { return "amper" }

// Detect accepts a module.yaml, or a project.yaml that lists modules:
// project.yaml alone is a common name in other ecosystems.
func (Extractor) Detect(dir string) bool {
	if isFile(filepath.Join(dir, moduleFile)) {
		return true
	}
	data, err := readfile.Read(filepath.Join(dir, projectFile))
	return err == nil && projectModules.Match(data)
}

var projectModules = regexp.MustCompile(`(?m)^modules[ \t]*:`)

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (e Extractor) Extract(_ context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dirs, err := moduleDirs(root)
	if err != nil {
		return nil, err
	}
	catalog, err := readCatalog(root)
	if err != nil {
		return nil, err
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}
	for _, d := range dirs {
		r, err := readModule(root, d, catalog, !opts.SkipBuildConfig)
		if err != nil {
			return nil, err
		}
		p.Modules = append(p.Modules, *r.module)
		p.Warnings = append(p.Warnings, r.warnings...)
		for _, repo := range r.repos {
			if c, ok := r.creds[repo.ID]; ok {
				extract.AddCredentials(p, c)
			}
		}
	}
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("no module.yaml found in %s or the modules its project.yaml lists", root)
	}
	for _, w := range wrappers {
		m, err := w.module(root)
		if err != nil {
			return nil, err
		}
		if m != nil {
			p.Modules = append(p.Modules, *m)
		}
	}
	return p, nil
}

// moduleDirs lists the root module, if any, then the directories that the
// project.yaml modules globs match and that hold a module.yaml.
func moduleDirs(root string) ([]string, error) {
	var dirs []string
	if isFile(filepath.Join(root, moduleFile)) {
		dirs = append(dirs, root)
	}
	file := filepath.Join(root, projectFile)
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return dirs, nil
	}
	if err != nil {
		return nil, err
	}
	doc, err := yamlite.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	modules := doc.Get("modules")
	if modules.Null() {
		return dirs, nil
	}
	if modules.Kind != yamlite.List {
		return nil, fmt.Errorf("%s: line %d: modules must be a list", file, modules.Line)
	}
	for _, item := range modules.Items {
		pattern, ok := item.Text()
		if !ok || pattern == "" {
			return nil, fmt.Errorf("%s: line %d: a module must be a path", file, item.Line)
		}
		alternatives, ok := expandBraces(pattern)
		if !ok {
			return nil, fmt.Errorf("%s: line %d: more than %d alternatives in a path", file, item.Line, maxAlternatives)
		}
		for _, alt := range alternatives {
			matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(alt)))
			if err != nil {
				return nil, fmt.Errorf("%s: line %d: %v", file, item.Line, err)
			}
			slices.Sort(matches)
			for _, m := range matches {
				if isFile(filepath.Join(m, moduleFile)) && !slices.Contains(dirs, m) {
					dirs = append(dirs, m)
				}
			}
		}
	}
	return dirs, nil
}

const maxAlternatives = 1000

// expandBraces expands {a,b} alternatives, which filepath.Glob lacks; ok is
// false when there are more than maxAlternatives.
func expandBraces(pattern string) (out []string, ok bool) {
	open := strings.IndexByte(pattern, '{')
	end := strings.IndexByte(pattern[open+1:], '}')
	if open < 0 || end < 0 {
		return []string{pattern}, true
	}
	end += open + 1
	for _, alt := range strings.Split(pattern[open+1:end], ",") {
		more, ok := expandBraces(pattern[:open] + alt + pattern[end+1:])
		if out = append(out, more...); !ok || len(out) > maxAlternatives {
			return nil, false
		}
	}
	return out, true
}

type reader struct {
	root      string
	catalog   map[string]library
	deps      []model.Dependency
	repos     []model.Repository
	bomOwners []string
	visited   map[string]bool
	warnings  []string
	module    *model.Module
	// readCreds is false for jvmup export, which sends nothing.
	readCreds bool
	// creds are the credentials of the repositories in repos, by ID.
	creds map[string]model.Credential
}

func readModule(root, dir string, catalog map[string]library, readCreds bool) (*reader, error) {
	r := &reader{root: root, catalog: catalog, repos: []model.Repository{mavenCentral, mavenGoogle}, visited: map[string]bool{},
		readCreds: readCreds, creds: map[string]model.Credential{}}
	if err := r.readFile(filepath.Join(dir, moduleFile)); err != nil {
		return nil, err
	}
	for i := range r.deps {
		d := &r.deps[i]
		if d.Version != "" || d.UncheckedReason != "" || d.Kind == model.KindBOM {
			continue
		}
		if len(r.bomOwners) > 0 {
			d.ManagedBy = "bom " + strings.Join(r.bomOwners, ", ")
		} else {
			d.UncheckedReason = "no version and no BOM"
		}
	}
	name, err := filepath.Rel(root, dir)
	if err != nil {
		return nil, err
	}
	if name == "." {
		name = filepath.Base(root)
	}
	if r.deps == nil {
		r.deps = []model.Dependency{}
	}
	r.module = &model.Module{Name: filepath.ToSlash(name), Dependencies: r.deps, Repositories: r.repos}
	return r, nil
}

// readFile reads a module file or template: first the templates it applies,
// then its own dependencies and repositories.
func (r *reader) readFile(file string) error {
	if r.visited[file] {
		return nil
	}
	r.visited[file] = true
	data, err := readfile.Read(file)
	if err != nil {
		return err
	}
	doc, err := yamlite.Parse(data)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if doc.Null() {
		return nil
	}
	if doc.Kind != yamlite.Map {
		return fmt.Errorf("%s: line %d: expected a map", file, doc.Line)
	}
	if apply := doc.Get("apply"); !apply.Null() {
		if apply.Kind != yamlite.List {
			return fmt.Errorf("%s: line %d: apply must be a list", file, apply.Line)
		}
		for _, item := range apply.Items {
			path, ok := item.Text()
			if !ok || path == "" {
				return fmt.Errorf("%s: line %d: apply needs template paths", file, item.Line)
			}
			if err := r.readFile(r.resolve(file, path)); err != nil {
				return err
			}
		}
	}
	for _, e := range doc.Entries {
		section, _, _ := strings.Cut(e.Key, "@")
		if section == "settings" || section == "test-settings" {
			r.settingsBOMs(file, e.Key, e.Value)
			if err := r.processors(file, e.Key, e.Value); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			continue
		}
		if section != "dependencies" && section != "test-dependencies" {
			continue
		}
		if e.Value.Null() {
			continue
		}
		if e.Value.Kind != yamlite.List {
			return fmt.Errorf("%s: line %d: %s must be a list", file, e.Line, e.Key)
		}
		for _, item := range e.Value.Items {
			d, err := r.dependency(file, e.Key, item)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			r.deps = append(r.deps, d)
		}
	}
	return r.repositories(file, doc.Get("repositories"))
}

// Toolchain settings that apply a BOM to versionless dependencies.
var settingsBOMs = []struct{ setting, group, artifact string }{
	{"springBoot", "org.springframework.boot", "spring-boot-dependencies"},
	{"ktor", "io.ktor", "ktor-bom"},
}

// settingsBOMs records the BOMs that "springBoot: enabled" or "ktor:
// enabled" apply, and reports the BOM when the setting pins its version.
func (r *reader) settingsBOMs(file, key string, settings *yamlite.Node) {
	for _, s := range settingsBOMs {
		n := settings.Get(s.setting)
		enabled, _ := n.Text()
		if n != nil && n.Kind == yamlite.Map {
			enabled, _ = n.Get("enabled").Text()
			if v, _ := n.Get("applyBom").Text(); v == "false" {
				continue
			}
		}
		if enabled != "enabled" && enabled != "true" {
			continue
		}
		r.bomOwners = append(r.bomOwners, s.group+":"+s.artifact)
		if v := n.Get("version"); !v.Null() {
			version, _ := v.Text()
			r.deps = append(r.deps, model.Dependency{Group: s.group, Artifact: s.artifact, Version: version, Kind: model.KindBOM,
				Scope: key + "." + s.setting, Source: &model.Source{File: file, Line: v.Line}})
		}
	}
}

// processors reads the KSP and Java annotation processors of a settings
// section: coordinates, catalog references or paths of modules
// (docs/src/reference/module.md of Amper 0.10.0) (#287).
func (r *reader) processors(file, key string, settings *yamlite.Node) error {
	for _, path := range [][]string{{"kotlin", "ksp"}, {"java", "annotationProcessing"}} {
		n := settings.Get(path[0]).Get(path[1]).Get("processors")
		if n.Null() {
			continue
		}
		if n.Kind != yamlite.List {
			return lineErr(n, "%s must be a list", strings.Join(path, ".")+".processors")
		}
		for _, item := range n.Items {
			d, err := r.dependency(file, key+"."+strings.Join(path, "."), item)
			if err != nil {
				return err
			}
			r.deps = append(r.deps, d)
		}
	}
	return nil
}

// resolve turns a //root-relative, absolute or file-relative path into a
// file path.
func (r *reader) resolve(from, path string) string {
	if rest, ok := strings.CutPrefix(path, "//"); ok {
		return filepath.Join(r.root, filepath.FromSlash(rest))
	}
	if p := filepath.FromSlash(path); filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(filepath.Dir(from), filepath.FromSlash(path))
}

func lineErr(n *yamlite.Node, format string, args ...any) error {
	return fmt.Errorf("line %d: %s", n.Line, fmt.Sprintf(format, args...))
}

// dependency reads one list item: "coordinate", "coordinate: exported|scope",
// "coordinate:" with a map of scope and exported, "bom: coordinate", or a
// Swift package.
func (r *reader) dependency(file, section string, item *yamlite.Node) (model.Dependency, error) {
	notation, ok := item.Text()
	scope := ""
	bom := false
	if !ok {
		if item.Kind != yamlite.Map || len(item.Entries) != 1 {
			return model.Dependency{}, lineErr(item, "expected a dependency")
		}
		e := item.Entries[0]
		notation = e.Key
		switch {
		case e.Key == "bom":
			if notation, ok = e.Value.Text(); !ok || notation == "" {
				return model.Dependency{}, lineErr(item, "bom needs coordinates")
			}
			bom = true
		case e.Key == "swiftPackage" || e.Key == "localSwiftPackage":
			what, _ := e.Value.Get("repository").Text()
			if what == "" {
				what, _ = e.Value.Get("path").Text()
			}
			return model.Dependency{Artifact: what, Scope: section, Source: &model.Source{File: file, Line: item.Line}, UncheckedReason: "Swift package, not a Maven dependency"}, nil
		case e.Value.Kind == yamlite.Map:
			scope, _ = e.Value.Get("scope").Text()
		default:
			if v, _ := e.Value.Text(); v != "exported" {
				scope = v
			}
		}
	}
	if scope != "" && scope != "all" {
		section += ":" + scope
	}
	d := r.coordinate(notation)
	d.Scope = section
	if d.Source == nil {
		d.Source = &model.Source{File: file, Line: item.Line}
	}
	if bom {
		d.Kind = model.KindBOM
		if d.Group != "" {
			r.bomOwners = append(r.bomOwners, d.Group+":"+d.Artifact)
		}
	}
	return d, nil
}

func (r *reader) coordinate(s string) model.Dependency {
	switch {
	case strings.HasPrefix(s, "//") || strings.HasPrefix(s, "."):
		return model.Dependency{Artifact: s, UncheckedReason: "module dependency"}
	case strings.HasPrefix(s, "$"):
		catalog, key, _ := strings.Cut(s[1:], ".")
		if catalog != "libs" {
			return model.Dependency{Artifact: s, UncheckedReason: "built-in $" + catalog + " catalog; its version comes from the toolchain settings"}
		}
		lib, ok := r.catalog[key]
		if !ok {
			return model.Dependency{Artifact: s, UncheckedReason: "not in the project catalog libs.versions.toml"}
		}
		d := model.Dependency{Group: lib.group, Artifact: lib.artifact, Version: lib.version, Source: &model.Source{File: lib.file, Line: lib.line}}
		if d.Group == "" || d.Artifact == "" {
			d.Artifact, d.UncheckedReason = s, "catalog entry has no module coordinates"
		}
		return d
	}
	coordinate, _, _ := strings.Cut(s, "@")
	parts := strings.Split(coordinate, ":")
	if len(parts) < 2 || len(parts) > 4 || slices.Contains(parts[:2], "") {
		return model.Dependency{Artifact: s, UncheckedReason: "cannot read coordinates " + s}
	}
	d := model.Dependency{Group: parts[0], Artifact: parts[1]}
	if len(parts) > 2 {
		d.Version = parts[2]
	}
	return d
}

func (r *reader) repositories(file string, n *yamlite.Node) error {
	if n.Null() {
		return nil
	}
	if n.Kind != yamlite.List {
		return fmt.Errorf("%s: line %d: repositories must be a list", file, n.Line)
	}
	for _, item := range n.Items {
		var id, location string
		resolve := true
		if s, ok := item.Text(); ok {
			location = s
		} else if item.Kind == yamlite.Map {
			id, _ = item.Get("id").Text()
			location, _ = item.Get("url").Text()
			if v, _ := item.Get("resolve").Text(); v == "false" {
				resolve = false
			}
		}
		if location == "" {
			return fmt.Errorf("%s: line %d: a repository needs a url", file, item.Line)
		}
		if location == "mavenLocal" {
			continue
		}
		u, err := redact.Repository(location)
		if redact.Refused(err) {
			r.warnings = append(r.warnings, fmt.Sprintf("%s: line %d: %v", file, item.Line, err))
			continue
		}
		if err != nil || u.Scheme == "" {
			return fmt.Errorf("%s: line %d: invalid repository url %q", file, item.Line, buildfiles.Redact(location))
		}
		if id == "" || id == location {
			id = u.String()
		}
		// A later entry replaces the repository and its credentials.
		r.repos = slices.DeleteFunc(r.repos, func(existing model.Repository) bool { return existing.ID == id })
		delete(r.creds, id)
		if resolve {
			r.repos = append(r.repos, model.Repository{ID: id, URL: extract.WithUserinfo(u.String(), location)})
			if r.readCreds && item.Kind == yamlite.Map {
				r.credential(file, id, u.Host, item)
			}
		}
	}
	return nil
}

// credential reads a repository's credentials block, a .properties file and
// the keys of the username and password in it, as the toolchain does. When
// the file or a key is missing the repository gets none; the warning names
// the file and key, never a value.
func (r *reader) credential(file, id, host string, repo *yamlite.Node) {
	var n *yamlite.Node
	line := 0
	for _, e := range repo.Entries {
		if e.Key == "credentials" {
			n, line = e.Value, e.Line
		}
	}
	if n.Null() {
		return
	}
	where := fmt.Sprintf("%s: line %d: repository %s", file, line, id)
	path, _ := n.Get("file").Text()
	userKey, _ := n.Get("usernameKey").Text()
	passKey, _ := n.Get("passwordKey").Text()
	if path == "" || userKey == "" || passKey == "" {
		r.warnings = append(r.warnings, where+": credentials need file, usernameKey and passwordKey; none are sent")
		return
	}
	props := r.resolve(file, path)
	data, err := readfile.Read(props)
	if err != nil {
		r.warnings = append(r.warnings, fmt.Sprintf("%s: credentials file %s cannot be read; none are sent", where, props))
		return
	}
	// Amper reads it with Kotlin's bufferedReader(): UTF-8.
	data = []byte(javaprops.UTF8(data))
	user, _, hasUser := extract.PropertyExact(data, userKey)
	pass, _, hasPass := extract.PropertyExact(data, passKey)
	for _, missing := range []struct {
		key     string
		present bool
	}{{userKey, hasUser}, {passKey, hasPass}} {
		if !missing.present {
			r.warnings = append(r.warnings, fmt.Sprintf("%s: credentials file %s has no %s; none are sent", where, props, missing.key))
			return
		}
	}
	r.creds[id] = model.Credential{RepositoryID: id, Host: host, Username: user, Password: pass,
		Source: fmt.Sprintf("%s repository %s (%s keys %s and %s)", filepath.Base(file), id, props, userKey, passKey)}
}

// wrapper is a launcher script in the root that pins the toolchain version
// it downloads from JetBrains' Amper repository.
type wrapper struct {
	script, name, variable, rootVariable string
	group, artifact                      string
}

var wrappers = []wrapper{
	{"kotlin", "kotlin wrapper", "kotlin_cli_version", "KOTLIN_CLI_DOWNLOAD_ROOT", "org.jetbrains.kotlin", "kotlin-cli"},
	{"amper", "amper wrapper", "amper_version", "AMPER_DOWNLOAD_ROOT", "org.jetbrains.amper", "amper-cli"},
}

const toolchainRepository = "https://packages.jetbrains.team/maven/p/amper/amper"

func (w wrapper) module(root string) (*model.Module, error) {
	file := filepath.Join(root, w.script)
	if !isFile(file) {
		// absent, or a directory such as a module named amper
		return nil, nil
	}
	data, err := readfile.Read(file)
	if err != nil {
		return nil, err
	}
	d := model.Dependency{Group: w.group, Artifact: w.artifact, Kind: model.KindBuildDep, Source: &model.Source{File: file, Line: 1}, UncheckedReason: "wrapper script pins no " + w.variable}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	version := regexp.MustCompile(`(?m)^` + w.variable + `=([A-Za-z0-9._+-]+)[ \t]*$`)
	if loc := version.FindStringSubmatchIndex(text); loc != nil {
		d.Version, d.UncheckedReason = text[loc[2]:loc[3]], ""
		d.Source.Line = strings.Count(text[:loc[0]], "\n") + 1
	}
	repo := model.Repository{ID: "jetbrains-amper", URL: toolchainRepository}
	if m := regexp.MustCompile(w.rootVariable + `:-(https://[^}"'\s]+)\}`).FindStringSubmatch(text); m != nil {
		repo.URL = m[1]
	}
	return &model.Module{Name: w.name, Dependencies: []model.Dependency{d}, Repositories: []model.Repository{repo}}, nil
}
