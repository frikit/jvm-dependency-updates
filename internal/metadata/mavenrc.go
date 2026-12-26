package metadata

import (
	"fmt"
	"hash/maphash"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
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
	// they are for: nil and "" for Maven's (names); Ant's and Groovy's
	// (readLauncherRC).
	read []string
	tool string
	// exported are the variables a shell rc file exports (export NAME or
	// export NAME=value): with those the process environment already has,
	// they reach the programs the script then runs (mavenrcLookupOf).
	exported map[string]bool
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
	// always is set once a line makes any later assignment set another
	// variable or another value (declare -n, declare -l, a trap): no
	// variable is in certain from then on (#223).
	always bool
	// alwaysInBody is set once a file sourced in the body of a function would
	// set always: a call of a function does then (#244).
	alwaysInBody bool
	// anyWhere names the first line that may set any variable (file, line
	// and why), "" when none does.
	anyWhere string
	// sets are the lines that may set a variable a launcher puts on java's
	// or Maven's command line (launcherVariables) in a way jvmup does not
	// read (#177).
	sets []rcSet
	// secrets are the lines that may set another variable a password may
	// reach Maven's output from (secretVariable) in a way jvmup does not
	// read, one for each such variable (#227).
	secrets []rcSet
	// text is that of the shell rc files read, as mayExport reads it.
	text string
	// functions are the functions the files define: a call runs a body
	// jvmup skipped, also in a file other than the one that defines it.
	functions map[string]bool
	// state stands for vars and functions as they are: the same ones give the
	// same number (setVar, addFunction).
	state uint64
	// sourced counts the files read in place of the . that names them
	// (readSourced), and reads every file a . names, also those read only for
	// their passwords (maskSourced), for one limit (#236).
	sourced int
	reads   *rcReads
	// home is set once a line may set HOME, which ~ stands for, outside the
	// body of a function; homeInBody once one in a body does, which counts
	// after a call (mavenrc.any) (#236).
	home, homeInBody bool
	// ended is set once a line ends the mvn script (exit, exec of a
	// command): nothing after it runs, Maven included (#188).
	ended bool
	// history holds every value the lines jvmup reads gave each variable,
	// in order: a line that runs at another time (a function body, a
	// loop) may read any of them, and jvmup masks each (#188).
	history map[string][]string
	// undecided are the texts of the shell rc files whose effect jvmup
	// cannot tell; anyName is set when one of them runs a command that may
	// set or export a variable it does not name. mayTouch reads them.
	undecided []string
	anyName   bool
	// ifs is the first line that sets IFS (file and line), "" when none does:
	// the mvn script then splits the options elsewhere than at white space
	// (#223).
	ifs string
	// inEnv tells whether the environment holds a variable, also set to
	// nothing; nil when that is not known.
	inEnv func(name string) bool
	// defining are the shell rc files read so far that define functions.
	defining []shellRCFile
	// inputs records what the read looks at (memoRC); nil when nobody asks.
	inputs *rcInputs
}

// rcReads counts what jvmup reads of the files that the rc files source.
type rcReads struct {
	inputs *rcInputs
	files  int
	// seen are the files read, and bytes what reading them again took: a
	// large file of its own does not keep the next one from being read.
	seen  map[string]bool
	bytes int64
	// masked are the reads for passwords done, by the file and what its
	// lines read of the shell's state (maskSourced): whether each left HOME
	// changed (mavenrc.home, mavenrc.homeInBody), and whether it set
	// mavenrc.always and mavenrc.alwaysInBody.
	masked map[rcMaskedRead][4]bool
	// carried counts the lookups of mavenrc.carry.
	carried int
}

// rcMaskedRead is a file read for its passwords, with what its lines read of
// the shell's state.
type rcMaskedRead struct {
	file  string
	state uint64 // mavenrc.state
	home  bool   // mavenrc.homeDoubt
}

// rcSeed is the seed of mavenrc.state.
var rcSeed = maphash.MakeSeed()

// rcHash is the part of mavenrc.state of one variable (kind v) or function (f).
func rcHash(kind byte, name, value string) uint64 {
	var h maphash.Hash
	h.SetSeed(rcSeed)
	h.WriteByte(kind)
	h.WriteString(name)
	h.WriteByte(0)
	h.WriteString(value)
	return h.Sum64()
}

// setVar gives a variable a value.
func (rc *mavenrc) setVar(name, value string) {
	if old, ok := rc.vars[name]; ok {
		if old == value {
			return
		}
		rc.state ^= rcHash('v', name, old)
	}
	rc.state ^= rcHash('v', name, value)
	rc.vars[name] = value
}

// addFunction notes that the files define a function, or an alias.
func (rc *mavenrc) addFunction(name string) {
	if !rc.functions[name] {
		rc.state ^= rcHash('f', name, "")
		rc.functions[name] = true
	}
}

// The most files that the rc files source which jvmup reads, all together,
// and the most it reads of those it read before: a file may source itself.
// The . that names one more gets the warnings of a file jvmup does not read
// (#236).
const (
	maxRCReads     = 64
	maxRCReadBytes = 1 << 20
)

// read reads the regular file at file, unless it is larger than 1 MiB or
// passes the limits.
func (r *rcReads) read(file string) (string, bool) {
	info, err := r.inputs.stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || r.files >= maxRCReads {
		return "", false
	}
	// One file may have many names.
	same, err := filepath.EvalSymlinks(file)
	if err != nil || r.seen[same] && r.bytes+info.Size() > maxRCReadBytes {
		return "", false
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	r.files++
	if r.seen[same] {
		r.bytes += int64(len(data))
	}
	r.seen[same] = true
	return string(data), true
}

// shellRCFile is a shell rc file that defines functions: its text, and
// whether it runs a command that may set a variable it does not name
// (anyNameWords), also in a function body.
type shellRCFile struct {
	text    string
	anyName bool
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
	// unreached is set for a line after the mvn script ends (exit): it
	// never runs, so it gets no warning, but jvmup masks the values it
	// may give (#188).
	unreached bool
	// any is set for a line that may set any variable, whatever its name
	// (#227).
	any bool
	// batch is set for a Windows batch file that holds a line jvmup does
	// not read for certain (readBatchRC): text is then the whole file.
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

// lookups returns lookups that give each of names one value it may hold:
// one a line jvmup reads gave it (history), its value at a line (at), its
// value at the end of the files, or base's; other variables have their
// value at the end of the files. Every combination when there are at most
// 64, else as many lookups as a name has values, the i-th giving each name
// its i-th value (wrapping round), so that each value is in one (#188).
func (rc *mavenrc) lookups(names []string, at map[string]rcValue, base func(string) string) []func(string) string {
	var order []string
	values := map[string][]string{}
	for _, n := range names {
		if _, ok := values[n]; ok {
			continue
		}
		var vs []string
		add := func(v string) {
			if !slices.Contains(vs, v) {
				vs = append(vs, v)
			}
		}
		for _, v := range rc.history[n] {
			add(v)
		}
		if v, ok := rc.vars[n]; ok {
			add(v)
		}
		if a, ok := at[n]; ok && a.set {
			add(a.value)
		}
		add(base(n))
		order, values[n] = append(order, n), vs
	}
	total, widest := 1, 1
	for _, n := range order {
		total *= len(values[n])
		widest = max(widest, len(values[n]))
		if total > 64 {
			total = 65
		}
	}
	var combos []map[string]string
	if total <= 64 {
		combos = []map[string]string{{}}
		for _, n := range order {
			var next []map[string]string
			for _, c := range combos {
				for _, v := range values[n] {
					m := map[string]string{n: v}
					for k, x := range c {
						m[k] = x
					}
					next = append(next, m)
				}
			}
			combos = next
		}
	} else {
		for i := range widest {
			m := map[string]string{}
			for _, n := range order {
				m[n] = values[n][i%len(values[n])]
			}
			combos = append(combos, m)
		}
	}
	out := make([]func(string) string, 0, len(combos))
	for _, c := range combos {
		out = append(out, func(n string) string {
			if v, ok := c[n]; ok {
				return v
			}
			if v, ok := rc.vars[n]; ok {
				return v
			}
			return base(n)
		})
	}
	return out
}

// The most lookups carry makes for all rc files, the most values it gives a
// variable, and the longest.
const (
	maxRCCarried     = 4096
	maxRCCarriedEach = 512
	maxRCCarriedLen  = 4096
)

// carry adds to the history of the variables that line, one jvmup reads, sets
// the values they have with each value that those it reads (reads) may hold: a
// password that a file sourced in a block gives P is also in Q after Q=$P
// (#238).
func (rc *mavenrc) carry(line string, reads []string, lookup func(string) string) {
	if len(reads) == 0 || rc.reads.carried >= maxRCCarried ||
		slices.ContainsFunc(reads, func(n string) bool { return len(rc.history[n]) > maxRCCarried/8 }) {
		// lookups takes time with the square of the values.
		return
	}
	for _, get := range rc.lookups(reads, nil, lookup) {
		if rc.reads.carried >= maxRCCarried {
			return
		}
		rc.reads.carried++
		assigns, _, _ := shellAssignments(line, func(name string) (string, bool, bool) {
			v := get(name)
			return v, v != "", true
		})
		for _, a := range assigns {
			if h := rc.history[a[0]]; len(h) < maxRCCarriedEach && len(a[1]) <= maxRCCarriedLen && !slices.Contains(h, a[1]) {
				rc.history[a[0]] = append(h, a[1])
			}
		}
	}
}

// rcValues returns the variables text expands ($NAME, ${NAME...}), and those
// it adds to (NAME+=), as rc holds them now (rcValue).
func (rc *mavenrc) rcValues(text string) map[string]rcValue {
	out := map[string]rcValue{}
	add := func(n string) {
		v, set := rc.vars[n]
		out[n] = rcValue{value: v, set: set, doubt: rc.maybe[n] || rc.doubtful(n)}
	}
	for _, m := range shellReadName.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, a := range assignmentsOf(text, func(n string) bool { return slices.Contains(launcherVariables, n) || secretVariable(n) }) {
		if a.adds {
			add(a.name)
		}
	}
	return out
}

// shellVars is lookup as the lines of a shell rc file see a variable: one a
// line set, or the environment holds (rc.inEnv), is set, also to nothing;
// one a line jvmup does not read may set is not known.
func (rc *mavenrc) shellVars(lookup func(string) string) shellVars {
	return func(name string) (string, bool, bool) {
		_, set := rc.vars[name]
		v := lookup(name)
		return v, set || v != "" || rc.inEnv != nil && rc.inEnv(name), !rc.doubtful(name)
	}
}

// launcherVariables are the variables whose words a Maven launcher puts on
// java's or Maven's command line: an rc file that sets them sets options.
var launcherVariables = []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_DEBUG_OPTS", "MAVEN_CONFIG"}

// secretVariable reports whether a password may reach Maven's output from the
// variable name of its environment, the launcher variables apart: its name
// looks like that of a password or a token, or the JVM reads options from it,
// whose -D options a build may print (JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and
// _JAVA_OPTIONS; IBM_JAVA_OPTIONS and OPENJ9_JAVA_OPTIONS) (#227).
func secretVariable(name string) bool {
	return !slices.Contains(launcherVariables, name) && (redact.SecretName(name) || jvmOptionVariable(name))
}

func jvmOptionVariable(name string) bool {
	return name == "JAVA_TOOL_OPTIONS" || strings.HasSuffix(name, "JAVA_OPTIONS")
}

// doubtful reports whether the rc files may set the variable name in a
// way jvmup does not read (maybe, any).
func (rc *mavenrc) doubtful(name string) bool {
	return rc.maybe[name] || rc.any && (rc.always || !rc.certain[name])
}

// shellSetters are the commands whose arguments name variables they may
// set or unset.
var shellSetters = map[string]bool{"read": true, "for": true, "getopts": true, "mapfile": true, "readarray": true, "unset": true, "select": true,
	"export": true, "readonly": true, "local": true, "declare": true, "typeset": true}

// shellAnySetters are the commands after which any variable may be set.
var shellAnySetters = map[string]bool{".": true, "source": true, "eval": true, "trap": true, "command": true, "builtin": true}

// shellSetName finds NAME= and NAME+= at the start of a word, also of an
// element of an array (bash gives $NAME the value of NAME[0]).
var shellSetName = regexp.MustCompile("(?:^|[\\s;&|(){}!`\"'])([A-Za-z_][A-Za-z0-9_]*)(?:\\[[^\\]]*\\])?\\+?=")

// shellReadName finds the $NAME and ${NAME...} a line reads.
var shellReadName = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)

// shellMaybeSet returns the variables line may set, read as text: its
// NAME= words, ${NAME:=word} and ${NAME=word}, and the names after read,
// for, export and the like. It names more than the line sets; what it does
// not find is for indirectSets.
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
		// The command after a separator: true&&read P.
		if !shellSetters[f[strings.LastIndexAny(f, "({!;&|")+1:]] {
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

// anyNameWords are the shell commands that may set, export or unset a
// variable whose name the file does not spell out.
var anyNameWords = map[string]bool{"eval": true, "source": true, ".": true, "command": true, "builtin": true}

// mayTouch reports whether a shell rc file whose effect jvmup cannot tell may
// set, export or unset the variable name: one that names it as a word
// (also in a condition, a function or an unset), or one that may set any
// variable (anyName). Unlike doubtful it also counts a variable that a
// later line assigns: whether it is exported (set -a, declare -x) is not
// known.
func (rc *mavenrc) mayTouch(name string) bool {
	if rc.anyName {
		return true
	}
	if len(rc.undecided) == 0 {
		return false
	}
	return slices.ContainsFunc(rc.undecided, wordPattern(name).MatchString)
}

// shellExportWords finds the commands that may export a variable they name, or
// give it to a program; shellExportAll set -a, after which every assignment
// exports.
var (
	shellExportWords = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:export|declare|typeset|local|env|exec)(?:[^A-Za-z0-9_]|$)`)
	shellExportAll   = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])set[ \t].*(?:-[A-Za-z]*a|allexport)`)
)

// mayExport reports whether the variable name, which the rc files set, may
// reach the programs the mvn script runs: the environment holds it, or a line
// of the files that names it, or all of them, may export it. It reads the
// lines as text, without their quotes (#227).
func (rc *mavenrc) mayExport(name string) bool {
	if rc.any || rc.anyName || rc.inEnv == nil || rc.inEnv(name) || shellExportAll.MatchString(rc.text) {
		return true
	}
	named := wordPattern(name)
	return slices.ContainsFunc(strings.Split(rc.text, "\n"), func(l string) bool { return named.MatchString(l) && shellExportWords.MatchString(l) })
}

// wordPattern matches name as a word: not inside a longer name.
func wordPattern(name string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_])`)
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
func readMavenrc(lookupEnv func(string) (string, bool), goos string) mavenrc {
	return readMavenrcOf(lookupEnv, goos, "")
}

// readMavenrcOf is readMavenrc for the mvn script at script ("" for the
// mvn on PATH), whose system rc files it reads.
func readMavenrcOf(lookupEnv func(string) (string, bool), goos, script string) mavenrc {
	config, inEnv := wrapperMain(script), func(name string) bool {
		_, set := lookupEnv(name)
		return set
	}
	if v, _ := lookupEnv("MAVEN_SKIP_RC"); v != "" {
		return mavenrc{vars: map[string]string{}, config: config, inEnv: inEnv}
	}
	if goos == "windows" {
		return readMavenrcFiles(lookupEnv, goos, script, config, nil, nil)
	}
	files := mavenrcSystemFiles(script)
	if home, _ := lookupEnv("HOME"); home != "" {
		files = append(slices.Clone(files), filepath.Join(home, ".mavenrc"))
	}
	rc := memoRC(goos, config, files, lookupEnv, func(in *rcInputs) mavenrc {
		return readMavenrcFiles(in.lookup(lookupEnv), goos, script, config, files, in)
	})
	rc.inEnv = inEnv
	return rc
}

// readMavenrcFiles reads files, the shell rc files of readMavenrcOf, or on
// Windows the batch files of script. in records what it looks at.
func readMavenrcFiles(lookupEnv func(string) (string, bool), goos, script string, config bool, files []string, in *rcInputs) mavenrc {
	getenv := func(name string) string {
		v, _ := lookupEnv(name)
		return v
	}
	rc := mavenrc{vars: map[string]string{}, config: config, inputs: in, inEnv: func(name string) bool {
		_, set := lookupEnv(name)
		return set
	}}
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
	for _, file := range files {
		in.stat(file)
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		name := file
		if home := getenv("HOME"); home != "" && file == filepath.Join(home, ".mavenrc") {
			name = "~/.mavenrc"
		}
		if !rc.ended {
			readShellRC(&rc, name, string(data), lookup)
			continue
		}
		// The mvn script ended before: it sources no later file (#188).
		// jvmup still masks the values the file gives the launcher
		// variables, as it did before; masking more does no harm.
		maskShellRC(&rc, name, string(data), lookup)
	}
	return rc
}

// maskShellRC reads a shell rc file only for the values it may give the
// variables a password may reach Maven's output from, which jvmup then masks:
// a file that is not sourced, or that jvmup is not sure is. The variables stay
// as they are, and its lines get no warning. dead is what rc would be after
// the file.
func maskShellRC(rc *mavenrc, name, text string, lookup func(string) string) (dead mavenrc) {
	dead = mavenrc{vars: maps.Clone(rc.vars), config: rc.config, inputs: rc.inputs, inEnv: rc.inEnv, history: rc.history, functions: maps.Clone(rc.functions), state: rc.state,
		sourced: rc.sourced, reads: rc.reads, home: rc.homeDoubt(), alwaysInBody: rc.alwaysInBody}
	readShellRC(&dead, name, text, func(name string) string {
		if v, ok := dead.vars[name]; ok {
			return v
		}
		return lookup(name)
	})
	rc.text += dead.text
	for _, s := range dead.sets {
		s.unreached = true
		rc.sets = append(rc.sets, s)
	}
	for _, s := range dead.secrets {
		s.unreached = true
		rc.secrets = append(rc.secrets, s)
	}
	for _, n := range launcherVariables {
		if v, ok := dead.vars[n]; ok && v != rc.vars[n] {
			rc.sets = append(rc.sets, rcSet{where: name, text: n + "='" + strings.ReplaceAll(v, "'", `'\''`) + "'", unreached: true})
		}
	}
	return dead
}

// names are the variables of the rc files that jvmup reads, and whose
// skipped lines get a warning: MAVEN_OPTS, MAVEN_ARGS, MAVEN_DEBUG_OPTS
// (#177) and JAVA_HOME, and for a JAR-based Maven wrapper MAVEN_CONFIG in
// place of MAVEN_ARGS; and MAVEN_BASEDIR, which names the folder whose .mvn
// Maven 3 reads (mavenEnv.baseDir) (#155).
func (rc *mavenrc) names() []string {
	if rc.read != nil {
		return rc.read
	}
	if rc.config {
		return []string{"MAVEN_OPTS", "MAVEN_CONFIG", "MAVEN_DEBUG_OPTS", "JAVA_HOME", "MAVEN_BASEDIR"}
	}
	return []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_DEBUG_OPTS", "JAVA_HOME", "MAVEN_BASEDIR"}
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
	openers := shellOpeners[w]
	for i := len(blocks) - 1; i >= 0; i-- {
		if len(openers) == 1 && blocks[i] == openers[0] || len(openers) > 1 && slices.Contains(openers, blocks[i]) {
			return blocks[:i]
		}
	}
	return blocks
}

// shellPrefixWords are reserved words after which a command starts.
var shellPrefixWords = map[string]bool{"then": true, "else": true, "elif": true, "do": true, "!": true, "if": true, "while": true, "until": true, "{": true, "(": true}

// shellJoinedWhy is why a line that jvmup may take for one in the body of a
// function written name(){ leaves the file unknown. lines are those up to it:
// jvmup takes the } of such a function in a { } for that of the { }, so the
// line may be after the function, still in the { } (#247).
func shellJoinedWhy(lines []string) string {
	var blocks []string
	var bodies []bool
	function := false // also with its { on the next line
	for _, line := range lines {
		for _, w := range shellCommandWords(strings.ReplaceAll(line, "(){", "() {")) {
			switch d := shellBlockWords[w]; {
			case w == "()":
				function = true
			case d > 0:
				blocks, bodies = append(blocks, w), append(bodies, function && (w == "{" || w == "("))
				function = false
			case d < 0:
				blocks = closeShellBlock(blocks, w)
				bodies = bodies[:len(blocks)]
				function = false
			default:
				function = false
			}
		}
	}
	switch {
	case slices.Contains(bodies, true):
		return "in a function, which may not run"
	case len(blocks) > 0:
		return "in a condition, loop, subshell or { } group, which may not run"
	}
	return "after a function whose end jvmup may misplace"
}

// shellJoinedBraces reads a line with a function written name(){: ends are the }
// on it that end what an earlier line opened, and open the { it leaves open,
// 0 when it ends each such function itself.
func shellJoinedBraces(line string) (ends, open int) {
	var blocks []string
	functions, function := []int{}, false
	for _, w := range shellCommandWords(strings.ReplaceAll(line, "(){", "() {")) {
		switch d := shellBlockWords[w]; {
		case w == "()":
			function = true
		case d > 0:
			if function && w == "{" {
				functions = append(functions, len(blocks))
			}
			blocks, function = append(blocks, w), false
		case d < 0:
			left := closeShellBlock(blocks, w)
			if w == "}" && len(left) == len(blocks) {
				ends++
			}
			blocks = left
			for n := len(functions); n > 0 && functions[n-1] >= len(blocks); n-- {
				functions = functions[:n-1]
			}
		}
	}
	if len(functions) == 0 {
		return ends, 0
	}
	for _, b := range blocks[functions[0]:] {
		if b == "{" {
			open++
		}
	}
	return ends, open
}

// shellInnerEnd stands for a ) that ends no block (shellCommandWords).
const shellInnerEnd = "$)"

// shellInnerBrace is shellInnerEnd with a } right after it, which goes on with
// the word ({a,$(b)}).
const shellInnerBrace = "$)}"

// shellInnerOpen stands for a $( or the ( of an array whose ) jvmup may take for
// that of a block: the line does not end it, or a case is in it.
const shellInnerOpen = "$("

// shellCommandWords returns the first word of each command on a line, as
// the shell finds reserved words there: at the start, after ;, &, |, (
// and ), and after a reserved word that starts a command (then, do, ...).
// Quotes and escapes are skipped over; a # starting a word ends the line.
// A function definition (name() or function name) gives "()", and command -v
// or -V, which only tells what a name is, "type" (#227); the ) of a $(...) or
// an array shellInnerEnd, shellInnerBrace or shellInnerOpen.
func shellCommandWords(line string) []string {
	var out []string
	atStart, inWord, name, closed := true, false, false, false
	// braces counts the ${ still open, and command is the length of out after
	// a command's first word until the next one starts.
	braces, command := 0, 0
	// parens are the ( still open: whether each opens a block, or else ($(...),
	// an array) belongs to an assignment, after which a command may start.
	// cases counts the case commands open in it, whose arms end with a ) too.
	type paren struct {
		block, assigns bool
		cases          int
	}
	var parens []paren
	// prints is whether the command is an echo or a printf, whose arguments
	// assign nothing.
	prints := false
	i := 0
	var word strings.Builder
	endWord := func() {
		if !inWord {
			return
		}
		w := word.String()
		word.Reset()
		inWord = false
		if !atStart {
			// A block's last word may follow that of one in it without a ;
			// (if ...; fi }): sh and dash end both (#238).
			if closed = closed && shellBlockWords[w] < 0; closed {
				out = append(out, w)
			}
			return
		}
		closed = shellBlockWords[w] < 0
		switch {
		case name:
			// The name after function; of function name(){ too.
			if name = false; strings.HasSuffix(w, "(){") {
				out = append(out, w)
			}
			return
		case strings.HasSuffix(w, "()") && !strings.HasSuffix(w, "=()") || w == "function":
			out = append(out, "()")
			atStart, name = true, w == "function"
			return
		}
		if w == "command" && asksCommand(line[i:]) {
			w = "type"
		}
		out = append(out, w)
		if n := len(parens); n > 0 && w == "case" {
			parens[n-1].cases++
		} else if n > 0 && w == "esac" && parens[n-1].cases > 0 {
			parens[n-1].cases--
		}
		prints = w == "echo" || w == "printf"
		if atStart = shellPrefixWords[w]; !atStart && shellBlockWords[w] == 0 {
			command = len(out)
		}
	}
	for ; i < len(line); i++ {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			endWord()
		case c == ';' || c == '&' || c == '|':
			endWord()
			atStart, closed = true, false
		case c == '(' || c == ')':
			if inWord && c == '(' && i+1 < len(line) && line[i+1] == ')' {
				word.WriteString("()")
				i++
				continue
			}
			alone, assigns := !inWord, shellAssignmentWord.MatchString(word.String())
			endWord()
			assigns = assigns && !prints
			if end := strings.TrimLeft(line[i+1:], " \t"); c == '(' && alone && command > 0 && command == len(out) && line[i-1] <= ' ' && strings.HasPrefix(end, ")") &&
				len(strings.Fields(line[:i])) > 0 && strings.HasSuffix(strings.TrimRight(line[:i], " \t"), out[command-1]) {
				// name () defines a function too.
				out[command-1], command = "()", 0
				i, atStart = len(line)-len(end), true
				continue
			}
			if c == ')' {
				p := paren{block: true}
				if n := len(parens); n > 0 {
					p, parens = parens[n-1], parens[:n-1]
				}
				if !p.block && p.cases > 0 {
					// The ) of a case arm: that of the $( comes later.
					out = append(out, shellInnerOpen)
					atStart = p.assigns
					continue
				}
				if !p.block {
					out = append(out, shellInnerEnd)
					if i+1 < len(line) && line[i+1] == '}' && braces == 0 {
						out[len(out)-1] = shellInnerBrace
					}
					atStart = p.assigns
					continue
				}
			} else {
				parens = append(parens, paren{block: atStart, assigns: assigns})
			}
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
		case c == '}' && braces > 0:
			// The end of ${NAME...}, also after a $(...) in it.
			if braces--; inWord {
				word.WriteByte(c)
			} else {
				atStart = false
			}
		default:
			if c == '$' && i+1 < len(line) {
				switch line[i+1] {
				case '{':
					braces++
				case '$':
					// The shell's process ID: $${ opens nothing.
					word.WriteByte(c)
					i++
				}
			}
			word.WriteByte(c)
			inWord = true
		}
	}
	endWord()
	for _, p := range parens {
		if !p.block {
			return append(out, shellInnerOpen)
		}
	}
	return out
}

// asksCommand reports whether args, what follows the word command, make it tell
// what a name is, without running it: -v or -V among its options, as written
// (observed with macOS's sh, dash and bash 5: command -p -v export A=x sets
// nothing, command -p export A=x and command -- export A=x do) (#227).
func asksCommand(args string) bool {
	for {
		args = strings.TrimLeft(args, " \t")
		n := shellWordLen(args)
		o := strings.Trim(args[:n], `"'`)
		if len(o) < 2 || o[0] != '-' || strings.Trim(o[1:], "pvV") != "" {
			return false
		}
		if strings.ContainsAny(o, "vV") {
			return true
		}
		args = args[n:]
	}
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
// function name. The name may be any word without quotes, as in bash (my+f).
var shellFunctionName = regexp.MustCompile("(?:^|[;&|{()]\\s*|\\b(?:then|else|do)\\s+)(?:function\\s+([^\\s;&|(){}<>\"'`$\\\\=]+)|([^\\s;&|(){}<>\"'`$\\\\=]+)\\s*\\(\\s*\\))")

// shellBraceName finds a function whose name starts with a {, as bash reads
// {f() (#244).
var shellBraceName = regexp.MustCompile("(?:^|[\\s;&|(])\\{[^\\s;&|(){}<>\"'`$\\\\=]+\\s*\\(\\s*\\)")

// shellReadAs are the commands jvmup reads as the shell's own without a look at
// the functions of the files: what a line with one does is not known once the
// files define a function or an alias of that name (#238).
var shellReadAs = map[string]bool{"command": true, "test": true, "[": true, "[[": true, "export": true, "exit": true, "return": true, "exec": true, ".": true}

// shellAssignmentWord matches a command word that assigns a variable.
var shellAssignmentWord = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[^]]*\])?\+?=`)

// readShellRC reads the assignments of a shell rc file into rc: lines of
// only assignments outside any block. A line that opens, closes or holds
// a block or a function, and every line inside one, is not read; one that
// names MAVEN_OPTS, MAVEN_ARGS or JAVA_HOME gets a warning. After a
// return, exit or exec on a line of its own outside any block the rest is
// not read either. Function bodies are skipped: a function runs only when
// called, and a call (also of a function an earlier rc file defines, as
// the mvn script sources them all in one shell: checked with Maven 3.9.16,
// a function of a system mavenrc that ~/.mavenrc calls exported an empty
// version, #178), like any command that may set variables in a way
// jvmup does not follow (eval, source, read, set, an assignment in a
// condition or loop, a return or exit that may not run, ...), leaves what
// the file sets unknown (rc.unknown), with one warning for the file. A
// line that only sources a file with . by a path jvmup can tell
// (. ~/.secrets, [ -f "$HOME/x" ] && . "$HOME/x"; shellSourced) is read as
// that file's lines, in its place (#177); another source is such a
// command, and the file it names is read for its passwords (maskSourced)
// (#232). The lines it does not read that may set a launcher's variable
// are kept in rc.sets (#177).
func readShellRC(rc *mavenrc, name, text string, lookup func(string) string) {
	if rc.maybe == nil {
		// What the shell sets itself, as read without a name does (#223).
		rc.maybe, rc.certain = map[string]bool{"REPLY": true, "MAPFILE": true, "OPTARG": true, "BASH_REMATCH": true}, map[string]bool{}
	}
	if rc.functions == nil {
		rc.functions = map[string]bool{}
	}
	if rc.reads == nil {
		rc.reads = &rcReads{inputs: rc.inputs, seen: map[string]bool{}, masked: map[rcMaskedRead][4]bool{}}
	}
	if rc.history == nil {
		rc.history = map[string][]string{}
	}
	// The opening words of the blocks still open, and whether each is a
	// function's body.
	var blocks []string
	var bodies []bool
	inBody := func() bool { return slices.Contains(bodies, true) }
	// plainBody is set in the body of a function whose calls jvmup finds
	// (shellPlainFunction).
	plainBody := false
	stopped, unknown := false, ""
	// open is set once a line goes on on the next (shellOpenAtEnd): jvmup
	// then cannot be sure a later exit or exec runs on its own, nor that a
	// later line that sources a file runs (#188).
	open := false
	// The lines that name MAVEN_OPTS, MAVEN_ARGS or JAVA_HOME and are not
	// read: warned about one by one unless the whole file is unknown.
	var unread []int
	functions := rc.functions
	// own are the functions this file defines, earlier those defined before
	// it, which it may call before it redefines one.
	earlier := maps.Clone(functions)
	own := map[string]bool{}
	// The here-documents still open: their lines are input to a command,
	// not commands, up to their delimiter.
	var heredocs []heredoc
	// anyName is set when the file runs a command that may set a variable
	// it does not name, also in a function body.
	anyName := false
	rc.text += strings.NewReplacer("\r\n", "\n", "\\\n", "", "\\", "", `"`, "", "'", "").Replace(text) + "\n"
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	// lost records that jvmup cannot follow the file from a line on (0 for its
	// end), or may not read all of it as the shell does: why says so. Any
	// variable may then be set, there or by any later line (#238).
	isLost := false
	lost := func(line int, why string) {
		if isLost {
			return
		}
		isLost = true
		where := name
		if line > 0 {
			where = fmt.Sprintf("%s line %d", name, line)
		}
		if unknown == "" {
			unknown = where + " (" + why + ")"
		}
		if rc.anyWhere == "" {
			rc.anyWhere = unknown
		}
		rc.any, rc.always, rc.certain, rc.home, anyName = true, true, map[string]bool{}, true, true
		rc.sets = append(rc.sets, rcSet{where: where, why: why, names: slices.Clone(launcherVariables), any: true})
	}
	// loose counts the { that open no block here: before a \ at a line's end,
	// and in name(){, whose lines jvmup reads as the file's own, to mask what
	// they set. A } each then ends none. joined has loose as it was before each
	// of the latter: a line in such a body that sets or ends something may never
	// run.
	loose := 0
	var joined []int
	// read are the lines read so far, without those of here-documents.
	var read []string
	// openedAt is the line that opened the outermost block still open.
	openedAt := 0
	// misread is set after a quote that does not end: jvmup no longer knows
	// where one starts, and joins no lines for them.
	misread := false
	// tail is the . FILE at the end of line tailOf, read after the rest of it
	// (shellSourceTail): tailFile, shown as tailName, as known before the rest.
	// tailDoubt is set when the shell expands the name before the assignments
	// on the line (F=.a . "$HOME/$F") and jvmup does not know it then (#232).
	tail, tailOf, tailFile, tailName, tailDoubt := "", 0, "", "", false
	for next := 0; next < len(lines) || tail != ""; {
		var i int
		var raw string
		isTail := tail != ""
		if isTail {
			i, raw, tail = tailOf, tail, ""
		} else {
			i, raw = next, lines[next]
			next++
		}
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
		line, more, unended := shellWholeLine(raw, lines[next:], misread)
		next += more
		misread = misread || unended
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		heredocs = shellHeredocs(line)
		read = append(read, line)
		wasOpen := open || isTail
		open = open || shellOpenAtEnd(line)
		if rc.tool == "" && !stopped && len(heredocs) == 0 {
			var file, display string
			var ok, doubt bool
			if len(blocks) == 0 || isTail {
				file, display, doubt, ok = shellSourced(rc, line, lookup)
				// In a block the line may run at another time, or never.
				doubt = doubt || len(blocks) > 0 || isTail && tailDoubt
			}
			// The rest of a tail's line may have changed a variable in the
			// file's name: F=.b; . "$HOME/$F" reads the new one's file, but
			// F=.b . "$HOME/$F" the old one's. Both are read then. When
			// jvmup is not sure of the name, it reads the file it knows for
			// its passwords, and handles the . below as one it does not read.
			before := isTail && tailFile != "" && (!ok || file != tailFile)
			if before || ok && doubt {
				ended := rc.ended
				if before {
					readSourced(rc, tailName, tailFile, lookup)
				}
				if ok && doubt {
					readSourced(rc, display, file, lookup)
				}
				rc.ended = ended
				rc.markUnknown(fmt.Sprintf("%s line %d (a . that may not run)", name, i+1))
				rc.any, rc.certain, rc.anyName = true, map[string]bool{}, true
			}
			if ok && !doubt {
				// . file, which runs the file's lines in this shell: jvmup
				// reads them in their place, for Maven's rc files, whose
				// scripts were checked (#177).
				ended := rc.ended
				if len(joined) > 0 && !isLost {
					lost(i+1, shellJoinedWhy(read))
				}
				if file == "" || readSourced(rc, display, file, lookup) {
					if wasOpen {
						// The line may not run, or not on its own: an exit
						// in the file may not end this one (#188).
						rc.ended = ended
						rc.markUnknown(fmt.Sprintf("%s line %d (a . that may not run)", name, i+1))
						rc.any, rc.certain, rc.anyName = true, map[string]bool{}, true
					}
					// An exit there ends this file too (#188).
					stopped = rc.ended
					continue
				}
			} else if !isTail {
				// [ -n "$X" ] && . FILE, also on two lines: the file may run,
				// so what it sets counts as doubtful, and is masked. So does
				// any . FILE alone on the last of the lines joined, whatever
				// is before it.
				head, last, own, found := shellSourceTail(line)
				if !found && more > 0 && !strings.Contains(line, "\n") {
					last = strings.TrimSpace(lines[next-1])
					// The \ stays: { with it opens no block here, inside
					// which the file would not be read.
					head, found = strings.CutSuffix(line, strings.TrimRight(lines[next-1], " \t"))
					head += "\\"
				}
				if found {
					if _, ok := shellSourceOf(last); ok {
						line, tail, tailOf = strings.TrimSpace(head), last, next-1
						var doubt, known bool
						tailFile, tailName, doubt, known = shellSourced(rc, last, lookup)
						tailDoubt = own && (doubt || !known)
					}
				}
				if !ok {
					maskSourced(rc, line, inBody(), plainBody && !strings.Contains(line, "(") && !strings.Contains(line, "function"), lookup)
				}
			}
		}
		block := len(blocks) > 0 || stopped
		// whole is whether all of the line is in the body of a function.
		whole := inBody()
		// again is whether the line is in a loop or a function body, which
		// may run after the lines that follow it.
		again := inLoop(blocks, bodies)
		before := rc.rcValues(line)
		words := shellCommandWords(line)
		if shellLooseBrace.MatchString(line) {
			loose++
		}
		joinedName := slices.ContainsFunc(words, func(w string) bool { return strings.HasSuffix(w, "(){") })
		// ends are the } on a line with a name(){ that end what an earlier line
		// opened, and opened the blocks at its start.
		ends, opened := 0, len(blocks)
		joinedOpen := 0
		if joinedName {
			ends, joinedOpen = shellJoinedBraces(line)
		}
		ran := !stopped
		defined := 0
		for _, m := range shellFunctionName.FindAllStringSubmatch(line, -1) {
			rc.addFunction(m[1] + m[2])
			own[m[1]+m[2]] = true
			defined++
			if ran && shellReadAs[m[1]+m[2]] && (joinedName || slices.Contains(words, "()")) {
				lost(i+1, "a function named "+m[1]+m[2])
			}
		}
		if ran {
			for _, w := range words {
				if w == "()" {
					defined--
				}
			}
			if defined < 0 {
				lost(i+1, "a function whose name jvmup does not read")
			}
		}
		if ran && (joinedName || slices.Contains(words, "()")) && shellBraceName.MatchString(line) {
			lost(i+1, "a function whose name starts with a {")
		}
		redirects, command := shellExecKind(line)
		commands := line
		if k := strings.IndexByte(line, '`'); wasOpen && strings.Count(line, "`")%2 == 1 {
			// The end of a `...` an earlier line opened.
			commands = line[k+1:]
		}
		indirect := rc.indirectSets(commands, inBody(), lookup)
		if unended && indirect.why == "" {
			// Shells stop on a quote that never ends: jvmup misread it.
			indirect.any, indirect.always, indirect.why = true, true, "a quote that does not end"
		}
		function := false
		var doubts []string
		// anySet is whether the line may set any variable.
		anySet := false
		// after is set when a command follows the end of a function's body.
		after, startedInBody := false, whole
	words:
		for k, w := range words {
			// The blocks below the innermost were looked at before: only a word
			// before opened one, and again stays set (#250).
			again = again || inLoop(blocks[max(0, len(blocks)-1):], bodies)
			anyName = anyName || anyNameWords[w] || indirect.any || indirect.inBody
			body := inBody()
			if w == "(" && k+1 < len(words) && words[k+1] == "(" && !body && !stopped {
				doubts = append(doubts, "arithmetic")
			}
			switch d, opens := shellBlockWords[w]; {
			case opens && d > 0:
				if !inBody() {
					plainBody = shellPlainFunction(line)
				}
				if len(blocks) == 0 {
					openedAt = i + 1
				}
				blocks = append(blocks, w)
				bodies = append(bodies, function && (w == "{" || w == "("))
				function = function && w != "{" && w != "("
				block = true
				continue
			case opens:
				block = true
				if w == "}" && k > 0 && words[k-1] == shellInnerBrace && ran {
					// {a,$(b)}: the end of a word, that jvmup takes for a
					// block's (#244).
					lost(i+1, "a } after a $( )")
				}
				open := closeShellBlock(blocks, w)
				if joinedName && w == "}" && len(open) < opened || joinedName && w == "}" && len(open) == len(blocks) {
					if ends == 0 {
						// The } of a name(){ on this line. jvmup goes on as if
						// it ended the { around it, in whose lines it still is.
						if len(open) < len(blocks) {
							joined = append(joined, loose)
							blocks = open
							bodies = bodies[:len(blocks)]
							opened = min(opened, len(blocks))
							loose++
						}
						continue
					}
					ends--
				}
				// jvmup finds a ) also where no ( it reads is.
				if len(open) < len(blocks) || w == ")" || !ran {
					blocks = open
				} else if w == "}" && loose > 0 {
					loose--
					for len(joined) > 0 && joined[len(joined)-1] >= loose {
						joined = joined[:len(joined)-1]
					}
				} else {
					lost(i+1, "a "+w+" that ends no block jvmup reads")
				}
				bodies = bodies[:len(blocks)]
				opened = min(opened, len(blocks))
				whole = whole && inBody()
				continue
			case w == "()":
				function, block = true, true
				continue
			case w == shellInnerEnd || w == shellInnerBrace:
				block = true
				continue
			case w == shellInnerOpen:
				// Its ) may end the ( block (#244).
				if ran && slices.Contains(blocks, "(") {
					lost(i+1, "a $( in a ( ) group, over several lines or with a case")
				}
				continue
			case shellPrefixWords[w] || w == "esac":
				block = true
				continue
			}
			if body || stopped {
				continue
			}
			after = after || startedInBody
			anySet = anySet || shellAnySetters[w] || functions[w]
			switch {
			case w == "\x00":
				doubts = append(doubts, "an unbalanced quote")
			case w == "exec" && k == 0 && redirects:
				// exec with redirections only, or none, changes the shell's
				// files and goes on (the scripts of 3.9.9 and rc-7 under sh
				// and dash, after exec 3>/dev/null); the words after it are
				// its targets (2>&1) (#188).
				break words
			case shellStop[w]:
				// Only a top-level exit, return or exec of a command alone
				// on a line that no earlier line continues, quotes or
				// substitutes surely runs (#188).
				if len(blocks) > 0 || len(words) > 1 || open || w == "exec" && !command {
					doubts = append(doubts, "a "+w+" that may not run")
				} else {
					stopped = true
					if len(joined) > 0 && !isLost {
						lost(i+1, shellJoinedWhy(read))
					}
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
		if joinedOpen > 0 {
			// The { on the line that jvmup reads as blocks count there.
			joined = append(joined, loose)
			for _, b := range blocks[min(opened, len(blocks)):] {
				if b == "{" {
					joinedOpen--
				}
			}
			loose += max(joinedOpen, 1)
		}
		if after && indirect.inBody && !indirect.any {
			// indirectSets takes them for the body's own (#238).
			indirect.any, indirect.why = true, "a command after the end of a function"
		}
		if ran && rc.alwaysInBody && (anySet || indirect.any) {
			rc.always = true
		}
		if indirect.any && ran {
			anySet = true
			if len(doubts) == 0 {
				doubts = append(doubts, indirect.why)
			}
			rc.always = rc.always || indirect.always
		} else if indirect.outside && ran && len(doubts) == 0 {
			doubts = append(doubts, indirect.why)
		}
		var assigns [][2]string
		var exports []string
		ok := false
		if !block {
			assigns, exports, ok = shellAssignments(line, rc.shellVars(lookup))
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
		if rc.ifs == "" && ran && shellSetsIFS(line) {
			rc.ifs = where
		}
		if !ok {
			if rc.mentions(line) {
				unread = append(unread, i+1)
			}
			if anySet {
				rc.any, rc.certain = true, map[string]bool{}
				if rc.anyWhere == "" {
					rc.anyWhere = fmt.Sprintf("%s (%s)", where, firstAnySetter(words, functions, indirect))
				}
			}
			if !stopped || ran {
				// Also a line that ends the script itself: exec with
				// variables of its own before or among its words (#223).
				set := append(shellMaybeSet(line), indirect.names...)
				for _, n := range set {
					switch {
					case n == "HOME" && whole && plainBody:
						// Only a call sets it, after which any variable may
						// have changed (#236).
						rc.homeInBody = true
						continue
					case n == "HOME":
						rc.home = true
					}
					// true F=.s gives F to true, as text.
					rc.maybe[n] = rc.maybe[n] || wasOpen || !shellPlainArguments.MatchString(line) || functions[words[0]]
				}
				s := rcSet{where: where, text: line, at: rc.rcValues(line), again: again}
				rc.recordSecrets(s, set, before, indirect)
				rc.recordSet(s, set, anySet, words, indirect)
				continue
			}
			// After an exit or a return the line does not run: jvmup masks
			// the values it may give all the same (#188).
			if a, _, ok := shellAssignments(line, rc.shellVars(lookup)); ok {
				for _, v := range a {
					rc.history[v[0]] = append(rc.history[v[0]], v[1])
					rc.home = rc.home || v[0] == "HOME"
				}
			}
			if len(rcAssignments(line)) > 0 {
				rc.sets = append(rc.sets, rcSet{where: where, text: line, at: rc.rcValues(line), unreached: true})
			}
			rc.recordSecrets(rcSet{where: where, text: line, at: rc.rcValues(line), unreached: true}, shellMaybeSet(line), before, indirect)
			continue
		}
		if len(joined) > 0 && !isLost && len(assigns)+len(exports) > 0 {
			lost(i+1, shellJoinedWhy(read))
		}
		// A value made from a variable jvmup may not know is not known
		// either; one made from a variable a line that may set any (a
		// sourced file) may have set stays as doubtful.
		// The variables in single quotes are text (#177).
		reads := shellExpandedNames(line)
		fromMaybe := slices.ContainsFunc(reads, func(n string) bool { return rc.maybe[n] })
		fromAny := slices.ContainsFunc(reads, rc.doubtful)
		var fromUnknown, secretUnknown, secretDoubt []string
		launcherDoubt := false
		for _, a := range assigns {
			rc.setVar(a[0], a[1])
			rc.home = rc.home || a[0] == "HOME"
			rc.history[a[0]] = append(rc.history[a[0]], a[1])
			// After a line that goes on (&&, $( at its end), this one may
			// not run: a doubt stays (#223).
			rc.maybe[a[0]] = fromMaybe || wasOpen && rc.maybe[a[0]]
			rc.certain[a[0]] = !fromAny && !wasOpen
			if fromMaybe && slices.Contains(launcherVariables, a[0]) {
				fromUnknown = append(fromUnknown, a[0])
			}
			switch {
			case fromMaybe:
				secretUnknown = append(secretUnknown, a[0])
			case fromAny:
				secretDoubt = append(secretDoubt, a[0])
				launcherDoubt = launcherDoubt || slices.Contains(launcherVariables, a[0])
			}
		}
		if fromAny && rc.tool == "" {
			rc.carry(line, reads, lookup)
		}
		// A file sourced in a block may have set the variables the line reads:
		// jvmup masks the line also with the values it saw there. The warning
		// is that of the . (#236).
		if launcherDoubt || len(secretDoubt) > 0 {
			s := rcSet{where: where, text: line, at: rc.rcValues(line), again: again, unreached: true}
			if launcherDoubt {
				rc.sets = append(rc.sets, s)
			}
			rc.recordSecrets(s, secretDoubt, before, indirect)
		}
		rc.recordSecrets(rcSet{where: where, text: line, why: rcFromUnknown, at: rc.rcValues(line), again: again}, secretUnknown, before, indirect)
		if len(fromUnknown) > 0 {
			// The line's own assignments are read by what follows them on
			// it: the values after it, but the launcher variables' before
			// it, which it extends ("$MAVEN_OPTS ...").
			at := rc.rcValues(line)
			for _, n := range launcherVariables {
				if v, ok := before[n]; ok {
					at[n] = v
				}
			}
			rc.sets = append(rc.sets, rcSet{where: where, text: line, why: rcFromUnknown, names: fromUnknown, at: at, again: again})
		}
		for _, n := range exports {
			if rc.exported == nil {
				rc.exported = map[string]bool{}
			}
			rc.exported[n] = true
		}
	}
	if !stopped {
		// The shell refuses such a file: jvmup misread it (#238).
		switch {
		case len(blocks) > 0:
			lost(openedAt, "a "+blocks[0]+" whose end jvmup does not find")
		case len(heredocs) > 0:
			lost(0, "a here-document whose end jvmup does not find")
		}
	}
	defer func() {
		if len(own) > 0 {
			rc.defining = append(rc.defining, shellRCFile{text, anyName})
		}
	}()
	if unknown != "" {
		rc.undecided = append(rc.undecided, text)
		rc.anyName = rc.anyName || anyName
		// A file jvmup cannot follow that names a function of an earlier
		// file may call it (also after an assignment, FOO=1 f), and its
		// body may call the functions of others: every file that defines
		// one counts.
		for f := range functions {
			if (earlier[f] || !own[f]) && wordPattern(f).MatchString(text) {
				for _, d := range rc.defining {
					rc.undecided = append(rc.undecided, d.text)
					rc.anyName = rc.anyName || d.anyName
				}
				break
			}
		}
		rc.markUnknown(unknown)
		return
	}
	for _, n := range unread {
		rc.warn(name, n)
	}
}

// shellExecKind tells what the line exec ... does: redirects when only
// redirections follow exec, or nothing ([n]>file, >>, >|, <, <>, 2>&1,
// <&-, a target in quotes too), so that the shell goes on; command when a
// plain word follows (exec java ...), a command that replaces the shell;
// neither when jvmup cannot tell (a here-document, a separator, a word it
// cannot read, a command made from an expansion) (#188).
func shellExecKind(line string) (redirects, command bool) {
	rest, ok := strings.CutPrefix(line, "exec")
	if !ok || rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return false, false
	}
	target := false
	for i := 0; ; {
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		if i >= len(rest) || rest[i] == '#' && !target {
			return !target, false
		}
		j := i
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
		}
		if !target && j < len(rest) && (rest[j] == '>' || rest[j] == '<') {
			op := rest[j:]
			switch {
			case strings.HasPrefix(op, "<<"):
				return false, false
			case strings.HasPrefix(op, ">&"), strings.HasPrefix(op, "<&"), strings.HasPrefix(op, ">>"), strings.HasPrefix(op, ">|"), strings.HasPrefix(op, "<>"):
				j += 2
			default:
				j++
			}
			i, target = j, true
			continue
		}
		n, ok := shellWordEnd(rest[i:])
		if !ok {
			return false, false
		}
		if target {
			i, target = i+n, false
			continue
		}
		return false, shellPlainCommand.MatchString(rest[i : i+n])
	}
}

// shellPlainCommand is a command word that names a command as written.
var shellPlainCommand = regexp.MustCompile(`^[A-Za-z0-9_./+-]+$`)

// shellWordEnd returns the length of the shell word at the start of s, up
// to unquoted white space; ok is false at an unbalanced quote or what ends
// a command or starts a substitution outside quotes (; & | ( ) < > `).
func shellWordEnd(s string) (int, bool) {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == ' ' || c == '\t':
			return i, true
		case c == '\\':
			i++
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return 0, false
			}
			i += j + 1
		case c == '"':
			j := i + 1
			for j < len(s) && s[j] != '"' {
				if s[j] == '\\' || s[j] == '`' || s[j] == '$' && j+1 < len(s) && s[j+1] == '(' {
					return 0, false
				}
				j++
			}
			if j >= len(s) {
				return 0, false
			}
			i = j
		case strings.IndexByte(";&|()<>`", c) >= 0:
			return 0, false
		}
	}
	return len(s), true
}

// shellOpenAtEnd reports whether a line of a shell file goes on on the
// next line: it ends inside quotes, a command substitution or backquotes,
// after a backslash, or after &&, || or | (#188).
func shellOpenAtEnd(line string) bool {
	single, double, back, depth := false, false, false, 0
	end := len(line)
scan:
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case single:
			single = c != '\''
		case c == '\\':
			if i+1 == len(line) {
				return true
			}
			i++
		case double && c == '"':
			double = false
		case c == '`':
			back = !back
		case c == '$' && i+1 < len(line) && line[i+1] == '(':
			depth++
			i++
		case c == ')' && depth > 0:
			depth--
		case double:
		case c == '\'':
			single = true
		case c == '"':
			double = true
		case c == '#' && !back && depth == 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			end = i
			break scan
		}
	}
	if single || double || back || depth > 0 {
		return true
	}
	t := strings.TrimRight(line[:end], " \t")
	return strings.HasSuffix(t, "&&") || strings.HasSuffix(t, "||") || strings.HasSuffix(t, "|")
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
		case strings.HasPrefix(line[i:], "<<<"):
			// A here-string (bash): no line after it is input (#238).
			i += 2
			inWord = false
		case strings.HasPrefix(line[i:], "<<"):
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
// ..., also export "NAME=value"), expanding $NAME and ${NAME} with vars and
// the line's earlier assignments; exports are the names it exports. The
// command : with ${NAME:=word} or ${NAME=word} in its arguments, in double quotes or not,
// assigns too, when the shell would: NAME is not set, or empty for :=
// (evalWord; the same under macOS's sh and dash). It is not read when it
// needs a variable vars does not know (#216). ok is false for any other line.
func shellAssignments(line string, vars shellVars) (out [][2]string, exports []string, ok bool) {
	rest := line
	local := map[string]string{}
	all := func(n string) (string, bool, bool) {
		if v, ok := local[n]; ok {
			return v, true, true
		}
		return vars(n)
	}
	get := func(n string) string {
		v, _, _ := all(n)
		return v
	}
	exported := false
	for rest != "" {
		if r, found := strings.CutPrefix(rest, ":"); found && !exported && (r == "" || strings.IndexByte(" \t;", r[0]) >= 0) {
			// The command : does nothing but expand its arguments (#216).
			st := newEvalState(all)
			st.strict = true
			for r = strings.TrimLeft(r, " \t"); r != "" && r[0] != ';' && r[0] != '#'; r = strings.TrimLeft(r, " \t") {
				_, n, status, _ := evalWord(r, st)
				if status != evalOK {
					return nil, nil, false
				}
				r = r[n:]
			}
			for _, name := range slices.Sorted(maps.Keys(st.assigned)) {
				out = append(out, [2]string{name, st.assigned[name]})
				local[name] = st.assigned[name]
			}
			if strings.HasPrefix(r, "#") {
				break
			}
			rest = strings.TrimLeft(strings.TrimPrefix(r, ";"), " \t")
			continue
		}
		if r, found := strings.CutPrefix(rest, "export "); found {
			rest, exported = strings.TrimLeft(r, " \t"), true
		}
		if exported && len(rest) > 1 && (rest[0] == '"' || rest[0] == '\'') {
			// export "NAME=value", the quotes around the whole word: as
			// NAME="value" (#223).
			if name, _, found := strings.Cut(rest[1:], "="); found && shellName(name) {
				rest = name + "=" + rest[:1] + rest[len(name)+2:]
			}
		}
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || !shellName(rest[:eq]) {
			// export NAME [NAME...]: no assignment.
			word, after, _ := strings.Cut(rest, ";")
			names := strings.Fields(word)
			if !exported || len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return !shellName(n) }) {
				return nil, nil, false
			}
			exports = append(exports, names...)
			rest, exported = strings.TrimLeft(after, " \t"), false
			continue
		}
		name := rest[:eq]
		value, n, ok := shellWord(rest[eq+1:], get)
		if !ok {
			return nil, nil, false
		}
		out = append(out, [2]string{name, value})
		if exported {
			exports = append(exports, name)
		}
		local[name] = value
		rest = strings.TrimLeft(rest[eq+1+n:], " \t")
		if strings.HasPrefix(rest, ";") {
			rest, exported = strings.TrimLeft(rest[1:], " \t"), false
		}
		if strings.HasPrefix(rest, "#") {
			break
		}
	}
	return out, exports, true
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

// readBatchRC reads a batch rc file into rc. jvmup reads only the lines it
// is certain of (#188):
//
//   - blank lines, rem, :: and echo off;
//   - set NAME=value and set "NAME=value" outside any parenthesised block,
//     whose value expands %NAME% only (no %NAME:~0,4%, %1, !NAME! or ^);
//   - setlocal and endlocal alone on their line, outside any block: what
//     set changes in between is used only within the file, as cmd drops it
//     when the called file ends; nested scopes end one at a time.
//
// Any other line (if, for, call, goto, exit, set /p, a line of more than
// one command, one continued with ^, ...) is one jvmup does not read for
// certain: what the file sets is then not known (rc.unknown, one warning
// naming the first such line), any variable may be set from there on
// (rc.any), and the file gets one entry in rc.sets for every launcher
// variable, so that each that no later line sets for certain gets the
// cannot-mask warning; every password-like -D value written in the file is
// masked (rcBatchDefs). After a line with goto or exit, no later line is
// read: it may not run, or run after a jump. From the batch language's
// rules and the text of mvn.cmd; not run on Windows.
func readBatchRC(rc *mavenrc, name, text string, lookup func(string) string) {
	if rc.maybe == nil {
		rc.maybe, rc.certain = map[string]bool{}, map[string]bool{}
	}
	if rc.history == nil {
		rc.history = map[string][]string{}
	}
	// The scopes setlocal opens, innermost last.
	var locals []map[string]string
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
	depth := 0
	stopped, continued := false, false
	// other is the first line jvmup does not read for certain, why says
	// what it is.
	other, why := 0, ""
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		lower := strings.ToLower(line)
		// A line that ends with ^ goes on on the next one.
		after := continued
		continued = strings.HasSuffix(line, "^") && (len(line)-len(strings.TrimRight(line, "^")))%2 == 1
		inBlock := depth > 0
		depth = max(depth+batchParens(line), 0)
		if !after && !inBlock && (line == "" || strings.HasPrefix(line, "::") || lower == "rem" || strings.HasPrefix(lower, "rem ") || lower == "echo off") {
			continue
		}
		if !after && !inBlock && !stopped && !continued && depth == 0 && readBatchLine(rc, &locals, line, get) {
			continue
		}
		if why == "" {
			other, why = i+1, batchWhy(line, after, inBlock, stopped)
		}
		batchHistory(rc, line, get)
		rc.any, rc.certain = true, map[string]bool{}
		stopped = stopped || batchJump.MatchString(line)
	}
	if why == "" {
		return
	}
	rc.markUnknown(fmt.Sprintf("%s line %d (%s)", name, other, why))
	if rc.tool == "" {
		rc.sets = append(rc.sets, rcSet{where: fmt.Sprintf("%s line %d", name, other), text: text, why: why, names: slices.Clone(launcherVariables), any: true, batch: true})
	}
}

// batchAnySet finds a set command anywhere on a batch line: its quote and
// name.
var batchAnySet = regexp.MustCompile(`(?i)(?:^|[\s&|(@])set\s+("?)([A-Za-z_][A-Za-z0-9_.-]*)=`)

// batchHistory adds to rc.history the values a line jvmup does not read for
// certain may give variables with set: the rest of the line, or up to the
// last double quote, and up to what ends a command, each with %NAME% as
// get expands it. They are used only to expand a password-like -D option
// written in the file, which jvmup masks with each value (#188).
func batchHistory(rc *mavenrc, line string, get func(string) string) {
	for _, m := range batchAnySet.FindAllStringSubmatchIndex(line, -1) {
		k, rest := strings.ToUpper(line[m[4]:m[5]]), line[m[1]:]
		if m[3] > m[2] {
			if end := strings.LastIndexByte(rest, '"'); end >= 0 {
				rest = rest[:end]
			}
		}
		values := []string{rest}
		if end := strings.IndexAny(rest, "&|)"); end >= 0 {
			values = append(values, strings.TrimRight(rest[:end], " \t"))
		}
		for _, v := range values {
			rc.history[k] = append(rc.history[k], batchExpand(v, get), strings.ReplaceAll(v, "^", ""))
		}
	}
}

// batchSetLine is a set command jvmup reads: set NAME=value or set
// "NAME=value"; the quote, the name and the rest.
var batchSetLine = regexp.MustCompile(`(?i)^set\s+("?)([A-Za-z_][A-Za-z0-9_.-]*)=(.*)$`)

// batchPlainName is a variable name %NAME% may expand.
var batchPlainName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// batchJump finds a goto or an exit on a batch line.
var batchJump = regexp.MustCompile(`(?i)(?:^|[\s&|(@])(?:goto|exit)(?:\s|:|$)`)

// readBatchLine reads line, a line outside any block, into rc when jvmup
// is certain of it (readBatchRC): a plain set, setlocal or endlocal; false
// for any other line.
func readBatchLine(rc *mavenrc, locals *[]map[string]string, line string, get func(string) string) bool {
	switch strings.ToLower(line) {
	case "setlocal":
		*locals = append(*locals, map[string]string{})
		return true
	case "endlocal":
		if len(*locals) > 0 {
			*locals = (*locals)[:len(*locals)-1]
		}
		return true
	}
	m := batchSetLine.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	v := m[3]
	if m[1] == `"` {
		if !strings.HasSuffix(v, `"`) {
			return false
		}
		v = v[:len(v)-1]
		if strings.ContainsAny(v, "\"^!") {
			return false
		}
	} else if strings.ContainsAny(v, "\"^!&|<>()") {
		return false
	}
	// Only %NAME%.
	var reads []string
	for rest := v; ; {
		start := strings.IndexByte(rest, '%')
		if start < 0 {
			break
		}
		end := strings.IndexByte(rest[start+1:], '%')
		if end < 0 || !batchPlainName.MatchString(rest[start+1:start+1+end]) {
			return false
		}
		reads = append(reads, strings.ToUpper(rest[start+1:start+1+end]))
		rest = rest[start+2+end:]
	}
	k := strings.ToUpper(m[2])
	value := batchExpand(v, get)
	rc.history[k] = append(rc.history[k], value)
	if len(*locals) > 0 {
		(*locals)[len(*locals)-1][k] = value
		return true
	}
	rc.vars[k] = value
	rc.certain[k] = !slices.ContainsFunc(reads, rc.doubtful)
	return true
}

// batchWhy says what a batch line jvmup does not read for certain is, for
// warnings: after says it continues the line before it (^), inBlock that
// it is in a parenthesised block, stopped that it follows a goto or exit.
func batchWhy(line string, after, inBlock, stopped bool) string {
	lower := strings.ToLower(line)
	first, _, _ := strings.Cut(strings.TrimLeft(lower, "("), " ")
	switch {
	case after:
		return "a line continued with ^"
	case stopped:
		return "a line after goto or exit"
	case inBlock:
		return "a line in a parenthesised block"
	case strings.HasPrefix(lower, "set") && len(lower) > 3 && strings.TrimLeft(lower[3:], " \t") != "" && strings.TrimLeft(lower[3:], " \t")[0] == '/':
		opt := strings.Fields(strings.TrimLeft(lower[3:], " \t"))[0]
		return "set " + opt[:min(len(opt), 2)]
	case first == "goto" || strings.HasPrefix(first, "goto:"):
		return "goto"
	case slices.Contains([]string{"call", "exit", "if", "for", "setlocal", "endlocal", "set"}, first):
		return first
	}
	return "a line jvmup does not read for certain"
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

// mavenrcGetenv is the environment lookupEnv reads with the variables the
// rc files set, as the mvn script sees them.
func mavenrcGetenv(lookupEnv func(string) (string, bool), goos string) func(string) string {
	return mavenrcGetenvOf(lookupEnv, goos, "")
}

// mavenrcGetenvOf is mavenrcGetenv for the mvn script at script.
func mavenrcGetenvOf(lookupEnv func(string) (string, bool), goos, script string) func(string) string {
	return func(name string) string {
		rc := readMavenrcOf(lookupEnv, goos, script)
		if v, ok := rc.vars[name]; ok && slices.Contains(rc.names(), name) {
			return v
		}
		v, _ := lookupEnv(name)
		return v
	}
}

// mavenrcLookupOf is the environment of the JVM that the mvn script at
// script starts, telling a variable set empty from one not set: a variable
// a shell rc file assigns reaches it when the file exports it or the
// process environment already has it (with the file's value), as the shell
// passes it on; any other from lookup. On Windows a batch file's set NAME=
// removes the variable. Checked with Maven 3.9.16: export version= in
// ~/.mavenrc gives Maven an empty version, version= alone does not, and
// version= over an exported version empties it (#168). The answer is
// yes (set, with its value), no (not set, "") or maybe when an rc file
// whose effect jvmup cannot tell may set, export or unset it (mayTouch):
// a condition, unset, set -a, eval and the like.
func mavenrcLookupOf(lookup func(string) (string, bool), goos, script string) func(string) (string, tri) {
	return func(name string) (string, tri) {
		rc := readMavenrcOf(lookup, goos, script)
		// On Unix the lines of a function no file calls do not count, and
		// doubtful holds only for a variable a line jvmup reads assigns.
		_, assigned := rc.vars[name]
		if (assigned || goos == "windows") && rc.doubtful(name) || goos != "windows" && rc.mayTouch(name) {
			return "", maybe
		}
		if goos == "windows" {
			if v, ok := rc.vars[strings.ToUpper(name)]; ok {
				return v, triOf(v != "")
			}
		} else if v, ok := rc.vars[name]; ok {
			if _, set := lookup(name); set || rc.exported[name] {
				return v, yes
			}
		}
		if v, set := lookup(name); set {
			return v, yes
		}
		return "", no
	}
}

// mavenrcShellOf is lookup with every variable the rc files of the mvn
// script at script set, also those they do not export: the script sources
// them, so its own shell, and an eval in it, sees them all (#132).
// lookup tells a variable of the environment set empty from one not set
// (#144).
func mavenrcShellOf(lookup func(string) (string, bool), goos, script string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if v, ok := readMavenrcOf(lookup, goos, script).vars[name]; ok {
			return v, true
		}
		return lookup(name)
	}
}

// MavenGetenv is the value of the environment variable name as the
// Maven that runs the build in dir (l; forBuild) runs with it:
// MAVEN_OPTS, MAVEN_ARGS, JAVA_HOME and MAVEN_BASEDIR as its rc files leave them
// (readMavenrc), others from the environment.
func MavenGetenv(dir string, l MavenLauncher, name string) string {
	return defaultMavenEnv.forBuild(dir, l).getenv(name)
}

// shellSource is a line that only sources a file, as shellSourceOf reads it:
// file is its name as written, and test the letter of the test before it of
// the file tested, "" for none. doubt is set when a redirection may fail,
// after which the shell does not read the file, or it has more words.
type shellSource struct {
	test, tested, file string
	doubt              bool
}

// shellSourceTest is a test before a . FILE that the file exists, can be read
// or is not empty.
var shellSourceTest = regexp.MustCompile(`^(?:\[\s+-([efrs])\s+([^\s;&|<>()` + "`" + `]+)\s+\]|test\s+-([efrs])\s+([^\s;&|<>()` + "`" + `]+))\s*&&\s*`)

// shellDot are the ways to write the command . that sources a file: \. is
// what the installer of nvm writes, past an alias (#232).
var shellDot = map[string]bool{".": true, `\.`: true, `"."`: true, `'.'`: true}

// shellSourceOf reads a line that only sources a file: . FILE, alone, with
// redirections, or after a test of the file ([ -f FILE ] && . FILE,
// test -r FILE && . FILE). Not source FILE: dash, the sh of Debian and
// Ubuntu, has no source (it says "source: not found" and goes on), so only
// the shell knows whether the file is read. Nor . FILE &>f, which dash runs
// in the background.
func shellSourceOf(line string) (s shellSource, ok bool) {
	if m := shellSourceTest.FindStringSubmatch(line); m != nil {
		s.test, s.tested, line = m[1]+m[3], m[2]+m[4], line[len(m[0]):]
	}
	dot := false
	for {
		line = strings.TrimLeft(line, " \t")
		if line == "" || line[0] == '#' {
			break
		}
		op := shellRedirection.FindString(line)
		line = line[len(op):]
		n := shellWordLen(line)
		if n == 0 {
			return s, false
		}
		word := line[:n]
		line = line[n:]
		switch {
		case op != "":
			switch op = strings.TrimRight(op, " \t"); {
			case strings.HasPrefix(op, "&") || strings.Contains(op, "<<"):
				return s, false
			case word == "/dev/null" && op[0] != '{' && !strings.HasSuffix(op, "&"):
			case (op == "2>&" || op == "1>&" || op == ">&") && (word == "1" || word == "2"):
			default:
				s.doubt = true
			}
		case !dot:
			if dot = shellDot[word]; !dot {
				return s, false
			}
		case s.file == "":
			s.file = word
		default:
			s.doubt = true
		}
	}
	return s, s.file != ""
}

// shellBeforeCommand are the words that may stand before a command and run
// it in this shell.
var shellBeforeCommand = map[string]bool{"!": true, "time": true, "command": true, "builtin": true, "eval": true}

// shellSourceTail splits a line whose last command is a . FILE, after other
// commands (&&, ||, ;), or after assignments and redirections of its own,
// into what is before it and the . FILE (#223). The . in grep . FILE, in
// quotes with more or in a comment is no command, and one after a | sets
// nothing here. own is set when it has assignments of its own.
func shellSourceTail(line string) (head, source string, own, ok bool) {
	dot, args, first, end := -1, 0, true, len(line)
	for i := 0; i < len(line); {
		if m := shellRedirection.FindString(line[i:]); m != "" {
			i += len(m)
			i += shellWordLen(line[i:])
			continue
		}
		switch c := line[i]; c {
		case ' ', '\t', '\n':
			i++
			continue
		case '#':
			end, i = i, len(line)
			continue
		case ';', '&', '|', '(', ')':
			dot, args, first, own = -1, 0, c == ';' || c == '&', false
			if i++; i < len(line) && line[i] == c {
				i++
				first = first || c == '|'
			}
			continue
		}
		n := shellWordLen(line[i:])
		if n == 0 {
			return "", "", false, false
		}
		switch word := line[i : i+n]; {
		case dot >= 0:
			args++
		case first && shellDot[word]:
			dot = i
		case shellAssignmentWord.MatchString(word):
			own = own || first
		case !shellBeforeCommand[word]:
			first = false
		}
		i += n
	}
	if dot <= 0 || args == 0 {
		return "", "", false, false
	}
	return strings.TrimSpace(line[:dot]), strings.TrimSpace(line[dot:end]), own, true
}

// shellSourced reads a line of an rc file that sources a file (a line
// shellSourceOf reads): file is the file the shell reads, "" when a
// test before it fails, so the line does nothing; display the file as
// written. doubt is set when the name is made from a variable that a line
// jvmup does not read may have set, or by shellSourceOf. ok is false for another line, or one
// whose file jvmup cannot tell: a name without a /, which the shell looks up
// in PATH, or a relative one (#177).
func shellSourced(rc *mavenrc, line string, lookup func(string) string) (file, display string, doubt, ok bool) {
	s, ok := shellSourceOf(line)
	if !ok || s.tested != "" && s.tested != s.file {
		return "", "", false, false
	}
	test, word, doubt := s.test, s.file, s.doubt
	for _, r := range shellReadName.FindAllStringSubmatch(word, -1) {
		if rc.doubtful(r[1]) {
			doubt = true
		}
	}
	// A leading ~/ is HOME; ~user is not read.
	value, rest := "", word
	if strings.HasPrefix(word, "~/") {
		if value = lookup("HOME"); value == "" {
			return "", "", false, false
		}
		// bash 5 keeps the old ~ after a line that sets HOME; other shells
		// do not.
		rest, doubt = word[1:], doubt || rc.homeDoubt()
	} else if strings.HasPrefix(word, "~") {
		return "", "", false, false
	}
	v, n, ok := shellWord(rest, lookup)
	if !ok || n != len(rest) {
		return "", "", false, false
	}
	value += v
	// Named in warnings without its quotes.
	display = strings.NewReplacer(`"`, "", "'", "").Replace(word)
	if !filepath.IsAbs(value) {
		return "", "", false, false
	}
	if test != "" {
		info, err := rc.inputs.stat(value)
		if err == nil && !info.Mode().IsRegular() && test != "f" {
			// A pipe or a device passes the test, and the shell then reads
			// it: jvmup does not, nor opens it, which may not return (#177).
			return "", "", false, false
		}
		exists := err == nil && info.Mode().IsRegular() && (test != "s" || info.Size() > 0)
		if exists && test == "r" {
			f, err := os.Open(value)
			exists = err == nil
			if f != nil {
				f.Close()
			}
		}
		if !exists {
			return "", display, doubt, true
		}
	}
	return value, display, doubt, true
}

// readSourced reads the rc file at file, sourced from another as display,
// in place of the line that sources it; false when it is not a regular file
// (a pipe would not end), is larger than 1 MiB or cannot be read, or after
// 16 such files (a file that sources itself) or the limit for all (rcReads).
func readSourced(rc *mavenrc, display, file string, lookup func(string) string) bool {
	if rc.sourced >= 16 {
		return false
	}
	text, ok := rc.reads.read(file)
	if !ok {
		return false
	}
	rc.sourced++
	readShellRC(rc, display, text, lookup)
	return true
}

// maskSourced reads the files that the . commands of line name, a line jvmup
// does not read, only for their passwords: one in a condition, a loop, a
// { } group or a function (body is whether the line starts in one), or before
// other commands (#232). The names are read with the variables as they are
// before the line; plain is whether jvmup finds the calls of the function
// whose body the line is in, without which the file changes nothing. A file
// already read with the same variables, functions and doubt about HOME gives
// the same passwords, and is not read again (#236).
func maskSourced(rc *mavenrc, line string, body, plain bool, lookup func(string) string) {
	for _, c := range shellCommands(line, body) {
		words := c.words
		for len(words) > 0 && (shellBeforeCommand[shellUnquoted.Replace(words[0])] || len(words) < len(c.words) && strings.HasPrefix(words[0], "-")) {
			words = words[1:]
		}
		// source reads the file in bash, not in dash (shellSourceOf).
		if len(words) < 2 || !shellDot[words[0]] && shellUnquoted.Replace(words[0]) != "source" {
			continue
		}
		file, display, _, ok := shellSourced(rc, ". "+words[1], lookup)
		if !ok {
			continue
		}
		read := rcMaskedRead{file, rc.state, rc.homeDoubt()}
		after, done := rc.reads.masked[read]
		if !done {
			if text, ok := rc.reads.read(file); ok {
				// Also while it is read: a file that sources itself.
				rc.reads.masked[read] = after
				dead := maskShellRC(rc, display, text, lookup)
				after = [4]bool{dead.home, dead.homeInBody, dead.always, dead.alwaysInBody}
				rc.reads.masked[read] = after
				// If the line runs, later lines may call its functions, and what
				// may set any variable at any time does (#238).
				for f := range dead.functions {
					rc.addFunction(f)
				}
				if len(dead.functions) > 0 {
					rc.defining = append(rc.defining, dead.defining...)
				}
			} else if _, err := rc.inputs.stat(file); err == nil {
				after[0] = true
			}
		}
		rc.always = rc.always || after[2] && !(c.body && plain)
		rc.alwaysInBody = rc.alwaysInBody || after[2] || after[3]
		rc.home = rc.home || after[0] && !(c.body && plain)
		rc.homeInBody = rc.homeInBody || after[0] || after[1]
	}
}

// homeDoubt reports whether a line may have set HOME, which ~ stands for.
func (rc *mavenrc) homeDoubt() bool {
	return rc.home || rc.homeInBody && rc.any
}

// shellUnquoted takes the quotes out of a word without expansions: \command is
// command.
var shellUnquoted = strings.NewReplacer(`\`, "", `"`, "", "'", "")

// shellFunctionLine matches a line that starts the body of a function and holds
// nothing else.
var shellFunctionLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\(\)[ \t]*\{$`)

// shellPlainFunction reports whether line starts the body of a function whose
// calls jvmup finds: its name is a plain one, not that of test or command,
// which jvmup reads as the shell's own ([ -f FILE ], command -v NAME).
func shellPlainFunction(line string) bool {
	m := shellFunctionLine.FindStringSubmatch(line)
	return m != nil && m[1] != "test" && m[1] != "command"
}

// shellPlainArguments matches a command that sets nothing and whose arguments
// are plain text.
var shellPlainArguments = regexp.MustCompile(`^(?:true|false|echo)(?:[ \t]+[A-Za-z0-9_./=:,+@%-]+)*$`)

// shellWholeLine joins raw, a line of a shell file, with those of rest, the
// lines after it, that it goes on on: after a \ at its end, which the shell
// takes out with the line's end, and up to the quote that ends one it opens
// (#223). more is the number of lines joined. unended is set, and nothing is
// joined, when no quote ends it within 200 lines, or at once when misread is
// set. After a && \ or the like a new command starts, as without the \: that
// line is read on its own.
func shellWholeLine(raw string, rest []string, misread bool) (line string, more int, unended bool) {
	line = raw
	for {
		slash, quote := shellGoesOn(line)
		switch {
		case slash && !quote && shellCommandEnd.MatchString(line) && !shellInSubstitution(line):
			return strings.TrimSpace(line), more, false
		case slash && more < len(rest):
			line = line[:len(line)-1] + rest[more]
		case quote && !misread && more < min(len(rest), 200):
			line += "\n" + rest[more]
		case quote:
			return strings.TrimSpace(raw), 0, true
		default:
			return strings.TrimSpace(line), more, false
		}
		more++
	}
}

// shellCommandEnd matches a line whose \ at the end stands between commands.
var shellCommandEnd = regexp.MustCompile(`(?:&&|\|\||;|(?:^|[\s;&|])\{)\s*\\$`)

// shellLooseBrace matches a line that shellWholeLine ended after a { and a \.
var shellLooseBrace = regexp.MustCompile(`(?:^|[\s;&|])\{\s*\\$`)

// shellInSubstitution reports whether line, which goes on after a \, ends in
// a $(...) or `...`: a quote added there would else be an open one.
func shellInSubstitution(line string) bool {
	_, quote := shellGoesOn(line[:len(line)-1] + `"`)
	return !quote
}

// shellGoesOn reports how line goes on on the next one: slash after a \ at
// its end, quote in quotes or a ${...} it does not end. A $(...) or `...` it
// does not end counts as neither: its lines are read one by one.
func shellGoesOn(line string) (slash, quote bool) {
	for i := 0; i < len(line); {
		switch c := line[i]; {
		case c == '#' && (i == 0 || strings.IndexByte(" \t;&|()", line[i-1]) >= 0):
			return false, false
		case c == '\\' && i+1 == len(line):
			return true, false
		case c == '\\':
			i += 2
		default:
			j := skipQuoted(line, i)
			if j < 0 {
				end := len(line) - len(strings.TrimRight(line, `\`))
				return c != '\'' && end%2 == 1, c != '`' && !strings.HasPrefix(line[i:], "$(")
			}
			i = j
		}
	}
	return false, false
}

// shellIFS finds where a word IFS= or IFS+= may start.
var shellIFS = regexp.MustCompile(`(?:^|[\s;&|({])IFS\+?=`)

// shellNamesIFS finds IFS among the words of a command that sets the
// variables it names, quoted or not: export "IFS=,", read IFS.
var shellNamesIFS = regexp.MustCompile(`(?:^|[\s;&|({])(?:export|readonly|declare|typeset|local|read)(?:\s[^;&|]*?)?[\s"'\\]IFS(?:\+?=|["'\s;&|)}]|$)`)

// shellSpecialBuiltins are the commands after which sh and dash keep the
// assignments before them on the line (POSIX; bash does not).
var shellSpecialBuiltins = map[string]bool{":": true, ".": true, "break": true, "continue": true, "eval": true, "exec": true, "exit": true, "export": true,
	"readonly": true, "return": true, "set": true, "shift": true, "times": true, "trap": true, "unset": true}

// shellSetsIFS reports whether line sets IFS for the lines after it, not for
// one command only (IFS= read -r l).
func shellSetsIFS(line string) bool {
	if shellNamesIFS.MatchString(line) {
		return true
	}
	for _, m := range shellIFS.FindAllStringIndex(line, -1) {
		rest := line[m[1]:]
		for {
			rest = strings.TrimLeft(rest[shellWordLen(rest):], " \t")
			// Another assignment (IFS=, X=1) is no command yet.
			if !shellAssignmentWord.MatchString(rest) {
				break
			}
		}
		if rest == "" || strings.IndexByte("\n;&|)}#", rest[0]) >= 0 || shellSpecialBuiltins[rest[:shellWordLen(rest)]] {
			return true
		}
	}
	return false
}

// shellCommand is a simple command of a line of a shell file: its words as
// written, without the assignments before them and the redirections. body is
// set for one in the body of a function.
type shellCommand struct {
	words []string
	body  bool
}

// shellRedirection matches a redirection at the start of a text, up to its
// target.
var shellRedirection = regexp.MustCompile(`^(?:[0-9]+|\{[A-Za-z_][A-Za-z0-9_]*\})?(?:&>>?|<<<|<<-?|<>|>>|>\||>&|<&|<|>)[ \t]*`)

// shellCommands returns the simple commands of line, in order; body is
// whether the line starts in the body of a function. It leaves out those of
// $(...) and `...`, the last one of a (...) and those before a |, which run
// in a shell of their own, and the patterns of a case.
func shellCommands(line string, body bool) []shellCommand {
	var out []shellCommand
	var words []string
	function, depth := false, 0
	if body {
		depth = 1
	}
	end := func() {
		if len(words) > 0 {
			out = append(out, shellCommand{words, body})
		}
		words = nil
	}
	for i := 0; i < len(line); {
		if m := shellRedirection.FindString(line[i:]); m != "" {
			i += len(m)
			if i < len(line) && line[i] == '(' {
				// <(command)
				if j := skipQuoted("$"+line[i:], 0); j > 0 {
					i += j - 1
				} else {
					i = len(line)
				}
			} else {
				i += shellWordLen(line[i:])
			}
			continue
		}
		switch c := line[i]; {
		case c == ' ' || c == '\t':
			i++
			continue
		case c == '#':
			end()
			return out
		case c == '(':
			if j := i + 1 + len(line[i+1:]) - len(strings.TrimLeft(line[i+1:], " \t")); j < len(line) && line[j] == ')' && len(words) < 2 {
				// name () starts a function.
				words, function, i = nil, true, j+1
				continue
			}
			end()
			i++
			continue
		case c == ')' || c == '|' && !strings.HasPrefix(line[i:], "||"):
			words = nil
			i++
			continue
		case c == '|':
			end()
			i += 2
			continue
		case strings.IndexByte("\n;&|", c) >= 0:
			end()
			i++
			continue
		}
		n := max(shellWordLen(line[i:]), 1)
		w := line[i : i+n]
		i += n
		if len(words) == 0 {
			switch {
			case w == "{":
				body, function = body || function, false
				if body {
					depth++
				}
				continue
			case w == "}":
				depth--
				body = body && depth > 0
				continue
			case shellPrefixWords[w] || w == "time" || w == "-p" || shellBlockWords[w] < 0 || shellAssignmentWord.MatchString(w):
				continue
			}
		} else if len(words) == 1 && words[0] == "function" {
			words, function = nil, true
			continue
		}
		words = append(words, w)
	}
	end()
	return out
}

// shellWordLen is the length of the word at the start of s: up to unquoted
// white space or what ends a command or starts a redirection, past quotes,
// expansions and the (...) of an array.
func shellWordLen(s string) int {
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '(' && i > 0 && s[i-1] == '=':
			j := skipQuoted("$"+s[i:], 0)
			if j < 0 {
				return len(s)
			}
			i += j - 1
		case strings.IndexByte(" \t\n;&|()<>", c) >= 0:
			return i
		case c == '\\':
			i += 2
		default:
			if i = skipQuoted(s, i); i < 0 {
				return len(s)
			}
		}
	}
	return len(s)
}

// indirectSet is what a line sets in a way shellMaybeSet does not read:
// names are the names jvmup can tell, any is set when it may set any
// variable, always when it may do so for every line after it too
// (mavenrc.always), outside when it does so outside a function's body,
// inBody when it may set any variable within one, and why says how.
type indirectSet struct {
	names                        []string
	any, always, outside, inBody bool
	why                          string
}

// shellIndirectName finds ${!NAME:=word} and ${!NAME=word}, which set the
// variable whose name NAME holds (bash; not macOS's sh).
var shellIndirectName = regexp.MustCompile(`\$\{![A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])?:?=`)

// shellNamers are the commands that set the variables their arguments name,
// true for those that take no =value.
var shellNamers = map[string]bool{"export": false, "readonly": false, "declare": false, "typeset": false, "local": false,
	"read": true, "mapfile": true, "readarray": true, "getopts": true, "printf": true}

// shellValueOptions are the options of shellNamers that take a value of
// their own, such as a prompt.
var shellValueOptions = map[string]string{"read": "ptnNdui", "mapfile": "dnOsuCc", "readarray": "dnOsuCc"}

// shellAttributes are the options of declare, typeset and local that leave
// the values assigned later as they are.
const shellAttributes = "aAfFgIprtx"

// shellPrinters are commands that set no variable their arguments name.
var shellPrinters = map[string]bool{"echo": true, "printf": true, "[": true, "[[": true, "test": true, ":": true, "true": true, "false": true,
	"unset": true, "grep": true, "logger": true, "printenv": true}

// indirectSets finds what line sets through a command that names the
// variable in a way shellMaybeSet does not read, wherever the command stands
// (A=1 export ..., >f export ..., "export" ...):
//
//   - a name that is not written out: export $N=word, export "$N=word",
//     export $(cat f), export {A,B}=word, and readonly, declare, typeset,
//     local, read, mapfile and printf -v alike: any variable;
//   - a name written with other quotes than around the whole word, or
//     printf -v NAME: that one;
//   - a reference or a conversion of values (declare -n R=NAME, declare -l
//     NAME) or a trap: any variable, now or later (always);
//   - a command that may be any (a name made by an expansion, unless jvmup
//     knows the variables in it and they make another command, or a path), a
//     function or an alias of the files, eval and the like: any variable;
//   - a launcher variable that is an argument of a command jvmup does not
//     know: that one, so that a form not listed here gets a warning too.
//
// macOS's sh (bash 3.2) sets the variable for each but the element of an
// array with printf, ${!N:=word}, mapfile and declare -n and -l, which
// bash 5 does; dash for export, readonly, read and those of no builtin
// (#216, #223). An alias the line defines goes to rc.functions.
func (rc *mavenrc) indirectSets(line string, body bool, lookup func(string) string) indirectSet {
	var out indirectSet
	for _, c := range shellCommands(line, body) {
		found := func(names []string, any, always bool, why string) {
			out.names = append(out.names, names...)
			if any && c.body {
				out.inBody = true
				return
			}
			out.outside = out.outside || !c.body
			if out.why == "" || any && !out.any {
				out.why = why
			}
			out.any, out.always = out.any || any, out.always || always
		}
		name, known := rc.commandName(c.words[0], lookup)
		args := c.words[1:]
		if !known {
			found(nil, true, false, "a command jvmup does not know")
			continue
		}
		if name != c.words[0] && strings.Contains(c.words[0], "$") && (shellUnknown[name] || name == "printf") {
			found(nil, true, false, name)
			continue
		}
		takes, namer := shellNamers[name]
		switch {
		case name == "command" && asksCommand(strings.Join(args, " ")):
			// It sets nothing.
		case shellAnySetters[name]:
			later := func(a string) bool {
				return a == "DEBUG" || a == "ERR" || a == "RETURN" || strings.ContainsAny(a, "$`\"'\\")
			}
			found(nil, true, name == "trap" && len(args) > 1 && slices.ContainsFunc(args[1:], later), name)
		case rc.functions[name]:
			found(nil, true, false, "a call of the function "+name)
		case name == "alias":
			for _, a := range args {
				if n, _, _, assigns := shellSetTarget(a); assigns {
					rc.addFunction(n)
				}
				if n, _, assigns := strings.Cut(shellUnquoted.Replace(a), "="); assigns && shellReadAs[n] {
					found(nil, true, true, "an alias named "+n)
				}
			}
		case namer:
			why := name + " with a name jvmup does not read"
			if name == "printf" {
				// Only its first option names a variable: -v NAME, -vNAME.
				why = "printf -v"
				if len(args) == 0 || !strings.HasPrefix(args[0], "-v") {
					continue
				}
				if args[0] = strings.TrimPrefix(args[0], "-v"); args[0] == "" {
					args = args[1:]
				}
				args = args[:min(len(args), 1)]
			}
			if name == "getopts" {
				// The letters, the name, then what it reads.
				args = args[min(len(args), 1):min(len(args), 2)]
			}
			for i := 0; i < len(args); i++ {
				a := args[i]
				if len(a) > 1 && (a[0] == '-' || a[0] == '+') {
					if strings.IndexByte(shellValueOptions[name], a[len(a)-1]) >= 0 {
						i++
					}
					if (name == "declare" || name == "typeset" || name == "local") && strings.Trim(a[1:], shellAttributes) != "" {
						found(nil, true, true, name+" with an option jvmup does not follow")
					}
					continue
				}
				n, dynamic, plain, assigns := shellSetTarget(a)
				switch {
				case dynamic:
					found(nil, true, false, why)
				case !shellName(n) || plain && name != "printf" || !takes && !assigns:
					// The shell refuses it, shellMaybeSet finds it, or it is no
					// assignment.
				default:
					found([]string{n}, false, false, why)
				}
			}
		case shellPrinters[name] || strings.Contains(name, "/") || shellBlockWords[name] != 0:
		default:
			for _, a := range args {
				if n, _, _, _ := shellSetTarget(a); slices.Contains(launcherVariables, n) {
					// Most likely it sets nothing: only a warning (outside
					// is not set).
					out.names = append(out.names, n)
					if out.why == "" {
						out.why = "a command that names it"
					}
				}
			}
		}
	}
	if shellIndirectName.MatchString(line) {
		if body {
			out.inBody = true
		} else {
			out.any, out.outside, out.why = true, true, "${!NAME:=...}"
		}
	}
	return out
}

// commandName is the name of the command that word, the first of a simple
// command, runs: without its quotes, and with the variables in it. known is
// false when jvmup cannot tell it; a word with a / outside its expansions
// names a file, which sets nothing.
func (rc *mavenrc) commandName(word string, lookup func(string) string) (name string, known bool) {
	if !strings.ContainsAny(word, "$`\"'\\") {
		return word, true
	}
	name, dynamic, _, _ := shellSetTarget(word)
	if !dynamic {
		return name, true
	}
	for i := 0; i < len(word); i++ {
		if word[i] == '/' {
			return word, true
		}
		if j := skipQuoted(word, i); (word[i] == '$' || word[i] == '`') && j > i {
			i = j - 1
		}
	}
	if slices.ContainsFunc(shellReadName.FindAllStringSubmatch(word, -1), func(m []string) bool { return rc.doubtful(m[1]) }) {
		return "", false
	}
	v, n, ok := shellWord(word, lookup)
	fields := strings.Fields(v)
	if !ok || n != len(word) || len(fields) == 0 {
		return "", false
	}
	return fields[0], true
}

// shellSetTarget reads the name that word, an argument NAME, NAME=value or
// NAME+=value of export and the like, sets, its quotes removed and without
// the subscript of an array: dynamic when an expansion ({A,B} too) makes the
// name or a part of it, plain when shellMaybeSet finds it (it is written
// without a subscript, and without quotes but those around the whole word),
// assigns when an = follows it.
func shellSetTarget(word string) (name string, dynamic, plain, assigns bool) {
	var b strings.Builder
	plain = true
	quote := byte(0)
scan:
	for i := 0; i < len(word); i++ {
		switch c := word[i]; {
		case c == '=':
			assigns = true
			break scan
		case quote != 0 && c == quote:
			quote, plain = 0, false
		case (c == '$' || c == '`') && quote != '\'', c == '{' && quote == 0:
			return "", true, false, false
		case quote == 0 && (c == '"' || c == '\''):
			quote, plain = c, plain && i == 0
		case c == '\\' && quote != '\'':
			plain = false
		default:
			b.WriteByte(c)
		}
	}
	name, _, subscript := strings.Cut(strings.TrimSuffix(b.String(), "+"), "[")
	return name, false, plain && !subscript, assigns
}

// firstAnySetter names the first of words after which any variable may be
// set: ., source, eval and the like, a call of a function, or a name made by
// an expansion (indirect).
func firstAnySetter(words []string, functions map[string]bool, indirect indirectSet) string {
	for _, w := range words {
		switch {
		case shellAnySetters[w]:
			return w
		case functions[w]:
			return "a call of the function " + w
		}
	}
	if indirect.any {
		return indirect.why
	}
	return "a line that may set any variable"
}

// shellReaders are the commands that set a variable from their input.
var shellReaders = map[string]bool{"read": true, "mapfile": true, "readarray": true, "getopts": true, "for": true, "select": true}

// inLoop reports whether blocks, the blocks still open (bodies: whether
// each is a function's body), hold a loop or a function body, whose lines
// may run again after those that follow them.
func inLoop(blocks []string, bodies []bool) bool {
	// The words of shellOpeners["done"], compared without a lookup in a map
	// for each of what may be very many blocks (#250).
	return slices.Contains(bodies, true) || slices.ContainsFunc(blocks, func(b string) bool {
		return b == "for" || b == "while" || b == "until" || b == "select"
	})
}

// shellPrintsOnly reports whether every command of line, outside $(...), is
// one of shellPrinters: a NAME= in quotes there is text.
func shellPrintsOnly(line string) bool {
	return !slices.ContainsFunc(shellCommands(line, false), func(c shellCommand) bool { return !shellPrinters[c.words[0]] })
}

// recordSet records the line s (where, text, at, again), which jvmup does
// not read, when it may set a launcher variable (rcSet): those of set,
// every one after any may be set (anySet).
func (rc *mavenrc) recordSet(s rcSet, set []string, anySet bool, words []string, indirect indirectSet) {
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
		why = firstAnySetter(words, rc.functions, indirect)
	case slices.ContainsFunc(names, func(n string) bool { return slices.Contains(indirect.names, n) }):
		why = indirect.why
	case slices.ContainsFunc(strings.Fields(line), func(w string) bool { return shellReaders[strings.TrimLeft(w, "({!;&|")] }):
		why = "read"
	case strings.Contains(line, "$(") || strings.Contains(line, "`"):
		why = "a command substitution"
	}
	s.why, s.names, s.any = why, names, anySet
	rc.sets = append(rc.sets, s)
}

// recordSecrets records the line s for each variable of set, those it may
// set, that a password may reach Maven's output from (secretVariable). why
// says how the line sets it when jvmup knows no value it gives, and is empty
// when jvmup may read it (rcSecretValues). before are the variables before
// the line (#227).
func (rc *mavenrc) recordSecrets(s rcSet, set []string, before map[string]rcValue, indirect indirectSet) {
	if rc.tool != "" {
		return
	}
	for i, n := range set {
		if !secretVariable(n) || slices.Contains(set[:i], n) {
			continue
		}
		one := s
		one.names, one.at = []string{n}, maps.Clone(s.at)
		if v, ok := before[n]; ok {
			one.at[n] = v
		}
		switch {
		case s.why != "":
		case slices.Contains(indirect.names, n):
			one.why = indirect.why
		case shellReads(s.text, n):
			one.why = "read"
		}
		rc.secrets = append(rc.secrets, one)
	}
}

// shellReads reports whether a command of line sets the variable name from
// its input or a list (shellReaders).
func shellReads(line, name string) bool {
	return slices.ContainsFunc(shellCommands(line, false), func(c shellCommand) bool {
		args := c.words[1:]
		if c.words[0] == "for" || c.words[0] == "select" {
			args = args[:min(len(args), 1)]
		}
		return shellReaders[c.words[0]] && slices.ContainsFunc(args, func(a string) bool {
			n, _, _, _ := shellSetTarget(a)
			return n == name
		})
	})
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
