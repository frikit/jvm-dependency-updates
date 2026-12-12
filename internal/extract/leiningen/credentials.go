package leiningen

import (
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/edn"
	"github.com/frikit/jvm-dependency-updates/internal/extract/clojure"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// repo is a repository as project.clj declares it: its settings map holds
// the :username and :password Leiningen resolves when it connects.
type repo struct {
	model.Repository
	settings edn.Value // the {:url ...} map; Nil for ["id" "url"]
	line     int
	mirror   bool
}

// mirror is one :mirrors entry. Leiningen sends requests for every
// repository whose ID it matches to the mirror instead.
type mirror struct {
	key    string
	re     *regexp.Regexp // nil when key is a repository ID
	repo   repo
	usable bool // false when the mirror URL cannot be looked up
}

func (m mirror) matches(id string) bool {
	if m.re != nil {
		return m.re.MatchString(id) // re-find: unanchored
	}
	return m.key == id
}

// merge adds repositories in order; one with an ID already in the list
// replaces it in place, as Leiningen's ordered repository map does.
func merge(repos, add []repo) []repo {
	for _, r := range add {
		if i := slices.IndexFunc(repos, func(have repo) bool { return have.ID == r.ID }); i >= 0 {
			repos[i] = r
		} else {
			repos = append(repos, r)
		}
	}
	return repos
}

func models(repos []repo) []model.Repository {
	var out []model.Repository
	for _, r := range repos {
		out = append(out, r.Repository)
	}
	return out
}

// readMirrors reads :mirrors {"central" {:name "corp" :url "https://..."}}.
// A key is a repository ID or a #"regex" literal.
func (p *parser) readMirrors(v edn.Value) {
	if v.Kind != edn.Map {
		p.warnf(v.Line, ":mirrors is not a literal map; not applied")
		return
	}
	for i := 0; i+1 < len(v.Items); i += 2 {
		k, spec := v.Items[i], v.Items[i+1]
		m := mirror{key: k.Str}
		switch k.Kind {
		case edn.String:
		case edn.Regex:
			re, err := regexp.Compile(k.Str)
			if err != nil {
				p.warnf(k.Line, "mirror pattern %s uses Java regex syntax Go cannot read; not applied", k)
				continue
			}
			m.re = re
		default:
			p.warnf(k.Line, "mirror key is not a repository ID string or a regex; not applied")
			continue
		}
		raw, _ := spec.Get("url")
		if raw.Kind != edn.String {
			p.warnf(k.Line, "mirror %s has no literal :url; not applied", k)
			continue
		}
		id := m.key
		if name, ok := spec.Get("name"); ok && name.Kind == edn.String {
			id = name.Str
		}
		// A mirror jvmup cannot look up still takes the place of the
		// repositories it matches: they are not searched instead.
		if r, err := clojure.AddRepository(nil, id, raw.Str); err != nil {
			p.warnf(raw.Line, "mirror %s: %v; the repositories it mirrors are not searched", k, err)
		} else {
			m.repo, m.usable = repo{Repository: r[0], settings: spec, line: k.Line, mirror: true}, true
		}
		p.mirrors = append(p.mirrors, m)
	}
}

// mirror replaces each repository a mirror matches (the first, in source
// order) by that mirror, once.
func (p *parser) mirror(repos []repo) []repo {
	if len(p.mirrors) == 0 {
		return repos
	}
	var out []repo
	for _, r := range repos {
		if i := slices.IndexFunc(p.mirrors, func(m mirror) bool { return m.matches(r.ID) }); i >= 0 {
			if !p.mirrors[i].usable {
				continue
			}
			r = p.mirrors[i].repo
		}
		if !slices.ContainsFunc(out, func(have repo) bool { return have.ID == r.ID }) {
			out = append(out, r)
		}
	}
	return out
}

// credentials resolves the :username and :password of each repository
// that is searched, as Leiningen's resolve-credentials does, except that
// :gpg (~/.lein/credentials.clj.gpg) is not decrypted.
func (p *parser) credentials(repos []repo) []model.Credential {
	var out []model.Credential
	seen := map[string]bool{}
	for _, r := range repos {
		if r.settings.Kind != edn.Map || seen[r.ID+" "+r.URL] {
			continue
		}
		seen[r.ID+" "+r.URL] = true
		if c, ok := p.credential(r); ok {
			out = append(out, c)
		}
	}
	return out
}

func (p *parser) credential(r repo) (model.Credential, bool) {
	what := "repository " + r.ID
	if r.mirror {
		what = "mirror " + r.ID
	}
	creds, _ := r.settings.Get("creds")
	gpg := creds.Kind == edn.Keyword && creds.Str == "gpg"
	var hows []string
	values := map[string]string{}
	for _, key := range []string{"username", "password"} {
		v, given := r.settings.Get(key)
		if v.Kind == edn.Nil {
			given = false
		}
		value, how, ok, why := lookup(key, v)
		if !ok && gpg {
			// :creds :gpg fills in what the map does not resolve.
			why = append(why, ":creds :gpg (~/.lein/credentials.clj.gpg is not read)")
			given = true
		}
		switch {
		case ok:
			values[key] = value
			if how != "" {
				hows = append(hows, ":"+key+" "+how)
			}
		case given:
			p.warnf(r.line, "%s: no credentials sent: :%s not resolved: %s", what, key, strings.Join(why, "; "))
			return model.Credential{}, false
		case key == "username":
			return model.Credential{}, false
		}
	}
	if values["username"] == "" {
		return model.Credential{}, false // jvmup sends no empty username
	}
	u, _ := url.Parse(r.URL) // AddRepository has parsed it
	source := "project.clj " + what
	if len(hows) > 0 {
		source += " (" + strings.Join(hows, ", ") + ")"
	}
	return model.Credential{RepositoryID: r.ID, Host: strings.ToLower(u.Host), Username: values["username"], Password: values["password"], Source: source}, true
}

// lookup resolves one :username or :password value: a string; :env, the
// variable LEIN_<KEY>; :env/name, the variable NAME; or a vector of these,
// the first that resolves. how names the keyword used, never the value; why
// says what did not resolve.
func lookup(key string, v edn.Value) (value, how string, ok bool, why []string) {
	switch {
	case v.Kind == edn.Nil:
		return "", "", false, nil
	case v.Kind == edn.String:
		return v.Str, "", true, nil
	case v.Kind == edn.Keyword && (v.Str == "env" || strings.HasPrefix(v.Str, "env/")):
		name := "LEIN_" + strings.ToUpper(key)
		if v.Str != "env" {
			name = strings.ToUpper(strings.TrimPrefix(v.Str, "env/"))
		}
		if value, ok := os.LookupEnv(name); ok {
			return value, v.String(), true, nil
		}
		return "", "", false, []string{"environment variable " + name + " is not set"}
	case v.Kind == edn.Keyword && v.Str == "gpg":
		return "", "", false, []string{":gpg (~/.lein/credentials.clj.gpg is not read)"}
	case v.Kind == edn.Vector:
		for _, item := range v.Items {
			value, how, ok, more := lookup(key, item)
			if ok {
				return value, how, true, nil
			}
			why = append(why, more...)
		}
		if len(why) == 0 {
			why = []string{"the vector is empty"}
		}
		return "", "", false, why
	}
	return "", "", false, []string{"not a string, :env or :gpg"}
}
