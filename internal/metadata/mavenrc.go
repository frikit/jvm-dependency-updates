package metadata

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// mavenrcSystemFiles are the system-wide files the mvn script sources
// before ~/.mavenrc; tests replace it.
// script is the mvn script that runs, "" for the mvn on PATH, or
// wrapperLauncher for a Maven wrapper (Apache Maven's own files).
var mavenrcSystemFiles = func(script string) []string {
	if script == wrapperLauncher {
		return slices.Clone(mavenrcDefaultFiles)
	}
	if script == "" {
		script, _ = exec.LookPath("mvn")
	}
	return mavenrcFilesOf(script)
}

// mavenrcDefaultFiles are the system files Maven's own script sources
// (checked with Maven 3.8.8, 3.9.11 and 3.10.3), which a wrapper's
// distribution runs too.
var mavenrcDefaultFiles = []string{"/usr/local/etc/mavenrc", "/etc/mavenrc"}

// mavenrcSourceLine is a line of the mvn script that sources a system rc
// file: Homebrew's names $HOMEBREW_PREFIX/etc/mavenrc in place of
// /usr/local/etc/mavenrc (checked with Homebrew's 3.10.3).
var mavenrcSourceLine = regexp.MustCompile(`^\s*\.\s+("?)(/[^"\s]*mavenrc)("?)\s*$`)

// mavenExecLine is the line of a launcher that runs another mvn script, as
// Homebrew's bin/mvn runs libexec/bin/mvn.
var mavenExecLine = regexp.MustCompile(`\bexec\s+"(/[^"]+/bin/mvn)"`)

// mavenrcFilesOf returns the system rc files the mvn script at path
// sources, following one launcher that execs another; Maven's own when the
// script names none or cannot be read.
func mavenrcFilesOf(path string) []string {
	for range 2 {
		if path == "" {
			break
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		data, err := os.ReadFile(path)
		if err != nil {
			break
		}
		var files []string
		for _, line := range strings.Split(string(data), "\n") {
			if m := mavenrcSourceLine.FindStringSubmatch(line); m != nil && m[1] == m[3] {
				files = append(files, m[2])
			}
		}
		if len(files) > 0 {
			return files
		}
		m := mavenExecLine.FindSubmatch(data)
		if m == nil {
			break
		}
		path = string(m[1])
	}
	return slices.Clone(mavenrcDefaultFiles)
}

// mavenrcBatchDefault are the batch rc files mvn.cmd of Maven 3 calls, in
// order: the variable that holds their folder, and their name (checked
// with Maven 3.8.8, 3.9.9 and 3.10.3, and maven-wrapper 3.3.2's mvnw.cmd).
var mavenrcBatchDefault = [][2]string{{"USERPROFILE", "mavenrc_pre.bat"}, {"USERPROFILE", "mavenrc_pre.cmd"}}

// mavenrcBatchCall is a line of mvn.cmd that calls a batch rc file:
// if exist "%DIR%\name" call "%DIR%\name" %*.
var mavenrcBatchCall = regexp.MustCompile(`(?i)^\s*if\s+exist\s+"%([A-Za-z_][A-Za-z0-9_]*)%\\(mavenrc[^"\\]*)"\s+call\s+"%([A-Za-z_][A-Za-z0-9_]*)%\\(mavenrc[^"\\]*)"`)

// mavenrcBatchFiles returns the batch rc files that the mvn.cmd of the mvn
// script at script calls before Maven starts (the folder's variable and
// the name), as its lines name them: Maven 4's (4.0.0-rc-5 and rc-7) calls
// %PROGRAMDATA%\mavenrc.cmd, then mavenrc_pre.bat and mavenrc_pre.cmd, then
// %USERPROFILE%\mavenrc.cmd (#188). script is that of mavenrcSystemFiles,
// its mvn.cmd the file next to it; Maven 3's files (mavenrcBatchDefault)
// when it names none or cannot be read. Tests replace it.
var mavenrcBatchFiles = func(script string) [][2]string {
	if script == wrapperLauncher {
		return slices.Clone(mavenrcBatchDefault)
	}
	if script == "" {
		script, _ = exec.LookPath("mvn")
	}
	return mavenrcBatchFilesOf(script)
}

// mavenrcBatchFilesOf is mavenrcBatchFiles for the mvn script at script:
// it reads script when it is a .cmd file, else the mvn.cmd next to it.
func mavenrcBatchFilesOf(script string) [][2]string {
	if script != "" && !strings.EqualFold(filepath.Ext(script), ".cmd") {
		script = strings.TrimSuffix(script, filepath.Ext(script)) + ".cmd"
	}
	data, err := os.ReadFile(script)
	if script == "" || err != nil {
		return slices.Clone(mavenrcBatchDefault)
	}
	var files [][2]string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		// The post files run after Maven.
		if m := mavenrcBatchCall.FindStringSubmatch(line); m != nil && strings.EqualFold(m[1], m[3]) && strings.EqualFold(m[2], m[4]) &&
			!strings.HasPrefix(strings.ToLower(m[2]), "mavenrc_post") {
			files = append(files, [2]string{strings.ToUpper(m[1]), m[2]})
		}
	}
	if len(files) == 0 {
		return slices.Clone(mavenrcBatchDefault)
	}
	return files
}

// mavenScript is the mvn script that the launcher at path runs: path, its
// links followed, or the script a launcher execs, as Homebrew's bin/mvn
// runs libexec/bin/mvn (#132).
func mavenScript(path string) string {
	for range 2 {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		data, err := os.ReadFile(path)
		if err != nil {
			break
		}
		m := mavenExecLine.FindSubmatch(data)
		if m == nil {
			break
		}
		path = string(m[1])
	}
	return path
}

// mavenrc is what the rc files of the mvn script set: variables that hold
// what jvmup reads (MAVEN_OPTS, MAVEN_ARGS, JAVA_HOME) are taken from vars
// over the environment, and warnings name what could not be read.
type mavenrc struct {
	vars     map[string]string
	warnings []string
	// config is true when the script is a JAR-based Maven wrapper, which
	// puts MAVEN_CONFIG, not MAVEN_ARGS, on Maven's command line.
	config bool
	// unknown names the first rc file whose effect jvmup cannot tell
	// (file, line and why), "" when every file was read through.
	unknown string
	// read are the variables taken from the files, and tool the launcher
	// they are for: nil and "" for Maven's (names); Ant's (readAntrc).
	read []string
	tool string
	// maybe are the variables a line jvmup does not read may set (an
	// assignment it cannot evaluate, one in a condition, read P, export
	// P=`cat f`), or that a line it reads sets from one of them; any is set
	// once a line may set any variable (., source of a file jvmup does not
	// read, eval, a function call), after which only those in certain,
	// which a line jvmup reads set later, are known. The shell of the mvn
	// script reads them (#164). A variable is read from expansions outside
	// single quotes only (#177).
	maybe, certain map[string]bool
	any            bool
	// anyWhere names the first line that may set any variable (file, line
	// and why), "" when none does.
	anyWhere string
	// sets are the lines that may set a variable a launcher puts on java's
	// or Maven's command line (launcherVariables) in a way jvmup does not
	// read (#177).
	sets []rcSet
	// functions are the functions the files define: a call runs a body
	// jvmup skipped, also in a file other than the one that defines it.
	functions map[string]bool
	// sourced counts the files read through . (readSourced).
	sourced int
	// ended is set once a line ends the mvn script (exit, exec of a
	// command): nothing after it runs, Maven included (#188).
	ended bool
}

// rcSet is a line of an rc file that may set the launcher variables names
// (MAVEN_OPTS, ...) in a way jvmup does not read: where names the file and
// line, text is the line, and why says how it sets them.
type rcSet struct {
	where, text, why string
	names            []string
	// at are the variables the line expands as they are when it runs, not
	// at the end of the files: a later line may set them again (#188).
	at map[string]rcValue
	// again is set for a line in a loop or a function body, which may run
	// after lines that follow it: the values in at may not be those it
	// reads (#188).
	again bool
	// batch is set for a line of a Windows batch file (readBatchRC).
	batch bool
}

// rcValue is a variable as a line of an rc file sees it: its value when
// set is true (else the environment's), and doubt when a line jvmup does
// not read may have set it (mavenrc.doubtful).
type rcValue struct {
	value      string
	set, doubt bool
}

// setsVariable reports whether the rc files set the variable name, or may
// (a line jvmup does not read), at some point: at is the variable where a
// line reads it.
func (rc *mavenrc) setsVariable(name string, at rcValue) bool {
	_, set := rc.vars[name]
	return set || at.set || at.doubt || rc.maybe[name] || rc.doubtful(name)
}

// rcValues returns the variables text expands ($NAME, ${NAME...}; in a
// batch file %NAME% and !NAME!) as rc holds them now (rcValue).
func (rc *mavenrc) rcValues(text string, batch bool) map[string]rcValue {
	out := map[string]rcValue{}
	var names []string
	if batch {
		for _, m := range batchReadName.FindAllStringSubmatch(text, -1) {
			names = append(names, strings.ToUpper(m[1]+m[2]))
		}
	} else {
		for _, m := range shellReadName.FindAllStringSubmatch(text, -1) {
			names = append(names, m[1])
		}
	}
	for _, n := range names {
		v, set := rc.vars[n]
		out[n] = rcValue{value: v, set: set, doubt: rc.maybe[n] || rc.doubtful(n)}
	}
	return out
}

// launcherVariables are the variables whose words a Maven launcher puts on
// java's or Maven's command line: an rc file that sets them sets options.
var launcherVariables = []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_DEBUG_OPTS", "MAVEN_CONFIG"}

// doubtful reports whether the rc files may set the variable name in a
// way jvmup does not read (maybe, any).
func (rc *mavenrc) doubtful(name string) bool {
	return rc.maybe[name] || rc.any && !rc.certain[name]
}

// shellSetters are the commands whose arguments name variables they may
// set or unset.
var shellSetters = map[string]bool{"read": true, "for": true, "getopts": true, "mapfile": true, "readarray": true, "unset": true,
	"export": true, "readonly": true, "local": true, "declare": true, "typeset": true}

// shellAnySetters are the commands after which any variable may be set.
var shellAnySetters = map[string]bool{".": true, "source": true, "eval": true, "trap": true, "command": true, "builtin": true}

// shellSetName finds NAME= and NAME+= at the start of a word.
var shellSetName = regexp.MustCompile("(?:^|[\\s;&|(){}!`\"'])([A-Za-z_][A-Za-z0-9_]*)\\+?=")

// shellReadName finds the $NAME and ${NAME...} a line reads.
var shellReadName = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// shellMaybeSet returns the variables line may set, read as text: its
// NAME= words, ${NAME:=word} and ${NAME=word}, and the names after read,
// for, export and the like. It names more than the line sets, never fewer.
func shellMaybeSet(line string) []string {
	var out []string
	for _, m := range shellSetName.FindAllStringSubmatch(line, -1) {
		out = append(out, m[1])
	}
	for _, m := range assignment.FindAllStringSubmatch(line, -1) {
		out = append(out, m[1])
	}
	fields := strings.Fields(line)
	for i, f := range fields {
		if !shellSetters[strings.TrimLeft(f, "({!;&|")] {
			continue
		}
		for _, a := range fields[i+1:] {
			if a == "in" || a == "do" {
				break
			}
			// read P; ..., read -r P<file: the name before a separator or
			// a redirection is the last.
			n, _, cut := strings.Cut(a, ";")
			if k := strings.IndexAny(n, "|&<>"); k >= 0 {
				n, cut = n[:k], true
			}
			if shellName(n) {
				out = append(out, n)
			}
			if cut {
				break
			}
		}
	}
	return out
}

// markUnknown records that what an rc file sets is not known (where says
// which file, line and why): for credentials jvmup takes the safe side,
// maven.repository.credentialScope=strict, and warns once.
func (rc *mavenrc) markUnknown(where string) {
	if rc.unknown != "" {
		return
	}
	rc.unknown = where
	if rc.tool != "" {
		rc.warnings = append(rc.warnings, "jvmup cannot tell what "+where+" sets; it reads "+orList(rc.names(), "and")+" as the lines it can read leave them, which may differ from "+rc.tool+"'s")
		return
	}
	rc.warnings = append(rc.warnings, "jvmup cannot tell what "+where+" sets; for Maven 3.10 and later it takes maven.repository.credentialScope=strict, so settings.xml credentials go only to the repositories they declare an origin for")
}

// readMavenrc reads the rc files the mvn script runs before Maven starts,
// unless MAVEN_SKIP_RC is set: on Unix it sources the system files its
// script names (mavenrcSystemFiles: those of the mvn on PATH) and
// $HOME/.mavenrc (shell files), on Windows mvn.cmd calls
// %USERPROFILE%\mavenrc_pre.bat and then mavenrc_pre.cmd (batch files;
// checked with the scripts of Maven 3.8.8, 3.9.11 and 3.10.3). jvmup does
// not run them: it reads the lines that only assign variables, in the
// order the shell would (NAME=value, export NAME=value, several on a
// line; '...', "..." and bare words with $NAME and ${NAME} replaced; in a
// batch file set NAME=value and set "NAME=value" with %NAME% replaced).
// Anything else (conditions, commands, command substitution, functions)
// is skipped, and a skipped line that names MAVEN_OPTS or MAVEN_ARGS gets
// a warning, as does an assignment inside a block.
func readMavenrc(getenv func(string) string, goos string) mavenrc {
	return readMavenrcOf(getenv, goos, "")
}

// readMavenrcOf is readMavenrc for the mvn script at script ("" for the
// mvn on PATH), whose system rc files it reads.
func readMavenrcOf(getenv func(string) string, goos, script string) mavenrc {
	rc := mavenrc{vars: map[string]string{}, config: wrapperMain(script)}
	if getenv("MAVEN_SKIP_RC") != "" {
		return rc
	}
	lookup := func(name string) string {
		if v, ok := rc.vars[name]; ok {
			return v
		}
		return getenv(name)
	}
	if goos == "windows" {
		for _, f := range mavenrcBatchFiles(script) {
			dir := getenv(f[0])
			if dir == "" {
				continue
			}
			if data, err := os.ReadFile(filepath.Join(dir, f[1])); err == nil {
				readBatchRC(&rc, "%"+f[0]+"%\\"+f[1], string(data), lookup)
			}
		}
		return rc
	}
	files := mavenrcSystemFiles(script)
	if home := getenv("HOME"); home != "" {
		files = append(files, filepath.Join(home, ".mavenrc"))
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		name := file
		if home := getenv("HOME"); home != "" && file == filepath.Join(home, ".mavenrc") {
			name = "~/.mavenrc"
		}
		readShellRC(&rc, name, string(data), lookup)
		if rc.ended {
			// The mvn script ends there: it sources no later file (#188).
			break
		}
	}
	return rc
}

// names are the variables of the rc files that jvmup reads, and whose
// skipped lines get a warning: MAVEN_OPTS, MAVEN_ARGS, MAVEN_DEBUG_OPTS
// (#177) and JAVA_HOME, and for a JAR-based Maven wrapper MAVEN_CONFIG in
// place of MAVEN_ARGS.
func (rc *mavenrc) names() []string {
	if rc.read != nil {
		return rc.read
	}
	if rc.config {
		return []string{"MAVEN_OPTS", "MAVEN_CONFIG", "MAVEN_DEBUG_OPTS", "JAVA_HOME"}
	}
	return []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_DEBUG_OPTS", "JAVA_HOME"}
}

func (rc *mavenrc) mentions(line string) bool {
	for _, n := range rc.names() {
		if strings.Contains(line, n) {
			return true
		}
	}
	return false
}

// shellBlockWords open and close the blocks whose assignments may not run.
var shellBlockWords = map[string]int{"if": 1, "case": 1, "for": 1, "while": 1, "until": 1, "select": 1, "{": 1, "(": 1, "fi": -1, "esac": -1, "done": -1, "}": -1, ")": -1}

// shellOpeners are the words that open the block each closing word ends.
var shellOpeners = map[string][]string{"fi": {"if"}, "esac": {"case"}, "done": {"for", "while", "until", "select"}, "}": {"{"}, ")": {"("}}

// closeShellBlock ends the innermost block that w closes, in blocks, the
// opening words of the blocks still open. Within a case, a ) ends an arm's
// pattern (corp) or (corp)), not a block: the case stays open up to esac.
func closeShellBlock(blocks []string, w string) []string {
	if w == ")" && len(blocks) > 0 && blocks[len(blocks)-1] == "case" {
		return blocks
	}
	for i := len(blocks) - 1; i >= 0; i-- {
		if slices.Contains(shellOpeners[w], blocks[i]) {
			return blocks[:i]
		}
	}
	return blocks
}

// shellPrefixWords are reserved words after which a command starts.
var shellPrefixWords = map[string]bool{"then": true, "else": true, "elif": true, "do": true, "!": true, "if": true, "while": true, "until": true, "{": true, "(": true}

// shellCommandWords returns the first word of each command on a line, as
// the shell finds reserved words there: at the start, after ;, &, |, (
// and ), and after a reserved word that starts a command (then, do, ...).
// Quotes and escapes are skipped over; a # starting a word ends the line.
// A function definition (name() or function name) gives "()".
func shellCommandWords(line string) []string {
	var out []string
	atStart, inWord, name := true, false, false
	var word strings.Builder
	endWord := func() {
		if !inWord {
			return
		}
		w := word.String()
		word.Reset()
		inWord = false
		if !atStart {
			return
		}
		switch {
		case name:
			// The name after function.
			name = false
			return
		case strings.HasSuffix(w, "()") || w == "function":
			out = append(out, "()")
			atStart, name = true, w == "function"
			return
		}
		out = append(out, w)
		atStart = shellPrefixWords[w]
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			endWord()
		case c == ';' || c == '&' || c == '|':
			endWord()
			atStart = true
		case c == '(' || c == ')':
			if inWord && c == '(' && i+1 < len(line) && line[i+1] == ')' {
				word.WriteString("()")
				i++
				continue
			}
			endWord()
			if atStart || c == ')' {
				out = append(out, string(c))
			}
			atStart = true
		case c == '#' && !inWord:
			return out
		case c == '\\' && i+1 < len(line):
			word.WriteByte(c)
			word.WriteByte(line[i+1])
			inWord = true
			i++
		case c == '\'' || c == '"':
			end := i + 1
			for end < len(line) && line[end] != c {
				if c == '"' && line[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(line) {
				// An unbalanced quote: the line is not read.
				return append(out, "\x00")
			}
			word.WriteString(line[i : end+1])
			inWord = true
			i = end
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endWord()
	return out
}

// shellStop are commands after which the rest of the file may not run.
var shellStop = map[string]bool{"return": true, "exit": true, "exec": true}

// shellUnknown are the builtins that may set the shell's variables in
// ways jvmup does not follow: the file's effect is then not known
// (mavenrc.unknown). Other commands run apart from the shell, or set
// nothing, and leave its variables as they are.
var shellUnknown = map[string]bool{"eval": true, "source": true, ".": true, "read": true, "set": true, "declare": true, "typeset": true,
	"local": true, "readonly": true, "unset": true, "getopts": true, "mapfile": true, "readarray": true, "command": true, "builtin": true,
	"trap": true, "let": true, "export": true}

// shellFunctionName finds the functions a line defines: name() or
// function name.
var shellFunctionName = regexp.MustCompile(`(?:^|[;&|{(]\s*)(?:function\s+([A-Za-z_][A-Za-z0-9_.:-]*)|([A-Za-z_][A-Za-z0-9_.:-]*)\s*\(\s*\))`)

// shellAssignmentWord matches a command word that assigns a variable.
var shellAssignmentWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?\+?=`)

// readShellRC reads the assignments of a shell rc file into rc: lines of
// only assignments outside any block. A line that opens, closes or holds
// a block or a function, and every line inside one, is not read; one that
// names MAVEN_OPTS, MAVEN_ARGS or JAVA_HOME gets a warning. After a
// return, exit or exec on a line of its own outside any block the rest is
// not read either. Function bodies are skipped: a function runs only when
// called, and a call, like any command that may set variables in a way
// jvmup does not follow (eval, source, read, set, an assignment in a
// condition or loop, a return or exit that may not run, ...), leaves what
// the file sets unknown (rc.unknown), with one warning for the file. A
// line that only sources a file with . by a path jvmup can tell
// (. ~/.secrets, [ -f "$HOME/x" ] && . "$HOME/x"; shellSourced) is read as
// that file's lines, in its place (#177); another source is such a
// command. The lines it does not read that may set a launcher's variable
// are kept in rc.sets (#177).
func readShellRC(rc *mavenrc, name, text string, lookup func(string) string) {
	if rc.maybe == nil {
		rc.maybe, rc.certain = map[string]bool{}, map[string]bool{}
	}
	if rc.functions == nil {
		rc.functions = map[string]bool{}
	}
	// The opening words of the blocks still open, and whether each is a
	// function's body.
	var blocks []string
	var bodies []bool
	inBody := func() bool { return slices.Contains(bodies, true) }
	stopped, unknown := false, ""
	// The lines that name MAVEN_OPTS, MAVEN_ARGS or JAVA_HOME and are not
	// read: warned about one by one unless the whole file is unknown.
	var unread []int
	functions := rc.functions
	// The here-documents still open: their lines are input to a command,
	// not commands, up to their delimiter.
	var heredocs []heredoc
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if len(heredocs) > 0 {
			end := raw
			if heredocs[0].tabs {
				end = strings.TrimLeft(end, "\t")
			}
			if end == heredocs[0].delim {
				heredocs = heredocs[1:]
			}
			continue
		}
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		heredocs = shellHeredocs(line)
		if rc.tool == "" && len(blocks) == 0 && !stopped && len(heredocs) == 0 {
			if file, display, ok := shellSourced(rc, line, lookup); ok {
				// . file, which runs the file's lines in this shell: jvmup
				// reads them in their place, for Maven's rc files, whose
				// scripts were checked (#177).
				if file == "" || readSourced(rc, display, file, lookup) {
					// An exit there ends this file too (#188).
					stopped = rc.ended
					continue
				}
			}
		}
		block := len(blocks) > 0 || stopped
		// again is whether the line is in a loop or a function body, which
		// may run after the lines that follow it.
		again := inLoop(blocks, bodies)
		before := rc.rcValues(line, false)
		words := shellCommandWords(line)
		for _, m := range shellFunctionName.FindAllStringSubmatch(line, -1) {
			functions[m[1]+m[2]] = true
		}
		function := false
		var doubts []string
		// anySet is whether the line may set any variable.
		anySet := false
		for k, w := range words {
			again = again || inLoop(blocks, bodies)
			body := inBody()
			if w == "(" && k+1 < len(words) && words[k+1] == "(" && !body && !stopped {
				doubts = append(doubts, "arithmetic")
			}
			switch d, opens := shellBlockWords[w]; {
			case opens && d > 0:
				blocks = append(blocks, w)
				bodies = append(bodies, function && (w == "{" || w == "("))
				function = function && w != "{" && w != "("
				block = true
				continue
			case opens:
				blocks = closeShellBlock(blocks, w)
				bodies = bodies[:len(blocks)]
				block = true
				continue
			case w == "()":
				function, block = true, true
				continue
			case shellPrefixWords[w] || w == "esac":
				block = true
				continue
			}
			if body || stopped {
				continue
			}
			anySet = anySet || shellAnySetters[w] || functions[w]
			switch {
			case w == "\x00":
				doubts = append(doubts, "an unbalanced quote")
			case w == "exec" && len(words) == 1 && shellRedirectsOnly(line):
				// exec with redirections only, or none, changes the shell's
				// files and goes on (the scripts of 3.9.9 and rc-7 under sh
				// and dash, after exec 3>/dev/null) (#188).
			case shellStop[w]:
				if len(blocks) > 0 || len(words) > 1 {
					doubts = append(doubts, "a "+w+" that may not run")
				} else {
					stopped = true
					// exit, and exec of a command, end the mvn script: also
					// a file that sources this one, and the rc files after
					// it; return ends only this file (#188).
					rc.ended = rc.ended || w != "return"
				}
			case w == "export" && len(blocks) == 0:
				// export NAME[=value]: shellAssignments reads it.
			case shellUnknown[w]:
				doubts = append(doubts, w)
			case len(blocks) > 0 && shellAssignmentWord.MatchString(w):
				doubts = append(doubts, "an assignment in a condition, loop or subshell")
			case functions[w]:
				doubts = append(doubts, "a call of the function "+w)
			}
		}
		again = again || inLoop(blocks, bodies)
		var assigns [][2]string
		ok := false
		if !block {
			assigns, ok = shellAssignments(line, lookup)
		}
		if !ok && len(doubts) == 0 && !block && !stopped && slices.ContainsFunc(words, func(w string) bool {
			return w == "export" || shellAssignmentWord.MatchString(w)
		}) {
			doubts = append(doubts, "an assignment jvmup cannot read")
		}
		if len(doubts) > 0 && unknown == "" {
			unknown = fmt.Sprintf("%s line %d (%s)", name, i+1, doubts[0])
		}
		where := fmt.Sprintf("%s line %d", name, i+1)
		if !ok {
			if rc.mentions(line) {
				unread = append(unread, i+1)
			}
			if anySet {
				rc.any, rc.certain = true, map[string]bool{}
				if rc.anyWhere == "" {
					rc.anyWhere = fmt.Sprintf("%s (%s)", where, firstAnySetter(words, functions))
				}
			}
			if !stopped {
				set := shellMaybeSet(line)
				for _, n := range set {
					rc.maybe[n] = true
				}
				rc.recordSet(rcSet{where: where, text: line, at: rc.rcValues(line, false), again: again}, set, anySet, words)
			}
			continue
		}
		// A value made from a variable jvmup may not know is not known
		// either; one made from a variable a line that may set any (a
		// sourced file) may have set stays as doubtful.
		// The variables in single quotes are text (#177).
		reads := shellExpandedNames(line)
		fromMaybe := slices.ContainsFunc(reads, func(n string) bool { return rc.maybe[n] })
		fromAny := slices.ContainsFunc(reads, rc.doubtful)
		var fromUnknown []string
		for _, a := range assigns {
			rc.vars[a[0]] = a[1]
			rc.maybe[a[0]] = fromMaybe
			rc.certain[a[0]] = !fromAny
			if fromMaybe && slices.Contains(launcherVariables, a[0]) {
				fromUnknown = append(fromUnknown, a[0])
			}
		}
		if len(fromUnknown) > 0 {
			// The line's own assignments are read by what follows them on
			// it: the values after it, but the launcher variables' before
			// it, which it extends ("$MAVEN_OPTS ...").
			at := rc.rcValues(line, false)
			for _, n := range launcherVariables {
				if v, ok := before[n]; ok {
					at[n] = v
				}
			}
			rc.sets = append(rc.sets, rcSet{where: where, text: line, why: rcFromUnknown, names: fromUnknown, at: at, again: again})
		}
	}
	if unknown != "" {
		rc.markUnknown(unknown)
		return
	}
	for _, n := range unread {
		rc.warn(name, n)
	}
}

// shellRedirection is a word of redirections: [n]>, >>, >|, <, <>, >&,
// <& and the like, with or without its target.
var shellRedirection = regexp.MustCompile(`^[0-9]*(?:>>|>\||>&|<&|<>|>|<)(.*)$`)

// shellRedirectsOnly reports whether line is exec with nothing but
// redirections after it (or nothing at all), which does not replace the
// shell; a # word ends the line.
func shellRedirectsOnly(line string) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 || fields[0] != "exec" {
		return false
	}
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		if strings.HasPrefix(f, "#") {
			break
		}
		m := shellRedirection.FindStringSubmatch(f)
		if m == nil {
			return false
		}
		if m[1] == "" {
			// The target is the next word.
			i++
			if i >= len(fields) {
				return false
			}
		}
	}
	return true
}

// heredoc is a here-document a line opens: its delimiter, and whether
// leading tabs are taken off its lines (<<-).
type heredoc struct {
	delim string
	tabs  bool
}

// shellHeredocs returns the here-documents line opens (<<WORD or <<-WORD
// outside quotes and comments; not <<<), in order, with the quotes of
// their delimiters removed.
func shellHeredocs(line string) []heredoc {
	var out []heredoc
	inWord := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\':
			i++
			inWord = true
		case c == '\'' || c == '"':
			end := i + 1
			for end < len(line) && line[end] != c {
				if c == '"' && line[end] == '\\' {
					end++
				}
				end++
			}
			i, inWord = end, true
		case c == '#' && !inWord:
			return out
		case strings.HasPrefix(line[i:], "$((") || strings.HasPrefix(line[i:], "((") && !inWord:
			// Arithmetic, where << is a shift.
			end := strings.Index(line[i:], "))")
			if end < 0 {
				return out
			}
			i += end + 1
			inWord = true
		case c == '<' && strings.HasPrefix(line[i:], "<<") && !strings.HasPrefix(line[i:], "<<<"):
			i += 2
			h := heredoc{}
			if i < len(line) && line[i] == '-' {
				h.tabs = true
				i++
			}
			for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
			var delim strings.Builder
			// A quoted empty word ('' or "") is a delimiter too: the
			// here-document ends at an empty line.
			word := false
			for i < len(line) && !strings.ContainsRune(" \t;&|<>()", rune(line[i])) {
				word = true
				switch q := line[i]; q {
				case '\'', '"':
					end := strings.IndexByte(line[i+1:], q)
					if end < 0 {
						return out
					}
					delim.WriteString(line[i+1 : i+1+end])
					i += end + 2
				case '\\':
					if i+1 < len(line) {
						delim.WriteByte(line[i+1])
					}
					i += 2
				default:
					delim.WriteByte(q)
					i++
				}
			}
			if word {
				h.delim = delim.String()
				out = append(out, h)
			}
			i--
			inWord = false
		case c == ' ' || c == '\t' || c == ';' || c == '&' || c == '|' || c == '(' || c == ')':
			inWord = false
		default:
			inWord = true
		}
	}
	return out
}

func (rc *mavenrc) warn(file string, line int) {
	tool := rc.tool
	if tool == "" {
		tool = "Maven"
	}
	rc.warnings = append(rc.warnings, fmt.Sprintf("%s line %d sets %s in a way jvmup does not read (only plain assignments outside conditions and blocks are read); jvmup's lookups may differ from %s's", file, line, orList(rc.names(), "or"), tool))
}

// orList joins names as "a, b or c" (with the word given).
func orList(names []string, word string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + word + " " + names[len(names)-1]
}

// shellAssignments parses a line of only assignments ([export] NAME=value
// ...), expanding $NAME and ${NAME} with lookup and the line's earlier
// assignments. ok is false for any other line.
func shellAssignments(line string, lookup func(string) string) (out [][2]string, ok bool) {
	rest := line
	local := map[string]string{}
	get := func(n string) string {
		if v, ok := local[n]; ok {
			return v
		}
		return lookup(n)
	}
	exported := false
	for rest != "" {
		if r, found := strings.CutPrefix(rest, "export "); found {
			rest, exported = strings.TrimLeft(r, " \t"), true
		}
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || !shellName(rest[:eq]) {
			// export NAME [NAME...]: no assignment.
			word, after, _ := strings.Cut(rest, ";")
			names := strings.Fields(word)
			if !exported || len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return !shellName(n) }) {
				return nil, false
			}
			rest, exported = strings.TrimLeft(after, " \t"), false
			continue
		}
		name := rest[:eq]
		value, n, ok := shellWord(rest[eq+1:], get)
		if !ok {
			return nil, false
		}
		out = append(out, [2]string{name, value})
		local[name] = value
		rest = strings.TrimLeft(rest[eq+1+n:], " \t")
		if strings.HasPrefix(rest, ";") {
			rest, exported = strings.TrimLeft(rest[1:], " \t"), false
		}
		if strings.HasPrefix(rest, "#") {
			break
		}
	}
	return out, true
}

func shellName(s string) bool {
	if s == "" || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for _, c := range s {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// shellWord reads one shell word from s up to unquoted white space or ;,
// returning its value and the bytes read; ok is false for what jvmup does
// not evaluate (command substitution, unbalanced quotes, other
// expansions).
func shellWord(s string, get func(string) string) (string, int, bool) {
	var b strings.Builder
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == ';':
			return b.String(), i, true
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return "", 0, false
			}
			b.WriteString(s[i+1 : i+1+end])
			i += end + 2
		case c == '"':
			i++
			for {
				if i >= len(s) {
					return "", 0, false
				}
				d := s[i]
				if d == '"' {
					i++
					break
				}
				if d == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\", s[i+1]) >= 0 {
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				if d == '`' {
					return "", 0, false
				}
				if d == '$' {
					v, n, ok := shellExpand(s[i:], get)
					if !ok {
						return "", 0, false
					}
					b.WriteString(v)
					i += n
					continue
				}
				b.WriteByte(d)
				i++
			}
		case c == '\\' && i+1 < len(s):
			b.WriteByte(s[i+1])
			i += 2
		case c == '`' || c == '(' || c == ')' || c == '|' || c == '&' || c == '<' || c == '>':
			return "", 0, false
		case c == '$':
			v, n, ok := shellExpand(s[i:], get)
			if !ok {
				return "", 0, false
			}
			b.WriteString(v)
			i += n
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), i, true
}

// shellExpand expands $NAME or ${NAME} at the start of s.
func shellExpand(s string, get func(string) string) (string, int, bool) {
	if strings.HasPrefix(s, "${") {
		end := strings.IndexByte(s, '}')
		if end < 0 || !shellName(s[2:end]) {
			return "", 0, false
		}
		return get(s[2:end]), end + 1, true
	}
	n := 1
	for n < len(s) && (s[n] == '_' || s[n] >= 'a' && s[n] <= 'z' || s[n] >= 'A' && s[n] <= 'Z' || s[n] >= '0' && s[n] <= '9') {
		n++
	}
	if n == 1 || s[1] >= '0' && s[1] <= '9' {
		return "", 0, false
	}
	return get(s[1:n]), n, true
}

// readBatchRC reads the set commands of a batch rc file into rc: those
// outside any if, for or parenthesised block, before any goto or exit.
// Those after setlocal (until endlocal) are read for the file's own
// expansions only: cmd drops them when the called file ends. A set that is
// not read and names MAVEN_OPTS, MAVEN_ARGS or JAVA_HOME gets a warning.
// A line with more than one command (set A=1 & set B=2, endlocal & set
// "MAVEN_OPTS=%MAVEN_OPTS%") is not read either. The lines it does not
// read that may set a launcher's variable are kept in rc.sets, with the
// variables as cmd expands %NAME% there: where the line, or the
// parenthesised block that holds it, starts (#188). From the batch
// language's rules; not run on Windows.
func readBatchRC(rc *mavenrc, name, text string, lookup func(string) string) {
	if rc.maybe == nil {
		rc.maybe, rc.certain = map[string]bool{}, map[string]bool{}
	}
	// The scopes setlocal opens, innermost last: endlocal ends the
	// innermost, and those still open end with the file. saved holds,
	// for each, which variables were doubtful when it opened: what may
	// change in it is dropped with it.
	var locals []map[string]string
	var saved []*mavenrc
	restore := func() {
		last := saved[len(saved)-1]
		saved = saved[:len(saved)-1]
		rc.maybe, rc.certain, rc.any = last.maybe, last.certain, last.any
	}
	get := func(n string) string {
		for i := len(locals) - 1; i >= -1; i-- {
			vars := rc.vars
			if i >= 0 {
				vars = locals[i]
			}
			for k, v := range vars {
				if strings.EqualFold(k, n) {
					return v
				}
			}
		}
		return lookup(strings.ToUpper(n))
	}
	// frozen is rc as cmd expands %NAME% on a line: with the variables of
	// the setlocal scopes still open.
	frozen := func() *mavenrc {
		f := &mavenrc{vars: maps.Clone(rc.vars), maybe: maps.Clone(rc.maybe), certain: maps.Clone(rc.certain), any: rc.any}
		for _, l := range locals {
			maps.Copy(f.vars, l)
		}
		return f
	}
	// blockState is rc where the parenthesised block still open starts.
	var blockState *mavenrc
	depth := 0
	stopped := false
	// jumped is set after a goto or a call: the lines after a goto or an
	// exit may run then, at a label.
	jumped := false
	// unknown says where the file does what jvmup cannot follow (a call,
	// a goto, a set in a condition or loop, ...); unread are the lines
	// warned about one by one when it is known.
	unknown := ""
	var unread []int
	doubt := func(line int, why string) {
		if unknown == "" {
			unknown = fmt.Sprintf("%s line %d (%s)", name, line, why)
		}
	}
	defer func() {
		// cmd ends the scopes still open when the file ends.
		for len(saved) > 0 {
			restore()
		}
		if unknown != "" {
			rc.markUnknown(unknown)
			return
		}
		for _, n := range unread {
			rc.warn(name, n)
		}
	}()
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		lower := strings.ToLower(line)
		compound := batchCompound(line)
		if line == "" || strings.HasPrefix(line, "::") || lower == "rem" || strings.HasPrefix(lower, "rem ") || strings.HasPrefix(lower, "echo ") && !compound {
			continue
		}
		first := strings.ToLower(strings.Fields(line)[0])
		inBlock := depth > 0 || stopped
		state := blockState
		if depth == 0 || state == nil {
			state = frozen()
		}
		depth = max(depth+batchParens(line), 0)
		blockState = nil
		if depth > 0 {
			blockState = state
		}
		// runs is whether the line may run: not after a goto or an exit
		// that no jump leads past.
		runs := !stopped || jumped
		calls := batchCall.MatchString(line)
		jumped = jumped || calls || strings.HasPrefix(first, "goto")
		where := fmt.Sprintf("%s line %d", name, i+1)
		switch {
		case first == "setlocal" || strings.HasPrefix(first, "setlocal"):
			if !inBlock {
				locals = append(locals, map[string]string{})
				saved = append(saved, &mavenrc{maybe: maps.Clone(rc.maybe), certain: maps.Clone(rc.certain), any: rc.any})
			}
			if !compound {
				continue
			}
		case first == "endlocal":
			if !inBlock && len(locals) > 0 {
				locals = locals[:len(locals)-1]
				restore()
			}
			if !compound {
				continue
			}
		}
		block := inBlock
		switch {
		case first == "goto" || first == "exit" || strings.HasPrefix(first, "goto:") || first == "if" || first == "for" || strings.HasPrefix(line, "("):
			if !stopped {
				switch {
				case first == "goto" || strings.HasPrefix(first, "goto:"):
					doubt(i+1, "goto")
				case first == "exit" && block:
					doubt(i+1, "an exit that may not run")
				case first != "exit" && strings.Contains(lower, "set "):
					doubt(i+1, "a set in a condition or loop")
				}
			}
			stopped = stopped || first == "goto" || first == "exit" || strings.HasPrefix(first, "goto:")
			block = true
		case !stopped && (first == "call" || block && strings.Contains(lower, "set ")):
			doubt(i+1, first)
		case !stopped && compound && (calls || strings.Contains(lower, "set ")):
			doubt(i+1, "a line of more than one command")
		}
		rest, ok := cutFold(line, "set ")
		if !block && !stopped && ok && strings.HasPrefix(strings.TrimSpace(rest), "/") {
			doubt(i+1, "set "+strings.Fields(strings.TrimSpace(rest))[0])
		}
		if !ok || block || compound || strings.HasPrefix(strings.TrimSpace(rest), "/") {
			if rc.mentions(strings.ToUpper(line)) {
				unread = append(unread, i+1)
			}
			if runs {
				rc.recordBatchSet(rcSet{where: where, text: line, at: state.rcValues(line, true), again: stopped, batch: true}, calls, len(locals) > 0)
			}
			continue
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, `"`) {
			end := strings.LastIndexByte(rest, '"')
			if end <= 0 {
				rc.recordBatchSet(rcSet{where: where, text: line, at: state.rcValues(line, true), batch: true}, false, len(locals) > 0)
				continue
			}
			rest = rest[1:end]
		}
		k, v, found := strings.Cut(rest, "=")
		if !found || k == "" || strings.ContainsAny(k, " %") {
			rc.recordBatchSet(rcSet{where: where, text: line, at: state.rcValues(line, true), batch: true}, false, len(locals) > 0)
			continue
		}
		k = strings.ToUpper(k)
		vars := rc.vars
		if len(locals) > 0 {
			vars = locals[len(locals)-1]
		}
		vars[k] = batchExpand(v, get)
		// A value made from a variable jvmup may not know is not known
		// either (#188).
		at := state.rcValues(v, true)
		fromMaybe, fromAny := false, false
		for n, a := range at {
			fromMaybe = fromMaybe || rc.maybe[n]
			fromAny = fromAny || a.doubt
		}
		if len(locals) > 0 {
			// The scope ends with the file: what the variable held before
			// it may be doubtful still.
			rc.maybe[k] = rc.maybe[k] || fromMaybe
			continue
		}
		rc.maybe[k], rc.certain[k] = fromMaybe, !fromAny
		if fromMaybe && slices.Contains(launcherVariables, k) {
			rc.sets = append(rc.sets, rcSet{where: where, text: line, why: rcFromUnknown, names: []string{k}, at: at, batch: true})
		}
	}
}

// batchCall finds a call command on a batch line.
var batchCall = regexp.MustCompile(`(?i)(?:^|[\s&|(@])call(?:\s|:|$)`)

// batchSetName finds the variables the set commands of a batch line name:
// set NAME=, set "NAME=, set /p NAME=; set /a gives batchArithName.
var batchSetName = regexp.MustCompile(`(?i)(?:^|[\s&|(@])set\s+(?:/p\s*)?"?([^=\s"&|<>()]+)=`)

// batchArith finds the arithmetic of set /a on a batch line, up to the end
// of its command.
var batchArith = regexp.MustCompile(`(?i)(?:^|[\s&|(@])set\s+/a\s*([^&|]*)`)

// batchArithName finds the variables an expression of set /a assigns.
var batchArithName = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.]*)\s*(?:[-+*/%&|^]|<<|>>)?=`)

// batchReadName finds the variables a batch line expands: %NAME% (also
// %NAME:~0,4% and the like) and !NAME!, which delayed expansion reads.
var batchReadName = regexp.MustCompile(`%([A-Za-z_][^%\s:=]*)(?::[^%]*)?%|!([A-Za-z_][^!\s:=]*)(?::[^!]*)?!`)

// batchMaybeSet returns the variables a batch line may set, upper-cased:
// it names more than the line sets, never fewer.
func batchMaybeSet(line string) []string {
	var out []string
	for _, m := range batchSetName.FindAllStringSubmatch(line, -1) {
		if !strings.HasPrefix(m[1], "/") {
			out = append(out, strings.ToUpper(m[1]))
		}
	}
	for _, m := range batchArith.FindAllStringSubmatch(line, -1) {
		for _, a := range batchArithName.FindAllStringSubmatch(m[1], -1) {
			out = append(out, strings.ToUpper(a[1]))
		}
	}
	return out
}

// recordBatchSet records the batch line s, which jvmup does not read: the
// variables it may set are doubtful, and when one is a launcher's variable
// (every one after a call, which may set any) it is kept in rc.sets. local
// is set inside setlocal, whose changes cmd drops when the file ends: they
// never reach Maven.
func (rc *mavenrc) recordBatchSet(s rcSet, calls, local bool) {
	set := batchMaybeSet(s.text)
	for _, n := range set {
		rc.maybe[n] = true
	}
	if calls {
		rc.any, rc.certain = true, map[string]bool{}
	}
	if local {
		return
	}
	var names []string
	for _, n := range launcherVariables {
		if calls || slices.Contains(set, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return
	}
	lower := strings.ToLower(s.text)
	s.why = "a line jvmup does not read"
	switch {
	case calls:
		s.why = "call"
	case strings.Contains(lower, "set /p"):
		s.why = "set /p"
	case strings.Contains(lower, "set /a"):
		s.why = "set /a"
	case strings.Contains(lower, "for /f"):
		s.why = "for /f"
	}
	s.names = names
	rc.sets = append(rc.sets, s)
}

// batchCompound reports whether a batch line holds more than one command:
// an &, && , | or || outside double quotes and not escaped with ^.
func batchCompound(line string) bool {
	quoted := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '"':
			quoted = !quoted
		case c == '^' && !quoted:
			i++
		case (c == '&' || c == '|') && !quoted:
			return true
		}
	}
	return false
}

// batchParens is the change in parenthesis depth a batch line makes: (
// and ) outside double quotes and not escaped with ^.
func batchParens(line string) int {
	d, quoted := 0, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '"':
			quoted = !quoted
		case c == '^' && !quoted:
			i++
		case c == '(' && !quoted:
			d++
		case c == ')' && !quoted:
			d--
		}
	}
	return d
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// batchExpand replaces %NAME% with get(NAME); %% stays as it is.
func batchExpand(s string, get func(string) string) string {
	var b strings.Builder
	for {
		start := strings.IndexByte(s, '%')
		if start < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := strings.IndexByte(s[start+1:], '%')
		if end < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:start])
		if end == 0 {
			b.WriteString("%")
		} else {
			b.WriteString(get(s[start+1 : start+1+end]))
		}
		s = s[start+2+end:]
	}
}

// mavenrcGetenv is getenv with the variables the rc files set, as the
// mvn script sees them.
func mavenrcGetenv(getenv func(string) string, goos string) func(string) string {
	return mavenrcGetenvOf(getenv, goos, "")
}

// mavenrcGetenvOf is mavenrcGetenv for the mvn script at script.
func mavenrcGetenvOf(getenv func(string) string, goos, script string) func(string) string {
	return func(name string) string {
		rc := readMavenrcOf(getenv, goos, script)
		if v, ok := rc.vars[name]; ok && slices.Contains(rc.names(), name) {
			return v
		}
		return getenv(name)
	}
}

// mavenrcShellOf is getenv with every variable the rc files of the mvn
// script at script set, also those they do not export: the script sources
// them, so its own shell, and an eval in it, sees them all (#132).
// lookup tells a variable of the environment set empty from one not set
// (#144).
func mavenrcShellOf(getenv func(string) string, lookup func(string) (string, bool), goos, script string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if v, ok := readMavenrcOf(getenv, goos, script).vars[name]; ok {
			return v, true
		}
		return lookup(name)
	}
}

// MavenGetenv is the value of the environment variable name as the
// Maven that runs the build in dir (l; forBuild) runs with it:
// MAVEN_OPTS, MAVEN_ARGS and JAVA_HOME as its rc files leave them
// (readMavenrc), others from the environment.
func MavenGetenv(dir string, l MavenLauncher, name string) string {
	return defaultMavenEnv.forBuild(dir, l).getenv(name)
}

// shellSourceLine is a line that only sources a file: . FILE, alone or
// after a test that the file exists or can be read ([ -f FILE ] && . FILE,
// test -r FILE && . FILE). Not source FILE: dash, the sh of Debian and
// Ubuntu, has no source (it says "source: not found" and goes on), so only
// the shell knows whether the file is read.
var shellSourceLine = regexp.MustCompile(`^(?:(?:\[\s+-([fre])\s+([^\s;&|<>()` + "`" + `]+)\s+\]|test\s+-([fre])\s+([^\s;&|<>()` + "`" + `]+))\s*&&\s*)?\.\s+([^\s;&|<>()` + "`" + `]+)\s*(?:#.*)?$`)

// shellSourced reads a line of an rc file that sources a file (a line
// shellSourceLine matches): file is the file the shell reads, "" when a
// test before it fails, so the line does nothing; display the file as
// written. ok is false for another line, or one whose file jvmup cannot
// tell: a name without a /, which the shell looks up in PATH, a relative
// one, or one made from a variable jvmup does not know (#177).
func shellSourced(rc *mavenrc, line string, lookup func(string) string) (file, display string, ok bool) {
	m := shellSourceLine.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	test, tested := m[1]+m[3], m[2]+m[4]
	word := m[5]
	if tested != "" && tested != word {
		return "", "", false
	}
	for _, r := range shellReadName.FindAllStringSubmatch(word, -1) {
		if rc.doubtful(r[1]) {
			return "", "", false
		}
	}
	// A leading ~/ is HOME; ~user is not read.
	value, rest := "", word
	if strings.HasPrefix(word, "~/") {
		if value = lookup("HOME"); value == "" {
			return "", "", false
		}
		rest = word[1:]
	} else if strings.HasPrefix(word, "~") {
		return "", "", false
	}
	v, n, ok := shellWord(rest, lookup)
	if !ok || n != len(rest) {
		return "", "", false
	}
	value += v
	// Named in warnings without its quotes.
	display = strings.NewReplacer(`"`, "", "'", "").Replace(word)
	if !filepath.IsAbs(value) {
		return "", "", false
	}
	if test != "" {
		info, err := os.Stat(value)
		if err == nil && !info.Mode().IsRegular() && test != "f" {
			// A pipe or a device passes the test, and the shell then reads
			// it: jvmup does not, nor opens it, which may not return (#177).
			return "", "", false
		}
		exists := err == nil && info.Mode().IsRegular()
		if exists && test == "r" {
			f, err := os.Open(value)
			exists = err == nil
			if f != nil {
				f.Close()
			}
		}
		if !exists {
			return "", display, true
		}
	}
	return value, display, true
}

// readSourced reads the rc file at file, sourced from another as display,
// in place of the line that sources it; false when it is not a regular file
// (a pipe would not end), is larger than 1 MiB or cannot be read, or after
// 16 such files (a file that sources itself).
func readSourced(rc *mavenrc, display, file string, lookup func(string) string) bool {
	if info, err := os.Stat(file); rc.sourced >= 16 || err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	rc.sourced++
	readShellRC(rc, display, string(data), lookup)
	return true
}

// firstAnySetter names the first of words after which any variable may be
// set: ., source, eval and the like, or a call of a function.
func firstAnySetter(words []string, functions map[string]bool) string {
	for _, w := range words {
		switch {
		case shellAnySetters[w]:
			return w
		case functions[w]:
			return "a call of the function " + w
		}
	}
	return "a line that may set any variable"
}

// shellReaders are the commands that set a variable from their input.
var shellReaders = map[string]bool{"read": true, "mapfile": true, "readarray": true, "getopts": true, "for": true}

// inLoop reports whether blocks, the blocks still open (bodies: whether
// each is a function's body), hold a loop or a function body, whose lines
// may run again after those that follow them.
func inLoop(blocks []string, bodies []bool) bool {
	return slices.Contains(bodies, true) || slices.ContainsFunc(blocks, func(b string) bool {
		return slices.Contains(shellOpeners["done"], b)
	})
}

// recordSet records the line s (where, text, at, again), which jvmup does
// not read, when it may set a launcher variable (rcSet): those of set,
// every one after any may be set (anySet).
func (rc *mavenrc) recordSet(s rcSet, set []string, anySet bool, words []string) {
	line := s.text
	var names []string
	for _, n := range launcherVariables {
		if anySet || slices.Contains(set, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return
	}
	why := "a line jvmup does not read"
	switch {
	case anySet:
		why = firstAnySetter(words, rc.functions)
	case slices.ContainsFunc(strings.Fields(line), func(w string) bool { return shellReaders[strings.TrimLeft(w, "({!;&|")] }):
		why = "read"
	case strings.Contains(line, "$(") || strings.Contains(line, "`"):
		why = "a command substitution"
	}
	s.why, s.names = why, names
	rc.sets = append(rc.sets, s)
}

// shellExpandedNames returns the names of the variables a line of
// assignments expands: $NAME and ${NAME...} outside single quotes.
func shellExpandedNames(line string) []string {
	var out []string
	double := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\\':
			// Outside double quotes it quotes the next character; inside
			// them $, `, ", \ and a newline, and leaves another as it is,
			// which is no $ either.
			i++
		case '"':
			double = !double
		case '\'':
			// Text up to the next ' outside double quotes, also $'...'
			// (bash's ANSI-C quoting; dash reads $ and then '...'). Inside
			// double quotes ' is a character like any other (#177).
			if double {
				continue
			}
			j := strings.IndexByte(line[i+1:], '\'')
			if j < 0 {
				// Not shell jvmup can tell: every name counts as read.
				for _, m := range shellReadName.FindAllStringSubmatch(line[i:], -1) {
					out = append(out, m[1])
				}
				return out
			}
			i += j + 1
		case '$':
			if m := shellReadName.FindStringSubmatch(line[i:]); m != nil && strings.HasPrefix(line[i:], m[0]) {
				out = append(out, m[1])
			}
		}
	}
	return out
}
