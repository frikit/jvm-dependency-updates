package report

import (
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// MarkCoordinates returns r with the coordinates and versions of its rows
// and modules marked (redact.Coordinate), so that a user name without a
// password does not mask a part of them. Messages, module names,
// repository names and URLs are not marked.
func MarkCoordinates(r *check.Report) *check.Report {
	out := *r
	if r.Project != nil {
		out.Project = MarkProject(r.Project)
	}
	out.Results = slices.Clone(r.Results)
	for i := range out.Results {
		v := &out.Results[i]
		markDependency(&v.Dependency)
		for _, s := range []*string{&v.Patch, &v.Minor, &v.Major, &v.Latest} {
			redact.Coordinate(s)
		}
		if v.Relocation != nil {
			to := *v.Relocation
			redact.Coordinate(&to.Group, &to.Artifact)
			redact.Coordinate(&to.Version)
			v.Relocation = &to
		}
		v.CrossArtifacts = slices.Clone(v.CrossArtifacts)
		for k, s := range v.CrossArtifacts {
			v.CrossArtifacts[k] = markJoined(s, ":")
		}
		// Rows look their versions up in these.
		v.RequiresMaven = markKeys(v.RequiresMaven)
		v.RequiresScala = markKeys(v.RequiresScala)
	}
	return &out
}

// MarkProject is MarkCoordinates for a model.
func MarkProject(p *model.Project) *model.Project {
	out := *p
	out.Modules = slices.Clone(p.Modules)
	for i := range out.Modules {
		deps := slices.Clone(out.Modules[i].Dependencies)
		for k := range deps {
			markDependency(&deps[k])
		}
		out.Modules[i].Dependencies = deps
	}
	return &out
}

// MarkExport is MarkProject for the model that jvmup export prints, with the
// IDs, URLs and content filters of its repositories marked too (#223), and
// its folder and the files of its declarations, so that a check of the model
// finds them (#227). A report, whose repositories nothing
// reads back, leaves those masked.
func MarkExport(p *model.Project) *model.Project {
	out := MarkProject(p)
	redact.Path(&out.Root)
	for i := range out.Modules {
		m := &out.Modules[i]
		markSources(m.Dependencies)
		m.CrossBuilds = slices.Clone(m.CrossBuilds)
		for k := range m.CrossBuilds {
			c := &m.CrossBuilds[k]
			c.Dependencies = slices.Clone(c.Dependencies)
			for d := range c.Dependencies {
				markDependency(&c.Dependencies[d])
			}
			markSources(c.Dependencies)
		}
		m.Repositories, m.PluginRepositories = markRepositories(m.Repositories), markRepositories(m.PluginRepositories)
	}
	return out
}

// markSources marks the files of deps, whose slice is a copy.
func markSources(deps []model.Dependency) {
	for i := range deps {
		if deps[i].Source != nil {
			s := *deps[i].Source
			redact.Path(&s.File)
			deps[i].Source = &s
		}
	}
}

func markRepositories(repos []model.Repository) []model.Repository {
	out := slices.Clone(repos)
	for i := range out {
		redact.RepositoryText(&out[i].ID)
		redact.RepositoryText(&out[i].URL)
		if out[i].Content == nil {
			continue
		}
		c := *out[i].Content
		for _, rules := range []*[]model.ContentRule{&c.Include, &c.Exclude, &c.Versioned} {
			*rules = slices.Clone(*rules)
			for k := range *rules {
				redact.RepositoryText(&(*rules)[k].Group)
				redact.RepositoryText(&(*rules)[k].Artifact)
			}
		}
		out[i].Content = &c
	}
	return out
}

func markDependency(d *model.Dependency) {
	redact.Coordinate(&d.Group, &d.Artifact, &d.Name)
	redact.Coordinate(&d.Version)
	d.IvyModule = markJoined(d.IvyModule, "/")
}

// markJoined marks the parts of s, which sep joins.
func markJoined(s, sep string) string {
	parts := strings.Split(s, sep)
	refs := make([]*string, len(parts))
	for i := range parts {
		refs[i] = &parts[i]
	}
	redact.Coordinate(refs...)
	return strings.Join(parts, sep)
}

// markKeys marks the versions that are the keys of m.
func markKeys[V any](m map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		redact.Coordinate(&k)
		out[k] = v
	}
	return out
}
