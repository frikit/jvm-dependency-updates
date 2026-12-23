package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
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

// Matches reports whether the rule matches group:module. A regular
// expression that cannot be evaluated, or an unknown Match, is an error.
func (r ContentRule) Matches(group, module string) (bool, error) {
	switch r.Match {
	case MatchRegex:
		ok, err := fullMatch(r.Group, group)
		if err != nil || !ok || r.Artifact == "" {
			return ok, err
		}
		return fullMatch(r.Artifact, module)
	case "", MatchSubgroups:
		ok := group == r.Group || r.Match == MatchSubgroups && strings.HasPrefix(group, r.Group+".")
		return ok && (r.Artifact == "" || r.Artifact == module), nil
	}
	return false, fmt.Errorf("unknown match kind %q", r.Match)
}

func anyRule(rules []ContentRule, group, module string) (bool, error) {
	for _, r := range rules {
		if ok, err := r.Matches(group, module); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// Undecided reports whether the filter c depends, for group:module, on
// what the model does not express: a version rule of the module, or the
// configurations or attributes of the lookup (Limits). A nil filter
// decides every module.
func (c *RepositoryContent) Undecided(group, module string) (bool, error) {
	if c == nil {
		return false, nil
	}
	if len(c.Limits) > 0 {
		return true, nil
	}
	return anyRule(c.Versioned, group, module)
}

// Admits reports whether the build looks group:module up in a repository
// with content filter c; a nil filter admits every module.
func (c *RepositoryContent) Admits(group, module string) (bool, error) {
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

// ServesVersion reports whether a repository with content filter c gives
// the build version: a releases-only repository no -SNAPSHOT version, a
// snapshots-only one only -SNAPSHOT versions. A nil filter, or one that is
// both or neither, serves every version.
func (c *RepositoryContent) ServesVersion(version string) bool {
	if c == nil || c.ReleasesOnly == c.SnapshotsOnly {
		return true
	}
	return strings.HasSuffix(version, "-SNAPSHOT") == c.SnapshotsOnly
}
