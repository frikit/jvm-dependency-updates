package pants

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/starlark"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
)

// This file follows Pants 2.34's options code (src/rust/options:
// config.rs for %(...)s interpolation, fromfile.rs for @file values,
// parse.rs for the string forms of lists and dicts), read from its source.

// placeholder is a %(name)s interpolation.
var placeholder = regexp.MustCompile(`%\(([a-zA-Z0-9_.]+)\)s`)

// maxInterpolation limits nested placeholders: Pants itself recurses
// without end when a value refers to itself.
const maxInterpolation = 32

// interpolationSeeds are the values every config file can interpolate:
// env.NAME for each environment variable, buildroot, homedir, user,
// pants_workdir and pants_distdir.
func interpolationSeeds(root string, environ []string, lookupEnv func(string) (string, bool)) map[string]string {
	seeds := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			seeds["env."+k] = v
		}
	}
	seeds["buildroot"] = root
	if home, err := os.UserHomeDir(); err == nil {
		seeds["homedir"] = home
	}
	seeds["user"] = userName()
	// [GLOBAL].pants_workdir and pants_distdir, from the environment
	// only: Pants reads them before the config files.
	for _, d := range []struct{ name, def string }{{"pants_workdir", ".pants.d"}, {"pants_distdir", "dist"}} {
		seeds[d.name] = filepath.Join(root, d.def)
		for _, env := range []string{"PANTS_GLOBAL_" + strings.ToUpper(d.name), "PANTS_" + strings.ToUpper(d.name)} {
			if v, ok := lookupEnv(env); ok {
				if s, found, err := expandScalar(root, v); err == nil && found {
					seeds[d.name] = s
				}
				break
			}
		}
	}
	return seeds
}

// userName is the login name of the user, as whoami gives it ("unknown"
// when there is none).
func userName() string {
	u, err := user.Current()
	if err != nil || u.Username == "" {
		return "unknown"
	}
	return u.Username[strings.LastIndex(u.Username, `\`)+1:]
}

// interpolate replaces the %(name)s placeholders in the strings of a
// config file, in arrays and tables too, as Pants does when it reads the
// file: with the seeds, the string values of the [DEFAULT] section, and
// those of the value's own section, recursively. A placeholder without a
// value stops Pants; jvmup drops the value and warns.
func interpolate(file string, values map[string]tomlValue, seeds map[string]string) []string {
	section := func(name string, m map[string]string) {
		for _, v := range values {
			if len(v.path) == 2 && v.path[0] == name && v.isString() {
				m[v.path[1]] = v.str
			}
		}
	}
	defaults := map[string]string{}
	for k, v := range seeds {
		defaults[k] = v
	}
	section("DEFAULT", defaults)
	maps := map[string]map[string]string{}
	var warnings []string
	for k, v := range values {
		if v.isTable || v.raw || len(v.path) == 0 {
			continue
		}
		m := maps[v.path[0]]
		if m == nil {
			m = map[string]string{}
			for k, v := range defaults {
				m[k] = v
			}
			if v.path[0] != "DEFAULT" {
				section(v.path[0], m)
			}
			maps[v.path[0]] = m
		}
		var err error
		if v.isList {
			list := make([]string, len(v.list))
			for i, s := range v.list {
				if list[i], err = interpolateString(s, m); err != nil {
					break
				}
			}
			v.list = list
		} else {
			v.str, err = interpolateString(v.str, m)
		}
		if err != nil {
			delete(values, k)
			warnings = append(warnings, fmt.Sprintf("%s: [%s].%s: %v, so Pants stops; the value was skipped", file, v.path[0], strings.Join(v.path[1:], "."), err))
			continue
		}
		values[k] = v
	}
	slices.Sort(warnings)
	return warnings
}

func interpolateString(s string, m map[string]string) (string, error) {
	for range maxInterpolation {
		if !placeholder.MatchString(s) {
			return s, nil
		}
		var missing string
		s = placeholder.ReplaceAllStringFunc(s, func(p string) string {
			name := placeholder.FindStringSubmatch(p)[1]
			v, ok := m[name]
			if !ok && missing == "" {
				missing = name
			}
			return v
		})
		if missing != "" {
			return "", fmt.Errorf("no value for the placeholder %%(%s)s", missing)
		}
		if len(s) > 1<<20 {
			break
		}
	}
	return "", errors.New("the placeholders refer to each other")
}

// fromfileRequest is an @file option value: @path, @?path (optional) or
// @path:trail, the trail naming a value inside a JSON, YAML or TOML file.
type fromfileRequest struct {
	path     string
	trail    []string
	hasTrail bool
	optional bool
}

// parseFromfile reads an option value: a request for @..., else the value
// itself, with @@ standing for a literal @.
func parseFromfile(v string) (*fromfileRequest, string) {
	rest, ok := strings.CutPrefix(v, "@")
	if !ok {
		return nil, v
	}
	if strings.HasPrefix(rest, "@") {
		return nil, rest
	}
	r := &fromfileRequest{path: rest}
	if i := strings.LastIndex(rest, ":"); i >= 0 {
		r.path, r.trail, r.hasTrail = rest[:i], strings.Split(rest[i+1:], "."), true
	}
	r.path, r.optional = strings.CutPrefix(r.path, "?")
	return r, v
}

// fileValue is a value read from a JSON, YAML or TOML file.
type fileValue struct {
	kind byte // 's' string, 'l' list, 'd' dict, 'o' other
	str  string
	list []fileValue
	dict map[string]fileValue
}

// fileType is json, yaml or toml by the file's extension, else "".
func fileType(path string) string {
	switch filepath.Ext(path) {
	case ".json":
		return "json"
	case ".yml", ".yaml":
		return "yaml"
	case ".toml":
		return "toml"
	}
	return ""
}

// read returns the file's content; found is false for an optional file
// that does not exist.
func (r *fromfileRequest) read(root string) (string, bool, error) {
	path := r.path
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if r.optional && errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("Pants stops: @%s cannot be read", r.path)
	}
	return string(data), true, nil
}

// deserialize parses a JSON, YAML or TOML file.
func deserialize(path, content string) (fileValue, error) {
	bad := func() (fileValue, error) {
		return fileValue{}, fmt.Errorf("Pants stops: @%s is not valid %s", path, strings.ToUpper(fileType(path)))
	}
	switch fileType(path) {
	case "json":
		var v any
		if json.Unmarshal([]byte(content), &v) != nil {
			return bad()
		}
		return jsonValue(v), nil
	case "yaml":
		n, err := yamlite.Parse([]byte(content))
		if err != nil {
			return bad()
		}
		return yamlValue(n), nil
	default:
		m, err := readTOML(path, content)
		if err != nil {
			return bad()
		}
		return tomlTree(m), nil
	}
}

func jsonValue(v any) fileValue {
	switch v := v.(type) {
	case string:
		return fileValue{kind: 's', str: v}
	case []any:
		out := fileValue{kind: 'l'}
		for _, it := range v {
			out.list = append(out.list, jsonValue(it))
		}
		return out
	case map[string]any:
		out := fileValue{kind: 'd', dict: map[string]fileValue{}}
		for k, it := range v {
			out.dict[k] = jsonValue(it)
		}
		return out
	}
	return fileValue{kind: 'o'}
}

func yamlValue(n *yamlite.Node) fileValue {
	switch {
	case n.Null():
		return fileValue{kind: 'o'}
	case n.Kind == yamlite.List:
		out := fileValue{kind: 'l'}
		for _, it := range n.Items {
			out.list = append(out.list, yamlValue(it))
		}
		return out
	case n.Kind == yamlite.Map:
		out := fileValue{kind: 'd', dict: map[string]fileValue{}}
		for _, e := range n.Entries {
			out.dict[e.Key] = yamlValue(e.Value)
		}
		return out
	}
	return fileValue{kind: 's', str: n.Value}
}

// tomlTree rebuilds the tables of a TOML document.
func tomlTree(m map[string]tomlValue) fileValue {
	root := fileValue{kind: 'd', dict: map[string]fileValue{}}
	var put func(d *fileValue, path []string, v fileValue)
	put = func(d *fileValue, path []string, v fileValue) {
		if len(path) == 1 {
			if old, ok := d.dict[path[0]]; !ok || old.kind != 'd' || v.kind == 'd' && len(v.dict) > 0 {
				d.dict[path[0]] = v
			}
			return
		}
		child, ok := d.dict[path[0]]
		if !ok || child.kind != 'd' {
			child = fileValue{kind: 'd', dict: map[string]fileValue{}}
		}
		put(&child, path[1:], v)
		d.dict[path[0]] = child
	}
	for _, v := range m {
		switch {
		case len(v.path) == 0:
		case v.isTable:
			put(&root, v.path, fileValue{kind: 'd', dict: map[string]fileValue{}})
		case v.isList:
			out := fileValue{kind: 'l'}
			for _, s := range v.list {
				out.list = append(out.list, fileValue{kind: 's', str: s})
			}
			put(&root, v.path, out)
		case v.raw:
			put(&root, v.path, fileValue{kind: 'o', str: v.str})
		default:
			put(&root, v.path, fileValue{kind: 's', str: v.str})
		}
	}
	return root
}

// follow returns the value at a trail in a file's top-level dict.
func (r *fromfileRequest) follow(v fileValue) (fileValue, error) {
	if v.kind != 'd' {
		return fileValue{}, fmt.Errorf("Pants stops: @%s does not hold a dict", r.path)
	}
	for _, k := range r.trail {
		if v.kind != 'd' {
			return fileValue{}, fmt.Errorf("Pants stops: @%s has no dict at %s", r.path, strings.Join(r.trail, "."))
		}
		next, ok := v.dict[k]
		if !ok {
			return fileValue{}, fmt.Errorf("Pants stops: @%s has no value for %s", r.path, k)
		}
		v = next
	}
	return v, nil
}

// value reads what an @file request stands for: with a trail, the value
// there in a JSON, YAML or TOML file; else (or for another file type) the
// file's text.
func (r *fromfileRequest) value(root string) (fileValue, bool, error) {
	content, found, err := r.read(root)
	if err != nil || !found {
		return fileValue{}, found, err
	}
	if r.hasTrail && fileType(r.path) != "" {
		v, err := deserialize(r.path, content)
		if err == nil {
			v, err = r.follow(v)
		}
		return v, err == nil, err
	}
	return fileValue{kind: 's', str: content}, true, nil
}

// expandScalar is the value of a string option: found is false for a
// missing optional file.
func expandScalar(root, v string) (string, bool, error) {
	r, v := parseFromfile(v)
	if r == nil {
		return v, true, nil
	}
	fv, found, err := r.value(root)
	if err != nil || !found {
		return "", found, err
	}
	if fv.kind != 's' {
		return "", false, fmt.Errorf("Pants stops: @%s does not hold a string", r.path)
	}
	return fv.str, true, nil
}

// errNotUnderstood marks a value jvmup could not parse.
var errNotUnderstood = errors.New("not understood")

// expandList is the edits of a string list option's string value: list
// edits (parseListEdits), or @file. Without a trail a JSON or YAML file
// must hold a list of strings, which replaces the list (a TOML file never
// does, which stops Pants); another file's text is list edits. With a
// trail the value there is a list, which replaces, or a string of edits.
func expandList(root, v string) ([]listEdit, error) {
	r, v := parseFromfile(v)
	text := v
	if r != nil {
		var fv fileValue
		if r.hasTrail {
			var found bool
			var err error
			fv, found, err = r.value(root)
			if err != nil || !found {
				return nil, err
			}
		} else {
			content, found, err := r.read(root)
			if err != nil || !found {
				return nil, err
			}
			fv = fileValue{kind: 's', str: content}
			if fileType(r.path) != "" {
				if fv, err = deserialize(r.path, content); err != nil {
					return nil, err
				}
				if fv.kind != 'l' {
					return nil, fmt.Errorf("Pants stops: @%s does not hold a list of strings", r.path)
				}
			}
		}
		switch fv.kind {
		case 'l':
			e := listEdit{action: '=', items: []string{}}
			for _, it := range fv.list {
				if it.kind != 's' {
					return nil, fmt.Errorf("Pants stops: @%s does not hold a list of strings", r.path)
				}
				e.items = append(e.items, it.str)
			}
			return []listEdit{e}, nil
		case 's':
			text = fv.str
		default:
			return nil, fmt.Errorf("Pants stops: @%s does not hold a list", r.path)
		}
	}
	edits, ok := parseListEdits(text)
	if !ok {
		return nil, errNotUnderstood
	}
	return edits, nil
}

// dictEdit is one edit of a dict option: '=' replaces, '+' adds.
type dictEdit struct {
	action byte
	items  map[string]fileValue
}

// expandDict is the edit of a dict option's string value: "{...}"
// replaces and "+{...}" adds (Python literals), and @file stands for the
// dict in a JSON, YAML or TOML file (at the trail, if any), or for the
// text of another file.
func expandDict(root, v string) ([]dictEdit, error) {
	r, v := parseFromfile(v)
	text := v
	if r != nil {
		r.hasTrail = true
		fv, found, err := r.value(root)
		if err != nil || !found {
			return nil, err
		}
		switch fv.kind {
		case 'd':
			return []dictEdit{{'=', fv.dict}}, nil
		case 's':
			text = fv.str
		default:
			return nil, fmt.Errorf("Pants stops: @%s does not hold a dict", r.path)
		}
	}
	e, ok := parseDictEdit(text)
	if !ok {
		return nil, errNotUnderstood
	}
	return []dictEdit{e}, nil
}

// parseDictEdit reads "{...}" or "+{...}" with Python literal values.
func parseDictEdit(s string) (dictEdit, bool) {
	s = strings.TrimLeft(s, " \t\r\n")
	e := dictEdit{action: '=', items: map[string]fileValue{}}
	if rest, ok := strings.CutPrefix(s, "+"); ok {
		e.action, s = '+', rest
	}
	if !strings.HasPrefix(s, "{") {
		return e, false
	}
	d, ok := pythonValue(s)
	if !ok || d.Kind != starlark.Dict {
		return e, false
	}
	for _, en := range d.Entries {
		if en.Key.Kind != starlark.String {
			return e, false
		}
		if en.Value.Kind == starlark.String {
			e.items[en.Key.Str] = fileValue{kind: 's', str: en.Value.Str}
		} else {
			e.items[en.Key.Str] = fileValue{kind: 'o'}
		}
	}
	return e, true
}
