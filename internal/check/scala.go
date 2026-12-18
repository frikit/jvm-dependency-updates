package check

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// scalaRule decides when a library version built with a newer Scala
// standard library than the build's Scala breaks the build, by the build
// tool and its version.
type scalaRule struct{ tool, toolVersion string }

// sbtFrom reports whether the build runs sbt v or later.
func (s scalaRule) sbtFrom(v string) bool {
	return s.tool == "sbt" && s.toolVersion != "" && version.Compare(s.toolVersion, v) >= 0
}

// knownMinor reports whether v names a Scala minor version: 3.3.7 does, the
// launcher defaults "3" and "3.nightly" of scala-cli do not.
func knownMinor(v string) bool {
	parts := strings.SplitN(v, ".", 3)
	return len(parts) >= 2 && parts[1] != "" && parts[1][0] >= '0' && parts[1][0] <= '9'
}

// applies reports whether an artifact used by a build on Scala build can
// need a newer Scala: always on Scala 3, whose compiler cannot read the
// TASTy of a later minor version; on Scala 2.13 only with sbt 1.10.0 or
// later, which refuses a scala-library newer than scalaVersion (SIP-51).
// Scala 2.12 and earlier stay forward compatible: sbt keeps scala-library at
// scalaVersion. A build whose Scala minor version is not known is not
// compared.
func (s scalaRule) applies(build string) bool {
	if !knownMinor(build) {
		return false
	}
	switch scalaLine(build) {
	case "3":
		return true
	case "2.13":
		return s.sbtFrom("1.10.0")
	}
	return false
}

// need returns the Scala version an artifact whose POM depends on the Scala
// standard libraries libs needs, when a build on Scala build cannot use it,
// else "". On Scala 3 a later minor version of either library always
// breaks the build (its TASTy cannot be read); sbt 2.1.0 and later also
// refuse a later patch version of scala3-library, the one they check. On
// Scala 2.13, sbt 1.10.0 and later refuse any later scala-library.
func (s scalaRule) need(libs metadata.ScalaLibraries, build string) string {
	if !s.applies(build) {
		return ""
	}
	switch scalaLine(build) {
	case "3":
		need := ""
		for _, v := range []string{libs.Scala3Library, libs.Library} {
			if scalaMajor(v) == "3" && version.Compare(scalaSeries(v), scalaSeries(build)) > 0 &&
				(need == "" || version.Compare(v, need) > 0) {
				need = v
			}
		}
		if v := libs.Scala3Library; need == "" && s.sbtFrom("2.1.0-M1") && scalaMajor(v) == "3" && version.Compare(v, build) > 0 {
			need = v
		}
		return need
	case "2.13":
		if v := libs.Library; scalaLine(v) == "2.13" && version.Compare(v, build) > 0 {
			return v
		}
	}
	return ""
}

// scalaSeries is the major.minor of a Scala version: 3.9 for 3.9.0-RC1.
func scalaSeries(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return scalaMajor(v)
	}
	return scalaMajor(parts[0]) + "." + scalaMajor(parts[1])
}

// scalaRequirements labels the library updates whose POM depends on a newer
// Scala standard library than the build's Scala can use. artifacts holds,
// per result, the lookups of its artifact and then of each cross artifact,
// scalaOf the Scala version of the build that uses each. Only the offered
// versions' POMs of artifacts with that Scala's binary suffix are read, at
// most three per artifact; a failed read leaves the update unlabelled.
func scalaRequirements(ctx context.Context, client ScalaLibraryClient, rule scalaRule, results []Result, artifacts [][][]*lookup, scalaOf [][]string, parents []pomParents, n int) {
	type key struct {
		repo                     model.Repository
		group, artifact, version string
		parents                  string
	}
	type target struct {
		lookups []*lookup
		scala   string
		parents pomParents
	}
	parentRepos := map[string][]model.Repository{}
	// slot finds the repository that offered v from the target's lookups,
	// the first that lists it; an Ivy repository has no POM to read.
	slot := func(t target, v string) (key, bool) {
		for _, job := range t.lookups {
			if job.err == nil && slices.Contains(job.versions, v) {
				parentRepos[t.parents.key] = t.parents.repos
				return key{job.repo, job.group, job.artifact, v, t.parents.key}, !job.repo.Ivy()
			}
		}
		return key{}, false
	}
	// targets lists the artifacts of results[i] that can need a newer
	// Scala. Results are read by field: the other POM passes fill other
	// fields meanwhile.
	targets := func(i int) []target {
		r := &results[i]
		if r.Status != "outdated" || r.Dependency.Kind != model.KindLibrary {
			return nil
		}
		names := append([]string{r.Dependency.Group + ":" + r.Dependency.Artifact}, r.CrossArtifacts...)
		var out []target
		for j, lookups := range artifacts[i] {
			if j >= len(names) || j >= len(scalaOf[i]) {
				break
			}
			s := scalaOf[i][j]
			if rule.applies(s) && strings.HasSuffix(names[j], "_"+scalaLine(s)) {
				out = append(out, target{lookups, s, parents[i]})
			}
		}
		return out
	}
	offered := func(r *Result) []string {
		return slices.DeleteFunc([]string{r.Patch, r.Minor, r.Major}, func(v string) bool { return v == "" })
	}
	found := map[key]metadata.ScalaLibraries{}
	var keys []key
	for i := range results {
		for _, t := range targets(i) {
			for _, v := range offered(&results[i]) {
				if k, ok := slot(t, v); ok {
					if _, seen := found[k]; !seen {
						found[k] = metadata.ScalaLibraries{}
						keys = append(keys, k)
					}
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
				if libs, err := client.ScalaLibrary(ctx, k.repo, k.group, k.artifact, k.version, parentRepos[k.parents]...); err == nil {
					mu.Lock()
					found[k] = libs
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
			var needs []string
			for _, t := range targets(i) {
				k, ok := slot(t, v)
				if req := rule.need(found[k], t.scala); ok && req != "" && !slices.Contains(needs, req) {
					needs = append(needs, req)
				}
			}
			if len(needs) > 0 {
				if results[i].RequiresScala == nil {
					results[i].RequiresScala = map[string][]string{}
				}
				results[i].RequiresScala[v] = needs
			}
		}
	}
}
