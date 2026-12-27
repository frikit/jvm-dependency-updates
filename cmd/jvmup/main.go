// Command jvmup reports available dependency and plugin updates for JVM
// builds: sbt, Mill, Maven and Gradle (by running the tool), and Bazel,
// Pants, Please, Buck2, Amper, Bleep, JeKa, bld, Leiningen, Clojure CLI, Ant,
// scala-cli and scripts (by reading their files).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/amper"
	"github.com/frikit/jvm-dependency-updates/internal/extract/ant"
	"github.com/frikit/jvm-dependency-updates/internal/extract/bazel"
	"github.com/frikit/jvm-dependency-updates/internal/extract/bld"
	"github.com/frikit/jvm-dependency-updates/internal/extract/bleep"
	"github.com/frikit/jvm-dependency-updates/internal/extract/buck2"
	"github.com/frikit/jvm-dependency-updates/internal/extract/clojure"
	"github.com/frikit/jvm-dependency-updates/internal/extract/gradle"
	"github.com/frikit/jvm-dependency-updates/internal/extract/jeka"
	"github.com/frikit/jvm-dependency-updates/internal/extract/leiningen"
	"github.com/frikit/jvm-dependency-updates/internal/extract/maven"
	"github.com/frikit/jvm-dependency-updates/internal/extract/mill"
	"github.com/frikit/jvm-dependency-updates/internal/extract/pants"
	"github.com/frikit/jvm-dependency-updates/internal/extract/please"
	"github.com/frikit/jvm-dependency-updates/internal/extract/sbt"
	"github.com/frikit/jvm-dependency-updates/internal/extract/scalacli"
	"github.com/frikit/jvm-dependency-updates/internal/extract/scripts"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/report"
)

// version is set by the release build (-X main.version=...). Builds from
// `go install module@vX.Y.Z` take it from the module version instead.
var version = "dev"

func versionString() string {
	if version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return version
}

// Detection order matters when a directory holds several build files.
var extractors = []extract.Extractor{
	sbt.Extractor{},
	mill.Extractor{},
	gradle.Extractor{},
	maven.Extractor{},
	bazel.Extractor{},
	pants.Extractor{},
	please.Extractor{},
	buck2.Extractor{},
	amper.Extractor{},
	bleep.Extractor{},
	jeka.Extractor{},
	bld.Extractor{},
	leiningen.Extractor{},
	clojure.Extractor{},
	ant.Extractor{},
	scalacli.Extractor{},
	scripts.Extractor{},
}

// buildFiles names, for every extractor in detection order, the files that
// select it. Help text and the "no build found" error are made from it.
var buildFiles = []struct{ tool, files string }{
	{"sbt", "build.sbt, project/build.properties"},
	{"mill", "build.mill, build.mill.scala, build.sc"},
	{"gradle", "settings.gradle(.kts), build.gradle(.kts)"},
	{"maven", "pom.xml"},
	{"bazel", "MODULE.bazel, WORKSPACE(.bazel)"},
	{"pants", "pants.toml"},
	{"please", ".plzconfig"},
	{"buck2", ".buckconfig"},
	{"amper", "module.yaml, or project.yaml listing modules"},
	{"bleep", "bleep.yaml"},
	{"jeka", "jeka.properties, jeka.project.deps"},
	{"bld", "lib/bld/bld-wrapper.properties, or bld with src/bld/java"},
	{"leiningen", "project.clj"},
	{"clojure", "deps.edn"},
	{"ant", "ivy.xml, build.xml with dependencies"},
	{"scala-cli", "project.scala, or sources with //> using directives"},
	{"scripts", "JBang //DEPS, Kotlin @file:DependsOn or Groovy @Grab in scripts"},
}

func buildFilesOf(tool string) string {
	for _, b := range buildFiles {
		if b.tool == tool {
			return b.files
		}
	}
	return "its build files"
}

func toolNames() string {
	names := make([]string, len(buildFiles))
	for i, b := range buildFiles {
		names[i] = b.tool
	}
	return strings.Join(names, ", ")
}

func buildFileList(indent string) string {
	var b strings.Builder
	for _, f := range buildFiles {
		fmt.Fprintf(&b, "%s%-10s %s\n", indent, f.tool, f.files)
	}
	return b.String()
}

const usage = `jvmup reports available dependency and plugin updates for JVM builds.

Usage:
  jvmup [check] [flags] [dir]     export the build in dir (default .) and check it
  jvmup export [flags] [dir]      print the exported dependency model as JSON
  jvmup check --model FILE        check a model written by any adapter (- for stdin)
  jvmup version
  jvmup help

Supported builds (detected in this order; --tool picks one):
%s
sbt, Mill, Maven and Gradle are exported by running the tool (or its wrapper);
the others are read from their files without running anything.

Exit codes: 0 ok, 1 updates found (with --fail-on-updates),
            2 error (bad flags, unreadable build, failed export),
            3 incomplete check (with --strict). 2 wins over 3, 3 over 1.

Flags:
`

type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// durationFlag is a flag.DurationVar whose error says that the unit is
// missing (--timeout 5).
type durationFlag time.Duration

func (d *durationFlag) String() string { return time.Duration(*d).String() }
func (d *durationFlag) Set(v string) error {
	t, err := time.ParseDuration(v)
	if err == nil {
		*d = durationFlag(t)
		return nil
	}
	if _, err := time.ParseDuration(v + "s"); err == nil {
		return fmt.Errorf("a duration needs a unit, e.g. %ss", v)
	}
	return errors.New("not a duration such as 5s or 1m")
}

type config struct {
	tool, command, modelFile, format string
	failOnUpdates, strict, pre       bool
	showCurrent, verbose, noColor    bool
	export                           bool // jvmup export: nothing is looked up
	progress                         bool // stderr is a terminal
	include, exclude                 listFlag
	concurrency                      int
	timeout                          time.Duration
	// warned are the warnings the exporter already printed with -v
	// (extract.Options.Warned).
	warned map[string]bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// checkOnly are the flags that only change how a build is checked and
// reported; jvmup export rejects them rather than ignore them.
var checkOnly = []string{"format", "include", "exclude", "fail-on-updates", "strict", "show-current",
	"pre-release", "concurrency", "timeout", "no-color"}

func run(args []string, stdout, stderr io.Writer) int {
	sub := "check"
	if len(args) > 0 {
		switch args[0] {
		case "check", "export":
			sub, args = args[0], args[1:]
		case "version", "--version":
			fmt.Fprintln(stdout, "jvmup", versionString())
			return 0
		case "help":
			args = []string{"-help"}
		}
	}
	var c config
	fs := flag.NewFlagSet("jvmup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	// Usage is printed below: on stdout when asked for, on stderr after an error.
	fs.Usage = func() {}
	printUsage := func(w io.Writer) {
		fmt.Fprintf(w, usage, buildFileList("  "))
		fs.SetOutput(w)
		fs.PrintDefaults()
		fs.SetOutput(stderr)
	}
	fs.StringVar(&c.tool, "tool", "", "build tool to use: "+toolNames()+" (default: detect)")
	fs.StringVar(&c.command, "command", "", "build tool executable to run (default: project wrapper, then PATH)")
	fs.StringVar(&c.modelFile, "model", "", "check this model JSON instead of exporting a build (- for stdin)")
	fs.StringVar(&c.format, "format", "text", "output format: text, json or markdown")
	fs.BoolVar(&c.failOnUpdates, "fail-on-updates", false, "exit 1 when updates are available")
	fs.BoolVar(&c.strict, "strict", false, "exit 3 when any dependency is unchecked or missing, or a repository failed")
	fs.BoolVar(&c.pre, "pre-release", false, "also offer pre-releases for stable versions")
	fs.BoolVar(&c.showCurrent, "show-current", false, "also list up-to-date and managed dependencies in text and markdown (JSON always lists them)")
	fs.BoolVar(&c.verbose, "v", false, "show the build tool's output on stderr")
	fs.BoolVar(&c.noColor, "no-color", false, "disable colours")
	fs.Var(&c.include, "include", "only check group:artifact patterns, e.g. 'org.typelevel:*' (repeatable)")
	fs.Var(&c.exclude, "exclude", "skip group:artifact patterns (repeatable)")
	fs.IntVar(&c.concurrency, "concurrency", 16, "parallel repository requests")
	c.timeout = 20 * time.Second
	fs.Var((*durationFlag)(&c.timeout), "timeout", "timeout per repository request, a `duration` with its unit such as 5s or 1m")
	// Allow flags after the directory: jvmup . --format json
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				printUsage(stdout)
				return 0
			}
			// The usage text would push the error off the screen.
			fmt.Fprintln(stderr, "run jvmup --help for the usage")
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	dir := "."
	if len(positional) > 1 {
		fmt.Fprintln(stderr, "jvmup: expected at most one directory")
		return 2
	}
	if len(positional) == 1 {
		dir = positional[0]
	}
	if c.modelFile != "" && (len(positional) > 0 || c.tool != "") {
		fmt.Fprintln(stderr, "jvmup: --model takes neither a directory nor --tool: the model holds the build and names its tool")
		return 2
	}
	c.export = sub == "export"
	if sub == "export" {
		var rejected []string
		fs.Visit(func(f *flag.Flag) {
			if slices.Contains(checkOnly, f.Name) {
				rejected = append(rejected, "--"+f.Name)
			}
		})
		if len(rejected) > 0 {
			fmt.Fprintf(stderr, "jvmup: export does not take %s: it prints the model as JSON; use jvmup check (or jvmup check --model FILE) with these flags\n", strings.Join(rejected, ", "))
			return 2
		}
	}
	// Bad flag values fail before the build is exported or anything is
	// looked up.
	if err := validate(&c); err != nil {
		fmt.Fprintln(stderr, "jvmup:", err)
		return 2
	}

	// From here on, no output holds a secret jvmup knows the value of
	// (redact.Secret): not the messages on stderr, nor the report or the
	// model on stdout.
	redact.ForgetSecrets()
	c.progress = isTerminal(stderr)
	errOut := redact.NewValueWriter(stderr)
	defer errOut.Close()
	stderr = errOut

	var p *model.Project
	var err error
	tool := c.tool
	if c.modelFile != "" {
		if p, err = readModel(c.modelFile); err == nil {
			metadata.RegisterSecrets(metadata.Options{Tool: p.Tool, ToolVersion: p.ToolVersion, ProjectDir: p.Root, Build: secretsBuild(p.Tool, c.command)})
		}
	} else {
		p, tool, err = exportBuild(dir, &c, stderr)
	}
	// The build tool failed, but the exporter read part of the build another
	// way: that part is exported or checked, and the model keeps the error,
	// so jvmup export prints it and a later check --model fails as this one.
	var partial *extract.PartialError
	if errors.As(err, &partial) {
		p = partial.Project
		p.Errors = append(p.Errors, redact.Text(err.Error()))
		err = nil
	}
	if err != nil {
		// The build tool's output may quote a repository URL with its
		// userinfo.
		fmt.Fprintln(stderr, "jvmup:", report.Message(redact.Text(err.Error())))
		// A JSON report is printed for every check that got this far, so a
		// caller parses each run the same way; the exit code says it failed.
		if sub == "check" && c.format == "json" {
			writeFailure(stdout, tool, dir, c.modelFile, err)
		}
		return 2
	}
	// What the build tool refuses to read is refused for a model --model
	// reads too, before its user information moves.
	clojure.RefuseHTTP(p)
	// The model never carries URL user information: it moves to the
	// build's credentials, for the lookups, whether an exporter wrote the
	// model or --model read it.
	extract.MoveUserinfo(p)
	if p.Modules == nil {
		// A build with nothing to report: null is no list of modules, and
		// readModel refuses it.
		p.Modules = []model.Module{}
	}
	// A Maven model read with --model has no Maven run behind it: the
	// global settings come from the installation --command names, and
	// net.properties from JAVA_HOME, as for a Maven that cannot start.
	if c.modelFile != "" && p.Tool == "maven" && p.Build == nil {
		p.Build = maven.StaticBuildConfig(p.Root, c.command)
	}
	// A partial model is reported with its errors, and the run still exits
	// 2, so a script never takes it for a full check. Text and markdown
	// reports print the errors and warnings themselves; JSON keeps them in
	// the report, so people see them on stderr, as with export.
	partialModel := len(p.Errors) > 0
	if sub == "export" || c.format == "json" {
		for _, e := range p.Errors {
			fmt.Fprintln(stderr, "jvmup:", report.Message(e))
		}
		for _, w := range p.Warnings {
			if !c.warned[w] {
				fmt.Fprintln(stderr, "jvmup: warning:", report.Visible(w))
			}
		}
	}
	if sub == "export" {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetIndent("", "  ")
		err := enc.Encode(report.MarkExport(p))
		if err == nil {
			_, err = io.WriteString(stdout, redact.Shown(string(redact.JSON(b.Bytes()))))
		}
		if err != nil || partialModel {
			return 2
		}
		return 0
	}

	client := metadata.NewClient(lookupOptions(p, c.concurrency, c.timeout))
	// A saved model's repository whose URL lost its credential parameters
	// makes what it lacks unchecked, unless the lookups have other
	// credentials for it (JVMUP_REPO_<ID>_* and the like).
	extract.QueryReasons(p, client.SendsCredentials)
	exported := len(p.Warnings)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	r := check.Run(ctx, p, check.Options{
		Concurrency:     c.concurrency,
		AllowPreRelease: c.pre,
		Include:         c.include,
		Exclude:         c.exclude,
		MetadataClient:  client,
	})
	stopped := ctx.Err()
	stop()
	if stopped != nil {
		// Every lookup that had not ended failed: that is no report.
		err := errors.New("the check was stopped before every lookup had ended; nothing is reported")
		fmt.Fprintln(stderr, "jvmup:", err)
		if c.format == "json" {
			writeFailure(stdout, p.Tool, dir, c.modelFile, err)
		}
		return 2
	}
	r.Errors = append(slices.Clone(p.Errors), r.Errors...)
	if c.format == "json" {
		for _, w := range p.Warnings[exported:] {
			fmt.Fprintln(stderr, "jvmup: warning:", report.Visible(w))
		}
	}
	color := !c.noColor && os.Getenv("NO_COLOR") == "" && isTerminal(stdout)
	if err := writeReport(stdout, r, c.format, report.Options{ShowCurrent: c.showCurrent, Color: color}); err != nil || partialModel {
		if err != nil {
			fmt.Fprintln(stderr, "jvmup:", err)
		}
		return 2
	}
	// Text, markdown and JSON reports carry r.Errors themselves.
	// Precedence: 2 (error, above) over 3 (incomplete) over 1 (updates).
	switch {
	case c.strict && (r.Unchecked() > 0 || r.Missing() > 0 || len(r.Errors) > 0):
		return 3
	case c.failOnUpdates && r.Outdated() > 0:
		return 1
	}
	return 0
}

// validate checks the flag values that need no build: the report format and
// the coordinate patterns.
func validate(c *config) error {
	if err := report.CheckFormat(c.format); err != nil {
		return err
	}
	for _, f := range []struct {
		name     string
		patterns []string
	}{{"--include", c.include}, {"--exclude", c.exclude}} {
		for _, p := range f.patterns {
			if err := check.CheckPattern(p); err != nil {
				return fmt.Errorf("%s: %w", f.name, err)
			}
		}
	}
	return nil
}

// writeFailure prints the JSON report of a check whose build or model could
// not be read: no modules, no results, and the error.
func writeFailure(stdout io.Writer, tool, dir, modelFile string, err error) {
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: tool, Modules: []model.Module{}}
	if modelFile == "" {
		if abs, aerr := filepath.Abs(dir); aerr == nil {
			p.Root = abs
		}
	}
	r := &check.Report{Project: p, Results: []check.Result{}, Errors: []string{redact.Text(err.Error())}}
	writeReport(stdout, r, "json", report.Options{})
}

// colorSupported is report.ColorSupported; tests replace it.
var colorSupported = report.ColorSupported

// writeReport writes the report r in format to stdout without the secrets
// jvmup knows the values of: in a JSON report, in its strings. A user name
// known without a password stays in coordinates and versions (#213).
func writeReport(stdout io.Writer, r *check.Report, format string, opts report.Options) error {
	// Asked of stdout: on Windows that turns a console's escape processing
	// on, which the buffer cannot.
	if opts.Color && format != "markdown" && format != "json" {
		opts.Color = colorSupported(stdout)
	}
	var b bytes.Buffer
	if err := report.Write(&b, report.MarkCoordinates(r), format, opts); err != nil {
		return err
	}
	out := redact.Values(b.String())
	if format == "json" {
		out = string(redact.JSON(b.Bytes()))
	}
	_, err := io.WriteString(stdout, redact.Shown(out))
	return err
}

// runsTool are the exporters that run the build tool; the others read files.
var runsTool = []string{"sbt", "mill", "gradle", "maven"}

// stopGrace is how long a cancelled export may take to stop its build tool
// and to remove its temporary files before a further signal ends jvmup.
const stopGrace = 5 * time.Second

// cancelable returns a context that Ctrl-C, SIGTERM and a hangup cancel, so
// that the build tool is stopped: sbt, Mill, Maven and Gradle run in a session
// of their own, which the signals a terminal sends to jvmup's group do not
// reach (#83, #286).
// Where no build tool runs, the signals end jvmup at once, as nothing that
// reads a file or stdin would see a cancel (#272). A hangup that is ignored
// (nohup) stays ignored: Notify would turn it on again.
func cancelable() (context.Context, context.CancelFunc) {
	stops := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		stops = append(stops, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), stops...)
	context.AfterFunc(ctx, func() { time.AfterFunc(stopGrace, stop) })
	return ctx, stop
}

// exportBuild exports the build in dir and returns it with the name of the
// build tool, which is known even when the export fails.
func exportBuild(dir string, c *config, stderr io.Writer) (*model.Project, string, error) {
	if err := checkDir(dir); err != nil {
		return nil, c.tool, err
	}
	var chosen extract.Extractor
	for _, e := range extractors {
		if c.tool != "" && e.Name() == c.tool || c.tool == "" && e.Detect(dir) {
			chosen = e
			break
		}
	}
	if chosen == nil {
		if c.tool != "" {
			return nil, c.tool, fmt.Errorf("unknown tool %q (choose from %s)", c.tool, toolNames())
		}
		return nil, "", fmt.Errorf("no supported build found in %s; nothing was checked\nlooked for:\n%s%s"+
			"run jvmup in the build root or pass its directory", report.Visible(dir), buildFileList("  "), subdirectoryBuilds(dir))
	}
	// --tool picks between builds that are present; it never runs a build
	// tool in a folder without its files (sbt and Mill would create some).
	if c.tool != "" && !chosen.Detect(dir) {
		return nil, c.tool, fmt.Errorf("no %s build found in %s (looked for %s); nothing was checked", c.tool, report.Visible(dir), buildFilesOf(c.tool))
	}
	// The secrets of the settings and option files the build reads are
	// masked in its output too.
	metadata.RegisterSecrets(metadata.Options{Tool: chosen.Name(), ProjectDir: dir, Build: secretsBuild(chosen.Name(), c.command)})
	opts := extract.Options{Command: c.command, SkipBuildConfig: c.export}
	var log *redact.Writer
	if c.verbose {
		// The build tool's output may quote a repository URL with its
		// userinfo, or a JVM startup line a password.
		log = redact.NewWriter(stderr)
		opts.Log = log
		opts.Warned = func(w string) {
			if c.warned == nil {
				c.warned = map[string]bool{}
			}
			c.warned[w] = true
		}
	}
	if c.progress {
		fmt.Fprintf(stderr, "jvmup: reading %s build in %s ...\n", chosen.Name(), report.Visible(dir))
	}
	ctx := context.Background()
	// Leiningen's reader may run gpg, which has to end with jvmup.
	if slices.Contains(runsTool, chosen.Name()) || chosen.Name() == "leiningen" {
		var stop context.CancelFunc
		ctx, stop = cancelable()
		defer stop()
	}
	p, err := chosen.Extract(ctx, dir, opts)
	if log != nil {
		// A build that failed or was stopped may have been cut short.
		log.Close(err != nil || ctx.Err() != nil)
	}
	// The tool is not installed: that alone is said, but for a build whose
	// files were read instead (PartialError). Windows gives the same error
	// for a path, which is not looked up on PATH.
	var partial *extract.PartialError
	errors.As(err, &partial)
	var missing *exec.Error
	if partial == nil && errors.Is(err, exec.ErrNotFound) && errors.As(err, &missing) && filepath.Base(missing.Name) == missing.Name {
		err = fmt.Errorf("%s was not found on PATH; install it, or name the executable with --command", missing.Name)
	}
	// A signal that came too late to stop the build tool, or that a build
	// read from its files instead would hide, still stops jvmup.
	if ctx.Err() != nil && (err == nil || partial != nil) {
		err = fmt.Errorf("the export was stopped: %w", ctx.Err())
	}
	if err != nil && !slices.Contains(runsTool, chosen.Name()) {
		// It quotes no output of a build tool: a line end is a value's.
		err = errors.New(report.Visible(redact.Text(err.Error())))
	}
	if err != nil {
		return nil, chosen.Name(), fmt.Errorf("%s build: %w", chosen.Name(), err)
	}
	return p, chosen.Name(), nil
}

// checkDir reports an error for a dir that is no directory. A word without a
// path separator may have been meant as a command.
func checkDir(dir string) error {
	st, err := os.Stat(filepath.Clean(dir)) // "" is the current directory
	switch {
	case errors.Is(err, fs.ErrNotExist) && !strings.ContainsAny(dir, `/\`):
		return fmt.Errorf("%s: no such directory, and no command (commands: check, export, version, help); nothing was checked", report.Visible(dir))
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s: no such directory; nothing was checked", report.Visible(dir))
	case err != nil:
		// The error without the path, which it holds as it is.
		var path *fs.PathError
		if errors.As(err, &path) {
			err = path.Err
		}
		return fmt.Errorf("%s: %w; nothing was checked", report.Visible(dir), err)
	case !st.IsDir():
		return fmt.Errorf("%s is not a directory: pass the folder of the build; nothing was checked", report.Visible(dir))
	}
	return nil
}

// Bounds of the search for builds below a directory without one: how deep
// it looks, how many directories it reads and how many builds it lists.
const (
	belowDepth = 3
	belowDirs  = 2000
	belowShown = 10
)

// subdirectoryBuilds lists the builds in the subdirectories of dir, for the
// "no supported build found" error: a repository may keep its builds there,
// sharing a wrapper at its root. It looks at most belowDepth levels down,
// skips hidden directories, build output and node_modules, and does not look
// inside a build. scala-cli and scripts are left out: finding them means
// reading every file. It returns "" when there is none.
func subdirectoryBuilds(dir string) string {
	skip := map[string]bool{"build": true, "target": true, "out": true, "node_modules": true}
	var found []string
	visited := 0
	var walk func(rel string, depth int)
	walk = func(rel string, depth int) {
		entries, err := os.ReadDir(filepath.Join(dir, rel))
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || strings.HasPrefix(name, ".") || skip[name] || visited >= belowDirs {
				continue
			}
			visited++
			sub := filepath.Join(rel, name)
			if tool := detectByFiles(filepath.Join(dir, sub)); tool != "" {
				found = append(found, fmt.Sprintf("  %s (%s)\n", report.Visible(filepath.Join(dir, sub)), tool))
			} else if depth < belowDepth {
				walk(sub, depth+1)
			}
		}
	}
	walk("", 1)
	if len(found) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("builds in subdirectories:\n")
	for i, f := range found {
		if i == belowShown {
			fmt.Fprintf(&b, "  and %d more\n", len(found)-belowShown)
			break
		}
		b.WriteString(f)
	}
	return b.String()
}

// detectByFiles returns the tool of the build in dir, or "", skipping the
// exporters that read every file to decide.
func detectByFiles(dir string) string {
	for _, e := range extractors {
		if e.Name() != "scala-cli" && e.Name() != "scripts" && e.Detect(dir) {
			return e.Name()
		}
	}
	return ""
}

// lookupOptions are the options of the lookups for model p: its tool and
// build root, the build config of a check that ran the build, and the
// non-secret selectors and the stop a model keeps (bazelResolver,
// coursierVersion, rulesJvmExternal, stop).
func lookupOptions(p *model.Project, concurrency int, timeout time.Duration) metadata.Options {
	return metadata.Options{Concurrency: concurrency, Timeout: timeout, Tool: p.Tool, ToolVersion: p.ToolVersion, ProjectDir: p.Root, Build: p.Build,
		BazelResolver: p.BazelResolver, CoursierVersion: p.CoursierVersion, RulesJVMExternal: p.RulesJVMExternal, JekaEngine: p.JekaEngine, Stop: p.Stop}
}

func readModel(path string) (*model.Project, error) {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	var p model.Project
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("model %s: %w", path, err)
	}
	if p.SchemaVersion > model.SchemaVersion {
		return nil, fmt.Errorf("model %s: schemaVersion %d is newer than this jvmup supports (%d)", path, p.SchemaVersion, model.SchemaVersion)
	}
	// Anything else that is JSON would pass as a build without dependencies.
	if p.SchemaVersion < 1 || p.Modules == nil {
		var report struct{ Project, Results json.RawMessage }
		if json.Unmarshal(data, &report); report.Project != nil && report.Results != nil {
			return nil, fmt.Errorf("model %s is not a model but a jvmup report; jvmup export writes the model", path)
		}
		if p.SchemaVersion < 1 {
			return nil, fmt.Errorf("model %s is not a model: schemaVersion must be %d", path, model.SchemaVersion)
		}
		return nil, fmt.Errorf("model %s is not a model: it has no modules (an empty list is a build without any)", path)
	}
	return &p, nil
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// secretsBuild is what the secrets of a build's settings need to know of
// the Maven that runs it: the command (--command), whose rc files may
// select other settings (#44). nil for other tools.
func secretsBuild(tool, command string) *model.BuildConfig {
	if tool != "maven" || command == "" {
		return nil
	}
	return &model.BuildConfig{MavenCommand: command}
}
