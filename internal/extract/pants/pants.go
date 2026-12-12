// Package pants reads the third-party JVM artifacts declared in Pants BUILD
// files (jvm_artifact and scala_artifact targets) and the Coursier
// repositories in pants.toml. It parses the files; it never runs Pants.
package pants

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

type Extractor struct{}

func (Extractor) Name() string { return "pants" }

func (Extractor) Detect(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, "pants.toml"))
	return err == nil && fi.Mode().IsRegular()
}

// defaultRepos is the default of [coursier].repos: Google's mirror of Maven
// Central, then Maven Central.
var defaultRepos = []string{"https://maven-central.storage-download.googleapis.com/maven2", "https://repo1.maven.org/maven2"}

const (
	// defaultResolve is the default of [jvm].default_resolve.
	defaultResolve = "jvm-default"
	// defaultScala is what Pants uses for a resolve that has no
	// [scala].version_for_resolve entry (DEFAULT_SCALA_VERSION).
	defaultScala = "2.13.6"
)

// isBuild matches the default [GLOBAL].build_patterns: BUILD and BUILD.*.
func isBuild(name string) bool { return name == "BUILD" || strings.HasPrefix(name, "BUILD.") }

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	cfg, err := readConfig(filepath.Join(root, "pants.toml"))
	if err != nil {
		return nil, err
	}
	files, err := buildfiles.Find(root, isBuild, "dist")
	if err != nil {
		return nil, err
	}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "pants", Root: root, Warnings: cfg.warnings}
	index := map[string]int{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		f, err := starlark.Parse(file, data)
		if err != nil {
			return nil, err
		}
		rel := buildfiles.Rel(root, file)
		p.Warnings = append(p.Warnings, buildfiles.SkippedWarnings(rel, f, "jvm_artifact", "scala_artifact")...)
		var deps []model.Dependency
		for _, c := range f.Calls {
			switch c.Func {
			case "jvm_artifact", "scala_artifact":
				deps = append(deps, cfg.artifact(file, c))
			case "jvm_artifacts":
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s:%d: jvm_artifacts(...) generates targets from another file and was not read", rel, c.Line))
			}
		}
		if len(deps) == 0 {
			continue
		}
		name := filepath.ToSlash(filepath.Dir(rel))
		if name == "." {
			name = "(root)"
		}
		i, ok := index[name]
		if !ok {
			i = len(p.Modules)
			index[name] = i
			p.Modules = append(p.Modules, model.Module{Name: name, Repositories: cfg.repos})
		}
		p.Modules[i].Dependencies = append(p.Modules[i].Dependencies, deps...)
	}
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("no jvm_artifact or scala_artifact targets found in the BUILD files under %s", root)
	}
	if len(cfg.jvmProperties) > 0 && !opts.SkipBuildConfig {
		p.Build = &model.BuildConfig{ProxyProperties: cfg.jvmProperties}
	}
	return p, nil
}

type config struct {
	repos          []model.Repository
	defaultResolve string
	scala          map[string]string // resolve -> Scala version
	warnings       []string
	// jvmProperties are the -D options of [coursier].jvm_options: they may
	// set a proxy, and hold its password.
	jvmProperties model.JVMProperties
}

func readConfig(file string) (*config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	m, err := readTOML(file, string(data))
	if err != nil {
		return nil, err
	}
	cfg := &config{defaultResolve: defaultResolve, scala: map[string]string{}}
	if v, ok := m["jvm.default_resolve"]; ok && !v.isList {
		cfg.defaultResolve = v.str
	}
	for k, v := range m {
		if resolve, ok := strings.CutPrefix(k, "scala.version_for_resolve."); ok && !v.isList {
			cfg.scala[resolve] = v.str
		}
	}
	if v, ok := m["scala.version_for_resolve"]; ok && !v.isList {
		// The string form of a dict option: "{'jvm-default': '2.13.8'}".
		if d, ok := pythonValue(v.str); ok && d.Kind == starlark.Dict {
			for _, e := range d.Entries {
				cfg.scala[e.Key.Str] = e.Value.Str
			}
		}
	}
	cfg.jvmProperties = jvmOptions(m)
	repos := slices.Clone(defaultRepos)
	if v, ok := m["coursier.repos"]; ok {
		if v.isList {
			repos = v.list
		} else {
			edited, ok := editList(repos, v.str)
			if !ok {
				cfg.warnings = append(cfg.warnings, fmt.Sprintf("pants.toml: [coursier].repos value %q was not understood; using the default repositories", buildfiles.Redact(v.str)))
			}
			repos = edited
		}
	}
	if v, ok := m["coursier.repos.add"]; ok && v.isList {
		repos = append(repos, v.list...)
	}
	if v, ok := m["coursier.repos.remove"]; ok && v.isList {
		repos = slices.DeleteFunc(repos, func(r string) bool { return slices.Contains(v.list, r) })
	}
	for _, r := range repos {
		repo, err := buildfiles.Repository(r)
		if err != nil {
			cfg.warnings = append(cfg.warnings, "pants.toml: "+err.Error())
			continue
		}
		if !slices.Contains(cfg.repos, repo) {
			cfg.repos = append(cfg.repos, repo)
		}
	}
	return cfg, nil
}

// jvmOptions reads the system properties of [coursier].jvm_options (Pants
// 2.34): Pants puts -J before each option that lacks it and passes them to
// coursier's launcher, which sets the -J-Dname=value ones as system
// properties before its proxy setup and ignores the rest. A string value
// is a Pants list edit; .add and .remove lists apply after it.
func jvmOptions(m map[string]tomlValue) model.JVMProperties {
	var opts []string
	if v, ok := m["coursier.jvm_options"]; ok {
		if v.isList {
			opts = v.list
		} else {
			opts, _ = editList(nil, v.str)
		}
	}
	if v, ok := m["coursier.jvm_options.add"]; ok && v.isList {
		opts = append(opts, v.list...)
	}
	if v, ok := m["coursier.jvm_options.remove"]; ok && v.isList {
		opts = slices.DeleteFunc(opts, func(o string) bool { return slices.Contains(v.list, o) })
	}
	props := model.JVMProperties{}
	for _, o := range opts {
		kv, ok := strings.CutPrefix(strings.TrimPrefix(o, "-J"), "-D")
		if k, v, _ := strings.Cut(kv, "="); ok && k != "" {
			props[k] = v
		}
	}
	return props
}

// pythonValue evaluates a Python literal, as Pants accepts in string-valued
// list and dict options.
func pythonValue(s string) (starlark.Value, bool) {
	f, err := starlark.Parse("option", []byte("f("+s+")"))
	if err != nil || len(f.Calls) != 1 || len(f.Calls[0].Args) != 1 {
		return starlark.Value{}, false
	}
	return f.Calls[0].Args[0], true
}

// editList applies a Pants list option string: "[...]" replaces the list,
// "+[...]" appends and "-[...]" removes; edits may be joined by commas.
func editList(list []string, s string) ([]string, bool) {
	s = strings.TrimSpace(s)
	op := byte('=')
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		op, s = s[0], s[1:]
	}
	end := strings.IndexByte(s, ']')
	if !strings.HasPrefix(s, "[") || end < 0 {
		return list, false
	}
	v, ok := pythonValue(s[:end+1])
	if !ok || v.Kind != starlark.List {
		return list, false
	}
	var items []string
	for _, it := range v.Items {
		items = append(items, it.Str)
	}
	switch op {
	case '=':
		list = items
	case '+':
		list = append(slices.Clone(list), items...)
	case '-':
		list = slices.DeleteFunc(slices.Clone(list), func(r string) bool { return slices.Contains(items, r) })
	}
	if rest := strings.TrimSpace(s[end+1:]); rest != "" {
		return editList(list, strings.TrimPrefix(rest, ","))
	}
	return list, true
}

func (cfg *config) artifact(file string, c *starlark.Call) model.Dependency {
	// Pants targets take keyword arguments only.
	kw := func(name string, _ int) (starlark.Value, bool) { return c.Arg(name, -1) }
	d := buildfiles.Fields(kw, &model.Source{File: file, Line: c.Line})
	if c.Func == "scala_artifact" {
		cfg.scalaSuffix(c, &d)
	}
	switch {
	case d.UncheckedReason != "":
	case has(c, "jar"):
		d.UncheckedReason = "provided by a local jar file"
	case has(c, "url"):
		d.UncheckedReason = "downloaded from a fixed URL"
	}
	return d
}

func has(c *starlark.Call, name string) bool {
	v, ok := c.Arg(name, -1)
	return ok && v.Kind != starlark.None && v.Kind != starlark.Unknown
}

// scalaSuffix sets the physical artifact name: artifact_<binary> or, with
// crossversion="full", artifact_<full Scala version> of the target's resolve.
func (cfg *config) scalaSuffix(c *starlark.Call, d *model.Dependency) {
	cross := "binary"
	if v, ok := c.Arg("crossversion", -1); ok && v.Kind != starlark.None {
		s, unknown := buildfiles.Text(v)
		if unknown != "" || s != "binary" && s != "full" {
			d.UncheckedReason = "unsupported crossversion " + s
			return
		}
		cross = s
	}
	resolve := cfg.defaultResolve
	if v, ok := c.Arg("resolve", -1); ok && v.Kind != starlark.None {
		s, unknown := buildfiles.Text(v)
		if unknown != "" {
			d.UncheckedReason = "resolve could not be evaluated: " + unknown
			return
		}
		resolve = s
	}
	scala := cfg.scala[resolve]
	if scala == "" {
		scala = defaultScala
	}
	d.Name = d.Artifact
	d.Artifact = extract.ScalaArtifact(d.Artifact, scala, cross, "")
	d.CrossVersion = cross
	d.Kind = buildfiles.Kind(d.Group, d.Artifact)
}
