package metadata

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/version"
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
	// Both are empty for a JAR-based wrapper, which passes MAVEN_CONFIG on
	// itself.
	args []string
	rest string
	// warnings are about what Maven does that jvmup does not: a property
	// cycle in the -D options, on which Maven stops.
	warnings []string
	// envArgs is the variable whose arguments the launcher puts on
	// Maven's command line: MAVEN_ARGS, or MAVEN_CONFIG for a JAR-based
	// wrapper.
	envArgs string
	// unreadable is the .mvn/maven.config Maven reads when it cannot be
	// read, else "": Maven stops on it and reads no settings file (#179).
	unreadable string
}

// Where a settings option was found.
const (
	fromConfig    = ".mvn/maven.config"
	fromArgs      = "MAVEN_ARGS"
	fromConfigEnv = "MAVEN_CONFIG"
)

// mavenEnv is what mavenSettingsFiles reads from the environment; tests
// replace it.
type mavenEnv struct {
	getenv   func(string) string
	lookPath func(string) (string, error)
	goos     string
	// version is the version of the Maven that runs the build, "" if not
	// known: it decides how .mvn/maven.config is split.
	version string
	// java is the version of the Java that Maven runs on, "" if not known
	// (MavenLauncher.Java): Java 8 ignores JDK_JAVA_OPTIONS.
	java string
	// base is the process environment under getenv's rc files, nil when
	// getenv is not read through them (tests).
	base func(string) string
	// lookup is the environment Maven's JVM starts with, telling a
	// variable set empty from one not set, maybe when an rc file may
	// change it in a way jvmup cannot tell (mavenrcLookupOf); nil in
	// tests, where getenv stands for it (jvmEnv).
	lookup func(string) (string, tri)
	// config is true when a JAR-based Maven wrapper (wrapperMain) runs the
	// build: its mvnw starts MavenWrapperMain with MAVEN_CONFIG and its own
	// arguments, so MAVEN_CONFIG is on Maven's command line whatever the
	// Maven version, and MAVEN_ARGS, which only Maven's bin/mvn reads, is
	// not (maven-wrapper 3.3.2) (#54).
	config bool
	// script is that wrapper's mvnw or mvnw.cmd, "" for other launchers: the
	// Unix mvnw finds the base folder from its own folder (baseDir).
	script string
	// shell is getenv with every variable the Unix mvn script's rc files
	// set, exported or not, as its own shell sees them (evalVars); nil when
	// getenv is not read through them. mavenHome is the installation whose
	// bin/mvn runs the build, "" when not known.
	shell     func(string) (string, bool)
	mavenHome string
	// lookupEnv is the process environment as os.LookupEnv reads it, which
	// tells a variable set empty from one not set; nil when base is read
	// as is (tests).
	lookupEnv func(string) (string, bool)
	// rc is what the Unix mvn script's rc files set, read once for the
	// variables they may set in a way jvmup does not read
	// (mavenrc.doubtful); nil when getenv is not read through them.
	rc *mavenrc
}

// jvmEnv is the environment variable name of Maven's JVM and whether it
// is set (yes, no, or maybe when an rc file may change it): Maven makes one
// exported empty a property too (checked with Maven 3.8.8 to 4.0.0-rc-7,
// #168). Without lookup, a variable getenv gives empty is taken as not set.
func (e mavenEnv) jvmEnv(name string) (string, tri) {
	if e.lookup != nil {
		return e.lookup(name)
	}
	v := e.getenv(name)
	return v, triOf(v != "")
}

// envArgs returns the arguments Maven's launcher puts on Maven's command
// line from the environment, run in dir, and the variable they come from:
// MAVEN_CONFIG for a JAR-based wrapper, else MAVEN_ARGS, which the mvn
// script of Maven 3.9 and later adds (none for an earlier Maven).
func (e mavenEnv) envArgs(dir string) ([]argToken, string) {
	if e.config {
		return e.splitEnvArgs(e.getenv("MAVEN_CONFIG"), dir), fromConfigEnv
	}
	if !readsMavenArgs(e.version) {
		return nil, fromArgs
	}
	return e.splitEnvArgs(e.getenv("MAVEN_ARGS"), dir), fromArgs
}

// splitEnvArgs splits MAVEN_ARGS, or MAVEN_CONFIG for a JAR-based wrapper,
// as the launcher run in dir puts it on Maven's command line, and as Maven
// 3 then reads it: the mvn script of Maven 3.10.1 and later 3.x parses
// quotes in MAVEN_ARGS, earlier ones, Maven 4.0.0-rc-7's and the wrapper's
// mvnw (maven-wrapper 3.3.2, $MAVEN_CONFIG) split at white space (checked
// with the scripts of Maven 3.9.16, 3.10.0, 3.10.1, 3.10.3 and 4.0.0-rc-7,
// and with Maven 3.9.9 and 3.10.3: MAVEN_ARGS='-s "/a b/s.xml"') (#70).
// Where the Unix script of Maven 3 or 4 or the wrapper splits at white
// space, the variable is unquoted, so the shell also expands file name
// patterns in it, against dir (globArgs); 3.10.1's parser does not. Maven 3 then
// runs every argument through CleanArgument (cleanTokens) (observed with
// Maven 3.9.9 and 3.10.3) (#97).
//
// Maven 4's Unix script puts MAVEN_ARGS unquoted on java's command line, so
// it is split at white space and its file name patterns expanded too, except
// in 4.0.0-rc-4 and rc-5, whose script builds the command as a string with
// MAVEN_ARGS in it and runs it with eval: the shell parses MAVEN_ARGS as it
// parses a command line, quotes, backslashes and $NAME included
// (evalArgs) (the scripts of 4.0.0-alpha-2 to rc-7; observed with rc-3, rc-5
// and rc-7 running a java that printed its arguments) (#115).
func (e mavenEnv) splitEnvArgs(s, dir string) []argToken {
	quotes := !e.config && parsesQuotes(e.version)
	maven3 := e.version == "" || version.Compare(e.version, "4.0.0-alpha-1") < 0
	if e.evals() {
		return e.evalScript(s, dir).args.args
	}
	args := splitMavenArgs(s, e.goos, quotes)
	if e.goos != "windows" && !quotes {
		args = globArgs(args, dir)
	}
	if maven3 {
		args = cleanTokens(args)
	}
	return args
}

// evalsMavenArgs reports whether the Unix mvn script of the Maven version
// runs MAVEN_ARGS through eval: 4.0.0-rc-4 and rc-5.
func evalsMavenArgs(mavenVersion string) bool {
	return mavenVersion == "4.0.0-rc-4" || mavenVersion == "4.0.0-rc-5"
}

// evals reports whether the launcher puts MAVEN_ARGS through the mvn
// script's eval (evalsMavenArgs).
func (e mavenEnv) evals() bool {
	return e.goos != "windows" && !e.config && evalsMavenArgs(e.version)
}

// evalVars are the variables the mvn script's shell holds when its eval
// expands MAVEN_ARGS for the build in dir: those its rc files set, exported
// or not (e.shell), over the environment, and the script's own, which it
// sets after reading them (the scripts of rc-4 and rc-5; observed with
// them running a java that printed its arguments) (#132, #144):
//
//   - MAVEN_PROJECTBASEDIR, the nearest folder at or above dir with a .mvn
//     folder, else dir (find_maven_basedir, which does not read
//     MAVEN_BASEDIR);
//   - MAVEN_HOME, CLASSWORLDS_CONF ($MAVEN_HOME/bin/m2.conf) and
//     LAUNCHER_JAR ($MAVEN_HOME/boot/plexus-classworlds-*.jar), when the
//     script is known (e.mavenHome);
//   - JAVACMD, $JAVA_HOME/jre/sh/java when it can run, else
//     $JAVA_HOME/bin/java, and without JAVA_HOME the java on PATH;
//   - LAUNCHER_CLASS, MAVEN_MAIN_CLASS (unless set), cygwin and mingw;
//   - MAVEN_OPTS with the text the script adds from .mvn/jvm.config
//     (evalConfig): rc-4 and rc-5 add a space and that text, rc-6 and rc-7
//     the text, after a space when MAVEN_OPTS is not empty (#177).
//
// The other variables the script sets as it runs (PRG, saveddir, cmd,
// arg) and MAVEN_OPTS with a .mvn/jvm.config whose text jvmup does not
// know are not known.
func (e mavenEnv) evalVars(dir string) shellVars {
	get := func(name string) (string, bool) {
		if e.shell != nil {
			return e.shell(name)
		}
		v := e.getenv(name)
		return v, v != ""
	}
	return func(name string) (string, bool, bool) {
		home := e.mavenHome
		switch name {
		case "MAVEN_PROJECTBASEDIR":
			if dir != "" {
				return projectBaseDir(dir), true, true
			}
		case "MAVEN_HOME", "CLASSWORLDS_CONF", "LAUNCHER_JAR":
			switch {
			case home == "":
				return "", false, false
			case name == "CLASSWORLDS_CONF":
				return home + "/bin/m2.conf", true, true
			case name == "LAUNCHER_JAR":
				pattern := home + "/boot/plexus-classworlds-*.jar"
				if jars, _ := filepath.Glob(globQuote(home) + "/boot/plexus-classworlds-*.jar"); len(jars) > 0 {
					return strings.Join(jars, " "), true, true
				}
				return pattern, true, true
			}
			return home, true, true
		case "JAVACMD":
			if java, _ := get("JAVA_HOME"); java != "" {
				if executable(java + "/jre/sh/java") {
					return java + "/jre/sh/java", true, true
				}
				return java + "/bin/java", true, true
			}
			path, _ := get("PATH")
			for _, d := range filepath.SplitList(path) {
				if d == "" {
					d = "."
				}
				if executable(d + "/java") {
					return d + "/java", true, true
				}
			}
			return "", false, false
		case "LAUNCHER_CLASS":
			return "org.codehaus.plexus.classworlds.launcher.Launcher", true, true
		case "MAVEN_MAIN_CLASS":
			if v, _ := get(name); v != "" {
				return v, true, true
			}
			return "org.apache.maven.cling.MavenCling", true, true
		case "cygwin", "mingw":
			return "false", true, true
		case "MAVEN_OPTS":
			v, _ := get(name)
			text, known, found := e.evalConfig(dir)
			switch {
			case dir == "" || !known:
				return "", false, false
			case e.version == "4.0.0-rc-4" || e.version == "4.0.0-rc-5":
				// MAVEN_OPTS="$MAVEN_OPTS `concat_lines ...`"
				return v + " " + text, true, true
			case found && text != "" && v != "":
				return v + " " + text, true, true
			case found && text != "":
				return text, true, true
			}
			return v, true, true
		case "PRG", "saveddir", "cmd", "arg", "ls", "link":
			return "", false, false
		}
		// A variable a line of the rc files that jvmup does not read may
		// set has a value only the shell knows (#164).
		if e.rc != nil && e.rc.maybe[name] {
			return "", false, false
		}
		v, set := get(name)
		return v, set, true
	}
}

// projectBaseDir is the mvn script's MAVEN_PROJECTBASEDIR for the build
// in dir: the nearest folder at or above it with a .mvn folder, else dir.
func projectBaseDir(dir string) string {
	if d := mvnFolder(dir); d != "" {
		return d
	}
	return filepath.Clean(dir)
}

// executable reports whether path is a file the shell's [ -x ] holds.
func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// evalOutcome tells how the mvn script's eval reads MAVEN_OPTS,
// .mvn/jvm.config, MAVEN_DEBUG_OPTS and, with MAVEN_ARGS s, MAVEN_ARGS.
// stop is the first expansion on which it stops, and in the variable (or
// file) named by in: one the shell reports as a "bad substitution", such as
// ${session.topDirectory}, or a ${NAME:?word} whose NAME is not set; the
// script then exits before Maven starts (observed with the scripts of rc-4
// to rc-7, also for MAVEN_OPTS and .mvn/jvm.config) (#132, #144, #164,
// #177); empty when there is none. whole is set when s must stay as
// written: a word jvmup keeps as written follows an assignment (evalArgs)
// (#154). All are zero when eval does not run.
func (e mavenEnv) evalOutcome(s, dir string) (stop evalStop, in string, whole bool) {
	if !e.evalsOpts() {
		return evalStop{}, "", false
	}
	m := e.evalScript(s, dir)
	return m.stop, m.stopIn, m.args.whole
}

// fromJVMConfig names .mvn/jvm.config as the source of an option.
const fromJVMConfig = ".mvn/jvm.config"

// mavenEval is what the eval of the mvn script of rc-4 to rc-7 makes of
// the variables on its command line, in their order there: MAVEN_OPTS,
// with the text of .mvn/jvm.config after it (evalConfig), MAVEN_DEBUG_OPTS,
// then, for rc-4 and rc-5, MAVEN_ARGS (#164, #177). The variables a word
// assigns (${NAME:=word}) hold for the words after it, also in a later
// variable (observed with the scripts of rc-4 and rc-5 under macOS's sh and
// dash, running a java that printed its arguments: MAVEN_OPTS='-Dx=${U:=a}'
// MAVEN_ARGS='-s $U.xml' gives -s a.xml, and so do MAVEN_DEBUG_OPTS and a
// line -Dj=${U:=c} of .mvn/jvm.config, whose next line -Di=$U gives c; a
// MAVEN_ARGS assignment does not reach MAVEN_OPTS).
type mavenEval struct {
	opts, config, debug, args evalResult
	// configUnread is set when jvmup does not know the text the script
	// gives the eval from .mvn/jvm.config (configText): config then holds
	// the file's words as written, cut at #, their values known only when
	// plain (plainWord).
	configUnread bool
	// stop is the first expansion on which the shell stops (evalOutcome),
	// stopIn the variable or file that holds it.
	stop   evalStop
	stopIn string
	// maybe are the variables (MAVEN_OPTS, MAVEN_DEBUG_OPTS, MAVEN_ARGS)
	// whose text an rc file may set in a way jvmup does not read, as
	// MAVEN_ARGS="-Dp=$P" after P=$(...), and anyDoubt those a line that
	// may set any variable may have set (a sourced file jvmup does not read,
	// eval): the eval may give any option in them a value jvmup does not
	// know (#164).
	maybe, anyDoubt map[string]bool
}

// evalScript reads the variables of the eval of the mvn script for the
// build in dir (mavenEval), with mavenArgs as MAVEN_ARGS, which only the
// scripts of rc-4 and rc-5 put through it.
func (e mavenEnv) evalScript(mavenArgs, dir string) mavenEval {
	st := newEvalState(e.evalVars(dir))
	if e.rc != nil && e.rc.any {
		// After a line that may set any variable (. file, eval), jvmup
		// reads the variables as the lines it reads leave them, but a value
		// made from one may not be the shell's (#164).
		st.doubtful = func(name string) bool { return e.rc.doubtful(name) && !scriptVariables[name] }
	}
	var m mavenEval
	if e.rc != nil {
		m.maybe, m.anyDoubt = map[string]bool{}, map[string]bool{}
		for _, name := range []string{"MAVEN_OPTS", "MAVEN_DEBUG_OPTS", "MAVEN_ARGS"} {
			m.maybe[name] = e.rc.maybe[name]
			m.anyDoubt[name] = e.rc.any && !e.rc.certain[name]
		}
	}
	m.opts = st.eval(e.shellValue("MAVEN_OPTS"), dir)
	if text, known, found := e.evalConfig(dir); found && known {
		m.config = st.eval(text, dir)
	} else if found {
		m.config, m.configUnread = unreadConfig(projectBaseDir(dir)), true
		for _, a := range m.config.args {
			for _, s := range assignment.FindAllStringSubmatch(a.raw, -1) {
				st.unknown[s[1]] = true
			}
		}
	}
	m.debug = st.eval(e.shellValue("MAVEN_DEBUG_OPTS"), dir)
	if e.evals() {
		m.args = st.eval(mavenArgs, dir)
	}
	for _, v := range []struct {
		r    evalResult
		name string
	}{{m.opts, "MAVEN_OPTS"}, {m.config, fromJVMConfig}, {m.debug, "MAVEN_DEBUG_OPTS"}, {m.args, "MAVEN_ARGS"}} {
		if v.r.stop.text != "" {
			m.stop, m.stopIn = v.r.stop, v.name
			// A variable that a line of the rc files jvmup does not read
			// may set (an if block, eval) may not hold the word the shell
			// stops on: the stop is then not certain (#177).
			m.stop.doubtful = m.stop.doubtful || m.maybe[v.name] || m.anyDoubt[v.name]
			break
		}
	}
	return m
}

// stops says whether the mvn script stops on stop for certain: "may stop"
// when a variable jvmup does not know decides it (evalStop.doubtful).
func stops(stop evalStop) string {
	if stop.doubtful {
		return "may stop before Maven starts, unless a line of the rc files that jvmup does not read changes the text it stops on"
	}
	return "stops before Maven starts"
}

// unreadConfig is the words of .mvn/jvm.config in base, each line cut at
// its first #, as the eval of rc-4 to rc-7 gets them when jvmup does not
// know the text (configText): a word of plain characters as written, any
// other kept as written, its value not known (observed with the scripts of
// rc-4 and rc-5 under macOS's sh and dash, running a java that printed its
// arguments: -Dk.secret=abcdef#ghi gives -Dk.secret=abcdef, and rc-5 gives
// -Dp=ab&cd for -Dp=ab\&cd, where rc-4's xargs drops the \ and the eval runs
// cd as a command) (#164).
func unreadConfig(base string) evalResult {
	var r evalResult
	data, _ := os.ReadFile(filepath.Join(base, ".mvn", "jvm.config"))
	for _, line := range strings.FieldsFunc(string(data), func(r rune) bool { return r == '\n' || r == '\r' }) {
		line, _, _ = strings.Cut(line, "#")
		for _, w := range strings.Fields(line) {
			r.args = append(r.args, argToken{w, w})
			r.kept = append(r.kept, !plainWord(w))
			r.doubtful = append(r.doubtful, false)
		}
	}
	return r
}

// scriptVariables are the variables the mvn script of rc-4 to rc-7 sets
// itself after it reads its rc files (evalVars).
var scriptVariables = map[string]bool{"MAVEN_PROJECTBASEDIR": true, "MAVEN_HOME": true, "CLASSWORLDS_CONF": true, "LAUNCHER_JAR": true,
	"LAUNCHER_CLASS": true, "cygwin": true, "mingw": true}

// shellValue is the value of the variable name in the mvn script's shell:
// as its rc files leave it (e.shell), else in the environment.
func (e mavenEnv) shellValue(name string) string {
	if e.shell != nil {
		v, _ := e.shell(name)
		return v
	}
	return e.getenv(name)
}

// jvmWords are the JVM options r gives: a word jvmup evaluated as the eval
// gives it, one it kept as written split as the JVM options of a command
// line (jvmArgs).
func (r evalResult) jvmWords() []string {
	var out []string
	for i, a := range r.args {
		if r.kept[i] {
			out = append(out, jvmArgs(a.raw)...)
		} else {
			out = append(out, a.value)
		}
	}
	return out
}

// mavenOptsArgs are the options MAVEN_OPTS gives Maven's JVM: split as the
// JVM options of a command line (jvmArgs), and for the mvn script of rc-4
// to rc-7, whose eval reads MAVEN_OPTS as rc-4 and rc-5 read MAVEN_ARGS, as
// that eval gives them (evalScript; observed: '"-Dz=a b" -Dw=$HOME' gives
// -Dz=a b and HOME's value), a word jvmup does not evaluate as written
// (#164, #177).
func (e mavenEnv) mavenOptsArgs(dir string) []string {
	if !e.evalsOpts() {
		return jvmArgs(e.getenv("MAVEN_OPTS"))
	}
	return e.evalScript("", dir).opts.jvmWords()
}

// addMavenJVMOptions adds to props the -D options .mvn/jvm.config,
// MAVEN_OPTS and MAVEN_DEBUG_OPTS give the JVM of the Maven that runs the
// build in dir, named by their source, in the order its
// launcher puts them on java's command line, so that the later wins, as in
// java (-Dp=a -Dp=b gives b): the mvn script of Maven 3 puts
// .mvn/jvm.config first (MAVEN_OPTS="<jvm.config> $MAVEN_OPTS" in 3.10.3),
// those of Maven 4 put MAVEN_OPTS first (the mvn and mvn.cmd scripts of
// 4.0.0-alpha-13, beta-5, rc-3, rc-4, rc-5 and rc-7) (#164). A JAR-based
// wrapper, which reads the file itself, keeps the file first, as before.
// Every launcher puts MAVEN_DEBUG_OPTS after them (the mvn and mvn.cmd
// scripts of Maven 3.8.8, 3.9.9, 3.9.16, 3.10.3, 4.0.0-alpha-13 and rc-3 to
// rc-7, and maven-wrapper 3.3.2's mvnw and mvnw.cmd), read as MAVEN_OPTS is
// (#177). The scripts of rc-4 to rc-7 give all three as their eval does
// (evalScript), which also cuts the lines of .mvn/jvm.config at #.
func (e mavenEnv) addMavenJVMOptions(props map[string]jvmProperty, dir string) {
	if e.evalsOpts() {
		m := e.evalScript("", dir)
		addJVMProperties(props, m.opts.jvmWords(), "MAVEN_OPTS")
		addJVMProperties(props, m.config.jvmWords(), fromJVMConfig)
		addJVMProperties(props, m.debug.jvmWords(), "MAVEN_DEBUG_OPTS")
		return
	}
	maven4 := !e.config && e.version != "" && version.Compare(e.version, "4.0.0-alpha-1") >= 0
	config := func() {
		text, ok := jvmConfig(dir, e)
		switch {
		case !ok:
		case e.goos != "windows" && !maven4:
			// The Unix mvn script of Maven 3 and the JAR-based wrapper's
			// mvnw join the lines with tr and put them on java's command
			// line unquoted: the shell splits them at white space and keeps
			// their quotes (-Dx="a" gives the value "a": read from the
			// scripts of Maven 3.8.8, 3.9.9 and 3.10.3 and maven-wrapper
			// 3.3.2's mvnw, and observed with 3.9.9's under sh and dash
			// running a java that printed its arguments) (#188).
			addJVMProperties(props, strings.Fields(text), fromJVMConfig)
		default:
			addJVMProperties(props, jvmArgs(text), fromJVMConfig)
		}
	}
	if !maven4 {
		config()
	}
	addJVMProperties(props, e.mavenOptsArgs(dir), "MAVEN_OPTS")
	if maven4 {
		config()
	}
	addJVMProperties(props, jvmArgs(e.shellValue("MAVEN_DEBUG_OPTS")), "MAVEN_DEBUG_OPTS")
}

// evalDefine is a -D option the eval of the mvn script gives Maven's JVM
// (MAVEN_OPTS, .mvn/jvm.config, MAVEN_DEBUG_OPTS) or Maven (MAVEN_ARGS,
// also -D name=value and --define): its name and value, the variable it is
// in, and whether jvmup knows them; for a word jvmup kept as written, name
// and value are its text without quotes and backslashes, and raw the value
// as written. doubt is set when jvmup reads a value but a line of the rc
// files that may set any variable may have changed it (mavenEval.anyDoubt).
type evalDefine struct {
	name, value, from string
	known, doubt      bool
	raw               string
}

// defines lists the -D options of m's variables.
func (m mavenEval) defines() []evalDefine {
	var out []evalDefine
	for _, v := range []struct {
		r     evalResult
		from  string
		maven bool
	}{{m.opts, "MAVEN_OPTS", false}, {m.config, fromJVMConfig, false}, {m.debug, "MAVEN_DEBUG_OPTS", false}, {m.args, "MAVEN_ARGS", true}} {
		// The script adds the text of .mvn/jvm.config itself, after the rc
		// files ran: no rc file sets it.
		from := v.from
		word := func(i int) (string, bool, bool) {
			if v.r.kept[i] {
				return unquoted(v.r.args[i].raw), false, false
			}
			doubt := v.r.doubtful[i] || m.anyDoubt[from]
			return v.r.args[i].value, !doubt && !m.maybe[from], doubt && !m.maybe[from]
		}
		for i := 0; i < len(v.r.args); i++ {
			w, known, doubt := word(i)
			raw := v.r.args[i].raw
			def, ok := strings.CutPrefix(w, "-D")
			if v.maven {
				var inline bool
				if def, inline, ok = mavenOption(w, "D", "define"); ok && !inline {
					if i+1 >= len(v.r.args) {
						continue
					}
					i++
					var k, d bool
					def, k, d = word(i)
					known, doubt, raw = known && k, doubt || d, v.r.args[i].raw
				}
			}
			if !ok {
				continue
			}
			name, value, _ := strings.Cut(def, "=")
			d := evalDefine{name: name, value: value, from: v.from, known: known, doubt: doubt && !known}
			if !known {
				d.raw = rawValue(raw, name)
			}
			out = append(out, d)
		}
	}
	return out
}

// plainWord reports whether the shell reads w as written: it holds only
// letters, digits, characters from U+0080 on and -_.,:/@%+=^.
func plainWord(w string) bool {
	for i := 0; i < len(w); i++ {
		c := w[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80 || strings.IndexByte("-_.,:/@%+=^", c) >= 0) {
			return false
		}
	}
	return true
}

// rawValue is the value of the -D option name in the word raw as written:
// what follows "name=", else the first =.
func rawValue(raw, name string) string {
	if i := strings.Index(raw, name+"="); i >= 0 {
		return raw[i+len(name)+1:]
	}
	_, v, _ := strings.Cut(raw, "=")
	return v
}

// unquoted is the text of a shell word without its quotes and backslashes.
func unquoted(s string) string {
	return strings.NewReplacer(`"`, "", `'`, "", `\`, "").Replace(s)
}

// badSubstitution reports whether the shell refuses ${text} with "bad
// substitution": text is empty, or a name followed by what no parameter
// expansion allows, such as Maven's ${session.topDirectory} (observed with
// the sh of macOS running the scripts of Maven 4.0.0-rc-4 and rc-5; dash
// refuses them too) (#132).
func badSubstitution(text string) bool {
	if text == "" {
		return true
	}
	name := strings.TrimPrefix(text, "#")
	n := 0
	for n < len(name) && (name[n] == '_' || 'a' <= name[n] && name[n] <= 'z' || 'A' <= name[n] && name[n] <= 'Z' || n > 0 && '0' <= name[n] && name[n] <= '9') {
		n++
	}
	return n > 0 && n < len(name) && strings.IndexByte(":-=?+%#/^,[@", name[n]) < 0
}

// names are the arguments the field f stands for: with a pattern, the
// files it names against dir, sorted, without those that start with a dot
// where the pattern does not; else, or when it names none, its value.
func (f shellField) names(dir string) []string {
	if !f.glob {
		return []string{f.value}
	}
	pattern := f.pattern
	abs := filepath.IsAbs(f.value)
	if !abs {
		pattern = filepath.Join(globQuote(dir), pattern)
	}
	matches, _ := filepath.Glob(pattern)
	matches = slices.DeleteFunc(matches, func(m string) bool { return dotHidden(pattern, m) })
	if len(matches) == 0 {
		return []string{f.value}
	}
	if !abs {
		for i, m := range matches {
			if rel, err := filepath.Rel(dir, m); err == nil {
				matches[i] = rel
			}
		}
	}
	return matches
}

// globQuote quotes the file name pattern characters of path for
// filepath.Glob.
func globQuote(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case strings.IndexByte("*?[", c) >= 0:
			b.WriteString("[" + string(c) + "]")
		case c == '\\' && runtime.GOOS != "windows":
			b.WriteString(`\\`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// shellQuote quotes s for the shell: in single quotes, each single quote of
// s closing them, escaped with a backslash, and opening them again.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// globArgs expands the file name patterns (*, ? and [...]) in args as sh
// does for an unquoted variable, against dir: a word that names files
// becomes their names, sorted, without those that start with a dot where
// the pattern does not, and stays as written when it names none.
func globArgs(args []argToken, dir string) []argToken {
	var out []argToken
	for _, a := range args {
		if !strings.ContainsAny(a.value, "*?[") {
			out = append(out, a)
			continue
		}
		// sh negates a class with [!...], filepath.Match with [^...].
		pattern := strings.ReplaceAll(a.value, "[!", "[^")
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(dir, pattern)
		}
		matches, _ := filepath.Glob(pattern)
		matches = slices.DeleteFunc(matches, func(m string) bool { return dotHidden(pattern, m) })
		if len(matches) == 0 {
			out = append(out, a)
			continue
		}
		for _, m := range matches {
			if !filepath.IsAbs(a.value) {
				if rel, err := filepath.Rel(dir, m); err == nil {
					m = rel
				}
			}
			// Each name stands for itself: -s may take the first and leave
			// the others to Maven.
			out = append(out, argToken{m, m})
		}
	}
	return out
}

// dotHidden reports whether the name match of the pattern has a part
// that starts with a dot where the pattern's part does not: sh leaves such
// names out ("*" does not match ".x").
func dotHidden(pattern, match string) bool {
	p := strings.Split(filepath.ToSlash(pattern), "/")
	m := strings.Split(filepath.ToSlash(match), "/")
	if len(p) != len(m) {
		return false
	}
	for i := range p {
		if strings.HasPrefix(m[i], ".") && !strings.HasPrefix(p[i], ".") {
			return true
		}
	}
	return false
}

// cleanTokens is cleanArgs for arguments as written: an argument that
// CleanArgument joins holds the text of every argument it took.
func cleanTokens(args []argToken) []argToken {
	var out []argToken
	var current *argToken
	for _, a := range args {
		if strings.HasPrefix(a.value, `"`) {
			if current != nil {
				out = append(out, *current)
			}
			current = &argToken{a.value[1:], a.raw}
			if strings.HasSuffix(a.value, `"`) {
				current.value = strings.TrimSuffix(current.value, `"`)
				out = append(out, *current)
				current = nil
			}
			continue
		}
		if current != nil {
			current.value += " " + a.value
			current.raw = strings.TrimSpace(current.raw + " " + a.raw)
		} else {
			out = append(out, a)
		}
	}
	if current != nil {
		out = append(out, *current)
	}
	return out
}

// parsesQuotes reports whether the Unix mvn script of the Maven version
// parses quotes in MAVEN_ARGS, as 3.10.1 and later 3.x do, not Maven 4; an
// unknown version is taken as a current one.
func parsesQuotes(mavenVersion string) bool {
	return mavenVersion == "" || version.Compare(mavenVersion, "3.10.1") >= 0 && version.Compare(mavenVersion, "4.0.0-alpha-1") < 0
}

// envArgValues are the values of envArgs.
func (e mavenEnv) envArgValues(dir string) []string {
	tokens, _ := e.envArgs(dir)
	var out []string
	for _, a := range tokens {
		out = append(out, a.value)
	}
	return out
}

// wrapperMainClass is the class a JAR-based Maven wrapper's mvnw and
// mvnw.cmd start; the script-only wrapper runs the distribution's bin/mvn.
const wrapperMainClass = "org.apache.maven.wrapper.MavenWrapperMain"

// wrapperMain reports whether script is the mvnw or mvnw.cmd of a
// JAR-based Maven wrapper (maven-wrapper's types bin and script): it starts
// MavenWrapperMain from .mvn/wrapper/maven-wrapper.jar, not bin/mvn.
func wrapperMain(script string) bool {
	if script == "" || script == wrapperLauncher {
		return false
	}
	data, err := os.ReadFile(script)
	return err == nil && strings.Contains(string(data), wrapperMainClass)
}

// wrapperScript is the Maven wrapper script that runs the build in dir
// (l): l.Command when it names mvnw or mvnw.cmd, found as the export
// starts it (a bare name on PATH, a relative path from dir, on Windows
// with .cmd added when it has no extension); with no command, the wrapper
// that the export runs (mvnw, or mvnw.cmd on Windows, in dir or a parent up
// to the repository root); else "".
func wrapperScript(dir string, l MavenLauncher, goos string, lookPath func(string) (string, error)) string {
	if l.Command != "" {
		path := l.Command
		switch {
		case !strings.ContainsAny(path, `/\`):
			if lookPath == nil {
				return ""
			}
			p, err := lookPath(path)
			if err != nil {
				return ""
			}
			path = p
		case !filepath.IsAbs(path):
			path = filepath.Join(dir, path)
		}
		if goos == "windows" && filepath.Ext(path) == "" && isFile(path+".cmd") {
			path += ".cmd"
		}
		if name := strings.ToLower(filepath.Base(path)); name == "mvnw" || name == "mvnw.cmd" {
			return path
		}
		return ""
	}
	if dir == "" {
		return ""
	}
	name := "mvnw"
	if goos == "windows" {
		name = "mvnw.cmd"
	}
	if w := extract.WrapperDir(dir, name); w != "" {
		return filepath.Join(w, name)
	}
	return ""
}

// wrapperLauncher stands for the launcher of a build that runs its Maven
// wrapper: both mvnw scripts of maven-wrapper 3.3.2 (the one that sources
// them itself, and only-mvnw, which runs the distribution's bin/mvn) and
// Apache Maven's bin/mvn source Apache Maven's own system rc files.
const wrapperLauncher = "\x00mvnw"

// MavenLauncher is the Maven that runs a build: Home, its installation
// (from mvn -v, or of the mvn that --command names), Command, the command
// the export runs (./mvnw, mvn, or --command's), and Java, the version of
// the Java it runs on (java.version: "1.8.0_402", "21.0.5"); each "" when
// not known, as for a model checked later.
type MavenLauncher struct{ Home, Command, Java string }

// mavenLauncher is the mvn script whose system rc files the Maven that
// runs the build in dir sources (mavenrcFilesOf): bin/mvn of l.Home when
// known; else that of a Maven wrapper (l.Command mvnw or mvnw.cmd, or with
// no command, an mvnw in dir or a parent up to the repository root, which
// the export runs: mavenCommand): bin/mvn of the distribution its
// maven-wrapper.properties names when installed, else wrapperLauncher,
// Apache Maven's own files, which both wrapper scripts and the
// distribution source; else the script l.Command names; else "", the mvn
// on PATH. A JAR-based wrapper (wrapperMain) is the script itself: it
// sources the rc files and never runs bin/mvn.
func mavenLauncher(dir string, l MavenLauncher, e mavenEnv) string {
	if script := wrapperScript(dir, l, e.goos, e.lookPath); wrapperMain(script) {
		return script
	}
	if l.Home != "" {
		return filepath.Join(l.Home, "bin", "mvn")
	}
	wrapper := ""
	if l.Command != "" {
		path := l.Command
		if !filepath.IsAbs(path) && strings.ContainsAny(path, `/\`) {
			path = filepath.Join(dir, path)
		}
		name := strings.ToLower(filepath.Base(path))
		if name != "mvnw" && name != "mvnw.cmd" {
			if !strings.ContainsAny(l.Command, `/\`) {
				if p, err := e.lookPath(l.Command); err == nil {
					return p
				}
				return ""
			}
			return path
		}
		wrapper = filepath.Dir(path)
	} else if dir != "" && e.goos != "windows" {
		wrapper = extract.WrapperDir(dir, "mvnw")
	}
	if wrapper == "" {
		return ""
	}
	home := e.base("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	env := e
	env.getenv, env.lookup = e.base, nil
	if e.lookupEnv != nil {
		env.lookup = func(name string) (string, tri) {
			v, set := e.lookupEnv(name)
			return v, triOf(set)
		}
	}
	if inst := wrapperInstallation(wrapper, dir, home, env); inst != "" {
		if mvn := filepath.Join(inst, "bin", "mvn"); isFile(mvn) {
			return mvn
		}
	}
	return wrapperLauncher
}

// forBuild is e for the Maven that runs the build in dir (l): its
// launcher (mavenLauncher) decides which system rc files getenv reads.
// Every reader of MAVEN_OPTS, MAVEN_ARGS and JAVA_HOME for a Maven build
// takes its environment from here.
func (e mavenEnv) forBuild(dir string, l MavenLauncher) mavenEnv {
	script := wrapperScript(dir, l, e.goos, e.lookPath)
	e.config = wrapperMain(script)
	if e.config {
		e.script = script
	}
	e.java = l.Java
	// On Windows the rc files are mavenrc_pre.bat and .cmd whatever runs,
	// which the JAR-based wrapper's mvnw.cmd calls too; it reads
	// MAVEN_CONFIG from them.
	if e.base != nil {
		launcher := mavenLauncher(dir, l, e)
		e.getenv = mavenrcGetenvOf(e.base, e.goos, launcher)
		if e.lookupEnv != nil {
			e.lookup = mavenrcLookupOf(e.lookupEnv, e.goos, launcher)
		}
		if e.goos == "windows" || e.config {
			// The wrapper's mvnw sources them too (maven-wrapper 3.3.2), and
			// mvn.cmd and mvnw.cmd call the batch files: the lines jvmup
			// does not read (MavenUnmaskedSecrets, #188).
			rc := readMavenrcOf(e.base, e.goos, launcher)
			e.rc = &rc
		}
		if e.goos != "windows" && !e.config {
			lookup := e.lookupEnv
			if lookup == nil {
				base := e.base
				lookup = func(name string) (string, bool) {
					v := base(name)
					return v, v != ""
				}
			}
			e.shell = mavenrcShellOf(e.base, lookup, e.goos, launcher)
			rc := readMavenrcOf(e.base, e.goos, launcher)
			e.rc = &rc
			script := launcher
			if script == "" {
				// The mvn on PATH: a link, or Homebrew's launcher, leads to
				// the installation's script.
				if p, err := e.lookPath("mvn"); err == nil {
					script = mavenScript(p)
				}
			}
			if filepath.Base(script) == "mvn" && filepath.Base(filepath.Dir(script)) == "bin" && isFile(script) {
				e.mavenHome = filepath.Dir(filepath.Dir(script))
			}
		}
	}
	return e
}

// defaultMavenEnv is the environment of the Maven that runs: its rc files
// (readMavenrc) over the process environment.
var defaultMavenEnv = mavenEnv{getenv: mavenrcGetenv(os.Getenv, runtime.GOOS), lookPath: exec.LookPath, goos: runtime.GOOS, base: os.Getenv, lookupEnv: os.LookupEnv,
	lookup: mavenrcLookupOf(os.LookupEnv, runtime.GOOS, "")}

// mavenHomeOf is the Maven installation of the build that opts describe,
// "" when not known.
func mavenHomeOf(opts Options) string {
	if opts.Build == nil {
		return ""
	}
	return opts.Build.MavenHome
}

// mavenClassHome is the Maven installation whose class path Wagon loads
// the classes of its options from (newMavenClassPath): the one the build
// names (Build.MavenHome), else the one that runs it: the distribution of
// its Maven wrapper in the wrapper's cache (mavenLauncher; the wrapper's
// Maven version is known, so jvmup does not ask Maven for its home; the
// JAR-based wrapper starts it with its bin/m2.conf too) or the
// installation a command names. "" when not known: the mvn on PATH (a
// model checked later may run another), or a wrapper whose distribution
// is not in the cache.
func mavenClassHome(opts Options, home string, env mavenEnv) string {
	if h := mavenHomeOf(opts); h != "" {
		return h
	}
	switch launcher := mavenLauncher(opts.ProjectDir, launcherOf(opts), defaultMavenEnv); launcher {
	case "", wrapperLauncher:
		return ""
	default:
		if wrapperMain(launcher) {
			// The JAR-based wrapper starts the distribution itself.
			return wrapperInstallation(filepath.Dir(launcher), opts.ProjectDir, home, env)
		}
		if real, err := filepath.EvalSymlinks(launcher); err == nil {
			launcher = real
		}
		if inst := filepath.Dir(filepath.Dir(launcher)); filepath.Base(filepath.Dir(launcher)) == "bin" && isFile(filepath.Join(inst, "bin", "m2.conf")) {
			return inst
		}
		return ""
	}
}

// launcherOf is the Maven that runs the build opts describe.
func launcherOf(opts Options) MavenLauncher {
	if opts.Build == nil {
		return MavenLauncher{}
	}
	return MavenLauncher{Home: opts.Build.MavenHome, Command: opts.Build.MavenCommand, Java: mavenJavaVersion(opts.Build)}
}

// mavenJavaVersion is the version of the Java the Maven of a build runs
// on: what mvn -v said (BuildConfig.MavenJavaVersion), else JAVA_VERSION
// in the release file of its java.home (for Java 8, whose java.home is
// the jre folder, that of the folder above); "" when not known.
func mavenJavaVersion(b *model.BuildConfig) string {
	if b == nil {
		return ""
	}
	if b.MavenJavaVersion != "" {
		return b.MavenJavaVersion
	}
	home := b.ProxyProperties["java.home"]
	if home == "" {
		return ""
	}
	dirs := []string{home}
	if filepath.Base(home) == "jre" {
		dirs = append(dirs, filepath.Dir(home))
	}
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, "release"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "JAVA_VERSION="); ok {
				return strings.Trim(strings.TrimSpace(v), `"`)
			}
		}
	}
	return ""
}

// javaReadsJDKOptions reports whether the java launcher of that Java
// version reads JDK_JAVA_OPTIONS: Java 9 and later do, Java 8 and earlier
// (java.version 1.x) ignore it (observed with Zulu 8u514 and Maven 3.9.16:
// -Daether.connector.http.retryHandler.count=0 in JDK_JAVA_OPTIONS changes
// nothing, in JAVA_TOOL_OPTIONS it does). An unknown version is taken as a
// current one.
func javaReadsJDKOptions(javaVersion string) bool {
	return !strings.HasPrefix(strings.TrimSpace(javaVersion), "1.")
}

// mavenBaseOf is the folder whose .mvn the Maven that runs the build opts
// describe reads (MavenBaseDir).
func mavenBaseOf(opts Options) string {
	return MavenBaseDir(opts.ProjectDir, opts.ToolVersion, launcherOf(opts))
}

// MavenBaseDir is the folder whose .mvn (maven.config, jvm.config,
// extensions.xml) the Maven of version mavenVersion ("" if not known) that
// runs the build in dir reads, run as l says (mavenEnv.baseDir), "" without
// dir.
func MavenBaseDir(dir, mavenVersion string, l MavenLauncher) string {
	if dir == "" {
		return ""
	}
	env := defaultMavenEnv.forBuild(dir, l)
	env.version = mavenVersion
	return env.baseDir(dir)
}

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
	// ".mvn/maven.config", "MAVEN_ARGS" or, for a JAR-based wrapper,
	// "MAVEN_CONFIG"; "" when it was not given.
	UserFrom, GlobalFrom string
	// Args are the -s and -gs options from MAVEN_ARGS, with absolute
	// paths, to pass on Maven's command line: Maven before 3.9 ignores
	// MAVEN_ARGS. Options from .mvn/maven.config are not repeated: every
	// Maven since 3.3.1 reads that file itself. Empty for a JAR-based
	// wrapper, which passes MAVEN_CONFIG on itself.
	Args []string
	// MavenArgs is MAVEN_ARGS without its -s and -gs options, to put in
	// Maven's environment in place of MAVEN_ARGS when Args is not empty, so
	// that Maven 3.9 and later do not see an option twice: Maven keeps the
	// first value of an option, and MAVEN_ARGS comes first.
	MavenArgs string
	// EnvArgs is the variable whose arguments the launcher puts on
	// Maven's command line: "MAVEN_ARGS", or "MAVEN_CONFIG" when a
	// JAR-based Maven wrapper runs the build.
	EnvArgs string
	// Unreadable is the .mvn/maven.config Maven reads when it exists and
	// cannot be read, else "": Maven stops on it before it reads any
	// settings file (#179).
	Unreadable string
}

// FindMavenSettings returns the settings files of the Maven build in dir,
// as mavenSettingsFiles finds them for jvmup's lookups. mavenVersion is the
// version of the Maven that runs the build, "" if not known; mavenHome is
// its installation, whose mvn script decides which rc files set
// MAVEN_ARGS, "" for the mvn on PATH.
func FindMavenSettings(dir, home, mavenVersion string, l MavenLauncher) MavenSettings {
	env := defaultMavenEnv.forBuild(dir, l)
	env.version = mavenVersion
	f := mavenSettingsFiles(true, dir, home, env)
	return MavenSettings{User: f.user, Global: f.global, UserFrom: f.userFrom, GlobalFrom: f.globalFrom, Args: f.args, MavenArgs: f.rest, EnvArgs: f.envArgs, Unreadable: f.unreadable}
}

// mavenSettingsFiles returns the settings files Maven uses for the build in
// dir. For a Maven build (maven is true) it reads -s / --settings and -gs /
// --global-settings from .mvn/maven.config (of the .mvn folder Maven reads,
// mavenEnv.baseDir) and MAVEN_ARGS, and finds the
// global settings of the Maven that runs: the wrapper's distribution, else
// mvn on PATH, else MAVEN_HOME. Other builds use ~/.m2/settings.xml only.
//
// As in Maven, MAVEN_ARGS (part of the command line) wins over
// .mvn/maven.config, and within one source the first option wins. For a
// JAR-based wrapper MAVEN_CONFIG takes the place of MAVEN_ARGS.
func mavenSettingsFiles(maven bool, dir, home string, env mavenEnv) mavenFiles {
	files := mavenFiles{user: filepath.Join(home, ".m2", "settings.xml"), userDefault: true, envArgs: fromArgs}
	if !maven {
		return files
	}
	// Maven stops on a maven.config it cannot read, before it reads any
	// settings: the lookups then read none (readSettings).
	files.unreadable = env.unreadableConfig(dir)
	var config []argToken
	configArgs := mavenConfigFile(dir, env)
	for _, a := range configArgs {
		config = append(config, argToken{a, a})
	}
	cfg := settingsOptions(config)
	args := env.splitEnvArgs(env.getenv("MAVEN_ARGS"), dir)
	if env.config {
		// The wrapper passes MAVEN_CONFIG on itself, before the export's
		// arguments, so nothing is passed again.
		args, files.envArgs = env.splitEnvArgs(env.getenv("MAVEN_CONFIG"), dir), fromConfigEnv
	}
	var values []string
	for _, a := range args {
		values = append(values, a.value)
	}
	interpolate := func(p string) string { return p }
	cycle := func() string { return "" }
	if interpolatesArgs(env.version) {
		interpolate, cycle = mavenInterpolator(dir, home, env, configArgs, values)
	}
	expand := func(p string) string {
		p = interpolate(p)
		if !filepath.IsAbs(p) && dir != "" {
			p = filepath.Join(dir, p)
		}
		return filepath.Clean(p)
	}
	pass := true
	cli := settingsOptions(args)
	stop, stopIn, whole := env.evalOutcome(env.getenv("MAVEN_ARGS"), dir)
	// The mvn script of rc-4 and rc-5 puts its own arguments, in double
	// quotes, through its eval too: a path holding $, `, " or \ would be
	// read again, so the settings options then stay in MAVEN_ARGS, which
	// keeps them as written (#144). So do they when MAVEN_ARGS without them
	// would not make the assignments a word kept as written may read (#154).
	if env.evals() && (whole || strings.ContainsAny(cli.user, "$`\"\\") || strings.ContainsAny(cli.global, "$`\"\\")) {
		cli.used = make([]bool, len(args))
		pass = false
	}
	// A settings path made from a variable that a line of the rc files
	// that may set any variable (a sourced file jvmup does not read, eval)
	// may have set is jvmup's guess: it stays in MAVEN_ARGS too, for the
	// script's eval to read, so that jvmup's guess does not override it
	// (#177).
	if env.evals() && pass && env.rc != nil && env.rc.anyWhere != "" {
		doubtful := env.evalScript(env.getenv("MAVEN_ARGS"), dir).args.doubtful
		for i, used := range cli.used {
			if used && i < len(doubtful) && doubtful[i] {
				cli.used = make([]bool, len(args))
				pass = false
				files.warnings = append(files.warnings, fmt.Sprintf("the settings path in MAVEN_ARGS is made from a variable that %s may set in a way jvmup does not read: jvmup leaves it in MAVEN_ARGS for the mvn script of Maven %s to read, and reads the settings file the variable names as the lines it reads leave it, which may not be the one Maven reads", env.rc.anyWhere, env.version))
				break
			}
		}
	}
	// So does a settings path in a MAVEN_ARGS (MAVEN_CONFIG for a JAR-based
	// wrapper, which passes it on itself) that such a line may have set or
	// changed, also one the rc files expand themselves (MAVEN_ARGS="-s
	// $C/s.xml" after eval): Maven 3.9 and later read the variable as the
	// shell leaves it, and jvmup's -s would only come after it. Maven before
	// 3.9 ignores MAVEN_ARGS and takes jvmup's (#177).
	if pass && env.rc != nil && env.rc.anyWhere != "" && env.rc.doubtful(files.envArgs) && (cli.user != "" || cli.global != "") &&
		(env.config || env.version == "" || version.Compare(env.version, "3.9.0") >= 0) {
		if !env.config {
			cli.used = make([]bool, len(args))
			pass = false
		}
		files.warnings = append(files.warnings, fmt.Sprintf("%s holds a settings path, and %s may set it in a way jvmup does not read: jvmup leaves the path there for Maven to read, and reads the settings file it names as the lines it reads leave it, which may not be the one Maven reads", files.envArgs, env.rc.anyWhere))
	}
	if cfg.user != "" {
		files.user, files.userDefault, files.userFrom = expand(cfg.user), false, fromConfig
	}
	if cfg.global != "" {
		files.global, files.globalFrom = expand(cfg.global), fromConfig
	}
	if cli.user != "" {
		files.user, files.userDefault, files.userFrom = expand(cli.user), false, files.envArgs
		if !env.config && pass {
			files.args = append(files.args, "-s", files.user)
		}
	}
	if cli.global != "" {
		files.global, files.globalFrom = expand(cli.global), files.envArgs
		if !env.config && pass {
			files.args = append(files.args, "-gs", files.global)
		}
	}
	if !env.config {
		var rest []string
		for i, a := range args {
			if !cli.used[i] && a.raw != "" {
				rest = append(rest, a.raw)
			}
		}
		files.rest = strings.Join(rest, " ")
	}
	if stop.reason == "bad substitution" {
		advice := `put a Maven ${...} in single quotes, or write \${...}`
		if stopIn == fromJVMConfig {
			// What reaches the eval of each script (TestEvalJVMConfigStop).
			switch env.version {
			case "4.0.0-rc-4":
				advice = `for a Maven ${...}, write it as "'${...}'"`
			case "4.0.0-rc-5":
				advice = `for a Maven ${...}, put it in single quotes, or write \${...}`
			default:
				advice = `for a Maven ${...}, write it as \${...}`
			}
		}
		files.warnings = append(files.warnings, fmt.Sprintf("the mvn script of Maven %s %s: the shell reports \"bad substitution\" for %s in %s (%s); jvmup reads the argument as written", env.version, stops(stop), stop.shown(), stopIn, advice))
	} else if stop.text != "" {
		files.warnings = append(files.warnings, fmt.Sprintf("the mvn script of Maven %s %s: the shell reports %q for %s in %s; jvmup reads the argument as written", env.version, stops(stop), stop.reason, stop.shown(), stopIn))
	}
	if name := cycle(); name != "" {
		files.warnings = append(files.warnings, fmt.Sprintf("Maven stops on the property cycle through %q in the -D options of %s, %s or the JVM (Maven 3: \"recursive expression cycle\", Maven 4: \"recursive variable reference\"); jvmup leaves ${%s} as written", name, fromConfig, files.envArgs, name))
	}
	if files.global == "" {
		files.global = globalSettings(dir, home, env)
	}
	return files
}

// mavenSecurityFile returns the settings-security.xml that holds Maven's
// master password: the settings.security system property, else
// ~/.m2/settings-security.xml. For a Maven build the property is read from
// -D options in the JVM's options (mavenStartProperties), .mvn/maven.config
// and MAVEN_ARGS (from Maven 3.9), a later source winning and, within one, the last option
// (checked with Maven 3.10.3). Maven 3.9.2 and later expand
// ${...} in the value of the -D options of .mvn/maven.config and MAVEN_ARGS
// as in a settings path (mavenInterpolator), not in a JVM option's
// (observed with Maven 3.9.1, 3.9.9 and 3.10.3 and mvn --encrypt-password)
// (#115). The .mvn folder is the one Maven reads (mavenEnv.baseDir;
// checked: a module run alone takes the parent's jvm.config
// -Dsettings.security) (#179). As in plexus-sec-dispatcher, a leading ~ is the home directory.
// Other builds use the default file.
func mavenSecurityFile(maven bool, dir, home string, env mavenEnv) string {
	file := filepath.Join(home, ".m2", "settings-security.xml")
	if !maven {
		return file
	}
	p, ok := mavenStartProperties(dir, env)["settings.security"]
	property := p.value
	config, args := mavenConfigFile(dir, env), env.envArgValues(dir)
	if v, set := defineOption(slices.Concat(config, args), "settings.security"); set {
		if interpolatesArgs(env.version) {
			expand, _ := mavenInterpolator(dir, home, env, config, args)
			v = expand(v)
		}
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
		def, inline, ok := mavenOption(args[i], "D", "define")
		if !ok {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				continue
			}
			i++
			def = args[i]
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

// defines returns every property Maven's -D / --define options in args
// set, the last one of a name winning, as defineOption reads them.
func defines(args []string) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(args); i++ {
		def, inline, ok := mavenOption(args[i], "D", "define")
		if !ok {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				continue
			}
			i++
			def = args[i]
		}
		k, v, hasValue := strings.Cut(def, "=")
		if !hasValue {
			v = "true"
		}
		out[k] = v
	}
	return out
}

// argToken is one argument: its value and its text as written.
type argToken struct{ value, raw string }

// splitMavenArgs splits MAVEN_ARGS into arguments as the mvn script does:
// at white space, and on Windows (mvn.cmd puts MAVEN_ARGS on the java
// command line) also honouring double quotes, which group and are removed.
// quotes is true for the Unix script of Maven 3.10.1 and later, which
// splits at spaces, tabs and newlines outside quotes, and takes single or
// double quotes as grouping, removed, with nothing else special
// (splitEnvArgs). Without it the Unix script splits at white space ($IFS)
// and keeps quotes.
func splitMavenArgs(s, goos string, quotes bool) []argToken {
	if goos != "windows" && quotes {
		return splitQuotedArgs(s)
	}
	if goos != "windows" {
		var args []argToken
		for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' }) {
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

// splitQuotedArgs splits MAVEN_ARGS as the Unix mvn script of Maven 3.10.1
// and later does: words end at a space, tab or newline outside quotes; a
// single or double quote opens a part that ends at the same quote, holds
// everything between them and makes a word even when empty; an unclosed
// quote runs to the end. raw is the word as written, quotes and all.
func splitQuotedArgs(s string) []argToken {
	var args []argToken
	var value strings.Builder
	start, in := 0, false
	var quote rune
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				value.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
			if !in {
				start, in = i, true
			}
		case r == ' ' || r == '\t' || r == '\n':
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
		var target *string
		value, hasValue, ok := mavenOption(args[i].value, "s", "settings")
		if ok {
			target = &o.user
		} else if value, hasValue, ok = mavenOption(args[i].value, "gs", "global-settings"); ok {
			target = &o.global
		} else {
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

// readsLines reports whether the Maven version reads .mvn/maven.config one
// argument per line, as Maven 3.9 and later do; earlier versions split the
// file at white space. An unknown version is taken as a current one: Maven
// 3.9 came out in January 2023, and a file whose lines each hold one
// argument, which both read alike, is the only form that suits both.
func readsLines(mavenVersion string) bool {
	return mavenVersion == "" || version.Compare(mavenVersion, "3.9.0") >= 0
}

// readsMavenArgs reports whether the mvn script of the Maven version adds
// MAVEN_ARGS to the command line, as Maven 3.9 and later do.
func readsMavenArgs(mavenVersion string) bool { return readsLines(mavenVersion) }

// interpolatesArgs reports whether the Maven of that version expands
// ${...} in the values of its options, from .mvn/maven.config, MAVEN_ARGS
// and the command line alike: Maven 3.9.2 and later do (MavenCli.properties),
// earlier ones take -s and -gs as written, relative to the folder Maven
// runs in (checked with Maven 3.8.8, 3.9.0, 3.9.9 and 3.10.3, and with a
// JAR-based wrapper's MAVEN_CONFIG under Maven 3.2.5 and 3.9.9; 3.9.1 and
// 3.9.2 from their sources) (#70). An unknown version is taken as a
// current one.
func interpolatesArgs(mavenVersion string) bool {
	return mavenVersion == "" || version.Compare(mavenVersion, "3.9.2") >= 0
}

// jvmConfig returns the options of .mvn/jvm.config in dir as Maven's JVM
// gets them, false when it does not: the mvn script of Maven 3.3.1 and
// later reads the file, and from 3.10.0 (mvn and mvn.cmd; Maven 4's own
// parser too) replaces ${MAVEN_PROJECTBASEDIR} and $MAVEN_PROJECTBASEDIR in
// it; a JAR-based wrapper's mvnw and mvnw.cmd read it themselves for every
// Maven version and replace nothing (maven-wrapper 3.3.2). Checked with
// Maven 3.2.5 and 3.9.9 under that wrapper, and Maven 3.3.9, 3.9.9, 3.10.0
// and 3.10.3's mvn (#70).
func jvmConfig(dir string, env mavenEnv) (string, bool) {
	if dir == "" || !env.config && !readsMvnDir(env.version) {
		return "", false
	}
	base := env.baseDir(dir)
	data, err := os.ReadFile(filepath.Join(base, ".mvn", "jvm.config"))
	if err != nil {
		return "", false
	}
	if env.config || env.version != "" && version.Compare(env.version, "3.10.0") < 0 {
		return string(data), true
	}
	return strings.NewReplacer("${MAVEN_PROJECTBASEDIR}", base, "$MAVEN_PROJECTBASEDIR", base).Replace(string(data)), true
}

// baseDir is the folder whose .mvn/jvm.config and .mvn/maven.config Maven
// reads for the build in dir, and which it names in
// -Dmaven.multiModuleProjectDirectory: MAVEN_BASEDIR, else the nearest
// folder at or above dir that has a .mvn folder, else dir. A JAR-based
// wrapper's Unix mvnw searches from its own folder instead, so a module
// below the wrapper gets the wrapper's (find_maven_basedir in the mvn
// scripts of Maven 3.9.9 and 3.10.3 and in maven-wrapper 3.3.2's mvnw and
// mvnw.cmd; observed with Maven 3.9.9, also under that wrapper from a
// module) (#97). Maven 4's own mvn ignores MAVEN_BASEDIR, and mvn.cmd and
// mvnw.cmd take any .mvn entry, also a file (checked with Maven 3.8.8,
// 3.9.16, 3.10.3 and 4.0.0-rc-7 run in a module; the Windows scripts read
// only) (#155).
func (e mavenEnv) baseDir(dir string) string {
	if major, _ := mavenMajorMinor(e.version); e.getenv != nil && (e.config || e.version == "" || major < 4) {
		if v := e.getenv("MAVEN_BASEDIR"); v != "" {
			if !filepath.IsAbs(v) && dir != "" {
				v = filepath.Join(dir, v)
			}
			return filepath.Clean(v)
		}
	}
	start := dir
	if e.script != "" && e.goos != "windows" {
		start = filepath.Dir(e.script)
		if !filepath.IsAbs(start) && dir != "" {
			start = filepath.Join(dir, start)
		}
	}
	if d := mvnEntry(start, e.goos == "windows"); d != "" {
		return d
	}
	return start
}

// mvnFolder is the nearest folder at or above dir that has a .mvn folder,
// "" if none.
func mvnFolder(dir string) string { return mvnEntry(dir, false) }

// mvnEntry is mvnFolder; with files, a .mvn of any kind counts.
func mvnEntry(dir string, files bool) string {
	if dir == "" {
		return ""
	}
	for d := filepath.Clean(dir); ; {
		if fi, err := os.Stat(filepath.Join(d, ".mvn")); err == nil && (files || fi.IsDir()) {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

// mavenConfigFile returns the arguments of the .mvn/maven.config that
// Maven reads for the build in dir: the base folder's (baseDir).
func mavenConfigFile(dir string, env mavenEnv) []string {
	if dir == "" {
		return nil
	}
	return mavenConfigArgs(env.mvnFile(dir, "maven.config"), env.version)
}

// mvnFile is the file name (maven.config, jvm.config) of the .mvn folder
// that the Maven running the build in dir reads (baseDir), "" without dir.
func (e mavenEnv) mvnFile(dir, name string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(e.baseDir(dir), ".mvn", name)
}

// unreadableConfig is the .mvn/maven.config the Maven running the build in
// dir reads, when it is there and cannot be read: Maven then stops before
// it reads any settings (checked with Maven 3.8.8 and 3.10.3, also for a
// parent's file read from a module); "" otherwise, and for a Maven before
// 3.3.1, which reads no maven.config.
func (e mavenEnv) unreadableConfig(dir string) string {
	if dir == "" || !readsMvnDir(e.version) {
		return ""
	}
	file := e.mvnFile(dir, "maven.config")
	if st, err := os.Stat(file); err == nil && !st.Mode().IsRegular() {
		// Maven reads it only when it is a file (isFile()), and skips a
		// folder (checked with Maven 3.8.8 and 3.10.3) (#179).
		return ""
	}
	if _, found, err := readExisting(file); found && err != nil {
		return file
	}
	return ""
}

// mavenInterpolator expands ${...} in an option value as Maven 3.9.2 and
// later do for the build in dir (MavenCli.createInterpolator in 3.9.9):
// session.topDirectory is dir, the folder Maven runs in, or the folder the
// first -f or --file of the command line names, as an argument of its own
// (Maven 3.9.9 and 3.10.3 look at the arguments before parsing them, so
// -fpom.xml and --file=pom.xml do not count, nor do those of
// .mvn/maven.config), or the folder of the file it names (topDirectory);
// session.rootDirectory the nearest folder at or above it with a .mvn
// folder (with none Maven stops, and jvmup leaves it as written); then the
// -D options of .mvn/maven.config and the command line (config and cli,
// the later winning, themselves expanded); then Maven's system properties:
// those of its JVM (mavenStartProperties),
// maven.multiModuleProjectDirectory (baseDir), user.home and user.dir;
// then env.* for the environment variables, upper-cased on Windows. A name
// none of them has stays as written (observed with Maven 3.9.9: env.*, -D
// in MAVEN_ARGS winning over .mvn/maven.config and MAVEN_OPTS, -D in a
// parent's .mvn/jvm.config, session.topDirectory and session.rootDirectory
// from a module) (#97).
//
// A name whose value leads back to it stays as written; cycle returns the
// first such name met, also among the -D options of config and cli that
// nothing uses: Maven expands each of them and stops on a cycle ("recursive
// expression cycle"; Maven 4 "recursive variable reference"; observed with
// Maven 3.9.9, 3.10.3 and 4.0.0-rc-7, also the -f cases above) (#115).
func mavenInterpolator(dir, home string, env mavenEnv, config, cli []string) (expand func(string) string, cycle func() string) {
	system := map[string]jvmProperty{}
	// The JVM's own, which -D options replace; the launcher's last.
	system["user.home"] = jvmProperty{value: home}
	system["user.dir"] = jvmProperty{value: dir}
	for name, p := range mavenStartProperties(dir, env) {
		system[name] = p
	}
	system["maven.multiModuleProjectDirectory"] = jvmProperty{value: env.baseDir(dir)}
	user := defines(append(append([]string(nil), config...), cli...))
	top := topDirectory(dir, cli)
	root := mvnFolder(top)
	// A value that names itself stays as written there, each name is
	// expanded once, and a value stops growing at 64 KiB: a few lines that
	// name each other many times over cannot exhaust memory (#97).
	const maxExpanded = 64 << 10
	done := map[string]string{}
	active := map[string]bool{}
	var cyclic string
	lookup := func(name string) (string, bool) {
		switch name {
		case "session.topDirectory":
			return top, top != ""
		case "session.rootDirectory":
			return root, root != ""
		}
		if v, ok := done[name]; ok {
			return v, true
		}
		v, ok := user[name]
		if !ok {
			var p jvmProperty
			if p, ok = system[name]; ok {
				v = p.value
			}
		}
		if ok {
			if active[name] {
				if cyclic == "" {
					cyclic = name
				}
				return "", false
			}
			active[name] = true
			v = expand(v)
			delete(active, name)
			done[name] = v
			return v, true
		}
		if n, ok := strings.CutPrefix(name, "env."); ok && (env.goos != "windows" || n == strings.ToUpper(n)) {
			if v := env.getenv(n); v != "" {
				return v, true
			}
		}
		return "", false
	}
	expand = func(s string) string {
		var b strings.Builder
		for b.Len() <= maxExpanded {
			start := strings.Index(s, "${")
			if start < 0 {
				break
			}
			end := strings.IndexByte(s[start+2:], '}')
			if end < 0 {
				break
			}
			end += start + 2
			b.WriteString(s[:start])
			if v, ok := lookup(s[start+2 : end]); ok && b.Len()+len(v) <= maxExpanded {
				b.WriteString(v)
			} else {
				b.WriteString(s[start : end+1])
			}
			s = s[end+1:]
		}
		b.WriteString(s)
		return b.String()
	}
	// Maven expands every -D option of the command line and
	// .mvn/maven.config, used or not.
	for _, name := range slices.Sorted(maps.Keys(user)) {
		lookup(name)
	}
	return expand, func() string { return cyclic }
}

// topDirectory returns Maven's session.topDirectory for the build in dir
// with the arguments args (MAVEN_ARGS, or MAVEN_CONFIG): the folder the
// argument after the first -f or --file names, relative to dir, with
// leading and trailing double quotes removed, or that of the file it names;
// dir when there is none or it names nothing (Maven then stops) (observed
// with Maven 3.9.9, 3.10.3 and 4.0.0-rc-7) (#115).
func topDirectory(dir string, args []string) string {
	for i, a := range args {
		if a != "-f" && a != "--file" {
			continue
		}
		if i+1 == len(args) || dir == "" {
			return dir
		}
		p := strings.TrimSuffix(strings.TrimPrefix(args[i+1], `"`), `"`)
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		fi, err := os.Stat(p)
		switch {
		case err != nil:
			return dir
		case fi.IsDir():
			return filepath.Clean(p)
		default:
			return filepath.Dir(p)
		}
	}
	return dir
}

// readsMvnDir reports whether the Maven of that version reads
// .mvn/maven.config and .mvn/jvm.config: Maven 3.3.1 and later do, 3.2.5
// reads neither (checked).
func readsMvnDir(mavenVersion string) bool {
	return mavenVersion == "" || version.Compare(mavenVersion, "3.3.1") >= 0
}

// mavenConfigArgs returns the arguments of .mvn/maven.config as the Maven of
// that version reads them (checked with Maven 3.8.8 and 3.10.3). Maven 3.9
// and later take each line that is not empty as one argument, as written,
// and from 3.9.3 skip lines that start with #: the line "-s ci.xml" gives
// -s the value " ci.xml". Earlier versions split the whole file at white
// space, comments too. The arguments then go through Maven's CleanArgument.
func mavenConfigArgs(file, mavenVersion string) []string {
	data, err := os.ReadFile(file)
	if err != nil || !readsMvnDir(mavenVersion) {
		return nil
	}
	text := string(data)
	if !readsLines(mavenVersion) {
		// String.split("\\s+"): Java's \s is ASCII white space only.
		return cleanArgs(strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\n\x0b\f\r", r) }))
	}
	comments := mavenVersion == "" || version.Compare(mavenVersion, "3.9.3") >= 0
	var args []string
	// Files.lines ends a line at \n, \r or \r\n.
	for _, line := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n") {
		if line != "" && !(comments && strings.HasPrefix(line, "#")) {
			args = append(args, line)
		}
	}
	return cleanArgs(args)
}

// cleanArgs is Maven's CleanArgument.cleanArgs, which every Maven 3 applies
// to its arguments: an argument that starts with a double quote starts a
// new one, to which the arguments that follow are added after a space; the
// quote that opens it is removed, and the closing one only when it ends the
// same argument.
func cleanArgs(args []string) []string {
	var cleaned []string
	var current string
	building := false
	for _, arg := range args {
		if strings.HasPrefix(arg, `"`) {
			if building {
				cleaned = append(cleaned, current)
			}
			current, building = arg[1:], true
			if strings.HasSuffix(arg, `"`) {
				// Maven fails on a lone quote; keep it empty.
				current = strings.TrimSuffix(current, `"`)
				cleaned = append(cleaned, current)
				building = false
			}
			continue
		}
		if building {
			current += " " + arg
		} else {
			cleaned = append(cleaned, arg)
		}
	}
	if building {
		cleaned = append(cleaned, current)
	}
	return cleaned
}

// mavenOptionNames are the short and long names of Maven's command-line
// options (CLIManager of Maven 3.8.8 and 3.10.3).
var mavenOptionNames = map[string]bool{}

func init() {
	for _, n := range strings.Fields(`h help f file D define o offline v version q quiet X debug e errors
		N non-recursive U update-snapshots UM update-metadata UA update-artifacts P activate-profiles
		B batch-mode nsu no-snapshot-updates C strict-checksums c lax-checksums s settings
		gs global-settings t toolchains gt global-toolchains ff fail-fast fae fail-at-end fn fail-never
		rf resume-from pl projects am also-make amd also-make-dependents l log-file V show-version
		emp encrypt-master-password ep encrypt-password T threads b builder ntp no-transfer-progress
		itr ignore-transitive-repositories artifacts-update-policy metadata-update-policy
		npr no-plugin-registry cpu check-plugin-updates up update-plugins npu no-plugin-updates
		llr legacy-local-repository raw-streams color`) {
		mavenOptionNames[n] = true
	}
}

// mavenOption reads arg as Maven's command-line parser (commons-cli's
// GnuParser) does, for the option of these names, short and long, without
// hyphens. found is false when arg is not that option. One or two hyphens
// may come before any name. An arg that names an option as a whole is that
// option, and its value is the next argument (inline false); otherwise the
// value follows = ("-s=x", "--settings=x"), or, after a hyphen and a
// one-letter option, is the rest of arg ("-sx"; the .mvn/maven.config line
// "-s x" of Maven 3.9 and later gives " x").
func mavenOption(arg string, names ...string) (value string, inline, found bool) {
	if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
		return "", false, false
	}
	opt, ok := strings.CutPrefix(arg, "--")
	if !ok {
		opt = arg[1:]
	}
	name, value, inline := "", "", false
	if mavenOptionNames[opt] {
		name = opt
	} else if n, v, ok := strings.Cut(opt, "="); ok && mavenOptionNames[n] {
		name, value, inline = n, v, true
	} else if !strings.HasPrefix(arg, "--") && mavenOptionNames[arg[1:2]] {
		name, value, inline = arg[1:2], arg[2:], true
	}
	if name == "" || !slices.Contains(names, name) {
		return "", false, false
	}
	return value, inline, true
}

// globalSettings returns conf/settings.xml of the Maven installation the
// build runs, or "" if none is found. With a Maven wrapper
// (mavenWrapperDir) whose maven-wrapper.properties is there, it is the
// wrapper's distribution; also when the properties, or their folder,
// cannot be read: the wrapper then stops (both types of maven-wrapper
// 3.3.2, checked), so the mvn on PATH never runs the build, and none is
// found (wrapperUnlistedWarning says so).
func globalSettings(dir, home string, env mavenEnv) string {
	if wrapper := mavenWrapperDir(dir, env.goos); wrapper != "" {
		if _, err := os.Stat(filepath.Join(wrapper, ".mvn", "wrapper", "maven-wrapper.properties")); !errors.Is(err, os.ErrNotExist) {
			return wrapperGlobalSettings(wrapper, dir, home, env)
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

// mavenWrapperDir is the folder of the Maven wrapper that runs the build in
// dir on goos: dir or the nearest parent up to the repository root with
// the script the export runs there (mavenCommand: mvnw, or mvnw.cmd on
// Windows); "" when there is none, and the mvn on PATH runs the build.
// Both types of maven-wrapper 3.3.2 read .mvn/wrapper/maven-wrapper.properties
// next to the script, also when a module runs ../mvnw (checked: the
// module's build then reads conf/settings.xml of the distribution the
// parent's maven-wrapper.properties names).
func mavenWrapperDir(dir, goos string) string {
	if dir == "" {
		return ""
	}
	name := "mvnw"
	if goos == "windows" {
		name = "mvnw.cmd"
	}
	return extract.WrapperDir(dir, name)
}

// wrapperGlobalSettings is conf/settings.xml of the wrapper's distribution
// (wrapperInstallation), or "".
func wrapperGlobalSettings(dir, runDir, home string, env mavenEnv) string {
	if inst := wrapperInstallation(dir, runDir, home, env); inst != "" {
		return filepath.Join(inst, "conf", "settings.xml")
	}
	return ""
}

// wrapperInstallation finds the distribution that
// .mvn/wrapper/maven-wrapper.properties names in the wrapper's cache: the
// folder with its conf/settings.xml, or "". Each kind of wrapper names
// its folder its own way (from the sources of Maven Wrapper 3.3.4,
// checked by running it) (#167):
//
//   - mvnw and mvnw.cmd of the script-only wrapper: the last segment of
//     the URL without what follows its last dot, then without -bin
//     (apache-maven-3.9.9-bin.zip is apache-maven-3.9.9, but
//     apache-maven-3.9.9-bin.tar.gz apache-maven-3.9.9-bin.tar, which
//     only a folder already there serves: the script downloads only a
//     .zip), in MAVEN_USER_HOME's wrapper/dists, then the hash
//     (wrapperFolders);
//   - maven-wrapper.jar: the file name of the URL's path without what
//     follows its last dot (PathAssembler.removeExtension), in the
//     distributionPath (wrapper/dists; an absolute one as it is) of the
//     distributionBase, MAVEN_USER_HOME (wrapperJarUserHome) or PROJECT
//     (runDir, the folder Maven runs in), then the hash, then the one
//     folder the archive unpacked to, whatever its name (Installer).
//
// dir is the wrapper's folder, runDir the folder Maven runs in ("" for
// dir), home the user's home.
func wrapperInstallation(dir, runDir, home string, env mavenEnv) string {
	data, err := os.ReadFile(filepath.Join(dir, ".mvn", "wrapper", "maven-wrapper.properties"))
	if err != nil {
		return ""
	}
	props := parseProperties(javaprops.Latin1(data))
	dist := props["distributionUrl"]
	if dist == "" {
		return ""
	}
	if !env.wrapperJAR(dir) && env.goos != "windows" && shellDistributionURL(data) == "" {
		// The script stops: "cannot read distributionUrl property".
		return ""
	}
	// The folder the wrapper itself unpacks to comes first, by the hash of
	// the URL (wrapperFolders): the script-only one's or the
	// JAR-based one's, as the script that runs says; then the other's;
	// then the folders listed by name, in name order: the cache's path, or
	// the distribution's name, may hold characters that filepath.Glob reads
	// as a pattern (a MAVEN_USER_HOME with [), which made it find none. A
	// folder that cannot be listed is looked in by the wrapper's own name
	// alone (#153, #167, #179).
	var cmd []byte
	if env.goos == "windows" {
		cmd, _ = os.ReadFile(filepath.Join(dir, "mvnw.cmd"))
	}
	script, jar := wrapperFolders(data, props, env.wrapperGetenv(), cmd)
	if env.goos == "windows" {
		script = append(script, wrapperHashes(dist)...)
	}
	type layout struct {
		dist   string
		at     func(folder string) string
		hashes []string
	}
	scriptDist, jarDist := wrapperDistFolders(dir, runDir, home, env, props)
	layouts := []layout{{scriptDist, func(folder string) string { return folder }, script}, {jarDist, wrapperJarHome, jar}}
	if env.wrapperJAR(dir) {
		slices.Reverse(layouts)
	}
	for _, listed := range []bool{false, true} {
		for _, layout := range layouts {
			if layout.dist == "" {
				continue
			}
			hashes := layout.hashes
			if listed {
				hashes = nil
				entries, _ := os.ReadDir(layout.dist)
				for _, e := range entries {
					hashes = append(hashes, e.Name())
				}
			}
			for _, h := range hashes {
				if inst := layout.at(filepath.Join(layout.dist, h)); inst != "" && isFile(filepath.Join(inst, "conf", "settings.xml")) {
					return inst
				}
			}
		}
	}
	return ""
}

// wrapperDistFolders are the folders that hold the hashes' folders of the
// distribution of the wrapper in dir, whose maven-wrapper.properties are
// props: the script-only wrapper's and maven-wrapper.jar's, as
// wrapperInstallation names them; "" for one that has none (a
// distributionBase the JAR does not know, or a URL without a file name).
func wrapperDistFolders(dir, runDir, home string, env mavenEnv, props map[string]string) (script, jar string) {
	if runDir == "" {
		runDir = dir
	}
	dist := props["distributionUrl"]
	cache := env.getenv("MAVEN_USER_HOME")
	if cache == "" {
		cache = filepath.Join(home, ".m2")
	}
	in := func(folder, name string) string {
		if folder == "" || name == "" || name == "." || name == ".." {
			return ""
		}
		return filepath.Join(folder, name)
	}
	// The script's folder: ${distributionUrl##*/}, %.*, then %-bin.
	scriptName := dist[strings.LastIndex(dist, "/")+1:]
	if i := strings.LastIndex(scriptName, "."); i >= 0 {
		scriptName = scriptName[:i]
	}
	scriptName = strings.TrimSuffix(scriptName, "-bin")
	// The JAR's: the file name of the URI's path (no query, no fragment).
	jarPath, _, _ := strings.Cut(dist, "#")
	jarPath, _, _ = strings.Cut(jarPath, "?")
	jarName := path.Base(jarPath)
	if i := strings.LastIndex(jarName, "."); i > 0 {
		jarName = jarName[:i]
	}
	jarDists := ""
	switch props["distributionBase"] {
	case "", "MAVEN_USER_HOME":
		jarDists = wrapperJarUserHome(dir, runDir, home, env)
	case "PROJECT":
		// user.dir (PathAssembler.getBaseDir): mvnw does not change folder.
		jarDists = runDir
	}
	if jarDists != "" {
		sub := "wrapper/dists"
		if v, ok := props["distributionPath"]; ok {
			sub = v
		}
		if filepath.IsAbs(filepath.FromSlash(sub)) {
			jarDists = filepath.FromSlash(sub)
		} else {
			jarDists = filepath.Join(jarDists, filepath.FromSlash(sub))
		}
	}
	return in(filepath.Join(cache, "wrapper", "dists"), scriptName), in(jarDists, jarName)
}

// wrapperJarHome is the one folder that maven-wrapper.jar unpacked to in
// folder, whatever its name; "" when there is none, or more than one.
func wrapperJarHome(folder string) string {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return ""
	}
	home := ""
	for _, e := range entries {
		if e.IsDir() {
			if home != "" {
				return ""
			}
			home = filepath.Join(folder, e.Name())
		}
	}
	return home
}

// wrapperJAR reports whether the Maven wrapper in dir runs maven-wrapper.jar
// (env.config, or its script when env does not say).
func (e mavenEnv) wrapperJAR(dir string) bool {
	launcher := "mvnw"
	if e.goos == "windows" {
		launcher = "mvnw.cmd"
	}
	return e.config || wrapperMain(filepath.Join(dir, launcher))
}

// wrapperGetenv reads the wrapper's own environment (MVNW_REPOURL): no rc
// file is read before the script.
func (e mavenEnv) wrapperGetenv() func(string) string {
	if e.base != nil {
		return e.base
	}
	return e.getenv
}

// wrapperHashes are the names of the folder Maven Wrapper 3.3 unpacks the
// distribution at url to: the hash of the URL as mvnw's hash_string
// computes it (Java's String.hashCode over its bytes, in hex; checked
// with Maven Wrapper 3.3.2), and, when they differ (a URL that is not
// ASCII), over its UTF-16 code units as Java computes it.
func wrapperHashes(url string) []string {
	var u uint32
	for _, c := range utf16.Encode([]rune(url)) {
		u = u*31 + uint32(c)
	}
	b := byteHash(url)
	if h := strconv.FormatUint(uint64(u), 16); h != b {
		return []string{b, h}
	}
	return []string{b}
}

// byteHash is mvnw's hash_string of s: Java's String.hashCode over its
// bytes, in hex.
func byteHash(s string) string {
	var b uint32
	for i := 0; i < len(s); i++ {
		b = b*31 + uint32(s[i])
	}
	return strconv.FormatUint(uint64(b), 16)
}

// shellDistributionURL is distributionUrl as the only-script mvnw of
// maven-wrapper 3.3.2 reads it from maven-wrapper.properties (IFS="=" read
// -r key value): each line that a line feed ends, whose text before the
// first = is distributionUrl as written, gives the rest of the line with
// all white space taken out, the last such line winning. No escape is
// taken out and no line is continued; a last line without a line feed is
// not read. "" when no line gives it.
func shellDistributionURL(data []byte) string {
	text, url := string(data), ""
	for {
		line, rest, ok := strings.Cut(text, "\n")
		if !ok {
			return url
		}
		text = rest
		if key, value, _ := strings.Cut(line, "="); key == "distributionUrl" {
			// tr -d '[:space:]'
			url = strings.Map(func(r rune) rune {
				if strings.ContainsRune(" \t\n\v\f\r", r) {
					return -1
				}
				return r
			}, value)
		}
	}
}

// wrapperJarUserHome is the folder maven-wrapper.jar of the wrapper in dir
// takes for the Maven user home when Maven runs in runDir
// (MavenWrapperMain.mavenUserHome in 3.3.4), a later source winning:
//
//   - the user.home of its JVM's options, then .m2, unless one below is
//     set (DEFAULT_MAVEN_USER_HOME); home without one;
//   - MAVEN_USER_HOME, set even to nothing;
//   - the system property maven.user.home: the JVM's options
//     (mavenStartProperties, as that wrapper's mvnw passes them to java), then the -D options on its command line
//     (MAVEN_CONFIG), then systemProp.maven.user.home of maven.properties
//     in the Maven user home so far, then in dir
//     (SystemPropertiesHandler).
//
// A relative value, an empty one too, is taken from runDir, where mvnw
// runs java (observed with Maven Wrapper 3.3.4 run from a module folder:
// an empty MAVEN_USER_HOME unpacks to the module's wrapper/dists). The
// script-only mvnw takes an empty MAVEN_USER_HOME as unset (#181).
func wrapperJarUserHome(dir, runDir, home string, env mavenEnv) string {
	// The environment as the JAR-based wrapper reads it, whichever runs.
	jar := env
	jar.config = true
	if script, err := filepath.Abs(filepath.Join(dir, "mvnw")); err == nil && jar.script == "" {
		jar.script = script
	}
	jvm := mavenStartProperties(runDir, jar)
	userHome := home
	if p, ok := jvm["user.home"]; ok {
		userHome = p.value
	}
	value, state := env.jvmEnv("MAVEN_USER_HOME")
	set := value != "" || state == triOf(true)
	if p, ok := jvm["maven.user.home"]; ok {
		value, set = p.value, true
	}
	if v, ok := defineOption(jar.envArgValues(runDir), "maven.user.home"); ok {
		value, set = v, true
	}
	resolve := func() string {
		if !set {
			return filepath.Join(userHome, ".m2")
		}
		if p := filepath.FromSlash(value); filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(runDir, filepath.FromSlash(value))
	}
	for _, folder := range []func() string{resolve, func() string { return dir }} {
		data, err := os.ReadFile(filepath.Join(folder(), "maven.properties"))
		if err != nil {
			continue
		}
		if v, ok := parseProperties(javaprops.Latin1(data))["systemProp.maven.user.home"]; ok {
			value, set = v, true
		}
	}
	return resolve()
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// MavenInvocation is what Maven reads for a build besides the POM files
// and the settings files: the options of .mvn/maven.config and MAVEN_ARGS,
// and the JVM system properties (mavenStartProperties).
type MavenInvocation struct {
	// Config are the options of .mvn/maven.config; Args those of
	// MAVEN_ARGS, which come after them on Maven's command line.
	Config, Args []string
	// JVMProperties are the -D options Maven's JVM starts with
	// (mavenStartProperties), a later one winning.
	JVMProperties map[string]string
}

// ReadMavenInvocation reads the options the Maven of version mavenVersion
// ("" if not known), run as l says (forBuild), takes for the build in dir,
// from the .mvn folder it reads (mavenEnv.baseDir). .mvn/maven.config is split
// as mavenConfigArgs splits it (checked with Maven 3.10.3: the line
// "-Da=1 -Db=2" sets a to "1 -Db=2"); Maven before 3.9 ignores MAVEN_ARGS.
func ReadMavenInvocation(dir, mavenVersion string, l MavenLauncher) MavenInvocation {
	env := defaultMavenEnv.forBuild(dir, l)
	env.version = mavenVersion
	return readMavenInvocation(dir, env)
}

func readMavenInvocation(dir string, env mavenEnv) MavenInvocation {
	var inv MavenInvocation
	inv.Config = mavenConfigFile(dir, env)
	inv.Args = env.envArgValues(dir)
	inv.JVMProperties = map[string]string{}
	for k, v := range mavenStartProperties(dir, env) {
		inv.JVMProperties[k] = v.value
	}
	return inv
}
