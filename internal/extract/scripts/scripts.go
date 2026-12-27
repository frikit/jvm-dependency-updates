// Package scripts reads the dependencies that single-file scripts declare
// inline: JBang (//DEPS, //REPOS, @Grab), Kotlin scripts (@file:DependsOn,
// @file:Repository) and Groovy Grape (@Grab, @GrabResolver). Each script
// is one module. No script runner is started.
package scripts

import (
	"context"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type Extractor struct{}

func (Extractor) Name() string { return "scripts" }

type flavour int

const (
	none flavour = iota
	jbang
	kotlin
	grape
)

var (
	jbangDirective   = regexp.MustCompile(`(?m)^//(DEPS|REPOS)\s`)
	grabAnnotation   = regexp.MustCompile(`@(groovy\.lang\.)?(Grab|Grapes|GrabResolver)\s*\(`)
	kotlinAnnotation = regexp.MustCompile(`@(file\s*:\s*)?([\w.]+\.)?(DependsOn|Repository)\s*\(`)
)

// flavourOf decides how a file is read from its name and whether it carries
// a dependency directive at all. A Groovy file with //DEPS is run by JBang,
// which then also resolves its @Grab annotations.
func flavourOf(name string, data []byte) flavour {
	switch {
	case strings.HasSuffix(name, ".gradle.kts"):
		return none
	case strings.HasSuffix(name, ".kts"):
		if kotlinAnnotation.Match(data) {
			return kotlin
		}
	case strings.HasSuffix(name, ".java"), strings.HasSuffix(name, ".jsh"), strings.HasSuffix(name, ".kt"):
		if jbangDirective.Match(data) || grabAnnotation.Match(data) {
			return jbang
		}
	case strings.HasSuffix(name, ".groovy"), strings.HasSuffix(name, ".gvy"):
		if jbangDirective.Match(data) {
			return jbang
		}
		if grabAnnotation.Match(data) {
			return grape
		}
	}
	return none
}

func (Extractor) Detect(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if data, err := readfile.Head(filepath.Join(dir, e.Name())); err == nil && flavourOf(e.Name(), data) != none {
			return true
		}
	}
	return false
}

func skipDir(name string) bool {
	switch name {
	case ".scala-build", ".bsp", "target", "out", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".")
}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}
	var logins *kotlinLogins
	if !opts.SkipBuildConfig {
		logins = &kotlinLogins{}
	}
	g := &grapeState{root: root, skipCredentials: opts.SkipBuildConfig}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := readfile.Head(path)
		if err != nil {
			return err
		}
		f := flavourOf(d.Name(), data)
		if f == none {
			return nil
		}
		s := &script{file: path, src: strings.ReplaceAll(string(data), "\r\n", "\n"), logins: logins}
		switch f {
		case jbang:
			err = s.jbang()
		case kotlin:
			err = s.kotlin()
		case grape:
			err = s.grape(g)
		}
		if err != nil {
			return fmt.Errorf("%s:%v", path, err)
		}
		if len(s.deps) == 0 && len(s.declaredRepos) == 0 {
			return nil // the directive was only mentioned in a comment
		}
		rel, _ := filepath.Rel(root, path)
		if s.deps == nil {
			s.deps = []model.Dependency{}
		}
		p.Modules = append(p.Modules, model.Module{Name: filepath.ToSlash(rel), Dependencies: s.deps, Repositories: s.repos, RepositoriesIncomplete: s.incomplete})
		p.Warnings = append(p.Warnings, s.warnings...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("no script with //DEPS, @Grab or @file:DependsOn found in %s", root)
	}
	// Grape's settings, read once for every Grape script.
	p.Warnings = append(p.Warnings, g.warnings...)
	extract.AddCredentials(p, g.credentials...)
	if logins != nil && len(logins.credentials) > 0 {
		// Also those with nothing to send, which AddCredentials leaves out.
		if p.Build == nil {
			p.Build = &model.BuildConfig{}
		}
		p.Build.Credentials = append(p.Build.Credentials, logins.credentials...)
	}
	return p, nil
}

// script collects one file's dependencies and repositories.
type script struct {
	file          string
	src           string
	deps          []model.Dependency
	declaredRepos []string // as written, for the "replaces the default" rule
	repos         []model.Repository
	warnings      []string
	incomplete    string        // model.Module's RepositoriesIncomplete
	logins        *kotlinLogins // nil when credentials are not read
}

func (s *script) source(line int) *model.Source { return &model.Source{File: s.file, Line: line} }

func (s *script) warn(line int, format string, args ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf("%s:%d: ", s.file, line)+fmt.Sprintf(format, args...))
}

func (s *script) addRepo(r model.Repository) {
	for _, have := range s.repos {
		if sameRepository(have, r) {
			return
		}
	}
	s.repos = append(s.repos, r)
}

func sameRepository(a, b model.Repository) bool {
	return strings.TrimSuffix(a.URL, "/") == strings.TrimSuffix(b.URL, "/") && a.Scope == b.Scope
}
