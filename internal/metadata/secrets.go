package metadata

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/netrc"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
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
	projectSecrets(opts.ProjectDir)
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
				defs, _ := env.rcOptions(s)
				for _, d := range defs {
					redact.Property(d[0], d[1])
				}
			}
		}
		// The eval of Maven 4.0.0-rc-4 to rc-7 gives MAVEN_OPTS,
		// .mvn/jvm.config, MAVEN_DEBUG_OPTS and (rc-4 and rc-5) MAVEN_ARGS
		// the values of the variables they name, also those the rc files
		// set without exporting them: the -D options as Maven and its JVM
		// get them (#132, #164, #177). Of a value jvmup does not know,
		// which MavenUnmaskedSecrets names, the text as written: jvmup may
		// print it as the value (#164).
		env.version = opts.ToolVersion
		if env.evalsOpts() {
			m := env.evalScript(env.getenv("MAVEN_ARGS"), opts.ProjectDir)
			for _, d := range m.defines() {
				redact.Property(d.name, d.value)
				redact.Property(d.name, d.raw)
			}
		}
		// Maven reads .mvn from the base folder, which may be above the
		// project folder (#97).
		if base := env.baseDir(opts.ProjectDir); opts.ProjectDir != "" && base != opts.ProjectDir {
			projectSecrets(base)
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
//     (#177).
//
// None when the script stops before Maven starts.
func MavenUnmaskedSecrets(dir, mavenVersion string, l MavenLauncher) []string {
	env := defaultMavenEnv.forBuild(dir, l)
	env.version = mavenVersion
	return env.unmaskedSecrets(dir)
}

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
			advice = "give the value to a variable with a plain set outside blocks that jvmup reads, or set it in the environment before running jvmup, and name that variable in the option"
		}
		add(fmt.Sprintf("%s may set %s in a way jvmup does not read (%s): if that gives a -D option there a password or a token, jvmup cannot mask its value in Maven's output; to have it masked, %s", s.where, orList(names, "or"), s.why, advice))
	}
	return out
}

// rcFromUnknown is the rcSet.why of a line jvmup reads whose value comes
// from a variable it does not know.
const rcFromUnknown = "from a variable jvmup does not know"

// rcSetRisky reports whether the rc line s may give a launcher variable a
// password jvmup does not know: one that sets it from what jvmup does not
// read (a command, read, a sourced file, a variable it does not know), or
// one whose password-like -D options jvmup cannot read (rcOptions).
func (e mavenEnv) rcSetRisky(s rcSet) bool {
	if s.why != "a line jvmup does not read" {
		return true
	}
	_, risky := e.rcOptions(s)
	return risky
}

// rcAssigned finds where a line of an rc file assigns a launcher variable
// (also export NAME=, NAME+=).
var rcAssigned = regexp.MustCompile(`(?:^|[\s;&|(){}])(MAVEN_OPTS|MAVEN_ARGS|MAVEN_DEBUG_OPTS|MAVEN_CONFIG)\+?=`)

// rcOptions reads the values the rc line s, which jvmup does not read as a
// whole (a line in a condition, say), assigns to launcher variables, each as
// one shell word with the variables jvmup reads expanded, and returns their
// password-like -D options (-Dname=value, -D name=value, --define
// name=value, --define=name=value), name and value. risky is set when one
// may hold a password jvmup does not know: a word it cannot evaluate, one
// that reads a variable a line jvmup does not read may set, or a
// password-like value the launcher may read otherwise: one that is not
// plain (plainWord) where the mvn script's eval reads it again, or holds a
// file name pattern where the script splits it (#177).
func (e mavenEnv) rcOptions(s rcSet) (defs [][2]string, risky bool) {
	if s.batch {
		return e.rcBatchOptions(s)
	}
	// The values the variables have where the line runs, not at the end
	// of the files (#188).
	lookup := func(name string) string {
		if v, ok := s.at[name]; ok {
			if v.set {
				return v.value
			}
		} else if v, ok := e.rc.vars[name]; ok {
			return v
		}
		if e.base != nil {
			return e.base(name)
		}
		return e.getenv(name)
	}
	doubtful := func(name string) bool {
		if v, ok := s.at[name]; ok {
			return v.doubt
		}
		return e.rc.maybe[name] || e.rc.doubtful(name)
	}
	for _, m := range rcAssigned.FindAllStringSubmatchIndex(s.text, -1) {
		name, rest := s.text[m[2]:m[3]], s.text[m[1]:]
		value, n, ok := shellWord(rest, lookup)
		if !ok {
			risky = true
			continue
		}
		// In a loop or a function body the line may run after a later line
		// sets the variable again: its value there is not known, unless the
		// files never set it (#188).
		if slices.ContainsFunc(shellExpandedNames(rest[:n]), func(v string) bool {
			return !slices.Contains(launcherVariables, v) && (doubtful(v) || s.again && e.rc.setsVariable(v, s.at[v]))
		}) {
			risky = true
		}
		evals := name == "MAVEN_ARGS" && e.evals() || (name == "MAVEN_OPTS" || name == "MAVEN_DEBUG_OPTS") && e.evalsOpts()
		args := strings.Fields(value)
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
			k, v, _ := strings.Cut(def, "=")
			if !redact.SecretName(k) {
				continue
			}
			defs = append(defs, [2]string{k, v})
			if evals && !plainWord(v) || !evals && strings.ContainsAny(v, "*?[") {
				risky = true
			}
		}
	}
	return defs, risky
}

// batchAssigned finds where a batch line sets a launcher variable: set
// NAME=, set "NAME=, set /p NAME= and the like; the option, the quote and
// the name.
var batchAssigned = regexp.MustCompile(`(?i)(?:^|[\s&|(@])set\s+(/[a-z]\s*)?("?)(MAVEN_OPTS|MAVEN_ARGS|MAVEN_DEBUG_OPTS|MAVEN_CONFIG)=`)

// rcBatchOptions is rcOptions for a line of a Windows batch rc file: the
// value of each set of a launcher variable, up to the end of its command,
// with %NAME% expanded as cmd expands it there (s.at, else the
// environment), split as mvn.cmd's java command line splits it (#188).
// risky is set when a value may hold a password jvmup does not know: set
// /p or /a, a for variable (%%i), a parameter (%1), !NAME! or %NAME:...%,
// a variable a line jvmup does not read may set, or a password-like value
// with what the command line of mvn.cmd reads again (^, quotes, &).
func (e mavenEnv) rcBatchOptions(s rcSet) (defs [][2]string, risky bool) {
	get := func(name string) (string, bool) {
		name = strings.ToUpper(name)
		a, ok := s.at[name]
		switch {
		case ok && a.doubt && !slices.Contains(launcherVariables, name):
			// A launcher variable's own line gets its warning.
			return "", false
		case ok && a.set:
			return a.value, true
		case e.base != nil:
			return e.base(name), true
		}
		return e.getenv(name), true
	}
	for _, m := range batchAssigned.FindAllStringSubmatchIndex(s.text, -1) {
		if m[2] >= 0 {
			// set /p reads its input, set /a computes.
			risky = true
			continue
		}
		quoted := m[5] > m[4]
		value := batchCommandText(s.text[m[1]:], quoted)
		value, ok := batchExpandKnown(value, get)
		if !ok {
			risky = true
			continue
		}
		args, plain := windowsArgs(value)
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
			k, v, _ := strings.Cut(def, "=")
			if !redact.SecretName(k) {
				continue
			}
			defs = append(defs, [2]string{k, v})
			if !plain || !plainWord(v) || strings.Contains(v, "^") {
				risky = true
			}
		}
	}
	return defs, risky
}

// batchCommandText is the value of a set command whose text after NAME=
// is s, up to the end of its command (an & or | outside quotes, or a ) that
// closes a block): for set "NAME=value", quoted, up to its last quote.
func batchCommandText(s string, quoted bool) string {
	inQuote, last, depth := quoted, -1, 0
	end := len(s)
loop:
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			inQuote, last = !inQuote, i
		case c == '^' && !inQuote:
			i++
		case (c == '&' || c == '|') && !inQuote:
			end = i
			break loop
		case c == '(' && !inQuote:
			depth++
		case c == ')' && !inQuote:
			if depth == 0 {
				end = i
				break loop
			}
			depth--
		}
	}
	if quoted && last >= 0 && last < end {
		return s[:last]
	}
	return strings.TrimRight(s[:end], " \t")
}

// batchExpandKnown expands the %NAME% of a batch file's text s with get;
// ok is false for what jvmup cannot tell there: a for variable (%%i), a
// parameter (%1, %*), %NAME:...%, !NAME!, a lone %, or a variable get does
// not know. %% is %.
func batchExpandKnown(s string, get func(string) (string, bool)) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '!':
			return "", false
		case c != '%':
			b.WriteByte(c)
		case i+1 < len(s) && s[i+1] == '%':
			if i+2 < len(s) && (s[i+2] == '~' || s[i+2] >= 'a' && s[i+2] <= 'z' || s[i+2] >= 'A' && s[i+2] <= 'Z') {
				return "", false
			}
			b.WriteByte('%')
			i++
		default:
			end := strings.IndexByte(s[i+1:], '%')
			if end < 0 {
				return "", false
			}
			name := s[i+1 : i+1+end]
			if strings.ContainsAny(name, ":~ *") || name[0] >= '0' && name[0] <= '9' {
				return "", false
			}
			v, ok := get(name)
			if !ok {
				return "", false
			}
			b.WriteString(v)
			i += end + 1
		}
	}
	return b.String(), true
}

// windowsArgs splits s as a Windows program splits its command line: at
// spaces and tabs outside double quotes, which it removes. plain is false
// when s holds what mvn.cmd's command line reads in its own way: quotes,
// ^, &, |, <, > or parentheses.
func windowsArgs(s string) (args []string, plain bool) {
	plain = !strings.ContainsAny(s, "\"^&|<>()")
	var b strings.Builder
	inQuote, started := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			inQuote, started = !inQuote, true
		case (c == ' ' || c == '\t') && !inQuote:
			if started {
				args = append(args, b.String())
				b.Reset()
				started = false
			}
		default:
			b.WriteByte(c)
			started = true
		}
	}
	if started {
		args = append(args, b.String())
	}
	return args, plain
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
		for _, h := range [][]headerProperty{v.HTTPHeaders, v.WagonAll, v.WagonGet} {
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
	for _, p := range slices.Concat(s.proxies, s.jvmProxies, s.ivyProxies) {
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
		switch {
		case strings.HasPrefix(name, "JVMUP_REPO_") && strings.HasSuffix(name, "_PASSWORD"):
			// With its user, when JVMUP_REPO_<ID>_USERNAME gives one: the
			// Basic authentication of the pair.
			user := os.Getenv(strings.TrimSuffix(name, "PASSWORD") + "USERNAME")
			redact.Credentials(user, v)
		case strings.HasPrefix(name, "JVMUP_REPO_") && strings.HasSuffix(name, "_USERNAME"):
			// Alone, a token given as the user (#135).
			if _, ok := os.LookupEnv(strings.TrimSuffix(name, "USERNAME") + "PASSWORD"); !ok {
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

// projectSecrets takes the values of password-like -D options in the JVM
// and tool option files of the project in dir (.mvn/jvm.config,
// .mvn/maven.config, .jvmopts, .sbtopts, .mill-jvm-opts), as redact.Secret
// values.
func projectSecrets(dir string) {
	if dir == "" {
		return
	}
	for _, f := range []string{".mvn/jvm.config", ".mvn/maven.config", ".jvmopts", ".sbtopts", ".mill-jvm-opts", ".mill-opts"} {
		if data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f))); err == nil {
			redact.JVMOptions(string(data))
		}
	}
}

// registerHeldSecrets takes coursier's credentials and those a Bazel build
// reads from ~/.netrc, also when jvmup withholds them (readSettings): the
// build tool may still send them, and print them.
func (s *settings) registerHeldSecrets() {
	// Also the entries the tool does not send: sbt's coursier entries, and
	// an inline value its coursier ignores (#104).
	// A user without a password too (host user: inline, an empty
	// .password, scala-cli's "value:"): a token given as the user (#135).
	for _, c := range slices.Concat(s.coursier, s.netrcCoursier, s.sbtCoursier, s.ignoredCoursier) {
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
