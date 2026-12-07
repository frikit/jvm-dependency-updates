package metadata

import (
	"bufio"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// mavenFiles are the settings files Maven reads for a build: the global
// settings of the Maven installation and the user settings, which win.
type mavenFiles struct {
	global, user string
	// userDefault is true when user is ~/.m2/settings.xml (no -s).
	userDefault bool
}

// mavenEnv is what mavenSettingsFiles reads from the environment; tests
// replace it.
type mavenEnv struct {
	getenv   func(string) string
	lookPath func(string) (string, error)
}

var defaultMavenEnv = mavenEnv{getenv: os.Getenv, lookPath: exec.LookPath}

// mavenSettingsFiles returns the settings files Maven uses for the build in
// dir. For a Maven build (maven is true) it reads -s / --settings and -gs /
// --global-settings from .mvn/maven.config and MAVEN_ARGS, and finds the
// global settings of the Maven that runs: the wrapper's distribution, else
// mvn on PATH, else MAVEN_HOME. Other builds use ~/.m2/settings.xml only.
func mavenSettingsFiles(maven bool, dir, home string, env mavenEnv) mavenFiles {
	files := mavenFiles{user: filepath.Join(home, ".m2", "settings.xml"), userDefault: true}
	if !maven {
		return files
	}
	var args []string
	if dir != "" {
		args = append(args, mavenConfigArgs(filepath.Join(dir, ".mvn", "maven.config"))...)
	}
	args = append(args, strings.Fields(env.getenv("MAVEN_ARGS"))...)
	expand := func(p string) string {
		p = strings.ReplaceAll(p, "${maven.multiModuleProjectDirectory}", dir)
		p = strings.ReplaceAll(p, "${session.rootDirectory}", dir)
		p = strings.ReplaceAll(p, "${user.home}", home)
		if !filepath.IsAbs(p) && dir != "" {
			p = filepath.Join(dir, p)
		}
		return filepath.Clean(p)
	}
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "--") {
			// Short options take their value as the next argument only.
			name, value, hasValue = args[i], "", false
		}
		if !hasValue && i+1 < len(args) {
			value = args[i+1]
		}
		switch name {
		case "-s", "--settings":
			if value != "" {
				files.user, files.userDefault = expand(value), false
			}
		case "-gs", "--global-settings":
			if value != "" {
				files.global = expand(value)
			}
		default:
			continue
		}
		if !hasValue {
			i++
		}
	}
	if files.global == "" {
		files.global = globalSettings(dir, home, env)
	}
	return files
}

// mavenConfigArgs splits .mvn/maven.config into arguments: one or more per
// line, separated by white space, as Maven 3 reads it.
func mavenConfigArgs(file string) []string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var args []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		args = append(args, strings.Fields(line)...)
	}
	return args
}

// globalSettings returns conf/settings.xml of the Maven installation the
// build runs, or "" if none is found.
func globalSettings(dir, home string, env mavenEnv) string {
	if dir != "" {
		if _, err := os.Stat(filepath.Join(dir, ".mvn", "wrapper", "maven-wrapper.properties")); err == nil && hasWrapperScript(dir) {
			return wrapperGlobalSettings(dir, home, env)
		}
	}
	if bin, err := env.lookPath("mvn"); err == nil {
		if real, err := filepath.EvalSymlinks(bin); err == nil {
			bin = real
		}
		base := filepath.Dir(filepath.Dir(bin))
		// Homebrew's mvn starts libexec/bin/mvn.
		for _, conf := range []string{filepath.Join(base, "conf", "settings.xml"), filepath.Join(base, "libexec", "conf", "settings.xml")} {
			if isFile(conf) {
				return conf
			}
		}
	}
	for _, v := range []string{"MAVEN_HOME", "M2_HOME"} {
		if h := env.getenv(v); h != "" {
			if conf := filepath.Join(h, "conf", "settings.xml"); isFile(conf) {
				return conf
			}
		}
	}
	return ""
}

func hasWrapperScript(dir string) bool {
	return isFile(filepath.Join(dir, "mvnw")) || isFile(filepath.Join(dir, "mvnw.cmd"))
}

// wrapperGlobalSettings finds conf/settings.xml of the distribution that
// .mvn/wrapper/maven-wrapper.properties names, in the wrapper's cache.
func wrapperGlobalSettings(dir, home string, env mavenEnv) string {
	data, err := os.ReadFile(filepath.Join(dir, ".mvn", "wrapper", "maven-wrapper.properties"))
	if err != nil {
		return ""
	}
	props := parseProperties(string(data))
	dist := props["distributionUrl"]
	if dist == "" {
		return ""
	}
	name := strings.TrimSuffix(strings.TrimSuffix(path.Base(dist), ".zip"), ".tar.gz") // apache-maven-3.9.9-bin
	unpacked := strings.TrimSuffix(name, "-bin")                                       // apache-maven-3.9.9
	cache := env.getenv("MAVEN_USER_HOME")
	if cache == "" {
		cache = filepath.Join(home, ".m2")
	}
	dists := filepath.Join(cache, "wrapper", "dists")
	// Wrapper 3.3 unpacks to <name>/<hash>/; older ones to <name>-bin/<hash>/<name>/.
	for _, pattern := range []string{
		filepath.Join(dists, unpacked, "*", "conf", "settings.xml"),
		filepath.Join(dists, name, "*", unpacked, "conf", "settings.xml"),
	} {
		if m, _ := filepath.Glob(pattern); len(m) > 0 {
			return m[0]
		}
	}
	return ""
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}
