package ant

import (
	"errors"
	"os"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// props holds Ant and Ivy properties in definition order. Ant properties are
// immutable, so the first definition wins.
type props struct {
	sources []propSource
	// in and at are where the properties being defined come from: the
	// <target> that holds their <property> (nil outside targets) and its
	// place in that target's file.
	in *node
	at int64
}

type propSource struct {
	name, value string
	file        []byte // a whole .properties file when non-nil
	// target and at are where it was defined (props.in and props.at): a
	// property set in a target exists only once the target ran.
	target *node
	at     int64
}

func (p *props) define(name, value string) {
	p.sources = append(p.sources, propSource{name: name, value: value, target: p.in, at: p.at})
}

// ran returns the properties set once the targets in ran have run, in
// that order, and, of target in, those set before at: first those set
// outside targets, then those of each target in the order it ran, since
// the first that sets a property wins (#97).
func (p *props) ran(ran []*node, in *node, at int64) *props {
	q := &props{}
	add := func(keep func(propSource) bool) {
		for _, s := range p.sources {
			if keep(s) {
				q.sources = append(q.sources, s)
			}
		}
	}
	add(func(s propSource) bool { return s.target == nil })
	for _, t := range ran {
		add(func(s propSource) bool { return s.target == t })
	}
	if in != nil {
		add(func(s propSource) bool { return s.target == in && s.at < at })
	}
	return q
}

// replace changes the value of a property defined before, such as basedir.
func (p *props) replace(name, value string) {
	for i, s := range p.sources {
		if s.file == nil && s.name == name {
			p.sources[i].value = value
			return
		}
	}
	p.define(name, value)
}

// set defines a property as Ivy's settings do: with override, the new
// value wins over every earlier one; without, the first wins as in Ant.
func (p *props) set(name, value string, override bool) {
	if !override {
		p.define(name, value)
		return
	}
	p.sources = append([]propSource{{name: name, value: value}}, p.sources...)
}

// addFileOverride loads a properties file as Ivy's <properties> does:
// with override, its values win over earlier ones.
func (p *props) addFileOverride(path string, override bool) {
	n := len(p.sources)
	p.addFile(path)
	if override && len(p.sources) > n {
		p.sources = append(p.sources[n:], p.sources[:n]...)
	}
}

func (p *props) addFile(path string) {
	if data, err := os.ReadFile(path); err == nil {
		// Ant's <property file> and Ivy's <properties file> load it from an
		// InputStream: ISO-8859-1.
		p.sources = append(p.sources, propSource{file: []byte(javaprops.Latin1(data)), target: p.in, at: p.at})
	}
}

// lookup returns a property's value. Values lose their trailing white
// space unless exact is set: Ant keeps it, but in versions, URLs and paths
// it is a typo, while a password may end in a space.
func (p *props) lookup(name string, exact bool) (string, bool) {
	v, ok := p.lookupExact(name)
	if ok && !exact {
		v = strings.TrimRight(v, " \t\f")
	}
	return v, ok
}

func (p *props) lookupExact(name string) (string, bool) {
	for _, s := range p.sources {
		if s.file != nil {
			if v, _, ok := extract.PropertyExact(s.file, name); ok {
				return v, true
			}
		} else if s.name == name {
			return s.value, true
		}
	}
	return "", false
}

// expand replaces ${name} references. It returns the first reference it
// could not resolve, or "".
func (p *props) expand(s string) (string, string) {
	return p.expandDepth(s, 0, false)
}

// expandExact is expand with file values exactly as Ant reads them, for
// credentials.
func (p *props) expandExact(s string) (string, string) {
	return p.expandDepth(s, 0, true)
}

func (p *props) expandDepth(s string, depth int, exact bool) (string, string) {
	if !strings.Contains(s, "$") {
		return s, ""
	}
	var b strings.Builder
	unresolved := ""
	for i := 0; i < len(s); i++ {
		if s[i] != '$' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		if s[i+1] == '$' {
			b.WriteByte('$')
			i++
			continue
		}
		end := strings.IndexByte(s[i:], '}')
		if s[i+1] != '{' || end < 0 {
			b.WriteByte(s[i])
			continue
		}
		ref := s[i : i+end+1]
		name := ref[2 : len(ref)-1]
		v, ok := p.lookup(name, exact)
		if ok && depth < 10 {
			var inner string
			v, inner = p.expandDepth(v, depth+1, exact)
			if inner != "" && unresolved == "" {
				unresolved = inner
			}
		} else {
			v = ref
			if unresolved == "" {
				unresolved = ref
			}
		}
		b.WriteString(v)
		i += end
	}
	return b.String(), unresolved
}

var centralURLs = map[string]bool{
	"https://repo1.maven.org/maven2":       true,
	"http://repo1.maven.org/maven2":        true,
	"https://repo.maven.apache.org/maven2": true,
	"http://repo.maven.apache.org/maven2":  true,
}

// errUnusable is repository's error for URLs jvmup cannot look up (local
// paths, unknown schemes).
var errUnusable = errors.New("unusable repository URL")

// repository builds a Maven repository without credentials. It fails with
// errUnusable for URLs jvmup cannot look up, and with a
// *redact.RefusedError for one whose host a password would give.
func repository(id, raw string) (model.Repository, error) {
	u, err := redact.Repository(raw)
	if redact.Refused(err) {
		return model.Repository{}, err
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return model.Repository{}, errUnusable
	}
	if centralURLs[strings.TrimSuffix(u.String(), "/")] {
		return model.MavenCentral, nil
	}
	if id == "" || strings.Contains(id, "@") {
		id = extract.HostID(u)
	}
	return model.Repository{ID: id, URL: u.String()}, nil
}

func addRepository(list []model.Repository, r model.Repository) []model.Repository {
	for _, have := range list {
		if strings.TrimSuffix(have.URL, "/") == strings.TrimSuffix(r.URL, "/") {
			return list
		}
	}
	return append(list, r)
}

// dynamicRevision reports Ivy revisions that select a version at
// resolution time: latest.<status>, 1.+, and ranges in either bracket style.
func dynamicRevision(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if strings.HasPrefix(v, "latest.") || strings.HasSuffix(v, "+") || v == "*" {
		return true
	}
	return strings.ContainsAny(v[:1], "[]()") || strings.ContainsAny(v[len(v)-1:], "[]()")
}
