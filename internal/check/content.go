package check

import (
	"slices"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// servedVersions keeps the versions a repository with content filter c
// serves: Gradle lists a module's versions in a releases-only or
// snapshots-only repository but takes only releases or only snapshots from
// it. A listing left empty is absent.
func servedVersions(c *model.RepositoryContent, versions []string) []string {
	if c == nil || c.ReleasesOnly == c.SnapshotsOnly || len(versions) == 0 {
		return versions
	}
	var out []string
	for _, v := range versions {
		if c.ServesVersion(v) {
			out = append(out, v)
		}
	}
	return out
}

// served returns, for each lookup, a view with only the versions its
// repository serves to the build.
func served(jobs []*lookup, contents []*model.RepositoryContent) []*lookup {
	var out []*lookup
	for i, job := range jobs {
		if i >= len(contents) || job.versions == nil {
			continue
		}
		kept := servedVersions(contents[i], job.versions)
		if len(kept) == len(job.versions) {
			continue
		}
		if out == nil {
			out = slices.Clone(jobs)
		}
		out[i] = &lookup{coordinate: job.coordinate, versions: kept, err: job.err}
	}
	if out == nil {
		return jobs
	}
	return out
}
