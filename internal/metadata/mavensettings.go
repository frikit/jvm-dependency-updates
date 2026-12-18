package metadata

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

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
	shell     func(string) string
	mavenHome string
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
		args, _ := evalArgs(s, e.evalVars(dir), dir)
		return args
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
// or not (e.shell), over the environment, and two of its own:
// MAVEN_PROJECTBASEDIR, the nearest folder at or above dir with a .mvn
// folder, else dir (find_maven_basedir in the scripts of rc-4 and rc-5,
// which do not read MAVEN_BASEDIR), and MAVEN_HOME, when the script is known
// (e.mavenHome) (observed with the scripts of rc-4 and rc-5 running a java
// that printed its arguments) (#132).
func (e mavenEnv) evalVars(dir string) func(string) string {
	get := e.getenv
	if e.shell != nil {
		get = e.shell
	}
	return func(name string) string {
		switch {
		case name == "MAVEN_PROJECTBASEDIR" && dir != "":
			if d := mvnFolder(dir); d != "" {
				return d
			}
			return filepath.Clean(dir)
		case name == "MAVEN_HOME" && e.mavenHome != "":
			return e.mavenHome
		}
		return get(name)
	}
}

// evalFailure is the first word of MAVEN_ARGS s on which the mvn script's
// eval stops with "bad substitution", such as ${session.topDirectory}: the
// script then exits before Maven starts (observed with the scripts of rc-4
// and rc-5) (#132). "" when there is none, or eval does not run.
func (e mavenEnv) evalFailure(s, dir string) string {
	if !e.evals() {
		return ""
	}
	_, bad := evalArgs(s, e.evalVars(dir), dir)
	return bad
}

// evalArgs splits s as the shell parses a command line (evalWord): at
// unquoted white space, quotes and backslashes removed, $NAME and ${NAME}
// replaced from getenv, the unquoted expansions split again at the white
// space they hold, and each field's file name patterns, which only unquoted
// *, ? and [ make, expanded against dir (shellField.names). A word jvmup
// cannot evaluate (command substitution, an unbalanced quote, other
// expansions) is kept as written; bad is the first ${...} on which the
// shell stops (badSubstitution), alone: the word around it may hold a
// password. The raw text of an argument jvmup evaluated is
// its value in single quotes, which the script's eval gives back when the
// argument goes into MAVEN_ARGS again.
func evalArgs(s string, getenv func(string) string, dir string) (args []argToken, bad string) {
	for {
		s = strings.TrimLeft(s, " \t\n;")
		if s == "" {
			return args, bad
		}
		fields, n, status, refused := evalWord(s, getenv)
		if status != evalOK {
			n = strings.IndexAny(s, " \t\n")
			if n < 0 {
				n = len(s)
			}
			if status == evalBad && bad == "" {
				bad = refused
			}
			args = append(args, argToken{s[:n], s[:n]})
			s = s[n:]
			continue
		}
		s = s[n:]
		for _, f := range fields {
			for _, name := range f.names(dir) {
				args = append(args, argToken{name, shellQuote(name)})
			}
		}
	}
}

// What evalWord made of a word.
const (
	evalOK = iota
	// evalUnknown: jvmup does not evaluate it.
	evalUnknown
	// evalBad: the shell stops on it (badSubstitution).
	evalBad
)

// shellField is a field of a word the shell expanded: its value, and the
// file name pattern it stands for, its quoted *, ? and [ taken literally
// (as [*], [?] and [[], which filepath.Match reads alike on every system);
// glob is set when an unquoted one makes it a pattern.
type shellField struct {
	value, pattern string
	glob           bool
}

// evalWord reads one shell word from s, up to unquoted white space or ;,
// and returns its fields and the bytes read, as sh expands a word of a
// command line: single quotes, double quotes and backslashes quote what
// they hold and are removed; $NAME and ${NAME} are replaced from get (also
// in double quotes), and an unquoted expansion's value is split at white
// space; empty quotes make a field, an
// unquoted expansion that is empty does not. The status is evalUnknown for
// what jvmup does not evaluate (command substitution, other expansions, an
// unbalanced quote, redirections), evalBad for a bad substitution, which
// refused is.
func evalWord(s string, get func(string) string) (fields []shellField, n, status int, refused string) {
	var out []shellField
	var value, pattern strings.Builder
	// openClass is whether the pattern's last character is an unquoted [.
	glob, started, openClass := false, false, false
	end := func() {
		if started {
			out = append(out, shellField{value.String(), pattern.String(), glob})
		}
		value.Reset()
		pattern.Reset()
		glob, started, openClass = false, false, false
	}
	add := func(text string, quoted bool) {
		started = true
		value.WriteString(text)
		for i := 0; i < len(text); i++ {
			c := text[i]
			switch {
			case strings.IndexByte("*?[", c) >= 0 && quoted:
				pattern.WriteString("[" + string(c) + "]")
			case c == '\\' && runtime.GOOS != "windows":
				pattern.WriteString(`\\`)
			case c == '!' && !quoted && openClass:
				// sh negates a class with [!...], filepath.Match with [^...].
				pattern.WriteByte('^')
			default:
				glob = glob || strings.IndexByte("*?[", c) >= 0
				pattern.WriteByte(c)
			}
			openClass = c == '[' && !quoted
		}
	}
	// split adds the value of an unquoted expansion: its white space ends
	// the field.
	split := func(v string) {
		for v != "" {
			i := strings.IndexAny(v, " \t\n")
			if i < 0 {
				add(v, false)
				return
			}
			if i > 0 {
				add(v[:i], false)
			}
			end()
			v = strings.TrimLeft(v[i:], " \t\n")
		}
	}
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == ';':
			end()
			return out, i, evalOK, ""
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, 0, evalUnknown, ""
			}
			add(s[i+1:i+1+j], true)
			i += j + 2
		case c == '"':
			started = true
			for i++; ; {
				if i >= len(s) {
					return nil, 0, evalUnknown, ""
				}
				d := s[i]
				if d == '"' {
					i++
					break
				}
				switch {
				case d == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
					if s[i+1] != '\n' {
						add(s[i+1:i+2], true)
					}
					i += 2
				case d == '`':
					return nil, 0, evalUnknown, ""
				case d == '$':
					v, n, status := evalExpand(s[i:], get, true)
					if status != evalOK {
						return nil, 0, status, v
					}
					add(v, true)
					i += n
				default:
					add(s[i:i+1], true)
					i++
				}
			}
		case c == '\\' && i+1 < len(s):
			if s[i+1] != '\n' {
				add(s[i+1:i+2], true)
			}
			i += 2
		case strings.IndexByte("`()|&<>", c) >= 0:
			return nil, 0, evalUnknown, ""
		case c == '$':
			v, n, status := evalExpand(s[i:], get, false)
			if status != evalOK {
				return nil, 0, status, v
			}
			if v == "$" && n == 1 {
				add(v, false)
			} else {
				split(v)
			}
			i += n
		default:
			add(s[i:i+1], false)
			i++
		}
	}
	end()
	return out, i, evalOK, ""
}

// evalExpand expands the $ at the start of s as sh does: $NAME and ${NAME}
// from get; a $ that starts no expansion ($/, a $ at the end) stays. The
// status is evalUnknown for other expansions (positional and special
// parameters, ${NAME:-word} and the like, $(...)), evalBad for a bad
// substitution, whose text the value then is.
func evalExpand(s string, get func(string) string, quoted bool) (string, int, int) {
	if len(s) < 2 {
		return "$", 1, evalOK
	}
	switch c := s[1]; {
	case c == '{':
		end := strings.IndexByte(s, '}')
		if end < 0 {
			return "", 0, evalUnknown
		}
		if name := s[2:end]; shellName(name) {
			return get(name), end + 1, evalOK
		} else if badSubstitution(name) {
			return s[:end+1], 0, evalBad
		}
		return "", 0, evalUnknown
	case c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
		n := 2
		for n < len(s) && (s[n] == '_' || 'a' <= s[n] && s[n] <= 'z' || 'A' <= s[n] && s[n] <= 'Z' || '0' <= s[n] && s[n] <= '9') {
			n++
		}
		return get(s[1:n]), n, evalOK
	case '0' <= c && c <= '9' || strings.IndexByte("@*#?-$!(", c) >= 0 || !quoted && (c == '\'' || c == '"'):
		return "", 0, evalUnknown
	}
	return "$", 1, evalOK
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
	env.getenv = e.base
	if conf := wrapperGlobalSettings(wrapper, home, env); conf != "" {
		if mvn := filepath.Join(filepath.Dir(filepath.Dir(conf)), "bin", "mvn"); isFile(mvn) {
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
	if e.base != nil && (e.goos != "windows" || e.config) {
		launcher := mavenLauncher(dir, l, e)
		e.getenv = mavenrcGetenvOf(e.base, e.goos, launcher)
		if e.goos != "windows" && !e.config {
			e.shell = mavenrcShellOf(e.base, e.goos, launcher)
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
var defaultMavenEnv = mavenEnv{getenv: mavenrcGetenv(os.Getenv, runtime.GOOS), lookPath: exec.LookPath, goos: runtime.GOOS, base: os.Getenv}

// mavenHomeOf is the Maven installation of the build that opts describe,
// "" when not known.
func mavenHomeOf(opts Options) string {
	if opts.Build == nil {
		return ""
	}
	return opts.Build.MavenHome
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
	return MavenSettings{User: f.user, Global: f.global, UserFrom: f.userFrom, GlobalFrom: f.globalFrom, Args: f.args, MavenArgs: f.rest, EnvArgs: f.envArgs}
}

// mavenSettingsFiles returns the settings files Maven uses for the build in
// dir. For a Maven build (maven is true) it reads -s / --settings and -gs /
// --global-settings from .mvn/maven.config and MAVEN_ARGS, and finds the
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
	cli := settingsOptions(args)
	if cfg.user != "" {
		files.user, files.userDefault, files.userFrom = expand(cfg.user), false, fromConfig
	}
	if cfg.global != "" {
		files.global, files.globalFrom = expand(cfg.global), fromConfig
	}
	if cli.user != "" {
		files.user, files.userDefault, files.userFrom = expand(cli.user), false, files.envArgs
		if !env.config {
			files.args = append(files.args, "-s", files.user)
		}
	}
	if cli.global != "" {
		files.global, files.globalFrom = expand(cli.global), files.envArgs
		if !env.config {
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
	if bad := env.evalFailure(env.getenv("MAVEN_ARGS"), dir); bad != "" {
		files.warnings = append(files.warnings, fmt.Sprintf("the mvn script of Maven %s stops before Maven starts: the shell reports \"bad substitution\" for %s in MAVEN_ARGS (put a Maven ${...} in single quotes, or write \\${...}); jvmup reads the argument as written", env.version, bad))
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
// -D options in .mvn/jvm.config, MAVEN_OPTS, .mvn/maven.config and
// MAVEN_ARGS (from Maven 3.9), a later source winning and, within one, the
// last option (checked with Maven 3.10.3). Maven 3.9.2 and later expand
// ${...} in the value of the -D options of .mvn/maven.config and MAVEN_ARGS
// as in a settings path (mavenInterpolator), not in a JVM option's
// (observed with Maven 3.9.1, 3.9.9 and 3.10.3 and mvn --encrypt-password)
// (#115). As in plexus-sec-dispatcher, a leading ~ is the home directory.
// Other builds use the default file.
func mavenSecurityFile(maven bool, dir, home string, env mavenEnv) string {
	file := filepath.Join(home, ".m2", "settings-security.xml")
	if !maven {
		return file
	}
	jvm := map[string]jvmProperty{}
	if text, ok := jvmConfig(dir, env); ok {
		addJVMProperties(jvm, jvmArgs(text), "")
	}
	addJVMProperties(jvm, jvmArgs(env.getenv("MAVEN_OPTS")), "")
	p, ok := jvm["settings.security"]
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
// module) (#97).
func (e mavenEnv) baseDir(dir string) string {
	if v := e.getenv("MAVEN_BASEDIR"); v != "" {
		if !filepath.IsAbs(v) && dir != "" {
			v = filepath.Join(dir, v)
		}
		return filepath.Clean(v)
	}
	start := dir
	if e.script != "" && e.goos != "windows" {
		start = filepath.Dir(e.script)
	}
	if d := mvnFolder(start); d != "" {
		return d
	}
	return start
}

// mvnFolder is the nearest folder at or above dir that has a .mvn folder,
// "" if none.
func mvnFolder(dir string) string {
	if dir == "" {
		return ""
	}
	for d := filepath.Clean(dir); ; {
		if fi, err := os.Stat(filepath.Join(d, ".mvn")); err == nil && fi.IsDir() {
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
	return mavenConfigArgs(filepath.Join(env.baseDir(dir), ".mvn", "maven.config"), env.version)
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
// those of its JVM (JAVA_TOOL_OPTIONS, .mvn/jvm.config, MAVEN_OPTS),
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
	addJVMProperties(system, jvmArgs(env.getenv("JAVA_TOOL_OPTIONS")), "")
	if text, ok := jvmConfig(dir, env); ok {
		addJVMProperties(system, jvmArgs(text), "")
	}
	addJVMProperties(system, jvmArgs(env.getenv("MAVEN_OPTS")), "")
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

// ReadMavenInvocation reads the options the Maven of version mavenVersion
// ("" if not known), run as l says (forBuild), takes for the build in dir. .mvn/maven.config is split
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
	jvm := map[string]jvmProperty{}
	if text, ok := jvmConfig(dir, env); ok {
		addJVMProperties(jvm, jvmArgs(text), "")
	}
	addJVMProperties(jvm, jvmArgs(env.getenv("MAVEN_OPTS")), "")
	inv.JVMProperties = map[string]string{}
	for k, v := range jvm {
		inv.JVMProperties[k] = v.value
	}
	return inv
}
