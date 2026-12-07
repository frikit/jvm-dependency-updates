// Package jeka reads the dependencies of a JeKa build from jeka.properties
// and jeka.project.deps, without running JeKa.
package jeka

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

const (
	propertiesFile = "jeka.properties"
	depsFile       = "jeka.project.deps"
)

// Extractor reads JeKa builds.
type Extractor struct{}

func (Extractor) Name() string { return "jeka" }

func (Extractor) Detect(dir string) bool {
	return isFile(filepath.Join(dir, propertiesFile)) || isFile(filepath.Join(dir, depsFile))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (e Extractor) Extract(_ context.Context, dir string, _ extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if !(Extractor{}).Detect(root) {
		return nil, fmt.Errorf("no %s or %s in %s", propertiesFile, depsFile, root)
	}
	x := &extractor{root: root, project: &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}, seen: map[string]bool{}}
	if err := x.base(root); err != nil {
		return nil, err
	}
	return x.project, nil
}

type extractor struct {
	root    string
	project *model.Project
	seen    map[string]bool
}

// props reads properties of a base directory: its own jeka.properties, then
// the parent directories' files as long as each has one. Keys starting with
// _ apply only to the directory that declares them.
type props struct {
	files [][]byte // own file first; nil when absent
	paths []string
}

func loadProps(dir string) (*props, error) {
	p := &props{}
	for d := dir; ; d = filepath.Dir(d) {
		file := filepath.Join(d, propertiesFile)
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			if d == dir && filepath.Dir(d) != d {
				p.files, p.paths = append(p.files, nil), append(p.paths, file)
				continue
			}
			if d == dir {
				p.files, p.paths = append(p.files, nil), append(p.paths, file)
			}
			break
		}
		if err != nil {
			return nil, err
		}
		p.files, p.paths = append(p.files, data), append(p.paths, file)
		if filepath.Dir(d) == d {
			break
		}
	}
	return p, nil
}

// own returns a key declared in the directory's own file, with its line.
func (p *props) own(key string) (string, int, bool) {
	if v, line, ok := extract.Property(p.files[0], key); ok {
		return v, line, true
	}
	return extract.Property(p.files[0], "_"+key)
}

// get returns a key as JeKa resolves it: own file, then inherited ones.
func (p *props) get(key string) (string, bool) {
	if v, _, ok := p.own(key); ok {
		return p.interpolate(v, 0), true
	}
	for _, data := range p.files[1:] {
		if v, _, ok := extract.Property(data, key); ok {
			return p.interpolate(v, 0), true
		}
	}
	return "", false
}

var placeholder = regexp.MustCompile(`\$\{([^}]+)\}`)

// interpolate replaces ${key} with property values, leaving unknown ones.
func (p *props) interpolate(s string, depth int) string {
	if depth > 10 {
		return s
	}
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		key := m[2 : len(m)-1]
		if v, ok := p.getDepth(key, depth+1); ok {
			return v
		}
		return m
	})
}

func (p *props) getDepth(key string, depth int) (string, bool) {
	raw, ok := "", false
	if v, _, found := p.own(key); found {
		raw, ok = v, true
	} else {
		for _, data := range p.files[1:] {
			if v, _, found := extract.Property(data, key); found {
				raw, ok = v, true
				break
			}
		}
	}
	if !ok {
		return "", false
	}
	return p.interpolate(raw, depth), true
}

// base reads one JeKa base directory and then its child bases.
func (x *extractor) base(dir string) error {
	if x.seen[dir] {
		return nil
	}
	x.seen[dir] = true
	p, err := loadProps(dir)
	if err != nil {
		return err
	}
	name, _ := filepath.Rel(x.root, dir)
	if name == "." {
		name = filepath.Base(x.root)
	}
	m := model.Module{Name: filepath.ToSlash(name), Dependencies: []model.Dependency{}}
	m.Repositories = x.repositories(p)
	m.Dependencies = append(m.Dependencies, x.propertyDeps(p)...)
	deps, err := projectDeps(dir, p)
	if err != nil {
		return err
	}
	m.Dependencies = append(m.Dependencies, deps...)
	x.project.Modules = append(x.project.Modules, m)

	children, _, _ := p.own("jeka.child-bases")
	for _, child := range strings.Split(p.interpolate(children, 0), ",") {
		child = strings.TrimSpace(child)
		if child == "" {
			continue
		}
		matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(child)))
		if err != nil {
			return fmt.Errorf("%s: jeka.child-bases: %v", p.paths[0], err)
		}
		slices.Sort(matches)
		for _, c := range matches {
			if c != dir && (Extractor{}).Detect(c) {
				if err := x.base(c); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var jekaGithub = model.Repository{ID: "jekaGithub", URL: "https://maven.pkg.github.com/jeka-dev/jeka"}

// repositories reads jeka.repos.download: URLs or aliases, Maven Central
// when it is empty. A refused URL does not bring Maven Central back: the
// build declared somewhere else.
func (x *extractor) repositories(p *props) []model.Repository {
	var repos []model.Repository
	refused := false
	value, _ := p.get("jeka.repos.download")
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		location := item
		switch {
		case item == "":
			continue
		case item == "mavenCentral":
			repos = append(repos, model.MavenCentral)
			continue
		case item == "jekaGithub":
			repos = append(repos, jekaGithub)
			continue
		case !hasScheme(item):
			v, ok := p.get("jeka.repos." + item)
			if !ok || !hasScheme(v) {
				x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: jeka.repos.download names unknown repository %q", p.paths[0], item))
				continue
			}
			location = v
		}
		if strings.HasPrefix(location, "file:") {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: local repository %s is not searched", p.paths[0], redact.URL(location)))
			continue
		}
		u, err := redact.Repository(location)
		if redact.Refused(err) {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: %v", p.paths[0], err))
			refused = true
			continue
		}
		if err != nil {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: invalid repository URL %q", p.paths[0], redact.URL(location)))
			continue
		}
		id := item
		if hasScheme(item) {
			id = u.String()
		}
		repos = append(repos, model.Repository{ID: id, URL: u.String()})
	}
	if len(repos) == 0 && !refused {
		repos = []model.Repository{model.MavenCentral}
	}
	return repos
}

func hasScheme(s string) bool {
	return strings.HasPrefix(s, "http:") || strings.HasPrefix(s, "https:") || strings.HasPrefix(s, "file:")
}

// propertyDeps reads the JeKa version, the Kotlin version and the build
// classpath that this directory's own jeka.properties declares.
func (x *extractor) propertyDeps(p *props) []model.Dependency {
	file := p.paths[0]
	var deps []model.Dependency
	jekaVersion, _ := p.get("jeka.version")
	if v, line, ok := p.own("jeka.version"); ok {
		d := model.Dependency{Group: "dev.jeka", Artifact: "jeka-core", Name: "jeka", Version: p.interpolate(v, 0), Kind: model.KindBuildDep, Source: &model.Source{File: file, Line: line}}
		unresolved(&d)
		deps = append(deps, d)
	}
	if v, line, ok := p.own("jeka.kotlin.version"); ok {
		d := model.Dependency{Group: "org.jetbrains.kotlin", Artifact: "kotlin-stdlib", Version: p.interpolate(v, 0), Kind: model.KindScala, Source: &model.Source{File: file, Line: line}}
		unresolved(&d)
		deps = append(deps, d)
	}
	for _, key := range []string{"jeka.classpath", "jeka.inject.classpath"} {
		v, line, ok := p.own(key)
		if !ok {
			continue
		}
		for _, desc := range strings.FieldsFunc(p.interpolate(v, 0), func(r rune) bool { return r == ' ' || r == ',' || r == '\t' }) {
			d := model.Dependency{Kind: model.KindBuildDep, Scope: key, Source: &model.Source{File: file, Line: line}}
			if !strings.Contains(desc, ":") {
				d.Artifact, d.UncheckedReason = desc, "file or project on the JeKa classpath"
				deps = append(deps, d)
				continue
			}
			c, err := parseCoordinate(desc)
			if err != nil {
				d.Artifact, d.UncheckedReason = desc, err.Error()
				deps = append(deps, d)
				continue
			}
			d.Group, d.Artifact, d.Version = c.group, c.artifact, c.version
			if d.Version == "" && d.Group == "dev.jeka" {
				// JeKa versions its own plugins with the running JeKa.
				d.Version, d.ManagedBy = jekaVersion, "jeka.version"
				if d.Version == "" {
					d.UncheckedReason = "dev.jeka plugin without a version and no jeka.version"
				}
			}
			if key == "jeka.inject.classpath" && d.UncheckedReason == "" {
				d.UncheckedReason = "jeka.inject.classpath is no longer supported by JeKa; use jeka.classpath"
			}
			unresolved(&d)
			deps = append(deps, d)
		}
	}
	return deps
}

func unresolved(d *model.Dependency) {
	if d.UncheckedReason == "" && strings.Contains(d.Version, "${") {
		d.UncheckedReason = "unresolved property in version " + d.Version
	}
}

type coordinate struct {
	group, artifact, version string
	bom                      bool
}

// parseCoordinate reads JeKa's notations: group:name, group:name:version,
// group:name:classifiers:version, group:name:classifiers:extension:version,
// group:name:classifiers:extension: and group:name:version@pom.
func parseCoordinate(s string) (coordinate, error) {
	var c coordinate
	if strings.ContainsAny(s, " \t") {
		return c, fmt.Errorf("invalid coordinate %q", s)
	}
	rest, atPom := strings.CutSuffix(s, "@pom")
	s, c.bom = rest, atPom
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 5 || parts[0] == "" || parts[1] == "" {
		return c, fmt.Errorf("invalid coordinate %q", s)
	}
	c.group, c.artifact = parts[0], parts[1]
	switch len(parts) {
	case 3:
		c.version = parts[2]
	case 4:
		c.version = parts[3]
	case 5:
		// group:name::pom:version is a BOM as well
		c.version, c.bom = parts[4], c.bom || parts[3] == "pom"
	}
	if atPom && len(parts) != 3 {
		return c, fmt.Errorf("invalid coordinate %q", s+"@pom")
	}
	return c, nil
}

// depLine is one coordinate or path line of jeka.project.deps.
type depLine struct {
	section, text string
	line          int
}

func readDeps(file string, p *props) ([]depLine, error) {
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []depLine
	section := ""
	for i, raw := range strings.Split(string(data), "\n") {
		text := strings.TrimSpace(p.interpolate(strings.TrimSuffix(raw, "\r"), 0))
		if cut := strings.IndexByte(text, '#'); cut >= 0 {
			text = strings.TrimSpace(text[:cut])
		}
		switch {
		case text == "":
		case strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]"):
			section = text[1 : len(text)-1]
		case section == "" || strings.HasPrefix(text, "!"):
			// JeKa ignores lines before the first section; ! lines exclude.
		default:
			lines = append(lines, depLine{section, text, i + 1})
		}
	}
	return lines, nil
}

// projectDeps reads jeka.project.deps. Versions and BOMs in its [version]
// section, and in the parent directory's file, apply to versionless lines.
func projectDeps(dir string, p *props) ([]model.Dependency, error) {
	file := filepath.Join(dir, depsFile)
	lines, err := readDeps(file, p)
	if err != nil || lines == nil {
		return nil, err
	}
	// JeKa inherits [version] entries from every parent directory's file,
	// as long as each parent has one.
	var parentLines []depLine
	for d := filepath.Dir(dir); d != filepath.Dir(d); d = filepath.Dir(d) {
		ls, err := readDeps(filepath.Join(d, depsFile), p)
		if err != nil {
			return nil, err
		}
		if ls == nil {
			break
		}
		parentLines = append(parentLines, ls...)
	}
	managed := map[string]bool{}
	var boms []string
	for _, l := range parentLines {
		if l.section == "version" {
			if c, err := parseCoordinate(l.text); err == nil && c.version != "" {
				if c.bom {
					boms = append(boms, c.group+":"+c.artifact)
				} else {
					managed[c.group+":"+c.artifact] = true
				}
			}
		}
	}
	var deps []model.Dependency
	for _, l := range lines {
		d := model.Dependency{Scope: l.section, Source: &model.Source{File: file, Line: l.line}}
		if !strings.Contains(l.text, ":") {
			d.Artifact, d.UncheckedReason = l.text, "local project or file dependency"
			deps = append(deps, d)
			continue
		}
		c, err := parseCoordinate(l.text)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %v", file, l.line, err)
		}
		d.Group, d.Artifact, d.Version = c.group, c.artifact, c.version
		if l.section == "version" {
			if c.version == "" {
				return nil, fmt.Errorf("%s:%d: [version] entry %q needs a version", file, l.line, l.text)
			}
			if c.bom {
				d.Kind = model.KindBOM
				boms = append(boms, c.group+":"+c.artifact)
			} else {
				managed[c.group+":"+c.artifact] = true
			}
		}
		unresolved(&d)
		deps = append(deps, d)
	}
	for i := range deps {
		d := &deps[i]
		if d.Version != "" || d.UncheckedReason != "" {
			continue
		}
		switch {
		case managed[d.Group+":"+d.Artifact]:
			d.ManagedBy = "dependencyManagement [version]"
		case len(boms) > 0:
			d.ManagedBy = "bom " + strings.Join(boms, ", ")
		default:
			d.UncheckedReason = "no version and no [version] entry"
		}
	}
	return deps, nil
}
