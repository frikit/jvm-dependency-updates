package pants

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

// optionSource is one layer of Pants options: a config file, or the
// PANTS_* environment variables. Keys are named as in pants.toml
// ("coursier.repos").
type optionSource struct {
	name   string // for warnings: the file, or "the environment"
	values map[string]tomlValue
	env    map[string]string // the variable each key came from, for env
	// root is the build root, which @file paths are relative to.
	root string
}

// envOptions are the options jvmup reads, by the variable that sets them
// (PANTS_<SCOPE>_<OPTION>).
var envOptions = map[string]string{
	"PANTS_COURSIER_REPOS":            "coursier.repos",
	"PANTS_COURSIER_VERSION":          "coursier.version",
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
// the command line, which jvmup cannot see, come last. The strings of
// config and rc files have their %(...)s placeholders replaced.
func optionSources(file string, environ []string) ([]optionSource, []string, error) {
	root := filepath.Dir(file)
	envMap := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	lookupEnv := func(k string) (string, bool) { v, ok := envMap[k]; return v, ok }
	seeds := interpolationSeeds(root, environ, lookupEnv)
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
		if err == nil {
			warnings = append(warnings, interpolate(name, m, seeds)...)
		}
		return optionSource{name: name, values: m, root: root}, err
	}
	env := optionSource{name: "the environment", values: map[string]tomlValue{}, env: map[string]string{}, root: root}
	for name, key := range envOptions {
		if v, ok := lookupEnv(name); ok {
			env.values[key], env.env[key] = tomlValue{str: v}, name
		}
	}
	files := []string{file}
	if v, ok := lookupEnv("PANTS_CONFIG_FILES"); ok {
		edits, err := expandList(root, v)
		if errors.Is(err, errNotUnderstood) {
			return nil, nil, fmt.Errorf("PANTS_CONFIG_FILES value %q is not a Pants list", v)
		} else if err != nil {
			return nil, nil, fmt.Errorf("PANTS_CONFIG_FILES: %v", err)
		}
		files = applyListEdits(files, edits)
	}
	var srcs []optionSource
	for _, f := range files {
		path := resolve(f)
		name := f
		if path == file {
			name = "pants.toml"
		}
		src, err := read(path, name)
		if path == file && err != nil {
			return nil, nil, err
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Pants config file %s (PANTS_CONFIG_FILES) cannot be read; its options are not used", f))
			continue
		}
		srcs = append(srcs, src)
	}
	bootstrap := append(slices.Clone(srcs), optionSource{name: env.name, values: map[string]tomlValue{}, env: map[string]string{}, root: root})
	for _, name := range []string{"PANTS_PANTSRC", "PANTS_PANTSRC_FILES"} {
		if v, ok := lookupEnv(name); ok {
			key := "GLOBAL." + strings.ToLower(strings.TrimPrefix(name, "PANTS_"))
			bootstrap[len(bootstrap)-1].values[key] = tomlValue{str: v}
			bootstrap[len(bootstrap)-1].env[key] = name
		}
	}
	pantsrc, ok, w := scalarOption(bootstrap, "GLOBAL.pantsrc")
	warnings = append(warnings, w...)
	if !ok || !strings.EqualFold(strings.TrimSpace(pantsrc), "false") {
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

// where names a value's source for a warning.
func (src optionSource) where(key string) string {
	if name := src.env[key]; name != "" {
		return name
	}
	return src.name
}

// skipped is the warning for a value jvmup does not use. The value is left
// out: a JVM option may hold a password.
func skipped(src optionSource, key string, err error) string {
	section, option, _ := strings.Cut(key, ".")
	if errors.Is(err, errNotUnderstood) {
		return fmt.Sprintf("%s: the value of [%s].%s was not understood and was skipped", src.where(key), section, option)
	}
	return fmt.Sprintf("%s: the value of [%s].%s was skipped: %v", src.where(key), section, option, err)
}

// keys are where a source holds an option: in a config file the [DEFAULT]
// section, then the option's own section.
func (src optionSource) keys(key string) []string {
	if src.env != nil {
		return []string{key}
	}
	_, option, _ := strings.Cut(key, ".")
	return []string{"DEFAULT." + option, key}
}

// scalarOption is the value of a string option: the last source's, a
// config file's own section winning over its [DEFAULT].
func scalarOption(srcs []optionSource, key string) (string, bool, []string) {
	value, found := "", false
	var warnings []string
	for _, src := range srcs {
		for _, k := range src.keys(key) {
			v, ok := src.values[k]
			if !ok || v.isList || v.isTable {
				continue
			}
			s, ok, err := v.str, true, error(nil)
			if !v.raw {
				s, ok, err = expandScalar(src.root, v.str)
			}
			if err != nil {
				warnings = append(warnings, skipped(src, key, err))
			} else if ok {
				value, found = s, true
			}
		}
	}
	return value, found, warnings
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
// add; @file reads it from a file (expandList). A config file's [DEFAULT]
// edits come before those of the option's section. Removals apply after
// the adds of every source, unless a later replacement drops them. A
// value jvmup cannot read is skipped with a warning.
func listOption(srcs []optionSource, key string, def []string) ([]string, []string) {
	var warnings []string
	edits := []listEdit{{'=', slices.Clone(def)}}
	for _, src := range srcs {
		for _, k := range src.keys(key) {
			if v, ok := src.values[k]; ok && !v.isTable {
				switch {
				case v.isList:
					edits = append(edits, listEdit{'=', v.list})
				case v.raw:
					warnings = append(warnings, skipped(src, key, errNotUnderstood))
				default:
					e, err := expandList(src.root, v.str)
					if err != nil {
						warnings = append(warnings, skipped(src, key, err))
					}
					edits = append(edits, e...)
				}
			}
			if v, ok := src.values[k+".add"]; ok && v.isList {
				edits = append(edits, listEdit{'+', v.list})
			}
			if v, ok := src.values[k+".remove"]; ok && v.isList {
				edits = append(edits, listEdit{'-', v.list})
			}
		}
	}
	return applyListEdits(nil, edits), warnings
}

// dictOption is the value of a dict option of strings, as Pants builds
// it: each source's edits in order, an edit replacing the dict or adding
// to it. In a config file a TOML table replaces it, unless it is just
// {add = {...}}, which adds; a string is an edit (expandDict). A config
// file's [DEFAULT] edits come before those of the option's section.
// Values that are not strings are left out.
func dictOption(srcs []optionSource, key string) (map[string]string, []string) {
	var warnings []string
	out := map[string]string{}
	apply := func(e dictEdit) {
		if e.action == '=' {
			out = map[string]string{}
		}
		for k, v := range e.items {
			if v.kind == 's' {
				out[k] = v.str
			} else {
				delete(out, k)
			}
		}
	}
	for _, src := range srcs {
		for _, k := range src.keys(key) {
			v, ok := src.values[k]
			switch {
			case !ok:
			case v.isTable:
				tree := tomlTree(src.values)
				for _, p := range v.path {
					tree = tree.dict[p]
				}
				if add, ok := tree.dict["add"]; ok && len(tree.dict) == 1 && add.kind == 'd' {
					apply(dictEdit{'+', add.dict})
				} else {
					apply(dictEdit{'=', tree.dict})
				}
			case v.isList || v.raw:
				warnings = append(warnings, skipped(src, key, errNotUnderstood))
			default:
				edits, err := expandDict(src.root, v.str)
				if err != nil {
					warnings = append(warnings, skipped(src, key, err))
				}
				for _, e := range edits {
					apply(e)
				}
			}
		}
	}
	return out, warnings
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
// value jvmup cannot read. %(...)s is not special here: Pants replaces
// placeholders in config files only, before this.
func parseListEdits(s string) ([]listEdit, bool) {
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
