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
	"errors"
	"fmt"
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
	"github.com/frikit/jvm-dependency-updates/internal/extract/buildfiles"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	jvmversion "github.com/frikit/jvm-dependency-updates/internal/version"
	"github.com/frikit/jvm-dependency-updates/internal/yamlite"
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

// Dependency tasks (Mill 1.x names). Not every module has each, nor does
// every Mill 1.x: annotationProcessorsMvnDeps and mandatoryBomMvnDeps are
// not in 1.0.6.
const (
	depsTask    = "mvnDeps"
	compileTask = "compileMvnDeps"
	runTask     = "runMvnDeps"
	// What a module type of Mill's adds: the library of a test framework
	// (munitVersion, jupiterVersion), Groovy (groovyVersion), and others
	// that have no row (mandatoryRow).
	mandatoryTask = "mandatoryMvnDeps"
	bomTask       = "bomMvnDeps"
	// The BOMs a module type of Mill's adds. Each takes its version from a
	// member that the build has to set: springBootPlatformVersion,
	// quarkusPlatformVersion, groovyVersion.
	frameworkBOMTask = "mandatoryBomMvnDeps"
	managementTask   = "depManagement"
	scalacTask       = "scalacPluginMvnDeps"
	scaladocTask     = "scalaDocPluginMvnDeps" // by default those of scalacTask
	kotlincTask      = "kotlincPluginMvnDeps"
	processorsTask   = "annotationProcessorsMvnDeps"
	kspTask          = "kotlinSymbolProcessors"
)

// depTasks is the order of their rows.
var depTasks = []string{depsTask, compileTask, runTask, mandatoryTask, bomTask, frameworkBOMTask, managementTask,
	scalacTask, scaladocTask, kotlincTask, processorsTask, kspTask}

// scopeOf is the scope each one gives.
var scopeOf = map[string]string{depsTask: "compile", compileTask: "provided", runTask: "runtime", mandatoryTask: "compile", bomTask: "import", frameworkBOMTask: "import",
	managementTask: "dependencyManagement", scalacTask: "compiler-plugin", scaladocTask: "compiler-plugin", kotlincTask: "compiler-plugin",
	processorsTask: "annotationProcessor", kspTask: "ksp"}

// inheritedTasks are those whose list a test module takes over from the
// module it belongs to (JavaTests, ScalaTests, KotlinTests).
var inheritedTasks = []string{mandatoryTask, frameworkBOMTask, managementTask, scalacTask, scaladocTask, kotlincTask}

func (e Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (_ *model.Project, err error) {
	dir, err = filepath.Abs(dir)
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
	// Mill would wait for a pipe without end.
	if err := readfile.Check(buildFile); err != nil {
		return nil, err
	}
	bin := millCommand(dir, opts.Command, runtime.GOOS)
	if err := extract.OnPath(ctx, dir, bin); err != nil {
		return nil, fmt.Errorf("mill showNamed: %w", err)
	}
	// Mill's output is held for the log until jvmup's plugin, which runs
	// last, has reported the credentials Mill resolved, then passed on,
	// redacted, on every way out: the build may print one jvmup does not
	// read itself.
	var log *heldLog
	if opts.Log != nil {
		logDir, err := extract.TempDir("jvmup-mill-log-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(logDir)
		log = &heldLog{dir: logDir}
		defer log.replay(opts.Log)
	}
	// A Mill run failed, or was stopped, and jvmup's plugin reported no
	// credentials: the build may have printed a secret it read from the
	// environment or a system property. Before the log is passed on.
	var failed, reported bool
	// The version of the Mill that runs, once known.
	var version string
	defer func() {
		if failed && !reported {
			note := extract.UnreportedNote("Mill", ctx.Err() != nil)
			if unread := maskBuildReads(dir, version); len(unread) > 0 {
				note = unreadNote(unread) + "\n" + note
			}
			log.note(strings.TrimSuffix(note, "\n"))
			if err != nil {
				// The tail it quotes was redacted before these were known,
				// and may end inside a value Mill was stopped in. A stop
				// keeps one line naming the run, as cancelled gives it, with
				// context.Canceled or DeadlineExceeded in the chain; its note
				// is in the log.
				msg := redact.Partial(err.Error())
				if cerr := ctx.Err(); cerr != nil && errors.Is(err, cerr) {
					err = fmt.Errorf("%s: %w", strings.TrimSuffix(msg, ": "+cerr.Error()), cerr)
				} else {
					err = errors.New(msg + "\n" + strings.TrimSuffix(note, "\n"))
				}
			}
		}
	}()
	// Check the Mill version before running anything: Mill 0.x rejects the
	// flags used below, and a Mill that does not read the build file
	// reports its own internals instead of the build.
	// The Mill that runs: the project's ./mill and mill.bat take
	// MILL_VERSION over the files that pin a version (Mill 1.4.1's
	// scripts); a mill on PATH or a given command may not read the pin at
	// all (Homebrew's launcher runs its own version whatever the build
	// pins), so it is asked, and the pin stands only when it cannot say.
	// The lookups follow this version too; the mill-dist row keeps the pin.
	//
	// The flag that runs Mill without a daemon, and its place, follow
	// launched: the version when it is known to be the one that runs, ""
	// when not. A pin that stands because the probe of such a command
	// failed is not known to be: that command may run another Mill (with
	// MILL_VERSION=0.12.17 and a build's mill-opts --no-daemon, Mill 0.12
	// fails the probe, and the pin's --no-daemon would start its server).
	version, where := millVersion, "pinned in "+relPath(dir, versionFile)
	probed := false
	launched := ""
	if opts.Command == "" && bin != "mill" {
		if env := strings.TrimSpace(os.Getenv("MILL_VERSION")); env != "" {
			version, where = env, "set by MILL_VERSION"
		}
		if version == "" {
			probed = true
			version, where = probeMillVersion(ctx, bin, dir), "reported by "+bin+" --version"
		}
		launched = version
	} else {
		probed = true
		if v := probeMillVersion(ctx, bin, dir); v != "" {
			version, where, launched = v, "reported by "+bin+" --version", v
		}
	}
	// A cancelled probe reports no version: the export ends there.
	if err := ctx.Err(); err != nil && probed {
		return nil, fmt.Errorf("mill -i --version: %w", err)
	}
	if version != "" {
		if err := checkSupported(version, where); err != nil {
			return nil, err
		}
		if name := filepath.Base(buildFile); !readsBuildFile(version, name) {
			return nil, fmt.Errorf("Mill %s does not read %s (%s); rename it to build.mill", version, name, where)
		}
	}
	runs := &session{nested: nestedIn(dir)}
	run := func(args ...string) (map[string]json.RawMessage, error) {
		stdout, stderr, err := runMill(ctx, dir, bin, log, runs, taskArgs(dir, launched, args...)...)
		if err != nil {
			failed = true
			return nil, fmt.Errorf("mill %s: %v\n%s", strings.Join(args, " "), err, stderr.Tail(30))
		}
		out := map[string]json.RawMessage{}
		if err := json.Unmarshal(stdout, &out); err != nil {
			return nil, fmt.Errorf("mill %s: unexpected output: %w", strings.Join(args, " "), err)
		}
		return out, nil
	}
	// show runs showNamed for the task paths, after lead (--meta-level 1),
	// once for each selector (showSelectors), and merges the values.
	show := func(lead []string, paths []string) (map[string]json.RawMessage, error) {
		values := map[string]json.RawMessage{}
		for _, selector := range showSelectors(paths, commasLost(launched)) {
			out, err := run(append(slices.Clip(lead), "showNamed", selector)...)
			if err != nil {
				return nil, err
			}
			maps.Copy(values, out)
		}
		return values, nil
	}

	// List every task first and ask only for the ones that exist: one missing
	// name in a selector (e.g. scalaVersion in a Java-only build) fails the
	// whole showNamed call.
	var warnings []string
	values, err := func() (map[string]json.RawMessage, error) {
		paths, err := resolveTasks(ctx, bin, dir, launched, log, runs)
		if err != nil {
			return nil, err
		}
		want := map[string]bool{"scalaVersion": true, "kotlinVersion": true, "repositories": true, "platformSuffix": true}
		for _, task := range depTasks {
			want[task] = true
		}
		var selected []string
		for _, path := range paths {
			// Root-module tasks have no module prefix ("mvnDeps").
			if want[taskName(path)] {
				selected = append(selected, path)
			}
		}
		return show(nil, selected)
	}()
	if err != nil {
		failed = true
	}
	if err != nil && ctx.Err() != nil {
		return nil, cancelled(ctx, err)
	}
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
		// The version of the Mill that runs: how the build's coursier sends
		// credentials and retries requests depends on it. The mill-dist row
		// keeps the pinned one.
		ToolVersion: version,
		Root:        dir,
		Warnings:    warnings,
	}
	p.Modules, p.Warnings = toModules(values, buildFile, p.Warnings)

	// Mill itself (mill-dist) and scalafmt: Mill resolves its own jars and
	// scalafmt from its default repositories alone, never from the
	// meta-build's.
	tool := model.Module{Name: toolModule, Repositories: []model.Repository{model.MavenCentral}}
	if millVersion != "" {
		tool.Dependencies = append(tool.Dependencies, model.Dependency{
			Group: "com.lihaoyi", Artifact: "mill-dist", Name: "mill", Version: millVersion,
			Kind: model.KindBuildDep, Source: &model.Source{File: versionFile},
		})
	}
	scalafmt, scalafmtWarning := extract.Scalafmt(dir)
	if scalafmt != nil {
		tool.Dependencies = append(tool.Dependencies, *scalafmt)
	}

	// Build plugins live in the meta-build (level 1), with the repositories
	// of its repositories task (the //| repositories: header).
	meta := model.Module{Name: metaModule, Repositories: []model.Repository{model.MavenCentral}}
	var metaRepos []string
	plugins := false
	metaValues, metaErr := show([]string{"--meta-level", "1"}, []string{depsTask, "repositories"})
	if metaErr != nil && ctx.Err() != nil {
		return nil, cancelled(ctx, metaErr)
	}
	if metaErr != nil && (launched == "" || strings.HasPrefix(launched, "1.0.")) {
		// Mill 1.0.x fails to show the tasks a build header sets: read it,
		// with $MILL_VERSION the version of the Mill that runs, as Mill
		// puts it in, without the -jvm or -native the launcher takes off
		// (mill script 1.4.1). When that version is not known, a pin of
		// 1.0.x stands for it (#44); a header that uses $MILL_VERSION is
		// not read otherwise, since a later pin does not say that a 1.0.x
		// runs, nor which.
		running := launched
		if running == "" && strings.HasPrefix(version, "1.0.") {
			running = version
		}
		running = strings.TrimSuffix(strings.TrimSuffix(running, "-native"), "-jvm")
		if header, ok := headerMetaBuild(dir, buildFile, running); ok {
			metaValues, metaErr = header, nil
		}
	}
	if metaErr == nil {
		// Mill 1.x plugins are published for platform mill1 and Scala 3.
		platform, scalaBin := "mill1", "3"
		var deps []millDep
		for _, k := range slices.Sorted(maps.Keys(metaValues)) {
			switch k[strings.LastIndex(k, ".")+1:] {
			case depsTask:
				ds, unread := readDeps(metaValues[k])
				if deps = append(deps, ds...); unread > 0 {
					p.Warnings = append(p.Warnings, unreadDeps("the Mill build plugins", unread))
				}
			case "repositories":
				var rs []string
				_ = json.Unmarshal(metaValues[k], &rs)
				metaRepos = append(metaRepos, rs...)
			}
		}
		for _, d := range deps {
			if d.unparsed != "" {
				meta.Dependencies = append(meta.Dependencies, model.Dependency{Artifact: d.unparsed, Kind: model.KindPlugin,
					UncheckedReason: "unparsed dependency " + d.unparsed})
				plugins = true
				continue
			}
			md := d.physical(scalaBin, scalaBin, platform)
			md.Kind = model.KindPlugin
			md.Scope = "build"
			md.Source = &model.Source{File: buildFile}
			meta.Dependencies = append(meta.Dependencies, md)
			plugins = true
		}
		var repos []model.Repository
		repos, p.Warnings = taskRepositories(metaRepos, p.Warnings)
		meta.Repositories = append(meta.Repositories, repos...)
	} else {
		p.Warnings = append(p.Warnings, "could not read Mill build plugins: "+firstLine(metaErr.Error()))
	}

	// The repositories each module resolves with, as Mill computes them
	// (repositoriesTask), and the credentials it sends to them. The
	// repositories task, read above, is the fallback; dependencies missing
	// from it are unchecked, since the module may resolve them elsewhere.
	var resolved map[string]resolvedModule
	// The meta-build's and Mill's own modules take names no module of the
	// build has (a build may have a module named mill), so that neither the
	// model nor the plugin's output joins them with one.
	taken := map[string]bool{}
	for _, m := range p.Modules {
		taken[m.Name] = true
	}
	metaName, toolName := freeName(metaModule, taken), freeName(toolModule, taken)
	if len(p.Modules) > 0 || plugins || len(tool.Dependencies) > 0 {
		// The credentials are asked for with jvmup export too, which keeps
		// none: they are masked in Mill's output.
		out, err := resolvedRepositories(ctx, dir, bin, launched, log, runs, metaErr == nil, metaRepos)
		reported = out != nil
		if err != nil {
			failed = true
		}
		if err != nil && ctx.Err() != nil {
			return nil, cancelled(ctx, err)
		}
		if err != nil {
			p.Warnings = append(p.Warnings, "could not read the repositories Mill resolves with, so each module's repositories task is used: "+redact.Text(firstLine(err.Error())))
			if files := repositoriesTaskOverrides(dir); len(files) > 0 {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s overrides repositoriesTask; repositories added there are not searched and their dependencies are unchecked when the other repositories do not have them; list them in repositories", strings.Join(files, ", ")))
			}
			for i := range p.Modules {
				p.Modules[i].RepositoriesIncomplete = reasonNotRead
			}
			meta.RepositoriesIncomplete = reasonNotRead
			tool.RepositoriesIncomplete = reasonNotRead
		} else {
			// The proxy settings coursier follows in Mill's JVM: whatever
			// set them (.mill-jvm-opts, the environment, the launcher) and
			// java.home, whose net.properties holds the JDK's defaults.
			props := proxyProperties(out.Properties)
			p.Warnings = append(p.Warnings, extract.OldJavaWarning("Mill", extract.JavaVersion(props["java.home"]))...)
			if props != nil && !opts.SkipBuildConfig {
				if p.Build == nil {
					p.Build = &model.BuildConfig{}
				}
				p.Build.ProxyProperties = props
			}
			for _, m := range out.Modules {
				taken[cmp.Or(m.Name, rootModule)] = true
			}
			metaName, toolName = freeName(metaModule, taken), freeName(toolModule, taken)
			modules := out.Modules
			if out.Meta != nil {
				m := *out.Meta
				m.Name = metaName
				modules = append(slices.Clip(modules), m)
			}
			if out.Defaults != nil {
				m := *out.Defaults
				m.Name = toolName
				modules = append(slices.Clip(modules), m)
			}
			var w []string
			resolved, w = resolvedModules(&pluginOutput{DefaultsError: out.DefaultsError, Modules: modules})
			p.Warnings = append(p.Warnings, w...)
			bomModuleOwners(p.Modules, out.Modules)
			// Modules the plugin did not list at all (failed ones have a
			// warning of their own) are named, since nothing else would be.
			reported := map[string]bool{}
			for _, m := range modules {
				reported[cmp.Or(m.Name, rootModule)] = true
			}
			var missed []string
			for i, m := range p.Modules {
				r, ok := resolved[m.Name]
				switch {
				case ok && r.exact:
					p.Modules[i].Repositories = r.repos
					p.Modules[i].RepositoriesIncomplete = r.incomplete()
				case ok:
					p.Modules[i].RepositoriesIncomplete = reasonInexact
				case reported[m.Name]:
					p.Modules[i].RepositoriesIncomplete = reasonFailed
				default:
					p.Modules[i].RepositoriesIncomplete = reasonNotReported
					missed = append(missed, m.Name)
				}
			}
			if len(missed) > 0 {
				p.Warnings = append(p.Warnings, "jvmup's Mill plugin did not report the repositories of modules "+strings.Join(missed, ", ")+", so their repositories task is used: repositories added in repositoriesTask are not searched")
			}
			if metaErr == nil {
				r, ok := resolved[metaName]
				files := metaBuildOverrides(dir)
				switch {
				case ok && r.exact && len(files) > 0:
					p.Warnings = append(p.Warnings, fmt.Sprintf("%s overrides repositoriesTask of the Mill meta-build, so its repositories task is used: repositories added there are not searched", strings.Join(files, ", ")))
					meta.RepositoriesIncomplete = reasonInexact
				case ok && r.exact:
					meta.Repositories = r.repos
					meta.RepositoriesIncomplete = r.incomplete()
				case ok:
					meta.RepositoriesIncomplete = reasonInexact
				case reported[metaName]:
					meta.RepositoriesIncomplete = reasonFailed
				default:
					meta.RepositoriesIncomplete = reasonNotReported
				}
			}
			switch r, ok := resolved[toolName]; {
			case ok && r.exact:
				tool.Repositories = r.repos
				tool.RepositoriesIncomplete = r.incomplete()
			case ok:
				tool.RepositoriesIncomplete = reasonInexact
			case reported[toolName]:
				tool.RepositoriesIncomplete = reasonFailed
			default:
				tool.RepositoriesIncomplete = reasonNotReported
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
		if raw, err := json.Marshal(metaRepos); err == nil && metaRepos != nil {
			entries = append(entries, repositoryCredentials(map[string]json.RawMessage{metaName + ".repositories": raw}, skip)...)
		}
		creds, w := agreeingCredentials(entries)
		extract.AddCredentials(p, creds...)
		p.Warnings = append(p.Warnings, w...)
	}
	meta.Name, tool.Name = metaName, toolName
	if len(meta.Dependencies) > 0 {
		p.Modules = append(p.Modules, meta)
	}
	if len(tool.Dependencies) > 0 {
		p.Modules = append(p.Modules, tool)
	}
	if scalafmtWarning != "" {
		p.Warnings = append(p.Warnings, scalafmtWarning)
	}
	return p, nil
}

// cancelled is the error of an export cancelled in the Mill run that
// failed with err: no fallback runs and nothing becomes a warning. It names
// the run (the first line of err) without Mill's output, which may hold a
// credential the plugin had not reported yet (redact.Secret).
func cancelled(ctx context.Context, err error) error {
	return fmt.Errorf("%s: %w", firstLine(err.Error()), ctx.Err())
}

// propertyKeys are the properties of Mill's JVM the plugin writes: the
// proxy settings (extract.ProxyKeys), and what coursier's proxy setup and
// the JDK's proxy authentication also read from them: where settings.xml
// is (cs.maven.home, maven.home), the proxy protocols coursier sets, and
// the schemes the JDK does not send to a proxy or answers first
// (extract.JDKAuthKeys); and coursier's retry settings
// (extract.CoursierRetryKeys).
var propertyKeys = slices.Concat(extract.ProxyKeys, []string{
	"cs.maven.home", "maven.home", "http.proxyProtocol", "https.proxyProtocol"}, extract.JDKAuthKeys, extract.CoursierRetryKeys)

// proxyProperties keeps the propertyKeys of the properties the plugin
// wrote; nil when it wrote none.
func proxyProperties(values map[string]string) model.JVMProperties {
	if values == nil {
		return nil
	}
	props := model.JVMProperties{}
	for k, v := range values {
		if slices.Contains(propertyKeys, k) {
			props[k] = v
		}
	}
	return props
}

// daemonFree are Mill 1.x's flags that run a command in its own process,
// without a daemon: --no-daemon and its aliases.
var daemonFree = []string{"--no-daemon", "-i", "--interactive", "--no-server"}

// noDaemon is the flag that makes the Mill version that runs in dir run a
// command without a daemon, so that jvmup leaves none behind; a daemon the
// user already runs is neither used nor stopped. It must be Mill's first
// argument: the
// launchers (./mill, mill.bat) keep only a first one in front of the -D
// they add, and Mill 1.0 reads it only there. Mill adds the build's
// mill-opts after it and stops when they hold another of these flags
// ("Only one of -i/--interactive, --no-daemon or --no-server may be
// given", Mill 1.0.6 and 1.4.1), so a flag of the build's own is reused.
// Each of them runs without a daemon alone, so one found in a place a
// given Mill does not read does no harm.
//
// When the version is not known (its probe failed and nothing pins it, or
// the probe of a --command or a mill on PATH failed, whatever the pin), the
// flag is -i, which Mill 1.x reads as --no-daemon and Mill 0.x as
// --no-server; Mill 0.x would read --no-daemon as a task and start its
// server to run it. A flag of the build's own is reused then only when
// Mill 0.x reads it too (-i, --interactive, --no-server): Mill 0.12.17
// puts its mill-opts in front of the command line and starts its server
// unless the first flag on the command line is one of those. Mill 1.x
// refuses -i next to a --no-daemon of mill-opts, and runMill runs it again
// with that flag (flagRefused), as it runs the export's later commands.
func noDaemon(dir, version string) string {
	opt := optsFlag(dir)
	switch {
	case version == "" && opt == "--no-daemon":
		return "-i"
	case opt != "":
		return opt
	case version == "":
		return "-i"
	}
	return daemonFree[0]
}

// optsFlag is the first flag of daemonFree in the build's mill-opts, or "".
func optsFlag(dir string) string {
	for _, opt := range millOpts(dir) {
		if opt = strings.TrimSpace(opt); slices.Contains(daemonFree, opt) {
			return opt
		}
	}
	return ""
}

// envBuild is the variable jvmup's Mill plugin and drop-in set for jvmup to
// the root of the build whose task runs it.
const envBuild = "JVMUP_MILL_BUILD"

// noBuildLock runs Mill without the lock on its output folder. Every Mill
// 1.x knows it (hidden in --help; checked with 1.0.0, 1.0.6 and 1.4.2).
const noBuildLock = "--no-build-lock"

// nestedIn reports whether a task of the build in dir runs jvmup
// (envBuild). That Mill holds the lock on the output folder until jvmup
// ends, so a Mill of jvmup's would wait for it for ever; its task is
// exclusive and only waits, so nothing else writes there meanwhile (#263).
// Any other run keeps the lock, which protects the build of the user's
// Mill commands, also one of another build that jvmup checks from a task.
func nestedIn(dir string) bool {
	root := os.Getenv(envBuild)
	if root == "" {
		return false
	}
	a, err := os.Stat(root)
	if err != nil {
		return false
	}
	b, err := os.Stat(dir)
	return err == nil && os.SameFile(a, b)
}

// hostOS is the system jvmup runs on; tests replace it.
var hostOS = runtime.GOOS

// taskArgs are the arguments of a Mill task run in dir with the Mill
// version that runs: noDaemon's flag, --ticker false, then args.
//
// On Windows the flag comes after --ticker false. mill.bat (1.0.0 to
// 1.4.1) keeps a first -i, --interactive, --no-server or --no-daemon in
// front of the -D it adds by reading the rest of its arguments again,
//
//	for /f "tokens=1*" %%a in ("%*") do (
//	  set "MILL_PARAMS=%%b"
//	)
//
// and in there cmd.exe turns each ',', ';' and '=' of the arguments, which
// jvmup quotes, into a space: the selector {a,b} reaches Mill as "{a b}".
// Mill 1.0.5 and later read the flag in any place. Mill 1.0.0 to 1.0.3
// refuse it there ("must be passed in as the first argument") and 1.0.4
// starts its daemon anyway (checked), so on Windows those versions run with
// their daemon. An unknown version gets the flag first, and its showNamed
// selectors hold no comma (commasLost).
func taskArgs(dir, version string, args ...string) []string {
	flag := noDaemon(dir, version)
	if hostOS != "windows" || version == "" {
		return append([]string{flag, "--ticker", "false"}, args...)
	}
	lead := []string{"--ticker", "false"}
	if v := strings.TrimSuffix(strings.TrimSuffix(version, "-native"), "-jvm"); jvmversion.Compare(v, "1.0.5") >= 0 {
		lead = append(lead, flag)
	}
	return append(lead, args...)
}

// commasLost reports whether mill.bat turns the commas of the arguments of
// a task run with the Mill version that runs into spaces: on Windows, when
// taskArgs puts the flag first, for a Mill of unknown version.
func commasLost(version string) bool {
	return hostOS == "windows" && version == ""
}

// maxSelector is the longest selector of exact paths. cmd.exe, which runs
// mill.bat, takes a command line of 8191 characters, Linux an argument of
// 128 KiB, and a large build has thousands of paths.
const maxSelector = 6000

// showSelectors are the selectors of the showNamed runs that show the task
// paths: one, {a,b} for more than one path, or, when the commas would be
// lost (commasLost), one for each task name, __.<name>, which selects every
// task of that name, the root module's too (Mill 1.0.0, 1.0.6 and 1.4.1),
// or the path itself when it is the only one of its name and holds none
// of the characters cmd.exe changes. A path of Mill 1.0.x names a cross
// module of two axes with a comma ("core[2.13,jvm].mvnDeps"), which splits
// the path in two inside {a,b} ("Parsing exception Position 1:3", Mill
// 1.0.0 and 1.0.6): there such a cross segment becomes [__], every value
// of the cross module, which selects the same tasks of each. A list longer
// than maxSelector becomes {__.<name>,__.<name>}.
// Space-separated selectors do not do: Mill 1.4.1 takes the second for an
// argument of the first and Mill 1.0 shows only the first, and of
// "showNamed a + showNamed b" Mill prints only the first's output.
func showSelectors(paths []string, commasLost bool) []string {
	switch {
	case len(paths) == 0:
		return nil
	case !commasLost && len(paths) == 1:
		return paths
	case !commasLost:
		var selected []string
		for _, path := range paths {
			if path = anyCross(path); !slices.Contains(selected, path) {
				selected = append(selected, path)
			}
		}
		if len(selected) == 1 {
			// Mill does not read a brace of one path.
			return selected
		}
		selector := "{" + strings.Join(selected, ",") + "}"
		if len(selector) > maxSelector {
			var names []string
			for _, path := range paths {
				if name := "__." + taskName(path); !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
			if len(names) == 1 {
				return names
			}
			selector = "{" + strings.Join(names, ",") + "}"
		}
		return []string{selector}
	}
	byName := map[string][]string{}
	var names []string
	for _, path := range paths {
		name := taskName(path)
		if byName[name] == nil {
			names = append(names, name)
		}
		byName[name] = append(byName[name], path)
	}
	var selectors []string
	for _, name := range names {
		if same := byName[name]; len(same) == 1 && !strings.ContainsAny(same[0], ",;=") {
			selectors = append(selectors, same[0])
		} else {
			selectors = append(selectors, "__."+name)
		}
	}
	return selectors
}

// anyCross is path with each cross segment that holds a comma, one of a
// cross module of more than one axis on Mill 1.0.x, replaced by [__]:
// "cr[__].test.mvnDeps" for "cr[a,x].test.mvnDeps".
func anyCross(path string) string {
	var b strings.Builder
	for {
		open := strings.IndexByte(path, '[')
		if open < 0 {
			break
		}
		end := strings.IndexByte(path[open:], ']')
		if end < 0 {
			break
		}
		end += open
		b.WriteString(path[:open])
		if strings.Contains(path[open:end], ",") {
			b.WriteString("[__]")
		} else {
			b.WriteString(path[open : end+1])
		}
		path = path[end+1:]
	}
	b.WriteString(path)
	return b.String()
}

// taskName is the last segment of a task path: "mvnDeps" of
// "core.test.mvnDeps".
func taskName(path string) string {
	return path[strings.LastIndex(path, ".")+1:]
}

// millOpts are the options of every place Mill's launcher reads mill-opts
// from (it takes the first that exists): .mill-opts and .config/mill-opts,
// one per line, and the mill-opts entry, a string or a list, of
// build.mill.yaml or a root build file's "//|" header.
func millOpts(dir string) []string { return launcherOptions(dir, "mill-opts") }

// launcherOptions are the options of every place Mill's launcher reads
// the options name (mill-opts, mill-jvm-opts) from: .<name> and
// .config/<name>, one per line, and the entry name of build.mill.yaml or a
// root build file's "//|" header.
func launcherOptions(dir, name string) []string {
	opts, _ := readLauncherOptions(dir, name)
	return opts
}

// readLauncherOptions is launcherOptions, with the files of those places
// that exist but could not be read, relative to dir with / (#159).
func readLauncherOptions(dir, name string) (opts, unread []string) {
	read := func(f string) ([]byte, bool) {
		path := filepath.Join(dir, filepath.FromSlash(f))
		data, err := readfile.Read(path)
		// Only a file that is there counts, as Mill's launcher asks
		// Files.exists first: a .config that is a file (ENOTDIR), or a
		// folder that cannot be searched (EACCES), hides it from Mill too
		// (#169).
		if err != nil {
			if _, serr := os.Stat(path); serr == nil {
				unread = append(unread, f)
			}
		}
		return data, err == nil
	}
	for _, f := range []string{"." + name, ".config/" + name} {
		if data, ok := read(f); ok {
			for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r", "\n"), "\n") {
				if t := strings.TrimSpace(line); !strings.HasPrefix(t, "#") {
					opts = append(opts, t)
				}
			}
		}
	}
	for _, f := range append([]string{"build.mill.yaml"}, buildFiles...) {
		data, ok := read(f)
		if !ok {
			continue
		}
		header := string(data)
		if f != "build.mill.yaml" {
			var lines []string
			for _, line := range strings.Split(strings.ReplaceAll(header, "\r\n", "\n"), "\n") {
				body, ok := strings.CutPrefix(line, "//|")
				if !ok {
					break
				}
				lines = append(lines, strings.TrimPrefix(body, " "))
			}
			header = strings.Join(lines, "\n")
		}
		root, err := yamlite.Parse([]byte(header))
		if err != nil || root == nil || root.Kind != yamlite.Map {
			continue
		}
		n := root.Get(name)
		items := []*yamlite.Node{n}
		if n != nil && n.Kind == yamlite.List {
			items = n.Items
		}
		for _, item := range items {
			if s, ok := item.Text(); ok {
				opts = append(opts, s)
			}
		}
	}
	return opts, unread
}

// resolveTasks lists every task path of the build (`mill resolve __`).
func resolveTasks(ctx context.Context, bin, dir, version string, log *heldLog, s *session) ([]string, error) {
	stdout, stderr, err := runMill(ctx, dir, bin, log, s, taskArgs(dir, version, "resolve", "__")...)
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
		scalaVersion  string
		kotlinVersion string
		platform      string // Scala.js/Native platform suffix without "_", e.g. sjs1
		repos         []model.Repository
		deps          map[string][]millDep // by task
	}
	mods := map[string]*acc{}
	get := func(name string) *acc {
		if mods[name] == nil {
			mods[name] = &acc{deps: map[string][]millDep{}}
		}
		return mods[name]
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		raw := values[key]
		mod, task := rootModule, key
		if i := strings.LastIndex(key, "."); i >= 0 {
			mod, task = key[:i], key[i+1:]
		}
		a := get(mod)
		switch task {
		case "scalaVersion":
			_ = json.Unmarshal(raw, &a.scalaVersion)
		case "kotlinVersion":
			_ = json.Unmarshal(raw, &a.kotlinVersion)
		case "platformSuffix":
			var suffix string
			if json.Unmarshal(raw, &suffix) == nil {
				a.platform = strings.TrimPrefix(suffix, "_")
			}
		case "repositories":
			var rs []string
			if json.Unmarshal(raw, &rs) == nil {
				a.repos, warnings = taskRepositories(rs, warnings)
			}
		default:
			if _, ok := scopeOf[task]; ok {
				deps, unread := readDeps(raw)
				if a.deps[task] = deps; unread > 0 {
					warnings = append(warnings, unreadDeps(key, unread))
				}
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
		// The rows without their source, to merge equal ones: the same
		// dependency with and without a classifier.
		seen := map[model.Dependency]bool{}
		add := func(d model.Dependency) {
			if !seen[d] {
				seen[d] = true
				d.Source = &model.Source{File: buildFile}
				m.Dependencies = append(m.Dependencies, d)
			}
		}
		boms := bomOwner(a.deps, a.scalaVersion, a.platform)
		// The versions of depManagement, which Mill takes before a BOM's.
		managed := map[managedKey]string{}
		for _, d := range a.deps[managementTask] {
			if md := d.physical(a.scalaVersion, scalaBin, a.platform); d.version != "" {
				managed[d.managedKey(md)] = d.version
			}
		}
		parent := mods[parentModule(n)]
		for _, task := range depTasks {
			for _, d := range a.deps[task] {
				if testModule && parent != nil && slices.Contains(inheritedTasks, task) && slices.Contains(parent.deps[task], d) &&
					(d.cross == "none" || a.scalaVersion == parent.scalaVersion) {
					continue
				}
				if d.unparsed != "" {
					add(model.Dependency{Artifact: d.unparsed, UncheckedReason: "unparsed dependency " + d.unparsed})
					continue
				}
				if task == managementTask && d.version == "" {
					continue // it only sets exclusions
				}
				md := d.physical(a.scalaVersion, scalaBin, a.platform)
				if task == mandatoryTask && (!mandatoryRow(d, a.kotlinVersion, a.deps[scalacTask]) ||
					slices.ContainsFunc(m.Dependencies, func(o model.Dependency) bool {
						return o.Group == md.Group && o.Artifact == md.Artifact && o.Version == md.Version
					})) {
					continue
				}
				md.Scope = scopeOf[task]
				if testModule && md.Scope == "compile" {
					md.Scope = "test"
				}
				if md.Scope == "import" {
					md.Kind = model.KindBOM
				}
				// Mill takes a missing version from the module's depManagement,
				// then from its BOMs, and without them cannot resolve it
				// (checked with 1.0.6 and 1.4.2). Annotation processors get the
				// BOMs only, compiler plugins neither (JavaModule, ScalaModule
				// and KotlinModule of both).
				if md.Version == "" {
					switch task {
					case depsTask, compileTask, runTask:
						if v := managed[d.managedKey(md)]; v != "" {
							md.Version, md.ManagedBy = v, "dependencyManagement"
						} else {
							md.ManagedBy = boms
						}
					case processorsTask, kspTask:
						md.ManagedBy = boms
					}
				}
				if (d.cross == "binary" || d.cross == "full") && a.scalaVersion == "" {
					md.UncheckedReason = "Scala cross-versioned dependency in a module without scalaVersion"
				}
				add(md)
			}
		}
		// A test module inherits its parent's Scala library; report it only
		// when the test module's scalaVersion differs.
		inherited := testModule && parent != nil && parent.scalaVersion == a.scalaVersion
		if lib, ok := scalaLibrary(a.scalaVersion, m.Dependencies); ok && !inherited {
			lib.Scope = "compile"
			if testModule {
				lib.Scope = "test"
			}
			lib.Source = &model.Source{File: buildFile}
			m.Dependencies = append([]model.Dependency{lib}, m.Dependencies...)
		}
		// So for the Kotlin library, which Mill adds in kotlinVersion. A
		// Kotlin Multiplatform module has a kotlinVersion but resolves
		// nothing: its platforms, which take it over, have the row.
		_, resolves := a.deps[depsTask]
		inherited = testModule && parent != nil && parent.kotlinVersion == a.kotlinVersion
		if a.kotlinVersion != "" && resolves && !inherited && !slices.ContainsFunc(m.Dependencies, func(d model.Dependency) bool {
			return d.Group == "org.jetbrains.kotlin" && d.Artifact == "kotlin-stdlib" && d.Version == a.kotlinVersion
		}) {
			lib := model.Dependency{Group: "org.jetbrains.kotlin", Artifact: "kotlin-stdlib", Version: a.kotlinVersion, Kind: model.KindScala,
				Scope: "compile", Source: &model.Source{File: buildFile}}
			if testModule {
				lib.Scope = "test"
			}
			m.Dependencies = append([]model.Dependency{lib}, m.Dependencies...)
		}
		if len(m.Dependencies) > 0 {
			out = append(out, m)
		}
	}
	return out, warnings
}

// mandatoryRow reports whether the entry d of a module's mandatoryMvnDeps
// has a row: only when the build sets its version and no other row shows
// it (checked with the source of Mill 1.0.6 and 1.4.2). kotlinVersion is the
// module's, scalacPlugins its compiler plugins.
func mandatoryRow(d millDep, kotlinVersion string, scalacPlugins []millDep) bool {
	if d.unparsed != "" {
		return true
	}
	if d.version == "" {
		return false // managed by a BOM, such as junit-platform-launcher
	}
	switch d.group {
	case "org.scala-lang":
		return d.name != "scala-library" && d.name != "scala3-library" // scalaVersion
	case "org.jetbrains.kotlin":
		return d.version != kotlinVersion
	case "org.scala-native":
		return false // scalaNativeVersion: the compiler plugin's row
	case "org.scala-js":
		// scalaJSVersion: the compiler plugin's row, which Scala 3 has not.
		return d.name == "scalajs-library" &&
			!slices.ContainsFunc(scalacPlugins, func(p millDep) bool { return p.group == d.group && p.name == "scalajs-compiler" })
	case "com.github.sbt":
		return d.name != "junit-interface" // Mill's own version, as the next two
	case "com.github.sbt.junit":
		return d.name != "jupiter-interface"
	case "com.lihaoyi":
		return d.name != "mill-contrib-testng"
	}
	return true
}

// bomOwner is the owner (model.Dependency.ManagedBy) of a version that a
// module with the dependency lists deps leaves out: its BOMs, any of which
// may set it, or "" when it has none.
func bomOwner(deps map[string][]millDep, scalaVersion, platform string) string {
	var boms []string
	for _, task := range []string{bomTask, frameworkBOMTask} {
		for _, d := range deps[task] {
			md := d.physical(scalaVersion, scalaBinary(scalaVersion), platform)
			if name := md.Group + ":" + md.Artifact; d.unparsed == "" && !slices.Contains(boms, name) {
				boms = append(boms, name)
			}
		}
	}
	if len(boms) == 0 {
		return ""
	}
	return "bom " + strings.Join(boms, " or ")
}

// bomModuleOwners adds the BOM modules a module names in bomModuleDeps, as
// jvmup's plugin reported them, to the owners of the versions it leaves
// out: "bom module <name>". The BOM module's own rows are what to update.
// Annotation processors and compiler plugins do not get those versions.
func bomModuleOwners(modules []model.Module, reported []pluginModule) {
	names := map[string][]string{}
	for _, r := range reported {
		for _, bom := range r.BOMModules {
			names[cmp.Or(r.Name, rootModule)] = append(names[cmp.Or(r.Name, rootModule)], "module "+cmp.Or(bom, rootModule))
		}
	}
	for _, m := range modules {
		boms := strings.Join(names[m.Name], " or ")
		for i := range m.Dependencies {
			d := &m.Dependencies[i]
			if boms == "" || d.Version != "" || d.UncheckedReason != "" || !slices.Contains([]string{"compile", "provided", "runtime", "test"}, d.Scope) {
				continue
			}
			if d.ManagedBy == "" {
				d.ManagedBy = "bom " + boms
			} else {
				d.ManagedBy += " or " + boms
			}
		}
	}
}

// taskRepositories maps the URLs of a repositories task to the model.
// Userinfo is dropped: credentials come from JVMUP_REPO_* or coursier,
// never from the model.
func taskRepositories(rs []string, warnings []string) ([]model.Repository, []string) {
	var repos []model.Repository
	for _, r := range rs {
		u, err := redact.Repository(r)
		switch {
		case redact.Refused(err):
			warnings = append(warnings, err.Error())
		case err == nil && u.Host != "":
			repos = append(repos, model.Repository{ID: extract.HostID(u), URL: redact.RepositoryURL(r, u)})
		default:
			repos = append(repos, model.Repository{ID: repoID(r), URL: redact.URL(r)})
		}
	}
	return repos, warnings
}

// Why a module's repositories may be incomplete
// (model.Module.RepositoriesIncomplete), when its repositories task stands
// in for the repositories Mill resolves with.
const (
	reasonNotRead     = "jvmup could not read the repositories Mill resolves with (repositoriesTask)"
	reasonFailed      = "jvmup could not evaluate the module's repositoriesTask"
	reasonInexact     = "jvmup could not read exactly the repositories the module resolves with (repositoriesTask)"
	reasonNotReported = "jvmup's Mill plugin did not report the module's repositories"
)

// metaModule names the meta-build's module in the model.
const metaModule = "mill-build"

// toolModule names the model's module for Mill itself (mill-dist) and
// scalafmt, which resolve from Mill's default repositories.
const toolModule = "mill"

// freeName is name, or "(name)" when a module of the build has that name
// (as Mill allows with _root_ imports: object mill extends JavaModule).
func freeName(name string, taken map[string]bool) string {
	if taken[name] {
		return "(" + name + ")"
	}
	return name
}

// metaBuildOverrides lists the files under mill-build/ that define
// repositoriesTask, which may change the meta-build's repositories.
func metaBuildOverrides(dir string) []string {
	var files []string
	for _, f := range repositoriesTaskOverrides(dir) {
		if strings.HasPrefix(f, "mill-build/") {
			files = append(files, f)
		}
	}
	return files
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
			// Coursier keeps them in an Authentication that no redirect
			// passes on.
			out = append(out, repoCredential{id: extract.HostID(u), cred: &model.Credential{
				RepositoryID: extract.HostID(u), Host: strings.ToLower(u.Host), Username: user, Password: password,
				CoursierRedirects: true,
				Source:            "the repository URL in the repositories of Mill module " + module}})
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
			warnings = append(warnings, "the Mill repositories on "+c.RepositoryID+" do not all carry the same credentials, so none are used; set "+extract.EnvPrefix(c.RepositoryID)+"USERNAME and _PASSWORD")
			return true
		}
		return false
	})
	return creds, warnings
}

// sameSecrets reports whether two credentials send the same thing, at the
// same time and to the same places.
func sameSecrets(a, b model.Credential) bool {
	return a.Username == b.Username && a.Password == b.Password && maps.Equal(a.Headers, b.Headers) &&
		a.Realm == b.Realm && a.Optional == b.Optional &&
		a.CoursierRedirects == b.CoursierRedirects && a.PassOnRedirect == b.PassOnRedirect && a.HTTPSOnly == b.HTTPSOnly
}

// urlCredentials returns the user and password of an http(s) repository
// URL as coursier reads them (buildfiles.RawUserinfo): Mill sends them as
// written, percent escapes kept (observed with Mill 1.4.1).
func urlCredentials(raw string) (user, password string, u *url.URL, ok bool) {
	return buildfiles.RawUserinfo(raw)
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
		if b, err := readfile.Read(path); err == nil && overridesRepositoriesTask.Match(b) {
			files = append(files, rel)
		}
		return nil
	})
	return files
}

var overridesRepositoriesTask = regexp.MustCompile(`\bdef\s+repositoriesTask\b`)

// readDeps reads the list a dependency task prints, each element by its own
// shape: the string of the dependency (parseDep), or an object for one that
// has none, such as with .optional(), .withConfiguration(...) or
// .withDottyCompat(...), and on Mill 1.0 .forceVersion() (Dep.unparse; the
// same form in Mill 1.0.0, 1.0.6 and 1.4.2). unread counts the elements of
// another form, or the value itself when it is no list.
func readDeps(raw json.RawMessage) (deps []millDep, unread int) {
	var elements []json.RawMessage
	if json.Unmarshal(raw, &elements) != nil {
		return nil, 1
	}
	for _, e := range elements {
		var s string
		if json.Unmarshal(e, &s) == nil && s != "" {
			d, ok := parseDep(s)
			if !ok {
				d = millDep{unparsed: s}
			}
			deps = append(deps, d)
			continue
		}
		type value struct {
			Value string `json:"value"`
		}
		var o struct {
			Dep struct {
				Module struct {
					Organization value `json:"organization"`
					Name         value `json:"name"`
				} `json:"module"`
				Version     *string `json:"versionConstraint"`
				Publication struct {
					Type       value `json:"type"`
					Classifier value `json:"classifier"`
				} `json:"publication"`
			} `json:"dep"`
			Cross struct {
				Type       string `json:"$type"`
				Value      string `json:"value"`
				Platformed bool   `json:"platformed"`
			} `json:"cross"`
		}
		d := millDep{}
		if json.Unmarshal(e, &o) == nil && o.Dep.Version != nil {
			d = millDep{group: o.Dep.Module.Organization.Value, name: o.Dep.Module.Name.Value, version: *o.Dep.Version, platform: o.Cross.Platformed,
				classifier: o.Dep.Publication.Classifier.Value, typ: o.Dep.Publication.Type.Value}
			switch o.Cross.Type {
			case "Binary":
				d.cross = "binary"
			case "Full":
				d.cross = "full"
			case "Constant":
				d.cross = "none"
				if d.suffix = o.Cross.Value; d.suffix != "" {
					d.cross = "constant"
				}
			}
		}
		if d.group == "" || d.name == "" || d.cross == "" {
			unread++
			continue
		}
		deps = append(deps, d)
	}
	return deps, unread
}

// unreadDeps warns of the elements of a task's list that readDeps could not
// read.
func unreadDeps(task string, unread int) string {
	return fmt.Sprintf("could not read %d %s of %s: Mill printed a form jvmup does not know", unread, plural(unread, "dependency", "dependencies"), task)
}

// millDep is a Mill dependency, read from a string such as
// "org::name:1.0", "org:::name:1.0", "org::name::1.0", "org:name:" (no
// version) or "org:name:1.0;classifier=x", or from an object (readDeps).
type millDep struct {
	group, name, version string
	cross                string // none | binary | full | constant
	suffix               string // of cross constant: "_2.13"
	platform             bool   // "::" before the version
	classifier, typ      string
	unparsed             string // the string parseDep could not read
}

// managedKey is what depManagement manages a version by.
type managedKey struct{ group, artifact, typ, classifier string }

func (d millDep) managedKey(md model.Dependency) managedKey {
	return managedKey{md.Group, md.Artifact, cmp.Or(d.typ, "jar"), d.classifier}
}

func parseDep(s string) (millDep, bool) {
	s, attributes, _ := strings.Cut(strings.TrimSpace(s), ";")
	parts := strings.Split(s, ":")
	if len(parts) < 2 || parts[0] == "" {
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
	// No version: "org:name", which Mill prints as "org:name:".
	if i < len(parts)-1 && parts[i] == "" {
		d.platform = true
		i++
	}
	if i < len(parts) {
		d.version = parts[i]
	}
	for _, a := range strings.Split(attributes, ";") {
		switch k, v, _ := strings.Cut(a, "="); k {
		case "classifier":
			d.classifier = v
		case "type":
			d.typ = v
		}
	}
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
	case "constant":
		artifact += d.suffix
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
//
// A plain --version starts a daemon (Mill 1.x) or server (Mill 0.11 and
// 0.12) that outlives jvmup. -i, which must come first, runs without one in
// every version: Mill 0.x reads it as --no-server, Mill 1.x as --no-daemon.
// --no-daemon itself is unknown to Mill 0.x, which would then start its
// server to run it as a task, and the probe is how Mill 0.x is refused.
func probeMillVersion(ctx context.Context, bin, dir string) string {
	cmd := extract.Command(ctx, dir, bin, "-i", "--version")
	var out bytes.Buffer
	cmd.Stdout = &out
	// A launcher's child may still keep stdout open.
	if err := run(ctx, cmd); err != nil {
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
		if b, err := readfile.Read(path); err == nil {
			first, _, _ := strings.Cut(strings.ReplaceAll(string(b), "\r", "\n"), "\n")
			if v := strings.TrimSpace(first); v != "" {
				return v, path
			}
			return "", ""
		}
	}
	if path := filepath.Join(dir, "build.mill.yaml"); exists(path) {
		if b, err := readfile.Read(path); err == nil {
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
		data, err := readfile.Read(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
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

// headerMetaBuild reads the meta-build's mvnDeps and repositories from the
// "//|" header of the build file, as the showNamed output would give them,
// with $VAR and ${VAR} put in as Mill 1.0.x does (interpolate): its own
// PWD, PWD_URI, MILL_VERSION and MILL_BIN_PLATFORM over the environment,
// without WORKSPACE (mill.exec.GroupExecution, Mill 1.0.0 to 1.0.6). ok is
// false when the header sets neither or cannot be read (Mill fails on it
// too), when a value names MILL_VERSION and millVersion is "" (unknown),
// or when a mill-build/ folder may set them as well.
func headerMetaBuild(dir, buildFile, millVersion string) (map[string]json.RawMessage, bool) {
	if buildFile == "" || exists(filepath.Join(dir, "mill-build")) {
		return nil, false
	}
	data, err := readfile.Read(buildFile)
	if err != nil {
		return nil, false
	}
	var header []string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		body, ok := strings.CutPrefix(line, "//|")
		if !ok {
			break
		}
		header = append(header, strings.TrimPrefix(body, " "))
	}
	root, err := yamlite.Parse([]byte(strings.Join(header, "\n")))
	if err != nil || root != nil && root.Kind != yamlite.Map && !root.Null() {
		return nil, false
	}
	abs, _ := filepath.Abs(dir)
	vars := map[string]string{"PWD": abs, "PWD_URI": fileURL(abs, runtime.GOOS) + "/", "MILL_BIN_PLATFORM": "1"}
	if millVersion != "" {
		vars["MILL_VERSION"] = millVersion
	}
	out := map[string]json.RawMessage{}
	set := false
	for _, key := range []string{depsTask, "repositories"} {
		n := root.Get(key)
		set = set || n != nil
		var values []string
		switch {
		case n == nil || n.Null():
		case n.Kind == yamlite.List:
			for _, item := range n.Items {
				v, ok := item.Text()
				if ok {
					v, ok = interpolate(v, vars, "MILL_VERSION")
				}
				if !ok {
					return nil, false
				}
				values = append(values, v)
			}
		default:
			return nil, false
		}
		raw, _ := json.Marshal(values)
		out[key] = raw
	}
	return out, set
}

// envVar is a variable Mill puts into a build header value: $NAME or
// ${NAME}, and $$ or ${$} for a $ (mill.constants.Util.interpolateEnvVars).
var envVar = regexp.MustCompile(`\$\{(\$|[A-Z_][A-Z0-9_]*)\}|\$(\$|[A-Z_][A-Z0-9_]*)`)

// interpolate puts the environment, with Mill's own variables vars over
// it, into a header value as Mill does (mill.constants.Util.
// interpolateEnvVars): each value goes in through Java's
// Matcher.appendReplacement, which takes \x for x and $1 for a group of
// the match (javaReplacement). ok is false when a variable is not set, or
// a value is one appendReplacement rejects, which fail Mill too, and when
// s names one of unknown that vars does not hold: Mill sets it, to a
// value jvmup does not know.
func interpolate(s string, vars map[string]string, unknown ...string) (string, bool) {
	var b strings.Builder
	last := 0
	for _, loc := range envVar.FindAllStringSubmatchIndex(s, -1) {
		groups := make([]string, 3)
		for g := range groups {
			if loc[2*g] >= 0 {
				groups[g] = s[loc[2*g]:loc[2*g+1]]
			}
		}
		b.WriteString(s[last:loc[0]])
		last = loc[1]
		name := cmp.Or(groups[1], groups[2])
		if name == "$" {
			b.WriteString("$")
			continue
		}
		v, set := vars[name]
		if !set {
			if slices.Contains(unknown, name) {
				return "", false
			}
			if v, set = os.LookupEnv(name); !set {
				return "", false
			}
		}
		r, ok := javaReplacement(v, groups)
		if !ok {
			return "", false
		}
		b.WriteString(r)
	}
	b.WriteString(s[last:])
	return b.String(), true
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
