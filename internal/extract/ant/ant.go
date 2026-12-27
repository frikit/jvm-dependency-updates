// Package ant reads Ant builds statically: Ivy's ivy.xml and ivysettings.xml,
// and the dependencies Maven Resolver Ant Tasks (or the older maven-ant-tasks)
// declare in build.xml. Ant itself is never run.
package ant

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

type Extractor struct{}

func (Extractor) Name() string { return "ant" }

var declaresDependencies = regexp.MustCompile(`<([\w.-]+:)?dependenc(y|ies)[\s/>]|\binline\s*=\s*["']true`)

func (Extractor) Detect(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "ivy.xml")); err == nil {
		return true
	}
	data, err := readfile.Read(filepath.Join(dir, "build.xml"))
	return err == nil && declaresDependencies.Match(data)
}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	b := &build{props: &props{}, visited: map[string]bool{}, repoDefs: map[string]located{}, paths: map[string]located{}, basedir: root, root: root}
	buildFile := filepath.Join(root, "build.xml")
	// The -D options of ANT_ARGS are user properties, which win over every
	// other; then the JVM's system properties (ANT_OPTS and the JVM's own
	// variables), which Ant makes properties of the build too (Main and
	// Project.setSystemProperties in Ant 1.10.15; observed with Ant 1.10.15:
	// -Dant.reuse.loader in ANT_ARGS, in ANT_OPTS from ~/.antrc and in
	// JAVA_TOOL_OPTIONS) (#115).
	// A password among them, also one an rc file sets, stays out of the
	// output (redact.Property).
	for _, kv := range antArgDefines(b.env("ANT_ARGS")) {
		redact.Property(kv[0], kv[1])
		b.props.define(kv[0], kv[1])
	}
	system := metadata.AntSystemProperties(processEnv)
	for _, k := range slices.Sorted(maps.Keys(system)) {
		redact.Property(k, system[k])
		b.props.define(k, system[k])
	}
	if v, ok := b.props.lookup("basedir", true); ok {
		// A basedir property of the user's wins over <project basedir>
		// (ProjectHelper2 in Ant 1.10.15) (#144).
		b.basedir, b.userBasedir = resolveIn(root, v), true
	}
	b.props.define("basedir", root)
	b.props.define("ant.file", buildFile)
	if _, err := os.Stat(buildFile); err == nil {
		if err := b.read(buildFile); err != nil {
			return nil, err
		}
		b.props.loadLate()
		if err := b.collect(); err != nil {
			return nil, err
		}
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}

	ivyFile := filepath.Join(root, "ivy.xml")
	_, ivyErr := os.Stat(ivyFile)
	if ivyErr == nil || len(b.ivyDeps) > 0 {
		settingsProps, xmlProps, order := b.ivyProps()
		settingsProps.ivy = true
		settings := &ivySettings{props: settingsProps, visited: map[string]bool{}, skipCredentials: opts.SkipBuildConfig}
		settingsFile, unresolved := b.ivySettingsFile(order)
		named := settingsFile != ""
		if !named {
			settingsFile = filepath.Join(root, "ivysettings.xml")
		}
		_, statErr := os.Stat(settingsFile)
		switch {
		case named && unresolved != "":
			// Ivy fails on the file it cannot find: no repository is
			// looked up, rather than Maven Central (#144).
			b.warnings = append(b.warnings, fmt.Sprintf("the Ivy settings file %s names %s, which is not set when Ivy loads it; Ivy's repositories are not looked up", settingsFile, unresolved))
		case named && statErr != nil:
			b.warnings = append(b.warnings, fmt.Sprintf("the Ivy settings file %s does not exist; Ivy's repositories are not looked up", settingsFile))
		case statErr == nil:
			if err := settings.read(settingsFile); err != nil {
				return nil, err
			}
		default:
			// Ivy's built-in settings resolve from Maven Central.
			settings.repos = []model.Repository{model.MavenCentral}
		}
		// Settings come first: their properties can be used in ivy.xml.
		var deps []model.Dependency
		if ivyErr == nil {
			if xmlProps == nil {
				xmlProps = settings.props
			} else {
				xmlProps = withSettings(xmlProps, settings.props)
			}
			if deps, err = readIvy(ivyFile, xmlProps); err != nil {
				return nil, err
			}
		}
		deps = append(deps, b.ivyDeps...)
		p.Warnings = append(p.Warnings, settings.warnings...)
		// Ivy reads its repositories with the JDK's HTTP client or with
		// Apache HttpClient, as its class path decides.
		client := b.ivyClient()
		for i := range settings.repos {
			settings.repos[i].Client = client
		}
		if len(settings.credentials) > 0 {
			p.Build = &model.BuildConfig{Credentials: settings.credentials}
		}
		p.Modules = append(p.Modules, model.Module{Name: "ivy", Dependencies: deps, Repositories: settings.repos})
	}

	if len(b.deps) > 0 {
		b.manage()
		p.Modules = append(p.Modules, model.Module{Name: "build.xml", Dependencies: b.deps, Repositories: dedupe(b.repositories())})
	}
	p.Warnings = append(p.Warnings, b.warnings...)
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("no ivy.xml and no dependencies declared in build.xml in %s", root)
	}
	return p, nil
}

// ivyProps are the properties Ivy reads its settings with, and those it
// reads ivy.xml with (nil when they are the same: then with what the
// settings set too). When Ant runs an Ivy task by default (plan), those set
// by then in that run (ivyViews), so that a target that does not run sets
// nothing; else every property jvmup read. Copies, so that what Ivy's
// settings set stays out of the build's own properties, which decide Ivy's
// class loader (#132).
func (b *build) ivyProps() (settings, xml *props, order []*target) {
	pl, ok := b.plan()
	order, reached := pl.order, ok && pl.reached
	if !reached {
		// No Ivy definition runs: Ivy is on Ant's own class path.
		order, reached = b.ivyRun()
	}
	if !reached {
		return &props{sources: slices.Clone(b.props.sources), read: b.props.read}, nil, nil
	}
	settings, xml = b.ivyViews(order)
	return settings, xml, order
}

// ivySettingsFile is the Ivy settings file that the run whose targets are
// order names: that of the first <settings> or <configure> that runs,
// outside targets first, then in the targets that run (their if and unless
// holding), else that of the first written; resolved against the basedir,
// as <property file> (#144). unresolved is the first ${...} its path
// leaves; "" when no element names one.
func (b *build) ivySettingsFile(order []*target) (path, unresolved string) {
	if len(b.settingsDecls) == 0 {
		return "", ""
	}
	pick := b.settingsDecls[0]
	found := false
	for _, d := range b.settingsDecls {
		if b.enclosingTarget(d) == nil {
			pick, found = d, true
			break
		}
	}
	var ran []*node
	for _, t := range order {
		if found {
			break
		}
		if !holds(t.n, b.props.ran(ran, nil, 0)) {
			continue
		}
		for _, d := range b.settingsDecls {
			if b.enclosingTarget(d) == t {
				pick, found = d, true
				break
			}
		}
		ran = append(ran, t.n)
	}
	v, unresolved := b.viewAt(pick).expand(pick.attr("file"))
	return b.resolve(v), unresolved
}

// Of the tasks of Ivy's antlib (Ivy 2.5.3 sources), ivyNotLoading do not
// load Ivy's settings: <settings> only declares them, the first task that
// uses them loads them (observed with Ant 1.10.15 and Ivy 2.5.3), and the
// others are no IvyTask; ivyReadingIvyXML read the build's ivy.xml: resolve,
// info, and the tasks that resolve it when no resolve ran before them
// (IvyPostResolveTask). A task under another name counts as both.
var (
	ivyNotLoading    = strings.Fields(`settings addpath extract workspaceresolver`)
	ivyReadingIvyXML = strings.Fields(`resolve info retrieve cachepath cachefileset artifactproperty artifactreport
		buildobr dependencytree checkdepsupdate fixdeps`)
)

// ivyViews are the properties set, in the run whose targets are order,
// when the first Ivy task that loads Ivy's settings runs (ivyNotLoading;
// <configure> loads them at once, observed with Ant 1.10.15 and Ivy
// 2.5.3), and when the first that reads ivy.xml (ivyReadingIvyXML; not an
// inline resolve) runs, nil when that is the same task: what runs later
// sets nothing for them. Ivy reads the build's properties as each task
// runs (observed with Ant 1.10.15 and Ivy 2.5.3: a second resolve saw a
// property set after the first), so a later resolve may see more. Tasks
// outside targets run first, as Ant reads the files, with the properties
// set before them there. Without such a task, those of the whole run
// (#144).
func (b *build) ivyViews(order []*target) (settings, xml *props) {
	// A task name is Ivy's once a definition that registers it ran before
	// it (definedNames.ivyUse).
	var defs []*node
	for _, d := range b.taskdefs {
		if ivy, _ := ivyDefinition(d.n); ivy {
			defs = append(defs, d.n)
		}
	}
	isIvy := func(n *node, ranBefore func(d *node) bool) bool {
		if runsAs(n) != n {
			return false
		}
		if ivyNamespace(n) || n.attr("inline") == "true" {
			return true
		}
		for _, d := range defs {
			if ranBefore(d) && slices.Contains(registers(d, b.props), taskName{n.space, n.name}) {
				return true
			}
		}
		return false
	}
	antlib := func(n *node) bool { return slices.Contains(ivyAntlibTasks, n.name) }
	// readsIvyXML: not a resolve of nested dependencies, which make a
	// module of their own, nor of another file (IvyResolve in Ivy 2.5.3).
	readsIvyXML := func(n *node) bool {
		for _, c := range n.children {
			if c.name == "dependency" {
				return false
			}
		}
		if f := n.attr("file"); f != "" {
			v, _ := b.props.expand(f)
			return b.resolve(v) == filepath.Join(b.root, "ivy.xml")
		}
		return true
	}
	visit := func(n *node, view func() *props) bool {
		loads := settings == nil && !(antlib(n) && slices.Contains(ivyNotLoading, n.name))
		reads := xml == nil && n.attr("inline") != "true" && (!antlib(n) || slices.Contains(ivyReadingIvyXML, n.name)) && readsIvyXML(n)
		switch {
		case loads && reads:
			settings = view()
			return true // the same view: xml stays nil
		case loads:
			settings = view()
		case reads:
			xml = view()
		}
		return settings != nil && xml != nil
	}
	var tasks []*node
	for n, i := range b.seq {
		if topLevel(n) && isIvy(n, func(d *node) bool { return b.enclosingTarget(d) == nil && b.seq[runsAs(d)] < i }) {
			tasks = append(tasks, n)
		}
	}
	slices.SortFunc(tasks, func(x, y *node) int { return b.seq[x] - b.seq[y] })
	for _, n := range tasks {
		if visit(n, func() *props { return b.props.before(b.seq[n]) }) {
			return settings, xml
		}
	}
	var ran []*node
	for _, t := range order {
		if !holds(t.n, b.props.ran(ran, nil, 0)) {
			continue
		}
		done := false
		var walk func(n *node)
		walk = func(n *node) {
			for _, c := range n.children {
				if done {
					return
				}
				if isIvy(c, func(d *node) bool {
					own := b.enclosingTarget(d)
					return own == nil || slices.Contains(ran, own.n) || own == t && d.offset < c.offset
				}) {
					done = visit(c, func() *props { return b.props.ran(ran, t.n, c.offset) })
					continue
				}
				walk(c)
			}
		}
		walk(t.n)
		if done {
			return settings, xml
		}
		ran = append(ran, t.n)
	}
	all := b.props.ran(ran, nil, 0)
	if settings == nil {
		return all, nil
	}
	if xml == nil {
		xml = all
	}
	return settings, xml
}

// ivyRun is the order of the targets Ant runs by default when an Ivy task
// runs without a definition in the files (Ivy on Ant's own class path): the
// default target's run when it holds a target that uses one, else that of
// the first target that uses one; outside targets, the default target's
// run.
func (b *build) ivyRun() ([]*target, bool) {
	ivyTargets := b.ivyTargets()
	def := b.targets[b.defaultTarget]
	if b.topLevelIvyUse(newDefinedNames(nil)) != nil {
		return b.runOrder(def), true
	}
	roots := ivyTargets
	if def != nil {
		roots = append([]*target{def}, roots...)
	}
	for _, r := range roots {
		if o := b.runOrder(r); slices.ContainsFunc(o, func(t *target) bool { return slices.Contains(ivyTargets, t) }) {
			return o, true
		}
	}
	return nil, false
}

// antArgDefines are the -D options of Ant's arguments args, in order, the
// last of a name first: -Dname=value, or -Dname followed by the value
// (Main.handleArgDefine in Ant 1.10.15).
func antArgDefines(args string) [][2]string {
	words := strings.Fields(args)
	var out [][2]string
	for i := 0; i < len(words); i++ {
		name, ok := strings.CutPrefix(words[i], "-D")
		if !ok {
			continue
		}
		var value string
		if k, v, found := strings.Cut(name, "="); found && k != "" {
			name, value = k, v
		} else if i+1 < len(words) {
			i++
			value = words[i]
		} else {
			continue
		}
		out = append([][2]string{{name, value}}, out...)
	}
	return out
}

func dedupe(repos []model.Repository) []model.Repository {
	var out []model.Repository
	for _, r := range repos {
		out = addRepository(out, r)
	}
	return out
}

// build collects what build.xml and the files it imports declare.
type build struct {
	props    *props
	visited  map[string]bool
	deps     []model.Dependency // Maven Resolver Ant Tasks / maven-ant-tasks
	ivyDeps  []model.Dependency // inline Ivy tasks
	repoDefs map[string]located // remoterepo(s) by id
	tasks    []located          // resolve tasks
	// settingsDecls are the <settings> and <configure> elements that name
	// an Ivy settings file, in the order jvmup read them (ivySettingsFile).
	settingsDecls []*node
	warnings      []string
	// taskdefs are the <taskdef>, <typedef>, <componentdef> and
	// <scriptdef> elements, and the other elements that may make a shared
	// loader (the script components and XSLT's classloaderforpath, see
	// loaderKey); paths the <path> elements by id: they give Ivy's class
	// path (ivyClient).
	taskdefs []located
	paths    map[string]located
	// basedir is the folder Ant resolves a task's file names against: the
	// main build file's <project basedir>, else its folder, also for the
	// files it imports; userBasedir is set when a basedir property of the
	// user's (-D) gives it instead.
	basedir     string
	userBasedir bool
	// root is the folder of the main build file, which holds the ivy.xml
	// jvmup reads.
	root string
	// targets are the targets by name (targets.go), defaultTarget the main
	// file's <project default>; file is the build file being read.
	targets       map[string]*target
	targetOf      map[*node]*target
	targetList    []*target
	extensions    map[string][]string
	defaultTarget string
	file          buildFile
	// gaps counts the parts of a class path that jvmup could not read (an
	// undefined property, a missing file or reference): see knownPath.
	gaps int
	// seq is each element's place in the order jvmup read them, which is
	// the order Ant runs the tasks outside targets: an imported file's at
	// its <import> (#115).
	seq map[*node]int
	// ivyNames and dynamicNames cache ivyTaskNames.
	ivyNames     map[taskName]bool
	dynamicNames bool
	// getenv caches env.
	getenv func(string) string
	// collectors read the dependencies, in the order they are declared,
	// and the Ivy settings file, once every file is read: with the
	// properties set when Ant runs the task that holds them (viewAt)
	// (#132, #144).
	collectors []func() error
	// ranBefore keeps, while the collectors run, the targets that ran
	// before each (viewAt).
	ranBefore map[*target][]*node
}

// collect runs the collectors.
func (b *build) collect() error {
	b.ranBefore = map[*target][]*node{}
	for _, f := range b.collectors {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

// viewAt are the properties set when Ant runs the task that holds n:
// outside targets those set before it there, as Ant reads the files; in a
// target those of the targets that ran before it and of its own before n.
// The run is the default target's when it runs n's target (which then
// holds its if and unless), else that of n's target (ant <target>) (observed with Ant 1.10.15 and Ivy 2.5.3: an
// inline resolve read the value of the target that ran, not that of a
// target written first that did not run, nor one set after it) (#144).
func (b *build) viewAt(n *node) *props {
	t := b.enclosingTarget(n)
	if t == nil {
		return b.props.before(b.seq[runsAs(n)])
	}
	if ran, ok := b.ranBefore[t]; ok {
		return b.props.ran(ran, t.n, n.offset)
	}
	runs := func(order []*target) ([]*node, bool) {
		var ran []*node
		for _, o := range order {
			if o == t {
				return ran, holds(t.n, b.props.ran(ran, nil, 0))
			}
			if holds(o.n, b.props.ran(ran, nil, 0)) {
				ran = append(ran, o.n)
			}
		}
		return nil, false
	}
	ran, ok := runs(b.runOrder(b.targets[b.defaultTarget]))
	if !ok {
		ran, _ = runs(b.runOrder(t))
	}
	if b.ranBefore != nil {
		b.ranBefore[t] = ran
	}
	return b.props.ran(ran, t.n, n.offset)
}

// inlineIvy adds an Ivy dependency of n that ivyDependency reads from
// group, name, rev and conf, once every file is read (viewAt).
func (b *build) inlineIvy(file string, n *node, group, name, rev, conf string) {
	b.collectors = append(b.collectors, func() error {
		b.ivyDeps = append(b.ivyDeps, ivyDependency(file, n.line, group, name, rev, conf, b.viewAt(n)))
		return nil
	})
}

type located struct {
	file string
	n    *node
}

func (b *build) read(file string) error {
	if b.visited[file] {
		return nil
	}
	b.visited[file] = true
	b.file.index = len(b.visited)
	root, err := readXML(file)
	if err != nil {
		return err
	}
	b.warnings = append(b.warnings, root.warnings...)
	b.file.setPrefix(root.attr("name"))
	if len(b.visited) == 1 {
		b.defaultTarget = root.attr("default")
		if dir := root.attr("basedir"); dir != "" && !b.userBasedir {
			if dir, unresolved := b.props.expand(dir); unresolved == "" {
				// ${basedir} too (ProjectHelper2 in Ant 1.10.15).
				b.basedir = resolvePath(file, dir)
				b.props.replace("basedir", b.basedir)
			}
		}
	}
	return b.walk(file, root)
}

func (b *build) warn(file string, line int, format string, args ...any) {
	b.warnings = append(b.warnings, fmt.Sprintf("%s:%d: ", file, line)+fmt.Sprintf(format, args...))
}

func ivyNamespace(n *node) bool { return strings.Contains(n.space, "org.apache.ivy") }

func (b *build) walk(file string, n *node) error {
	for _, c := range n.children {
		if b.seq == nil {
			b.seq = map[*node]int{}
		}
		b.seq[c] = len(b.seq)
		switch c.name {
		case "property":
			if c.parent.name != "project" && c.parent.name != "target" {
				break // e.g. <ant><property> passes a value to a sub-build
			}
			// One in a target is set when the target runs (props.ran).
			if c.parent.name == "target" {
				b.props.in, b.props.at = c.parent, c.offset
			}
			b.props.seq = b.seq[c] + 1
			if f := c.attr("file"); f != "" {
				b.props.addAntFile(f, b.basedir)
			} else if name := c.attr("name"); name != "" {
				v := c.attr("value")
				if v == "" {
					v = c.attr("location")
				}
				// Kept exact: the value may end up in a password.
				b.props.defineElement(name, v)
			}
			b.props.in, b.props.at, b.props.seq = nil, 0, 0
			continue
		case "import", "include":
			if f := c.attr("file"); f != "" && c.parent.name == "project" {
				target, unresolved := b.props.expandNow(f)
				target = resolvePath(file, target)
				if _, err := os.Stat(target); unresolved != "" || err != nil {
					if c.attr("optional") != "true" {
						b.warn(file, c.line, "imported file %s not found", f)
					}
				} else {
					outer := b.file
					b.file = importedFile(c, outer, b.props)
					err := b.read(target)
					b.file = outer
					if err != nil {
						return err
					}
				}
				continue
			}
		case "target", "extension-point":
			if c.parent.name == "project" {
				b.addTarget(c)
			}
		case "settings", "configure":
			if f := c.attr("file"); f != "" && (ivyNamespace(c) || strings.Contains(strings.ToLower(f), "ivy")) {
				b.settingsDecls = append(b.settingsDecls, c)
				continue
			}
		case "dependency":
			if err := b.dependency(file, c); err != nil {
				return err
			}
			continue
		case "dependencies":
			if f := c.attr("file"); f != "" {
				b.collectors = append(b.collectors, func() error {
					// Against the basedir, as <property file> (#144).
					p := b.viewAt(c)
					f, _ := p.expand(f)
					return b.textFile(b.resolve(f), p)
				})
			}
			if c.attr("pomRef") != "" || c.attr("pomRefId") != "" {
				b.warn(file, c.line, "dependencies taken from a POM are not read here; check the POM with jvmup --tool maven")
			}
			if strings.Contains(c.space, "org.apache.maven.artifact.ant") || c.attr("pathId") != "" || c.attr("filesetId") != "" {
				b.tasks = append(b.tasks, located{file, c})
			}
		case "resolve", "retrieve", "cachepath", "cachefileset":
			if c.attr("inline") == "true" || ivyNamespace(c) {
				if c.attr("inline") == "true" {
					b.inlineIvy(file, c, c.attr("organisation"), c.attr("module"), c.attr("revision"), c.attr("conf"))
				}
			} else if c.name == "resolve" {
				b.tasks = append(b.tasks, located{file, c})
			}
		case "remoterepo", "remoteRepository", "remoterepos":
			// Definitions are only used where a resolve task refers to them.
			if id := c.attr("id"); id != "" {
				if _, dup := b.repoDefs[id]; !dup {
					b.repoDefs[id] = located{file, c}
				}
			}
			continue
		case "taskdef", "typedef", "componentdef", "scriptdef":
			b.taskdefs = append(b.taskdefs, located{file, c})
		case "script", "scriptcondition", "scriptselector", "scriptmapper", "scriptfilter":
			// They make the loader of their classpathref under
			// ant.reuse.loader when they run (loaderKey) (#97).
			if c.attr("classpathref") != "" {
				b.taskdefs = append(b.taskdefs, located{file, c})
			}
		case "attribute":
			// <xslt><factory><attribute classloaderforpath="id"> too.
			if c.attr("classloaderforpath") != "" && c.parent.name == "factory" {
				b.taskdefs = append(b.taskdefs, located{file, c})
			}
		case "path":
			if id := c.attr("id"); id != "" {
				b.paths[id] = located{file, c}
			}
		case "pom":
			if c.attr("file") != "" {
				b.warn(file, c.line, "dependencies in %s are not read here; check it with jvmup --tool maven", c.attr("file"))
			}
		}
		if err := b.walk(file, c); err != nil {
			return err
		}
	}
	return nil
}

func isRepo(n *node) bool {
	return n.name == "remoterepo" || n.name == "remoteRepository" || n.name == "remoterepos"
}

// repositories returns what the resolve tasks use: the repositories each
// nests or references, else the default. That default is
// resolver.repositories (Maven Central unless redefined) for Resolver Ant
// Tasks and central for maven-ant-tasks.
func (b *build) repositories() []model.Repository {
	var out []model.Repository
	tasks := b.tasks
	if len(tasks) == 0 {
		tasks = []located{{n: &node{}}} // resolution happens somewhere unseen
	}
	for _, t := range tasks {
		var found []model.Repository
		nested := false
		var visit func(n *node)
		visit = func(n *node) {
			for _, c := range n.children {
				if isRepo(c) {
					nested = true
					found = append(found, b.repo(t.file, c, map[string]bool{})...)
				} else {
					visit(c)
				}
			}
		}
		visit(t.n)
		if !nested {
			if def, ok := b.repoDefs["resolver.repositories"]; ok {
				found = b.repo(def.file, def.n, map[string]bool{})
			} else {
				found = []model.Repository{model.MavenCentral}
			}
		}
		out = append(out, found...)
	}
	return out
}

// repo resolves a remoterepo, a remoterepos list or a refid to them.
func (b *build) repo(file string, n *node, seen map[string]bool) []model.Repository {
	if ref := n.attr("refid"); ref != "" {
		def, ok := b.repoDefs[ref]
		if !ok {
			b.warn(file, n.line, "repository reference %q not found", ref)
			return nil
		}
		if seen[ref] {
			return nil
		}
		seen[ref] = true
		return b.repo(def.file, def.n, seen)
	}
	if n.name == "remoterepos" {
		var out []model.Repository
		for _, c := range n.children {
			if isRepo(c) {
				out = append(out, b.repo(file, c, seen)...)
			}
		}
		return out
	}
	expanded, unresolved := b.props.expand(n.attr("url"))
	r, err := repository(n.attr("id"), expanded)
	if err == nil && unresolved == "" {
		return []model.Repository{r}
	}
	if redact.Refused(err) {
		b.warn(file, n.line, "%v", err)
	} else if !strings.HasPrefix(expanded, "file:") {
		b.warn(file, n.line, "repository %q has a URL jvmup cannot use: %s", n.attr("id"), redact.URL(expanded))
	}
	return nil
}

func (b *build) dependency(file string, n *node) error {
	if n.attr("refid") != "" {
		return nil
	}
	if n.attr("org") != "" || n.attr("rev") != "" {
		// Ivy 2.3+ inline dependencies nested in an Ivy task.
		b.inlineIvy(file, n, n.attr("org"), n.attr("name"), n.attr("rev"), n.attr("conf"))
		return nil
	}
	if n.parent.name != "dependencies" && n.attr("id") == "" {
		return nil
	}
	c := coords{written: n.attr("coords")}
	if c.written == "" {
		c = coords{group: n.attr("groupId"), artifact: n.attr("artifactId"), version: n.attr("version"), typ: n.attr("type"), scope: n.attr("scope")}
	}
	src, managed, system := &model.Source{File: file, Line: n.line}, n.within("dependencyManagement"), n.attr("systemPath") != ""
	b.collectors = append(b.collectors, func() error {
		b.add(c, src, managed, system, b.viewAt(n))
		return nil
	})
	return nil
}

// add adds the dependency c, its properties expanded with p.
func (b *build) add(c coords, src *model.Source, managed, system bool, p *props) {
	var bad, wrong string
	fields := c.written == ""
	if c.written != "" {
		// Ant expands the attribute, then splits it (#274).
		s, unresolved := p.expand(c.written)
		if parsed, ok := parseCoords(s); ok {
			c, bad = parsed, unresolved
		} else if parts, ok := parseCoords(c.written); ok {
			c, fields = parts, true // a property without a value
		} else {
			// One that is not known may hold more than one part.
			c, bad = coords{artifact: redact.Text(s)}, unresolved
			wrong = "not of the form <groupId>:<artifactId>:<version>[[:<type>[:<classifier>]]:<scope>]"
		}
	} else if c.group == "" || c.artifact == "" {
		wrong = "no groupId or artifactId"
	}
	for _, f := range []*string{&c.group, &c.artifact, &c.version, &c.typ, &c.scope} {
		if !fields {
			break
		}
		var unresolved string
		if *f, unresolved = p.expand(*f); unresolved != "" && bad == "" {
			bad = unresolved
		}
	}
	d := model.Dependency{Group: c.group, Artifact: c.artifact, Version: c.version, Scope: c.scope, Source: src}
	switch {
	case c.typ == "pom" && c.scope == "import":
		d.Kind = model.KindBOM
	case managed:
		d.Scope = "dependencyManagement"
	}
	switch {
	case bad != "":
		d.UncheckedReason = "unresolved property " + bad
	case wrong != "":
		d.UncheckedReason = wrong
	case system || c.scope == "system":
		d.UncheckedReason = "system-scoped dependency"
	}
	b.deps = append(b.deps, d)
}

// manage names the owner of every dependency declared without a version:
// the dependencyManagement that names it, else the first BOM, each as the
// dependencies read it (#144).
func (b *build) manage() {
	managed := map[string]bool{}
	var boms []string
	for _, d := range b.deps {
		switch {
		case d.Kind == model.KindBOM:
			boms = append(boms, d.Group+":"+d.Artifact)
		case d.Scope == "dependencyManagement":
			managed[d.Group+":"+d.Artifact] = true
		}
	}
	for i := range b.deps {
		d := &b.deps[i]
		if strings.TrimSpace(d.Version) != "" || d.UncheckedReason != "" {
			continue
		}
		switch {
		case managed[d.Group+":"+d.Artifact]:
			d.ManagedBy = "dependencyManagement"
		case len(boms) > 0:
			d.ManagedBy = "bom " + boms[0]
		}
	}
}

// textFile reads <dependencies file="...">: one coords string per line,
// everything after # is a comment; p expands them.
func (b *build) textFile(file string, p *props) error {
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		b.warnings = append(b.warnings, "dependencies file not found: "+file)
		return nil
	}
	if err != nil {
		return err
	}
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(nil, len(data)+1) // a line may be as long as the file
	for line := 1; s.Scan(); line++ {
		text, _, _ := strings.Cut(s.Text(), "#")
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		b.add(coords{written: text}, &model.Source{File: file, Line: line}, false, false, p)
	}
	return s.Err()
}

type coords struct {
	group, artifact, version, typ, classifier, scope string
	// written is the text of a dependency given as one string, not yet
	// expanded and split; the parts are empty then.
	written string
}

// The format of Dependency.setCoords in maven-resolver-ant-tasks.
var coordsPattern = regexp.MustCompile(`^([^: ]+):([^: ]+):([^: ]+)((:([^: ]+)(:([^: ]+))?)?:([^: ]+))?$`)

func parseCoords(s string) (coords, bool) {
	m := coordsPattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return coords{}, false
	}
	return coords{group: m[1], artifact: m[2], version: m[3], typ: m[6], classifier: m[8], scope: m[9]}, true
}
