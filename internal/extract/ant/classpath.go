package ant

import (
	"archive/zip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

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
// -lib on the command line, ~/.antrc and ant.conf, and jars that the build
// downloads before it resolves, are not seen.
func (b *build) ivyClient() string {
	var core []string
	home := antHome()
	if home != "" {
		core = append(core, jarsIn(filepath.Join(home, "lib"))...)
	}
	args := strings.Fields(env("ANT_ARGS"))
	userLib, classPath := true, true
	for i, a := range args {
		switch a {
		case "-nouserlib":
			userLib = false
		case "-noclasspath":
			classPath = false
		case "-lib":
			if i+1 < len(args) {
				core = append(core, pathEntries(splitPath(args[i+1]))...)
			}
		}
	}
	if h, err := userHome(); userLib && err == nil && h != "" {
		core = append(core, jarsIn(filepath.Join(h, ".ant", "lib"))...)
	}
	if classPath {
		core = append(core, pathEntries(splitPath(env("CLASSPATH")))...)
	}
	task := b.ivyTaskClasspath()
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

func env(name string) string {
	v, _ := lookupEnv(name)
	return v
}

// antHome is ANT_HOME, else the installation of the ant on PATH: the
// launcher script's parent folder, following links, or its libexec folder
// (Homebrew installs a script that runs libexec/bin/ant). "" when unknown.
func antHome() string {
	if h := strings.TrimSpace(env("ANT_HOME")); h != "" {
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

// splitPath splits an Ant or Java path list: at ';' and, except on
// Windows, at ':'.
func splitPath(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool { return r == ';' || r == ':' && runtime.GOOS != "windows" })
}

// pathEntries returns the jars and class folders of a path list's entries:
// a folder stands for itself and for the jars in it, as -lib reads it.
func pathEntries(entries []string) []string {
	var out []string
	for _, e := range entries {
		if fi, err := os.Stat(e); err == nil && fi.IsDir() {
			out = append(out, e)
			out = append(out, jarsIn(e)...)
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

// ivyTaskClasspath returns the jars and folders of the class path of the
// <taskdef> or <typedef> that loads Ivy's tasks.
func (b *build) ivyTaskClasspath() []string {
	var out []string
	for _, t := range b.taskdefs {
		n := t.n
		if !strings.Contains(n.attr("resource"), "org/apache/ivy") && !strings.Contains(n.attr("uri"), "org.apache.ivy") &&
			!strings.HasPrefix(n.attr("classname"), "org.apache.ivy") {
			continue
		}
		out = append(out, b.pathAttr(t.file, n.attr("classpath"))...)
		if ref := n.attr("classpathref"); ref != "" {
			out = append(out, b.pathRef(ref, map[string]bool{})...)
		}
		for _, c := range n.children {
			if c.name == "classpath" {
				out = append(out, b.pathElement(t.file, c, map[string]bool{})...)
			}
		}
	}
	return out
}

// pathAttr reads a path list attribute, relative to the build file.
func (b *build) pathAttr(file, list string) []string {
	if list == "" {
		return nil
	}
	expanded, unresolved := b.props.expand(list)
	if unresolved != "" {
		return nil
	}
	var entries []string
	for _, e := range splitPath(expanded) {
		entries = append(entries, resolvePath(file, e))
	}
	return pathEntries(entries)
}

func (b *build) pathRef(id string, seen map[string]bool) []string {
	def, ok := b.paths[id]
	if !ok || seen[id] {
		return nil
	}
	seen[id] = true
	return b.pathElement(def.file, def.n, seen)
}

// pathElement reads an Ant path: its path, location and refid attributes,
// and nested <pathelement>, <path> and <fileset> elements.
func (b *build) pathElement(file string, n *node, seen map[string]bool) []string {
	var out []string
	if ref := n.attr("refid"); ref != "" {
		out = append(out, b.pathRef(ref, seen)...)
	}
	out = append(out, b.pathAttr(file, n.attr("path"))...)
	if loc := n.attr("location"); loc != "" {
		if expanded, unresolved := b.props.expand(loc); unresolved == "" {
			out = append(out, pathEntries([]string{resolvePath(file, expanded)})...)
		}
	}
	for _, c := range n.children {
		switch c.name {
		case "pathelement", "path", "classpath":
			out = append(out, b.pathElement(file, c, seen)...)
		case "fileset":
			out = append(out, b.fileset(file, c)...)
		}
	}
	return out
}

// fileset returns the files of a <fileset dir="..."> that its includes
// (the includes attribute and nested <include name>) select; with none,
// every file. A pattern is matched against the file name, and one with
// ** against the names in sub-folders too. Excludes are not read.
func (b *build) fileset(file string, n *node) []string {
	dir, unresolved := b.props.expand(n.attr("dir"))
	if dir == "" || unresolved != "" {
		return nil
	}
	dir = resolvePath(file, dir)
	var patterns []string
	patterns = append(patterns, strings.FieldsFunc(n.attr("includes"), func(r rune) bool { return r == ',' || r == ' ' })...)
	for _, c := range n.children {
		if c.name == "include" && c.attr("name") != "" {
			patterns = append(patterns, c.attr("name"))
		}
	}
	deep := len(patterns) == 0
	for _, p := range patterns {
		deep = deep || strings.Contains(p, "**")
	}
	var out []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir && !deep {
				return filepath.SkipDir
			}
			return nil
		}
		match := len(patterns) == 0
		for _, pat := range patterns {
			if ok, _ := path.Match(path.Base(pat), d.Name()); ok {
				match = true
			}
		}
		if match {
			out = append(out, p)
		}
		return nil
	})
	return out
}
