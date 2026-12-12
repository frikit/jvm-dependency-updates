// Package maven exports declarations from Maven reactor builds.
package maven

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const (
	effectiveGoal = "org.apache.maven.plugins:maven-help-plugin:3.6.0:effective-pom"
	settingsGoal  = "org.apache.maven.plugins:maven-help-plugin:3.6.0:effective-settings"
)

type Extractor struct{}

var _ extract.Extractor = Extractor{}

func (Extractor) Name() string { return "maven" }

func (Extractor) Detect(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, "pom.xml"))
	return err == nil && fi.Mode().IsRegular()
}

func (Extractor) Extract(ctx context.Context, dir string, opts extract.Options) (*model.Project, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "jvmup-maven-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	home, _ := os.UserHomeDir()
	// Maven has not run yet: the wrapper's version, if any, decides how
	// .mvn/maven.config is read, for the messages of a failed run.
	settings := metadata.FindMavenSettings(root, home, wrapperVersion(root))
	command := mavenCommand(root, opts.Command, runtime.GOOS)
	output := filepath.Join(tmp, "effective.xml")
	cmd := mavenCmd(ctx, root, command, settings, effectiveGoal, "-Doutput="+output, "-Dverbose")
	var tail logTail
	var key keyLine
	cmd.Stdout = io.MultiWriter(&tail, &key)
	if opts.Log != nil {
		cmd.Stdout = io.MultiWriter(&tail, &key, opts.Log)
	}
	cmd.Stderr = cmd.Stdout
	if err := run(cmd); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("Maven effective-pom in %s (%s): %w\n%s", root, command, ctx.Err(), lastLines(tail, tailLines))
		}
		err := buildError(root, command, err, key.line(), lastLines(tail, tailLines), settings)
		// Maven could not load the build (an unreachable parent POM, say)
		// or could not start: report what the POM files on disk declare,
		// with Maven's error.
		if p, serr := staticProject(root, newSession(root, wrapperVersion(root), defaultSessionEnv(ctx, root, command, wrapperVersion(root), cmd.ProcessState != nil))); serr == nil {
			return nil, &extract.PartialError{Project: p, Err: err}
		}
		return nil, err
	}

	xmlFile, err := os.Open(output)
	if err != nil {
		return nil, err
	}
	defer xmlFile.Close()
	p, err := readProject(root, xmlFile)
	if err != nil {
		return nil, fmt.Errorf("read Maven reactor %s: %w", root, err)
	}

	// The help plugin supplies XML. The Go adapter writes the shared JSON contract.
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	modelFile := filepath.Join(tmp, "model.json")
	if err := os.WriteFile(modelFile, payload, 0600); err != nil {
		return nil, err
	}
	file, err := os.Open(modelFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var project model.Project
	if err := json.NewDecoder(file).Decode(&project); err != nil {
		return nil, err
	}
	// Build is never part of the model: set it after the round trip.
	if opts.SkipBuildConfig {
		// jvmup export: nothing is looked up.
	} else if data := effectiveSettings(ctx, root, command, settings, tmp, opts.Log); data != nil {
		project.Build = &model.BuildConfig{MavenSettings: data}
	}
	return &project, nil
}

// mavenCmd runs Maven in root with -q -B, the settings options that came
// from MAVEN_ARGS (Maven before 3.9 ignores MAVEN_ARGS) and args. Those
// options are then taken out of MAVEN_ARGS in Maven's environment, so that
// Maven 3.9 and later, which put MAVEN_ARGS before the command line and keep
// the first value of an option, see each once. -s and -gs in
// .mvn/maven.config are left to Maven, which reads that file itself; the
// default settings files are never named.
func mavenCmd(ctx context.Context, root, command string, settings metadata.MavenSettings, args ...string) *exec.Cmd {
	all := append([]string{"-q", "-B"}, settings.Args...)
	cmd := extract.Command(ctx, root, command, append(all, args...)...)
	if len(settings.Args) > 0 {
		cmd.Env = append(os.Environ(), "MAVEN_ARGS="+settings.MavenArgs)
	}
	return cmd
}

// mavenCommand returns the command that runs Maven in root: the override, the
// nearest wrapper, in root or a parent directory up to the repository root
// (mvnw, or mvnw.cmd by absolute path on Windows), or mvn. A module run on
// its own uses the wrapper of the repository root, as ../mvnw would; the
// wrapper reads its properties next to itself, and Maven finds the root's
// .mvn directory from the working directory.
func mavenCommand(root, override, goos string) string {
	if override != "" {
		return override
	}
	name := "mvnw"
	if goos == "windows" {
		name = "mvnw.cmd"
	}
	dir := extract.WrapperDir(root, name)
	switch {
	case dir == "":
		return "mvn"
	case goos != "windows" && dir == root:
		return "./mvnw"
	}
	return filepath.Join(dir, name)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

type logTail []byte

func (tail *logTail) Write(p []byte) (int, error) {
	const limit = 8192
	n := len(p)
	if n >= limit {
		*tail = append((*tail)[:0], p[n-limit:]...)
	} else {
		if excess := len(*tail) + n - limit; excess > 0 {
			*tail = (*tail)[:copy(*tail, (*tail)[excess:])]
		}
		*tail = append(*tail, p...)
	}
	return n, nil
}
