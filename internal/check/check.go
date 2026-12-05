// Package check evaluates exported dependencies against their declared repositories.
package check

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// MetadataClient returns nil, nil when the repository lacks this coordinate.
type MetadataClient interface {
	Versions(context.Context, model.Repository, string, string) ([]string, error)
}

type Options struct {
	Concurrency      int
	AllowPreRelease  bool
	Include, Exclude []string
	MetadataClient   MetadataClient
}

type Result struct {
	Module       string           `json:"module"`
	Dependency   model.Dependency `json:"dependency"`
	Status       string           `json:"status"`
	Reason       string           `json:"reason,omitempty"`
	Patch        string           `json:"patch,omitempty"`
	Minor        string           `json:"minor,omitempty"`
	Major        string           `json:"major,omitempty"`
	Latest       string           `json:"latest,omitempty"`
	RepositoryID string           `json:"repositoryId,omitempty"`
}

type Report struct {
	Project *model.Project `json:"project"`
	Results []Result       `json:"results"`
	Errors  []string       `json:"errors"`
}

func (r *Report) Outdated() int {
	n := 0
	for _, v := range r.Results {
		if v.Status == "outdated" {
			n++
		}
	}
	return n
}

func (r *Report) Unchecked() int {
	n := 0
	for _, v := range r.Results {
		if v.Status == "unchecked" || v.Status == "missing" {
			n++
		}
	}
	return n
}

type coordinate struct {
	repo            model.Repository
	group, artifact string
}

type lookup struct {
	coordinate
	versions []string
	err      error
}

func matches(patterns []string, value string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, value); ok {
			return true
		}
	}
	return false
}

func managed(owner string) bool {
	for _, prefix := range []string{"parent", "dependencyManagement", "bom", "platform"} {
		if strings.HasPrefix(owner, prefix) {
			return true
		}
	}
	return false
}

// Run preserves declaration and repository order independently of request timing.
func Run(ctx context.Context, p *model.Project, opts Options) *Report {
	report := &Report{Project: p, Results: []Result{}, Errors: []string{}}
	for _, patterns := range [][]string{opts.Include, opts.Exclude} {
		for _, pattern := range patterns {
			if _, err := path.Match(pattern, ""); err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("invalid coordinate filter %q: %v", pattern, err))
			}
		}
	}
	if len(report.Errors) > 0 {
		return report
	}
	if p == nil {
		report.Errors = append(report.Errors, "no project supplied")
		return report
	}
	cache := make(map[coordinate]*lookup)
	var jobs []*lookup
	var sources [][]*lookup
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			name := d.Group + ":" + d.Artifact
			if (len(opts.Include) > 0 && !matches(opts.Include, name)) || matches(opts.Exclude, name) {
				continue
			}
			repos := m.Repositories
			if (d.Kind == model.KindPlugin || d.Kind == model.KindBuildDep) && len(m.PluginRepositories) > 0 {
				repos = m.PluginRepositories
			}
			r := Result{Module: m.Name, Dependency: d, Status: "unchecked"}
			var deps []*lookup
			switch {
			case managed(d.ManagedBy):
				r.Status = "managed"
			case d.Unchecked != "":
				r.Reason = d.Unchecked
			case version.IsDynamic(d.Version):
				r.Reason = "dynamic version"
			case strings.TrimSpace(d.Version) == "":
				r.Reason = "no version declared"
			case len(repos) == 0:
				r.Reason = "no repositories declared"
			default:
				for _, repo := range repos {
					artifact := d.Artifact
					if repo.Layout == "ivy" && d.IvyModule != "" {
						artifact = d.IvyModule
					}
					key := coordinate{repo, d.Group, artifact}
					job := cache[key]
					if job == nil {
						job = &lookup{coordinate: key}
						cache[key] = job
						jobs = append(jobs, job)
					}
					deps = append(deps, job)
				}
			}
			report.Results = append(report.Results, r)
			sources = append(sources, deps)
		}
	}
	fetch(ctx, jobs, opts)
	// One line per repository and failure, not per coordinate: a dead
	// repository otherwise floods the report.
	type failure struct{ repo, message string }
	failures := map[failure][]string{}
	var order []failure
	for _, job := range jobs {
		if job.err != nil {
			id := job.repo.ID
			if id == "" {
				if u, err := url.Parse(job.repo.URL); err == nil {
					id = u.Hostname()
				}
			}
			f := failure{redactUserinfo(id), job.err.Error()}
			if failures[f] == nil {
				order = append(order, f)
			}
			failures[f] = append(failures[f], job.group+":"+job.artifact)
		}
	}
	for _, f := range order {
		coords := failures[f]
		if len(coords) == 1 {
			report.Errors = append(report.Errors, fmt.Sprintf("%s (%s): %s", coords[0], f.repo, f.message))
		} else {
			report.Errors = append(report.Errors, fmt.Sprintf("%s: %s (%d lookups, e.g. %s)", f.repo, f.message, len(coords), coords[0]))
		}
	}
	for i, deps := range sources {
		if len(deps) > 0 {
			evaluate(&report.Results[i], deps, opts.AllowPreRelease)
		}
	}
	return report
}

func fetch(ctx context.Context, jobs []*lookup, opts Options) {
	n := opts.Concurrency
	if n <= 0 {
		n = 16
	}
	client := opts.MetadataClient
	if client == nil {
		client = metadata.NewClient(metadata.Options{Concurrency: n})
	}
	queue := make(chan *lookup)
	var workers sync.WaitGroup
	for range min(n, len(jobs)) {
		workers.Go(func() {
			for job := range queue {
				if err := ctx.Err(); err != nil {
					job.err = err
					continue
				}
				job.versions, job.err = client.Versions(ctx, job.repo, job.group, job.artifact)
			}
		})
	}
	for _, job := range jobs {
		queue <- job
	}
	close(queue)
	workers.Wait()
}

func scalaMajor(v string) string {
	end := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' })
	if end == 0 {
		return ""
	}
	if end > 0 {
		v = v[:end]
	}
	if v == "" {
		return ""
	}
	v = strings.TrimLeft(v, "0")
	if v == "" {
		return "0"
	}
	return v
}

// scalaLine is the binary line a Scala 2 artifact must stay on (2.12, 2.13);
// for other versions it is the major version.
func scalaLine(v string) string {
	major := scalaMajor(v)
	if major != "2" {
		return major
	}
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return major
	}
	return "2." + scalaMajor(parts[1])
}

func evaluate(r *Result, repos []*lookup, allowPre bool) {
	d := r.Dependency
	currentPre := version.IsPreRelease(d.Version)
	allowPre = allowPre || currentPre
	flavour := version.Flavour(d.Version)
	lockMajor := d.Group == "org.scala-lang" && slices.Contains([]string{"scala-library", "scala-reflect", "scala-compiler", "scalap"}, d.Artifact)
	major := scalaLine(d.Version)
	var found, failed, hasVersions bool
	otherFlavour := "" // newest newer stable version skipped only for its flavour
	for _, repo := range repos {
		if repo.err != nil {
			failed = true
			continue
		}
		if repo.versions == nil {
			continue
		}
		found = true
		for _, v := range repo.versions {
			hasVersions = true
			order := version.Compare(v, d.Version)
			if order == 0 && r.RepositoryID == "" && r.Latest == "" {
				r.RepositoryID = repo.repo.ID
			}
			// Maven orders unknown qualifiers above the release (1.0-dev > 1.0);
			// the release of a recognised pre-release is still an update.
			if order <= 0 && !(currentPre && version.IsReleaseOf(v, d.Version)) {
				continue
			}
			if (!allowPre && version.IsPreRelease(v)) || (lockMajor && (major == "" || scalaLine(v) != major)) {
				continue
			}
			if version.Flavour(v) != flavour {
				if otherFlavour == "" || version.Compare(v, otherFlavour) > 0 {
					otherFlavour = v
				}
				continue
			}
			slot := &r.Major
			switch version.Classify(d.Version, v) {
			case "patch":
				slot = &r.Patch
			case "minor":
				slot = &r.Minor
			}
			if *slot == "" || version.Compare(v, *slot) > 0 {
				*slot = v
			}
			if r.Latest == "" || version.Compare(v, r.Latest) > 0 {
				r.Latest = v
				r.RepositoryID = repo.repo.ID
			}
		}
	}
	switch {
	case r.Latest != "":
		r.Status = "outdated"
	case otherFlavour != "":
		// Do not claim "current" when only the qualifier rule hid newer releases.
		r.Reason = "newer versions use a different qualifier, e.g. " + otherFlavour
	case hasVersions:
		r.Status = "current"
	case failed:
		r.Reason = "repository lookup failed"
	case found:
		r.Reason = "metadata contains no versions"
	default:
		r.Status = "missing"
		r.Reason = "missing from declared repositories"
	}
}

// redactUserinfo removes credentials from a repository ID that is a URL.
func redactUserinfo(id string) string {
	if u, err := url.Parse(id); err == nil && u.User != nil {
		u.User = nil
		return u.String()
	}
	return id
}
