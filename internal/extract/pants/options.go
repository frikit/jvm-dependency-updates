package pants

import (
	"errors"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"strconv"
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
	// project is set for a file of the build root: not the user's own
	// environment, home folder or system files.
	project bool
	// unread are the keys whose value jvmup dropped as past its limits,
	// with the warning.
	unread map[string]unreadValue
	// noScope is the line of the first table of a config file whose name
	// no Pants scope can have, 0 for none.
	noScope int
}

// envOptions are the options jvmup reads, by the variable that sets them
// (PANTS_<SCOPE>_<OPTION>).
var envOptions = map[string]string{
	"PANTS_COURSIER_REPOS":            "coursier.repos",
	"PANTS_COURSIER_VERSION":          "coursier.version",
	"PANTS_COURSIER_JVM_OPTIONS":      "coursier.jvm_options",
	"PANTS_JVM_DEFAULT_RESOLVE":       "jvm.default_resolve",
	"PANTS_SCALA_VERSION_FOR_RESOLVE": "scala.version_for_resolve",
	"PANTS_VERIFY_CONFIG":             "GLOBAL.verify_config",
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
		data, err := readfile.Read(path)
		if err != nil {
			return optionSource{}, err
		}
		m, noScope, err := readConfigTOML(path, string(data))
		var unread map[string]unreadValue
		if err == nil {
			var w []string
			w, unread = interpolate(name, m, seeds)
			warnings = append(warnings, w...)
		}
		rel, relErr := filepath.Rel(root, path)
		project := relErr == nil && filepath.IsLocal(rel)
		return optionSource{name: name, values: m, root: root, project: project, unread: unread, noScope: noScope}, err
	}
	env := optionSource{name: "the environment", values: map[string]tomlValue{}, env: map[string]string{}, root: root}
	for name, key := range envOptions {
		if v, ok := lookupEnv(name); ok {
			env.values[key], env.env[key] = tomlValue{str: v}, name
		}
	}
	// A [GLOBAL] option's variable may also name its scope, and that name
	// wins (checked with Pants 2.33.2).
	if v, ok := lookupEnv("PANTS_GLOBAL_VERIFY_CONFIG"); ok {
		env.values["GLOBAL.verify_config"], env.env["GLOBAL.verify_config"] = tomlValue{str: v}, "PANTS_GLOBAL_VERIFY_CONFIG"
	}
	files := []string{file}
	if v, ok := lookupEnv("PANTS_CONFIG_FILES"); ok {
		edits, err := expandList(root, v)
		if err != nil {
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
		var te *tomlError
		if errors.As(err, &te) {
			// Pants fails to parse it, as it does pants.toml.
			what := " is not valid TOML"
			if te.why != "" {
				what = ": " + te.why
			}
			warnings = append(warnings, fmt.Sprintf(stopPrefix+"Pants config file %s (PANTS_CONFIG_FILES)%s (line %d)", f, what, te.line))
			continue
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Pants config file %s (PANTS_CONFIG_FILES) cannot be read; its options are not used", f))
			continue
		}
		srcs = append(srcs, src)
	}
	bootstrap := append(slices.Clone(srcs), optionSource{name: env.name, values: map[string]tomlValue{}, env: map[string]string{}, root: root})
	// PANTS_GLOBAL_PANTSRC wins over PANTS_PANTSRC, and so for the files
	// (checked with Pants 2.33.2).
	for _, name := range []string{"PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_GLOBAL_PANTSRC", "PANTS_GLOBAL_PANTSRC_FILES"} {
		if v, ok := lookupEnv(name); ok {
			key := "GLOBAL." + strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(name, "PANTS_"), "GLOBAL_"))
			bootstrap[len(bootstrap)-1].values[key] = tomlValue{str: v}
			bootstrap[len(bootstrap)-1].env[key] = name
		}
	}
	pantsrc, ok, unknown, w := scalarOption(bootstrap, "GLOBAL.pantsrc", false)
	warnings = append(warnings, w...)
	if unknown != "" {
		warnings = append(warnings, jvmupStopPrefix+strings.TrimPrefix(unknown, "jvmup skips a value: ")+"; jvmup does not know which rc files apply")
	}
	if ok && !strings.EqualFold(pantsrc, "true") && !strings.EqualFold(pantsrc, "false") {
		// Pants fails on any other value, also " false " and "yes".
		warnings = append(warnings, stopPrefix+"[GLOBAL] pantsrc: Problem parsing its bool value: Pants takes true or false")
	}
	if !ok || !strings.EqualFold(pantsrc, "false") {
		// Which rc files apply decides the repositories: when jvmup cannot
		// read the list, it stops the lookups.
		rcFiles, w := listOption(bootstrap, "GLOBAL.pantsrc_files", defaultPantsrcFiles, true)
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

// verifyStop is why Pants stops at a config file's table name, "" when it
// does not. Unless [GLOBAL] verify_config is false, Pants checks every
// config file after it reads the options (options.py verify_configs,
// config.rs validate) and fails on a table that is not a known scope
// ("Invalid table name [x] in pants.toml") or an option its scope does not
// have ("Invalid option 'x' under [coursier]"). Which scopes and options
// exist depends on the Pants version, its backends and plugins (which may
// add options to any scope), so jvmup stops only at a table name that no
// scope can have, such as [Coursier] (checked with Pants 2.33.2). The
// message names the line, not the table: a name may hold a secret.
func verifyStop(srcs []optionSource) string {
	v, ok, unknown, warnings := scalarOption(srcs, "GLOBAL.verify_config", false)
	switch {
	case len(warnings) > 0 && unknown == "" && !ok:
		// The value stops the lookups itself, such as an @file's number
		// (Pants: "Expected value of type bool"; a JSON, YAML or TOML
		// boolean there is the value, checked with Pants 2.33.2).
		return warnings[len(warnings)-1]
	case unknown != "" || ok && strings.EqualFold(v, "false"):
		// A value jvmup cannot read may turn the check off.
		return ""
	case ok && !strings.EqualFold(v, "true"):
		// Pants fails on any other value, also " true " and 1.
		return stopPrefix + "[GLOBAL] verify_config: Problem parsing its bool value: Pants takes true or false"
	}
	for _, src := range srcs {
		if src.noScope > 0 {
			return fmt.Sprintf(stopPrefix+"%s: Invalid table name at line %d: no Pants scope has that name ([GLOBAL] verify_config = false turns the check off)", src.name, src.noScope)
		}
	}
	return ""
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
	if rest, ok := strings.CutPrefix(err.Error(), stopPrefix); ok {
		return fmt.Sprintf(stopPrefix+"%s: [%s].%s: %s", src.where(key), section, option, rest)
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

// scalarOption is the value of a string option, as Pants takes it
// (options/src/lib.rs parse_scalar, config.rs get_value): the last source
// that has one wins, a config file's own section hiding its [DEFAULT].
// Only that value is expanded, so an @file elsewhere is never read; a
// missing @?file gives none, and the source before it counts. A value
// Pants stops at stops the lookups (the warning says so); one jvmup cannot
// read is skipped with a warning. For a string option (str) Pants also
// stops at a value of another TOML type (config.rs FromValue: "Expected
// [jvm] default_resolve to be a string but given 7"). Else it is a bool
// option, for which an @file's boolean is "true" or "false".
//
// unknown says why the value is not known, "" when it is: the winning
// value is one jvmup dropped past its limits or could not read, which a
// lower source must not stand in for.
func scalarOption(srcs []optionSource, key string, str bool) (value string, ok bool, unknown string, warnings []string) {
	for i := len(srcs) - 1; i >= 0; i-- {
		src := srcs[i]
		keys := src.keys(key)
		var v tomlValue
		found := false
		for j := len(keys) - 1; j >= 0 && !found; j-- {
			if u, dropped := src.unread[keys[j]]; dropped {
				return "", false, u.warning, warnings
			}
			v, found = src.values[keys[j]]
		}
		if found && str && !v.isString() {
			section, option, _ := strings.Cut(key, ".")
			return "", false, "", append(warnings, fmt.Sprintf(stopPrefix+"%s: Expected [%s] %s to be a string but given %s", src.where(key), section, option, v.kind()))
		}
		if !found || v.isList || v.isTable {
			continue
		}
		if v.raw {
			return v.str, true, "", warnings
		}
		s, ok, err := expandScalar(src.root, v.str, !str)
		if err != nil {
			w := skipped(src, key, err)
			warnings = append(warnings, w)
			if strings.HasPrefix(err.Error(), stopPrefix) {
				return "", false, "", warnings
			}
			return "", false, w, warnings
		}
		if ok {
			return s, true, "", warnings
		}
	}
	return "", false, "", warnings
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
// value jvmup cannot read is skipped with a warning; for a strict option,
// whose wrong value would send the lookups elsewhere, it stops them
// instead ("jvmup stops: ").
func listOption(srcs []optionSource, key string, def []string, strict bool) (list []string, warnings []string) {
	if strict {
		defer func() {
			for i, w := range warnings {
				if !strings.HasPrefix(w, stopPrefix) {
					warnings[i] = jvmupStopPrefix + strings.TrimPrefix(w, "jvmup skips a value: ") + "; jvmup does not know the option's value"
				}
			}
		}()
	}
	edits := []listEdit{{'=', slices.Clone(def)}}
	for _, src := range srcs {
		for _, k := range src.keys(key) {
			for _, uk := range []string{k, k + ".add", k + ".remove"} {
				if u, ok := src.unread[uk]; ok {
					warnings = append(warnings, u.warning)
				}
			}
			if w := src.listShape(k); w != "" {
				warnings = append(warnings, w)
				continue
			}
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

// listShape says why Pants stops at the TOML value of list option key in a
// config file (config.rs get_list_from_section, extract_list): a table
// with other keys than add and remove, an add or remove that is not an
// array, or an array with an item that is not a string. "" when it does
// not.
func (src optionSource) listShape(key string) string {
	v, ok := src.values[key]
	if !ok || src.env != nil {
		return ""
	}
	_, option, _ := strings.Cut(key, ".")
	stop := func(format string, args ...any) string {
		return fmt.Sprintf(stopPrefix+"%s: "+format, append([]any{src.where(key)}, args...)...)
	}
	array := func(name string, v tomlValue) string {
		switch {
		case v.isList && v.nonString:
			return stop("Expected %s to be an array of strings but given an array containing a non-string item", name)
		case !v.isList:
			// Pants quotes the value; jvmup names its type only.
			return stop("Expected %s to be a toml array or Python sequence, but given %s.", name, v.kind())
		}
		return ""
	}
	switch {
	case v.isTable:
		var children []string
		for _, c := range src.values {
			if len(c.path) == len(v.path)+1 && slices.Equal(c.path[:len(v.path)], v.path) {
				children = append(children, c.path[len(v.path)])
			}
		}
		slices.Sort(children)
		if len(children) == 0 || slices.ContainsFunc(children, func(c string) bool { return c != "add" && c != "remove" }) {
			return stop("Expected %s to contain an 'add' element, a 'remove' element or both but found: %s", option, strings.Join(children, ", "))
		}
		for _, c := range children {
			if w := array(option+"."+c, src.values[key+"."+c]); w != "" {
				return w
			}
		}
	case v.isList || v.raw:
		return array(option, v)
	}
	return ""
}

// dictValue is the value of a dict option of strings, and what jvmup does
// not know of it.
type dictValue struct {
	known map[string]string
	// unknown are the keys whose value jvmup could not read, or that is not
	// a string, with why.
	unknown map[string]string
	// all says why the value of every other key is not known ("" when it
	// is): a value jvmup could not read replaced or edited the dict.
	all string
}

// get is the value of key: found is false when the dict has none, unknown
// says why it is not known.
func (d dictValue) get(key string) (value string, found bool, unknown string) {
	if v, ok := d.known[key]; ok {
		return v, true, ""
	}
	if w, ok := d.unknown[key]; ok {
		return "", false, w
	}
	return "", false, d.all
}

// dictOption is the value of a dict option of strings, as Pants builds
// it: each source's edits in order, an edit replacing the dict or adding
// to it. In a config file a TOML table replaces it, unless it is just
// {add = {...}}, which adds; a string is an edit (expandDict); a value of
// another TOML type stops Pants (config.rs get_dict_from_section). A config
// file's [DEFAULT] edits come before those of the option's section. A
// value that is not a string, an entry interpolation left unread, and a
// value jvmup cannot read are not known (Pants returns dict values as
// parsed, DictOption, and a Scala version that is not a string fails
// ScalaVersion.parse).
func dictOption(srcs []optionSource, key string) (dictValue, []string) {
	var warnings []string
	out := dictValue{known: map[string]string{}, unknown: map[string]string{}}
	notString := func(src optionSource, k string) string {
		section, option, _ := strings.Cut(key, ".")
		return fmt.Sprintf("%s: [%s].%s gives %s a value that is not a string", src.where(key), section, option, k)
	}
	apply := func(src optionSource, e dictEdit) {
		if e.action == '=' {
			out = dictValue{known: map[string]string{}, unknown: map[string]string{}}
		}
		for k, v := range e.items {
			if v.kind == 's' || v.isFalsy() {
				// ScalaSubsystem.version_for_resolve: a value Python takes
				// as false is none, and the default version is used.
				out.known[k] = v.str
				if v.kind != 's' {
					out.known[k] = ""
				}
				delete(out.unknown, k)
			} else {
				delete(out.known, k)
				out.unknown[k] = notString(src, k)
			}
		}
	}
	unknownAll := func(w string) {
		out = dictValue{known: map[string]string{}, unknown: map[string]string{}, all: w}
	}
	for _, src := range srcs {
		for _, k := range src.keys(key) {
			if u, ok := src.unread[k]; ok {
				unknownAll(u.warning)
				continue
			}
			v, ok := src.values[k]
			switch {
			case !ok:
			case v.isTable:
				tree := tomlTree(src.values)
				for _, p := range v.path {
					tree = tree.dict[p]
				}
				// A key beside add that interpolation left unread still
				// makes the table a replacement.
				beside := slices.ContainsFunc(slices.Collect(maps.Values(src.unread)), func(u unreadValue) bool {
					return len(u.path) > len(v.path) && slices.Equal(u.path[:len(v.path)], v.path) && u.path[len(v.path)] != "add"
				})
				action := byte('=')
				if add, ok := tree.dict["add"]; ok && len(tree.dict) == 1 && add.kind == 'd' && !beside {
					action = '+'
					apply(src, dictEdit{'+', add.dict})
				} else {
					apply(src, dictEdit{'=', tree.dict})
				}
				// The entries interpolation left unread.
				for _, uk := range slices.Sorted(maps.Keys(src.unread)) {
					u := src.unread[uk]
					if len(u.path) <= len(v.path) || !slices.Equal(u.path[:len(v.path)], v.path) {
						continue
					}
					rel := u.path[len(v.path):]
					if action == '+' {
						if len(rel) < 2 {
							continue
						}
						rel = rel[1:]
					}
					delete(out.known, rel[0])
					out.unknown[rel[0]] = u.warning
				}
			case v.isList || v.raw:
				// Pants quotes the value; jvmup names its type only.
				_, option, _ := strings.Cut(key, ".")
				warnings = append(warnings, fmt.Sprintf(stopPrefix+"%s: Expected %s to be a toml table or Python dict, but given %s.", src.where(key), option, v.kind()))
			default:
				edits, err := expandDict(src.root, v.str)
				if err != nil {
					w := skipped(src, key, err)
					warnings = append(warnings, w)
					if !strings.HasPrefix(w, stopPrefix) {
						unknownAll(w)
					}
				}
				for _, e := range edits {
					apply(src, e)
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

// parseListEdits reads a string list option value as Pants'
// string_list_edits grammar does (options/src/parse.rs, the same from 2.33
// to main): "" adds an empty string; a value that does not start with
// white space, "[", "(", "+[", "+(", "-[" or "-(" is one item to add, with
// Python escapes; else it is one list or tuple of quoted strings, which
// replaces, or edits that each start with + or - joined by commas. ok is
// false where Pants fails with "Problem parsing ... string list value",
// which stops it. %(...)s is not special here: Pants replaces placeholders
// in config files only, before this.
func parseListEdits(s string) ([]listEdit, bool) {
	if s == "" {
		return []listEdit{{'+', []string{""}}}, true
	}
	p := &listParser{s: s}
	if !p.startsEdits() {
		item, ok := p.unquoted()
		return []listEdit{{'+', []string{item}}}, ok
	}
	// One list: no edit may follow it (the grammar's choice of a replace
	// does not go back to try edits).
	if items, ok := p.items(); ok {
		return []listEdit{{'=', items}}, p.i == len(s)
	}
	p.i = 0
	e, ok := p.edit()
	if !ok {
		return nil, false
	}
	edits := []listEdit{e}
	for {
		save := p.i
		if !p.eat(',') {
			break
		}
		e, ok := p.edit()
		if !ok {
			p.i = save
			break
		}
		edits = append(edits, e)
	}
	return edits, p.i == len(s)
}

// listParser reads a value with Pants' option value grammar.
type listParser struct {
	s string
	i int
}

func (p *listParser) eat(c byte) bool {
	if p.i < len(p.s) && p.s[p.i] == c {
		p.i++
		return true
	}
	return false
}

func (p *listParser) ws() {
	for p.i < len(p.s) && strings.IndexByte(" \n\r\t", p.s[p.i]) >= 0 {
		p.i++
	}
}

// startsEdits reports whether the value starts with what keeps it from
// being an implicit add.
func (p *listParser) startsEdits() bool {
	s := p.s
	if strings.IndexByte(" \n\r\t[(", s[0]) >= 0 {
		return true
	}
	return len(s) > 1 && (s[0] == '+' || s[0] == '-') && (s[1] == '[' || s[1] == '(')
}

// escape reads a Python escape at p.i (a backslash): \\, \', \", \a,
// \b, \f, \n, \r, \t, \v, one to three octal digits, or \x and two hex
// digits. ok is false for none of these.
func (p *listParser) escape(b *strings.Builder) bool {
	s, i := p.s, p.i
	if i+1 >= len(s) || s[i] != '\\' {
		return false
	}
	if r, ok := map[byte]rune{'\\': '\\', '\'': '\'', '"': '"', 'a': 7, 'b': 8, 'f': 12, 'n': 10, 'r': 13, 't': 9, 'v': 11}[s[i+1]]; ok {
		b.WriteRune(r)
		p.i += 2
		return true
	}
	if n := octalDigits(s[i+1:]); n > 0 {
		v, _ := strconv.ParseUint(s[i+1:i+1+n], 8, 32)
		b.WriteRune(rune(v))
		p.i += 1 + n
		return true
	}
	if s[i+1] == 'x' && i+4 <= len(s) {
		// Rust's from_str_radix takes a leading +.
		if v, err := strconv.ParseUint(strings.TrimPrefix(s[i+2:i+4], "+"), 16, 32); err == nil && s[i+2:i+4] != "++" {
			b.WriteRune(rune(v))
			p.i += 4
			return true
		}
	}
	return false
}

func octalDigits(s string) int {
	n := 0
	for n < 3 && n < len(s) && s[n] >= '0' && s[n] <= '7' {
		n++
	}
	return n
}

// unquoted reads the rest as one item: escapes are replaced, another
// backslash stays, and \x without two hex digits fails.
func (p *listParser) unquoted() (string, bool) {
	var b strings.Builder
	for p.i < len(p.s) {
		if p.escape(&b) {
			continue
		}
		if strings.HasPrefix(p.s[p.i:], "\\x") {
			return "", false
		}
		b.WriteByte(p.s[p.i])
		p.i++
	}
	return b.String(), true
}

// quoted reads a '...' or "..." string.
func (p *listParser) quoted() (string, bool) {
	if p.i == len(p.s) || p.s[p.i] != '"' && p.s[p.i] != '\'' {
		return "", false
	}
	q := p.s[p.i]
	p.i++
	var b strings.Builder
	for p.i < len(p.s) {
		switch {
		case p.s[p.i] == q:
			p.i++
			return b.String(), true
		case p.escape(&b):
		case strings.HasPrefix(p.s[p.i:], "\\x"):
			return "", false
		default:
			b.WriteByte(p.s[p.i])
			p.i++
		}
	}
	return "", false
}

// value reads a quoted string with white space around it, or moves
// nothing.
func (p *listParser) value() (string, bool) {
	save := p.i
	p.ws()
	v, ok := p.quoted()
	if !ok {
		p.i = save
		return "", false
	}
	p.ws()
	return v, true
}

// items reads [...] or (...) of quoted strings, with white space around
// it; a trailing comma is allowed.
func (p *listParser) items() ([]string, bool) {
	p.ws()
	var closer byte
	switch {
	case p.eat('['):
		closer = ']'
	case p.eat('('):
		closer = ')'
	default:
		return nil, false
	}
	items := []string{}
	if v, ok := p.value(); ok {
		items = append(items, v)
		for {
			save := p.i
			if !p.eat(',') {
				break
			}
			v, ok := p.value()
			if !ok {
				p.i = save
				break
			}
			items = append(items, v)
		}
	}
	p.eat(',')
	p.ws()
	if !p.eat(closer) {
		return nil, false
	}
	p.ws()
	return items, true
}

// edit reads +[...] or -[...] (or a tuple), with white space around it.
func (p *listParser) edit() (listEdit, bool) {
	save := p.i
	p.ws()
	if p.i == len(p.s) || p.s[p.i] != '+' && p.s[p.i] != '-' {
		p.i = save
		return listEdit{}, false
	}
	action := p.s[p.i]
	p.i++
	items, ok := p.items()
	if !ok {
		p.i = save
		return listEdit{}, false
	}
	return listEdit{action: action, items: items}, true
}
