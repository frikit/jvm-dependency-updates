// Package maven exports declarations from Maven reactor builds.
package maven

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// The maven-help-plugin that writes the effective POM and settings. 3.6.0
// needs Maven 3.9.0; 3.5.2, the last release for Maven 3.6.3 to 3.8, needs
// 3.6.3; 3.3.0, the last release for older Maven, needs 3.2.5. All write
// the verbose effective POM jvmup reads (checked with Maven 3.10.3, 3.8.8,
// 3.6.2, 3.6.0, 3.5.4 and 3.2.5).
const (
	helpPlugin       = "org.apache.maven.plugins:maven-help-plugin:3.6.0"
	helpPluginOld    = "org.apache.maven.plugins:maven-help-plugin:3.5.2"
	helpPluginOldest = "org.apache.maven.plugins:maven-help-plugin:3.3.0"
	// oldestMaven is the oldest Maven that runs helpPluginOldest.
	oldestMaven = "3.2.5"
)

// helpPluginFor returns the help plugin for the Maven version that runs the
// build: helpPlugin for Maven 3.9.0 and later, and when the version is not
// known, as every current Maven is; helpPluginOld for Maven 3.6.3 to 3.8;
// else helpPluginOldest.
func helpPluginFor(mavenVersion string) string {
	switch {
	case mavenVersion == "" || version.Compare(mavenVersion, "3.9.0") >= 0:
		return helpPlugin
	case version.Compare(mavenVersion, "3.6.3") >= 0:
		return helpPluginOld
	}
	return helpPluginOldest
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
	// Maven would wait for a pipe without end.
	if err := readfile.CheckIn(root, "pom.xml", filepath.Join(".mvn", "maven.config"), filepath.Join(".mvn", "jvm.config")); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "jvmup-maven-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	home, _ := os.UserHomeDir()
	command := mavenCommand(root, opts.Command, runtime.GOOS)
	// The Maven version picks the help plugin, decides how
	// .mvn/maven.config is read and is the model's toolVersion. The
	// wrapper's is known when mvnw runs; otherwise (also when --command
	// names the command, whatever wrapper the build has) mvn -v (a short
	// start that reads no POM) tells it, and what it says about Maven's
	// JVM serves the POM reader below.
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
	settings := findSettings(root, home, known, rt, command)
	// unmasked are the warnings about secrets Maven gets that jvmup cannot
	// mask in its output: every outcome carries them, the model, the
	// partial model of fallback, and an error without a model.
	var unmasked []string
	// logged are those -v printed before Maven ran: an error without a
	// model leaves them out, as main prints it after them (#177).
	logged := map[string]bool{}
	unlogged := func() []string {
		return slices.DeleteFunc(slices.Clone(unmasked), func(w string) bool { return logged[w] })
	}
	launcher := metadata.MavenLauncher{Home: mavenHome(rt, root, command), Command: command}
	if known != "" {
		// The secrets of the settings this Maven reads; those of every
		// reading were taken before the version was known.
		metadata.RegisterSecrets(metadata.Options{Tool: "maven", ToolVersion: known, HomeDir: home, ProjectDir: root,
			Build: &model.BuildConfig{MavenHome: launcher.Home, MavenCommand: command}})
	}
	// Also for a Maven whose version is not known (#223).
	unmasked = metadata.MavenUnmaskedSecrets(root, known, launcher)
	// With -v Maven's output follows on stderr: the warnings come before
	// it, where they are read before what they warn about (#177). The model
	// carries them too.
	if opts.Log != nil {
		for _, w := range unmasked {
			fmt.Fprintln(opts.Log, "jvmup: warning:", w)
			logged[w] = true
			if opts.Warned != nil {
				opts.Warned(w)
			}
		}
	}
	// fallback reports what the POM files on disk declare, with err, when
	// Maven cannot give the model. started is false when Maven could not
	// start at all.
	fallback := func(err error, started bool) error {
		if !asked && started {
			rt = askRuntime(ctx, root, command)
		}
		if p, serr := staticProject(root, newSession(root, known, defaultSessionEnv(root, known, rt, command))); serr == nil {
			if !opts.SkipBuildConfig {
				p.Build = buildConfig(nil, rt, root, command)
				wrapperRuntime(p.Build, rt, root, known, command)
			}
			p.Warnings = append(p.Warnings, oldJavaWarning(rt, root, known, command)...)
			p.Warnings = append(p.Warnings, unmasked...)
			return &extract.PartialError{Project: p, Err: err}
		}
		return withWarnings(err, unlogged())
	}
	if known != "" && version.Compare(known, oldestMaven) < 0 {
		return nil, fallback(fmt.Errorf("Maven %s in %s (%s) is older than %s, the oldest Maven jvmup can ask for the model; use Maven %s or later", known, root, command, oldestMaven, oldestMaven), true)
	}
	plugin := helpPluginFor(known)
	output := filepath.Join(tmp, "effective.xml")
	cmd := mavenCmd(ctx, root, command, settings, plugin+":effective-pom", "-Doutput="+output, "-Dverbose")
	var tail extract.Tail
	var key keyLine
	sinks := io.MultiWriter(&tail, &key)
	if opts.Log != nil {
		sinks = io.MultiWriter(&tail, &key, opts.Log)
	}
	// Redacted before the tail cuts it (redact.Writer).
	out := redact.NewWriter(sinks)
	cmd.Stdout, cmd.Stderr = out, out
	err = run(ctx, cmd)
	out.Close(err != nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, withWarnings(fmt.Errorf("Maven effective-pom in %s (%s): %w\n%s", root, command, ctx.Err(), lastLines(tail.String(), tailLines)), unlogged())
		}
		// Maven could not load the build (an unreachable parent POM, say)
		// or could not start.
		return nil, fallback(buildError(root, command, err, key.line(), lastLines(tail.String(), tailLines), settings), cmd.ProcessState != nil)
	}

	data, err := os.ReadFile(output)
	if err != nil {
		return nil, withWarnings(err, unlogged())
	}
	// The Maven that ran: the wrapper's or what mvn -v said, else the one
	// the effective POM names. A wrapper that --command does not run says
	// nothing about it.
	ran := first(known, mavenVersion(data, nil))
	if known == "" && ran != "" {
		// mvn -v named no version: the effective POM's tells whether the
		// script was one that evals.
		unmasked = metadata.MavenUnmaskedSecrets(root, ran, launcher)
	}
	p, err := readProject(root, metadata.MavenBaseDir(root, ran, launcher), ran, bytes.NewReader(data))
	if err != nil {
		return nil, withWarnings(fmt.Errorf("read Maven reactor %s: %w", root, err), unlogged())
	}
	p.ToolVersion = ran

	// The help plugin supplies XML. The Go adapter writes the shared JSON contract.
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, withWarnings(err, unlogged())
	}
	modelFile := filepath.Join(tmp, "model.json")
	if err := os.WriteFile(modelFile, payload, 0600); err != nil {
		return nil, withWarnings(err, unlogged())
	}
	file, err := os.Open(modelFile)
	if err != nil {
		return nil, withWarnings(err, unlogged())
	}
	defer file.Close()
	var project model.Project
	if err := json.NewDecoder(file).Decode(&project); err != nil {
		return nil, withWarnings(err, unlogged())
	}
	project.Warnings = append(project.Warnings, unmasked...)
	// Build is never part of the model: set it after the round trip.
	if opts.SkipBuildConfig {
		// jvmup export: nothing is looked up.
	} else {
		data := effectiveSettings(ctx, root, command, plugin, settings, tmp, opts.Log)
		project.Build = buildConfig(data, rt, root, command)
		wrapperRuntime(project.Build, rt, root, known, command)
	}
	project.Warnings = append(project.Warnings, oldJavaWarning(rt, root, known, command)...)
	return &project, nil
}

// withWarnings is err with the warnings after its message, each on a line
// of its own, for an error that ends the run without a model to carry
// them.
func withWarnings(err error, warnings []string) error {
	if len(warnings) == 0 {
		return err
	}
	return fmt.Errorf("%w\nwarning: %s", err, strings.Join(warnings, "\nwarning: "))
}

// buildConfig is what the lookups take from the Maven that ran: its
// effective settings (nil if Maven did not give them), the JDK of its JVM,
// whose conf/net.properties holds proxy defaults (what mvn -v said, else
// JAVA_HOME, which the mvn script and the wrapper run), its version, its
// installation (mavenHome), and the command (--command) that runs it,
// whose rc files the lookups read even when neither home is known. nil
// when none is known.
func buildConfig(settings []byte, rt *mavenRuntime, root, command string) *model.BuildConfig {
	home := mavenHome(rt, root, command)
	javaHome := metadata.MavenGetenv(root, metadata.MavenLauncher{Home: home, Command: command}, "JAVA_HOME")
	if rt != nil && rt.javaHome != "" {
		javaHome = rt.javaHome
	}
	if settings == nil && javaHome == "" && home == "" && command == "" {
		return nil
	}
	b := &model.BuildConfig{MavenSettings: settings, MavenHome: home, MavenCommand: command,
		MavenSystemProperties: runtimeProperties(rt, runtime.GOOS)}
	if rt != nil {
		b.MavenJavaVersion = rt.javaVersion
	}
	if javaHome != "" {
		b.ProxyProperties = model.JVMProperties{"java.home": javaHome}
	}
	return b
}

// wrapperRuntime fills b's MavenJavaVersion and MavenSystemProperties when
// mvn -v did not run because the wrapper names the Maven version (known):
// that version, the Java version of JAVA_HOME's release file, which the
// wrapper runs, and the OS name and architecture, as fallbackRuntime knows
// them.
func wrapperRuntime(b *model.BuildConfig, rt *mavenRuntime, root, known, command string) {
	if b == nil || rt != nil || known == "" {
		return
	}
	fb := fallbackRuntime(defaultSessionEnv(root, known, nil, command))
	fb.version = known
	b.MavenJavaVersion = fb.javaVersion
	b.MavenSystemProperties = runtimeProperties(fb, runtime.GOOS)
}

// oldJavaWarning is extract.OldJavaWarning for the Maven of this run, by the
// version buildConfig and wrapperRuntime know. It starts nothing, so jvmup
// export, which keeps no build config, asks it too.
func oldJavaWarning(rt *mavenRuntime, root, known, command string) []string {
	b := buildConfig(nil, rt, root, command)
	wrapperRuntime(b, rt, root, known, command)
	if b == nil {
		return nil
	}
	return extract.OldJavaWarning("Maven", b.MavenJavaVersion)
}

// runtimeProperties are the system properties of the JVM Maven ran in, on
// goos, that mvn -v shows exactly, nil when it did not run: mvn -v prints
// the OS in lower case, so os.name is known only as Java names macOS and
// Linux, and os.version only when it has no letters. java.vendor is the
// vendor mvn -v prints (unknown when it did not run), and the
// specification and class versions follow from java.version. The
// separators are those of goos.
func runtimeProperties(rt *mavenRuntime, goos string) model.JVMProperties {
	if rt == nil {
		return nil
	}
	props := model.JVMProperties{"file.separator": "/", "path.separator": ":", "line.separator": "\n"}
	if goos == "windows" {
		props = model.JVMProperties{"file.separator": `\`, "path.separator": ";", "line.separator": "\r\n"}
	}
	for k, v := range map[string]string{
		"maven.version": rt.version, "maven.home": rt.home, "java.version": rt.javaVersion, "java.home": rt.javaHome,
		"java.vendor": rt.javaVendor,
		"os.name":     map[string]string{"mac os x": "Mac OS X", "linux": "Linux"}[rt.osName], "os.arch": rt.osArch,
	} {
		if v != "" {
			props[k] = v
		}
	}
	if rt.osVersion != "" && !strings.ContainsFunc(rt.osVersion, unicode.IsLetter) {
		props["os.version"] = rt.osVersion
	}
	// Java 9 and later number the specification and class file versions
	// after the feature release: 21.0.13 is specification 21, class 65.0
	// (checked with JDK 21 and 25).
	if n := extract.JavaFeature(rt.javaVersion); n >= 9 {
		feature := strconv.Itoa(n)
		props["java.specification.version"] = feature
		props["java.vm.specification.version"] = feature
		props["java.class.version"] = strconv.Itoa(44+n) + ".0"
	}
	maps.Copy(props, releaseProperties(rt.javaHome, rt.javaVersion))
	return props
}

// releaseKeys are the keys of a JDK's release file that hold the value of a
// system property of its JVM (checked with Temurin 21 and Liberica 25:
// java -XshowSettings:properties). A JDK that writes no IMPLEMENTOR_VERSION
// has no java.vendor.version either.
var releaseKeys = map[string]string{
	"JAVA_RUNTIME_VERSION": "java.runtime.version",
	"JVM_VERSION":          "java.vm.version",
	"IMPLEMENTOR_VERSION":  "java.vendor.version",
}

// releaseProperties are the system properties that the release file of the
// JDK in javaHome gives (releaseKeys), as long as its JAVA_VERSION is
// javaVersion, the Java version of the JVM Maven ran in; none otherwise
// (#155).
func releaseProperties(javaHome, javaVersion string) map[string]string {
	if javaHome == "" || javaVersion == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(javaHome, "release"))
	if err != nil {
		return nil
	}
	values := map[string]string{}
	for line := range strings.Lines(string(data)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			values[k] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	if values["JAVA_VERSION"] != javaVersion {
		return nil
	}
	props := map[string]string{}
	for key, name := range releaseKeys {
		if v := values[key]; v != "" {
			props[name] = v
		}
	}
	return props
}

// StaticBuildConfig is what the lookups of a Maven model take without
// running Maven (jvmup check --model): the installation command (as
// --command, run in root) names when it is bin/mvn of one, and the JDK of
// JAVA_HOME (as the mvn script, after its rc files), and the command
// itself. nil when none is known.
func StaticBuildConfig(root, command string) *model.BuildConfig {
	return buildConfig(nil, nil, root, command)
}

// mavenHome is the installation of the Maven that runs the build, whose
// conf/settings.xml are its global settings: the Maven home mvn -v named,
// else, when command (--command, run in root), its links followed, is
// bin/mvn of an installation, that installation. "" when neither tells:
// the lookups then
// take the wrapper's distribution or mvn on PATH, as Maven runs them when
// no --command is given.
func mavenHome(rt *mavenRuntime, root, command string) string {
	if rt != nil && rt.home != "" {
		return rt.home
	}
	if command == "" {
		return ""
	}
	path := command
	if !filepath.IsAbs(path) && strings.ContainsAny(path, `/\`) {
		path = filepath.Join(root, path)
	} else if !filepath.IsAbs(path) {
		var err error
		if path, err = exec.LookPath(command); err != nil {
			return ""
		}
	}
	// A link (/opt/bin/mvn-corp to an installation's bin/mvn) is the
	// installation it leads to: the name is the target's.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if !strings.EqualFold(strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".cmd"), ".CMD"), "mvn") {
		return ""
	}
	bin := filepath.Dir(path)
	if filepath.Base(bin) != "bin" {
		return ""
	}
	if home := filepath.Dir(bin); isFile(filepath.Join(home, "conf", "settings.xml")) {
		return home
	}
	return ""
}

// findSettings is metadata.FindMavenSettings for the Maven that command
// (run in root) starts, whose rc files may set MAVEN_ARGS.
func findSettings(root, home, version string, rt *mavenRuntime, command string) metadata.MavenSettings {
	return metadata.FindMavenSettings(root, home, version, metadata.MavenLauncher{Home: mavenHome(rt, root, command), Command: command})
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
	// Without a value in the environment an rc file named the settings, and
	// sets MAVEN_ARGS for this Maven too: the variable stays as it is, empty
	// or not set, as an rc line that tells the two apart finds it in the
	// user's own Maven (#223).
	if len(settings.Args) > 0 && os.Getenv("MAVEN_ARGS") != "" {
		// A space, not an empty value, when nothing is left of it: an rc
		// file's : ${MAVEN_ARGS:=...} would set an empty one, which it does
		// not in the user's own Maven, and jvmup reads the file for that
		// Maven. The launchers of Maven 3.9 and 3.10 make no argument of it
		// (observed) (#216).
		rest := settings.MavenArgs
		if rest == "" {
			rest = " "
		}
		cmd.Env = append(os.Environ(), "MAVEN_ARGS="+rest)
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
	name := wrapperName(goos)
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
