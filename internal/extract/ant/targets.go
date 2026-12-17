package ant

import (
	"slices"
	"strings"
)

// buildFile says how the build file being read came in: depth 0 is the
// main file; index counts the files in the order Ant reads them; include
// is true for an <include>d file, whose targets Ant knows only by prefix,
// the <import> or <include>'s as attribute, else the file's project name,
// followed by sep.
type buildFile struct {
	depth, index int
	include      bool
	prefix, sep  string
}

// importedFile is how the file that n (an <import> or <include>) names
// comes in from outer.
func importedFile(n *node, outer buildFile, p *props) buildFile {
	f := buildFile{depth: outer.depth + 1, include: n.name == "include", sep: "."}
	if s := n.attr("prefixSeparator"); s != "" {
		f.sep, _ = p.expand(s)
	}
	if as, _ := p.expand(n.attr("as")); as != "" {
		f.prefix = as + f.sep
	}
	return f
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
func (b *build) enclosingTarget(n *node) *target {
	for p := n.parent; p != nil; p = p.parent {
		if t, ok := b.targetOf[p]; ok {
			return t
		}
	}
	return nil
}

// loaderMaker is the definition that makes the class loader kept under
// key, which Ivy's definition ivy uses: the first that runs with that key,
// whatever it defines, since Ant reuses a loader once it exists and ignores
// the class path of every later definition
// (ClasspathUtils.getClassLoaderForPath in Ant 1.10.15) (#54). Definitions
// outside targets run first, as Ant reads the files. Those in targets run
// as Ant runs the targets (#70): jvmup takes the targets that run up to
// ivy's, in order (runOrder), from the project's default target when that
// runs ivy's target, else from the first target that uses an Ivy task and
// runs it, else from ivy's target, and in each target that runs (its if
// and unless hold) the definitions in the order they are written.
// A target that does not run that way makes no loader, though running it
// first by name would (observed with Ant 1.10.15 and Ivy 2.5.3). A
// <javaresource loaderref> never makes one: Ant fails when its loader does
// not exist yet (AbstractClasspathResource.getClassLoader; observed with
// Ant 1.10.15: "Reference shared not found.").
func (b *build) loaderMaker(key string, ivy located) located {
	for _, t := range b.taskdefs {
		if t.n.parent != nil && t.n.parent.name == "project" && b.loaderKey(t.n) == key {
			return t
		}
	}
	own := b.enclosingTarget(ivy.n)
	if own == nil {
		return ivy
	}
	var order []*target
	for _, root := range append([]*target{b.targets[b.defaultTarget]}, append(b.ivyTargets(), own)...) {
		if order = b.runOrder(root); slices.Contains(order, own) {
			break
		}
	}
	for _, t := range order {
		if !b.holds(t.n) && t != own {
			continue
		}
		for _, d := range b.taskdefs {
			if b.enclosingTarget(d.n) == t && b.loaderKey(d.n) == key {
				return d
			}
		}
		if t == own {
			break
		}
	}
	return ivy
}
