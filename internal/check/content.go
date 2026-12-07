package check

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

var patterns sync.Map // pattern -> compiled

type compiled struct {
	re  *regexp.Regexp
	err error
}

// fullMatch reports whether pattern, a Java regular expression as Gradle's
// content filters use it, matches the whole of value. A pattern that Go's
// regexp package reads differently or cannot read is an error.
func fullMatch(pattern, value string) (bool, error) {
	c, ok := patterns.Load(pattern)
	if !ok {
		var v compiled
		if strings.Contains(pattern, "&&") {
			// Java reads [a-z&&[^b]] as a class intersection; Go as literal characters.
			v.err = errors.New("class intersection")
		} else {
			v.re, v.err = regexp.Compile(`\A(?:` + pattern + `)\z`)
		}
		c, _ = patterns.LoadOrStore(pattern, v)
	}
	v := c.(compiled)
	if v.err != nil {
		return false, fmt.Errorf("cannot evaluate the regular expression %q", pattern)
	}
	return v.re.MatchString(value), nil
}

func ruleMatches(r model.ContentRule, group, module string) (bool, error) {
	switch r.Match {
	case model.MatchRegex:
		ok, err := fullMatch(r.Group, group)
		if err != nil || !ok || r.Artifact == "" {
			return ok, err
		}
		return fullMatch(r.Artifact, module)
	case "", model.MatchSubgroups:
		ok := group == r.Group || r.Match == model.MatchSubgroups && strings.HasPrefix(group, r.Group+".")
		return ok && (r.Artifact == "" || r.Artifact == module), nil
	}
	return false, fmt.Errorf("unknown match kind %q", r.Match)
}

func anyRule(rules []model.ContentRule, group, module string) (bool, error) {
	for _, r := range rules {
		if ok, err := ruleMatches(r, group, module); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// admits reports whether the build looks group:module up in a repository with
// content filter c.
func admits(c *model.RepositoryContent, group, module string) (bool, error) {
	if c == nil {
		return true, nil
	}
	if len(c.Include) > 0 {
		if ok, err := anyRule(c.Include, group, module); err != nil || !ok {
			return false, err
		}
	}
	excluded, err := anyRule(c.Exclude, group, module)
	return !excluded, err
}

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
		if strings.HasSuffix(v, "-SNAPSHOT") == c.SnapshotsOnly {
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
