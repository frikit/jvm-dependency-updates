package metadata

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
)

// millJVMOptions returns the JVM options Mill's launcher starts the JVM
// that resolves with, as its loadMillConfig reads mill-jvm-opts (Mill
// 1.0.6 and 1.4.1 sources; checked with both through logging proxies):
// the first that exists of .mill-jvm-opts, .config/mill-jvm-opts (Mill
// 1.1.7 and later) and the mill-jvm-opts entry of the first root build
// file's header (build.mill.yaml as a whole, then the "//|" header of
// build.mill; before Mill 1.1, build.mill, build.mill.scala and build.sc),
// a string or a list. An empty file still hides the others. Each line of a
// file, and each item of the header, is one option, not split at spaces;
// $VAR and ${VAR} are replaced from the environment and Mill's own
// variables. An option that names a variable that is not set is left out
// (Mill stops on it). source names where they came from.
func millJVMOptions(dir string, getenv func(string) string) (opts []string, source string) {
	if dir == "" {
		return nil, ""
	}
	v := strings.TrimSpace(getenv("MILL_VERSION"))
	if v == "" {
		v = pinnedMillVersion(dir)
	}
	v = strings.TrimSuffix(strings.TrimSuffix(v, "-native"), "-jvm")
	// An unknown version is taken as a current one.
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	vars := map[string]string{
		"PWD": abs, "WORKSPACE": abs, "PWD_URI": dirURI(abs),
		"MILL_VERSION": v, "MILL_BIN_PLATFORM": "1",
	}
	expand := func(items []string) []string {
		var out []string
		for _, item := range items {
			if s, ok := millInterpolate(item, vars, getenv); ok {
				out = append(out, s)
			}
		}
		return out
	}
	files := []string{".mill-jvm-opts"}
	if !before("1.1.7") {
		files = append(files, filepath.Join(".config", "mill-jvm-opts"))
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			continue
		}
		var lines []string
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
			if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
				lines = append(lines, line)
			}
		}
		return expand(lines), filepath.ToSlash(f)
	}
	roots := []string{"build.mill.yaml", "build.mill"}
	if before("1.1.0") {
		roots = []string{"build.mill", "build.mill.scala", "build.sc"}
	}
	for _, f := range roots {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			continue
		}
		header := string(data)
		if !strings.HasSuffix(f, ".yaml") {
			header = millHeader(header)
		}
		root, err := yamlite.Parse([]byte(header))
		if err != nil || root == nil || root.Kind != yamlite.Map {
			return nil, ""
		}
		n := root.Get("mill-jvm-opts")
		var items []string
		switch {
		case n == nil || n.Null():
		case n.Kind == yamlite.List:
			for _, item := range n.Items {
				if s, ok := item.Text(); ok {
					items = append(items, s)
				}
			}
		default:
			if s, ok := n.Text(); ok {
				items = append(items, s)
			}
		}
		source := "mill-jvm-opts in " + f
		if !strings.HasSuffix(f, ".yaml") {
			source = "mill-jvm-opts in the header of " + f
		}
		return expand(items), source
	}
	return nil, ""
}

// millHeader is the YAML of a build file's "//|" header: the lines that
// start with "//| " at the start of the file (after a "#!" line), without
// that prefix.
func millHeader(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "#!") {
		lines = lines[1:]
	}
	var out []string
	for _, line := range lines {
		if !strings.HasPrefix(line, "//|") {
			break
		}
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(line, "//|"), " "))
	}
	return strings.Join(out, "\n")
}

// millEnvVar is a variable Mill puts into an option: $NAME or ${NAME}, and
// $$ or ${$} for a $ (mill.constants.Util.interpolateEnvVars).
var millEnvVar = regexp.MustCompile(`\$\{(\$|[A-Z_][A-Z0-9_]*)\}|\$(\$|[A-Z_][A-Z0-9_]*)`)

// millInterpolate replaces the variables in s as Mill does, Mill's own
// vars over the environment; ok is false when one is not set.
func millInterpolate(s string, vars map[string]string, getenv func(string) string) (string, bool) {
	ok := true
	out := millEnvVar.ReplaceAllStringFunc(s, func(m string) string {
		sub := millEnvVar.FindStringSubmatch(m)
		name := sub[1] + sub[2]
		if name == "$" {
			return "$"
		}
		if v, set := vars[name]; set {
			return v
		}
		v := getenv(name)
		ok = ok && v != ""
		return v
	})
	return out, ok
}

// dirURI is the file: URI of a directory, as java.nio's Path.toUri gives
// it (with a trailing slash).
func dirURI(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/x on Windows
	}
	return (&url.URL{Scheme: "file", Path: strings.TrimSuffix(p, "/") + "/"}).String()
}
