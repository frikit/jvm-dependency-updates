// Package bld reads the dependencies of a rife2 bld build from its Java
// build classes and lib/bld/bld-wrapper.properties, without running bld.
package bld

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

var wrapperPath = filepath.Join("lib", "bld", "bld-wrapper.properties")

// The repository constants of rife.bld.dependencies.Repository.
var constants = map[string]string{
	"APACHE":                    "https://repo.maven.apache.org/maven2/",
	"GOOGLE":                    "https://maven.google.com/",
	"GOOGLE_MAVEN_CENTRAL":      "https://maven-central.storage-download.googleapis.com/maven2/",
	"GOOGLE_MAVEN_CENTRAL_EU":   "https://maven-central-eu.storage-download.googleapis.com/maven2/",
	"GOOGLE_MAVEN_CENTRAL_ASIA": "https://maven-central-asia.storage-download.googleapis.com/maven2/",
	"MAVEN_CENTRAL":             "https://repo1.maven.org/maven2/",
	"SECURECHAIN_REBUILT":       "https://nexus-repo.corp.cloudlinux.com/repository/tuxcare_rebuilt",
	"SECURECHAIN_VETTED":        "https://nexus-repo.corp.cloudlinux.com/repository/tuxcare_vetted",
	"CENTRAL_SNAPSHOTS":         "https://central.sonatype.com/repository/maven-snapshots/",
	"RIFE2_RELEASES":            "https://repo.rife2.com/releases/",
	"RIFE2_SNAPSHOTS":           "https://repo.rife2.com/snapshots/",
}

// Extractor reads bld builds.
type Extractor struct{}

func (Extractor) Name() string { return "bld" }

func (Extractor) Detect(dir string) bool {
	if isFile(filepath.Join(dir, wrapperPath)) {
		return true
	}
	info, err := os.Stat(filepath.Join(dir, "src", "bld", "java"))
	return isFile(filepath.Join(dir, "bld")) && err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (e Extractor) Extract(_ context.Context, dir string, opts extract.Options) (*model.Project, error) {
	home, _ := os.UserHomeDir()
	return e.extract(dir, opts, home, os.LookupEnv)
}

// extract reads the build with the given user home and environment, so that
// tests do not depend on the machine's.
func (e Extractor) extract(dir string, opts extract.Options, home string, lookupEnv func(string) (string, bool)) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	b := &builder{root: root, project: &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root},
		lookupEnv: lookupEnv, readCreds: !opts.SkipBuildConfig}
	b.wrapperFile = filepath.Join(root, wrapperPath)
	if b.wrapper, err = readfile.Read(b.wrapperFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if b.wrapper != nil {
		b.wrapper = []byte(javaprops.UTF8(b.wrapper))
	}
	b.readProperties(home)
	b.readSystemProperties()
	sourceDirs := []string{filepath.Join("src", "bld", "java")}
	if v, _, ok := extract.Property(b.wrapper, "bld.sourceDirectories"); ok {
		for _, d := range strings.Split(v, ",") {
			if d = strings.TrimSpace(d); d != "" {
				sourceDirs = append(sourceDirs, filepath.FromSlash(d))
			}
		}
	}
	for _, d := range sourceDirs {
		if err := b.sources(filepath.Join(root, d)); err != nil {
			return nil, err
		}
	}
	b.wrapperModules()
	if len(b.project.Modules) == 0 {
		return nil, fmt.Errorf("no dependencies, repositories or bld version found in %s", root)
	}
	return b.project, nil
}

type builder struct {
	root        string
	wrapperFile string
	wrapper     []byte
	project     *model.Project
	seen        map[string]bool
	// properties are the property files bld reads, highest precedence
	// first; the environment comes after them.
	properties [][]byte
	// buildJVM and wrapperJVM are the Java system properties of the build
	// JVM and of the bld wrapper, as far as jvmup can see them.
	buildJVM, wrapperJVM map[string]string
	lookupEnv            func(string) (string, bool)
	// readCreds is false for jvmup export, which sends nothing.
	readCreds bool
}

// readProperties reads the files bld takes properties from, in its order:
// the project's local.properties, ~/.bld/bld.properties (~/.rife2 when
// that cannot be read) and the file RIFE2_PROPERTIES_FILE names. Java
// system properties, which come first, are read by readSystemProperties.
func (b *builder) readProperties(home string) {
	read := func(file string) bool {
		data, err := readfile.Read(file)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				b.warn(fmt.Sprintf("%s cannot be read; its properties are not used", file))
			}
			return false
		}
		// bld reads its property files with a FileReader: the platform
		// charset, UTF-8 on Java 18 and later (and always after bld 3.0.1).
		b.properties = append(b.properties, []byte(javaprops.UTF8(data)))
		return true
	}
	read(filepath.Join(b.root, "local.properties"))
	if home != "" && !read(filepath.Join(home, ".bld", "bld.properties")) {
		read(filepath.Join(home, ".rife2", "bld.properties"))
	}
	if file, _ := b.lookupEnv("RIFE2_PROPERTIES_FILE"); file != "" {
		read(file)
	}
}

// property returns a property as the build's properties() has it: Java
// system properties, the property files, then an environment variable of
// the same name. The value is exactly as Java reads it: a password may end
// in a space.
func (b *builder) property(key string) (string, bool) {
	if v, ok := b.buildJVM[key]; ok {
		return v, true
	}
	return b.fileOrEnv(key)
}

// extensionProperty returns a property as the bld wrapper has it when it
// resolves extensions: bld-wrapper.properties first, then the wrapper
// JVM's own system properties and the build's sources.
func (b *builder) extensionProperty(key string) (string, bool) {
	if v, _, ok := extract.PropertyExact(b.wrapper, key); ok {
		return v, true
	}
	if v, ok := b.wrapperJVM[key]; ok {
		return v, true
	}
	return b.fileOrEnv(key)
}

func (b *builder) fileOrEnv(key string) (string, bool) {
	for _, data := range b.properties {
		if v, _, ok := extract.PropertyExact(data, key); ok {
			return v, true
		}
	}
	if b.lookupEnv != nil {
		if v, ok := b.lookupEnv(key); ok {
			return v, true
		}
	}
	return "", false
}

// readSystemProperties reads the Java system properties jvmup can see: the
// environment's JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS, which reach both
// the bld wrapper and the build JVM it starts, the -D options of
// bld.javaOptions in bld-wrapper.properties, which the wrapper passes to
// the build JVM after the command line's, and _JAVA_OPTIONS, which both
// JVMs read after their command line (#158). -D options given to ./bld are
// not known here.
func (b *builder) readSystemProperties() {
	b.wrapperJVM, _ = extract.LauncherProperties(b.lookupEnv)
	b.buildJVM = maps.Clone(b.wrapperJVM)
	if v, _, ok := extract.PropertyExact(b.wrapper, "bld.javaOptions"); ok {
		extract.SystemProperties(b.buildJVM, splitOptions(v))
	}
	extract.AddJavaOptions(b.wrapperJVM, b.lookupEnv)
	extract.AddJavaOptions(b.buildJVM, b.lookupEnv)
}

// splitOptions splits bld.javaOptions as bld's wrapper does: at white
// space, with double quotes holding text together and \" a literal quote.
func splitOptions(s string) []string {
	var out []string
	var cur strings.Builder
	in, quoted := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && s[i+1] == '"':
			cur.WriteByte('"')
			in = true
			i++
		case c == '"':
			quoted, in = !quoted, true
		case !quoted && (c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'):
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

func (b *builder) sources(dir string) error {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipAll
			}
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".java") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Sort(files)
	for _, f := range files {
		if b.seen == nil {
			b.seen = map[string]bool{}
		}
		if b.seen[f] {
			continue
		}
		b.seen[f] = true
		data, err := readfile.Read(f)
		if err != nil {
			return err
		}
		m, err := b.javaModule(f, string(data))
		if err != nil {
			return err
		}
		if m != nil {
			b.project.Modules = append(b.project.Modules, *m)
		}
	}
	return nil
}

// value is an evaluated expression; why says what could not be resolved.
type value struct {
	text, why string
}

type javaFile struct {
	tokens []token
	vars   map[string]value
	// depth counts nested version(...) calls being evaluated. Each level
	// rescans its arguments, so unbounded nesting took quadratic time.
	depth int
}

const maxVersionDepth = 16

// eval evaluates a string literal, a known variable, a concatenation of
// those, or a version(...) / snapshot(...) call.
func (j *javaFile) eval(ts []token) value {
	if len(ts) == 0 {
		return value{why: "empty argument"}
	}
	if len(ts) >= 3 && !ts[0].str && (ts[0].text == "version" || ts[0].text == "snapshot") && ts[1].text == "(" {
		a, end, ok := args(ts, 2)
		if ok && end == len(ts) {
			return j.version(ts[0].text == "snapshot", a)
		}
	}
	var sb strings.Builder
	for i, t := range ts {
		if i%2 == 1 {
			if t.str || t.text != "+" {
				return value{why: "expression " + joinTokens(ts)}
			}
			continue
		}
		switch {
		case t.str:
			sb.WriteString(t.text)
		case isIdent(rune(t.text[0])) && (i+1 == len(ts) || ts[i+1].text == "+"):
			v, ok := j.vars[t.text]
			if !ok {
				return value{why: "unresolved variable " + t.text}
			}
			if v.why != "" {
				return v
			}
			sb.WriteString(v.text)
		default:
			return value{why: "expression " + joinTokens(ts)}
		}
	}
	if len(ts)%2 == 0 {
		return value{why: "expression " + joinTokens(ts)}
	}
	return value{text: sb.String()}
}

func joinTokens(ts []token) string {
	var parts []string
	for _, t := range ts {
		if t.str {
			parts = append(parts, fmt.Sprintf("%q", t.text))
		} else {
			parts = append(parts, t.text)
		}
	}
	return strings.Join(parts, "")
}

var number = regexp.MustCompile(`^[0-9]+$`)

// version renders bld's version(major[, minor[, revision[, qualifier]]])
// as VersionNumber.toString does: 1, 1.5, 1.5.20, 1.5.20-beta.
// version("text") is the text itself.
func (j *javaFile) version(snapshot bool, a [][]token) value {
	if j.depth >= maxVersionDepth {
		return value{why: "version(...) nested too deeply"}
	}
	j.depth++
	defer func() { j.depth-- }()
	if !snapshot && len(a) == 1 && (len(a[0]) != 1 || !number.MatchString(a[0][0].text)) {
		return j.eval(a[0])
	}
	if len(a) == 0 || len(a) > 4 || snapshot && len(a) > 3 {
		return value{why: "version(...) with unexpected arguments"}
	}
	var parts []string
	for _, arg := range a[:min(len(a), 3)] {
		if len(arg) != 1 || !number.MatchString(arg[0].text) {
			v := j.eval(arg)
			if v.why != "" || !number.MatchString(v.text) {
				return value{why: "version(...) with computed arguments"}
			}
			parts = append(parts, v.text)
			continue
		}
		parts = append(parts, arg[0].text)
	}
	s := strings.Join(parts, ".")
	qualifier := ""
	if snapshot {
		qualifier = "SNAPSHOT"
	} else if len(a) == 4 {
		q := j.eval(a[3])
		if q.why != "" {
			return q
		}
		qualifier = q.text
	}
	if qualifier != "" {
		s += "-" + qualifier
	}
	return value{text: s}
}

// collectVars records simple assignments (x = "1.2", x = version(1, 2))
// so that arguments naming them resolve.
func (j *javaFile) collectVars() {
	j.vars = map[string]value{}
	ts := j.tokens
	for i := 1; i+2 < len(ts); i++ {
		if ts[i].str || ts[i+1].text != "=" || ts[i+2].text == "=" || !isIdent(rune(ts[i].text[0])) || strings.Contains("=!<>+-*/&|^%", ts[i-1].text) {
			continue
		}
		end := i + 2
		depth := 0
		for ; end < len(ts); end++ {
			if ts[end].str {
				continue
			}
			if t := ts[end].text; t == "(" {
				depth++
			} else if t == ")" {
				depth--
			} else if (t == ";" || t == ",") && depth == 0 || depth < 0 {
				break
			}
		}
		if v := j.eval(ts[i+2 : end]); v.why == "" {
			j.vars[ts[i].text] = v
		} else if _, ok := j.vars[ts[i].text]; !ok {
			j.vars[ts[i].text] = v
		}
	}
}

var scopes = map[string]bool{"compile": true, "runtime": true, "test": true, "provided": true, "standalone": true}

var depPattern = regexp.MustCompile(`^([^:@]+):([^:@]+)(?::([^:@]+)(?::([^:@]+))?)?(?:@([^:@]+))?$`)

// javaModule reads one build class. It returns nil when the file declares
// neither dependencies nor repositories.
func (b *builder) javaModule(file, src string) (*model.Module, error) {
	tokens, err := tokenize(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	j := &javaFile{tokens: tokens}
	j.collectVars()
	name, _ := filepath.Rel(b.root, file)
	m := &model.Module{Name: filepath.ToSlash(name), Dependencies: []model.Dependency{}}
	foundRepos := false
	scope := ""
	var boms []string
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.str {
			continue
		}
		switch {
		case t.text == ";":
			scope = ""
		case t.text == "scope" && i+3 < len(tokens) && tokens[i+1].text == "(":
			k := i + 2
			if tokens[k].text == "Scope" && k+2 < len(tokens) && tokens[k+1].text == "." {
				k += 2
			}
			if k+1 < len(tokens) && scopes[tokens[k].text] && tokens[k+1].text == ")" {
				scope = tokens[k].text
				i = k + 1
			}
		case t.text == "repositories" && i+1 < len(tokens) && tokens[i+1].text == "=" && (i == 0 || tokens[i-1].text != "."):
			foundRepos = true
			end := i + 2
			for end < len(tokens) && (tokens[end].str || tokens[end].text != ";") {
				end++
			}
			m.Repositories = append(m.Repositories, b.repositories(j, file, tokens[i+2:end])...)
			i = end - 1
		case isCall(tokens, i):
			a, end, ok := args(tokens, i+2)
			if !ok {
				return nil, fmt.Errorf("%s:%d: unterminated %s(...) call", file, t.line, t.text)
			}
			if len(a) == 0 {
				// bld's helpers all take arguments; this is a method of the build class
				continue
			}
			d := j.dependency(t.text, a)
			d.Scope = scope
			d.Source = &model.Source{File: file, Line: t.line}
			if d.Kind == model.KindBOM && d.UncheckedReason == "" {
				boms = append(boms, d.Group+":"+d.Artifact)
			}
			m.Dependencies = append(m.Dependencies, d)
			i = end - 1
		}
	}
	for i := range m.Dependencies {
		d := &m.Dependencies[i]
		if d.Version != "" || d.UncheckedReason != "" {
			continue
		}
		if len(boms) > 0 {
			d.ManagedBy = "bom " + strings.Join(boms, ", ")
		} else {
			d.UncheckedReason = "no version declared"
		}
	}
	if len(m.Dependencies) == 0 && !foundRepos {
		return nil, nil
	}
	return m, nil
}

var calls = map[string]bool{"dependency": true, "module": true, "bom": true, "local": true, "localModule": true}

// isCall reports a call of one of bld's dependency helpers, not a method
// declaration such as "public Dependency dependency(String s)".
func isCall(ts []token, i int) bool {
	if !calls[ts[i].text] || i+1 >= len(ts) || ts[i+1].text != "(" {
		return false
	}
	if i == 0 {
		return true
	}
	prev := ts[i-1]
	if !prev.str && prev.text == "." {
		// jlinkOptions().module(...) is a method of another object.
		return i > 1 && !ts[i-2].str && (ts[i-2].text == "this" || ts[i-2].text == "super")
	}
	return prev.str || !isIdent(rune(prev.text[0])) || prev.text == "return"
}

func (j *javaFile) dependency(call string, a [][]token) model.Dependency {
	var d model.Dependency
	if call == "local" || call == "localModule" {
		v := j.eval(firstArg(a))
		d.Artifact, d.UncheckedReason = v.text, "local file dependency"
		if v.why != "" {
			d.Artifact = joinTokens(firstArg(a))
		}
		return d
	}
	if call == "bom" {
		d.Kind = model.KindBOM
	}
	var version value
	switch len(a) {
	case 1:
		desc := j.eval(a[0])
		if desc.why != "" {
			d.Artifact, d.UncheckedReason = joinTokens(a[0]), "coordinates computed by code: "+desc.why
			return d
		}
		m := depPattern.FindStringSubmatch(desc.text)
		if m == nil {
			d.Artifact, d.UncheckedReason = desc.text, "cannot read coordinates "+desc.text
			return d
		}
		d.Group, d.Artifact, version = m[1], m[2], value{text: m[3]}
	default:
		g, art := j.eval(a[0]), j.eval(a[1])
		if g.why != "" || art.why != "" {
			d.Artifact, d.UncheckedReason = joinTokens(a[0])+":"+joinTokens(a[1]), "coordinates computed by code"
			return d
		}
		d.Group, d.Artifact = g.text, art.text
		if len(a) > 2 {
			version = j.eval(a[2])
		}
	}
	if version.why != "" {
		d.UncheckedReason = "version computed by code: " + version.why
		return d
	}
	d.Version = version.text
	return d
}

func firstArg(a [][]token) []token {
	if len(a) == 0 {
		return nil
	}
	return a[0]
}

// repositories reads the expression assigned to repositories, such as
// List.of(MAVEN_CENTRAL, repository("https://...")), with the credentials
// given in code: repository(location, user, password), new
// Repository(location[, user, password]) and .withCredentials(user,
// password) after any of them. A credential is a string literal, a
// variable holding one, or property("key").
func (b *builder) repositories(j *javaFile, file string, ts []token) []model.Repository {
	var repos []model.Repository
	ignore := map[string]bool{"List": true, "of": true, "new": true, "ArrayList": true, "Repository": true, "Arrays": true, "asList": true, "repository": true}
	for i := 0; i < len(ts); i++ {
		t := ts[i]
		var r model.Repository
		var cred *model.Credential
		var given [][]token // user and password expressions from code
		found, end := false, i+1
		switch {
		case t.text == "repository" && !t.str && i+1 < len(ts) && ts[i+1].text == "(":
			a, e, ok := args(ts, i+2)
			if !ok {
				continue
			}
			end = e
			switch len(a) {
			case 1:
				v := j.eval(a[0])
				if v.why != "" {
					b.warn(fmt.Sprintf("%s:%d: repository(...) is computed by code (%s); it is not searched", file, t.line, redactWhy(v.why)))
					break
				}
				r, cred, found = b.repository(file, t.line, v.text, false)
			case 3:
				r, found = b.location(file, t.line, j.eval(a[0]))
				given = a[1:]
			default:
				b.warn(fmt.Sprintf("%s:%d: repository(...) with %d arguments is not a bld repository; it is not searched", file, t.line, len(a)))
			}
		case t.text == "new" && !t.str && i+2 < len(ts) && ts[i+1].text == "Repository" && ts[i+2].text == "(":
			a, e, ok := args(ts, i+3)
			if !ok {
				continue
			}
			end = e
			if len(a) != 1 && len(a) != 3 {
				b.warn(fmt.Sprintf("%s:%d: new Repository(...) with %d arguments; it is not searched", file, t.line, len(a)))
				break
			}
			r, found = b.location(file, t.line, j.eval(a[0]))
			if len(a) == 3 {
				given = a[1:]
			}
		case t.str || !isIdent(rune(t.text[0])) || ignore[t.text]:
			continue
		case constants[t.text] != "":
			r, found = model.Repository{ID: t.text, URL: constants[t.text]}, true
		case t.text == "MAVEN_LOCAL":
		default:
			b.warn(fmt.Sprintf("%s:%d: repository %s is not a known bld repository; it is not searched", file, t.line, t.text))
		}
		// A chained withCredentials(user, password) replaces them.
		for end+2 < len(ts) && ts[end].text == "." && !ts[end].str && ts[end+1].text == "withCredentials" && ts[end+2].text == "(" {
			a, e, ok := args(ts, end+3)
			if !ok {
				break
			}
			if len(a) == 2 {
				given = a
			}
			end = e
		}
		i = end - 1
		if !found {
			continue
		}
		repos = append(repos, r)
		if given != nil {
			cred = b.codeCredential(j, file, t.line, r, given)
		}
		if cred != nil && b.readCreds {
			extract.AddCredentials(b.project, *cred)
		}
	}
	return repos
}

// codeCredential evaluates the user and password a build class gives a
// repository. bld sends them only when neither is null; jvmup also needs a
// username. A value it cannot evaluate is reported by its expression or
// key, never by its value.
func (b *builder) codeCredential(j *javaFile, file string, line int, r model.Repository, given [][]token) *model.Credential {
	if !b.readCreds {
		return nil
	}
	var values [2]string
	for k, expr := range given {
		if len(expr) == 1 && !expr[0].str && expr[0].text == "null" {
			return nil
		}
		if len(expr) >= 4 && !expr[0].str && expr[0].text == "property" && expr[1].text == "(" {
			a, e, ok := args(expr, 2)
			if ok && e == len(expr) && (len(a) == 1 || len(a) == 2) {
				key := j.eval(a[0])
				if key.why == "" {
					v, ok := b.property(key.text)
					if !ok || v == "" {
						if len(a) == 1 {
							b.warn(fmt.Sprintf("%s:%d: repository %s: property %s is not set; no credentials are sent", file, line, r.ID, key.text))
							return nil
						}
						def := j.eval(a[1])
						if def.why != "" {
							b.warn(fmt.Sprintf("%s:%d: repository %s: the default of property %s is computed by code; no credentials are sent", file, line, r.ID, key.text))
							return nil
						}
						v = def.text
					}
					values[k] = v
					continue
				}
			}
		}
		v := j.eval(expr)
		if v.why != "" {
			b.warn(fmt.Sprintf("%s:%d: repository %s: credentials computed by code (%s); none are sent", file, line, r.ID, redactWhy(v.why)))
			return nil
		}
		values[k] = v.text
	}
	host := ""
	if u, err := url.Parse(r.URL); err == nil {
		host = u.Host
	}
	rel, _ := filepath.Rel(b.root, file)
	return &model.Credential{RepositoryID: r.ID, Host: host, Username: values[0], Password: values[1],
		Source: fmt.Sprintf("bld build code credentials for repository %s (%s:%d)", r.ID, filepath.ToSlash(rel), line)}
}

// redactWhy keeps an evaluation message free of string literals, which may
// hold a secret.
func redactWhy(why string) string {
	if strings.Contains(why, `"`) {
		return "an expression"
	}
	return why
}

func (b *builder) warn(msg string) { b.project.Warnings = append(b.project.Warnings, msg) }

// location resolves the location argument of new Repository(...) or
// repository(location, user, password), which bld does not look up as a
// name.
func (b *builder) location(file string, line int, v value) (model.Repository, bool) {
	if v.why != "" {
		b.warn(fmt.Sprintf("%s:%d: repository location is computed by code (%s); it is not searched", file, line, redactWhy(v.why)))
		return model.Repository{}, false
	}
	u, err := redact.Repository(v.text)
	if redact.Refused(err) {
		b.warn(fmt.Sprintf("%s:%d: %v", file, line, err))
		return model.Repository{}, false
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		b.warn(fmt.Sprintf("%s:%d: repository %q is not a remote URL; it is not searched", file, line, buildfiles.Redact(v.text)))
		return model.Repository{}, false
	}
	return model.Repository{ID: u.String(), URL: extract.WithUserinfo(u.String(), v.text)}, true
}

// repository resolves a name or location as bld's Repository does: a
// bld.repo.<name> property, a constant, or a URL. A named repository's
// bld.repo.<name>.username and .password come with it. ext selects the
// property sources of the bld wrapper, which resolves extensions.
func (b *builder) repository(file string, line int, nameOrURL string, ext bool) (model.Repository, *model.Credential, bool) {
	property := b.property
	if ext {
		property = b.extensionProperty
	}
	location := nameOrURL
	key := "bld.repo." + nameOrURL
	named := false
	if v, ok := property(key); ok {
		location, named = strings.TrimSpace(v), true
	} else if c := constants[nameOrURL]; c != "" {
		return model.Repository{ID: nameOrURL, URL: c}, nil, true
	} else if nameOrURL == "MAVEN_LOCAL" {
		return model.Repository{}, nil, false
	}
	u, err := redact.Repository(location)
	if redact.Refused(err) {
		b.warn(fmt.Sprintf("%s:%d: %v", file, line, err))
		return model.Repository{}, nil, false
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		b.warn(fmt.Sprintf("%s:%d: repository %q is not a known bld repository or remote URL; it is not searched", file, line, buildfiles.Redact(nameOrURL)))
		return model.Repository{}, nil, false
	}
	id := nameOrURL
	if id == location {
		id = u.String()
	}
	r := model.Repository{ID: id, URL: extract.WithUserinfo(u.String(), location)}
	if named && b.readCreds {
		// bld sends credentials only when both are set.
		user, _ := property(key + ".username")
		pass, _ := property(key + ".password")
		if user != "" && pass != "" {
			return r, &model.Credential{RepositoryID: id, Host: u.Host, Username: user, Password: pass,
				Source: "bld properties " + key + ".username and .password"}, true
		}
	}
	return r, nil, true
}

// wrapperModules reports bld itself (downloaded from Maven Central as
// com.uwyn.rife2:bld) and the bld.extension* coordinates, which bld
// resolves in bld.repositories.
func (b *builder) wrapperModules() {
	if b.wrapper == nil {
		return
	}
	file := b.wrapperFile
	d := model.Dependency{Group: "com.uwyn.rife2", Artifact: "bld", Kind: model.KindBuildDep, Source: &model.Source{File: file, Line: 1}, UncheckedReason: "bld-wrapper.properties has no bld.version"}
	if v, line, ok := extract.Property(b.wrapper, "bld.version"); ok {
		d.Version, d.Source.Line, d.UncheckedReason = v, line, ""
	}
	b.project.Modules = append(b.project.Modules, model.Module{Name: "bld", Dependencies: []model.Dependency{d}, Repositories: []model.Repository{model.MavenCentral}})

	ext := model.Module{Name: "bld extensions", Dependencies: []model.Dependency{}}
	for _, key := range propertyKeys(b.wrapper) {
		if !strings.HasPrefix(key, "bld.extension") || strings.HasPrefix(key, "bld.extensions.") {
			continue
		}
		v, line, _ := extract.Property(b.wrapper, key)
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c == "" {
				continue
			}
			d := model.Dependency{Kind: model.KindPlugin, Scope: key, Source: &model.Source{File: file, Line: line}}
			if m := depPattern.FindStringSubmatch(c); m != nil {
				d.Group, d.Artifact, d.Version = m[1], m[2], m[3]
				if d.Version == "" {
					d.UncheckedReason = "no version declared"
				}
			} else {
				d.Artifact, d.UncheckedReason = c, "cannot read coordinates "+c
			}
			ext.Dependencies = append(ext.Dependencies, d)
		}
	}
	if len(ext.Dependencies) == 0 {
		return
	}
	v, line, _ := extract.Property(b.wrapper, "bld.repositories")
	for _, name := range strings.Split(v, ",") {
		if name = strings.TrimSpace(name); name != "" {
			if r, cred, ok := b.repository(file, line, name, true); ok {
				ext.Repositories = append(ext.Repositories, r)
				if cred != nil {
					extract.AddCredentials(b.project, *cred)
				}
			}
		}
	}
	b.project.Modules = append(b.project.Modules, ext)
}

// propertyKeys lists the keys of a .properties document once each, in the
// order they first occur.
func propertyKeys(data []byte) []string {
	var keys []string
	for _, e := range javaprops.Parse(string(data)) {
		if e.Key != "" && !slices.Contains(keys, e.Key) {
			keys = append(keys, e.Key)
		}
	}
	return keys
}
