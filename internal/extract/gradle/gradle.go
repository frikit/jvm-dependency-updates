// Package gradle exports Gradle builds using a Groovy initialization script.
package gradle

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

//go:embed jvmup.init.gradle
var initScript []byte

type Extractor struct{}

var _ extract.Extractor = Extractor{}

// noDaemon adds --no-daemon to the Gradle command. Only the integration
// tests set it (TestMain): a daemon would outlive them, and the wrapper
// lets systemProp.org.gradle.daemon=true in the developer's
// gradle.properties win over the -Dorg.gradle.daemon=false the tests put in
// GRADLE_OPTS, while the command line wins over both (#55).
var noDaemon bool

func (Extractor) Name() string { return "gradle" }

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (Extractor) Detect(dir string) bool {
	for _, name := range []string{"settings.gradle", "settings.gradle.kts", "build.gradle", "build.gradle.kts"} {
		if regularFile(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// Gradle would wait for a pipe without end.
	if err := readfile.CheckIn(root, "settings.gradle", "settings.gradle.kts", "build.gradle", "build.gradle.kts", "gradle.properties"); err != nil {
		return nil, err
	}
	tmp, err := extract.TempDir("jvmup-gradle-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	script := filepath.Join(tmp, "jvmup.init.gradle")
	output := filepath.Join(tmp, "model.json")
	if err := os.WriteFile(script, initScript, 0600); err != nil {
		return nil, err
	}
	command, wrapperDir := gradleCommand(root, opts.Command, runtime.GOOS)
	if err := extract.OnPath(ctx, root, command); err != nil {
		return nil, fmt.Errorf("gradle export in %s: %w", root, err)
	}
	args := []string{"-q", "--no-configuration-cache", "--no-configure-on-demand",
		"-Dorg.gradle.unsafe.isolated-projects=false", "-Dorg.gradle.problems.report=false", "--project-cache-dir", filepath.Join(tmp, "cache"),
		"-I", script, "-Djvmup.out=" + output}
	if noDaemon {
		args = append(args, "--no-daemon")
	}
	// The init script writes the credentials Gradle resolved for jvmup
	// export too, which keeps none: they are masked in Gradle's output.
	cmd := extract.Command(ctx, root, command, append(args, ":help")...)
	// Gradle's output is held until those credentials are known, then
	// redacted, for the log and the tail an error quotes.
	held, err := extract.HoldLog(tmp)
	if err != nil {
		return nil, err
	}
	defer held.Close()
	cmd.Stdout, cmd.Stderr = held, held
	runErr := run(ctx, cmd)
	read := registerSecrets(tmp)
	// Gradle failed, or was stopped, before the init script wrote what it
	// resolved (the proxy file, which it writes with the credentials, also
	// for a build that failed while Gradle configured it): the build may
	// still have printed a secret, which it read from the environment, a
	// system property or a Gradle property. A stopped run may have stopped
	// in an included build that only jvmup's :help configures, after the
	// main build reported: its directory is read too. When Gradle failed
	// after the main build wrote the proxy file (it reported, or wrote the
	// credentials of a build that failed while Gradle configured it), an
	// included build or buildSrc that Gradle had started to configure and
	// that wrote no export reported nothing (its settings script failed
	// while Gradle configured the main build's settings, or a build that
	// only jvmup's :help configures failed): what those read is masked,
	// but not what the main build reads. The note names only those that
	// did not finish without a failure of their own (unreportedBuilds).
	// When the folder the init script wrote to could not be listed, or a
	// file of it read, what Gradle reported is not known, whether it failed
	// or not: what the whole build tree reads is masked, also by the builds
	// that wrote an export. The exports are read before the log is passed
	// on, so that their folder is known to be listed by then.
	var unreported string
	main, nested, exportErr := readExports(output)
	names, started, listErr := unreportedBuilds(tmp)
	if errors.Is(exportErr, errListing) {
		listErr = exportErr
	}
	maskAll := func(all bool) {
		roots := []string{root}
		if main, err := readExport(output); err == nil {
			for _, b := range main.extras.IncludedBuilds {
				roots = append(roots, b.Dir)
			}
		}
		// Also those Gradle started, which a settings script may include
		// by a path jvmup cannot read (includeBuild(dir)).
		if all {
			started = startedBuilds(tmp)
		}
		maskBuildReads(root, append(roots, started...)...)
	}
	switch {
	case runErr != nil && (ctx.Err() != nil || !fileExists(filepath.Join(tmp, extract.ProxyFile))):
		maskAll(!read || listErr != nil)
		unreported = extract.UnreportedNote("Gradle", ctx.Err() != nil)
	case !read || listErr != nil:
		maskAll(true)
		unreported = extract.UnreadNote("Gradle")
	case runErr != nil && len(started) > 0:
		maskBuildReads(root, started...)
		unreported = extract.UnreportedBuildsNote("Gradle", false, strings.Join(names, ", "))
	}
	var tail extract.Tail
	var sinks io.Writer = &tail
	if opts.Log != nil {
		sinks = io.MultiWriter(&tail, opts.Log)
	}
	if err := held.Replay(sinks, runErr != nil); err != nil {
		return nil, fmt.Errorf("pass on Gradle's output: %w", err)
	}
	io.WriteString(sinks, unreported)
	if runErr != nil && ctx.Err() != nil {
		runErr = ctx.Err()
	}
	err = exportErr
	if runErr != nil {
		// The main build is exported before Gradle configures the included builds
		// that only jvmup asks for. Their failure must not fail an export that
		// worked before they were exported.
		if err != nil || ctx.Err() != nil || len(main.extras.ForcedBuilds) == 0 {
			// The build's output may quote a repository URL with its
			// userinfo.
			out := redact.Text(strings.TrimSpace(tail.String()))
			return nil, fmt.Errorf("gradle export in %s: %w\n%s%s", root, runErr, out, hint("Gradle", out))
		}
		main.project.Warnings = append(main.project.Warnings, fmt.Sprintf(
			"Gradle failed (%v) after the export, while configuring included builds %s for it; see the log with --verbose",
			runErr, strings.Join(main.extras.ForcedBuilds, ", ")))
	} else if err != nil {
		return nil, err
	}
	p := main.project
	dirs := []buildDir{{path: p.Root}}
	for _, e := range append([]*buildExport{main}, nested...) {
		for _, dir := range append([]string{e.project.Root}, e.extras.BuildDirectories...) {
			dirs = append(dirs, buildDir{dir, e != main})
		}
	}
	words, err := readBuildWords(dirs)
	if err != nil {
		return nil, fmt.Errorf("read Gradle build files: %w", err)
	}
	for _, e := range append([]*buildExport{main}, nested...) {
		dropPluginTools(e.project, &e.extras, words)
		// A repository whose authentication { } Gradle refuses leaves the
		// dependencies of the projects that resolve through it unchecked,
		// in every model, jvmup export's too.
		markUnresolvable(e.project, &e.extras)
		// So does a repository Gradle fails every request to, for the
		// projects whose own list holds it.
		scopeFailingRepositories(e.project, &e.extras)
	}
	mergeNested(main, nested)
	buildRoots := map[string]string{}
	for _, e := range nested {
		buildRoots[e.path] = e.project.Root
	}
	if err := addCatalogSources(p, buildRoots); err != nil {
		return nil, fmt.Errorf("read Gradle version catalog: %w", err)
	}
	if opts.Command == "" && wrapperDir == "" {
		p.Warnings = append(p.Warnings, pathGradleWarning(root, p.ToolVersion, runtime.GOOS))
	}
	// The build's wrapper declares the Gradle version, even in a parent
	// directory and when --command ran another Gradle; without a gradlew
	// script, the build root's gradle/wrapper is read.
	if wrapperDir == "" {
		wrapperDir = extract.WrapperDir(root, wrapperName(runtime.GOOS))
	}
	if wrapperDir == "" {
		wrapperDir = p.Root
	}
	wrapper, err := wrapperModule(wrapperDir)
	if err != nil {
		return nil, fmt.Errorf("read Gradle wrapper properties: %w", err)
	}
	if wrapper != nil {
		p.Modules = append(p.Modules, *wrapper)
	}
	if !opts.SkipBuildConfig {
		// Matched against every repository of the model, the wrapper's too.
		addBuildCredentials(p, tmp)
	}
	if props, ok := extract.ReadProxyProperties(filepath.Join(tmp, extract.ProxyFile)); ok {
		p.Warnings = append(p.Warnings, extract.OldJavaWarning("Gradle", extract.JavaVersion(props["java.home"]))...)
		if !opts.SkipBuildConfig {
			if p.Build == nil {
				p.Build = &model.BuildConfig{}
			}
			p.Build.ProxyProperties = props
		}
	}
	return p, nil
}

// registerSecrets takes the credentials Gradle resolved for the builds'
// repositories, the values of their other credentials (readMasked) and the
// proxy passwords of its JVM, which the init script wrote to dir, as values
// to mask in all output (redact.Secret): also those of a build that failed
// while Gradle configured it (readSecrets). ok is false when dir could not
// be listed, or one of those files read: some may then not be masked.
func registerSecrets(dir string) (ok bool) {
	entries, credsOK := readCredentials(dir)
	secrets, secretsOK := readSecrets(dir)
	masked, maskedOK := readMasked(dir)
	for _, e := range append(entries, secrets...) {
		if e.HeaderName != "" {
			// With the credentials of a scheme (Bearer t0ken) on their own.
			redact.Credential(model.Credential{Headers: map[string]string{e.HeaderName: e.HeaderValue}})
			continue
		}
		redact.Credentials(e.Username, e.Password)
		if e.Password == "" {
			// A token given as the user.
			redact.Secret(e.Username)
		}
	}
	for _, m := range masked {
		switch {
		case m.Header != "":
			// With the credentials of a scheme (Bearer t0ken) on their own.
			redact.Credential(model.Credential{Headers: map[string]string{"header": m.Header}})
		case m.Password != "" || m.Username != "":
			// A user alone is a token: masked, as Basic too (#135).
			redact.Credentials(m.Username, m.Password)
		default:
			redact.Secret(m.Secret)
		}
	}
	proxy := filepath.Join(dir, extract.ProxyFile)
	props, proxyOK := extract.ReadProxyProperties(proxy)
	for k, v := range props {
		redact.Property(k, v)
	}
	// A proxy file that is there but cannot be read may hold a password.
	proxyOK = proxyOK || !fileExists(proxy)
	return credsOK && secretsOK && maskedOK && proxyOK
}

// gradleCommand returns the command that runs Gradle in root and the
// directory of the wrapper it runs: the override, the nearest wrapper
// (gradlew.bat on Windows) by absolute path, in root or a parent directory
// up to the repository root, or gradle from PATH. Gradle runs in root, as
// `./gradlew -p <root>` would.
func gradleCommand(root, override, goos string) (command, wrapperDir string) {
	if override != "" {
		return override, ""
	}
	name := wrapperName(goos)
	if dir := extract.WrapperDir(root, name); dir != "" {
		return filepath.Join(dir, name), dir
	}
	return "gradle", ""
}

func wrapperName(goos string) string {
	if goos == "windows" {
		return "gradlew.bat"
	}
	return "gradlew"
}

// pathGradleWarning says that no wrapper was found and which Gradle ran
// instead: its version may not be the one the project builds with.
func pathGradleWarning(root, version, goos string) string {
	where := root
	if repo := extract.RepositoryRoot(root); repo != "" && repo != root {
		where += " or a parent directory up to " + repo
	}
	ran := "the gradle on PATH"
	if path, err := exec.LookPath("gradle"); err == nil {
		ran += " (" + path + ")"
	}
	if version != "" {
		ran += ", Gradle " + version
	}
	return fmt.Sprintf("no Gradle wrapper (%s) in %s; jvmup ran %s, which may not be the Gradle version the project builds with", wrapperName(goos), where, ran)
}

func parseModel(data []byte) (*model.Project, error) {
	var p model.Project
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("decode Gradle export: %w", err)
	}
	if p.Tool != "gradle" || p.SchemaVersion != model.SchemaVersion || p.Root == "" || len(p.Modules) == 0 {
		return nil, fmt.Errorf("invalid Gradle export (tool %q, schema %d, root %q, %d modules)", p.Tool, p.SchemaVersion, p.Root, len(p.Modules))
	}
	return &p, nil
}

// hint is a line explaining a known cause of a failed run, or "".
func hint(tool string, output string) string {
	if h := extract.JDKHint(tool, output); h != "" {
		return "\n" + h
	}
	return ""
}
