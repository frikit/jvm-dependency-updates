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
	out := IvySettings{Repositories: s.repos, Credentials: s.credentials, Warnings: s.warnings}
	if chain == "" {
		return out, nil
	}
	repos, ok := s.follow(chain)
	out.Repositories = repos
	if !ok {
		why := fmt.Sprintf("%s has no resolver named %s, which Groovy's Grape needs: it fails to grab", file, chain)
		out.Warnings = append(out.Warnings, why)
		out.Incomplete = why
	}
	if s.routed && out.Incomplete == "" {
		out.Incomplete = file + " sends some modules to resolvers of their own (<modules>), which jvmup does not follow"
	}
	return out, nil
}
