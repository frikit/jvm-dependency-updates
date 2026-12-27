// Package pants reads the third-party JVM artifacts declared in Pants BUILD
// files (jvm_artifact and scala_artifact targets) and the Coursier
// repositories in pants.toml. It parses the files; it never runs Pants.
package pants

import (
	"context"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
	"github.com/frikit/jvm-dependency-updates/internal/version"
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
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "pants", ToolVersion: cfg.version, Root: root, Warnings: cfg.warnings,
		CoursierVersion: coursierVersion(cfg.coursier, cfg.version)}
	index := map[string]int{}
	for _, file := range files {
		data, err := readfile.Read(file)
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
				d := cfg.artifact(file, c)
				if d.UncheckedReason == "" {
					d.UncheckedReason = cfg.stop
				}
				deps = append(deps, d)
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
	if cfg.projectScalaCli && !opts.SkipBuildConfig {
		p.Warnings = append(p.Warnings, "pants.toml: [coursier].jvm_options: the scala-cli configuration that -Dscala-cli.config names is not read: only your own environment or home folder may name one, as it may hold logins and proxies; to use it, set the option in ~/.pants.rc or PANTS_COURSIER_JVM_OPTIONS")
	}
	return p, nil
}

type config struct {
	// version is the Pants that runs, as the pants launcher picks it:
	// PANTS_VERSION when set and not empty, else [GLOBAL].pants_version
	// of pants.toml, which alone it reads (scie-pants, src/main.rs and
	// src/config.rs).
	version        string
	repos          []model.Repository
	defaultResolve string
	// resolveUnknown says why [jvm].default_resolve is not known ("" when
	// it is): the Scala version of a scala_artifact in it is not known
	// either.
	resolveUnknown string
	scala          dictValue // resolve -> Scala version
	warnings       []string
	// stop is why Pants stops before it resolves ("" when it does not):
	// every dependency is then unchecked with it.
	stop string
	// jvmProperties are the -D options of [coursier].jvm_options: they may
	// set a proxy, and hold its password.
	jvmProperties model.JVMProperties
	// projectScalaCli is set when a file of the project named a scala-cli
	// configuration, which jvmProperties then leaves out.
	projectScalaCli bool
	// coursier is the coursier version [coursier].version selects, "" for
	// Pants' default.
	coursier string
}

func readConfig(file string) (*config, error) {
	srcs, warnings, err := optionSources(file, os.Environ())
	if err != nil {
		return nil, err
	}
	cfg := &config{defaultResolve: defaultResolve, warnings: warnings}
	cfg.version = pantsVersion(file)
	// [coursier].version: the coursier Pants downloads and runs, such as
	// "v2.1.24"; Pants' default otherwise.
	cv, _, _, w := scalarOption(srcs, "coursier.version", true)
	cfg.warnings = append(cfg.warnings, w...)
	cfg.coursier = strings.TrimPrefix(strings.TrimSpace(cv), "v")
	v, ok, unknown, w := scalarOption(srcs, "jvm.default_resolve", true)
	cfg.warnings = append(cfg.warnings, w...)
	if ok {
		cfg.defaultResolve = v
	}
	cfg.resolveUnknown = unknown
	cfg.scala, w = dictOption(srcs, "scala.version_for_resolve")
	cfg.warnings = append(cfg.warnings, w...)
	// A wrong proxy or repository list would send private coordinates
	// elsewhere: when jvmup cannot read them it stops the lookups.
	opts, w := listOption(srcs, "coursier.jvm_options", nil, true)
	cfg.warnings = append(cfg.warnings, w...)
	cfg.jvmProperties = jvmOptions(opts)
	cfg.dropProjectScalaCli(srcs)
	repos, w := listOption(srcs, "coursier.repos", defaultRepos, true)
	cfg.warnings = append(cfg.warnings, w...)
	for _, r := range repos {
		repo, err := buildfiles.Repository(r)
		if err != nil {
			cfg.warnings = append(cfg.warnings, "pants.toml: "+err.Error())
			continue
		}
		repo.URL = extract.WithUserinfo(repo.URL, r)
		if !slices.Contains(cfg.repos, repo) {
			cfg.repos = append(cfg.repos, repo)
		}
	}
	// Pants checks the config files after it reads the options.
	if w := verifyStop(srcs); w != "" {
		cfg.warnings = append(cfg.warnings, w)
	}
	// Pants stops at the first; the others are left out with it.
	cfg.warnings = slices.DeleteFunc(cfg.warnings, func(w string) bool {
		if strings.HasPrefix(w, stopPrefix) || strings.HasPrefix(w, jvmupStopPrefix) {
			if cfg.stop == "" {
				cfg.stop = w
			}
			return true
		}
		return false
	})
	return cfg, nil
}

// pantsVersion is the Pants version the launcher runs (config.version):
// PANTS_VERSION, else [GLOBAL].pants_version of the file PANTS_TOML names
// (relative to the build root, where the launcher runs), else of the root
// pants.toml, which it parses itself, as written, whatever
// PANTS_CONFIG_FILES says (scie-pants 0.13.4 src/main.rs and
// src/config.rs L62-81).
func pantsVersion(file string) string {
	if v := strings.TrimSpace(os.Getenv("PANTS_VERSION")); v != "" {
		return v
	}
	if f, ok := os.LookupEnv("PANTS_TOML"); ok {
		if f != "" && !filepath.IsAbs(f) {
			f = filepath.Join(filepath.Dir(file), f)
		}
		file = f
	}
	data, err := readfile.Read(file)
	if err != nil {
		return ""
	}
	m, err := readTOML(file, string(data))
	if err != nil {
		return ""
	}
	if v, ok := m["GLOBAL.pants_version"]; ok && !v.isList && !v.isTable {
		return strings.TrimSpace(v.str)
	}
	return ""
}

// coursierVersion is the coursier Pants runs: [coursier].version
// (selected), else the default_version of the Pants version's
// CoursierSubsystem (checked at each release from 2.6 to 2.34: 2.0.13,
// 2.0.16-169 from 2.9, 2.1.0-M5-18 from 2.12, 2.1.6 from 2.18, 2.1.24 from
// 2.31), "" when neither is known.
func coursierVersion(selected, pants string) string {
	switch {
	case selected != "":
		return selected
	case pants == "" || version.Compare(pants, "2.6.0") < 0:
		return ""
	case version.Compare(pants, "2.9.0") < 0:
		return "2.0.13"
	case version.Compare(pants, "2.12.0") < 0:
		return "2.0.16-169-g194ebc55c"
	case version.Compare(pants, "2.18.0") < 0:
		return "2.1.0-M5-18-gfebf9838c"
	case version.Compare(pants, "2.31.0") < 0:
		return "2.1.6"
	}
	return "2.1.24"
}

// jvmOptions reads the system properties of [coursier].jvm_options (Pants
// 2.34): Pants puts -J before each option that lacks it and passes them to
// coursier's launcher, which sets the -J-Dname=value ones as system
// properties before its proxy setup and ignores the rest.
func jvmOptions(opts []string) model.JVMProperties {
	props := model.JVMProperties{}
	for _, o := range opts {
		kv, ok := strings.CutPrefix(strings.TrimPrefix(o, "-J"), "-D")
		if k, v, _ := strings.Cut(kv, "="); ok && k != "" {
			props[k] = v
		}
	}
	return props
}

// dropProjectScalaCli replaces a scala-cli configuration that only a file of
// the project names (-Dscala-cli.config) with the one that the user's own
// environment, home folder or system files name, if any: it may hold logins
// and proxies, and jvmup reads a Pants build without running it (#292).
func (cfg *config) dropProjectScalaCli(srcs []optionSource) {
	const name = "scala-cli.config"
	v, ok := cfg.jvmProperties[name]
	if !ok {
		return
	}
	own, _ := listOption(slices.DeleteFunc(slices.Clone(srcs), func(s optionSource) bool { return s.project }), "coursier.jvm_options", nil, true)
	mine, set := jvmOptions(own)[name]
	if set && mine == v {
		return
	}
	cfg.projectScalaCli = v != ""
	delete(cfg.jvmProperties, name)
	if set {
		cfg.jvmProperties[name] = mine
	}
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
	} else if cfg.resolveUnknown != "" {
		d.UncheckedReason = "the default resolve, and so the Scala version, is not known: " + cfg.resolveUnknown
		return
	}
	scala, _, unknown := cfg.scala.get(resolve)
	if unknown != "" {
		d.UncheckedReason = fmt.Sprintf("the Scala version of resolve %s is not known: %s", resolve, unknown)
		return
	}
	if scala == "" {
		// ScalaSubsystem.version_for_resolve: an empty value is none.
		scala = defaultScala
	}
	d.Name = d.Artifact
	d.Artifact = extract.ScalaArtifact(d.Artifact, scala, cross, "")
	d.CrossVersion = cross
	d.Kind = buildfiles.Kind(d.Group, d.Artifact)
}
