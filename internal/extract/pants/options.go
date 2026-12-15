package pants

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

// optionSource is one layer of Pants options: a config file, or the
// PANTS_* environment variables. Keys are named as in pants.toml
// ("coursier.repos").
type optionSource struct {
	name   string // for warnings: the file, or "the environment"
	values map[string]tomlValue
	env    map[string]string // the variable each key came from, for env
}

// envOptions are the options jvmup reads, by the variable that sets them
// (PANTS_<SCOPE>_<OPTION>).
var envOptions = map[string]string{
	"PANTS_COURSIER_REPOS":            "coursier.repos",
	"PANTS_COURSIER_JVM_OPTIONS":      "coursier.jvm_options",
	"PANTS_JVM_DEFAULT_RESOLVE":       "jvm.default_resolve",
	"PANTS_SCALA_VERSION_FOR_RESOLVE": "scala.version_for_resolve",
}

// defaultPantsrcFiles is the default of [GLOBAL].pantsrc_files.
var defaultPantsrcFiles = []string{"/etc/pantsrc", "~/.pants.rc", ".pants.rc"}

// optionSources returns the layers of Pants options in the order Pants
// (2.34, src/rust/options) applies them, a later one winning: the config
// files (pants.toml, or the list PANTS_CONFIG_FILES edits), then, unless
// [GLOBAL].pantsrc is false, the rc files of [GLOBAL].pantsrc_files
// (/etc/pantsrc, ~/.pants.rc and .pants.rc by default; TOML like
// pants.toml) that exist, then the PANTS_* environment variables. Flags on
// the command line, which jvmup cannot see, come last.
func optionSources(file string, lookupEnv func(string) (string, bool)) ([]optionSource, []string, error) {
	root := filepath.Dir(file)
	var warnings []string
	resolve := func(f string) string {
		if rest, ok := strings.CutPrefix(f, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil {
				return filepath.Join(home, rest)
			}
		}
		if !filepath.IsAbs(f) {
			return filepath.Join(root, f)
		}
		return f
	}
	read := func(path, name string) (optionSource, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return optionSource{}, err
		}
		m, err := readTOML(path, string(data))
		return optionSource{name: name, values: m}, err
	}
	env := optionSource{name: "the environment", values: map[string]tomlValue{}, env: map[string]string{}}
	for name, key := range envOptions {
		if v, ok := lookupEnv(name); ok {
			env.values[key], env.env[key] = tomlValue{str: v}, name
		}
	}
	files := []string{file}
	if v, ok := lookupEnv("PANTS_CONFIG_FILES"); ok {
		edits, ok := parseListEdits(v)
		if !ok {
			return nil, nil, fmt.Errorf("PANTS_CONFIG_FILES value %q is not a Pants list", v)
		}
		files = applyListEdits(files, edits)
	}
	var srcs []optionSource
	for _, f := range files {
		path := resolve(f)
		src, err := read(path, f)
		if path == file && err != nil {
			return nil, nil, err
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Pants config file %s (PANTS_CONFIG_FILES) cannot be read; its options are not used", f))
			continue
		}
		if path == file {
			src.name = "pants.toml"
		}
		srcs = append(srcs, src)
	}
	bootstrap := append(slices.Clone(srcs), optionSource{name: env.name, values: map[string]tomlValue{}})
	for _, name := range []string{"PANTS_PANTSRC", "PANTS_PANTSRC_FILES"} {
		if v, ok := lookupEnv(name); ok {
			bootstrap[len(bootstrap)-1].values["GLOBAL."+strings.ToLower(strings.TrimPrefix(name, "PANTS_"))] = tomlValue{str: v}
		}
	}
	if v, ok := scalarOption(bootstrap, "GLOBAL.pantsrc"); !ok || !strings.EqualFold(strings.TrimSpace(v), "false") {
		rcFiles, w := listOption(bootstrap, "GLOBAL.pantsrc_files", defaultPantsrcFiles)
		warnings = append(warnings, w...)
		for _, f := range rcFiles {
			path := resolve(f)
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				continue
			}
			src, err := read(path, f)
			if err != nil {
				return nil, nil, err
			}
			srcs = append(srcs, src)
		}
	}
	return append(srcs, env), warnings, nil
}

// scalarOption is the value of a string option: the last source's.
func scalarOption(srcs []optionSource, key string) (string, bool) {
	value, found := "", false
	for _, src := range srcs {
		if v, ok := src.values[key]; ok && !v.isList {
			value, found = v.str, true
		}
	}
	return value, found
}

// listEdit is one edit of a Pants list option.
type listEdit struct {
	action byte // '=' replace, '+' add, '-' remove
	items  []string
}

// listOption is the value of a list option, as Pants (2.34,
// options/src/lib.rs) builds it: from def, each source's edits in order. In
// a config file a TOML array replaces the list, and .add and .remove (or
// {add = [...], remove = [...]}) add and remove items; a string, also in an
// environment variable, is an edit: "[...]" replaces, "+[...]" adds,
// "-[...]" removes, joined by commas, and any other text is one item to
// add. Removals apply after the adds of every source, unless a later
// replacement drops them. A value jvmup cannot read is skipped with a
// warning.
func listOption(srcs []optionSource, key string, def []string) ([]string, []string) {
	var warnings []string
	edits := []listEdit{{'=', slices.Clone(def)}}
	section, option, _ := strings.Cut(key, ".")
	for _, src := range srcs {
		if v, ok := src.values[key]; ok {
			if v.isList {
				edits = append(edits, listEdit{'=', v.list})
			} else if e, ok := parseListEdits(v.str); ok {
				edits = append(edits, e...)
			} else {
				where := src.name
				if name := src.env[key]; name != "" {
					where = name
				}
				warnings = append(warnings, fmt.Sprintf("%s: [%s].%s value %q was not understood and was skipped", where, section, option, buildfiles.Redact(v.str)))
			}
		}
		if v, ok := src.values[key+".add"]; ok && v.isList {
			edits = append(edits, listEdit{'+', v.list})
		}
		if v, ok := src.values[key+".remove"]; ok && v.isList {
			edits = append(edits, listEdit{'-', v.list})
		}
	}
	return applyListEdits(nil, edits), warnings
}

// applyListEdits applies edits to list as Pants' apply_list_edits does.
func applyListEdits(list []string, edits []listEdit) []string {
	list = slices.Clone(list)
	var removals []string
	for _, e := range edits {
		switch e.action {
		case '=':
			list, removals = slices.Clone(e.items), nil
		case '+':
			list = append(list, e.items...)
		case '-':
			removals = append(removals, e.items...)
		}
	}
	return slices.DeleteFunc(list, func(s string) bool { return slices.Contains(removals, s) })
}

// parseListEdits reads a string list option value: an implicit add of the
// whole text, unless it starts with white space, "[", "(", "+[", "+(",
// "-[" or "-(", when it must be edits joined by commas. ok is false for a
// value jvmup cannot read, such as one with %(...)s interpolation.
func parseListEdits(s string) ([]listEdit, bool) {
	if strings.Contains(s, "%(") {
		return nil, false
	}
	if s == "" {
		return []listEdit{{'+', []string{""}}}, true
	}
	if !strings.HasPrefix(s, " ") && !strings.HasPrefix(s, "\t") && !strings.HasPrefix(s, "\n") &&
		!strings.HasPrefix(s, "[") && !strings.HasPrefix(s, "(") &&
		!strings.HasPrefix(s, "+[") && !strings.HasPrefix(s, "+(") &&
		!strings.HasPrefix(s, "-[") && !strings.HasPrefix(s, "-(") {
		return []listEdit{{'+', []string{s}}}, true
	}
	var edits []listEdit
	rest := strings.TrimSpace(s)
	for {
		action := byte('=')
		if strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, "-") {
			action, rest = rest[0], rest[1:]
		}
		closer := byte(']')
		if strings.HasPrefix(rest, "(") {
			closer = ')'
		}
		end := strings.IndexByte(rest, closer)
		if end < 0 || !(strings.HasPrefix(rest, "[") || strings.HasPrefix(rest, "(")) {
			return nil, false
		}
		v, ok := pythonValue(rest[:end+1])
		if !ok || (v.Kind != starlark.List && v.Kind != starlark.Tuple) {
			return nil, false
		}
		e := listEdit{action: action, items: []string{}}
		for _, it := range v.Items {
			if it.Kind != starlark.String {
				return nil, false
			}
			e.items = append(e.items, it.Str)
		}
		edits = append(edits, e)
		rest = strings.TrimSpace(rest[end+1:])
		if rest == "" {
			return edits, true
		}
		var found bool
		if rest, found = strings.CutPrefix(rest, ","); !found {
			return nil, false
		}
		rest = strings.TrimSpace(rest)
	}
}
