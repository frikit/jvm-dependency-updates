package mill

import (
	"fmt"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// resolvedModule is what jvmup's plugin read for one module: the
// repositories it resolves with, in Mill's order, and the credentials Mill
// sends to each. When exact is false the list may differ from Mill's in
// its default repositories, so the module keeps its repositories task;
// its credentials hold either way.
type resolvedModule struct {
	exact bool
	repos []model.Repository
	creds []repoCredential
}

// ivyDefaultPattern is coursier's default Ivy layout (sbt's
// ivyStylePatterns), the only Ivy layout jvmup reads.
const ivyDefaultPattern = "[organisation]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)[revision]/[type]s/[artifact](-[classifier]).[ext]"

// resolvedModules maps the plugin's output to jvmup's module names, with
// warnings for what is not searched. Modules whose repositoriesTask failed
// are left out.
func resolvedModules(out *pluginOutput) (map[string]resolvedModule, []string) {
	res := map[string]resolvedModule{}
	var warnings, inexact []string
	warn := func(w string) {
		if !slices.Contains(warnings, w) {
			warnings = append(warnings, w)
		}
	}
	for _, m := range out.Modules {
		name := m.Name
		if name == "" {
			name = rootModule
		}
		if m.Error != "" {
			warn(fmt.Sprintf("could not evaluate repositoriesTask of Mill module %s, so its repositories task is used: %s", name, redact.Text(m.Error)))
			continue
		}
		r := resolvedModule{exact: m.Exact}
		for _, pr := range m.Repositories {
			repo, w, ok := modelRepository(pr)
			if w != "" {
				warn(w)
			}
			if !ok {
				continue
			}
			if !slices.ContainsFunc(r.repos, func(o model.Repository) bool { return o.URL == repo.URL && o.Layout == repo.Layout }) {
				r.repos = append(r.repos, repo)
			}
			if u, err := redact.Repository(repo.URL); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
				r.creds = append(r.creds, repoCredential{id: repo.ID, cred: credential(pr.Auth, repo.ID, u.Host, name)})
			}
		}
		if !m.Exact {
			inexact = append(inexact, name)
		}
		res[name] = r
	}
	if len(inexact) > 0 {
		reason := "their repositoriesTask changes coursier's default repositories"
		if out.DefaultsError != "" {
			reason = "this Mill's coursier cannot tell its default repositories apart from jvmup's; setting COURSIER_REPOSITORIES avoids this"
		}
		warn(fmt.Sprintf("could not read exactly the repositories of Mill modules %s (%s), so their repositories task is used: repositories added in repositoriesTask are not searched", strings.Join(inexact, ", "), reason))
	}
	return res, warnings
}

// modelRepository maps one repository of the plugin to the model, named as
// the repositories task's are (Maven Central as central, the others by
// host). ok is false for a repository jvmup does not search: a local Ivy
// repository such as ivy2Local (as for sbt and scala-cli), an Ivy layout
// other than coursier's default, or another kind of repository; w says why
// when the user should know.
func modelRepository(r pluginRepo) (repo model.Repository, w string, ok bool) {
	switch r.Type {
	case "maven":
		u, err := redact.Repository(r.Root)
		switch {
		case redact.Refused(err):
			return repo, err.Error(), false
		case err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
			if strings.TrimSuffix(u.String(), "/") == strings.TrimSuffix(model.MavenCentral.URL, "/") {
				return model.MavenCentral, "", true
			}
			return model.Repository{ID: extract.HostID(u), URL: u.String()}, "", true
		}
		return model.Repository{ID: repoID(r.Root), URL: redact.URL(r.Root)}, "", true
	case "ivy":
		root, layout := strings.CutSuffix(r.Pattern, ivyDefaultPattern)
		if r.MetadataPattern != "" && r.MetadataPattern != r.Pattern {
			layout = false
		}
		u, err := redact.Repository(root)
		switch {
		case redact.Refused(err):
			return repo, err.Error(), false
		case err == nil && u.Scheme == "file":
			return repo, "", false
		case !layout:
			return repo, "the Mill Ivy repository " + redact.URL(r.Pattern) + " has a layout jvmup does not read; it is not searched", false
		case err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
			return model.Repository{ID: extract.HostID(u), URL: u.String(), Layout: "ivy"}, "", true
		}
		return repo, "the Mill Ivy repository " + redact.URL(root) + " is not searched", false
	}
	return repo, "a Mill module resolves from a repository of type " + r.Class + ", which jvmup does not search", false
}

// credential is the credentials coursier's Authentication sends to the
// repository with ID id on host, or nil for none. Coursier also keeps the
// user information of a repository URL there.
func credential(a *pluginAuth, id, host, module string) *model.Credential {
	if a == nil || a.User == "" && len(a.Headers) == 0 {
		return nil
	}
	c := &model.Credential{RepositoryID: id, Host: strings.ToLower(host), Username: a.User, Password: a.Password,
		Source: "the credentials of the repository in the repositoriesTask of Mill module " + module}
	for _, h := range a.Headers {
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers[h[0]] = h[1]
	}
	return c
}
