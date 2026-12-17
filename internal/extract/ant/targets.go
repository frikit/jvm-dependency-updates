package ant

import (
	"slices"
	"strings"
)

// buildFile says how the build file being read came in: depth 0 is the
// main file; index counts the files in the order Ant reads them; include
// is true for an <include>d file, whose targets Ant knows only by prefix,
// followed by sep. given is the prefix Ant was given for the file (its
// current target prefix), which may hold projectNamePrefix; prefix is the
// one it uses: given, else the file's project name, followed by sep.
type buildFile struct {
	depth, index       int
	include            bool
	given, prefix, sep string
}

// projectNamePrefix stands for the project name of the file being read in
// a target prefix, as Ant's ProjectHelper.USE_PROJECT_NAME_AS_TARGET_PREFIX
// does: the as of an <import> or <include> without one.
const projectNamePrefix = "USE_PROJECT_NAME_AS_TARGET_PREFIX"

// importedFile is how the file that n (an <import> or <include>) names
// comes in from outer, with the prefix Ant's ImportTask gives it in Ant
// 1.10.15: an <include> in an included file adds its as to the outer
// prefix (outer.inner.), an <import> without as keeps the outer prefix
// (#70).
func importedFile(n *node, outer buildFile, p *props) buildFile {
	f := buildFile{depth: outer.depth + 1, include: n.name == "include", sep: "."}
	if s := n.attr("prefixSeparator"); s != "" {
		f.sep, _ = p.expand(s)
	}
	as, _ := p.expand(n.attr("as"))
	if as == "" {
		as = projectNamePrefix
	}
	switch {
	case f.include && outer.given != "":
		f.given = outer.given + outer.sep + as
	case f.include || as != projectNamePrefix:
		f.given = as
	default:
		f.given = outer.given
	}
	return f
}

// setPrefix gives the file being read, whose project is named name, the
// prefix Ant gives its targets (ProjectHelper2 in Ant 1.10.15).
func (f *buildFile) setPrefix(name string) {
	if name != "" && strings.HasSuffix(f.given, projectNamePrefix) {
		f.given = strings.ReplaceAll(f.given, projectNamePrefix, name)
	}
	prefix := f.given
	if prefix == "" {
		prefix = name
	}
	if f.depth > 0 && prefix != "" {
		f.prefix = prefix + f.sep
	}
}

// target is a <target> or <extension-point>.
type target struct {
	n       *node
	name    string
	depends []string
	// file is the index of the file that holds it (buildFile.index).
	file int
}

// addTarget records the target n of the file being read, under the names
// Ant gives it (ProjectHelper2.TargetHandler in Ant 1.10.15): its own name,
// and in an imported file also the prefixed one; an included file's
// targets and their depends get the prefix only. Ant reads a file's targets
// before it runs the <import>s in it, and keeps the first target of a
// name, so the main file's targets win over those of the files it imports
// wherever the <import> stands.
func (b *build) addTarget(n *node) {
	name := n.attr("name")
	if name == "" {
		return
	}
	if b.targets == nil {
		b.targets, b.targetOf, b.extensions = map[string]*target{}, map[*node]*target{}, map[string][]string{}
	}
	f := b.file
	t := &target{n: n, name: name, file: f.index}
	for _, d := range targetList(n.attr("depends")) {
		if f.include {
			d = f.prefix + d
		}
		t.depends = append(t.depends, d)
	}
	register := func(name string) {
		if old, ok := b.targets[name]; !ok || old.file > t.file {
			b.targets[name] = t
		}
	}
	switch {
	case f.include && f.prefix != "":
		t.name = f.prefix + name
		register(t.name)
	case f.include:
		// Ant refuses an included file without a prefix.
		return
	default:
		register(name)
		if f.prefix != "" {
			register(f.prefix + name)
		}
	}
	b.targetOf[n] = t
	b.targetList = append(b.targetList, t)
	// An extension point depends on the targets that name it in
	// extensionOf too, after its own depends.
	for _, ext := range targetList(n.attr("extensionOf")) {
		if f.include {
			ext = f.prefix + ext
		}
		b.extensions[ext] = append(b.extensions[ext], t.name)
	}
}

// targetList splits a depends or extensionOf list, as Target.parseDepends.
func targetList(s string) []string {
	var out []string
	for _, d := range strings.Split(s, ",") {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// runOrder is the order in which Ant runs root and the targets it depends
// on (Project.topoSort in Ant 1.10.15): each target's depends first, left
// to right and depth first, each target once.
func (b *build) runOrder(root *target) []*target {
	var out []*target
	seen := map[*target]bool{}
	var visit func(t *target)
	visit = func(t *target) {
		if seen[t] {
			return
		}
		seen[t] = true
		for _, d := range append(append([]string(nil), t.depends...), b.extensions[t.name]...) {
			if dt := b.targets[d]; dt != nil {
				visit(dt)
			}
		}
		out = append(out, t)
	}
	if root != nil {
		visit(root)
	}
	return out
}

// ivyTargets are the targets that use an Ivy task (one in Ivy's namespace,
// or an inline resolve), in the order jvmup read them.
func (b *build) ivyTargets() []*target {
	var out []*target
	var uses func(n *node) bool
	uses = func(n *node) bool {
		for _, c := range n.children {
			if ivyNamespace(c) || c.attr("inline") == "true" || uses(c) {
				return true
			}
		}
		return false
	}
	for _, t := range b.targetList {
		if uses(t.n) {
			out = append(out, t)
		}
	}
	return out
}

// enclosingTarget is the target that holds n, nil outside targets.
// topLevel reports whether n runs as Ant reads the file: a task of the
// project, also in a <sequential> or <parallel> there.
func topLevel(n *node) bool {
	for p := n.parent; p != nil; p = p.parent {
		switch p.name {
		case "project":
			return true
		case "sequential", "parallel":
		default:
			return false
		}
	}
	return false
}

func (b *build) enclosingTarget(n *node) *target {
	for p := n.parent; p != nil; p = p.parent {
		if t, ok := b.targetOf[p]; ok {
			return t
		}
	}
	return nil
}

// plan is what Ant runs by default up to the first Ivy task, as far as it
// decides Ivy's class loader: steps are the definitions and other loader
// makers (build.taskdefs) that run, in the order they run, each with the
// properties set by then; order the targets in the order Ant runs them; ivy
// the step of the Ivy definition the first Ivy task gets.
type plan struct {
	steps []step
	order []*target
	ivy   int
	// reached is whether a target that uses an Ivy task runs.
	reached bool
}

type step struct {
	located
	props *props
}

// plan finds what runs (#70, #97). Definitions outside targets run first,
// as Ant reads the files. Those in targets run as Ant runs the targets:
// jvmup takes the targets that run up to the first that uses an Ivy task,
// in order (runOrder), from the project's default target when that runs
// such a target, else from the first target that uses one; in each target
// that runs (its if and unless hold, with the properties set outside
// targets and in the targets that ran before it) the definitions in the
// order they are written, in the first that uses an Ivy task those before
// that task. A later definition of a task replaces an earlier one, so Ivy's
// definition is the last that runs among those that define Ivy's resolve
// task, else among those that define an Ivy task. Observed with Ant 1.10.15
// and Ivy 2.5.3: a definition in a target that does not run makes nothing,
// and an if that a property of such a target would hold does not hold.
// When no Ivy definition runs that way, the first in the files counts, run
// from its own target.
func (b *build) plan() (plan, bool) {
	ivyTargets := b.ivyTargets()
	roots := ivyTargets
	if t := b.targets[b.defaultTarget]; t != nil {
		roots = append([]*target{t}, roots...)
	}
	// The first root whose run reaches a target that uses an Ivy task, its
	// if and unless holding; else the first whose order holds one.
	var fallback *plan
	for _, r := range roots {
		o := b.runOrder(r)
		if !slices.ContainsFunc(o, func(t *target) bool { return slices.Contains(ivyTargets, t) }) {
			continue
		}
		pl, ok := b.planFor(o, ivyTargets)
		if ok && pl.reached {
			return pl, true
		}
		if fallback == nil {
			fallback = &pl
		}
	}
	if fallback != nil && fallback.ivy >= 0 {
		return *fallback, true
	}
	if pl, ok := b.planFor(nil, ivyTargets); ok {
		return pl, true
	}
	first := -1
	for i, d := range b.taskdefs {
		if ivy, resolve := ivyDefinition(d.n); ivy && first < 0 || resolve {
			if first = i; resolve {
				break
			}
		}
	}
	if first < 0 {
		return plan{}, false
	}
	d := b.taskdefs[first]
	if own := b.enclosingTarget(d.n); own != nil {
		if pl, ok := b.planFor(b.runOrder(own), nil); ok {
			return pl, true
		}
	}
	return plan{steps: []step{{d, b.props}}}, true
}

// planFor is the plan of the targets order; the first of ivyTargets in it
// ends it.
func (b *build) planFor(order, ivyTargets []*target) (plan, bool) {
	pl := plan{order: order, ivy: -1}
	var ran []*node
	add := func(d located, in *node) {
		pl.steps = append(pl.steps, step{d, b.props.ran(ran, in, d.n.offset)})
	}
	for _, d := range b.taskdefs {
		if topLevel(runsAs(d.n)) {
			add(d, nil)
		}
	}
	for _, t := range order {
		if !holds(t.n, b.props.ran(ran, nil, 0)) {
			continue
		}
		stop := int64(-1)
		if slices.Contains(ivyTargets, t) {
			stop = firstIvyTask(t.n)
		}
		for _, d := range b.taskdefs {
			if b.enclosingTarget(d.n) == t && (stop < 0 || d.n.offset < stop) {
				add(d, t.n)
			}
		}
		ran = append(ran, t.n)
		if stop >= 0 {
			pl.reached = true
			break
		}
	}
	resolve := -1
	for i, st := range pl.steps {
		if ivy, r := ivyDefinition(st.n); ivy {
			pl.ivy = i
			if r {
				resolve = i
			}
		}
	}
	if resolve >= 0 {
		pl.ivy = resolve
	}
	return pl, pl.ivy >= 0
}

// runsAs is the task that runs n: n itself, or for an element nested in
// a task (<xslt><factory><attribute>, <condition><scriptcondition>) that
// task, the outermost below a project, target, sequential or parallel.
func runsAs(n *node) *node {
	for n.parent != nil {
		switch n.parent.name {
		case "project", "target", "sequential", "parallel":
			return n
		}
		n = n.parent
	}
	return n
}

// firstIvyTask is where the first Ivy task in n starts.
func firstIvyTask(n *node) int64 {
	for _, c := range n.children {
		if ivyNamespace(c) || c.attr("inline") == "true" {
			return c.offset
		}
		if at := firstIvyTask(c); at >= 0 {
			return at
		}
	}
	return -1
}

// maker is the step that makes the class loader kept under key, which
// Ivy's definition uses: the first that runs with that key, whatever it
// defines, since Ant reuses a loader once it exists and ignores the class
// path of every later definition (ClasspathUtils.getClassLoaderForPath in
// Ant 1.10.15) (#54). A <javaresource loaderref> never makes one: Ant fails
// when its loader does not exist yet (AbstractClasspathResource.
// getClassLoader; observed with Ant 1.10.15: "Reference shared not
// found.").
func (pl plan) maker(b *build, key string) int {
	for i, st := range pl.steps[:pl.ivy] {
		if b.loaderKeyAt(st) == key {
			return i
		}
	}
	return pl.ivy
}

// loaderKeyAt is loaderKey with the properties set when st runs.
func (b *build) loaderKeyAt(st step) string {
	defer b.withProps(st.props)()
	return b.loaderKey(st.n)
}

// classpathAt is definitionClasspath with the properties set when st runs.
func (b *build) classpathAt(st step) []string {
	defer b.withProps(st.props)()
	return b.definitionClasspath(st.n)
}

// withProps reads with p until the function it returns restores the
// build's own properties.
func (b *build) withProps(p *props) func() {
	own := b.props
	if p != nil {
		b.props = p
	}
	return func() { b.props = own }
}
