package pants

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	stdmaps "maps"
	"math"
	"math/big"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/starlark"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
)

// This file follows Pants 2.34's options code (src/rust/options:
// config.rs for %(...)s interpolation, fromfile.rs for @file values,
// parse.rs for the string forms of lists and dicts), read from its source.

// placeholder is a %(name)s interpolation.
var placeholder = regexp.MustCompile(`%\(([a-zA-Z0-9_.]+)\)s`)

// maxInterpolation, maxInterpolated and maxInterpolatedFile limit what
// jvmup expands: the rounds of replacement, the length of a value, which
// grows with each round, and the bytes written for all the values of a
// config file (array items included), each round counting. Pants has no
// limit (and recurses without end when a value refers to itself).
const (
	maxInterpolation    = 64
	maxInterpolated     = 1 << 20
	maxInterpolatedFile = 8 << 20
)

// unreadValue is a value interpolate dropped as past jvmup's limits: its
// key's parts and the warning.
type unreadValue struct {
	path    []string
	warning string
}

// errInterpolationLimit is for a value past jvmup's limits: not a reason
// Pants stops.
var errInterpolationLimit = errors.New("placeholders that expand past what jvmup reads")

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
// those of the value's own section, recursively. Pants interpolates every
// section when it loads the file, so a placeholder without a value
// anywhere stops it (a ParseError; placeholders that refer to each other
// overflow its stack; checked with Pants 2.33.2): jvmup drops the value
// and returns why Pants stops. A value past jvmup's limits is dropped too,
// and named in unread with the warning.
func interpolate(file string, values map[string]tomlValue, seeds map[string]string) (warnings []string, unread map[string]unreadValue) {
	// The string values of each section, read once.
	strs := map[string]map[string]string{}
	for _, v := range values {
		if len(v.path) == 2 && v.isString() {
			if strs[v.path[0]] == nil {
				strs[v.path[0]] = map[string]string{}
			}
			strs[v.path[0]][v.path[1]] = v.str
		}
	}
	section := func(name string, m map[string]string) {
		stdmaps.Copy(m, strs[name])
	}
	defaults := map[string]string{}
	for k, v := range seeds {
		defaults[k] = v
	}
	section("DEFAULT", defaults)
	maps := map[string]*sectionVars{}
	unread = map[string]unreadValue{}
	budget := maxInterpolatedFile
	// In order: which value the budget runs out at does not change.
	for _, k := range slices.Sorted(stdmaps.Keys(values)) {
		v := values[k]
		if v.isTable || v.raw || len(v.path) == 0 {
			continue
		}
		m := maps[v.path[0]]
		if m == nil {
			vars := stdmaps.Clone(defaults)
			if v.path[0] != "DEFAULT" {
				section(v.path[0], vars)
			}
			m = &sectionVars{vars: vars, cycles: map[string]int{}}
			maps[v.path[0]] = m
		}
		var err error
		if v.isList {
			list := make([]string, len(v.list))
			for i, s := range v.list {
				if list[i], err = interpolateString(s, m, &budget); err != nil {
					break
				}
			}
			v.list = list
			for _, s := range v.nested {
				if err != nil {
					break
				}
				_, err = interpolateString(s, m, &budget)
			}
		} else {
			v.str, err = interpolateString(v.str, m, &budget)
		}
		if err != nil {
			delete(values, k)
			prefix := stopPrefix
			if errors.Is(err, errInterpolationLimit) {
				prefix = "jvmup skips a value: "
			}
			w := fmt.Sprintf(prefix+"%v in config file %s, section %s, key %s", err, file, v.path[0], strings.Join(v.path[1:], "."))
			if prefix != stopPrefix {
				unread[k] = unreadValue{path: v.path, warning: w}
			}
			warnings = append(warnings, w)
			continue
		}
		values[k] = v
	}
	slices.Sort(warnings)
	return warnings, unread
}

// interpolateString replaces the placeholders of s as Pants'
// interpolate_string does: each round replaces every placeholder with its
// value, and the result is interpolated again until none is left. A
// placeholder without a value stops Pants, and so do values that refer to
// each other (it recurses without end). The length, and the file's budget
// of bytes written, are checked while the value is built.
func interpolateString(s string, sv *sectionVars, budget *int) (string, error) {
	m := sv.vars
	for range maxInterpolation {
		matches := placeholder.FindAllStringSubmatchIndex(s, -1)
		if len(matches) == 0 {
			return s, nil
		}
		var b strings.Builder
		last := 0
		add := func(piece string) bool {
			if b.Len()+len(piece) > maxInterpolated || len(piece) > *budget {
				return false
			}
			*budget -= len(piece)
			b.WriteString(piece)
			return true
		}
		for _, mt := range matches {
			name := s[mt[2]:mt[3]]
			v, ok := m[name]
			if !ok {
				return "", fmt.Errorf("Unknown value for placeholder `%s`", name)
			}
			if !add(s[last:mt[0]]) || !add(v) {
				return "", sv.limit(s)
			}
			last = mt[1]
		}
		if !add(s[last:]) {
			return "", sv.limit(s)
		}
		s = b.String()
	}
	return "", sv.limit(s)
}

// sectionVars are the values a section's placeholders take, and what
// limit learned of them: 1 while a name is being followed, 2 when its
// placeholders lead to no cycle, 3 when they do. Each name is followed
// once per section, however many values fail.
type sectionVars struct {
	vars   map[string]string
	cycles map[string]int
}

// limit is the error for s past jvmup's limits: Pants stops when its
// placeholders lead back to one another, else it would expand it.
func (sv *sectionVars) limit(s string) error {
	state := sv.cycles
	var cycle func(text string) bool
	cycle = func(text string) bool {
		for _, mt := range placeholder.FindAllStringSubmatch(text, -1) {
			name := mt[1]
			switch state[name] {
			case 1, 3:
				return true
			case 2:
				continue
			}
			v, ok := sv.vars[name]
			if !ok {
				continue
			}
			state[name] = 1
			if cycle(v) {
				state[name] = 3
				return true
			}
			state[name] = 2
		}
		return false
	}
	if cycle(s) {
		return errors.New("placeholders that refer to each other")
	}
	return errInterpolationLimit
}

// stopPrefix starts the reasons Pants stops for. readConfig takes them out
// of the warnings: every dependency is then unchecked with the first.
const stopPrefix = "Pants stops: "

// jvmupStopPrefix starts the reasons jvmup stops the lookups for: a value
// it cannot read that could send them elsewhere.
const jvmupStopPrefix = "jvmup stops: "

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
	kind byte // 's' string, 'l' list, 'd' dict, 'n' null, 'o' other
	// falsy is set for an 'o' value Python takes as false: False or a
	// number equal to 0.
	falsy bool
	str   string
	list  []fileValue
	dict  map[string]fileValue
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
		return "", false, fmt.Errorf(stopPrefix+"@%s cannot be read", r.path)
	}
	return string(data), true, nil
}

// deserialize parses a JSON, YAML or TOML file. typed is how Pants reads
// a file with a trail, or a dict (fromfile.rs read_value_from_file: a map of
// its untagged Val): a plain YAML scalar is then a null, boolean, integer or
// float when it reads as one (serde_yaml 0.9 visit_untagged_scalar), and a
// null anywhere fails the file, as Val has no null. Without (a list of
// strings) every YAML scalar is a string (serde_yaml deserialize_str).
func deserialize(path, content string, typed bool) (fileValue, error) {
	bad := func() (fileValue, error) {
		return fileValue{}, fmt.Errorf(stopPrefix+"@%s is not valid %s", path, strings.ToUpper(fileType(path)))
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
		var ye *yamlite.Error
		if errors.As(err, &ye) && ye.Unsupported() && !strings.HasPrefix(ye.Msg, "multiple documents") {
			// serde_yaml reads these (anchors, aliases, tags, ...); jvmup
			// does not, which is no reason Pants stops for. serde_yaml
			// refuses more than one document too.
			return fileValue{}, fmt.Errorf("@%s uses YAML that jvmup does not read (%v)", path, err)
		}
		if err != nil {
			return bad()
		}
		return yamlValue(n, typed), nil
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
	case nil:
		return fileValue{kind: 'n'}
	case bool:
		return fileValue{kind: 'o', falsy: !v}
	case float64:
		return fileValue{kind: 'o', falsy: v == 0}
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

func yamlValue(n *yamlite.Node, typed bool) fileValue {
	switch {
	case n == nil:
		return fileValue{kind: 'n'}
	case n.Kind == yamlite.List:
		out := fileValue{kind: 'l'}
		for _, it := range n.Items {
			out.list = append(out.list, yamlValue(it, typed))
		}
		return out
	case n.Kind == yamlite.Map:
		out := fileValue{kind: 'd', dict: map[string]fileValue{}}
		for _, e := range n.Entries {
			out.dict[e.Key] = yamlValue(e.Value, typed)
		}
		return out
	case !typed || n.Quoted:
	case n.Value == "" || n.Value == "~" || n.Value == "null" || n.Value == "Null" || n.Value == "NULL":
		return fileValue{kind: 'n'}
	case yamlTyped(n.Value):
		return fileValue{kind: 'o', falsy: falseOrZero(n.Value)}
	}
	return fileValue{kind: 's', str: n.Value}
}

// yamlNumber matches what Rust's f64 parser reads, but for inf and NaN
// (serde_yaml parse_f64 drops values that are not finite).
var yamlNumber = regexp.MustCompile(`^-?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$`)

// yamlTyped reports whether a plain YAML scalar reads as a boolean, an
// integer or a float in serde_yaml 0.9 (visit_untagged_scalar: parse_bool,
// visit_int, parse_f64), not as a string.
func yamlTyped(v string) bool {
	switch v {
	case "true", "True", "TRUE", "false", "False", "FALSE":
		return true
	}
	if yamlInt(v) {
		return true
	}
	// digits_but_not_number: leading zeros and digits are a string.
	if d := strings.TrimLeft(v, "+-"); len(d) > 1 && d[0] == '0' && strings.Trim(d, "0123456789") == "" && len(v)-len(d) <= 1 {
		return false
	}
	u := v
	if rest, ok := strings.CutPrefix(v, "+"); ok {
		if strings.HasPrefix(rest, "+") || strings.HasPrefix(rest, "-") {
			return false
		}
		u = rest
	}
	switch {
	case u == ".inf" || u == ".Inf" || u == ".INF" || v == "-.inf" || v == "-.Inf" || v == "-.INF" || v == ".nan" || v == ".NaN" || v == ".NAN":
		return true
	case !yamlNumber.MatchString(u):
		return false
	}
	f, err := strconv.ParseFloat(u, 64)
	return err == nil && !math.IsInf(f, 0)
}

// yamlInt reports whether serde_yaml reads v as an integer of up to 128
// bits: decimal, or 0x, 0o and 0b with an optional sign, no leading zeros
// in decimal.
func yamlInt(v string) bool {
	neg := false
	u := v
	switch {
	case strings.HasPrefix(v, "+"):
		u = v[1:]
	case strings.HasPrefix(v, "-"):
		u, neg = v[1:], true
	}
	base := 10
	for _, p := range []struct {
		prefix string
		base   int
	}{{"0x", 16}, {"0o", 8}, {"0b", 2}} {
		if rest, ok := strings.CutPrefix(u, p.prefix); ok {
			u, base = rest, p.base
			break
		}
	}
	if u == "" || strings.Trim(strings.ToLower(u), "0123456789abcdef"[:base]) != "" {
		return false
	}
	if base == 10 && len(u) > 1 && u[0] == '0' {
		return false
	}
	n, ok := new(big.Int).SetString(u, base)
	if !ok {
		return false
	}
	if neg {
		return n.Cmp(new(big.Int).Lsh(big.NewInt(1), 127)) <= 0
	}
	return n.BitLen() <= 128
}

// falseOrZero reports whether the text of a boolean or a number in TOML,
// YAML, JSON or Python stands for false or 0.
func falseOrZero(v string) bool {
	switch v {
	case "false", "False", "FALSE":
		return true
	}
	u := strings.TrimLeft(v, "+-")
	for _, p := range []string{"0x", "0o", "0b"} {
		if rest, ok := strings.CutPrefix(u, p); ok {
			return rest != "" && strings.Trim(rest, "0_") == ""
		}
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(u, "_", ""), 64)
	return err == nil && f == 0
}

// falsy reports whether Python takes v as false: None, False, 0, or an
// empty list or dict (a string is never asked).
func (v fileValue) isFalsy() bool {
	switch v.kind {
	case 'n':
		return true
	case 'l':
		return len(v.list) == 0
	case 'd':
		return len(v.dict) == 0
	case 's':
		return v.str == ""
	}
	return v.falsy
}

// hasNull reports whether v holds a null anywhere.
func hasNull(v fileValue) bool {
	switch v.kind {
	case 'n':
		return true
	case 'l':
		return slices.ContainsFunc(v.list, hasNull)
	case 'd':
		for _, it := range v.dict {
			if hasNull(it) {
				return true
			}
		}
	}
	return false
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
			if v.nonString {
				// Numbers, booleans, dates, arrays or tables: only that one
				// is there is kept, not where.
				out.list = append(out.list, fileValue{kind: 'o'})
			}
			put(&root, v.path, out)
		case v.raw:
			put(&root, v.path, fileValue{kind: 'o', str: v.str, falsy: falseOrZero(v.str)})
		default:
			put(&root, v.path, fileValue{kind: 's', str: v.str})
		}
	}
	return root
}

// follow returns the value at a trail in a file's top-level dict.
func (r *fromfileRequest) follow(v fileValue) (fileValue, error) {
	if v.kind != 'd' {
		return fileValue{}, fmt.Errorf(stopPrefix+"@%s does not hold a dict", r.path)
	}
	for _, k := range r.trail {
		if v.kind != 'd' {
			return fileValue{}, fmt.Errorf(stopPrefix+"@%s has no dict at %s", r.path, strings.Join(r.trail, "."))
		}
		next, ok := v.dict[k]
		if !ok {
			return fileValue{}, fmt.Errorf(stopPrefix+"@%s has no value for %s", r.path, k)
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
		v, err := deserialize(r.path, content, true)
		if err == nil && hasNull(v) {
			// serde fails the whole file: no Val variant takes a null.
			err = fmt.Errorf(stopPrefix+"@%s holds a null, which Pants does not read", r.path)
		}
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
		return "", false, fmt.Errorf(stopPrefix+"@%s does not hold a string", r.path)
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
				if fv, err = deserialize(r.path, content, false); err != nil {
					return nil, err
				}
				if fv.kind != 'l' {
					return nil, fmt.Errorf(stopPrefix+"@%s does not hold a list of strings", r.path)
				}
			}
		}
		switch fv.kind {
		case 'l':
			e := listEdit{action: '=', items: []string{}}
			for _, it := range fv.list {
				if it.kind != 's' {
					return nil, fmt.Errorf(stopPrefix+"@%s does not hold a list of strings", r.path)
				}
				e.items = append(e.items, it.str)
			}
			return []listEdit{e}, nil
		case 's':
			text = fv.str
		default:
			return nil, fmt.Errorf(stopPrefix+"@%s does not hold a list", r.path)
		}
	}
	edits, ok := parseListEdits(text)
	if !ok {
		// Pants' "Problem parsing ... string list value". The value is
		// left out: it may hold a password.
		if r != nil {
			return nil, fmt.Errorf(stopPrefix+"@%s is not a valid string list", r.path)
		}
		return nil, errors.New(stopPrefix + "not a valid string list")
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
			return nil, fmt.Errorf(stopPrefix+"@%s does not hold a dict", r.path)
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
		switch v := en.Value; v.Kind {
		case starlark.String:
			e.items[en.Key.Str] = fileValue{kind: 's', str: v.Str}
		case starlark.None:
			e.items[en.Key.Str] = fileValue{kind: 'o', falsy: true}
		case starlark.Bool, starlark.Number:
			e.items[en.Key.Str] = fileValue{kind: 'o', falsy: falseOrZero(v.Str)}
		case starlark.List, starlark.Tuple, starlark.Dict:
			e.items[en.Key.Str] = fileValue{kind: 'o', falsy: len(v.Items) == 0 && len(v.Entries) == 0 && v.Unknown == ""}
		default:
			e.items[en.Key.Str] = fileValue{kind: 'o'}
		}
	}
	return e, true
}
