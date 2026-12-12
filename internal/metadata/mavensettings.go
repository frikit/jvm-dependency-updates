package metadata

import (
	"bufio"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
)

// mavenFiles are the settings files Maven reads for a build: the global
// settings of the Maven installation and the user settings, which win.
type mavenFiles struct {
	global, user string
	// userDefault is true when user is ~/.m2/settings.xml (no -s).
	userDefault bool
	// userFrom and globalFrom say where -s and -gs were found: fromConfig
	// or fromArgs; "" when the option was not given.
	userFrom, globalFrom string
	// args are the -s and -gs options of MAVEN_ARGS that decided the files,
	// with absolute paths; rest is MAVEN_ARGS without any -s or -gs option.
	args []string
	rest string
}

// Where a settings option was found.
const (
	fromConfig = ".mvn/maven.config"
	fromArgs   = "MAVEN_ARGS"
)

// mavenEnv is what mavenSettingsFiles reads from the environment; tests
// replace it.
type mavenEnv struct {
	getenv   func(string) string
	lookPath func(string) (string, error)
	goos     string
}

var defaultMavenEnv = mavenEnv{getenv: os.Getenv, lookPath: exec.LookPath, goos: runtime.GOOS}

// MavenSettings says which settings files Maven uses for a build and how
// they were named. jvmup reads the same files for its own lookups.
type MavenSettings struct {
	// User is the user settings file: the one -s names, else
	// ~/.m2/settings.xml (UserFrom is then "").
	User string
	// Global is the file -gs names, else conf/settings.xml of the Maven
	// that runs the build (GlobalFrom is then ""), or "" if none is found.
	Global string
	// UserFrom and GlobalFrom name where the option was found:
	// ".mvn/maven.config" or "MAVEN_ARGS"; "" when it was not given.
	UserFrom, GlobalFrom string
	// Args are the -s and -gs options from MAVEN_ARGS, with absolute
	// paths, to pass on Maven's command line: Maven before 3.9 ignores
	// MAVEN_ARGS. Options from .mvn/maven.config are not repeated: every
	// Maven since 3.3.1 reads that file itself.
	Args []string
	// MavenArgs is MAVEN_ARGS without its -s and -gs options, to put in
	// Maven's environment in place of MAVEN_ARGS when Args is not empty, so
	// that Maven 3.9 and later do not see an option twice: Maven keeps the
	// first value of an option, and MAVEN_ARGS comes first.
	MavenArgs string
}

// FindMavenSettings returns the settings files of the Maven build in dir,
// as mavenSettingsFiles finds them for jvmup's lookups.
func FindMavenSettings(dir, home string) MavenSettings {
	f := mavenSettingsFiles(true, dir, home, defaultMavenEnv)
	return MavenSettings{User: f.user, Global: f.global, UserFrom: f.userFrom, GlobalFrom: f.globalFrom, Args: f.args, MavenArgs: f.rest}
}

// mavenSettingsFiles returns the settings files Maven uses for the build in
// dir. For a Maven build (maven is true) it reads -s / --settings and -gs /
// --global-settings from .mvn/maven.config and MAVEN_ARGS, and finds the
// global settings of the Maven that runs: the wrapper's distribution, else
// mvn on PATH, else MAVEN_HOME. Other builds use ~/.m2/settings.xml only.
//
// As in Maven, MAVEN_ARGS (part of the command line) wins over
// .mvn/maven.config, and within one source the first option wins.
func mavenSettingsFiles(maven bool, dir, home string, env mavenEnv) mavenFiles {
	files := mavenFiles{user: filepath.Join(home, ".m2", "settings.xml"), userDefault: true}
	if !maven {
		return files
	}
	expand := func(p string) string {
		p = strings.ReplaceAll(p, "${maven.multiModuleProjectDirectory}", dir)
		p = strings.ReplaceAll(p, "${session.rootDirectory}", dir)
		p = strings.ReplaceAll(p, "${user.home}", home)
		if !filepath.IsAbs(p) && dir != "" {
			p = filepath.Join(dir, p)
		}
		return filepath.Clean(p)
	}
	var config []argToken
	if dir != "" {
		for _, a := range mavenConfigArgs(filepath.Join(dir, ".mvn", "maven.config")) {
			config = append(config, argToken{a, a})
		}
	}
	cfg := settingsOptions(config)
	args := splitMavenArgs(env.getenv("MAVEN_ARGS"), env.goos)
	cli := settingsOptions(args)
	if cfg.user != "" {
		files.user, files.userDefault, files.userFrom = expand(cfg.user), false, fromConfig
	}
	if cfg.global != "" {
		files.global, files.globalFrom = expand(cfg.global), fromConfig
	}
	if cli.user != "" {
		files.user, files.userDefault, files.userFrom = expand(cli.user), false, fromArgs
		files.args = append(files.args, "-s", files.user)
	}
	if cli.global != "" {
		files.global, files.globalFrom = expand(cli.global), fromArgs
		files.args = append(files.args, "-gs", files.global)
	}
	var rest []string
	for i, a := range args {
		if !cli.used[i] {
			rest = append(rest, a.raw)
		}
	}
	files.rest = strings.Join(rest, " ")
	if files.global == "" {
		files.global = globalSettings(dir, home, env)
	}
	return files
}

// mavenSecurityFile returns the settings-security.xml that holds Maven's
// master password: the settings.security system property, else
// ~/.m2/settings-security.xml. For a Maven build the property is read from
// -D options in .mvn/jvm.config, MAVEN_OPTS, .mvn/maven.config and
// MAVEN_ARGS, a later source winning and, within one, the last option
// (checked with Maven 3.10.3). As in plexus-sec-dispatcher, a leading ~ is
// the home directory. Other builds use the default file.
func mavenSecurityFile(maven bool, dir, home string, env mavenEnv) string {
	file := filepath.Join(home, ".m2", "settings-security.xml")
	if !maven {
		return file
	}
	jvm := map[string]jvmProperty{}
	if dir != "" {
		if data, err := os.ReadFile(filepath.Join(dir, ".mvn", "jvm.config")); err == nil {
			// The mvn script joins the lines and expands
			// ${MAVEN_PROJECTBASEDIR}.
			text := strings.NewReplacer("${MAVEN_PROJECTBASEDIR}", dir, "$MAVEN_PROJECTBASEDIR", dir).Replace(string(data))
			addJVMProperties(jvm, jvmArgs(text), "")
		}
	}
	addJVMProperties(jvm, jvmArgs(env.getenv("MAVEN_OPTS")), "")
	p, ok := jvm["settings.security"]
	property := p.value
	var cli []string
	if dir != "" {
		cli = mavenConfigArgs(filepath.Join(dir, ".mvn", "maven.config"))
	}
	for _, a := range splitMavenArgs(env.getenv("MAVEN_ARGS"), env.goos) {
		cli = append(cli, a.value)
	}
	if v, set := defineOption(cli, "settings.security"); set {
		property, ok = v, true
	}
	if !ok {
		return file
	}
	if rest, found := strings.CutPrefix(property, "~"); found {
		return home + rest
	}
	return property
}

// defineOption returns the value the last of Maven's -D / --define options
// in args gives the property name.
func defineOption(args []string, name string) (string, bool) {
	var value string
	var found bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		var def string
		switch {
		case a == "-D" || a == "--define":
			if i+1 >= len(args) {
				continue
			}
			i++
			def = args[i]
		case strings.HasPrefix(a, "--define="):
			def = a[len("--define="):]
		case strings.HasPrefix(a, "-D"):
			def = a[2:]
		default:
			continue
		}
		k, v, hasValue := strings.Cut(def, "=")
		if k != name {
			continue
		}
		if !hasValue {
			v = "true"
		}
		value, found = v, true
	}
	return value, found
}

// argToken is one argument: its value and its text as written.
type argToken struct{ value, raw string }

// splitMavenArgs splits MAVEN_ARGS into arguments as the mvn script does:
// at white space, and on Windows (mvn.cmd puts MAVEN_ARGS on the java
// command line) also honouring double quotes, which group and are removed.
func splitMavenArgs(s, goos string) []argToken {
	if goos != "windows" {
		var args []argToken
		for _, f := range strings.Fields(s) {
			args = append(args, argToken{f, f})
		}
		return args
	}
	var args []argToken
	var value strings.Builder
	start, quoted, in := 0, false, false
	for i, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			if !in {
				start, in = i, true
			}
		case (r == ' ' || r == '\t') && !quoted:
			if in {
				args = append(args, argToken{value.String(), s[start:i]})
				value.Reset()
				in = false
			}
		default:
			if !in {
				start, in = i, true
			}
			value.WriteRune(r)
		}
	}
	if in {
		args = append(args, argToken{value.String(), s[start:]})
	}
	return args
}

// options are the settings options found in one source of arguments: the
// first -s and -gs values, and which arguments are settings options or
// their values.
type options struct {
	user, global string
	used         []bool
}

func settingsOptions(args []argToken) options {
	o := options{used: make([]bool, len(args))}
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(args[i].value, "=")
		if !strings.HasPrefix(name, "--") {
			// Short options take their value as the next argument only.
			name, value, hasValue = args[i].value, "", false
		}
		var target *string
		switch name {
		case "-s", "--settings":
			target = &o.user
		case "-gs", "--global-settings":
			target = &o.global
		default:
			continue
		}
		if !hasValue {
			if i+1 >= len(args) {
				continue
			}
			value = args[i+1].value
			o.used[i+1] = true
		}
		o.used[i] = true
		if *target == "" {
			*target = value
		}
		if !hasValue {
			i++
		}
	}
	return o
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
	props := parseProperties(javaprops.Latin1(data))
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

// MavenInvocation is what Maven reads for a build besides the POM files
// and the settings files: the options of .mvn/maven.config and MAVEN_ARGS,
// and the JVM system properties of .mvn/jvm.config and MAVEN_OPTS.
type MavenInvocation struct {
	// Config are the options of .mvn/maven.config; Args those of
	// MAVEN_ARGS, which come after them on Maven's command line.
	Config, Args []string
	// JVMProperties are the -D options of .mvn/jvm.config and MAVEN_OPTS,
	// a later one winning.
	JVMProperties map[string]string
}

// ReadMavenInvocation reads the options Maven takes for the build in dir.
// Maven 3.9 and later read .mvn/maven.config one option per line, the line
// as written (checked with Maven 3.10.3: "-Da=1 -Db=2" sets a to
// "1 -Db=2"); older versions split it at white space (perLine false).
func ReadMavenInvocation(dir string, perLine bool) MavenInvocation {
	return readMavenInvocation(dir, perLine, defaultMavenEnv)
}

func readMavenInvocation(dir string, perLine bool, env mavenEnv) MavenInvocation {
	var inv MavenInvocation
	file := filepath.Join(dir, ".mvn", "maven.config")
	if perLine {
		if data, err := os.ReadFile(file); err == nil {
			for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
				if line != "" && !strings.HasPrefix(line, "#") {
					inv.Config = append(inv.Config, line)
				}
			}
		}
	} else {
		inv.Config = mavenConfigArgs(file)
	}
	for _, a := range splitMavenArgs(env.getenv("MAVEN_ARGS"), env.goos) {
		inv.Args = append(inv.Args, a.value)
	}
	jvm := map[string]jvmProperty{}
	if data, err := os.ReadFile(filepath.Join(dir, ".mvn", "jvm.config")); err == nil {
		text := strings.NewReplacer("${MAVEN_PROJECTBASEDIR}", dir, "$MAVEN_PROJECTBASEDIR", dir).Replace(string(data))
		addJVMProperties(jvm, jvmArgs(text), "")
	}
	addJVMProperties(jvm, jvmArgs(env.getenv("MAVEN_OPTS")), "")
	inv.JVMProperties = map[string]string{}
	for k, v := range jvm {
		inv.JVMProperties[k] = v.value
	}
	return inv
}
