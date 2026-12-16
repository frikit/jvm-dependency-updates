package ant

import (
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
}

// ReadIvySettings reads the Ivy settings file as Ivy loads it (Groovy's
// Grape reads grapeConfig.xml so): Ivy's variables ivy.settings.dir and
// ivy.settings.file are defined, then vars (such as user.home), then the
// file's own properties. skipCredentials leaves <credentials> unread.
func ReadIvySettings(file string, vars map[string]string, skipCredentials bool) (IvySettings, error) {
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
	return IvySettings{Repositories: s.repos, Credentials: s.credentials, Warnings: s.warnings}, nil
}
