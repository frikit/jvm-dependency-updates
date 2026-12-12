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
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// The maven-help-plugin that writes the effective POM and settings. 3.6.0
// needs Maven 3.9.0; 3.5.2, the last release for older Maven, needs 3.6.3.
// Both write the same verbose effective POM (checked with Maven 3.10.3).
const (
	helpPlugin    = "org.apache.maven.plugins:maven-help-plugin:3.6.0"
	helpPluginOld = "org.apache.maven.plugins:maven-help-plugin:3.5.2"
	// oldestMaven is the oldest Maven that runs helpPluginOld.
	oldestMaven = "3.6.3"
)

// helpPluginFor returns the help plugin for the Maven version that runs the
// build: helpPlugin for Maven 3.9.0 and later, and when the version is not
// known, as every current Maven is; else helpPluginOld.
func helpPluginFor(mavenVersion string) string {
	if mavenVersion != "" && version.Compare(mavenVersion, "3.9.0") < 0 {
		return helpPluginOld
	}
	return helpPlugin
}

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
	command := mavenCommand(root, opts.Command, runtime.GOOS)
	// The Maven version picks the help plugin and decides how
	// .mvn/maven.config is read. The wrapper's is known when mvnw runs;
	// otherwise mvn -v (a short start that reads no POM) tells it, and
	// what it says about Maven's JVM serves the POM reader below.
	var rt *mavenRuntime
	asked := false
	known := ""
	if opts.Command == "" {
		known = wrapperVersion(root)
	}
	if known == "" {
		rt, asked = askRuntime(ctx, root, command), true
		if rt != nil {
			known = rt.version
		}
	}
	settings := metadata.FindMavenSettings(root, home, known)
	// fallback reports what the POM files on disk declare, with err, when
	// Maven cannot give the model. started is false when Maven could not
	// start at all.
	fallback := func(err error, started bool) error {
		if !asked && started {
			rt = askRuntime(ctx, root, command)
		}
		if p, serr := staticProject(root, newSession(root, wrapperVersion(root), defaultSessionEnv(root, known, rt))); serr == nil {
			return &extract.PartialError{Project: p, Err: err}
		}
		return err
	}
	if known != "" && version.Compare(known, oldestMaven) < 0 {
		return nil, fallback(fmt.Errorf("Maven %s in %s (%s) is older than %s, the oldest Maven jvmup can ask for the model; use Maven %s or later", known, root, command, oldestMaven, oldestMaven), true)
	}
	plugin := helpPluginFor(known)
	output := filepath.Join(tmp, "effective.xml")
	cmd := mavenCmd(ctx, root, command, settings, plugin+":effective-pom", "-Doutput="+output, "-Dverbose")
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
		// Maven could not load the build (an unreachable parent POM, say)
		// or could not start.
		return nil, fallback(buildError(root, command, err, key.line(), lastLines(tail, tailLines), settings), cmd.ProcessState != nil)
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
	} else if data := effectiveSettings(ctx, root, command, plugin, settings, tmp, opts.Log); data != nil {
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
