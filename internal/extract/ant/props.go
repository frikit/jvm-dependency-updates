package ant

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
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
	// seq is the place of the element that defines them in the order jvmup
	// reads the files (build.seq), plus one; 0 before the files (the
	// environment's properties, basedir) and for those Ivy's settings set.
	seq int
	// read caches the property files read for a target as it runs (ran),
	// by path.
	read map[string][]byte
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
	// seq is props.seq: a definition outside targets sees only the
	// properties set before it (before) (#132).
	seq int
	// path is the path of a <property file> in a target as written, and
	// dir the project's basedir, which Ant resolves it against: Ant expands
	// it and reads the file as the target runs (ran) (#132, #144).
	path, dir string
	// final marks a value Ant fixed when it set the property: it is not
	// expanded again when used, a ${...} left in it staying as written
	// (#115). raw is a <property> element's value as written, which ran
	// expands with the properties set when its target runs.
	final bool
	raw   string
	// frozen holds the values of a file Ant loaded, as Ant set them
	// (freeze); Ivy expands what is left in them again.
	frozen map[string]string
	// fromIvy marks what Ivy's settings set (props.ivy), as opposed to the
	// build's properties (withSettings) (#144).
	fromIvy bool
}

func (p *props) define(name, value string) {
	p.sources = append(p.sources, propSource{name: name, value: value, target: p.in, at: p.at, seq: p.seq, fromIvy: p.ivy})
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
		p.sources = append(p.sources, propSource{name: name, value: v, final: true, raw: raw, seq: p.seq})
		return
	}
	v, _ := p.expandExact(raw)
	p.sources = append(p.sources, propSource{name: name, value: v, target: p.in, at: p.at, raw: raw, seq: p.seq})
}

// addAntFile adds the properties of a <property file> element, path as
// written. Ant resolves it against the project's basedir dir, also in an
// imported file in another folder (observed with Ant 1.10.15, also with
// <project basedir>) (#144). Ant expands their values as it loads the
// file, with the properties set by then and the file's own, and keeps them
// (Property.resolveAllProperties; observed with Ant 1.10.15 and <echo>):
// outside targets now, in a target as it runs (ran) (#115). Outside
// targets the path is expanded now too; in a target as it runs, with the
// properties set by then, also by targets written later that ran first
// (observed with Ant 1.10.15 and <echo>) (#132). As jvmup reads the files,
// a file in a target is read when every property so far names its path,
// else once all files are read (loadLate).
func (p *props) addAntFile(path, dir string) {
	if p.in != nil {
		s := propSource{target: p.in, at: p.at, seq: p.seq, path: path, dir: dir}
		if v, unresolved := p.expand(path); unresolved == "" {
			s.file = p.readFile(resolveIn(dir, v))
		}
		p.sources = append(p.sources, s)
		return
	}
	q := p.ran(nil, nil, 0)
	path, _ = q.expand(path)
	n := len(p.sources)
	p.addFile(resolveIn(dir, path))
	if len(p.sources) > n {
		freeze(q, &p.sources[n])
	}
}

// loadLate reads the property files of targets whose path the properties
// read so far did not name when jvmup read them, now that every property
// is read (#132).
func (p *props) loadLate() {
	for i := range p.sources {
		s := &p.sources[i]
		if s.path == "" || s.file != nil {
			continue
		}
		if v, unresolved := p.expand(s.path); unresolved == "" {
			s.file = p.readFile(resolveIn(s.dir, v))
		}
	}
}

// readFile reads a properties file as Ant's <property file> and Ivy's
// <properties file> do, from an InputStream: ISO-8859-1. nil when it cannot
// be read.
func (p *props) readFile(path string) []byte {
	if data, ok := p.read[path]; ok {
		return data
	}
	var out []byte
	if data, err := readfile.Read(path); err == nil {
		out = append([]byte{}, javaprops.Latin1(data)...)
	}
	if p.read == nil {
		p.read = map[string][]byte{}
	}
	p.read[path] = out
	return out
}

// maxValue is the size a property's value may grow to.
const maxValue = 64 << 10

// freeze sets the values of the file s holds as Ant sets them after the
// properties of q: a reference to a property of q takes its value, one to
// another of the file that one's value, each worked out once (a cycle
// stays as written), and a value stops growing at 64 KiB, so that a file
// whose values name each other many times over stays cheap (#115).
func freeze(q *props, s *propSource) {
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
	return p.ranAfter(0, ran, in, at)
}

// before returns the properties set outside targets before the element
// whose place in the order jvmup reads the files is seq (build.seq): those
// a definition there sees, for its attributes and ant.reuse.loader
// (observed with Ant 1.10.15: a class path naming a property set later
// stays as written, and a definition before ant.reuse.loader is set keeps
// its loader to itself) (#132).
func (p *props) before(seq int) *props {
	return p.ranAfter(seq+1, nil, nil, 0)
}

// ranAfter is ran with, when upTo is not 0, only the properties outside
// targets whose seq is below it.
func (p *props) ranAfter(upTo int, ran []*node, in *node, at int64) *props {
	q := &props{read: p.read}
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
			if s.target != nil && s.path != "" {
				// Read as the target runs, from the path that what is set
				// by then names.
				s.file = nil
				if v, unresolved := q.expand(s.path); unresolved == "" {
					s.file = p.readFile(resolveIn(s.dir, v))
				}
			}
			if s.target != nil && s.file != nil {
				freeze(q, &s)
			}
			q.sources = append(q.sources, s)
		}
	}
	add(func(s propSource) bool { return s.target == nil && (upTo == 0 || s.seq < upTo) })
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
	p.sources = append([]propSource{{name: name, value: value, fromIvy: p.ivy}}, p.sources...)
}

// withSettings is view, the build's properties as Ivy reads ivy.xml, with
// what Ivy's settings set (settings, read with the build's properties as
// they were when Ivy loaded them): those that override first, the others
// after the build's (#144).
func withSettings(view, settings *props) *props {
	q := &props{read: view.read, ivy: true}
	i := 0
	for i < len(settings.sources) && settings.sources[i].fromIvy {
		i++
	}
	q.sources = append(q.sources, settings.sources[:i]...)
	q.sources = append(q.sources, view.sources...)
	for _, s := range settings.sources[i:] {
		if s.fromIvy {
			q.sources = append(q.sources, s)
		}
	}
	return q
}

// resolveIn resolves p as Ant resolves a file name a task is given:
// against the project's basedir dir (Project.resolveFile).
func resolveIn(dir, p string) string {
	p = filepath.FromSlash(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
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
	if data := p.readFile(path); data != nil {
		p.sources = append(p.sources, propSource{file: data, target: p.in, at: p.at, seq: p.seq, fromIvy: p.ivy})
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
	budget := maxValue
	return p.expandDepth(s, 0, false, &budget)
}

// expandExact is expand with file values exactly as Ant reads them, for
// credentials.
func (p *props) expandExact(s string) (string, string) {
	budget := maxValue
	return p.expandDepth(s, 0, true, &budget)
}

// expandDepth replaces references until budget, the text they may still
// add, is used up, and leaves the others as written: values that name each
// other twice over would grow without end (#284).
func (p *props) expandDepth(s string, depth int, exact bool, budget *int) (string, string) {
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
		if *budget -= 1 + len(v); *budget < 0 {
			ok = false
		}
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
			v, inner = p.expandDepth(v, depth+1, exact, budget)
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
