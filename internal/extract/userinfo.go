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
//
// A repository whose URL redact.Repository refuses (a password with an
// unencoded /, ? or # may have given its host) is left out with a warning,
// and its module's dependencies that no other repository has are
// unchecked rather than missing: RepositoriesIncomplete says why, or
// PluginRepositoriesIncomplete for a plugin repository, which also keeps,
// when none is left, that the module's plugins do not resolve from its
// library repositories. Two repositories with the same ID and URL
// but different user information cannot be told apart once it is gone:
// neither gets it, with a warning. Repository IDs, warnings, errors and
// reasons lose the user information of URLs they quote.
func MoveUserinfo(p *model.Project) {
	type key struct{ id, url string }
	type userPass struct{ user, pass string }
	found := map[key]userPass{}
	var order []key
	conflict := map[key]bool{}
	var warnings []string
	// move returns repos without user information and without the ones
	// refused, and the redacted URLs of those.
	move := func(repos []model.Repository) (out []model.Repository, refused []string) {
		for _, r := range repos {
			if redact.URLHasUserinfo(r.ID) {
				r.ID = redact.URL(r.ID)
			}
			bare, user, pass, ok, err := splitRepositoryURL(r.URL)
			if err != nil {
				warnings = append(warnings, err.Error())
				var re *redact.RefusedError
				errors.As(err, &re)
				refused = append(refused, re.URL)
				continue
			}
			if ok {
				r.URL = bare
				k := key{r.ID, strings.TrimRight(bare, "/")}
				switch old, seen := found[k]; {
				case !seen:
					found[k] = userPass{user, pass}
					order = append(order, k)
				case old != userPass{user, pass}:
					conflict[k] = true
				}
			}
			out = append(out, r)
		}
		return out, refused
	}
	for i := range p.Modules {
		m := &p.Modules[i]
		var refused []string
		if m.Repositories, refused = move(m.Repositories); len(refused) > 0 && m.RepositoriesIncomplete == "" {
			m.RepositoriesIncomplete = "jvmup did not search repository " + refused[0] + ": a password in its URL may have changed its host"
		}
		// Plugins resolve from the plugin repositories alone, when the build
		// declares any: the field keeps that, should none be left.
		if m.PluginRepositories, refused = move(m.PluginRepositories); len(refused) > 0 && m.PluginRepositoriesIncomplete == "" {
			m.PluginRepositoriesIncomplete = "jvmup did not search plugin repository " + refused[0] + ": a password in its URL may have changed its host"
			if len(refused) > 1 {
				m.PluginRepositoriesIncomplete = "jvmup did not search plugin repositories " + strings.Join(refused, ", ") +
					": a password in their URLs may have changed their hosts"
			}
		}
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
	for _, k := range order {
		if conflict[k] {
			warnings = append(warnings, fmt.Sprintf("repository %s (%s) is declared with different user information in its URL in different places; jvmup sends none of it: give each repository an ID of its own", k.id, k.url))
			continue
		}
		c := found[k]
		if c.user == "" && c.pass == "" {
			continue
		}
		if p.Build == nil {
			p.Build = &model.BuildConfig{}
		}
		p.Build.Credentials = append(p.Build.Credentials, model.Credential{
			RepositoryID: k.id, Username: c.user, Password: c.pass, FromURL: k.url, Source: "the repository URL"})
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
