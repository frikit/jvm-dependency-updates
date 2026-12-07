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
	tmp, err := os.MkdirTemp("", "jvmup-gradle-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	script := filepath.Join(tmp, "jvmup.init.gradle")
	output := filepath.Join(tmp, "model.json")
	if err := os.WriteFile(script, initScript, 0600); err != nil {
		return nil, err
	}
	command := gradleCommand(root, opts.Command, runtime.GOOS)
	cmd := exec.CommandContext(ctx, command, "-q", "--no-configuration-cache", "--no-configure-on-demand",
		"-Dorg.gradle.unsafe.isolated-projects=false", "-Dorg.gradle.problems.report=false", "--project-cache-dir", filepath.Join(tmp, "cache"),
		"-I", script, "-Djvmup.out="+output, ":help")
	cmd.Dir = root
	var tail logTail
	cmd.Stdout = &tail
	if opts.Log != nil {
		cmd.Stdout = io.MultiWriter(&tail, opts.Log)
	}
	cmd.Stderr = cmd.Stdout
	if err := run(cmd); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("gradle export in %s: %w\n%s", root, err, bytes.TrimSpace(tail))
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return nil, fmt.Errorf("read Gradle export: %w", err)
	}
	p, err := parseModel(data)
	if err != nil {
		return nil, err
	}
	if err := dropPluginTools(p, data); err != nil {
		return nil, fmt.Errorf("read Gradle build files: %w", err)
	}
	if err := addCatalogSources(p); err != nil {
		return nil, fmt.Errorf("read Gradle version catalog: %w", err)
	}
	wrapper, err := wrapperModule(p.Root)
	if err != nil {
		return nil, fmt.Errorf("read Gradle wrapper properties: %w", err)
	}
	if wrapper != nil {
		p.Modules = append(p.Modules, *wrapper)
	}
	return p, nil
}

// gradleCommand returns the command that runs Gradle in root: the override,
// the project's wrapper by absolute path (gradlew.bat on Windows) or gradle.
func gradleCommand(root, override, goos string) string {
	if override != "" {
		return override
	}
	wrapper := "gradlew"
	if goos == "windows" {
		wrapper = "gradlew.bat"
	}
	if path := filepath.Join(root, wrapper); regularFile(path) {
		return path
	}
	return "gradle"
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
