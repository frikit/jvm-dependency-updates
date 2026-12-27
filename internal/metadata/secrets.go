package metadata

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/netrc"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// RegisterSecrets makes jvmup mask, in all its output, the secrets that
// the settings and environment a build of opts.Tool in opts.ProjectDir
// reads hold: the passwords and headers of settings.xml servers and
// proxies (decrypted), coursier, sbt and netrc credentials, Gradle
// properties that look like passwords or tokens, JVMUP_REPO_<ID>_PASSWORD,
// the build's credentials (opts.Build), and the values of password-like -D
// options in the environment's *_OPTS and *_OPTIONS variables (MAVEN_OPTS,
// JAVA_TOOL_OPTIONS and the like), MAVEN_ARGS, MAVEN_CONFIG (which a
// JAR-based Maven wrapper passes to Maven) and the project's JVM option
// files, and of the environment variables whose names look like those of a
// password or a token (CORP_PASSWORD, NEXUS_TOKEN). It reads files only, and is called before the build tool runs, so
// that its output is masked too. Before the Maven version is known, the
// settings every Maven reading of .mvn/maven.config selects are read;
// call it again once the version is known.
func RegisterSecrets(opts Options) {
	readSettings(opts)
	if opts.Tool == "maven" && opts.ToolVersion == "" {
		// Maven before 3.9 splits the file at white space, 3.9.0 to 3.9.2
		// read every line as an argument, later ones skip # comments ("").
		for _, v := range []string{"3.8.8", "3.9.0"} {
			o := opts
			o.ToolVersion = v
			readSettings(o)
		}
	}
	projectSecrets(opts.ProjectDir, mavenBaseOf(opts))
	if opts.Tool == "maven" {
		// The options Maven's rc files set reach Maven too: MAVEN_CONFIG
		// for a JAR-based wrapper (#54), MAVEN_ARGS, MAVEN_OPTS and
		// MAVEN_DEBUG_OPTS (#177).
		env := defaultMavenEnv.forBuild(opts.ProjectDir, launcherOf(opts))
		for _, name := range []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_CONFIG"} {
			redact.JVMOptions(env.getenv(name))
		}
		redact.JVMOptions(env.shellValue("MAVEN_DEBUG_OPTS"))
		if env.rc != nil {
			// A password-like -D value jvmup can read in a line of the rc
			// files that it does not read (#177).
			for _, s := range env.rc.sets {
				for _, d := range env.rcMaskDefs(s) {
					redact.Property(d[0], d[1])
				}
			}
			// The other variables they set, as those of the environment:
			// each value a line gives one, also where it is not exported or
			// set again later (#227).
			lookup := func(name string) (string, bool) {
				if v, ok := env.rc.vars[name]; ok {
					return v, true
				}
				return os.LookupEnv(name)
			}
			for name, values := range env.rc.history {
				for _, v := range values {
					environmentSecret(name, v, lookup)
				}
			}
			for _, s := range env.rc.secrets {
				values, _ := env.rcSecretValues(s)
				for _, v := range values {
					environmentSecret(s.names[0], v, lookup)
				}
			}
		}
		// The eval of Maven 4.0.0-rc-4 to rc-7 gives MAVEN_OPTS,
		// .mvn/jvm.config, MAVEN_DEBUG_OPTS and (rc-4 and rc-5) MAVEN_ARGS
		// the values of the variables they name, also those the rc files
		// set without exporting them: the -D options as Maven and its JVM
		// get them (#132, #164, #177). Of a value jvmup does not know,
		// which MavenUnmaskedSecrets names, the text as written: jvmup may
		// print it as the value (#164). A Maven of no known version may be
		// one of them (#223).
		env.version = cmp.Or(opts.ToolVersion, unknownMaven)
		if env.evalsOpts() {
			m := env.evalScript(env.getenv("MAVEN_ARGS"), opts.ProjectDir)
			for _, d := range m.defines() {
				redact.Property(d.name, d.value)
				redact.Property(d.name, d.raw)
			}
		}
	}
}

// MavenUnmaskedSecrets returns a warning for each password-like -D option
// whose value jvmup cannot know, so that it cannot mask it in the output
// of the Maven of version mavenVersion, run as l says (forBuild), for the
// build in dir:
//
//   - the eval of the mvn script of 4.0.0-rc-4 to rc-7 runs a command
//     substitution, $(...) or `...`, in MAVEN_OPTS, .mvn/jvm.config,
//     MAVEN_DEBUG_OPTS and (rc-4 and rc-5) MAVEN_ARGS, and expands
//     variables jvmup does not know (positional parameters, those an
//     assignment it could not evaluate sets): the option reaches Maven
//     with a value only that eval knows (observed with the scripts of rc-4
//     to rc-7 under macOS's sh and dash, running a java that printed its
//     arguments: -Dx.password=$(printf v) gives -Dx.password=v). jvmup
//     registers the text as written, not the value Maven gets, so it cannot
//     mask that value wherever Maven or the build prints it (#164). A -D
//     option whose name jvmup cannot evaluate gets a warning too, and so
//     does a word that may expand to such options ($(cat args), "$@")
//     (#177);
//   - a line of the Unix rc files that jvmup does not read may set
//     MAVEN_OPTS, MAVEN_ARGS or MAVEN_DEBUG_OPTS (MAVEN_CONFIG for a
//     JAR-based wrapper) to a value jvmup does not know, for every Maven
//     (#177), or export such a value in a variable whose name looks like that
//     of a password, or that the JVM reads options from (secretVariable)
//     (#227).
//
// None when the script stops before Maven starts. For a Maven of no known
// version ("") they are those of every Maven and those of unknownMaven
// (#223).
func MavenUnmaskedSecrets(dir, mavenVersion string, l MavenLauncher) []string {
	env := defaultMavenEnv.forBuild(dir, l)
	env.version = mavenVersion
	out := env.unmaskedSecrets(dir)
	if mavenVersion == "" {
		env.version = unknownMaven
		for _, w := range env.unmaskedSecrets(dir) {
			if rest, ok := strings.CutPrefix(w, "the mvn script of Maven "+unknownMaven+" "); ok {
				w = "jvmup does not know the version of this Maven; if it is " + unknownMaven + ", its mvn script " + rest
			}
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// unknownMaven is the Maven whose reading of the options a Maven of no known
// version is taken to share, to mask them and to warn: its mvn script runs
// all of them through eval.
const unknownMaven = "4.0.0-rc-5"

func (e mavenEnv) unmaskedSecrets(dir string) []string {
	var out []string
	add := func(w string) {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	// warned are the variables of the eval with a warning of their own,
	// warnedOption the -D options it names, after their variable.
	warned, warnedOption := map[string]bool{}, map[string]bool{}
	evaluated := map[string]bool{}
	if e.evalsOpts() {
		evaluated["MAVEN_OPTS"], evaluated["MAVEN_DEBUG_OPTS"], evaluated["MAVEN_ARGS"] = true, true, e.evals()
		m := e.evalScript(e.getenv("MAVEN_ARGS"), dir)
		if m.stop.text != "" && !m.stop.doubtful {
			// Maven never starts: nothing prints a value (#177).
			return nil
		}
		for _, d := range m.defines() {
			if d.known {
				continue
			}
			var w string
			switch {
			case strings.ContainsAny(d.name, "$`(){}"):
				w = fmt.Sprintf("the mvn script of Maven %s runs %s through eval, which gives a -D option there a name jvmup cannot evaluate; if that option holds a password or a token, jvmup cannot mask its value in Maven's output", e.version, d.from)
			case !redact.SecretName(d.name):
				continue
			case d.from == fromJVMConfig && m.configUnread:
				w = fmt.Sprintf("the mvn script of Maven %s runs %s through eval, which may give -D%s a value jvmup does not read there (jvmup does not follow that file when the script would pass it through echo with a backslash escape echo reads, such as \\t, give echo a word such as -n, or stop on an unterminated quote; a value of letters, digits and -_.,:/@%%+=^ only, it reads): jvmup cannot mask that value in Maven's output; to have it masked, set the option in MAVEN_OPTS with the value in an exported variable", e.version, d.from, d.name)
			case d.doubt && e.rc != nil && e.rc.anyWhere != "":
				w = fmt.Sprintf("the mvn script of Maven %s runs %s through eval, which gives -D%s the value of a variable that %s may set in a way jvmup does not read: jvmup masks the value it reads, but if that line gives the variable another value, jvmup cannot mask that one in Maven's output", e.version, d.from, d.name, e.rc.anyWhere)
			default:
				w = fmt.Sprintf("the mvn script of Maven %s runs %s through eval, which gives -D%s a value jvmup cannot evaluate (a command substitution, or a variable jvmup does not know, such as one an rc file sets in a way jvmup does not read): jvmup cannot mask that value in Maven's output; export the value in a variable before running jvmup and name that variable in its place", e.version, d.from, d.name)
			}
			warned[d.from], warnedOption[d.from+" "+d.name] = true, true
			add(w)
		}
		for _, v := range []struct {
			r    evalResult
			from string
		}{{m.opts, "MAVEN_OPTS"}, {m.config, fromJVMConfig}, {m.debug, "MAVEN_DEBUG_OPTS"}, {m.args, "MAVEN_ARGS"}} {
			for i, a := range v.r.args {
				if !v.r.kept[i] || !mayExpandToOption(a.raw) || namedDefine(unquoted(a.raw)) {
					continue
				}
				if m.stop.text != "" && strings.Contains(a.raw, m.stop.text) {
					// What the shell may stop on expands to nothing.
					continue
				}
				if i > 0 && v.from == "MAVEN_ARGS" && slices.Contains([]string{"-D", "--define"}, unquoted(v.r.args[i-1].raw)) {
					// The value of -D: its own warning names it.
					continue
				}
				warned[v.from] = true
				add(fmt.Sprintf("the mvn script of Maven %s runs %s through eval, which expands a word there with what jvmup cannot evaluate (a command substitution, or a parameter such as \"$@\") into arguments jvmup does not know: if one is a -D option that holds a password or a token, jvmup cannot mask its value in Maven's output", e.version, v.from))
			}
		}
	}
	if e.rc == nil {
		return out
	}
	for _, s := range e.rc.sets {
		if s.unreached {
			continue
		}
		// The -D options the line names: when the eval's own warnings name
		// each of them in the variable, they say it all; a line that names
		// none (eval, MAVEN_OPTS=$(cat f)) is said by a warning of the eval
		// for the variable (#177).
		options := rcOptionNames(s.text)
		said := func(n string) bool {
			return len(options) > 0 && !slices.ContainsFunc(options, func(o string) bool { return !warnedOption[n+" "+o] })
		}
		var names []string
		for _, n := range s.names {
			switch {
			case !e.rc.doubtful(n):
				// A line jvmup reads sets it again later.
			case n == "MAVEN_CONFIG" && !e.config, n == "MAVEN_ARGS" && e.config:
				// The launcher does not read it.
			case evaluated[n] && (said(n) || len(options) == 0 && warned[n]):
				// The eval's own warnings name it.
			default:
				names = append(names, n)
			}
		}
		if len(names) == 0 || !e.rcSetRisky(s) {
			continue
		}
		advice := "give the value to a variable with a plain assignment jvmup reads, or export it before running jvmup, and name that variable in the option"
		if s.batch {
			advice = "set the option with a plain set (set \"MAVEN_OPTS=...\") after the last line jvmup does not read for certain, or give the value to a variable in the environment before running jvmup and name that variable in the option"
		}
		gives := "a -D option there"
		if s.any {
			gives += ", or a variable of another name that the build prints,"
		}
		add(fmt.Sprintf("%s may set %s in a way jvmup does not read (%s): if that gives %s a password or a token, jvmup cannot mask its value in Maven's output; to have it masked, %s", s.where, orList(names, "or"), s.why, gives, advice))
	}
	for _, s := range e.rc.secrets {
		n := s.names[0]
		if s.unreached || !e.rc.doubtful(n) || !e.evalsOpts() && !e.rc.mayExport(n) {
			// It never runs, a line jvmup reads sets it again later, or it
			// does not reach Maven, but through a variable above.
			continue
		}
		if _, unknown := e.rcSecretValues(s); !unknown {
			continue
		}
		why := s.why
		if why == "" {
			why = "a line jvmup does not read"
			if strings.Contains(s.text, "$(") || strings.Contains(s.text, "`") {
				why = "a command substitution"
			}
		}
		gives, advice := "it", "give it the value with a plain assignment jvmup reads, or set it before running jvmup instead"
		if jvmOptionVariable(n) {
			gives, advice = "a -D option there", "give the value to a variable with a plain assignment jvmup reads, or export it before running jvmup, and name that variable in the option"
		}
		add(fmt.Sprintf("%s may set %s in a way jvmup does not read (%s): if that gives %s a password or a token, jvmup cannot mask its value in Maven's output; to have it masked, %s", s.where, n, why, gives, advice))
	}
	if e.rc != nil && e.rc.ifs != "" {
		// jvmup splits the options at white space only.
		var names []string
		for _, n := range []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_DEBUG_OPTS"} {
			if (n != "MAVEN_ARGS" || !e.config) && (namesSecret(e.shellValue(n)) ||
				slices.ContainsFunc(e.rc.sets, func(s rcSet) bool { return slices.Contains(s.names, n) && namesSecret(s.text) })) {
				names = append(names, n)
			}
		}
		if len(names) > 0 {
			add(fmt.Sprintf("%s sets IFS, at whose characters the shell then splits %s, where jvmup splits at white space: jvmup may not mask the value of a password or a token there in Maven's output; to have it masked, set IFS in a subshell or for one command only", e.rc.ifs, orList(names, "and")))
		}
	}
	return out
}

// assignedName finds what stands before an = in options.
var assignedName = regexp.MustCompile(`([A-Za-z0-9_.-]+)=`)

// namesSecret reports whether text gives a value to an option whose name
// looks like that of a password or a token.
func namesSecret(text string) bool {
	return slices.ContainsFunc(assignedName.FindAllStringSubmatch(text, -1), func(m []string) bool { return redact.SecretName(m[1]) })
}

// rcFromUnknown is the rcSet.why of a line jvmup reads whose value comes
// from a variable it does not know.
const rcFromUnknown = "from a variable jvmup does not know"

// rcSetRisky reports whether the rc line s may give a launcher variable a
// password jvmup does not know: one that sets it from what jvmup does not
// read (a command, read, a sourced file, a variable it does not know), or
// one whose password-like -D options jvmup cannot read (rcOptions); every
// batch file with a line jvmup does not read for certain (#188).
func (e mavenEnv) rcSetRisky(s rcSet) bool {
	if s.batch || s.why != "a line jvmup does not read" {
		return true
	}
	_, risky := e.rcOptions(s)
	return risky
}

// rcAssigned finds where a line of an rc file assigns a variable
// (also export NAME=, "NAME=, NAME+=, NAME[0]=): the quote before the name,
// the name and the +; rcAssignments finds ${NAME:=word} too.
var rcAssigned = regexp.MustCompile(`(?:^|[\s;&|(){}])(["']?)([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?(\+?)=`)

// rcAssignment is a place where a line of an rc file assigns the variable
// name: text is what follows NAME=, or the word of ${NAME:=word}
// or ${NAME=word} when operand is set, quoted when that is in double
// quotes, open when no } ends it. adds is set for NAME+=, whose value goes
// on after the one the variable has.
type rcAssignment struct {
	name, text                  string
	operand, quoted, open, adds bool
}

// rcAssignments returns the places where line assigns a launcher variable.
func rcAssignments(line string) []rcAssignment {
	return assignmentsOf(line, func(name string) bool { return slices.Contains(launcherVariables, name) })
}

// assignmentsOf returns the places where line assigns a variable wanted holds
// for.
func assignmentsOf(line string, wanted func(name string) bool) []rcAssignment {
	var out []rcAssignment
	for _, m := range rcAssigned.FindAllStringSubmatchIndex(line, -1) {
		if !wanted(line[m[4]:m[5]]) {
			continue
		}
		if m[3] > m[2] && shellPrintsOnly(line) {
			// echo "MAVEN_OPTS=..."
			continue
		}
		// export "NAME=value" is read as NAME="value" (#223).
		out = append(out, rcAssignment{name: line[m[4]:m[5]], text: line[m[2]:m[3]] + line[m[1]:], adds: m[7] > m[6]})
	}
	for _, m := range assignment.FindAllStringSubmatchIndex(line, -1) {
		if name := line[m[2]:m[3]]; wanted(name) {
			a := rcAssignment{name: name, text: line[m[1]:], operand: true, quoted: inDoubleQuotes(line[:m[0]])}
			if end := braceEnd(line, m[1]); end < 0 {
				a.open = true
			} else {
				a.text = line[m[1]:end]
			}
			out = append(out, a)
		}
	}
	return out
}

// inDoubleQuotes reports whether what follows before, the start of a line, is
// in double quotes.
func inDoubleQuotes(before string) bool {
	double, single := false, false
	for i := 0; i < len(before); i++ {
		switch c := before[i]; {
		case single:
			single = c != '\''
		case c == '\\':
			i++
		case c == '"':
			double = !double
		case c == '\'':
			single = !double
		}
	}
	return double
}

// values returns the values a may give its variable, with the variables
// lookup gives, and the names of those it reads: one, or for the word of
// ${NAME:=word} those in and out of double quotes, where single quotes are
// text or not: masking both does no harm. ok is false when jvmup cannot
// evaluate it, or sh and dash read it differently (evalOperand) (#216).
func (a rcAssignment) values(lookup func(string) string) (values, reads []string, ok bool) {
	if !a.operand {
		v, n, ok := shellWord(a.text, lookup)
		values = []string{v}
		if a.adds {
			values = append(values, lookup(a.name)+v)
		}
		return values, shellExpandedNames(a.text[:n]), ok
	}
	if a.open {
		return nil, nil, false
	}
	for _, m := range shellReadName.FindAllStringSubmatch(a.text, -1) {
		reads = append(reads, m[1])
	}
	st := newEvalState(envVars(lookup))
	st.strict = true
	_, status, _ := evalOperand(a.text, st, a.quoted)
	ok = status == evalOK
	for _, quoted := range []bool{false, true} {
		pieces, status, _ := evalOperand(a.text, newEvalState(envVars(lookup)), quoted)
		if status != evalOK {
			continue
		}
		var b strings.Builder
		for _, p := range pieces {
			b.WriteString(p.text)
		}
		values = append(values, b.String())
	}
	return values, reads, ok
}

// rcOptions reads the values the rc line s, which jvmup does not read as a
// whole (a line in a condition, say), assigns to launcher variables, each as
// one shell word with the variables expanded to the values they have where
// the line runs (#188), and returns their password-like -D options
// (-Dname=value, -D name=value, --define name=value, --define=name=value),
// name and value. risky is set when one may hold a password jvmup does not
// know: a word it cannot evaluate, one that reads a variable a line jvmup
// does not read may set, or, in a loop or a function body, one the files
// set (the line may run after a later line sets it again), or a
// password-like value the launcher may read otherwise: one that is not
// plain (plainWord) where the mvn script's eval reads it again, or holds a
// file name pattern where the script splits it (#177). For a batch file,
// the values rcBatchDefs reads, always risky.
func (e mavenEnv) rcOptions(s rcSet) (defs [][2]string, risky bool) {
	if s.batch {
		return e.rcBatchDefs(s), true
	}
	lookup, doubtful := e.rcLine(s)
	for _, a := range rcAssignments(s.text) {
		name := a.name
		values, reads, ok := a.values(lookup)
		if !ok {
			risky = true
			if !a.operand {
				continue
			}
		}
		if a.adds && s.again && strings.TrimLeft(values[0], " \t") == values[0] && values[0] != "" {
			// It may run more than once, each time adding to the last option.
			risky = true
		}
		if slices.ContainsFunc(reads, func(v string) bool {
			return !slices.Contains(launcherVariables, v) && (doubtful(v) || s.again && e.rc.setsVariable(v, s.at[v]))
		}) {
			risky = true
		}
		evals := name == "MAVEN_ARGS" && e.evals() || (name == "MAVEN_OPTS" || name == "MAVEN_DEBUG_OPTS") && e.evalsOpts()
		for _, value := range values {
			for _, d := range passwordDefines(strings.Fields(value)) {
				defs = append(defs, d)
				if evals && !plainWord(d[1]) || !evals && strings.ContainsAny(d[1], "*?[") {
					risky = true
				}
			}
		}
	}
	return defs, risky
}

// rcLine returns the value of a variable as the rc line s reads it, and
// whether a line jvmup does not read may have given it another.
func (e mavenEnv) rcLine(s rcSet) (lookup func(string) string, doubtful func(string) bool) {
	lookup = func(name string) string {
		if v, ok := s.at[name]; ok {
			if v.set {
				return v.value
			}
		} else if v, ok := e.rc.vars[name]; ok {
			return v
		}
		return e.baseValue(name)
	}
	doubtful = func(name string) bool {
		if v, ok := s.at[name]; ok {
			return v.doubt
		}
		return e.rc.maybe[name] || e.rc.doubtful(name)
	}
	return lookup, doubtful
}

// rcSecretValues returns the values that s, a line of mavenrc.secrets, may give
// its variable, to mask: as the line reads the variables in them, and with
// each value those held (lookups). unknown is set when it may give one jvmup
// does not know, as for rcOptions (#227).
func (e mavenEnv) rcSecretValues(s rcSet) (out []string, unknown bool) {
	name := s.names[0]
	unknown = s.why != ""
	lookup, doubtful := e.rcLine(s)
	for _, a := range assignmentsOf(s.text, func(n string) bool { return n == name }) {
		values, reads, ok := a.values(lookup)
		out = append(out, values...)
		if a.operand && lookup(name) != "" && !doubtful(name) {
			// ${NAME:=word} leaves the value it has.
			continue
		}
		unknown = unknown || !ok || a.adds && (s.again || doubtful(name)) ||
			slices.ContainsFunc(reads, func(v string) bool { return doubtful(v) || s.again && e.rc.setsVariable(v, s.at[v]) })
		if a.adds {
			reads = append(reads, name)
		}
		for _, l := range e.rc.lookups(reads, s.at, e.baseValue) {
			values, _, _ := a.values(l)
			out = append(out, values...)
		}
	}
	return out, unknown
}

// rcMaskDefs returns every password-like -D option jvmup can read in the
// rc line s, name and value, to mask: those of rcOptions, at the line, and
// those with each value the variables it reads held in the files, at the
// end of them, or in the environment (rcLookups). Masking more than Maven
// gets does no harm; a line in a function body, say, may run after a later
// line sets the variable (#188).
func (e mavenEnv) rcMaskDefs(s rcSet) [][2]string {
	defs, _ := e.rcOptions(s)
	if s.batch {
		return defs
	}
	var names []string
	for _, m := range shellReadName.FindAllStringSubmatch(s.text, -1) {
		names = append(names, m[1])
	}
	for _, a := range rcAssignments(s.text) {
		if a.adds {
			names = append(names, a.name)
		}
	}
	for _, lookup := range e.rc.lookups(names, s.at, e.baseValue) {
		for _, a := range rcAssignments(s.text) {
			if values, _, ok := a.values(lookup); ok || a.operand {
				for _, value := range values {
					defs = append(defs, passwordDefines(strings.Fields(value))...)
				}
			}
		}
	}
	return defs
}

// baseValue is the value of the environment variable name before the rc
// files run.
func (e mavenEnv) baseValue(name string) string {
	if e.base != nil {
		return e.base(name)
	}
	return e.getenv(name)
}

// passwordDefines returns the password-like -D options of args, name and
// value: -Dname=value, -D name=value, --define name=value and
// --define=name=value.
func passwordDefines(args []string) [][2]string {
	var defs [][2]string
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
		if k, v, _ := strings.Cut(def, "="); redact.SecretName(k) {
			defs = append(defs, [2]string{k, v})
		}
	}
	return defs
}

// batchDefine finds the -D options written in a batch file: the name, and
// the value, in double quotes or up to what ends a word of cmd.
var batchDefine = regexp.MustCompile(`(?i)(?:-D|--define[= ]\s*)([A-Za-z0-9_.-]+)=("[^"\r\n]*"?|[^\s"&|<>)]*)`)

// batchQuotedDefine finds a -D option written in double quotes in a batch
// file, whose value runs up to the closing quote.
var batchQuotedDefine = regexp.MustCompile(`(?i)"(?:-D|--define=)([A-Za-z0-9_.-]+)=([^"\r\n]*)"`)

// batchReadName finds the variables a batch value expands: %NAME% (also
// %NAME:~0,4% and the like) and !NAME!.
var batchReadName = regexp.MustCompile(`%([A-Za-z_][^%\s:=]*)(?::[^%]*)?%|!([A-Za-z_][^!\s:=]*)(?::[^!]*)?!`)

// rcBatchDefs returns the password-like -D options written anywhere in the
// batch file of s (its text), to mask: each value as written, without its
// quotes and ^, and with %NAME% expanded to each value the variable held
// in the files, at the end of them, or in the environment (#188).
func (e mavenEnv) rcBatchDefs(s rcSet) [][2]string {
	var defs [][2]string
	// A whole option in double quotes: "-Dname=value with spaces".
	matches := batchDefine.FindAllStringSubmatch(s.text, -1)
	for _, m := range batchQuotedDefine.FindAllStringSubmatch(s.text, -1) {
		matches = append(matches, []string{m[0], m[1], m[2]})
	}
	for _, m := range matches {
		if !redact.SecretName(m[1]) {
			continue
		}
		raw := strings.Trim(m[2], `"`)
		defs = append(defs, [2]string{m[1], raw}, [2]string{m[1], strings.ReplaceAll(raw, "^", "")})
		var names []string
		for _, r := range batchReadName.FindAllStringSubmatch(raw, -1) {
			names = append(names, strings.ToUpper(r[1]+r[2]))
		}
		for _, lookup := range e.rc.lookups(names, nil, func(n string) string { return e.baseValue(strings.ToUpper(n)) }) {
			defs = append(defs, [2]string{m[1], batchExpand(raw, func(n string) string { return lookup(strings.ToUpper(n)) })})
		}
	}
	return defs
}

// rcOptionName finds the names of the -D options a line of an rc file
// names as text.
var rcOptionName = regexp.MustCompile(`(?:-D|--define[= ])\s*([A-Za-z0-9_.-]+)=`)

// rcOptionNames returns the names of the password-like -D options line
// names as text.
func rcOptionNames(line string) []string {
	var out []string
	for _, m := range rcOptionName.FindAllStringSubmatch(line, -1) {
		if redact.SecretName(m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// namedDefine reports whether the word w, without quotes, is a -D option
// whose name already gets a warning of its own: a password-like one, or
// one jvmup cannot evaluate.
func namedDefine(w string) bool {
	def, ok := strings.CutPrefix(w, "-D")
	if !ok {
		def, ok = strings.CutPrefix(w, "--define=")
	}
	name, _, _ := strings.Cut(def, "=")
	return ok && (redact.SecretName(name) || strings.ContainsAny(name, "$`(){}"))
}

// mayExpandToOption reports whether a word jvmup kept as written (raw) may
// give the eval arguments that are -D options jvmup does not see: an
// unquoted expansion ($(...), `...`, $NAME, ${...}, $@), whose value the
// shell splits at white space, "$@", which gives one argument for each
// parameter, or a quoted expansion with nothing but - or --define's start
// before it, whose value may be the option itself (#177).
func mayExpandToOption(raw string) bool {
	var lead strings.Builder
	started, quoted := false, false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '\\' && i+1 < len(raw):
			if !started {
				lead.WriteByte(raw[i+1])
			}
			i++
		case c == '\'' && !quoted:
			j := strings.IndexByte(raw[i+1:], '\'')
			if j < 0 {
				return true
			}
			if !started {
				lead.WriteString(raw[i+1 : i+1+j])
			}
			i += j + 1
		case c == '"':
			quoted = !quoted
		case c == '`' || c == '$' && i+1 < len(raw) && strings.IndexByte("({@*#?!-$0123456789_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", raw[i+1]) >= 0:
			if !quoted || strings.HasPrefix(raw[i:], "$@") || strings.HasPrefix(raw[i:], "${@") {
				return true
			}
			if l := lead.String(); !started && (l == "" || l == "-" || strings.HasPrefix("--define", l)) {
				return true
			}
			started = true
			j := skipQuoted(raw, i)
			if c == '$' && raw[i+1] != '(' && raw[i+1] != '{' {
				// $NAME: the name is read as text.
				j = i + 1
			}
			if j < 0 {
				return true
			}
			i = j - 1
		default:
			if !started {
				lead.WriteByte(c)
			}
		}
	}
	return false
}

// registerSecrets takes the secrets s holds, and those of the environment
// and the project's option files, as redact.Secret values.
func (s *settings) registerSecrets() {
	for _, v := range s.Servers {
		if v.unresolved != "" {
			// Ignored, and named in messages as written.
			continue
		}
		// A user without a password, too: a token given as the user (#135).
		redact.Credentials(v.Username, v.Password)
		for _, h := range [][]headerProperty{v.HTTPHeaders, v.WagonAll.headers(), v.WagonGet.headers()} {
			for _, p := range h {
				redact.Secret(p.Value)
			}
		}
		for _, h := range v.headers {
			redact.Secret(h)
		}
	}
	for _, p := range s.Proxies {
		redact.Credentials(p.Username, p.Password)
	}
	s.registerHeldSecrets()
	for _, h := range slices.Concat(slices.Collect(maps.Values(s.hosts)), slices.Collect(maps.Values(s.hostsExact))) {
		redact.Credentials(h.Username, h.Password)
	}
	for name, p := range s.gradle {
		redact.Property(name, p.value)
		if name == "org.gradle.jvmargs" {
			redact.JVMOptions(p.value)
		}
	}
	for _, c := range s.build {
		redact.Credential(c)
	}
	all := slices.Concat(s.proxies, s.jvmProxies, s.ivyProxies)
	for _, defs := range s.runnerProxies {
		all = append(all, defs...)
	}
	for _, p := range all {
		// Ivy's answer to the proxy (ivyUser) too (#111).
		for _, u := range []*url.Userinfo{proxyUser(p), p.ivyUser} {
			if u != nil {
				pass, _ := u.Password()
				redact.Credentials(u.Username(), pass)
			}
		}
	}
	for _, kv := range os.Environ() {
		name, v, _ := strings.Cut(kv, "=")
		environmentSecret(name, v, os.LookupEnv)
	}
}

// environmentSecret takes the secrets that the value v of the environment
// variable name holds, as redact.Secret values; lookup reads the others.
func environmentSecret(name, v string, lookup func(string) (string, bool)) {
	switch {
	case strings.HasPrefix(name, "JVMUP_REPO_") && strings.HasSuffix(name, "_PASSWORD"):
		// With its user, when JVMUP_REPO_<ID>_USERNAME gives one: the
		// Basic authentication of the pair.
		user, _ := lookup(strings.TrimSuffix(name, "PASSWORD") + "USERNAME")
		redact.Credentials(user, v)
	case strings.HasPrefix(name, "JVMUP_REPO_") && strings.HasSuffix(name, "_USERNAME"):
		// Alone, a token given as the user (#135).
		if _, ok := lookup(strings.TrimSuffix(name, "USERNAME") + "PASSWORD"); !ok {
			redact.Credentials(v, "")
		}
	case slices.Contains(proxyEnvVars, name):
		// Go sends the userinfo of the environment's proxy itself
		// (Proxy-Authorization); a user alone too (#135).
		if user, pass, ok := proxyEnvUserinfo(v); ok {
			redact.Credentials(user, pass)
		}
		redact.Property(name, v)
	case strings.HasSuffix(name, "_OPTS") || strings.HasSuffix(name, "_OPTIONS") || name == "MAVEN_ARGS" || name == "MAVEN_CONFIG":
		redact.JVMOptions(v)
	default:
		// A variable that build code may read and print
		// (sys.env("CORP_PASSWORD"), System.getenv("NEXUS_TOKEN")):
		// masked even when the build fails before jvmup learns which
		// credentials it resolved.
		redact.Property(name, v)
	}
}

// proxyUser is the credentials of p's proxy URL, nil for none.
func proxyUser(p proxyDef) *url.Userinfo {
	if p.proxy == nil {
		return nil
	}
	return p.proxy.User
}

// proxyEnvUserinfo is the user and password of the proxy URL v of
// HTTPS_PROXY or HTTP_PROXY, read as Go's http.ProxyFromEnvironment reads
// it: a value without a scheme is an http:// one.
func proxyEnvUserinfo(v string) (user, pass string, ok bool) {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if u, err = url.Parse("http://" + v); err != nil {
			return "", "", false
		}
	}
	if u.User == nil {
		return "", "", false
	}
	pass, _ = u.User.Password()
	return u.User.Username(), pass, true
}

// projectOptionFiles are the JVM and tool option files of a project, by
// the build tool whose launcher reads them.
var projectOptionFiles = []struct{ tool, file string }{
	{"maven", ".mvn/jvm.config"}, {"maven", ".mvn/maven.config"},
	{"sbt", ".jvmopts"}, {"sbt", ".sbtopts"},
	{"mill", ".mill-jvm-opts"}, {"mill", ".config/mill-jvm-opts"}, {"mill", ".mill-opts"}, {"mill", ".config/mill-opts"},
}

// projectSecrets takes the values of password-like -D options in the JVM
// and tool option files of the project in dir (projectOptionFiles), as
// redact.Secret values: split at white space as the JVM splits options,
// and also as the tool reads them, one option a line: Maven 3.9 and later
// .mvn/maven.config (mavenConfigArgs), Mill's mill-jvm-opts and mill-opts
// with their variables put in (millConfig), so that a value with a space,
// or one from a variable, is masked whole (#169). Maven's files are those
// of the .mvn folder it reads: base (mavenEnv.baseDir), and also, when it
// differs, the nearest one at or above dir (mavenBaseDir), which a build of
// the folder run in another way reads. A file that cannot be read is named
// by optionFileWarnings.
func projectSecrets(dir, base string) {
	if dir == "" {
		return
	}
	bases := []string{mavenBaseDir(dir)}
	if base != "" && base != bases[0] {
		bases = append(bases, base)
	}
	for _, f := range projectOptionFiles {
		paths := []string{filepath.Join(dir, filepath.FromSlash(f.file))}
		if f.tool == "maven" {
			paths = nil
			for _, b := range bases {
				paths = append(paths, filepath.Join(b, filepath.FromSlash(f.file)))
			}
		}
		for _, path := range paths {
			data, err := readfile.Read(path)
			if err != nil {
				continue
			}
			redact.JVMOptions(string(data))
			if f.file == ".mvn/maven.config" {
				propertySecrets(mavenConfigArgs(path, ""))
				// -D and --define with the value in the next argument too,
				// as each Maven splits the file (#155).
				for _, v := range []string{"3.8.8", "3.9.0", ""} {
					for name, val := range defines(mavenConfigArgs(path, v)) {
						redact.Property(name, val)
					}
				}
			}
		}
	}
	for _, name := range []string{"mill-jvm-opts", "mill-opts"} {
		opts, _, _ := millConfig(dir, name, os.Getenv)
		propertySecrets(opts)
	}
}

// propertySecrets takes the values of the password-like -Dname=value
// options among args, each a whole option, as redact.Secret values.
func propertySecrets(args []string) {
	for _, a := range args {
		if kv, ok := strings.CutPrefix(a, "-D"); ok {
			if name, v, ok := strings.Cut(kv, "="); ok {
				redact.Property(name, v)
			}
		}
	}
}

// mavenBaseDir is the folder whose .mvn Maven reads for a build run in
// dir: the nearest of dir and its parents with a .mvn folder, as bin/mvn's
// find_maven_basedir finds it (Maven 3.10.3; checked: a module run alone
// reads its parent's .mvn/jvm.config and .mvn/maven.config), else dir.
func mavenBaseDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	if d := mvnFolder(abs); d != "" {
		return d
	}
	return dir
}

// optionFileWarnings are the warnings for the option files of the build of
// tool in dir that exist but cannot be read (#169): jvmup uses none of their
// options and masks none of their values. Maven stops on .mvn/maven.config
// and its launcher goes on without .mvn/jvm.config; sbt's launcher goes on
// without .jvmopts and .sbtopts (checked with Maven 3.10.3 and sbt 2.1.3).
// Mill's launcher stops on the mill-jvm-opts or mill-opts file it reads
// (millConfig), which may be its root build file, except that Mill 1.0
// takes an option file it cannot read as empty; one it does not reach
// gives no warning. Maven's are those of the .mvn folder it reads
// (env.baseDir), also a parent's; a Maven before 3.3.1 reads none, and
// gives none. A file whose existence cannot be told
// (its folder cannot be searched) is not there for these launchers either.
// Maven reads no settings when it stops on .mvn/maven.config, and jvmup
// then reads none either (readSettings) (#179).
func optionFileWarnings(tool, dir string, getenv func(string) string, env mavenEnv) []string {
	if dir == "" {
		return nil
	}
	const unused = "jvmup uses none of its options, and the password-like values it may set are not masked in jvmup's output"
	var out []string
	if tool == "mill" {
		for _, name := range []string{"mill-jvm-opts", "mill-opts"} {
			if _, _, f := millConfig(dir, name, getenv); f != "" {
				says := "Mill's launcher stops on it"
				// Mill 1.0 reads no .config/<name> (Mill 1.1.7 and later do).
				if strings.HasPrefix(f, ".") && !strings.HasPrefix(f, ".config/") {
					switch v := millLauncherVersion(dir, getenv); {
					case v == "":
						says = "Mill's launcher stops on it (Mill 1.0's takes it as empty)"
					case version.Compare(v, "1.1.0") < 0:
						says = "Mill 1.0's launcher takes it as empty"
					}
				}
				w := filepath.Join(dir, filepath.FromSlash(f)) + " cannot be read: " + says + "; " + unused
				if !slices.Contains(out, w) {
					out = append(out, w)
				}
			}
		}
		return out
	}
	base := dir
	if tool == "maven" {
		if !readsMvnDir(env.version) {
			// Maven 3.2.5 reads no .mvn folder.
			return nil
		}
		base = env.baseDir(dir)
	}
	for _, f := range projectOptionFiles {
		if f.tool != tool {
			continue
		}
		path := filepath.Join(base, filepath.FromSlash(f.file))
		if _, found, err := readExisting(path); !found || err == nil {
			continue
		}
		if st, err := os.Stat(path); tool == "maven" && err == nil && !st.Mode().IsRegular() {
			// Maven's launchers and Maven read these only when they are
			// files ([ -f ], isFile()), and skip a folder (checked with
			// Maven 3.8.8 and 3.10.3) (#179).
			continue
		}
		stops := map[string]string{"maven": "Maven's launcher goes on without it", "sbt": "sbt's launcher goes on without it"}[tool]
		use := unused
		if f.file == ".mvn/maven.config" {
			stops = "Maven stops on it"
			use = "jvmup reads no Maven settings file for this build either, uses none of its options, and the password-like values it may set are not masked in jvmup's output"
		}
		out = append(out, path+" cannot be read: "+stops+"; "+use)
	}
	return out
}

// registerHeldSecrets takes coursier's credentials and those a Bazel build
// reads from ~/.netrc, also when jvmup withholds them (readSettings): the
// build tool may still send them, and print them. Those an sbt or Gradle
// build does not use are taken too: build code may still read them.
func (s *settings) registerHeldSecrets() {
	// Also the entries the tool does not send: sbt's coursier entries, and
	// an inline value its coursier ignores (#104).
	// A user without a password too (host user: inline, an empty
	// .password, scala-cli's "value:"): a token given as the user (#135).
	for _, c := range slices.Concat(s.coursier, s.netrcCoursier, s.unusedCoursier, s.ignoredCoursier) {
		redact.Credentials(c.username, c.password)
	}
	for _, e := range s.netrcResolver {
		redact.Credentials(e.Login, e.Password)
		if e.Account != "" && e.Password != "" {
			redact.Credentials(e.Account, e.Password)
		}
	}
}

// registerNetrcSecrets takes the logins and passwords of a .netrc file,
// also one that its readers would reject.
func registerNetrcSecrets(path string) {
	text, err := netrc.Read(path)
	if err != nil {
		return
	}
	entries, _ := netrc.ParseStarlark(text)
	for _, e := range entries {
		redact.Credentials(e.Login, e.Password)
	}
	machines, _, _ := netrc.ParseJava(text)
	for _, e := range machines {
		redact.Credentials(e.Login, e.Password)
		if e.Account != "" && e.Password != "" {
			redact.Credentials(e.Account, e.Password)
		}
	}
	words := strings.Fields(text)
	for i, w := range words {
		if (w == "password" || w == "account") && i+1 < len(words) {
			redact.Secret(words[i+1])
		}
	}
}
