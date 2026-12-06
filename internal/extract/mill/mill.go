// Package mill exports a Mill build using Mill's own machine-readable output
// (`showNamed` prints JSON on stdout, logs go to stderr), so nothing is
// injected into the build.
package mill

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Extractor implements extract.Extractor for Mill.
type Extractor struct{}

func (Extractor) Name() string { return "mill" }

var buildFiles = []string{"build.mill", "build.mill.scala", "build.sc"}

func (Extractor) Detect(dir string) bool {
	for _, f := range buildFiles {
		if exists(filepath.Join(dir, f)) {
			return true
		}
	}
	return false
}

// taskSet names the dependency tasks for a Mill generation.
type taskSet struct {
	deps, compile, run, bom string
}

var (
	tasks1  = taskSet{"mvnDeps", "compileMvnDeps", "runMvnDeps", "bomMvnDeps"}
	tasks0  = taskSet{"ivyDeps", "compileIvyDeps", "runIvyDeps", "bomIvyDeps"}
	scopeOf = map[string]string{}
)

func init() {
	for _, t := range []taskSet{tasks1, tasks0} {
		scopeOf[t.deps] = "compile"
		scopeOf[t.compile] = "provided"
		scopeOf[t.run] = "runtime"
		scopeOf[t.bom] = "bom"
	}
}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	millVersion, versionFile := readMillVersion(dir)
	ts := tasks1
	if millVersion != "" && !isMill1(millVersion) {
		ts = tasks0
	}
	bin := opts.Command
	if bin == "" {
		bin = "mill"
		if exists(filepath.Join(dir, "mill")) {
			bin = "./mill"
		}
	}
	run := func(args ...string) (map[string]json.RawMessage, error) {
		full := append([]string{"--ticker", "false"}, args...)
		cmd := exec.CommandContext(ctx, bin, full...)
		cmd.Dir = dir
		var stdout bytes.Buffer
		var stderr tail
		cmd.Stdout = &stdout
		if opts.Log != nil {
			cmd.Stderr = io.MultiWriter(opts.Log, &stderr)
		} else {
			cmd.Stderr = &stderr
		}
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("mill %s: %v\n%s", strings.Join(args, " "), err, stderr.Tail(30))
		}
		out := map[string]json.RawMessage{}
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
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
		want := map[string]bool{ts.deps: true, ts.compile: true, ts.run: true, ts.bom: true, "scalaVersion": true, "repositories": true, "platformSuffix": true}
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
		warnings = append(warnings, "Mill task listing failed, exporting "+ts.deps+" only: "+firstLine(err.Error()))
		values, err = run("showNamed", "__."+ts.deps)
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
	buildFile := ""
	for _, f := range buildFiles {
		if exists(filepath.Join(dir, f)) {
			buildFile = filepath.Join(dir, f)
			break
		}
	}
	p.Modules = toModules(values, ts, buildFile)

	// Build plugins live in the meta-build (level 1).
	meta := model.Module{Name: "mill-build", Repositories: []model.Repository{model.MavenCentral}}
	if millVersion != "" {
		meta.Dependencies = append(meta.Dependencies, model.Dependency{
			Group: "com.lihaoyi", Artifact: "mill-dist", Name: "mill", Version: millVersion,
			Kind: model.KindBuildDep, Source: &model.Source{File: versionFile},
		})
	}
	if mv, err := run("--meta-level", "1", "showNamed", ts.deps); err == nil {
		platform, scalaBin := millPlatform(millVersion)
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
	return p, nil
}

// resolveTasks lists every task path of the build (`mill resolve __`).
func resolveTasks(ctx context.Context, bin, dir string, log io.Writer) ([]string, error) {
	cmd := exec.CommandContext(ctx, bin, "--ticker", "false", "resolve", "__")
	cmd.Dir = dir
	var stdout bytes.Buffer
	var stderr tail
	cmd.Stdout = &stdout
	if log != nil {
		cmd.Stderr = io.MultiWriter(log, &stderr)
	} else {
		cmd.Stderr = &stderr
	}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("mill resolve __: %v\n%s", err, stderr.Tail(30))
	}
	var paths []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.ContainsAny(line, " \t") {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

// rootModule names the build's root module, whose tasks have no prefix.
const rootModule = "(root)"

// repoID is a credential-free ID for a repository given only as a URL.
func repoID(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		u.User = nil
		return u.String()
	}
	return raw
}

func toModules(values map[string]json.RawMessage, ts taskSet, buildFile string) []model.Module {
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
					a.repos = append(a.repos, model.Repository{ID: repoID(r), URL: r})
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
		// Test modules are scoped "test".
		testModule := strings.HasSuffix(n, ".test") || strings.Contains(n, ".test.")
		for _, task := range []string{ts.deps, ts.compile, ts.run, ts.bom} {
			for _, s := range a.deps[task] {
				d, ok := parseDep(s)
				if !ok {
					m.Dependencies = append(m.Dependencies, model.Dependency{Artifact: s, Unchecked: "unparsed dependency " + s})
					continue
				}
				md := d.physical(a.scalaVersion, scalaBin, a.platform)
				md.Scope = scopeOf[task]
				if testModule && md.Scope == "compile" {
					md.Scope = "test"
				}
				if task == ts.bom {
					md.Kind = model.KindBOM
					md.Scope = "import"
				}
				if md.Unchecked == "" && md.CrossVersion != "none" && a.scalaVersion == "" {
					md.Unchecked = "Scala cross-versioned dependency in a module without scalaVersion"
				}
				md.Source = &model.Source{File: buildFile}
				m.Dependencies = append(m.Dependencies, md)
			}
		}
		if lib, ok := scalaLibrary(a.scalaVersion, m.Dependencies); ok {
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
	return out
}

// depStrings accepts both the Mill 0.12+/1.x string form and the older
// object form of a dependency list.
func depStrings(raw json.RawMessage) []string {
	var ss []string
	if json.Unmarshal(raw, &ss) == nil {
		return ss
	}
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

// millPlatform returns the plugin platform suffix and the meta-build Scala
// binary version for a Mill version.
func millPlatform(v string) (platform, scalaBin string) {
	switch {
	case v == "" || isMill1(v):
		return "mill1", "3"
	case strings.HasPrefix(v, "0.12") || strings.HasPrefix(v, "0.11"):
		return "mill0.11", "2.13"
	case strings.HasPrefix(v, "0.10"):
		return "mill0.10", "2.13"
	default:
		parts := strings.SplitN(v, ".", 3)
		if len(parts) >= 2 {
			return "mill" + parts[0] + "." + parts[1], "2.13"
		}
		return "mill" + v, "2.13"
	}
}

func isMill1(v string) bool {
	return !strings.HasPrefix(v, "0.")
}

// readMillVersion reads the Mill version from the build header, .mill-version
// or .config/mill-version.
func readMillVersion(dir string) (version, file string) {
	for _, f := range buildFiles {
		path := filepath.Join(dir, f)
		fh, err := os.Open(path)
		if err != nil {
			continue
		}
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
				fh.Close()
				return strings.Trim(strings.TrimSpace(v), `"'`), path
			}
		}
		fh.Close()
	}
	for _, f := range []string{".mill-version", filepath.Join(".config", "mill-version")} {
		path := filepath.Join(dir, f)
		if b, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(b)), path
		}
	}
	return "", ""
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
