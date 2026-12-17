package check

import (
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// row is one result to compute: a declared dependency, the other physical
// coordinates the module's cross builds use for it, and the Scala versions
// that declare it when not all of them do.
type row struct {
	dep           model.Dependency
	cross         []model.Dependency
	scalaVersions []string
	// scala holds, for dep and then for each of cross, the lowest Scala
	// version of the builds that use that artifact ("" when not known).
	scala []string
}

// declaration identifies a dependency across Scala versions: the same group,
// declared name and version, whatever its cross-version suffix.
type declaration struct{ group, name, version string }

func declared(d model.Dependency) declaration {
	name := d.Name
	if name == "" {
		name = d.Artifact
	}
	return declaration{d.Group, name, d.Version}
}

// rows lists a module's results in a fixed order. Without cross builds it is
// one row per dependency, as declared. With them:
//   - a dependency of the module's own list keeps its row, and the artifacts
//     its cross builds use instead (cats-core_3 for cats-core_2.13) join it,
//     so an update is only offered when published for every one;
//   - a declaration found only in cross builds (scala3-library 3.3.1,
//     scala-library 2.12.18, a compiler plugin for Scala 2 only) gets its own
//     row, in the order the cross builds list them;
//   - a row whose declaration is missing from some Scala versions of the
//     module names the versions that have it.
func rows(m model.Module) []row {
	out := make([]row, 0, len(m.Dependencies))
	if len(m.CrossBuilds) == 0 {
		for _, d := range m.Dependencies {
			out = append(out, row{dep: d, scala: []string{m.ScalaVersion}})
		}
		return out
	}
	main := map[declaration]bool{}
	for _, d := range m.Dependencies {
		main[declared(d)] = true
	}
	// in records, per declaration, the cross builds that declare it and the
	// dependencies they declare it with.
	type uses struct {
		versions []string
		deps     []model.Dependency
		scala    []string // the Scala version of each of deps
	}
	in := map[declaration]*uses{}
	var extra []declaration
	for _, cb := range m.CrossBuilds {
		for _, d := range cb.Dependencies {
			k := declared(d)
			u := in[k]
			if u == nil {
				u = &uses{}
				in[k] = u
				if !main[k] {
					extra = append(extra, k)
				}
			}
			if !slices.Contains(u.versions, cb.ScalaVersion) {
				u.versions = append(u.versions, cb.ScalaVersion)
			}
			u.deps = append(u.deps, d)
			u.scala = append(u.scala, cb.ScalaVersion)
		}
	}
	all := 1 + len(m.CrossBuilds)
	label := func(versions []string) []string {
		if len(versions) >= all {
			return nil
		}
		return versions
	}
	for _, d := range m.Dependencies {
		r := row{dep: d, scala: []string{m.ScalaVersion}}
		versions := []string{m.ScalaVersion}
		if u := in[declared(d)]; u != nil {
			versions = append(versions, u.versions...)
			r.cross, r.scala = otherArtifacts(d, m.ScalaVersion, u.deps, u.scala)
		}
		r.scalaVersions = label(versions)
		out = append(out, r)
	}
	for _, k := range extra {
		u := in[k]
		d := u.deps[0]
		r := row{dep: d, scalaVersions: label(u.versions)}
		r.cross, r.scala = otherArtifacts(d, u.scala[0], u.deps[1:], u.scala[1:])
		out = append(out, r)
	}
	return out
}

// otherArtifacts returns the distinct physical coordinates in deps that
// differ from d's, in order, and for d and each of them the lowest Scala
// version that uses it: deps[i] is used by Scala scala[i], d by dScala. A
// Scala version whose binary suffix the artifact carries is preferred, so a
// cats-core_3 that a Scala 2.13 build also uses (for2_13Use3) keeps its
// Scala 3 version.
func otherArtifacts(d model.Dependency, dScala string, deps []model.Dependency, scala []string) ([]model.Dependency, []string) {
	type physical struct{ group, artifact, ivy string }
	index := map[physical]int{{d.Group, d.Artifact, d.IvyModule}: 0}
	var out []model.Dependency
	artifacts := []string{d.Artifact}
	lowest := []string{dScala}
	for i, c := range deps {
		k := physical{c.Group, c.Artifact, c.IvyModule}
		j, seen := index[k]
		if !seen {
			index[k] = len(lowest)
			out = append(out, c)
			artifacts = append(artifacts, c.Artifact)
			lowest = append(lowest, scala[i])
			continue
		}
		if lowerScala(artifacts[j], scala[i], lowest[j]) {
			lowest[j] = scala[i]
		}
	}
	return out, lowest
}

// lowerScala reports whether Scala v should replace current as the Scala
// version of artifact: one whose binary suffix the artifact carries wins,
// then the lower version.
func lowerScala(artifact, v, current string) bool {
	if v == "" {
		return false
	}
	if current == "" {
		return true
	}
	suffixed := func(s string) bool { return strings.HasSuffix(artifact, "_"+scalaLine(s)) }
	if suffixed(v) != suffixed(current) {
		return suffixed(v)
	}
	return version.Compare(v, current) < 0
}

// available collects the versions the lookups found and the repositories
// that failed.
func available(lookups []*lookup) (versions map[string]bool, found bool, failed []string) {
	versions = map[string]bool{}
	for _, l := range lookups {
		if l.err != nil {
			if label := repoLabel(l.repo); !slices.Contains(failed, label) {
				failed = append(failed, label)
			}
			continue
		}
		if l.versions != nil {
			found = true
		}
		for _, v := range l.versions {
			versions[v] = true
		}
	}
	return versions, found, failed
}

// evaluateCross fills r like evaluate, but newer versions only count when
// every cross artifact publishes them too. A cross artifact that could not
// be looked up, or is missing, leaves the row undecided: it is never shown
// as current. When newer versions exist but none is common to all
// artifacts, the row is unchecked with the version and the artifacts that
// lack it, rather than current.
func evaluateCross(r *Result, main []*lookup, cross [][]*lookup, allowPre bool) *lookup {
	mainVersions, _, _ := available(main)
	if len(mainVersions) == 0 {
		return evaluate(r, main, allowPre)
	}
	sets := []map[string]bool{mainVersions}
	var failedCross []string
	for i, lookups := range cross {
		versions, found, failed := available(lookups)
		artifact := r.CrossArtifacts[i]
		// A row left undecided by a cross artifact still names the
		// repository that answered for the main one.
		switch {
		case len(versions) == 0 && len(failed) > 0:
			r.Reason = "repository lookup failed for " + artifact
			r.RepositoryID = answeredBy(main)
			return nil
		case !found:
			r.Status = "missing"
			r.Reason = artifact + " is missing from declared repositories"
			r.RepositoryID = answeredBy(main)
			return nil
		case len(versions) == 0:
			r.Reason = "metadata for " + artifact + " contains no versions"
			r.RepositoryID = answeredBy(main)
			return nil
		}
		sets = append(sets, versions)
		for _, f := range failed {
			if !slices.Contains(failedCross, f) {
				failedCross = append(failedCross, f)
			}
		}
	}
	common := func(v string) bool {
		for _, s := range sets[1:] {
			if !s[v] {
				return false
			}
		}
		return true
	}
	current := r.Dependency.Version
	filtered := make([]*lookup, len(main))
	for i, l := range main {
		c := *l // lookups are shared between results: filter a copy
		if l.versions != nil {
			c.versions = make([]string, 0, len(l.versions))
			for _, v := range l.versions {
				if version.Compare(v, current) <= 0 || common(v) {
					c.versions = append(c.versions, v)
				}
			}
		}
		filtered[i] = &c
	}
	latest := evaluate(r, filtered, allowPre)
	for _, f := range failedCross {
		if !slices.Contains(r.FailedRepositories, f) {
			r.FailedRepositories = append(r.FailedRepositories, f)
		}
	}
	if r.Latest != "" {
		return latest
	}
	// No common update: find the newest one some artifact has on its own.
	held := ""
	for _, lookups := range append([][]*lookup{main}, cross...) {
		s := Result{Dependency: r.Dependency}
		evaluate(&s, lookups, allowPre)
		if s.Latest != "" && (held == "" || version.Compare(s.Latest, held) > 0) {
			held = s.Latest
		}
	}
	if held == "" {
		return latest
	}
	artifacts := append([]string{r.Dependency.Group + ":" + r.Dependency.Artifact}, r.CrossArtifacts...)
	var lacking []string
	for i, s := range sets {
		if !s[held] {
			lacking = append(lacking, artifacts[i])
		}
	}
	r.Status = "unchecked"
	r.Reason = "newer versions are not published for every Scala version, e.g. " + held + " is not published as " + strings.Join(lacking, ", ")
	return nil
}
