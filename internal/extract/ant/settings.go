package ant

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// IvySettings is what an Ivy settings file gives the lookups: the
// Maven-layout repositories of its resolvers, its <credentials> (model.
// Credential's Ivy) and warnings about what jvmup cannot read.
type IvySettings struct {
	Repositories []model.Repository
	Credentials  []model.Credential
	Warnings     []string
	// Incomplete says why the tool may also ask repositories that
	// Repositories leaves out (model.Module's RepositoriesIncomplete).
	Incomplete string
	routes     []moduleRoute
	unread     string
}

// Route returns the resolver that the settings' <modules> send
// group:artifact:version to, the first rule that matches in the order
// Ivy's IvySettings.getResolverName takes them (moduleRoute.rank), or ""
// when that is chain itself or there is none. unknown says why the module
// may go to another resolver all the same: a rule that uses a property
// that is not defined, or settings jvmup could not read all of.
func (s IvySettings) Route(group, artifact, version, chain string) (resolver, unknown string) {
	// Ivy also reads Java's system properties: a rule with a property
	// jvmup does not know may match any module, in any order.
	for _, r := range s.routes {
		if r.unresolved != "" {
			return r.resolver, "a <modules> rule uses " + r.unresolved
		}
	}
	// Rules jvmup could not read may come before any it read.
	if s.unread != "" {
		return "", "the settings include " + s.unread + ", which jvmup could not read"
	}
	// The first rule that matches decides, also when it names chain.
	for pass := range 3 {
		for _, r := range s.routes {
			if r.rank(group, artifact) == pass && r.matches(group, artifact, version) {
				if r.resolver == chain {
					return "", ""
				}
				return r.resolver, ""
			}
		}
	}
	return "", ""
}

// ReadIvySettings reads the Ivy settings file as Ivy loads it (Groovy's
// Grape reads grapeConfig.xml so): Ivy's variables ivy.settings.dir and
// ivy.settings.file are defined, then vars (such as user.home), then the
// file's own properties. skipCredentials leaves <credentials> unread.
// With chain set, the repositories are those of the resolver of that name,
// as Ivy asks them (Grape asks only downloadGrapes, observed with Groovy
// 6.0.1); without, every Maven-layout resolver of the file.
func ReadIvySettings(file string, vars map[string]string, skipCredentials bool, chain string) (IvySettings, error) {
	p := &props{}
	p.define("ivy.settings.dir", filepath.Dir(file))
	p.define("ivy.settings.file", file)
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		p.define(k, vars[k])
	}
	s := &ivySettings{props: p, visited: map[string]bool{}, skipCredentials: skipCredentials}
	if err := s.read(file); err != nil {
		return IvySettings{}, err
	}
	out := IvySettings{Repositories: s.repos, Credentials: s.credentials, Warnings: s.warnings, routes: s.routes, unread: s.unread}
	if chain == "" {
		return out, nil
	}
	repos, ok, incomplete := s.follow(chain)
	out.Repositories = repos
	if !ok {
		why := fmt.Sprintf("%s has no resolver named %s, which Groovy's Grape needs: it fails to grab", file, chain)
		out.Warnings = append(out.Warnings, why)
		out.Incomplete = why
	} else if incomplete != "" {
		out.Incomplete = file + ": " + incomplete
	}
	return out, nil
}
