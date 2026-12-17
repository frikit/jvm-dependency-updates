package check

import (
	"context"
	"slices"
	"strings"
	"sync"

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

// applies reports whether an artifact used by a build on Scala build can
// need a newer Scala: always on Scala 3, whose compiler cannot read the
// TASTy of a later minor version; on Scala 2.13 only with sbt 1.10.0 or
// later, which refuses a scala-library newer than scalaVersion (SIP-51).
// Scala 2.12 and earlier stay forward compatible: sbt keeps scala-library at
// scalaVersion.
func (s scalaRule) applies(build string) bool {
	switch scalaLine(build) {
	case "3":
		return true
	case "2.13":
		return s.sbtFrom("1.10.0")
	}
	return false
}

// breaks reports whether an artifact whose POM depends on the Scala
// standard library req cannot be used by a build on Scala build. On Scala 3
// a later minor version always breaks it (its TASTy cannot be read); sbt
// 2.1.0 and later also refuse a later patch version of scala3-library. On
// Scala 2.13, sbt 1.10.0 and later refuse any later version.
func (s scalaRule) breaks(req, build string) bool {
	switch scalaLine(build) {
	case "3":
		if scalaMajor(req) != "3" {
			return false
		}
		if s.sbtFrom("2.1.0-M1") && version.Compare(req, build) > 0 {
			return true
		}
		return version.Compare(scalaSeries(req), scalaSeries(build)) > 0
	case "2.13":
		return s.sbtFrom("1.10.0") && scalaLine(req) == "2.13" && version.Compare(req, build) > 0
	}
	return false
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
func scalaRequirements(ctx context.Context, client ScalaLibraryClient, rule scalaRule, results []Result, artifacts [][][]*lookup, scalaOf [][]string, n int) {
	type key struct {
		repo                     model.Repository
		group, artifact, version string
	}
	type target struct {
		lookups []*lookup
		scala   string
	}
	// slot finds the repository that offered v from lookups.
	slot := func(lookups []*lookup, v string) (key, bool) {
		for _, job := range lookups {
			if job.err == nil && !job.repo.Ivy() && slices.Contains(job.versions, v) {
				return key{job.repo, job.group, job.artifact, v}, true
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
				out = append(out, target{lookups, s})
			}
		}
		return out
	}
	offered := func(r *Result) []string {
		return slices.DeleteFunc([]string{r.Patch, r.Minor, r.Major}, func(v string) bool { return v == "" })
	}
	found := map[key]string{}
	var keys []key
	for i := range results {
		for _, t := range targets(i) {
			for _, v := range offered(&results[i]) {
				if k, ok := slot(t.lookups, v); ok {
					if _, seen := found[k]; !seen {
						found[k] = ""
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
				if req, err := client.ScalaLibrary(ctx, k.repo, k.group, k.artifact, k.version); err == nil && req != "" {
					mu.Lock()
					found[k] = req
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
				k, ok := slot(t.lookups, v)
				if req := found[k]; ok && req != "" && rule.breaks(req, t.scala) && !slices.Contains(needs, req) {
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
