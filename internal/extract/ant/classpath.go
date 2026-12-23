package ant

import (
	"archive/zip"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// What the class path is read from; tests replace them.
var (
	lookupEnv = os.LookupEnv
	userHome  = os.UserHomeDir
	lookPath  = exec.LookPath
)

// Classes that decide how Ivy sends credentials. Ivy 2.5 and later use
// Apache HttpClient 4 when Class.forName finds org.apache.http.client.HttpClient
// from Ivy's own class loader (URLHandlerRegistry.getHttp in Ivy 2.5.3 and
// 2.6.0), else the JDK's HttpURLConnection. Ivy before 2.5 has no
// TimeoutConstrainedURLHandler and does not use HttpClient 4.
const (
	ivyClass        = "org/apache/ivy/Ivy.class"
	ivy25Class      = "org/apache/ivy/util/url/TimeoutConstrainedURLHandler.class"
	httpClientClass = "org/apache/http/client/HttpClient.class"
)

// ivyClient returns the HTTP client Ivy reads the build's repositories
// with, as far as jvmup can see Ant's class path (observed with Ant
// 1.10.18, Ivy 2.5.3 and 2.6.0 and HttpClient 4.5.14):
//
//   - Ant's own class path: $ANT_HOME/lib (ANT_HOME, else the installation
//     of the ant on PATH), ~/.ant/lib unless ANT_ARGS has -nouserlib, the
//     -lib entries of ANT_ARGS, and CLASSPATH unless ANT_ARGS has
//     -noclasspath;
//   - the class path of the <taskdef> that loads Ivy (classpath,
//     classpathref or a nested <classpath>), which counts only when Ivy is
//     not on Ant's own class path: Ant's class loaders ask their parent
//     first, and Ivy looks HttpClient up from the loader that loaded it.
//
// ANT_ARGS, ANT_HOME and CLASSPATH are read as Ant's rc files leave them
// (b.env). -lib on the command line, and jars that the build downloads
// before it resolves, are not seen.
func (b *build) ivyClient() string {
	// In the launcher's order (Launcher.getJarArray in Ant 1.10.15):
	// CLASSPATH, -lib, ~/.ant/lib, then $ANT_HOME/lib; the first Ivy wins.
	var lib []string
	args := strings.Fields(b.env("ANT_ARGS"))
	userLib, classPath := true, true
	for i, a := range args {
		switch a {
		case "-nouserlib":
			userLib = false
		case "-noclasspath":
			classPath = false
		case "-lib":
			if i+1 < len(args) {
				lib = append(lib, pathEntries(launcherPath(args[i+1]), true)...)
			}
		}
	}
	var core []string
	if classPath {
		core = append(core, pathEntries(launcherPath(b.env("CLASSPATH")), false)...)
	}
	core = append(core, lib...)
	if h, err := userHome(); userLib && err == nil && h != "" {
		core = append(core, jarsIn(filepath.Join(h, ".ant", "lib"))...)
	}
	if home := b.antHome(); home != "" {
		core = append(core, jarsIn(filepath.Join(home, "lib"))...)
	}
	var task []string
	if pl, ok := b.plan(); ok {
		ivy := pl.steps[pl.ivy]
		maker := ivy
		key := b.loaderKeyAt(ivy)
		if key != "" {
			maker = pl.steps[pl.maker(b, key)]
		}
		b.gaps = 0
		task = b.classpathAt(maker)
		// A shared loader made without Ivy, when Ant's own class path has
		// none either, leaves Ant unable to define the Ivy tasks: "failed to
		// create task or type antlib:org.apache.ivy.ant:settings" (observed
		// with Ant 1.10.15 and Ivy 2.5.3) (#70). Said only when jvmup read
		// that class path whole, with no jar naming more in its manifest's
		// Class-Path (which Ant's loader follows), and Ivy's own definition
		// names Ivy.
		if maker.n != ivy.n && b.gaps == 0 && !hasClass(core, ivyClass) && !hasClass(task, ivyClass) &&
			!manifestClassPath(task) && hasClass(b.classpathAt(ivy), ivyClass) {
			b.warn(ivy.file, ivy.n.line, "Ivy's <%s> shares the class loader %q, which the <%s> at %s:%d makes first without Ivy on its class path: Ant cannot define the Ivy tasks and the build fails",
				ivy.n.name, key, maker.n.name, maker.file, maker.n.line)
		}
		b.warnByName(pl, core, task)
	}
	return clientOf(core, task)
}

// clientOf is the client of the Ivy that Ant's own class path core, else
// the class path task of Ivy's definition, holds.
func clientOf(core, task []string) string {
	loader := core
	if !hasClass(core, ivyClass) {
		loader = append(append([]string(nil), core...), task...)
	}
	if jar := firstWith(loader, ivyClass); jar != "" && !hasClass([]string{jar}, ivy25Class) {
		return model.ClientIvy
	}
	if hasClass(loader, httpClientClass) {
		return model.ClientIvyHTTPClient
	}
	return model.ClientIvy
}

// warnByName says when running a target that Ant does not run by default
// first (ant other r) gives Ivy another client than the one task gives it:
// a definition in it makes the class loader key, which Ivy's definition
// shares, with another class path (observed with Ant 1.10.15 and Ivy 2.5.3)
// (#97). jvmup runs that target as Ant would, its depends first and then
// the targets of the default run, as Ant runs the targets named on its
// command line one after the other, and compares the client: a target
// whose if or unless does not hold, or a loader that the top level or the
// target's depends make first with a class path that gives the same
// client, warn nothing (#115). The loader keys are those of that run,
// with the properties set as it runs, also where Ivy's definition keeps its
// loader to itself in the default run (#132).
func (b *build) warnByName(pl plan, core, task []string) {
	want := clientOf(core, task)
	ivy := pl.steps[pl.ivy]
	ivyTargets := b.ivyTargets()
	warned := map[*node]bool{}
	// The targets outside the default run that hold a definition.
	defines := map[*target]bool{}
	for _, d := range b.taskdefs {
		if in := b.enclosingTarget(d.n); in != nil && !slices.Contains(pl.order, in) {
			defines[in] = true
		}
	}
	for _, t := range b.targetList {
		order := b.runOrder(t)
		if slices.Contains(pl.order, t) || !slices.ContainsFunc(order, func(d *target) bool { return defines[d] }) {
			continue
		}
		alt, ok := b.planFor(append(order, pl.order...), ivyTargets)
		if !ok || alt.steps[alt.ivy].n != ivy.n {
			continue
		}
		// The loader key, and the definition that makes it, are those of
		// that run, with the properties set as it runs, not with every
		// property jvmup read; the definition may be in a target that t's
		// depends run (observed with Ant 1.10.15: ant other r, a loaderref
		// naming a property that other's depends set) (#132).
		altKey := b.loaderKeyAt(alt.steps[alt.ivy])
		if altKey == "" {
			continue
		}
		maker := alt.steps[alt.maker(b, altKey)]
		in := b.enclosingTarget(maker.n)
		if in == nil || slices.Contains(pl.order, in) || warned[maker.n] {
			continue
		}
		other := clientOf(core, b.classpathAt(maker))
		if other == want {
			continue
		}
		warned[maker.n] = true
		b.warn(maker.file, maker.n.line, "the <%s> in target %q makes the class loader %q, which Ivy's <%s> at %s:%d shares; Ant does not run that target by default, but when it runs first (ant %s ...), Ivy reads the repositories with %s rather than %s",
			maker.n.name, in.name, altKey, ivy.n.name, ivy.file, ivy.n.line, t.name, clientName(other), clientName(want))
	}
}

func clientName(client string) string {
	if client == model.ClientIvyHTTPClient {
		return "Apache HttpClient"
	}
	return "the JDK's HTTP client"
}

// env is the environment variable name as Ant's launcher passes it on:
// ANT_OPTS, ANT_ARGS, ANT_HOME and CLASSPATH as the files it runs first
// leave them (metadata.AntGetenv) (#115).
func (b *build) env(name string) string {
	if b.getenv == nil {
		var warnings []string
		b.getenv, warnings = metadata.AntGetenv(processEnv, runtime.GOOS)
		b.warnings = append(b.warnings, warnings...)
	}
	return b.getenv(name)
}

// processEnv is the environment jvmup runs in.
func processEnv(name string) string {
	v, _ := lookupEnv(name)
	return v
}

// antHome is ANT_HOME, else the installation of the ant on PATH: the
// launcher script's parent folder, following links, or its libexec folder
// (Homebrew installs a script that runs libexec/bin/ant). "" when unknown.
func (b *build) antHome() string {
	if h := strings.TrimSpace(b.env("ANT_HOME")); h != "" {
		return h
	}
	bin, err := lookPath("ant")
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(bin); err == nil {
		bin = real
	}
	dir := filepath.Dir(filepath.Dir(bin))
	for _, home := range []string{dir, filepath.Join(dir, "libexec")} {
		if _, err := os.Stat(filepath.Join(home, "lib", "ant-launcher.jar")); err == nil {
			return home
		}
	}
	return ""
}

// launcherPath splits a path list as Ant's launcher splits -lib and the
// class path: at the system's path separator.
func launcherPath(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool { return r == os.PathListSeparator })
}

// antPathTokens splits a path list as Ant's PathTokenizer splits a task's
// path: at ';' and ':', and on Windows (dos) a one-letter part followed by
// one that starts with \ or / is a drive letter.
func antPathTokens(list string, dos bool) []string {
	var parts []string
	for _, f := range strings.FieldsFunc(list, func(r rune) bool { return r == ';' || r == ':' }) {
		if f = strings.TrimSpace(f); f != "" {
			parts = append(parts, f)
		}
	}
	var out []string
	for i := 0; i < len(parts); i++ {
		t := parts[i]
		if dos && len(t) == 1 && isLetter(t[0]) && i+1 < len(parts) && strings.ContainsAny(parts[i+1][:1], `\/`) {
			t += ":" + parts[i+1]
			i++
		}
		out = append(out, t)
	}
	return out
}

func isLetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// pathEntries returns the jars and class folders of a path list's entries.
// A folder stands for itself, and with jars for the jars in it too: Ant's
// launcher reads -lib so, but not the class path (Launcher.addPath in Ant
// 1.10).
func pathEntries(entries []string, jars bool) []string {
	var out []string
	for _, e := range entries {
		if fi, err := os.Stat(e); err == nil && fi.IsDir() {
			out = append(out, e)
			if jars {
				out = append(out, jarsIn(e)...)
			}
		} else if err == nil {
			out = append(out, e)
		}
	}
	return out
}

func jarsIn(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".jar") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

func hasClass(entries []string, class string) bool { return firstWith(entries, class) != "" }

// manifestClassPath reports whether a jar in entries names a Class-Path in
// its manifest.
func manifestClassPath(entries []string) bool {
	for _, e := range entries {
		r, err := zip.OpenReader(e)
		if err != nil {
			continue
		}
		found := false
		for _, f := range r.File {
			if f.Name != "META-INF/MANIFEST.MF" {
				continue
			}
			if rc, err := f.Open(); err == nil {
				data, _ := io.ReadAll(io.LimitReader(rc, 1<<20))
				rc.Close()
				for line := range strings.Lines(strings.ReplaceAll(string(data), "\r", "")) {
					if len(line) > 11 && strings.EqualFold(line[:11], "Class-Path:") {
						found = true
					}
				}
			}
			break
		}
		r.Close()
		if found {
			return true
		}
	}
	return false
}

// firstWith returns the first jar or class folder that holds class.
func firstWith(entries []string, class string) string {
	for _, e := range entries {
		if fi, err := os.Stat(e); err == nil && fi.IsDir() {
			if _, err := os.Stat(filepath.Join(e, filepath.FromSlash(class))); err == nil {
				return e
			}
			continue
		}
		r, err := zip.OpenReader(e)
		if err != nil {
			continue
		}
		found := false
		for _, f := range r.File {
			if f.Name == class {
				found = true
				break
			}
		}
		r.Close()
		if found {
			return e
		}
	}
	return ""
}

// ivyDefinition reports whether n is a <taskdef> or <typedef> that defines
// an Ivy task, and whether it defines Ivy's resolve task (an antlib, or
// IvyResolve).
func ivyDefinition(n *node) (ivy, resolve bool) {
	if !strings.Contains(n.attr("resource"), "org/apache/ivy") && !strings.Contains(n.attr("uri"), "org.apache.ivy") &&
		!strings.HasPrefix(n.attr("classname"), "org.apache.ivy") {
		return false, false
	}
	return true, n.attr("classname") == "" || n.attr("classname") == "org.apache.ivy.ant.IvyResolve"
}

// definitionClasspath returns the jars and folders of the class path of
// the definition n: its classpath, classpathref and nested <classpath>.
func (b *build) definitionClasspath(n *node) []string {
	if ref := n.attr("classloaderforpath"); ref != "" {
		// XSLT's factory attribute: the loader of that path alone.
		ref, unresolved := b.props.expand(ref)
		if unresolved != "" {
			b.gaps++
		}
		return b.pathRef(ref, map[string]bool{})
	}
	out := b.pathAttr(n.attr("classpath"))
	if ref := n.attr("classpathref"); ref != "" {
		// Ant expands properties in a reference, as loaderKey does.
		ref, unresolved := b.props.expand(ref)
		if unresolved != "" {
			b.gaps++
		}
		out = append(out, b.pathRef(ref, map[string]bool{})...)
	}
	for _, c := range n.children {
		if c.name == "classpath" {
			out = append(out, b.pathElement(c, map[string]bool{})...)
		}
	}
	return out
}

// loaderKey is the reference under which Ant keeps the class loader of a
// definition for others to share (ClasspathUtils.Delegate in Ant 1.10.15):
// its loaderref; without one, when the property ant.reuse.loader is set,
// "ant.loader." and its classpathref. "" when the loader is its own.
//
// The script components (<script>, <scriptcondition>, <scriptselector>,
// <scriptmapper>, <scriptfilter>) take only a classpathref, and XSLT's
// <factory><attribute classloaderforpath="id"> the path id: both keep the
// loader under "ant.loader." and that id when ant.reuse.loader is set
// (ScriptRunnerHelper and XSLTProcess in Ant 1.10.15; observed with Ant
// 1.10.15, Groovy's script engine and Ivy 2.5.3) (#97).
func (b *build) loaderKey(n *node) string {
	if ref := n.attr("loaderref"); ref != "" {
		v, _ := b.props.expand(ref)
		return v
	}
	ref := n.attr("classpathref")
	if n.name == "attribute" {
		ref = n.attr("classloaderforpath")
	}
	if ref != "" {
		if _, set := b.props.lookup("ant.reuse.loader", true); set {
			v, _ := b.props.expand(ref)
			return "ant.loader." + v
		}
	}
	return ""
}

// pathAttr reads a path list attribute, relative to the project's basedir.
func (b *build) pathAttr(list string) []string {
	if list == "" {
		return nil
	}
	expanded, unresolved := b.props.expand(list)
	if unresolved != "" {
		b.gaps++
		return nil
	}
	var entries []string
	for _, e := range antPathTokens(expanded, runtime.GOOS == "windows") {
		entries = append(entries, b.resolve(e))
	}
	return b.taskPathEntries(entries)
}

// taskPathEntries is pathEntries for a task's path, counting each entry
// that does not exist as a gap.
func (b *build) taskPathEntries(entries []string) []string {
	for _, e := range entries {
		if _, err := os.Stat(e); err != nil {
			b.gaps++
		}
	}
	return pathEntries(entries, false)
}

// resolve resolves a task's file name as Ant does: against the project's
// basedir, also in an imported file.
func (b *build) resolve(p string) string {
	p = filepath.FromSlash(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(b.basedir, p)
}

func (b *build) pathRef(id string, seen map[string]bool) []string {
	def, ok := b.paths[id]
	if !ok {
		b.gaps++
	}
	if !ok || seen[id] {
		return nil
	}
	seen[id] = true
	return b.pathElement(def.n, seen)
}

// pathElement reads an Ant path: its path, location and refid attributes,
// and nested <pathelement>, <path> and <fileset> elements.
func (b *build) pathElement(n *node, seen map[string]bool) []string {
	var out []string
	if ref := n.attr("refid"); ref != "" {
		out = append(out, b.pathRef(ref, seen)...)
	}
	out = append(out, b.pathAttr(n.attr("path"))...)
	if loc := n.attr("location"); loc != "" {
		if expanded, unresolved := b.props.expand(loc); unresolved == "" {
			out = append(out, b.taskPathEntries([]string{b.resolve(expanded)})...)
		} else {
			b.gaps++
		}
	}
	for _, c := range n.children {
		switch c.name {
		case "pathelement", "path", "classpath":
			out = append(out, b.pathElement(c, seen)...)
		case "fileset":
			out = append(out, b.fileset(c)...)
		}
	}
	return out
}

// holds reports whether the if and unless attributes of a pattern let it
// count (PatternSet.NameEntry.valid, PropertyHelper.testIfCondition in Ant
// 1.10): a value of true, on or yes holds, false, off or no does not, and
// any other value names a property that must be set.
func (b *build) holds(n *node) bool { return holds(n, b.props) }

// holds is build.holds with the properties p.
func holds(n *node, p *props) bool {
	test := func(attr string) bool {
		v, _ := p.expand(n.attr(attr))
		switch strings.ToLower(v) {
		case "true", "on", "yes":
			return true
		case "false", "off", "no":
			return false
		}
		_, set := p.lookup(v, true)
		return set
	}
	if v := n.attr("if"); v != "" && !test("if") {
		return false
	}
	if v := n.attr("unless"); v != "" && test("unless") {
		return false
	}
	return true
}

// fileset returns the files of a <fileset dir="..."> that its includes
// select and its excludes do not (the includes and excludes attributes and
// nested <include name> and <exclude name>); with no includes, every file.
// Patterns are Ant's, matched against the path below dir (antMatch).
func (b *build) fileset(n *node) []string {
	dir, unresolved := b.props.expand(n.attr("dir"))
	if dir == "" || unresolved != "" {
		b.gaps++
		return nil
	}
	dir = b.resolve(dir)
	if _, err := os.Stat(dir); err != nil {
		b.gaps++
	}
	// Properties in the patterns are expanded; one that is not set stays
	// as written, as in Ant.
	expand := func(s string) string {
		v, _ := b.props.expand(s)
		return v
	}
	split := func(list string) []string {
		return strings.FieldsFunc(expand(list), func(r rune) bool { return r == ',' || r == ' ' })
	}
	includes, excludes := split(n.attr("includes")), split(n.attr("excludes"))
	// Includes that are all switched off select nothing, not everything
	// (PatternSet.makeArray returns an empty list, not none).
	declared := len(includes) > 0
	for _, c := range n.children {
		declared = declared || c.name == "include"
		if !b.holds(c) {
			continue
		}
		if name := expand(c.attr("name")); name != "" && c.name == "include" {
			includes = append(includes, name)
		} else if name != "" && c.name == "exclude" {
			excludes = append(excludes, name)
		}
	}
	if len(includes) == 0 && !declared {
		includes = []string{"**"}
	}
	matches := func(patterns []string, rel string) bool {
		for _, pat := range patterns {
			if antMatch(pat, rel) {
				return true
			}
		}
		return false
	}
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		if rel = filepath.ToSlash(rel); matches(includes, rel) && !matches(excludes, rel) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// antMatch matches a path relative to a fileset's folder against an Ant
// pattern (SelectorUtils.matchPath): ** is any number of folders, * and ?
// stay within one name, and a pattern ending in / or \ ends in **.
func antMatch(pattern, rel string) bool {
	pattern = strings.ReplaceAll(pattern, `\`, "/")
	if strings.HasSuffix(pattern, "/") {
		pattern += "**"
	}
	pat := strings.Split(strings.Trim(pattern, "/"), "/")
	names := strings.Split(rel, "/")
	var match func(pat, names []string) bool
	match = func(pat, names []string) bool {
		if len(pat) == 0 {
			return len(names) == 0
		}
		if pat[0] == "**" {
			for i := 0; i <= len(names); i++ {
				if match(pat[1:], names[i:]) {
					return true
				}
			}
			return false
		}
		if len(names) == 0 {
			return false
		}
		ok, _ := path.Match(pat[0], names[0])
		return ok && match(pat[1:], names[1:])
	}
	return match(pat, names)
}
