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

// ivyTargets are the targets that may use an Ivy task (mayUseIvy), in the
// order jvmup read them: those planFor stops at.
func (b *build) ivyTargets() []*target {
	var out []*target
	for _, t := range b.targetList {
		if firstIvyTask(t.n, b.mayUseIvy) != nil {
			out = append(out, t)
		}
	}
	return out
}

// taskName is the namespace URI and local name under which a definition
// registers a task, and by which a build file's element uses it.
type taskName struct{ space, name string }

// ivyAntlibTasks are the tasks and types Ivy's antlib.xml defines (Ivy
// 2.5.3).
var ivyAntlibTasks = strings.Fields(`settings resources configure resolve retrieve deliver publish extract
	cachepath cachefileset report repreport var check artifactproperty buildlist install convertpom makepom
	artifactreport info addpath listmodules findrevision buildnumber cleancache buildobr convertmanifest
	fixdeps dependencytree checkdepsupdate workspaceresolver`)

// registers returns the tasks an Ivy definition (ivyDefinition) registers,
// with the properties p: an antlib its every task, in its uri's namespace
// (the default one without a uri); a classname the task of its name there.
func registers(n *node, p *props) []taskName {
	if ivy, _ := ivyDefinition(n); !ivy {
		return nil
	}
	uri, _ := p.expand(n.attr("uri"))
	if n.attr("classname") == "" {
		out := make([]taskName, len(ivyAntlibTasks))
		for i, name := range ivyAntlibTasks {
			out[i] = taskName{uri, name}
		}
		return out
	}
	if name, _ := p.expand(n.attr("name")); name != "" {
		return []taskName{{uri, name}}
	}
	return nil
}

// ivyTaskNames are the tasks the Ivy definitions in the files register,
// with every property jvmup read; and whether a definition's name or uri
// names a property, whose value may differ as the targets run.
func (b *build) ivyTaskNames() (map[taskName]bool, bool) {
	if b.ivyNames == nil {
		b.ivyNames = map[taskName]bool{}
		for _, d := range b.taskdefs {
			for _, t := range registers(d.n, b.props) {
				b.ivyNames[t] = true
			}
			if ivy, _ := ivyDefinition(d.n); ivy && strings.Contains(d.n.attr("name")+d.n.attr("uri"), "${") {
				b.dynamicNames = true
			}
		}
	}
	return b.ivyNames, b.dynamicNames
}

// mayUseIvy reports whether n may use an Ivy task: one in Ivy's
// namespace, an inline resolve, or a task an Ivy definition anywhere in the
// files registers under another name or namespace (#115); with a name or
// uri that names a property, any task (#132).
func (b *build) mayUseIvy(n *node) bool {
	names, dynamic := b.ivyTaskNames()
	return ivyNamespace(n) || n.attr("inline") == "true" || names[taskName{n.space, n.name}] || dynamic
}

// definedNames are the tasks each Ivy definition of steps registers, with
// the properties of its step.
type definedNames struct {
	steps []step
	names []map[taskName]bool
}

func newDefinedNames(steps []step) definedNames {
	d := definedNames{steps: steps, names: make([]map[taskName]bool, len(steps))}
	for i, st := range steps {
		d.names[i] = map[taskName]bool{}
		for _, t := range registers(st.n, st.props) {
			d.names[i][t] = true
		}
	}
	return d
}

// ivyUse reports whether n uses an Ivy task as it runs: one in Ivy's
// namespace, an inline resolve, or a task that a definition among d for
// which ran holds, one that ran before n, registers under another name or
// namespace (#115). A definition that has not run yet registers nothing:
// before Ivy's antlib in the default namespace, <resources> is Ant's own
// (observed with Ant 1.10.15 and Ivy 2.5.3) (#132).
func (d definedNames) ivyUse(n *node, ran func(step) bool) bool {
	if ivyNamespace(n) || n.attr("inline") == "true" {
		return true
	}
	name := taskName{n.space, n.name}
	for i, st := range d.steps {
		if d.names[i][name] && ran(st) {
			return true
		}
	}
	return false
}

// topLevelIvyUse is the first Ivy task that runs outside targets, in the
// order Ant runs them (build.seq), nil if none: top are the definitions
// outside targets.
func (b *build) topLevelIvyUse(top definedNames) *node {
	var first *node
	for n, i := range b.seq {
		if (first == nil || i < b.seq[first]) && runsAs(n) == n && topLevel(n) &&
			top.ivyUse(n, func(st step) bool { return b.seq[runsAs(st.n)] < i }) {
			first = n
		}
	}
	return first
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
// that task; an Ivy task outside targets ends the plan there, before any
// target. A later definition of a task replaces an earlier one, so Ivy's
// definition is the last that runs among those that register the first Ivy
// task's name and namespace, else among those that define Ivy's resolve
// task, else among those that define an Ivy task (planFor). Observed with Ant 1.10.15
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

// planFor is the plan of the targets order; the first Ivy task ends it:
// one outside targets, as Ant runs those before any target, else the first
// in the first of ivyTargets in order. Ivy's definition is the last before
// it that registers that task's name in its namespace (#115); with none,
// the last that defines Ivy's resolve task, else the last Ivy definition.
func (b *build) planFor(order, ivyTargets []*target) (plan, bool) {
	pl := plan{order: order, ivy: -1}
	var ran []*node
	// A definition outside targets sees the properties set before it there
	// (#132), and one that runs after an Ivy task there comes too late for
	// it (observed with Ant 1.10.15 and Ivy 2.5.3, also with the definition
	// in a file imported after the task) (#115).
	var top []step
	for _, d := range b.taskdefs {
		if r := runsAs(d.n); topLevel(r) {
			top = append(top, step{d, b.props.before(b.seq[r])})
		}
	}
	use := b.topLevelIvyUse(newDefinedNames(top))
	for _, st := range top {
		if use == nil || b.seq[runsAs(st.n)] < b.seq[use] {
			pl.steps = append(pl.steps, st)
		}
	}
	pl.reached = use != nil
	always := func(step) bool { return true }
	for _, t := range order {
		if use != nil {
			break
		}
		if !holds(t.n, b.props.ran(ran, nil, 0)) {
			continue
		}
		var own []step
		for _, d := range b.taskdefs {
			if b.enclosingTarget(d.n) == t {
				own = append(own, step{d, b.props.ran(ran, t.n, d.n.offset)})
			}
		}
		stop := int64(-1)
		if slices.Contains(ivyTargets, t) {
			// The definitions that ran before: those of the steps so far,
			// and of the target's own those before the task.
			earlier, mine := newDefinedNames(pl.steps), newDefinedNames(own)
			if use = firstIvyTask(t.n, func(c *node) bool {
				return earlier.ivyUse(c, always) || mine.ivyUse(c, func(st step) bool { return st.n.offset < c.offset })
			}); use != nil {
				stop = use.offset
			}
		}
		for _, st := range own {
			if stop < 0 || st.n.offset < stop {
				pl.steps = append(pl.steps, st)
			}
		}
		ran = append(ran, t.n)
		if stop >= 0 {
			pl.reached = true
			break
		}
	}
	resolve, named := -1, -1
	for i, st := range pl.steps {
		if ivy, r := ivyDefinition(st.n); ivy {
			pl.ivy = i
			if r {
				resolve = i
			}
			if use != nil && slices.Contains(registers(st.n, st.props), taskName{use.space, use.name}) {
				named = i
			}
		}
	}
	switch {
	case named >= 0:
		pl.ivy = named
	case resolve >= 0:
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

// firstIvyTask is the first element in n, in the order they are written,
// that uses an Ivy task (uses), nil if none.
func firstIvyTask(n *node, uses func(*node) bool) *node {
	for _, c := range n.children {
		if uses(c) {
			return c
		}
		if u := firstIvyTask(c, uses); u != nil {
			return u
		}
	}
	return nil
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
