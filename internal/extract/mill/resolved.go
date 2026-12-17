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
// its credentials hold either way. skipped names the repositories of the
// list that jvmup does not search.
type resolvedModule struct {
	exact   bool
	repos   []model.Repository
	creds   []repoCredential
	skipped []string
}

// incomplete is the module's model.Module.RepositoriesIncomplete for the
// repositories it resolves from that jvmup does not search, or "".
func (r resolvedModule) incomplete() string {
	if len(r.skipped) == 0 {
		return ""
	}
	return "the module also resolves from " + strings.Join(r.skipped, ", ") + ", which jvmup does not search"
}

// Markers the plugin puts in an Ivy repository's listing folder for the
// organisation ([organisation], or [orgPath] with dots as slashes) and the
// module.
const (
	markOrg     = "\x01o"
	markOrgPath = "\x01p"
	markModule  = "\x01m"
)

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
	// Repositories jvmup does not search, with the modules that use them,
	// for one warning each.
	var skipped []string
	usedBy := map[string][]string{}
	for _, m := range out.Modules {
		name := m.Name
		if name == "" {
			name = rootModule
		}
		if m.Error != "" {
			warn(fmt.Sprintf("could not evaluate repositoriesTask of Mill module %s, so its repositories task is used: %s", name, redact.Text(m.Error)))
			continue
		}
		r := readModule(m, name, func(w string) {
			if !slices.Contains(skipped, w) {
				skipped = append(skipped, w)
			}
			if !slices.Contains(usedBy[w], name) {
				usedBy[w] = append(usedBy[w], name)
			}
		})
		if !m.Exact {
			inexact = append(inexact, name)
		}
		res[name] = r
	}
	for _, w := range skipped {
		warn(fmt.Sprintf("%s (Mill %s %s); dependencies found only there are unchecked", w, plural(len(usedBy[w]), "module", "modules"), strings.Join(usedBy[w], ", ")))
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

// readModule maps the repositories of one module the plugin reported,
// calling skip with a warning for each it does not search.
func readModule(m pluginModule, name string, skip func(string)) resolvedModule {
	r := resolvedModule{exact: m.Exact}
	for _, pr := range m.Repositories {
		repo, label, w, ok := modelRepository(pr)
		if w != "" {
			skip(w)
		}
		if label != "" && !slices.Contains(r.skipped, label) {
			r.skipped = append(r.skipped, label)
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
	return r
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// modelRepository maps one repository of the plugin to the model, named as
// the repositories task's are (Maven Central as central, the others by
// host). ok is false for a repository jvmup does not search: a local Ivy
// repository such as ivy2Local (as for sbt and scala-cli), silently; an Ivy
// repository whose revisions jvmup cannot list, a URL scheme it cannot
// fetch, or another kind of repository, with a label that names it and a
// warning w that says why.
func modelRepository(r pluginRepo) (repo model.Repository, label, w string, ok bool) {
	switch r.Type {
	case "maven":
		u, err := redact.Repository(r.Root)
		switch {
		case redact.Refused(err):
			return repo, redact.URL(r.Root), err.Error(), false
		case err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
			if strings.TrimSuffix(u.String(), "/") == strings.TrimSuffix(model.MavenCentral.URL, "/") {
				return model.MavenCentral, "", "", true
			}
			return model.Repository{ID: extract.HostID(u), URL: redact.RepositoryURL(r.Root, u)}, "", "", true
		case err == nil && u.Scheme == "file":
			return model.Repository{ID: repoID(r.Root), URL: redact.URL(r.Root)}, "", "", true
		}
		// s3://, gs:// and the like: coursier fetches them with a handler of
		// the build's, jvmup cannot.
		label = redact.URL(r.Root)
		return repo, label, "the Mill repository " + label + " uses a URL scheme jvmup cannot fetch; it is not searched", false
	case "ivy":
		return ivyRepository(r)
	}
	label = "a repository of type " + r.Class
	return repo, label, "Mill resolves from " + label + ", which jvmup does not search", false
}

// ivyRepository maps an Ivy repository by the folder coursier lists for a
// module's revisions (the plugin's listing): root/[organisation]/[module]/
// is jvmup's Ivy layout, whatever follows [revision];
// root/[orgPath]/[module]/ is its Ivy layout with Maven folders
// (model.LayoutIvyOrgPath), which jvmup lists without asking for
// maven-metadata.xml or POMs. Local ones are left out, as ivy2Local is.
func ivyRepository(r pluginRepo) (repo model.Repository, label, w string, ok bool) {
	label = redact.URL(r.Pattern)
	root, layout := "", ""
	switch {
	case strings.HasSuffix(r.Listing, "/"+markOrg+"/"+markModule+"/"):
		root, layout = strings.TrimSuffix(r.Listing, markOrg+"/"+markModule+"/"), model.LayoutIvy
	case strings.HasSuffix(r.Listing, "/"+markOrgPath+"/"+markModule+"/"):
		root, layout = strings.TrimSuffix(r.Listing, markOrgPath+"/"+markModule+"/"), model.LayoutIvyOrgPath
	}
	if strings.Contains(root, "\x01") {
		root = ""
	}
	switch {
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Pattern)), "file:"):
		return repo, "", "", false
	case r.Listing == "":
		return repo, label, "the Mill Ivy repository " + label + " has no folder of revisions coursier can list ([revision] is not a whole folder name of its metadata pattern); it is not searched", false
	case root == "":
		return repo, label, "the Mill Ivy repository " + label + " has a layout jvmup does not read (it reads [organisation]/[module]/[revision] and [orgPath]/[module]/[revision]); it is not searched", false
	}
	u, err := redact.Repository(root)
	switch {
	case redact.Refused(err):
		return repo, label, err.Error(), false
	case err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
		return model.Repository{ID: extract.HostID(u), URL: redact.RepositoryURL(root, u), Layout: layout}, "", "", true
	}
	return repo, label, "the Mill Ivy repository " + label + " uses a URL scheme jvmup cannot fetch; it is not searched", false
}

// credential is the credentials coursier's Authentication sends to the
// repository with ID id on host, or nil for none. Coursier also keeps the
// user information of a repository URL there. A realm or optional holds
// them back until the repository asks, and a redirect drops them unless
// passOnRedirect allows it, as coursier's CacheUrl does.
func credential(a *pluginAuth, id, host, module string) *model.Credential {
	if a == nil || a.User == "" && len(a.Headers) == 0 {
		return nil
	}
	c := &model.Credential{RepositoryID: id, Host: strings.ToLower(host), Username: a.User, Password: a.Password,
		Realm: a.Realm, Optional: a.Optional,
		CoursierRedirects: true, PassOnRedirect: a.PassOnRedirect, HTTPSOnly: a.HTTPSOnly,
		Source: "the credentials of the repository in the repositoriesTask of Mill module " + module}
	for _, h := range a.Headers {
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		c.Headers[h[0]] = h[1]
	}
	return c
}
