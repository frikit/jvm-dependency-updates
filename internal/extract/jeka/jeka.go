// Package jeka reads the dependencies of a JeKa build from jeka.properties
// and jeka.project.deps, without running JeKa.
package jeka

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

const (
	propertiesFile = "jeka.properties"
	depsFile       = "jeka.project.deps"
)

// Extractor reads JeKa builds.
type Extractor struct {
	// os stands for runtime.GOOS in tests (goos).
	os string
}

func (Extractor) Name() string { return "jeka" }

func (Extractor) Detect(dir string) bool {
	return isFile(filepath.Join(dir, propertiesFile)) || isFile(filepath.Join(dir, depsFile))
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (e Extractor) Extract(_ context.Context, dir string, opts extract.Options) (*model.Project, error) {
	home, _ := os.UserHomeDir()
	return e.extract(dir, opts, home, os.Environ())
}

// extract reads the build with the given user home and environment, so that
// tests do not depend on the machine's.
func (e Extractor) extract(dir string, opts extract.Options, home string, environ []string) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if !(Extractor{}).Detect(root) {
		return nil, fmt.Errorf("no %s or %s in %s", propertiesFile, depsFile, root)
	}
	x := &extractor{root: root, project: &model.Project{SchemaVersion: model.SchemaVersion, Tool: e.Name(), Root: root}, seen: map[string]bool{},
		env: environment(environ), exactEnv: exactEnvironment(environ), readCreds: !opts.SkipBuildConfig}
	x.readGlobal(home)
	x.readSystemProperties()
	if err := x.readAppended(root); err != nil {
		return nil, err
	}
	javaHome := x.javaHome(root, home, e.goos())
	x.project.Warnings = append(x.project.Warnings, extract.OldJavaWarning("JeKa", extract.JavaVersion(javaHome))...)
	if javaHome != "" && x.readCreds {
		if x.project.Build == nil {
			x.project.Build = &model.BuildConfig{}
		}
		x.project.Build.JavaHome = javaHome
	}
	if err := x.base(root); err != nil {
		return nil, err
	}
	return x.project, nil
}

type extractor struct {
	root    string
	project *model.Project
	seen    map[string]bool
	env     map[string]string
	// exactEnv holds the environment variables by their own names only,
	// as the jeka launcher reads them (launcherProp).
	exactEnv map[string]string
	global   []byte
	// sysprops are the Java system properties jvmup can see.
	sysprops map[string]string
	// readCreds is false for jvmup export, which sends nothing.
	readCreds bool
}

// readSystemProperties reads the Java system properties the environment
// gives the JeKa JVM: JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, then JEKA_OPTS,
// which the jeka launchers pass to java as one argument, then
// _JAVA_OPTIONS, which the JVM reads after its command line (#158).
func (x *extractor) readSystemProperties() {
	lookup := func(k string) (string, bool) { v, ok := x.env[k]; return v, ok }
	x.sysprops, _ = extract.LauncherProperties(lookup)
	if opts := x.env["JEKA_OPTS"]; opts != "" {
		extract.SystemProperties(x.sysprops, []string{opts})
	}
	extract.AddJavaOptions(x.sysprops, lookup)
}

// readAppended adds the -D options of the jeka.cmd._append* properties,
// which JeKa appends to its command line (CmdLineArgs), in key order; it
// sets them as system properties, over the others, before it reads the
// repositories of the project's dependencies. -D options typed on the
// command line itself are not known here.
func (x *extractor) readAppended(root string) error {
	p, err := loadProps(root)
	if err != nil {
		return err
	}
	p = x.withEnvironment(p)
	appended := map[string]string{}
	for _, key := range p.keys("jeka.cmd._append") {
		value, _ := p.get(key)
		extract.SystemProperties(x.sysprops, extract.JVMOptions(value))
		extract.SystemProperties(appended, extract.JVMOptions(value))
		// A proxy password among them stays out of the output.
		redact.JVMOptions(value)
	}
	// JeKa's own HttpClient reads them too: its proxy and its limits
	// (checked with 0.11.79 and a logging server:
	// -Djdk.httpclient.redirects.retrylimit and -Dhttp.proxyHost there
	// take effect) (#167).
	if len(appended) > 0 && x.readCreds {
		if x.project.Build == nil {
			x.project.Build = &model.BuildConfig{}
		}
		x.project.Build.AppendedProperties = appended
	}
	return nil
}

// environment exposes environment variables as JeKa does: under their own
// name and lower-cased with _ turned into ., so JEKA_REPOS_DOWNLOAD is also
// jeka.repos.download. A variable's own name wins over another's dotted form.
func environment(environ []string) map[string]string {
	env := map[string]string{}
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		env[strings.ReplaceAll(strings.ToLower(name), "_", ".")] = value
	}
	for _, kv := range environ {
		if name, value, ok := strings.Cut(kv, "="); ok && name != "" {
			env[name] = value
		}
	}
	return env
}

// readGlobal reads $JEKA_USER_HOME/global.properties (~/.jeka by default),
// which every JeKa build inherits below its jeka.properties files.
func (x *extractor) readGlobal(home string) {
	dir := x.env["JEKA_USER_HOME"]
	if dir == "" {
		if home == "" {
			return
		}
		dir = filepath.Join(home, ".jeka")
	}
	file := filepath.Join(dir, "global.properties")
	data, err := readLatin1(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s cannot be read; its properties are not used", file))
	}
	x.global = data
}

// props reads properties of a base directory: its own jeka.properties, then
// the parent directories' files as long as each has one. Keys starting with
// _ apply only to the directory that declares them. For repositories, JeKa's
// other sources are added (see withEnvironment).
type props struct {
	files    [][]byte // own file first; nil when absent
	paths    []string
	sysprops map[string]string
	env      map[string]string
	global   []byte
	budget   int // what interpolate may still add
}

// withEnvironment returns p with the sources JeKa reads around the
// jeka.properties files: Java system properties and the environment above
// them, global.properties below. They are used only for repositories and
// their credentials, so the machine's environment does not change the
// versions jvmup reports.
func (x *extractor) withEnvironment(p *props) *props {
	q := *p
	q.sysprops, q.env, q.global = x.sysprops, x.env, x.global
	return &q
}

// readLatin1 reads a .properties file as JeKa does, from an InputStream:
// ISO-8859-1, returned as UTF-8.
func readLatin1(file string) ([]byte, error) {
	data, err := readfile.Read(file)
	if err != nil {
		return nil, err
	}
	return []byte(javaprops.Latin1(data)), nil
}

func loadProps(dir string) (*props, error) {
	p := &props{}
	for d := dir; ; d = filepath.Dir(d) {
		file := filepath.Join(d, propertiesFile)
		data, err := readLatin1(file)
		if errors.Is(err, os.ErrNotExist) {
			if d == dir && filepath.Dir(d) != d {
				p.files, p.paths = append(p.files, nil), append(p.paths, file)
				continue
			}
			if d == dir {
				p.files, p.paths = append(p.files, nil), append(p.paths, file)
			}
			break
		}
		if err != nil {
			return nil, err
		}
		p.files, p.paths = append(p.files, data), append(p.paths, file)
		if filepath.Dir(d) == d {
			break
		}
	}
	return p, nil
}

// own returns a key declared in the directory's own file, with its line,
// without trailing white space: own values are versions and paths.
func (p *props) own(key string) (string, int, bool) {
	v, line, ok := p.ownExact(key)
	return strings.TrimRight(v, " \t\f"), line, ok
}

// ownExact is own with the value as Java reads it, trailing white space
// included, which matters for credentials.
func (p *props) ownExact(key string) (string, int, bool) {
	if v, line, ok := extract.PropertyExact(p.files[0], key); ok {
		return v, line, true
	}
	return extract.PropertyExact(p.files[0], "_"+key)
}

// get returns a key as JeKa resolves it, with its placeholders replaced.
func (p *props) get(key string) (string, bool) {
	return p.getDepth(key, 0)
}

// lookup returns the raw value of a key from the first source that has it.
func (p *props) lookup(key string) (string, bool) {
	if v, ok := p.sysprops[key]; ok {
		return v, true
	}
	if v, ok := p.env[key]; ok {
		return v, true
	}
	if v, _, ok := p.ownExact(key); ok {
		return v, true
	}
	for _, data := range append(p.files[1:len(p.files):len(p.files)], p.global) {
		if v, _, ok := extract.PropertyExact(data, key); ok {
			return v, true
		}
	}
	return "", false
}

// keys lists the property names that start with prefix in every source, as
// JkProperties.getAllStartingWith finds them, sorted.
func (p *props) keys(prefix string) []string {
	seen := map[string]bool{}
	add := func(key string) {
		if strings.HasPrefix(key, prefix) {
			seen[key] = true
		}
	}
	for k := range p.sysprops {
		add(k)
	}
	for k := range p.env {
		add(k)
	}
	for i, data := range append(p.files, p.global) {
		for _, e := range javaprops.Parse(string(data)) {
			// A key starting with _ is its own directory's only.
			if k, own := strings.CutPrefix(e.Key, "_"); own && i == 0 {
				add(k)
			} else if !own {
				add(e.Key)
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

var placeholder = regexp.MustCompile(`\$\{([^}]+)\}`)

// maxValue is the text the placeholders of one value may add: values that
// name each other several times would grow without end (#284).
const maxValue = 64 << 10

// interpolate replaces ${key} with property values, leaving unknown ones.
func (p *props) interpolate(s string, depth int) string {
	if depth > 10 {
		return s
	}
	if depth == 0 {
		p.budget = maxValue
	}
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		key := m[2 : len(m)-1]
		if p.budget < 0 {
			return m
		}
		v, ok := p.getDepth(key, depth+1)
		if p.budget -= 1 + len(v); !ok || p.budget < 0 {
			return m
		}
		return v
	})
}

func (p *props) getDepth(key string, depth int) (string, bool) {
	raw, ok := p.lookup(key)
	if !ok {
		return "", false
	}
	return p.interpolate(raw, depth), true
}

// base reads one JeKa base directory and then its child bases.
func (x *extractor) base(dir string) error {
	// By its real path: a link may lead back to a base already read.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		real = dir
	}
	if x.seen[real] {
		return nil
	}
	x.seen[real] = true
	p, err := loadProps(dir)
	if err != nil {
		return err
	}
	name, _ := filepath.Rel(x.root, dir)
	if name == "." {
		name = filepath.Base(x.root)
	}
	if dir == x.root {
		x.project.ToolVersion = x.jekaVersion(p)
		x.project.JekaEngine = jekaEngine(x.project.ToolVersion, x.withEnvironment(p))
	}
	m := model.Module{Name: filepath.ToSlash(name), Dependencies: []model.Dependency{}}
	m.Repositories = x.repositories(p)
	m.Dependencies = append(m.Dependencies, x.propertyDeps(p)...)
	deps, err := projectDeps(dir, p)
	if err != nil {
		return err
	}
	m.Dependencies = append(m.Dependencies, deps...)
	x.project.Modules = append(x.project.Modules, m)

	children, _, _ := p.own("jeka.child-bases")
	for _, child := range strings.Split(p.interpolate(children, 0), ",") {
		child = strings.TrimSpace(child)
		if child == "" {
			continue
		}
		matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(child)))
		if err != nil {
			return fmt.Errorf("%s: jeka.child-bases: %v", p.paths[0], err)
		}
		slices.Sort(matches)
		for _, c := range matches {
			if c != dir && (Extractor{}).Detect(c) {
				if err := x.base(c); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var jekaGithub = model.Repository{ID: "jekaGithub", URL: "https://maven.pkg.github.com/jeka-dev/jeka"}

// repositories reads jeka.repos.download: URLs or aliases, Maven Central
// when it is empty. A refused URL does not bring Maven Central back: the
// build declared somewhere else. URLs get the jeka.repos.download.username
// and .password credentials, named repositories their own.
func (x *extractor) repositories(p *props) []model.Repository {
	p = x.withEnvironment(p)
	var repos []model.Repository
	refused := false
	value, _ := p.get("jeka.repos.download")
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		location, credentials := item, "jeka.repos.download"
		switch {
		case item == "":
			continue
		case item == "mavenCentral":
			repos = append(repos, model.MavenCentral)
			continue
		case item == "jekaGithub":
			repos = append(repos, jekaGithub)
			x.githubCredential(p)
			continue
		case !hasScheme(item):
			v, ok := p.get("jeka.repos." + item)
			v = strings.TrimSpace(v)
			if !ok || !hasScheme(v) {
				x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: jeka.repos.download names unknown repository %q", p.paths[0], item))
				continue
			}
			location, credentials = v, "jeka.repos."+item
		}
		if strings.HasPrefix(location, "file:") {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: local repository %s is not searched", p.paths[0], redact.URL(location)))
			continue
		}
		u, err := redact.Repository(location)
		if redact.Refused(err) {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: %v", p.paths[0], err))
			refused = true
			continue
		}
		if err != nil {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: invalid repository URL %q", p.paths[0], redact.URL(location)))
			continue
		}
		id := item
		if hasScheme(item) {
			id = u.String()
		}
		repos = append(repos, model.Repository{ID: id, URL: extract.WithUserinfo(u.String(), location)})
		x.credential(p, credentials, id, u.Host)
	}
	if len(repos) == 0 && !refused {
		repos = []model.Repository{model.MavenCentral}
	}
	return repos
}

// credential adds what JeKa sends to repository id: Basic authentication
// from <prefix>.username and <prefix>.password, and the headers
// <prefix>.headers.<name>. A value with a placeholder no property defines is
// not sent; the warning names the key, never the value.
func (x *extractor) credential(p *props, prefix, id, host string) {
	if !x.readCreds {
		return
	}
	user, _ := p.get(prefix + ".username")
	pass, _ := p.get(prefix + ".password")
	for _, kv := range [][2]string{{"username", user}, {"password", pass}} {
		if placeholder.MatchString(kv[1]) {
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: %s.%s uses an undefined property; no credentials are sent to repository %s", p.paths[0], prefix, kv[0], id))
			user, pass = "", ""
			break
		}
	}
	x.add(p, prefix, id, host, user, pass, "JeKa properties "+prefix+".username and .password")
}

// add adds the credentials and headers JeKa sends to repository id. As in
// JkRepoCredentials, Basic authentication is sent unless the username and
// the password are both blank, and it replaces an Authorization header:
// JeKa overwrites the header of a URL in jeka.repos.download and sends it
// Basic authentication twice, and sends a named repository both, Basic
// first (observed with 0.11.79).
func (x *extractor) add(p *props, prefix, id, host, user, pass, source string) {
	c := model.Credential{RepositoryID: id, Host: host, Source: source}
	c.Headers = x.headers(p, prefix, id)
	if len(c.Headers) > 0 {
		c.Source = "JeKa properties " + prefix + ".headers.*"
	}
	if !blank(user) || !blank(pass) {
		c.Source = source
		if prefix != "jeka.repos.download" {
			// JeKa's HttpClient adds the header after Basic (observed with
			// 0.11.79), whatever the case of its name.
			for _, name := range slices.Sorted(maps.Keys(c.Headers)) {
				if strings.EqualFold(name, "Authorization") {
					c.ExtraAuthorization = c.Headers[name]
					delete(c.Headers, name)
					break
				}
			}
		}
		maps.DeleteFunc(c.Headers, func(name, _ string) bool { return name == "Authorization" })
		basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
		if user != "" {
			c.Username, c.Password = user, pass
		} else {
			if c.Headers == nil {
				c.Headers = map[string]string{}
			}
			c.Headers["Authorization"] = basic
		}
		if prefix == "jeka.repos.download" {
			// The second Authorization line of a URL repository.
			c.ExtraAuthorization = basic
		}
	}
	if len(c.Headers) == 0 {
		c.Headers = nil
	}
	extract.AddCredentials(x.project, c)
}

// headers reads <prefix>.headers.<name> from every source JeKa reads.
func (x *extractor) headers(p *props, prefix, id string) map[string]string {
	var out map[string]string
	for _, key := range p.keys(prefix + ".headers.") {
		name := strings.TrimPrefix(key, prefix+".headers.")
		value, _ := p.get(key)
		switch {
		case placeholder.MatchString(value):
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: %s uses an undefined property; it is not sent to repository %s", p.paths[0], key, id))
		case !extract.ValidHeader(name, value):
			x.project.Warnings = append(x.project.Warnings, fmt.Sprintf("%s: %s is not a valid HTTP header; it is not sent to repository %s", p.paths[0], key, id))
		default:
			if out == nil {
				out = map[string]string{}
			}
			out[http.CanonicalHeaderKey(name)] = value
		}
	}
	return out
}

// blank is JkUtilsString.isBlank: empty once String.trim removes every
// character up to the space.
func blank(s string) bool { return strings.TrimFunc(s, func(r rune) bool { return r <= ' ' }) == "" }

// githubCredential adds what JeKa sends to its jekaGithub alias: the
// GITHUB_TOKEN variable when it is not blank (user GITHUB_TOKEN), else
// jeka.repos.jekaGithub.username and .password, and its headers.
func (x *extractor) githubCredential(p *props) {
	if !x.readCreds {
		return
	}
	if token := x.env["GITHUB_TOKEN"]; !blank(token) {
		x.add(p, "jeka.repos.jekaGithub", jekaGithub.ID, "maven.pkg.github.com", "GITHUB_TOKEN", token, "the GITHUB_TOKEN environment variable")
		return
	}
	x.credential(p, "jeka.repos.jekaGithub", jekaGithub.ID, "maven.pkg.github.com")
}

func hasScheme(s string) bool {
	return strings.HasPrefix(s, "http:") || strings.HasPrefix(s, "https:") || strings.HasPrefix(s, "file:")
}

// jekaVersion is the version of JeKa that the jeka launcher runs for the
// build (compute_JEKA_DIST_DIR of its script, 0.11.73 to 0.11.79):
// jeka.version of the root's jeka.properties, of a parent's, else of
// global.properties; none when jeka.distrib.location names a distribution
// or the version is "." (the launcher's own) (#153).
//
// The launcher reads the values as written. jvmup takes the jeka.properties
// value as the jeka-core row does (propertyDeps), and global.properties's
// only as written, never filled in from it: the version is exported, and
// global.properties holds credentials.
func (x *extractor) jekaVersion(p *props) string {
	q := *p
	q.global = x.global
	if v, ok := q.lookup("jeka.distrib.location"); ok && strings.TrimSpace(v) != "" {
		return ""
	}
	v, ok := p.get("jeka.version")
	if !ok {
		v, _, _ = extract.PropertyExact(x.global, "jeka.version")
		if strings.Contains(v, "${") {
			return ""
		}
	}
	if v = strings.TrimSpace(v); v == "." {
		return ""
	}
	return v
}

// jekaEngine is the dependency engine JeKa of that version resolves with
// (JkInternalDependencyResolver.isNativeEngine, from the sources of 0.11.73
// to 0.11.79): jeka.dep.engine, "ivy" or "native" in any case, from its
// system properties, environment and properties files; Ivy by default
// before 0.11.75, the native engine from 0.11.75 (observed with 0.11.73:
// Ivy asks once with HEAD, jeka.dep.engine=native in jeka.properties or
// JEKA_OPTS makes 3 GET attempts) and only it from 0.11.78, or when the
// version is not known (#153).
func jekaEngine(jekaVersion string, p *props) string {
	v, _ := p.get("jeka.dep.engine")
	v = strings.ToLower(strings.TrimSpace(v))
	switch {
	case jekaVersion == "" || version.Compare(jekaVersion, "0.11.78") >= 0:
		return "native"
	case version.Compare(jekaVersion, "0.11.75") < 0 && v != "native":
		return "ivy"
	case v == "ivy":
		return "ivy"
	}
	return "native"
}

// propertyDeps reads the JeKa version, the Kotlin version and the build
// classpath that this directory's own jeka.properties declares.
func (x *extractor) propertyDeps(p *props) []model.Dependency {
	file := p.paths[0]
	var deps []model.Dependency
	jekaVersion, _ := p.get("jeka.version")
	jekaVersion = strings.TrimRight(jekaVersion, " \t\f")
	if v, line, ok := p.own("jeka.version"); ok {
		d := model.Dependency{Group: "dev.jeka", Artifact: "jeka-core", Name: "jeka", Version: strings.TrimSpace(p.interpolate(v, 0)), Kind: model.KindBuildDep, Source: &model.Source{File: file, Line: line}}
		unresolved(&d)
		deps = append(deps, d)
	}
	if v, line, ok := p.own("jeka.kotlin.version"); ok {
		d := model.Dependency{Group: "org.jetbrains.kotlin", Artifact: "kotlin-stdlib", Version: strings.TrimSpace(p.interpolate(v, 0)), Kind: model.KindScala, Source: &model.Source{File: file, Line: line}}
		unresolved(&d)
		deps = append(deps, d)
	}
	for _, key := range []string{"jeka.classpath", "jeka.inject.classpath"} {
		v, line, ok := p.own(key)
		if !ok {
			continue
		}
		for _, desc := range strings.FieldsFunc(p.interpolate(v, 0), func(r rune) bool { return r == ' ' || r == ',' || r == '\t' }) {
			d := model.Dependency{Kind: model.KindBuildDep, Scope: key, Source: &model.Source{File: file, Line: line}}
			if !strings.Contains(desc, ":") {
				d.Artifact, d.UncheckedReason = desc, "file or project on the JeKa classpath"
				deps = append(deps, d)
				continue
			}
			c, err := parseCoordinate(desc)
			if err != nil {
				d.Artifact, d.UncheckedReason = desc, err.Error()
				deps = append(deps, d)
				continue
			}
			d.Group, d.Artifact, d.Version = c.group, c.artifact, c.version
			if d.Version == "" && d.Group == "dev.jeka" {
				// JeKa versions its own plugins with the running JeKa.
				d.Version, d.ManagedBy = jekaVersion, "jeka.version"
				if d.Version == "" {
					d.UncheckedReason = "dev.jeka plugin without a version and no jeka.version"
				}
			}
			if key == "jeka.inject.classpath" && d.UncheckedReason == "" {
				d.UncheckedReason = "jeka.inject.classpath is no longer supported by JeKa; use jeka.classpath"
			}
			unresolved(&d)
			deps = append(deps, d)
		}
	}
	return deps
}

func unresolved(d *model.Dependency) {
	if d.UncheckedReason == "" && strings.Contains(d.Version, "${") {
		d.UncheckedReason = "unresolved property in version " + d.Version
	}
}

type coordinate struct {
	group, artifact, version string
	bom                      bool
}

// parseCoordinate reads JeKa's notations: group:name, group:name:version,
// group:name:classifiers:version, group:name:classifiers:extension:version,
// group:name:classifiers:extension: and group:name:version@pom.
func parseCoordinate(s string) (coordinate, error) {
	var c coordinate
	if strings.ContainsAny(s, " \t") {
		return c, fmt.Errorf("invalid coordinate %q", s)
	}
	rest, atPom := strings.CutSuffix(s, "@pom")
	s, c.bom = rest, atPom
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 5 || parts[0] == "" || parts[1] == "" {
		return c, fmt.Errorf("invalid coordinate %q", s)
	}
	c.group, c.artifact = parts[0], parts[1]
	switch len(parts) {
	case 3:
		c.version = parts[2]
	case 4:
		c.version = parts[3]
	case 5:
		// group:name::pom:version is a BOM as well
		c.version, c.bom = parts[4], c.bom || parts[3] == "pom"
	}
	if atPom && len(parts) != 3 {
		return c, fmt.Errorf("invalid coordinate %q", s+"@pom")
	}
	return c, nil
}

// depLine is one coordinate or path line of jeka.project.deps.
type depLine struct {
	section, text string
	line          int
}

func readDeps(file string, p *props) ([]depLine, error) {
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var lines []depLine
	section := ""
	for i, raw := range strings.Split(string(data), "\n") {
		text := strings.TrimSpace(p.interpolate(strings.TrimSuffix(raw, "\r"), 0))
		if cut := strings.IndexByte(text, '#'); cut >= 0 {
			text = strings.TrimSpace(text[:cut])
		}
		switch {
		case text == "":
		case strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]"):
			section = text[1 : len(text)-1]
		case section == "" || strings.HasPrefix(text, "!"):
			// JeKa ignores lines before the first section; ! lines exclude.
		default:
			lines = append(lines, depLine{section, text, i + 1})
		}
	}
	return lines, nil
}

// projectDeps reads jeka.project.deps. Versions and BOMs in its [version]
// section, and in the parent directory's file, apply to versionless lines.
func projectDeps(dir string, p *props) ([]model.Dependency, error) {
	file := filepath.Join(dir, depsFile)
	lines, err := readDeps(file, p)
	if err != nil || lines == nil {
		return nil, err
	}
	// JeKa inherits [version] entries from every parent directory's file,
	// as long as each parent has one.
	var parentLines []depLine
	for d := filepath.Dir(dir); d != filepath.Dir(d); d = filepath.Dir(d) {
		ls, err := readDeps(filepath.Join(d, depsFile), p)
		if err != nil {
			return nil, err
		}
		if ls == nil {
			break
		}
		parentLines = append(parentLines, ls...)
	}
	managed := map[string]bool{}
	var boms []string
	for _, l := range parentLines {
		if l.section == "version" {
			if c, err := parseCoordinate(l.text); err == nil && c.version != "" {
				if c.bom {
					boms = append(boms, c.group+":"+c.artifact)
				} else {
					managed[c.group+":"+c.artifact] = true
				}
			}
		}
	}
	var deps []model.Dependency
	for _, l := range lines {
		d := model.Dependency{Scope: l.section, Source: &model.Source{File: file, Line: l.line}}
		if !strings.Contains(l.text, ":") {
			d.Artifact, d.UncheckedReason = l.text, "local project or file dependency"
			deps = append(deps, d)
			continue
		}
		c, err := parseCoordinate(l.text)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %v", file, l.line, err)
		}
		d.Group, d.Artifact, d.Version = c.group, c.artifact, c.version
		if l.section == "version" {
			if c.version == "" {
				return nil, fmt.Errorf("%s:%d: [version] entry %q needs a version", file, l.line, l.text)
			}
			if c.bom {
				d.Kind = model.KindBOM
				boms = append(boms, c.group+":"+c.artifact)
			} else {
				managed[c.group+":"+c.artifact] = true
			}
		}
		unresolved(&d)
		deps = append(deps, d)
	}
	for i := range deps {
		d := &deps[i]
		if d.Version != "" || d.UncheckedReason != "" {
			continue
		}
		switch {
		case managed[d.Group+":"+d.Artifact]:
			d.ManagedBy = "dependencyManagement [version]"
		case len(boms) > 0:
			d.ManagedBy = "bom " + strings.Join(boms, ", ")
		default:
			d.UncheckedReason = "no version and no [version] entry"
		}
	}
	return deps, nil
}
