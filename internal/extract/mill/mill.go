// Package mill exports a Mill build using Mill's own machine-readable output
// (`showNamed` prints JSON on stdout, logs go to stderr). The repositories
// each module resolves with come from jvmup's plugin, loaded for one run
// with --import (see plugin.go); the build's files are never changed.
package mill

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// Extractor implements extract.Extractor for Mill.
type Extractor struct{}

func (Extractor) Name() string { return "mill" }

// buildFiles in the order the Mill launcher picks them. Mill 1.1 and later
// read only build.mill (of these); build.mill.scala and build.sc are
// detected so that such builds get a clear error.
var buildFiles = []string{"build.mill", "build.mill.scala", "build.sc"}

func (Extractor) Detect(dir string) bool {
	for _, f := range buildFiles {
		if exists(filepath.Join(dir, f)) {
			return true
		}
	}
	return false
}

// Dependency tasks (Mill 1.x names) and the scope each one gives.
const (
	depsTask    = "mvnDeps"
	compileTask = "compileMvnDeps"
	runTask     = "runMvnDeps"
	bomTask     = "bomMvnDeps"
)

var depTasks = []string{depsTask, compileTask, runTask, bomTask}

var scopeOf = map[string]string{depsTask: "compile", compileTask: "provided", runTask: "runtime", bomTask: "bom"}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	millVersion, versionFile := readMillVersion(dir)
	buildFile := ""
	for _, f := range buildFiles {
		if exists(filepath.Join(dir, f)) {
			buildFile = filepath.Join(dir, f)
			break
		}
	}
	bin := millCommand(dir, opts.Command, runtime.GOOS)
	// Check the Mill version before running anything: Mill 0.x rejects the
	// flags used below, and a Mill that does not read the build file
	// reports its own internals instead of the build.
	version, where := millVersion, "pinned in "+relPath(dir, versionFile)
	if version == "" {
		version, where = probeMillVersion(ctx, bin, dir), "reported by "+bin+" --version"
	}
	if version != "" {
		if err := checkSupported(version, where); err != nil {
			return nil, err
		}
		if name := filepath.Base(buildFile); !readsBuildFile(version, name) {
			return nil, fmt.Errorf("Mill %s does not read %s (%s); rename it to build.mill", version, name, where)
		}
	}
	run := func(args ...string) (map[string]json.RawMessage, error) {
		stdout, stderr, err := runMill(ctx, dir, bin, opts.Log, append([]string{"--ticker", "false"}, args...)...)
		if err != nil {
			return nil, fmt.Errorf("mill %s: %v\n%s", strings.Join(args, " "), err, stderr.Tail(30))
		}
		out := map[string]json.RawMessage{}
		if err := json.Unmarshal(stdout, &out); err != nil {
			return nil, fmt.Errorf("mill %s: unexpected output: %w", strings.Join(args, " "), err)
		}
		return out, nil
	}

	// List every task first and ask only for the ones that exist: one missing
	// name in a selector (e.g. scalaVersion in a Java-only build) fails the
	// whole showNamed call.
	var warnings []string
	values, err := func() (map[string]json.RawMessage, error) {
		paths, err := resolveTasks(ctx, bin, dir, opts.Log)
		if err != nil {
			return nil, err
		}
		want := map[string]bool{depsTask: true, compileTask: true, runTask: true, bomTask: true, "scalaVersion": true, "repositories": true, "platformSuffix": true}
		var selected []string
		for _, path := range paths {
			// Root-module tasks have no module prefix ("mvnDeps").
			if want[path[strings.LastIndex(path, ".")+1:]] {
				selected = append(selected, path)
			}
		}
		if len(selected) == 0 {
			return map[string]json.RawMessage{}, nil
		}
		selector := selected[0]
		if len(selected) > 1 {
			selector = "{" + strings.Join(selected, ",") + "}"
		}
		return run("showNamed", selector)
	}()
	if err != nil {
		warnings = append(warnings, "Mill task listing failed, exporting "+depsTask+" only: "+firstLine(err.Error()))
		values, err = run("showNamed", "__."+depsTask)
		if err != nil {
			return nil, err
		}
	}
	p := &model.Project{
		SchemaVersion: model.SchemaVersion,
		Tool:          "mill",
		ToolVersion:   millVersion,
		Root:          dir,
		Warnings:      warnings,
	}
	p.Modules, p.Warnings = toModules(values, buildFile, p.Warnings)

	// The repositories each module resolves with, as Mill computes them
	// (repositoriesTask), and the credentials it sends to them. The
	// repositories task, read above, is the fallback.
	var resolved map[string]resolvedModule
	if len(p.Modules) > 0 {
		out, err := resolvedRepositories(ctx, dir, bin, opts.Log, !opts.SkipBuildConfig)
		if err != nil {
			p.Warnings = append(p.Warnings, "could not read the repositories Mill resolves with, so each module's repositories task is used: "+redact.Text(firstLine(err.Error())))
			if files := repositoriesTaskOverrides(dir); len(files) > 0 {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s overrides repositoriesTask; repositories added there are not searched and their dependencies may show as missing; list them in repositories", strings.Join(files, ", ")))
			}
		} else {
			var w []string
			resolved, w = resolvedModules(out)
			p.Warnings = append(p.Warnings, w...)
			// Modules the plugin did not list at all (failed ones have a
			// warning of their own) are named, since nothing else would be.
			reported := map[string]bool{}
			for _, m := range out.Modules {
				reported[cmp.Or(m.Name, rootModule)] = true
			}
			var missed []string
			for i, m := range p.Modules {
				r, ok := resolved[m.Name]
				if ok && r.exact {
					p.Modules[i].Repositories = r.repos
				} else if !reported[m.Name] {
					missed = append(missed, m.Name)
				}
			}
			if len(missed) > 0 {
				p.Warnings = append(p.Warnings, "jvmup's Mill plugin did not report the repositories of modules "+strings.Join(missed, ", ")+", so their repositories task is used: repositories added in repositoriesTask are not searched")
			}
		}
	}
	if !opts.SkipBuildConfig {
		skip := map[string]bool{}
		var entries []repoCredential
		for _, name := range slices.Sorted(maps.Keys(resolved)) {
			skip[name] = true
			entries = append(entries, resolved[name].creds...)
		}
		entries = append(entries, repositoryCredentials(values, skip)...)
		creds, w := agreeingCredentials(entries)
		extract.AddCredentials(p, creds...)
		p.Warnings = append(p.Warnings, w...)
	}

	// Build plugins live in the meta-build (level 1).
	meta := model.Module{Name: "mill-build", Repositories: []model.Repository{model.MavenCentral}}
	if millVersion != "" {
		meta.Dependencies = append(meta.Dependencies, model.Dependency{
			Group: "com.lihaoyi", Artifact: "mill-dist", Name: "mill", Version: millVersion,
			Kind: model.KindBuildDep, Source: &model.Source{File: versionFile},
		})
	}
	if mv, err := run("--meta-level", "1", "showNamed", depsTask); err == nil {
		// Mill 1.x plugins are published for platform mill1 and Scala 3.
		platform, scalaBin := "mill1", "3"
		var deps []string
		for _, raw := range mv {
			deps = append(deps, depStrings(raw)...)
		}
		for _, s := range deps {
			d, ok := parseDep(s)
			if !ok {
				continue
			}
			md := d.physical(scalaBin, scalaBin, platform)
			md.Kind = model.KindPlugin
			md.Scope = "build"
			md.Source = &model.Source{File: buildFile}
			meta.Dependencies = append(meta.Dependencies, md)
		}
	} else {
		p.Warnings = append(p.Warnings, "could not read Mill build plugins: "+firstLine(err.Error()))
	}
	if len(meta.Dependencies) > 0 {
		p.Modules = append(p.Modules, meta)
	}
	extract.AddScalafmt(p, dir, meta.Name, meta.Repositories)
	return p, nil
}

// resolveTasks lists every task path of the build (`mill resolve __`).
func resolveTasks(ctx context.Context, bin, dir string, log io.Writer) ([]string, error) {
	stdout, stderr, err := runMill(ctx, dir, bin, log, "--ticker", "false", "resolve", "__")
	if err != nil {
		return nil, fmt.Errorf("mill resolve __: %v\n%s", err, stderr.Tail(30))
	}
	var paths []string
	for _, line := range strings.Split(string(stdout), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.ContainsAny(line, " \t") {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

// rootModule names the build's root module, whose tasks have no prefix.
const rootModule = "(root)"

// repoID is a credential-free ID for a repository given only as a URL.
// repoID names a Mill repository, which has no name of its own, by its host
// (and port, when not the default), as scala-cli and Coursier repositories
// elsewhere are named. The URL is only used for one that has no host.
func repoID(raw string) string {
	raw = redact.URL(raw)
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return extract.HostID(u)
	}
	return raw
}

// parentModule is the module a nested module belongs to: "core" for
// "core.test", the root module for "test".
func parentModule(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[:i]
	}
	return rootModule
}

func toModules(values map[string]json.RawMessage, buildFile string, warnings []string) ([]model.Module, []string) {
	type acc struct {
		scalaVersion string
		platform     string // Scala.js/Native platform suffix without "_", e.g. sjs1
		repos        []model.Repository
		deps         map[string][]string // task -> dep strings
	}
	mods := map[string]*acc{}
	get := func(name string) *acc {
		if mods[name] == nil {
			mods[name] = &acc{deps: map[string][]string{}}
		}
		return mods[name]
	}
	for key, raw := range values {
		mod, task := rootModule, key
		if i := strings.LastIndex(key, "."); i >= 0 {
			mod, task = key[:i], key[i+1:]
		}
		a := get(mod)
		switch task {
		case "scalaVersion":
			_ = json.Unmarshal(raw, &a.scalaVersion)
		case "platformSuffix":
			var suffix string
			if json.Unmarshal(raw, &suffix) == nil {
				a.platform = strings.TrimPrefix(suffix, "_")
			}
		case "repositories":
			var rs []string
			if json.Unmarshal(raw, &rs) == nil {
				for _, r := range rs {
					// Userinfo is dropped: credentials come from JVMUP_REPO_*
					// or coursier, never from the model.
					u, err := redact.Repository(r)
					switch {
					case redact.Refused(err):
						warnings = append(warnings, err.Error())
					case err == nil && u.Host != "":
						a.repos = append(a.repos, model.Repository{ID: extract.HostID(u), URL: u.String()})
					default:
						a.repos = append(a.repos, model.Repository{ID: repoID(r), URL: redact.URL(r)})
					}
				}
			}
		default:
			if _, ok := scopeOf[task]; ok {
				a.deps[task] = depStrings(raw)
			}
		}
	}
	names := make([]string, 0, len(mods))
	for n := range mods {
		names = append(names, n)
	}
	sort.Strings(names)
	// Test modules are scoped "test". Those of the root module are named
	// "test" and "test.*".
	_, hasRoot := mods[rootModule]
	isTest := func(n string) bool {
		return strings.HasSuffix(n, ".test") || strings.Contains(n, ".test.") ||
			hasRoot && (n == "test" || strings.HasPrefix(n, "test."))
	}
	var out []model.Module
	for _, n := range names {
		a := mods[n]
		scalaBin := scalaBinary(a.scalaVersion)
		m := model.Module{
			Name:               n,
			ScalaVersion:       a.scalaVersion,
			ScalaBinaryVersion: scalaBin,
			// Mill resolves from Maven Central plus any repositories added.
			Repositories: append([]model.Repository{model.MavenCentral}, a.repos...),
		}
		testModule := isTest(n)
		for _, task := range depTasks {
			for _, s := range a.deps[task] {
				d, ok := parseDep(s)
				if !ok {
					m.Dependencies = append(m.Dependencies, model.Dependency{Artifact: s, UncheckedReason: "unparsed dependency " + s})
					continue
				}
				md := d.physical(a.scalaVersion, scalaBin, a.platform)
				md.Scope = scopeOf[task]
				if testModule && md.Scope == "compile" {
					md.Scope = "test"
				}
				if task == bomTask {
					md.Kind = model.KindBOM
					md.Scope = "import"
				}
				if md.UncheckedReason == "" && md.CrossVersion != "none" && a.scalaVersion == "" {
					md.UncheckedReason = "Scala cross-versioned dependency in a module without scalaVersion"
				}
				md.Source = &model.Source{File: buildFile}
				m.Dependencies = append(m.Dependencies, md)
			}
		}
		// A test module inherits its parent's Scala library; report it only
		// when the test module's scalaVersion differs.
		inherited := false
		if parent := mods[parentModule(n)]; testModule && parent != nil {
			inherited = parent.scalaVersion == a.scalaVersion
		}
		if lib, ok := scalaLibrary(a.scalaVersion, m.Dependencies); ok && !inherited {
			lib.Scope = "compile"
			if testModule {
				lib.Scope = "test"
			}
			lib.Source = &model.Source{File: buildFile}
			m.Dependencies = append([]model.Dependency{lib}, m.Dependencies...)
		}
		if len(m.Dependencies) > 0 {
			out = append(out, m)
		}
	}
	return out, warnings
}

// repositoryCredentials returns the credentials written into the URLs of
// the build's repositories (https://user:password@host/path), for the
// modules not in skip. Coursier sends them to that repository as written,
// without percent-decoding, so they are kept that way.
func repositoryCredentials(values map[string]json.RawMessage, skip map[string]bool) []repoCredential {
	keys := make([]string, 0, len(values))
	for k := range values {
		if k == "repositories" || strings.HasSuffix(k, ".repositories") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []repoCredential
	for _, k := range keys {
		var rs []string
		if json.Unmarshal(values[k], &rs) != nil {
			continue
		}
		module := rootModule
		if i := strings.LastIndex(k, "."); i >= 0 {
			module = k[:i]
		}
		if skip[module] {
			continue
		}
		for _, r := range rs {
			user, password, u, ok := urlCredentials(r)
			if !ok {
				if u, err := redact.Repository(r); err == nil && u.Host != "" {
					out = append(out, repoCredential{id: extract.HostID(u)})
				}
				continue
			}
			out = append(out, repoCredential{id: extract.HostID(u), cred: &model.Credential{
				RepositoryID: extract.HostID(u), Host: strings.ToLower(u.Host), Username: user, Password: password,
				Source: "the repository URL in the repositories of Mill module " + module}})
		}
	}
	return out
}

// repoCredential is a repository of a module and the credentials Mill
// sends to it (nil: none).
type repoCredential struct {
	id   string
	cred *model.Credential
}

// agreeingCredentials keeps the credentials of the repositories that agree.
// Mill repositories are named by host, and jvmup sends a repository ID's
// credentials to every repository with that ID, so they are used only when
// every repository with the ID carries the same ones; otherwise none are,
// with a warning.
func agreeingCredentials(entries []repoCredential) ([]model.Credential, []string) {
	var creds []model.Credential
	conflict, bare := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		if e.cred == nil {
			bare[e.id] = true
			continue
		}
		i := slices.IndexFunc(creds, func(o model.Credential) bool { return o.RepositoryID == e.id })
		switch {
		case i < 0:
			creds = append(creds, *e.cred)
		case !sameSecrets(creds[i], *e.cred):
			conflict[e.id] = true
		}
	}
	var warnings []string
	creds = slices.DeleteFunc(creds, func(c model.Credential) bool {
		if conflict[c.RepositoryID] || bare[c.RepositoryID] {
			warnings = append(warnings, "the Mill repositories on "+c.RepositoryID+" do not all carry the same credentials, so none are used; set "+envPrefix(c.RepositoryID)+"USERNAME and _PASSWORD")
			return true
		}
		return false
	})
	return creds, warnings
}

// sameSecrets reports whether two credentials send the same thing.
func sameSecrets(a, b model.Credential) bool {
	return a.Username == b.Username && a.Password == b.Password && maps.Equal(a.Headers, b.Headers)
}

// urlCredentials returns the user and password of an http(s) repository
// URL as coursier reads them: the raw user information before the only @
// of the authority, split at the first colon. A URL jvmup does not search
// (see redact.Repository) gives none.
func urlCredentials(raw string) (user, password string, u *url.URL, ok bool) {
	raw = strings.TrimSpace(raw)
	u, err := redact.Repository(raw)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", "", nil, false
	}
	_, rest, found := strings.Cut(raw, "://")
	if !found {
		return "", "", nil, false
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if strings.Count(authority, "@") != 1 {
		return "", "", nil, false
	}
	userinfo, _, _ := strings.Cut(authority, "@")
	user, password, _ = strings.Cut(userinfo, ":")
	if user == "" {
		return "", "", nil, false
	}
	return user, password, u, true
}

// envPrefix is JVMUP_REPO_<ID>_ for repository id, as jvmup reads it.
func envPrefix(id string) string {
	return "JVMUP_REPO_" + strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToUpper(id)) + "_"
}

// repositoriesTaskOverrides lists the build files that define
// repositoriesTask: the repositories added there are coursier objects that
// no named task shows, so the export cannot see them. The files searched
// are every *.mill file and the .scala files under mill-build/; out/,
// hidden folders, node_modules and target are skipped. The match is
// textual, so a definition in a comment counts too: a needless warning is
// better than a silent gap.
func repositoriesTaskOverrides(dir string) []string {
	var files []string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != dir && (strings.HasPrefix(name, ".") || name == "out" || name == "node_modules" || name == "target") {
				return filepath.SkipDir
			}
			return nil
		}
		rel := relPath(dir, path)
		if !strings.HasSuffix(name, ".mill") && !(strings.HasPrefix(rel, "mill-build/") && strings.HasSuffix(name, ".scala")) {
			return nil
		}
		if b, err := os.ReadFile(path); err == nil && overridesRepositoriesTask.Match(b) {
			files = append(files, rel)
		}
		return nil
	})
	return files
}

var overridesRepositoriesTask = regexp.MustCompile(`\bdef\s+repositoriesTask\b`)

// depStrings accepts the string form of a dependency list that Mill 1.x
// prints, and keeps the older object form as a fallback so that no other
// shape silently loses dependencies.
func depStrings(raw json.RawMessage) []string {
	var ss []string
	if json.Unmarshal(raw, &ss) == nil {
		return ss
	}
	// A failed decode leaves an empty string for every object it met.
	ss = nil
	var objs []struct {
		Dep struct {
			Module struct {
				Organization string `json:"organization"`
				Name         string `json:"name"`
			} `json:"module"`
			Version string `json:"version"`
		} `json:"dep"`
		Cross struct {
			Type string `json:"$type"`
		} `json:"cross"`
	}
	if json.Unmarshal(raw, &objs) != nil {
		return nil
	}
	for _, o := range objs {
		sep := ":"
		switch {
		case strings.HasSuffix(o.Cross.Type, "Binary"):
			sep = "::"
		case strings.HasSuffix(o.Cross.Type, "Full"):
			sep = ":::"
		}
		ss = append(ss, o.Dep.Module.Organization+sep+o.Dep.Module.Name+":"+o.Dep.Version)
	}
	return ss
}

// millDep is a parsed Mill dependency string such as
// "org::name:1.0", "org:::name:1.0", "org::name::1.0" or "org:name:1.0;classifier=x".
type millDep struct {
	group, name, version string
	cross                string // none | binary | full
	platform             bool   // "::" before the version
}

func parseDep(s string) (millDep, bool) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ";"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ":")
	if len(parts) < 3 || parts[0] == "" {
		return millDep{}, false
	}
	d := millDep{group: parts[0], cross: "none"}
	i := 1
	empties := 0
	for i < len(parts) && parts[i] == "" {
		empties++
		i++
	}
	switch empties {
	case 0:
	case 1:
		d.cross = "binary"
	case 2:
		d.cross = "full"
	default:
		return millDep{}, false
	}
	if i >= len(parts) {
		return millDep{}, false
	}
	d.name = parts[i]
	i++
	if i < len(parts) && parts[i] == "" {
		d.platform = true
		i++
	}
	if i >= len(parts) || parts[i] == "" {
		return millDep{}, false
	}
	d.version = parts[i]
	return d, true
}

func (d millDep) physical(scalaVersion, scalaBin, platform string) model.Dependency {
	artifact := d.name
	if d.platform && platform != "" {
		artifact += "_" + platform
	}
	switch d.cross {
	case "binary":
		artifact += "_" + scalaBin
	case "full":
		artifact += "_" + scalaVersion
	}
	md := model.Dependency{
		Group: d.group, Artifact: artifact, Name: d.name, Version: d.version,
		Kind: model.KindLibrary, CrossVersion: d.cross,
	}
	if d.group == "org.scala-lang" && (d.name == "scala-library" || d.name == "scala3-library") {
		md.Kind = model.KindScala
	}
	return md
}

// scalaLibrary is the Scala library a module's scalaVersion selects, as sbt
// reports it, unless the module declares one itself.
func scalaLibrary(scalaVersion string, deps []model.Dependency) (model.Dependency, bool) {
	if scalaVersion == "" {
		return model.Dependency{}, false
	}
	for _, d := range deps {
		if d.Kind == model.KindScala {
			return model.Dependency{}, false
		}
	}
	lib := model.Dependency{Group: "org.scala-lang", Artifact: "scala-library", Version: scalaVersion, Kind: model.KindScala}
	if strings.HasPrefix(scalaVersion, "3.") {
		lib.Artifact, lib.Name, lib.CrossVersion = "scala3-library_3", "scala3-library", "binary"
	}
	return lib, true
}

func scalaBinary(v string) string {
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "3.") {
		return "3"
	}
	parts := strings.SplitN(v, ".", 3)
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return v
}

// checkSupported refuses Mill versions below 1.0; where says how the
// version was found.
func checkSupported(version, where string) error {
	v := strings.TrimSuffix(strings.TrimSuffix(version, "-native"), "-jvm")
	if major, _, _ := strings.Cut(v, "."); major == "0" {
		return fmt.Errorf("Mill %s is not supported; jvmup needs Mill 1.0 or later (%s)", version, where)
	}
	return nil
}

// readsBuildFile reports whether a Mill 1.x version reads the root build
// file name: Mill 1.0 reads build.mill, build.mill.scala and build.sc;
// later versions only build.mill.
func readsBuildFile(version, name string) bool {
	if name == "build.mill" {
		return true
	}
	return strings.HasPrefix(version, "1.0.") || version == "1.0"
}

// millCommand is the Mill to run: the given command, the project's launcher
// (./mill, or mill.bat by absolute path on Windows), or mill on PATH.
func millCommand(dir, command, goos string) string {
	switch {
	case command != "":
		return command
	case goos == "windows" && exists(filepath.Join(dir, "mill.bat")):
		return filepath.Join(dir, "mill.bat")
	case goos != "windows" && exists(filepath.Join(dir, "mill")):
		return "./mill"
	}
	return "mill"
}

// probeMillVersion asks the Mill command for its version ("Mill Build Tool
// version 1.4.1"). It returns "" if the command fails or prints something
// else; the export then runs as usual.
func probeMillVersion(ctx context.Context, bin, dir string) string {
	cmd := extract.Command(ctx, dir, bin, "--version")
	var out bytes.Buffer
	cmd.Stdout = &out
	// --version may start a Mill daemon that keeps stdout open.
	if err := run(cmd); err != nil {
		return ""
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Mill Build Tool version "); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				return f[0]
			}
		}
	}
	return ""
}

// readMillVersion reads the Mill version the build pins, in the order the
// Mill launcher reads it: .mill-version, .config/mill-version,
// build.mill.yaml, then the "//| mill-version:" header of the build file.
func readMillVersion(dir string) (version, file string) {
	for _, f := range []string{".mill-version", filepath.Join(".config", "mill-version")} {
		path := filepath.Join(dir, f)
		if b, err := os.ReadFile(path); err == nil {
			first, _, _ := strings.Cut(strings.ReplaceAll(string(b), "\r", "\n"), "\n")
			if v := strings.TrimSpace(first); v != "" {
				return v, path
			}
			return "", ""
		}
	}
	if path := filepath.Join(dir, "build.mill.yaml"); exists(path) {
		if b, err := os.ReadFile(path); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "mill-version" {
					if v = headerValue(v); v != "" {
						return v, path
					}
				}
			}
		}
		return "", ""
	}
	for _, f := range buildFiles {
		path := filepath.Join(dir, f)
		fh, err := os.Open(path)
		if err != nil {
			continue
		}
		defer fh.Close()
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "//|") {
				if line == "" {
					continue
				}
				break
			}
			body := strings.TrimSpace(strings.TrimPrefix(line, "//|"))
			if k, v, ok := strings.Cut(body, ":"); ok && strings.TrimSpace(k) == "mill-version" {
				if v = headerValue(v); v != "" {
					return v, path
				}
			}
		}
		// The launcher reads only the first build file it finds.
		return "", ""
	}
	return "", ""
}

// headerValue cleans a "mill-version:" value as the launcher does: drops a
// "#" comment and quotes.
func headerValue(v string) string {
	v, _, _ = strings.Cut(v, "#")
	return strings.TrimSpace(strings.NewReplacer(`"`, "", "'", "").Replace(v))
}

// relPath names a file relative to the build directory for messages.
func relPath(dir, path string) string {
	if r, err := filepath.Rel(dir, path); err == nil {
		return filepath.ToSlash(r)
	}
	return path
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func firstLine(s string) string {
	if i := strings.Index(s, "\n"); i >= 0 {
		return s[:i]
	}
	return s
}

type tail struct{ bytes.Buffer }

func (t *tail) Tail(n int) string {
	lines := strings.Split(strings.TrimRight(t.String(), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
