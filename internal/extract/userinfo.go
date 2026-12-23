package extract

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// MoveUserinfo takes the user information (user:password@) out of the
// repository URLs of p, so that the model never carries it: jvmup export
// prints p, and every exporter's model and every model check --model reads
// goes through here. The user and password, as written, move to p.Build,
// which is never encoded, as a credential for that repository alone
// (model.Credential.FromURL); the lookups send them as the build tool sends
// a URL's user information: percent-decoded, as written or not at all.
// Credential parameters of a URL's query (?access_token=..., see
// redact.QueryCredential) leave the model's URL the same way; the query as
// written goes with them (model.Credential.Query), for the lookups to send
// where the tool does.
//
// A repository whose URL redact.Repository refuses (a password with an
// unencoded /, ? or # may have given its host) is left out with a warning,
// and its module's dependencies that no other repository has are
// unchecked rather than missing: RepositoriesIncomplete says why, or
// PluginRepositoriesIncomplete for a plugin repository, which also keeps,
// when none is left, that the module's plugins do not resolve from its
// library repositories. Each repository keeps whether its own URL had
// credentials (model.Repository's URLUserinfo, and QueryCredentials, which
// the model keeps): a declaration of it without them gets none. Two
// repositories with the same ID and URL but different user information
// cannot be told apart once it is gone: neither gets it, with a warning. A
// model read back has no credentials (Project.Build is not encoded): a
// repository whose URL had credential parameters makes what it alone would
// have unchecked. A reason MoveUserinfo gives RepositoriesIncomplete is
// marked as the library repositories' alone. Repository IDs, warnings,
// errors and reasons lose the user information of URLs they quote.
// QueryReasons drops the reasons of repositories with other credentials.
func MoveUserinfo(p *model.Project) {
	type key struct{ id, url string }
	type userPass struct{ user, pass, query string }
	found := map[key]userPass{}
	var order []key
	conflict := map[key]bool{}
	var warnings []string
	// move returns repos without user information and without the ones
	// refused, and why those were.
	move := func(repos []model.Repository) (out []model.Repository, refused []*redact.RefusedError) {
		for _, r := range repos {
			if redact.URLHasUserinfo(r.ID) || queryCredentials(r.ID) {
				_, user, pass, _ := redact.SplitUserinfo(strings.TrimSpace(r.ID))
				_, query, _ := splitQueryCredentials(r.ID)
				redact.Credential(model.Credential{FromURL: "the ID", Username: user, Password: pass, Query: query})
				r.ID = redact.URL(r.ID)
			}
			bare, user, pass, ok, err := splitRepositoryURL(r.URL)
			if err != nil {
				warnings = append(warnings, err.Error())
				var re *redact.RefusedError
				errors.As(err, &re)
				refused = append(refused, re)
				continue
			}
			query := ""
			var names []string
			if bare, query, names = splitQueryCredentials(bare); query != "" || ok {
				// Masked wherever they appear in output, whatever becomes
				// of them here.
				redact.Credential(model.Credential{FromURL: bare, Username: user, Password: pass, Query: query})
				// The declaration keeps that it had credentials: one of the
				// same repository without them is another lookup, which
				// gets none, as in the build.
				r.URL, r.URLUserinfo, r.QueryCredentials = bare, ok, strings.Join(names, ",")
				k := key{r.ID, strings.TrimRight(bare, "/")}
				switch old, seen := found[k]; {
				case !seen:
					found[k] = userPass{user, pass, query}
					order = append(order, k)
				case old != userPass{user, pass, query}:
					conflict[k] = true
				}
			}
			out = append(out, r)
		}
		return out, refused
	}
	for i := range p.Modules {
		m := &p.Modules[i]
		// A name may quote a URL, as an sbt project of a build at a git URL.
		m.Name = redact.Text(m.Name)
		var refused []*redact.RefusedError
		if m.Repositories, refused = move(m.Repositories); len(refused) > 0 {
			libraryReason(m, "jvmup did not search repository "+refused[0].URL+": "+refusedWhy(refused[:1]))
		}
		// Plugins resolve from the plugin repositories alone, when the build
		// declares any: the field keeps that, should none be left.
		if m.PluginRepositories, refused = move(m.PluginRepositories); len(refused) > 0 && m.PluginRepositoriesIncomplete == "" {
			m.PluginRepositoriesIncomplete = "jvmup did not search plugin repository " + refused[0].URL + ": " + refusedWhy(refused)
			if len(refused) > 1 {
				mixed := slices.ContainsFunc(refused, func(re *redact.RefusedError) bool { return re.Nested != refused[0].Nested })
				var urls []string
				for _, re := range refused {
					if mixed {
						// Each with its own reason.
						urls = append(urls, re.URL+" ("+refusedWhy([]*redact.RefusedError{re})+")")
					} else {
						urls = append(urls, re.URL)
					}
				}
				m.PluginRepositoriesIncomplete = "jvmup did not search plugin repositories " + strings.Join(urls, ", ")
				if !mixed {
					m.PluginRepositoriesIncomplete += ": " + refusedWhy(refused)
				}
			}
		}
	}
	// A credential bound to a repository's URL (model.Credential's
	// RepositoryURL) follows the model's URL, which loses its user
	// information and credential parameters here.
	if p.Build != nil {
		for i := range p.Build.Credentials {
			c := &p.Build.Credentials[i]
			if c.RepositoryURL == "" {
				continue
			}
			if bare, _, _, ok, err := splitRepositoryURL(c.RepositoryURL); err == nil {
				var query string
				c.RepositoryURL, query, _ = splitQueryCredentials(bare)
				// Another declaration of the repository without them is
				// another lookup.
				c.RepositoryURLCredentials = ok || query != ""
			}
		}
	}
	for _, k := range order {
		if conflict[k] {
			warnings = append(warnings, fmt.Sprintf("repository %s (%s) is declared with different user information or credentials in its URL in different places; jvmup sends none of them: give each repository an ID of its own", k.id, k.url))
			continue
		}
		c := found[k]
		if c.user == "" && c.pass == "" && c.query == "" {
			continue
		}
		if p.Build == nil {
			p.Build = &model.BuildConfig{}
		}
		p.Build.Credentials = append(p.Build.Credentials, model.Credential{
			RepositoryID: k.id, Username: c.user, Password: c.pass, FromURL: k.url, Query: c.query, Source: "the repository URL"})
	}
	// The build's credentials, from the exporter too, are masked in all
	// output, from here on: the reasons, warnings and errors below too.
	if p.Build != nil {
		for _, c := range p.Build.Credentials {
			redact.Credential(c)
		}
	}
	// A repository whose URL had credential parameters, in a model read
	// back without them (Project.Build is not part of it), is searched
	// without them.
	for i := range p.Modules {
		m := &p.Modules[i]
		moduleQueryReasons(p, m, nil)
		m.RepositoriesIncomplete = redact.Text(m.RepositoriesIncomplete)
		m.PluginRepositoriesIncomplete = redact.Text(m.PluginRepositoriesIncomplete)
		for j := range m.Dependencies {
			m.Dependencies[j].UncheckedReason = redact.Text(m.Dependencies[j].UncheckedReason)
		}
		for j := range m.CrossBuilds {
			for k := range m.CrossBuilds[j].Dependencies {
				d := &m.CrossBuilds[j].Dependencies[k]
				d.UncheckedReason = redact.Text(d.UncheckedReason)
			}
		}
	}
	for i, w := range p.Warnings {
		p.Warnings[i] = redact.Text(w)
	}
	for i, e := range p.Errors {
		p.Errors[i] = redact.Text(e)
	}
	for _, w := range warnings {
		if !slices.Contains(p.Warnings, w) {
			p.Warnings = append(p.Warnings, w)
		}
	}
}

// refusedWhy says why the repositories of refused, all refused for the
// same reason, were left out.
func refusedWhy(refused []*redact.RefusedError) string {
	nested := !slices.ContainsFunc(refused, func(re *redact.RefusedError) bool { return !re.Nested })
	switch {
	case nested && len(refused) == 1:
		return "a URL in its path or query has user information"
	case nested:
		return "URLs in their paths or queries have user information"
	case len(refused) == 1:
		return "a password in its URL may have changed its host"
	}
	return "a password in their URLs may have changed their hosts"
}

// libraryReason gives module m the reason why, for its library
// repositories alone, unless it has one: a model with a reason that does
// not say so is read as one from jvmup 0.10.10 to 0.12.1, whose reason may
// be a plugin repository's.
func libraryReason(m *model.Module, why string) {
	if m.RepositoriesIncomplete == "" {
		m.RepositoriesIncomplete, m.RepositoriesIncompleteLibrariesOnly = why, true
	}
}

// withoutCredentials is why repository r of p is searched without the
// credential parameters of its URL, which p no longer holds, or "": also
// when sends reports other credentials for it.
func withoutCredentials(p *model.Project, r model.Repository, sends func(model.Repository) bool) string {
	if r.QueryCredentials == "" {
		return ""
	}
	if p.Build != nil && slices.ContainsFunc(p.Build.Credentials, func(c model.Credential) bool {
		return c.Query != "" && c.RepositoryID == r.ID && strings.TrimRight(c.FromURL, "/") == strings.TrimRight(strings.TrimSpace(r.URL), "/")
	}) {
		return ""
	}
	if sends != nil && sends(r) {
		return ""
	}
	return queryReason(r)
}

// queryReason is withoutCredentials' reason for repository r.
func queryReason(r model.Repository) string {
	return "jvmup searched repository " + r.ID + " without the credential parameters of its URL (" + r.QueryCredentials +
		"), which a saved model does not keep: check the build itself"
}

// QueryReasons revises the reasons of the modules of p, which MoveUserinfo
// read, once the lookups exist, which need the credentials MoveUserinfo
// adds to p.Build: a repository whose URL had credential parameters, for
// which sends reports credentials from another source, such as
// JVMUP_REPO_<ID>_*, makes nothing unchecked, and a reason saved for it
// goes: those may let the lookup succeed, so what it lacks is missing, as
// for any other repository.
func QueryReasons(p *model.Project, sends func(model.Repository) bool) {
	for i := range p.Modules {
		m := &p.Modules[i]
		moduleQueryReasons(p, m, sends)
		m.RepositoriesIncomplete = redact.Text(m.RepositoriesIncomplete)
		m.PluginRepositoriesIncomplete = redact.Text(m.PluginRepositoriesIncomplete)
	}
}

// moduleQueryReasons gives module m of p the reason of its first library
// repository and of its first plugin repository searched without the
// credential parameters of its URL (withoutCredentials), unless it has one;
// a reason saved for one with other credentials goes (dropQueryReasons).
func moduleQueryReasons(p *model.Project, m *model.Module, sends func(model.Repository) bool) {
	dropQueryReasons(m, sends)
	for _, r := range m.Repositories {
		if why := withoutCredentials(p, r, sends); why != "" {
			libraryReason(m, why)
			break
		}
	}
	for _, r := range m.PluginRepositories {
		if why := withoutCredentials(p, r, sends); why != "" && m.PluginRepositoriesIncomplete == "" {
			m.PluginRepositoriesIncomplete = why
			break
		}
	}
}

// dropQueryReasons takes out of module m a reason a saved model kept for
// one of its repositories whose URL lost its credential parameters, when
// sends reports other credentials for it: they may let the lookup succeed.
func dropQueryReasons(m *model.Module, sends func(model.Repository) bool) {
	if sends == nil {
		return
	}
	saved := func(reason string, repos []model.Repository) bool {
		return reason != "" && slices.ContainsFunc(repos, func(r model.Repository) bool {
			return r.QueryCredentials != "" && redact.Text(queryReason(r)) == reason && sends(r)
		})
	}
	if saved(m.RepositoriesIncomplete, m.Repositories) {
		m.RepositoriesIncomplete, m.RepositoriesIncompleteLibrariesOnly = "", false
	}
	if saved(m.PluginRepositoriesIncomplete, m.PluginRepositories) {
		m.PluginRepositoriesIncomplete = ""
	}
}

// splitRepositoryURL splits the repository URL raw into the URL without
// user information and the user and password written into it, as written.
// ok is false when it has none, as net/url reads it: an @ in a path is not
// user information. err is a *redact.RefusedError for a URL whose host a
// password may have given; the repository must be left out.
func splitRepositoryURL(raw string) (bare, user, pass string, ok bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "@") {
		return raw, "", "", false, nil
	}
	if _, err := redact.Repository(trimmed); redact.Refused(err) {
		return "", "", "", false, err
	}
	if u, err := url.Parse(trimmed); err != nil || u.User == nil {
		return raw, "", "", false, nil
	}
	bare, user, pass, ok = redact.SplitUserinfo(trimmed)
	return bare, user, pass, ok, nil
}

// splitQueryCredentials takes the credential parameters (redact.
// QueryCredential, and those whose value is a URL with credentials,
// redact.NestedCredentials) out of the query of the repository URL raw: it returns
// raw without them, its other parameters kept in their order, and the
// query as written, or raw and "" when it has none; names are the names of
// the credential parameters, decoded.
func splitQueryCredentials(raw string) (bare, query string, names []string) {
	trimmed := strings.TrimSpace(raw)
	head, rest, ok := strings.Cut(trimmed, "?")
	if !ok || strings.Contains(head, "#") {
		return raw, "", nil
	}
	q, fragment, hasFragment := strings.Cut(rest, "#")
	var kept []string
	for _, p := range strings.Split(q, "&") {
		name, v, _ := strings.Cut(p, "=")
		// A URL with credentials as the value is one too.
		if redact.CredentialParam(name) || redact.NestedCredentials(v) {
			n, err := url.QueryUnescape(name)
			if err != nil {
				n = name
			}
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
			continue
		}
		kept = append(kept, p)
	}
	if len(names) == 0 {
		return raw, "", nil
	}
	bare = head
	if k := strings.Join(kept, "&"); k != "" {
		bare += "?" + k
	}
	if hasFragment {
		bare += "#" + fragment
	}
	return bare, q, names
}

// queryCredentials reports whether s, a repository ID that may be a URL,
// has credential parameters in its query.
func queryCredentials(s string) bool {
	_, q, _ := splitQueryCredentials(strings.TrimSpace(s))
	return q != ""
}

// WithUserinfo returns the URL bare, which has no user information, with
// the user information of the URL raw put back, as written; bare when raw
// has none.
func WithUserinfo(bare, raw string) string {
	_, user, pass, ok := redact.SplitUserinfo(strings.TrimSpace(raw))
	i := strings.Index(bare, "://")
	if !ok || i < 0 {
		return bare
	}
	info := user
	if pass != "" {
		info += ":" + pass
	}
	return bare[:i+3] + info + "@" + bare[i+3:]
}
