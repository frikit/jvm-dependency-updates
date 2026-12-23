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
	// ivy is set while Ivy reads its settings and ivy.xml: Ivy expands the
	// value of a variable again (IvyPatternHelper.substituteVariables in
	// Ivy 2.5.3), also a final one Ant set.
	ivy bool
}

type propSource struct {
	name, value string
	file        []byte // a whole .properties file when non-nil
	// target and at are where it was defined (props.in and props.at): a
	// property set in a target exists only once the target ran.
	target *node
	at     int64
	// final marks a value Ant fixed when it set the property: it is not
	// expanded again when used, a ${...} left in it staying as written
	// (#115). raw is a <property> element's value as written, which ran
	// expands with the properties set when its target runs.
	final bool
	raw   string
	// frozen holds the values of a file Ant loaded, as Ant set them
	// (freeze); Ivy expands what is left in them again.
	frozen map[string]string
}

func (p *props) define(name, value string) {
	p.sources = append(p.sources, propSource{name: name, value: value, target: p.in, at: p.at})
}

// defineElement defines the property of a <property name value> element,
// whose value raw Ant expands when it sets the property, with the
// properties set by then, and keeps (observed with Ant 1.10.15: a value
// naming a property set later, or only in a target, stays as written)
// (#115). Outside targets Ant sets it as it reads the file, after the
// properties set before it outside targets, which is what jvmup expands it
// with. In a target it is expanded with every property so far, as jvmup
// reads the files, and again as the target runs in a plan (ran).
func (p *props) defineElement(name, raw string) {
	if p.in == nil {
		v, _ := p.ran(nil, nil, 0).expandExact(raw)
		p.sources = append(p.sources, propSource{name: name, value: v, final: true, raw: raw})
		return
	}
	v, _ := p.expandExact(raw)
	p.sources = append(p.sources, propSource{name: name, value: v, target: p.in, at: p.at, raw: raw})
}

// addAntFile adds the properties of a <property file> element. Ant expands
// their values as it loads the file, with the properties set by then and
// the file's own, and keeps them (Property.resolveAllProperties; observed
// with Ant 1.10.15 and <echo>): outside targets now, in a target as it runs
// (ran) (#115).
func (p *props) addAntFile(path string) {
	q := p.ran(nil, nil, 0)
	n := len(p.sources)
	p.addFile(path)
	if len(p.sources) > n && p.in == nil {
		freeze(q, &p.sources[n])
	}
}

// freeze sets the values of the file s holds as Ant sets them after the
// properties of q: a reference to a property of q takes its value, one to
// another of the file that one's value, each worked out once (a cycle
// stays as written), and a value stops growing at 64 KiB, so that a file
// whose values name each other many times over stays cheap (#115).
func freeze(q *props, s *propSource) {
	const maxValue = 64 << 10
	own := javaprops.Map(string(s.file))
	frozen := map[string]string{}
	active := map[string]bool{}
	var resolve func(name string) (string, bool)
	expand := func(v string) string {
		var b strings.Builder
		for i := 0; i < len(v) && b.Len() <= maxValue; i++ {
			if v[i] != '$' || i+1 == len(v) {
				b.WriteByte(v[i])
				continue
			}
			if v[i+1] == '$' {
				b.WriteByte('$')
				i++
				continue
			}
			end := strings.IndexByte(v[i:], '}')
			if v[i+1] != '{' || end < 0 {
				b.WriteByte(v[i])
				continue
			}
			ref := v[i : i+end+1]
			name := ref[2 : len(ref)-1]
			if _, ok, _ := q.lookupExact(name); ok {
				x, _ := q.expandExact(ref)
				b.WriteString(x)
			} else if x, ok := resolve(name); ok && b.Len()+len(x) <= maxValue {
				b.WriteString(x)
			} else {
				b.WriteString(ref)
			}
			i += end
		}
		return b.String()
	}
	resolve = func(name string) (string, bool) {
		if v, ok := frozen[name]; ok {
			return v, true
		}
		raw, ok := own[name]
		if !ok || active[name] {
			return "", false
		}
		active[name] = true
		v := expand(raw)
		delete(active, name)
		frozen[name] = v
		return v, true
	}
	for k := range own {
		resolve(k)
	}
	s.frozen = frozen
}

// expandNow expands s as Ant does when it reads the element that holds it:
// outside targets with the properties set before it outside targets (#115).
func (p *props) expandNow(s string) (string, string) {
	if p.in == nil {
		return p.ran(nil, nil, 0).expand(s)
	}
	return p.expand(s)
}

// ran returns the properties set once the targets in ran have run, in
// that order, and, of target in, those set before at: first those set
// outside targets, then those of each target in the order it ran, since
// the first that sets a property wins (#97).
func (p *props) ran(ran []*node, in *node, at int64) *props {
	q := &props{}
	add := func(keep func(propSource) bool) {
		for _, s := range p.sources {
			if !keep(s) {
				continue
			}
			if s.target != nil && s.raw != "" {
				// Set as the target runs, with what is set by then.
				s.value, _ = q.expandExact(s.raw)
				s.final = true
			}
			if s.target != nil && s.file != nil {
				freeze(q, &s)
			}
			q.sources = append(q.sources, s)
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
	v, ok, _ := p.lookupFinal(name, exact)
	return v, ok
}

// lookupFinal is lookup, and whether the value is final (propSource.final).
func (p *props) lookupFinal(name string, exact bool) (string, bool, bool) {
	v, ok, final := p.lookupExact(name)
	if ok && !exact {
		v = strings.TrimRight(v, " \t\f")
	}
	return v, ok, final
}

func (p *props) lookupExact(name string) (string, bool, bool) {
	for _, s := range p.sources {
		if s.file != nil {
			if v, ok := s.frozen[name]; ok {
				// Ivy expands what is left in it (props.ivy).
				return v, true, true
			}
			if v, _, ok := extract.PropertyExact(s.file, name); ok {
				return v, true, false
			}
		} else if s.name == name {
			return s.value, true, s.final
		}
	}
	return "", false, false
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
		v, ok, final := p.lookupFinal(name, exact)
		if ok && final && !p.ivy {
			// Kept as Ant set it; a reference left in it names what was
			// not set then.
			if at := strings.Index(v, "${"); at >= 0 && unresolved == "" {
				if end := strings.IndexByte(v[at:], '}'); end > 0 {
					unresolved = v[at : at+end+1]
				}
			}
		} else if ok && depth < 10 {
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
