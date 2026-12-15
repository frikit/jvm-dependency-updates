// Package gradle exports Gradle builds using a Groovy initialization script.
package gradle

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

//go:embed jvmup.init.gradle
var initScript []byte

type Extractor struct{}

var _ extract.Extractor = Extractor{}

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
	args := []string{"-q", "--no-configuration-cache", "--no-configure-on-demand",
		"-Dorg.gradle.unsafe.isolated-projects=false", "-Dorg.gradle.problems.report=false", "--project-cache-dir", filepath.Join(tmp, "cache"),
		"-I", script, "-Djvmup.out=" + output}
	if opts.SkipBuildConfig {
		args = append(args, "-Djvmup.credentials=false")
	}
	cmd := extract.Command(ctx, root, command, append(args, ":help")...)
	var tail logTail
	cmd.Stdout = &tail
	if opts.Log != nil {
		cmd.Stdout = io.MultiWriter(&tail, opts.Log)
	}
	cmd.Stderr = cmd.Stdout
	runErr := run(cmd)
	if runErr != nil && ctx.Err() != nil {
		runErr = ctx.Err()
	}
	main, nested, err := readExports(output)
	if runErr != nil {
		// The main build is exported before Gradle configures the included builds
		// that only jvmup asks for. Their failure must not fail an export that
		// worked before they were exported.
		if err != nil || ctx.Err() != nil || len(main.extras.ForcedBuilds) == 0 {
			return nil, fmt.Errorf("gradle export in %s: %w\n%s%s", root, runErr, bytes.TrimSpace(tail), hint("Gradle", tail))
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
		if props, ok := extract.ReadProxyProperties(filepath.Join(tmp, extract.ProxyFile)); ok {
			if p.Build == nil {
				p.Build = &model.BuildConfig{}
			}
			p.Build.ProxyProperties = props
		}
	}
	return p, nil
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

// logTail keeps diagnostics bounded even when a build prints megabytes of output.
type logTail []byte

func (t *logTail) Write(p []byte) (int, error) {
	const limit = 8192
	n := len(p)
	if n >= limit {
		*t = append((*t)[:0], p[n-limit:]...)
	} else {
		if discard := len(*t) + n - limit; discard > 0 {
			*t = (*t)[:copy(*t, (*t)[discard:])]
		}
		*t = append(*t, p...)
	}
	return n, nil
}

// hint is a line explaining a known cause of a failed run, or "".
func hint(tool string, output []byte) string {
	if h := extract.JDKHint(tool, string(output)); h != "" {
		return "\n" + h
	}
	return ""
}
