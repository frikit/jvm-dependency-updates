// Package please reads the maven_jar rules of a Please build (BUILD and
// BUILD.plz files) and the Maven repositories in .plzconfig. It parses the
// files; it never runs plz.
package please

import (
	"context"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

type Extractor struct{}

func (Extractor) Name() string { return "please" }

func (Extractor) Detect(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, ".plzconfig"))
	return err == nil && fi.Mode().IsRegular()
}

// defaultRepos is the default of MavenRepo in the java plugin's
// [Plugin "java"] section; both URLs serve Maven Central.
var defaultRepos = []string{"https://repo1.maven.org/maven2", "https://repo.maven.apache.org/maven2"}

// defaultBuildFiles is the default of [Parse] BuildFileName.
var defaultBuildFiles = []string{"BUILD", "BUILD.plz"}

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cfgFile := filepath.Join(root, ".plzconfig")
	data, err := readfile.Read(cfgFile)
	if err != nil {
		return nil, err
	}
	settings, err := buildfiles.ReadINI(cfgFile, data)
	if err != nil {
		return nil, err
	}
	repos := buildfiles.Values(settings, `plugin "java"`, "mavenrepo")
	if len(repos) == 0 {
		// Please before the java plugin (v16 and older).
		repos = buildfiles.Values(settings, "java", "defaultmavenrepo")
	}
	if len(repos) == 0 {
		repos = defaultRepos
	}
	names := buildfiles.Values(settings, "parse", "buildfilename")
	if len(names) == 0 {
		names = defaultBuildFiles
	}
	files, err := buildfiles.Find(root, func(n string) bool { return slices.Contains(names, n) }, "plz-out")
	if err != nil {
		return nil, err
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "please", Root: root}
	index := map[string]int{}
	for _, file := range files {
		data, err := readfile.Read(file)
		if err != nil {
			return nil, err
		}
		f, err := starlark.Parse(file, data)
		if err != nil {
			return nil, err
		}
		rel := buildfiles.Rel(root, file)
		p.Warnings = append(p.Warnings, buildfiles.SkippedWarnings(rel, f, "maven_jar")...)
		for _, c := range f.Calls {
			if c.Func != "maven_jar" {
				continue
			}
			d := dependency(file, c)
			ruleRepos, unknown := repositories(c, repos)
			if unknown != "" && d.UncheckedReason == "" {
				d.UncheckedReason = "repository could not be evaluated: " + unknown
			}
			// A rule with its own repositories gets its own module, so it is
			// looked up only there.
			key := rel + "\x00" + strings.Join(ruleRepos, "\x00")
			i, ok := index[key]
			if !ok {
				i = len(p.Modules)
				index[key] = i
				m := model.Module{Name: rel}
				if !slices.Equal(ruleRepos, repos) {
					m.Name += " (" + repoNames(ruleRepos) + ")"
				}
				for _, r := range ruleRepos {
					repo, err := buildfiles.Repository(r)
					if err != nil {
						p.Warnings = append(p.Warnings, fmt.Sprintf("%s: %v", rel, err))
						continue
					}
					repo.URL = extract.WithUserinfo(repo.URL, r)
					m.Repositories = append(m.Repositories, repo)
				}
				p.Modules = append(p.Modules, m)
			}
			p.Modules[i].Dependencies = append(p.Modules[i].Dependencies, d)
		}
	}
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("no maven_jar rules found in the %s files under %s", strings.Join(names, " and "), root)
	}
	return p, nil
}

// repoNames lists repositories by their credential-free IDs.
func repoNames(urls []string) string {
	if len(urls) == 0 {
		return "unknown repository"
	}
	var ids []string
	for _, u := range urls {
		r, err := buildfiles.Repository(u)
		if err != nil {
			r.ID = redact.URL(u)
		}
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ", ")
}

// repositories returns the rule's repository argument (a string or a list)
// or the configured defaults.
func repositories(c *starlark.Call, defaults []string) ([]string, string) {
	v, ok := c.Arg("repository", -1)
	if !ok || v.Kind == starlark.None {
		return defaults, ""
	}
	items := []starlark.Value{v}
	if v.Kind == starlark.List || v.Kind == starlark.Tuple {
		items = v.Items
	}
	var out []string
	for _, it := range items {
		s, unknown := buildfiles.Text(it)
		if unknown != "" {
			return nil, unknown
		}
		out = append(out, s)
	}
	return out, ""
}

// dependency reads maven_jar(name, id = "group:artifact:version[:src[:licences]][@type]").
func dependency(file string, c *starlark.Call) model.Dependency {
	d := model.Dependency{Source: &model.Source{File: file, Line: c.Line}}
	v, ok := c.Arg("id", 1)
	if !ok {
		d.UncheckedReason = "maven_jar has no id"
		return d
	}
	id, unknown := buildfiles.Text(v)
	if _, ok := c.Arg("artifact_type", -1); !ok {
		id, _, _ = strings.Cut(id, "@")
	}
	parts := strings.Split(id, ":")
	if len(parts) < 3 || len(parts) > 5 {
		d.Artifact = buildfiles.Redact(id)
		d.UncheckedReason = "cannot parse Maven id"
		if unknown != "" {
			d.UncheckedReason = unknown
		}
		return d
	}
	d.Group, d.Artifact, d.Version = parts[0], parts[1], parts[2]
	d.Kind = buildfiles.Kind(d.Group, d.Artifact)
	if unknown != "" && !v.Resolved(strings.Join(parts[:3], ":")) {
		d.UncheckedReason = unknown
	}
	for _, flag := range []string{"test_only", "testonly"} {
		if t, ok := c.Arg(flag, -1); ok && t.Kind == starlark.Bool && t.Str == "True" {
			d.Scope = "test"
		}
	}
	return d
}
