// Package check evaluates exported dependencies against their declared repositories.
package check

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// MetadataClient returns nil, nil when the repository lacks this coordinate.
type MetadataClient interface {
	Versions(context.Context, model.Repository, string, string) ([]string, error)
}

// RelocationClient is implemented by metadata clients that can read a
// version's POM. It returns nil, nil when the POM declares no relocation.
// The POM's parents are looked for in its repository, then in the
// repositories that follow the coordinates.
type RelocationClient interface {
	Relocation(context.Context, model.Repository, string, string, string, ...model.Repository) (*metadata.Relocation, error)
}

// MavenRequirementClient is implemented by metadata clients that can read the
// Maven version a plugin version's POM requires (<prerequisites><maven>). It
// returns "" when the POM names none or it cannot be resolved.
type MavenRequirementClient interface {
	MavenPrerequisite(context.Context, model.Repository, string, string, string, ...model.Repository) (string, error)
}

// ScalaLibraryClient is implemented by metadata clients that can read the
// Scala standard library a version's POM depends on (scala-library,
// scala3-library_3). A field is "" when the POM names none or it cannot be
// resolved.
type ScalaLibraryClient interface {
	ScalaLibrary(context.Context, model.Repository, string, string, string, ...model.Repository) (metadata.ScalaLibraries, error)
}

// ModuleStopClient is implemented by metadata clients that know the build
// tool stops before it resolves one module: every dependency of that
// module is then unchecked with the reason.
type ModuleStopClient interface {
	ModuleStop(model.Module) string
}

// BuildStopClient is implemented by metadata clients that know the build
// tool stops before it resolves anything: the reason is an error of the
// report, and every dependency is unchecked with it (ModuleStop says so
// for each module).
type BuildStopClient interface {
	BuildStop() string
}

// WarningClient is a MetadataClient with configuration warnings for the
// report.
type WarningClient interface {
	Warnings() []string
}

type Options struct {
	Concurrency      int
	AllowPreRelease  bool
	Include, Exclude []string
	MetadataClient   MetadataClient
}

type Result struct {
	Module     string           `json:"module"`
	Dependency model.Dependency `json:"dependency"`
	Status     string           `json:"status"`
	Reason     string           `json:"reason,omitempty"`
	Patch      string           `json:"patch,omitempty"`
	Minor      string           `json:"minor,omitempty"`
	Major      string           `json:"major,omitempty"`
	Latest     string           `json:"latest,omitempty"`
	// RepositoryID names, as messages do (its ID, else its host), the
	// repository that supplied Latest, else the one that lists the current
	// version, else the first that had metadata for the dependency. Empty
	// when no repository had any (missing, failed, not looked up).
	RepositoryID string `json:"repositoryId,omitempty"`
	// FailedRepositories lists the repositories (named as RepositoryID is)
	// whose lookup failed while others answered: Status is decided without
	// them, so a newer version they hold may be missing.
	FailedRepositories []string `json:"failedRepositories,omitempty"`
	// Relocation is set when the POM of Latest only points to new coordinates.
	Relocation *metadata.Relocation `json:"relocation,omitempty"`
	// ScalaVersions lists the Scala versions whose build declares the
	// dependency, when its module has cross builds and not all of them do.
	ScalaVersions []string `json:"scalaVersions,omitempty"`
	// CrossArtifacts lists the other physical coordinates (group:artifact)
	// the module's cross builds use for this dependency. Patch, Minor and
	// Major only offer versions published for all of them.
	CrossArtifacts []string `json:"crossArtifacts,omitempty"`
	// RequiresMaven maps each of Patch, Minor and Major that needs a newer
	// Maven than the build runs (Project.ToolVersion of a Maven build) to the
	// Maven version its plugin POM requires. Plugin rows only.
	RequiresMaven map[string]string `json:"requiresMaven,omitempty"`
	// RequiresScala maps each of Patch, Minor and Major that the build's
	// Scala version cannot use to the distinct Scala versions its POMs were
	// built with (the scala-library or scala3-library_3 they depend on), of
	// the row's artifacts that need a newer Scala; they do not line up with
	// CrossArtifacts. Library rows only.
	RequiresScala map[string][]string `json:"requiresScala,omitempty"`
}

type Report struct {
	Project *model.Project `json:"project"`
	Results []Result       `json:"results"`
	Errors  []string       `json:"errors"`
}

func (r *Report) Outdated() int { return r.count("outdated") }

// Unchecked counts the results with status unchecked. Missing ones are
// counted by Missing; both make a check incomplete.
func (r *Report) Unchecked() int { return r.count("unchecked") }

// Missing counts the results no declared repository has.
func (r *Report) Missing() int { return r.count("missing") }

func (r *Report) count(status string) int {
	n := 0
	for _, v := range r.Results {
		if v.Status == status {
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

// managed reports whether owner names a version owner the check leaves
// alone: one of the words below, alone or followed by a separator such as a
// space ("bom org.example:bom", "platform(project(:versions))", "plugin
// org.playframework:sbt-plugin (play.core.PlayVersion.pekkoVersion)"). A
// longer word ("bombastic", "parentheses", "pluginManagement" for "plugin")
// is only informational, like "property x".
func managed(owner string) bool {
	for _, word := range []string{"parent", "dependencyManagement", "pluginManagement", "bom", "platform", "plugin"} {
		rest, ok := strings.CutPrefix(owner, word)
		if !ok {
			continue
		}
		if rest == "" {
			return true
		}
		next, _ := utf8.DecodeRuneInString(rest)
		if !unicode.IsLetter(next) && !unicode.IsDigit(next) && !strings.ContainsRune("-_.", next) {
			return true
		}
	}
	return false
}

// CheckPattern reports an error for an --include or --exclude pattern that
// is not a valid glob.
func CheckPattern(pattern string) error {
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("invalid coordinate filter %q: %v", pattern, err)
	}
	return nil
}

// Run preserves declaration and repository order independently of request timing.
func Run(ctx context.Context, p *model.Project, opts Options) *Report {
	report := &Report{Project: p, Results: []Result{}, Errors: []string{}}
	for _, patterns := range [][]string{opts.Include, opts.Exclude} {
		for _, pattern := range patterns {
			if err := CheckPattern(pattern); err != nil {
				report.Errors = append(report.Errors, err.Error())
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
	if sc, ok := opts.MetadataClient.(BuildStopClient); ok {
		if reason := sc.BuildStop(); reason != "" {
			report.Errors = append(report.Errors, reason)
		}
	}
	cache := make(map[coordinate]*lookup)
	// retiredSeen collects the retired repositories left out, for one
	// warning each.
	retiredSeen := map[string]string{}
	// used holds the --include patterns that matched a dependency.
	used := map[string]bool{}
	var jobs []*lookup
	var sources [][]*lookup
	// incomplete holds, per result, its module's RepositoriesIncomplete, or
	// PluginRepositoriesIncomplete for a plugin or build dependency.
	var incomplete []string
	// crossSources holds, per result, the lookups of each cross artifact.
	var crossSources [][][]*lookup
	// contents and crossContents hold the content filter of each lookup's
	// repository. Lookups are shared by coordinate, filters are not.
	var contents [][]*model.RepositoryContent
	var crossContents [][][]*model.RepositoryContent
	// declared holds, per result, the repositories its module declares
	// for it, content filters kept: where the parents of its POMs are
	// looked for.
	var declared [][]model.Repository
	// scalaOf holds, per result, the Scala version of the build that uses
	// its artifact and then each cross artifact.
	var scalaOf [][]string
	for _, m := range p.Modules {
		var stop string
		if sc, ok := opts.MetadataClient.(ModuleStopClient); ok {
			stop = sc.ModuleStop(m)
		}
		for _, row := range rows(m) {
			if stop != "" {
				// Nothing of the module resolves, its BOMs included, nor
				// the rows its cross builds alone declare.
				if row.dep.UncheckedReason == "" {
					row.dep.UncheckedReason = stop
				}
				row.dep.ManagedBy = ""
			}
			d := row.dep
			// Filters match the physical coordinate and the reported name
			// (org.gradle:gradle for the wrapper's gradle-tooling-api).
			names := []string{d.Group + ":" + d.Artifact}
			if d.Name != "" && d.Name != d.Artifact {
				names = append(names, d.Group+":"+d.Name)
			}
			included := len(opts.Include) == 0
			for _, pattern := range opts.Include {
				if slices.ContainsFunc(names, func(n string) bool { return matches([]string{pattern}, n) }) {
					included, used[pattern] = true, true
				}
			}
			if !included || slices.ContainsFunc(names, func(n string) bool { return matches(opts.Exclude, n) }) {
				continue
			}
			repos, missingFrom := m.Repositories, m.RepositoriesIncomplete
			// pluginsLeftOut is why the plugin repositories the build declared
			// for this dependency are not all searched.
			var pluginsLeftOut string
			if d.Kind == model.KindPlugin || d.Kind == model.KindBuildDep {
				if pluginsLeftOut = m.PluginRepositoriesIncomplete; pluginsLeftOut != "" || len(m.PluginRepositories) > 0 {
					// The plugin repositories alone, with their own reason:
					// a library repository left out does not make one
					// missing from them unchecked.
					repos, missingFrom = m.PluginRepositories, pluginsLeftOut
					// A model that does not say its library reason is the
					// library list's alone may come from jvmup 0.10.10 to
					// 0.12.1, which wrote a refused plugin repository there.
					if missingFrom == "" && !m.RepositoriesIncompleteLibrariesOnly {
						missingFrom = m.RepositoriesIncomplete
					}
				}
			}
			declaredRepos := len(repos)
			repos = liveRepositories(repos, retiredSeen)
			r := Result{Module: m.Name, Dependency: d, Status: "unchecked", ScalaVersions: row.scalaVersions}
			// The model's kind defaults to library; results always carry one.
			if r.Dependency.Kind == "" {
				r.Dependency.Kind = model.KindLibrary
			}
			var deps []*lookup
			var cross [][]*lookup
			var content []*model.RepositoryContent
			var crossContent [][]*model.RepositoryContent
			// lookups returns the lookups of d in the repositories whose content
			// filters admit it, or the reason it cannot be looked up.
			lookups := func(d model.Dependency) ([]*lookup, []*model.RepositoryContent, string) {
				var admitted []model.Repository
				for _, repo := range repos {
					ok, err := repo.Content.Admits(d.Group, d.Artifact)
					if err != nil {
						return nil, nil, fmt.Sprintf("content filter of repository %s: %v", repoLabel(repo), err)
					}
					// Gradle asks a snapshots-only repository only for snapshots, which
					// are offered only to a snapshot or with --pre-release.
					if ok && repo.Content != nil && repo.Content.SnapshotsOnly && !repo.Content.ReleasesOnly &&
						!opts.AllowPreRelease && !strings.HasSuffix(d.Version, "-SNAPSHOT") {
						ok = false
					}
					if ok {
						admitted = append(admitted, repo)
					}
				}
				var out []*lookup
				var filters []*model.RepositoryContent
				for _, repo := range admitted {
					artifact := d.Artifact
					if repo.Layout == model.LayoutIvy && d.IvyModule != "" {
						artifact = d.IvyModule
					}
					filters = append(filters, repo.Content)
					// Lookups are shared across modules whose filters differ.
					repo.Content = nil
					key := coordinate{repo, d.Group, artifact}
					job := cache[key]
					if job == nil {
						job = &lookup{coordinate: key}
						cache[key] = job
						jobs = append(jobs, job)
					}
					out = append(out, job)
				}
				if len(out) == 0 {
					return nil, nil, "excluded from every declared repository by content filters"
				}
				return out, filters, ""
			}
			switch {
			case managed(d.ManagedBy):
				r.Status = "managed"
			case d.UncheckedReason != "":
				r.Reason = d.UncheckedReason
			case version.IsDynamic(d.Version):
				r.Reason = "dynamic version"
			case strings.TrimSpace(d.Version) == "":
				r.Reason = "no version declared"
			case declaredRepos == 0 && pluginsLeftOut != "":
				// Never looked up in the library repositories instead.
				r.Reason = pluginsLeftOut
			case declaredRepos == 0:
				r.Reason = "no repositories declared"
				if m.RepositoriesIncomplete != "" {
					// The module may resolve from repositories the model
					// could not list.
					r.Reason += "; " + m.RepositoriesIncomplete
				}
			case len(repos) == 0:
				r.Reason = "every declared repository is retired"
			default:
				var reason string
				if deps, content, reason = lookups(d); reason != "" {
					r.Reason = reason
					break
				}
				for _, c := range row.cross {
					crossJobs, filters, reason := lookups(c)
					if reason != "" {
						r.Reason, deps, content, cross, crossContent, r.CrossArtifacts = reason, nil, nil, nil, nil, nil
						break
					}
					r.CrossArtifacts = append(r.CrossArtifacts, c.Group+":"+c.Artifact)
					cross = append(cross, crossJobs)
					crossContent = append(crossContent, filters)
				}
			}
			report.Results = append(report.Results, r)
			sources = append(sources, deps)
			incomplete = append(incomplete, missingFrom)
			crossSources = append(crossSources, cross)
			contents = append(contents, content)
			crossContents = append(crossContents, crossContent)
			declared = append(declared, repos)
			scalaOf = append(scalaOf, row.scala)
		}
	}
	// A check that a mistyped pattern leaves without rows would pass for ever.
	for _, pattern := range opts.Include {
		if !used[pattern] {
			used[pattern] = true
			p.Warnings = append(p.Warnings, fmt.Sprintf("--include %q matches no dependency of the build; a pattern matches the whole group:artifact, e.g. 'org.typelevel:*'", pattern))
		}
	}
	client := opts.MetadataClient
	if client == nil {
		client = metadata.NewClient(metadata.Options{Concurrency: opts.Concurrency})
	}
	fetch(ctx, client, jobs, opts.Concurrency)
	latest := make([]*lookup, len(sources))
	// answered holds, per result, the lookups its own versions came from,
	// and answeredCross those of each of its cross artifacts.
	answered := make([][]*lookup, len(sources))
	answeredCross := make([][][]*lookup, len(sources))
	// parents holds, per result, where the parents of its POMs are looked for.
	parents := make([]pomParents, len(sources))
	for i, deps := range sources {
		parents[i] = parentsOf(declared[i])
		deps = served(deps, contents[i])
		answered[i] = deps
		switch {
		case len(crossSources[i]) > 0:
			cross := make([][]*lookup, len(crossSources[i]))
			for j, c := range crossSources[i] {
				cross[j] = served(c, crossContents[i][j])
			}
			answeredCross[i] = cross
			latest[i] = evaluateCross(&report.Results[i], deps, cross, opts.AllowPreRelease)
		case len(deps) > 0:
			latest[i] = evaluate(&report.Results[i], deps, opts.AllowPreRelease)
		}
		// Not in the repositories the model lists, but maybe in one it
		// could not: undecided, not missing.
		if r := &report.Results[i]; r.Status == "missing" && incomplete[i] != "" {
			r.Status = "unchecked"
			r.Reason += "; " + incomplete[i]
		}
	}
	// Failures count every lookup a result depended on, cross artifacts too.
	for i := range sources {
		for _, c := range crossSources[i] {
			sources[i] = append(sources[i], c...)
		}
	}
	report.Errors = append(report.Errors, failures(jobs, report.Results, sources)...)
	// Both read POMs; the metadata client reads each POM once for both.
	var poms sync.WaitGroup
	if rc, ok := client.(RelocationClient); ok {
		poms.Go(func() { relocations(ctx, rc, report.Results, latest, parents, opts.Concurrency) })
	}
	if mc, ok := client.(MavenRequirementClient); ok && p.Tool == "maven" && strings.TrimSpace(p.ToolVersion) != "" {
		poms.Go(func() {
			mavenRequirements(ctx, mc, strings.TrimSpace(p.ToolVersion), report.Results, answered, parents, opts.Concurrency)
		})
	}
	if sc, ok := client.(ScalaLibraryClient); ok {
		artifacts := make([][][]*lookup, len(answered))
		for i := range answered {
			artifacts[i] = append([][]*lookup{answered[i]}, answeredCross[i]...)
		}
		poms.Go(func() {
			scalaRequirements(ctx, sc, scalaRule{p.Tool, strings.TrimSpace(p.ToolVersion)}, report.Results, artifacts, scalaOf, parents, opts.Concurrency)
		})
	}
	poms.Wait()
	// Read after the POM reads: they keep warnings too (#181).
	if wc, ok := client.(WarningClient); ok {
		// The export may have warned about the same file already.
		for _, w := range wc.Warnings() {
			if !slices.Contains(p.Warnings, w) {
				p.Warnings = append(p.Warnings, w)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(retiredSeen)) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("repository %s not searched: %s", name, retiredSeen[name]))
	}
	return report
}

// mavenRequirements labels the updates of Maven plugins whose POM requires a
// newer Maven than the build's. Only the offered versions' POMs are read, at
// most three per plugin; a failed read leaves the update unlabelled.
func mavenRequirements(ctx context.Context, client MavenRequirementClient, buildMaven string, results []Result, answered [][]*lookup, parents []pomParents, n int) {
	type key struct {
		repo                     model.Repository
		group, artifact, version string
		parents                  string
	}
	required := map[key]string{}
	var keys []key
	parentRepos := map[string][]model.Repository{}
	// slot finds the repository that offered v to results[i], the first
	// that lists it; an Ivy repository has no POM to read.
	slot := func(i int, v string) (key, bool) {
		for _, job := range answered[i] {
			if job.err == nil && slices.Contains(job.versions, v) {
				p := parents[i]
				parentRepos[p.key] = p.repos
				return key{job.repo, job.group, job.artifact, v, p.key}, !job.repo.Ivy()
			}
		}
		return key{}, false
	}
	// Results are read by field: relocations fills another field meanwhile.
	offered := func(r *Result) []string {
		if r.Status != "outdated" || r.Dependency.Kind != model.KindPlugin {
			return nil
		}
		return slices.DeleteFunc([]string{r.Patch, r.Minor, r.Major}, func(v string) bool { return v == "" })
	}
	for i := range results {
		for _, v := range offered(&results[i]) {
			if k, ok := slot(i, v); ok {
				if _, seen := required[k]; !seen {
					required[k] = ""
					keys = append(keys, k)
				}
			}
		}
	}
	if n <= 0 {
		n = 16
	}
	var mu sync.Mutex
	queue := make(chan key)
	var workers sync.WaitGroup
	for range min(n, len(keys)) {
		workers.Go(func() {
			for k := range queue {
				if ctx.Err() != nil {
					continue
				}
				if req, err := client.MavenPrerequisite(ctx, k.repo, k.group, k.artifact, k.version, parentRepos[k.parents]...); err == nil && req != "" {
					mu.Lock()
					required[k] = req
					mu.Unlock()
				}
			}
		})
	}
	for _, k := range keys {
		queue <- k
	}
	close(queue)
	workers.Wait()
	for i := range results {
		for _, v := range offered(&results[i]) {
			k, ok := slot(i, v)
			if req := required[k]; ok && req != "" && version.Compare(req, buildMaven) > 0 {
				if results[i].RequiresMaven == nil {
					results[i].RequiresMaven = map[string]string{}
				}
				results[i].RequiresMaven[v] = req
			}
		}
	}
}

// relocations marks results whose newest version is a relocation POM, such
// as org.hibernate:hibernate-core 6 and later. A failed POM read is not an
// error: the result is reported as it is.
func relocations(ctx context.Context, client RelocationClient, results []Result, latest []*lookup, parents []pomParents, n int) {
	type key struct {
		repo                     model.Repository
		group, artifact, version string
		parents                  string
	}
	found := map[key]*metadata.Relocation{}
	var keys []key
	parentRepos := map[string][]model.Repository{}
	// Results are read by field: mavenRequirements fills another field meanwhile.
	for i := range results {
		r := &results[i]
		if latest[i] == nil || r.Latest == "" || latest[i].repo.Ivy() {
			continue
		}
		parentRepos[parents[i].key] = parents[i].repos
		k := key{latest[i].repo, latest[i].group, latest[i].artifact, r.Latest, parents[i].key}
		if _, ok := found[k]; !ok {
			found[k] = nil
			keys = append(keys, k)
		}
	}
	if n <= 0 {
		n = 16
	}
	var mu sync.Mutex
	queue := make(chan key)
	var workers sync.WaitGroup
	for range min(n, len(keys)) {
		workers.Go(func() {
			for k := range queue {
				if ctx.Err() != nil {
					continue
				}
				if rel, err := client.Relocation(ctx, k.repo, k.group, k.artifact, k.version, parentRepos[k.parents]...); err == nil && rel != nil {
					mu.Lock()
					found[k] = rel
					mu.Unlock()
				}
			}
		})
	}
	for _, k := range keys {
		queue <- k
	}
	close(queue)
	workers.Wait()
	for i := range results {
		if latest[i] != nil && results[i].Latest != "" {
			results[i].Relocation = found[key{latest[i].repo, latest[i].group, latest[i].artifact, results[i].Latest, parents[i].key}]
		}
	}
}

// pomParents lists the repositories a POM's parents are looked for in:
// those the module declares for the result, in the build's order, content
// filters kept, as Maven, coursier and Gradle look a parent up in every
// repository of the build. Gradle asks one only when its content filter
// admits the parent's coordinates, also one that excludes the dependency
// itself (checked with Gradle 9.9.4); the metadata client applies the
// filters. Ivy repositories are left out. key identifies the list.
type pomParents struct {
	key   string
	repos []model.Repository
}

// parentsOf builds the pomParents of repos, the repositories a result's
// module declares for it.
func parentsOf(repos []model.Repository) pomParents {
	var p pomParents
	var b strings.Builder
	for _, r := range repos {
		if r.Ivy() || slices.Contains(p.repos, r) {
			continue
		}
		p.repos = append(p.repos, r)
		fmt.Fprintf(&b, "%q %q %q %q %q %q %t", r.ID, r.URL, r.Layout, r.Client, r.QueryCredentials, r.Scope, r.URLUserinfo)
		if r.Content != nil {
			// JSON quotes each rule's fields: two filters never share a key.
			data, _ := json.Marshal(r.Content)
			b.WriteString(" ")
			b.Write(data)
		}
		b.WriteString(";")
	}
	p.key = b.String()
	return p
}

// failures returns one line per repository and failure, not per coordinate:
// a dead repository otherwise floods the report. Each line counts the
// results that other repositories decided without it.
func failures(jobs []*lookup, results []Result, sources [][]*lookup) []string {
	type failure struct{ repo, message string }
	coords := map[failure][]string{}
	stale := map[failure]map[int]bool{}
	byJob := map[*lookup]failure{}
	var order []failure
	for _, job := range jobs {
		if job.err == nil {
			continue
		}
		label := repoLabel(job.repo)
		var typed *metadata.Error
		if errors.As(job.err, &typed) && typed.Mirror != "" {
			label += " via mirror " + redactUserinfo(typed.Mirror)
		}
		f := failure{label, job.err.Error()}
		if coords[f] == nil {
			order = append(order, f)
			stale[f] = map[int]bool{}
		}
		coords[f] = append(coords[f], job.group+":"+job.artifact)
		byJob[job] = f
	}
	for i, deps := range sources {
		if len(results[i].FailedRepositories) == 0 {
			continue
		}
		for _, job := range deps {
			if f, ok := byJob[job]; ok {
				stale[f][i] = true
			}
		}
	}
	var lines []string
	for _, f := range order {
		c := coords[f]
		var notes []string
		if len(c) > 1 {
			notes = append(notes, fmt.Sprintf("%d lookups, e.g. %s", len(c), c[0]))
		}
		if n := len(stale[f]); n == 1 {
			notes = append(notes, "1 result may be stale")
		} else if n > 1 {
			notes = append(notes, fmt.Sprintf("%d results may be stale", n))
		}
		suffix := ""
		if len(notes) > 0 {
			suffix = " (" + strings.Join(notes, "; ") + ")"
		}
		if len(c) == 1 {
			lines = append(lines, fmt.Sprintf("%s (%s): %s%s", c[0], f.repo, f.message, suffix))
		} else {
			lines = append(lines, fmt.Sprintf("%s: %s%s", f.repo, f.message, suffix))
		}
	}
	return lines
}

// repoLabel names a repository in messages: its ID, else its host.
func repoLabel(r model.Repository) string {
	id := r.ID
	if id == "" {
		if u, err := url.Parse(r.URL); err == nil {
			id = u.Hostname()
		}
	}
	return redactUserinfo(id)
}

func fetch(ctx context.Context, client MetadataClient, jobs []*lookup, n int) {
	if n <= 0 {
		n = 16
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

// evaluate fills r from the looked-up versions and returns the lookup that
// supplied r.Latest, if any.
func evaluate(r *Result, repos []*lookup, allowPre bool) *lookup {
	d := r.Dependency
	allowPre = allowPre || version.IsPreRelease(d.Version)
	flavour := version.Flavour(d.Version)
	lockMajor := d.Group == "org.scala-lang" && slices.Contains([]string{"scala-library", "scala-reflect", "scala-compiler", "scalap"}, d.Artifact)
	major := scalaLine(d.Version)
	currentDate := version.IsDateStamp(d.Version)
	var found, hasVersions bool
	var failed []string
	var latest *lookup
	otherFlavour := "" // newest newer stable version skipped only for its flavour
	for _, repo := range repos {
		if repo.err != nil {
			if label := repoLabel(repo.repo); !slices.Contains(failed, label) {
				failed = append(failed, label)
			}
			continue
		}
		if repo.versions == nil {
			continue
		}
		found = true
		for _, v := range repo.versions {
			hasVersions = true
			if version.Compare(v, d.Version) == 0 && r.RepositoryID == "" && r.Latest == "" {
				r.RepositoryID = repoLabel(repo.repo)
			}
			// Not Maven's order alone, which has 1.0-dev above 1.0.
			if !version.Newer(v, d.Version) {
				continue
			}
			if (!allowPre && version.IsPreRelease(v)) || (lockMajor && (major == "" || scalaLine(v) != major)) {
				continue
			}
			// Old uploads numbered by date (commons-collections 20040616) sort
			// above every real version; they are never an update to one.
			if !currentDate && version.IsDateStamp(v) {
				continue
			}
			if version.Flavour(v) != flavour {
				if otherFlavour == "" || version.Order(v, otherFlavour) > 0 {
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
			if *slot == "" || version.Order(v, *slot) > 0 {
				*slot = v
			}
			if r.Latest == "" || version.Order(v, r.Latest) > 0 {
				r.Latest = v
				r.RepositoryID = repoLabel(repo.repo)
				latest = repo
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
	case len(failed) > 0:
		r.Reason = "repository lookup failed"
	case found:
		r.Reason = "metadata contains no versions"
	default:
		r.Status = "missing"
		r.Reason = "missing from declared repositories"
	}
	if hasVersions {
		r.FailedRepositories = failed
	}
	if r.RepositoryID == "" {
		r.RepositoryID = answeredBy(repos)
	}
	return latest
}

// answeredBy names the first repository that had metadata for a lookup, or
// "" when none had.
func answeredBy(lookups []*lookup) string {
	for _, l := range lookups {
		if l.err == nil && l.versions != nil {
			return repoLabel(l.repo)
		}
	}
	return ""
}

// redactUserinfo removes credentials from a repository ID that is a URL,
// including a password with an unencoded / or @ that net/url reads as part
// of the host or path.
func redactUserinfo(id string) string { return redact.URL(id) }
