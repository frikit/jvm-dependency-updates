package metadata

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"os"
	osuser "os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// bazelSetup is how a Bazel build resolves its Maven artifacts: the
// rules_jvm_external version and resolver its exporter read, the Bazel
// version, and the environment rules_jvm_external sees.
type bazelSetup struct {
	// rje is the rules_jvm_external version, "" when not known (taken to be
	// the latest).
	rje string
	// resolver is coursier, maven or gradle; coursier when not known, and
	// resolverKnown false (a model written before it was recorded).
	resolver      string
	resolverKnown bool
	// major is Bazel's major version, 0 when not known (taken to be the
	// latest).
	major int
	// lookupEnv is the environment of the repository rule that runs
	// coursier, and of coursier: jvmup's own with the --repo_env (and,
	// before Bazel 9, --action_env) options of the .bazelrc files.
	lookupEnv func(string) (string, bool)
	// warnings are .bazelrc problems.
	warnings []string
	// coursier is the version of the coursier launcher COURSIER_URL and
	// COURSIER_SHA256 put in place of rules_jvm_external's own, "" when
	// they do not.
	coursier string
	// outputBase is Bazel's output base for the workspace
	// (bazelOutputBase), "" when not known.
	outputBase string
}

// coursierURLVersion finds a coursier version in the URL of a coursier
// launcher: .../download/v2.1.26/coursier.jar, .../2.1.25-M19/... or
// coursier-2.1.24.jar.
var coursierURLVersion = regexp.MustCompile(`(?:^|[/_-])v?(2\.\d+\.\d+(?:-M\d+|-RC\d+)?)(?:[/._-]|$)`)

// overrideCoursier reads the coursier launcher COURSIER_URL names, which
// rules_jvm_external downloads first, checked against COURSIER_SHA256
// from 6.10 (get_coursier_sha256; before, against its own launcher's
// checksum, so only a copy of that launcher can be used). From the
// sources of 6.7, 6.10 and 7.3; not run.
func (b *bazelSetup) overrideCoursier() {
	u, set := b.lookupEnv("COURSIER_URL")
	sum, summed := b.lookupEnv("COURSIER_SHA256")
	if !set || !summed || strings.TrimSpace(sum) == "" || b.before("6.10") {
		return
	}
	if m := coursierURLVersion.FindStringSubmatch(u); m != nil {
		b.coursier = m[1]
		return
	}
	b.warnings = append(b.warnings, "COURSIER_URL names no coursier version jvmup can read; its lookups retry as rules_jvm_external's own coursier does")
}

// newBazelSetup reads the Bazel version and the .bazelrc files of a build.
func newBazelSetup(opts Options, home string) *bazelSetup {
	b := &bazelSetup{rje: "", resolver: "coursier"}
	if opts.Build != nil {
		b.rje = strings.TrimSpace(opts.Build.RulesJVMExternal)
	}
	switch r := opts.BazelResolver; r {
	case "maven", "gradle", "coursier":
		b.resolver, b.resolverKnown = r, true
	}
	b.major = bazelMajor(bazelVersion(opts.ProjectDir, home, os.LookupEnv))
	var files []string
	if runtime.GOOS == "windows" {
		if pd := os.Getenv("ProgramData"); pd != "" {
			files = append(files, filepath.Join(pd, "bazel.bazelrc"))
		}
	} else {
		files = append(files, "/etc/bazel.bazelrc")
	}
	if opts.ProjectDir != "" {
		files = append(files, filepath.Join(opts.ProjectDir, ".bazelrc"))
	}
	if home != "" {
		files = append(files, filepath.Join(home, ".bazelrc"))
	}
	rc := readBazelrc(files, opts.ProjectDir)
	b.warnings = rc.warnings
	b.outputBase = bazelOutputBase(opts.ProjectDir, rc, os.Getenv, runtime.GOOS)
	env := rc.repoEnv(b.major, os.LookupEnv)
	if b.major > 0 && b.major < 8 {
		env = bazelLatin1Env(env)
	}
	b.lookupEnv = env
	b.overrideCoursier()
	return b
}

// before reports whether the build's rules_jvm_external is known to be
// older than v.
func (b *bazelSetup) before(v string) bool {
	return b.rje != "" && version.Compare(b.rje, v) < 0
}

// getenv is lookupEnv without the "is set".
func (b *bazelSetup) getenv(name string) string {
	v, _ := b.lookupEnv(name)
	return v
}

// coursierGetenv is the environment rules_jvm_external's coursier reads:
// COURSIER_OPTS only from rules_jvm_external 3.2.
func (b *bazelSetup) coursierGetenv(name string) string {
	if name == "COURSIER_OPTS" && b.before("3.2") {
		return ""
	}
	return b.getenv(name)
}

// bazelVersion is the Bazel version Bazelisk runs: USE_BAZEL_VERSION, else
// USE_BAZEL_VERSION in the workspace's or the home folder's .bazeliskrc,
// else the first line of .bazelversion; "" when none is set.
func bazelVersion(projectDir, home string, lookupEnv func(string) (string, bool)) string {
	if v, ok := lookupEnv("USE_BAZEL_VERSION"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	for _, dir := range []string{projectDir, home} {
		if dir == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, ".bazeliskrc"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "USE_BAZEL_VERSION="); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	if projectDir != "" {
		if data, err := os.ReadFile(filepath.Join(projectDir, ".bazelversion")); err == nil {
			first, _, _ := strings.Cut(string(data), "\n")
			return strings.TrimSpace(first)
		}
	}
	return ""
}

// bazelMajor is the major version of a Bazelisk version such as 7.4.1,
// 8.x or fork/7.1.0; 0 for latest, rolling and other names.
func bazelMajor(v string) int {
	if i := strings.LastIndex(v, "/"); i >= 0 {
		v = v[i+1:]
	}
	end := 0
	for end < len(v) && v[end] >= '0' && v[end] <= '9' {
		end++
	}
	n, err := strconv.Atoi(v[:end])
	if err != nil {
		return 0
	}
	return n
}

// bazelLatin1Env is the environment as Bazel before 8 passes it on: it
// reads each value's UTF-8 bytes as ISO-8859-1 characters and passes them
// on as UTF-8, so é (C3 A9) reaches coursier's JVM as Ã© (observed with
// Bazel 6.5.0 and 7.7.3 in the proxy credentials of http_proxy,
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and COURSIER_OPTS; Bazel 8.9.0 and
// 9.3.3 pass them unchanged).
func bazelLatin1Env(lookupEnv func(string) (string, bool)) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := lookupEnv(name)
		if !ok || isASCII(v) {
			return v, ok
		}
		var b strings.Builder
		for i := 0; i < len(v); i++ {
			b.WriteRune(rune(v[i]))
		}
		return b.String(), true
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// bazelrc holds the options of the .bazelrc lines, by command[:config].
type bazelrc struct {
	lines    []bazelrcLine
	warnings []string
}

type bazelrcLine struct {
	command, config string
	args            []string
	file            string
}

// maxBazelrcDepth limits nested imports.
const maxBazelrcDepth = 16

// readBazelrc reads the rc files Bazel reads, in its order: the system
// rc, the workspace's .bazelrc and ~/.bazelrc, each with the files it
// imports where the import stands. Lines for one platform
// (--enable_platform_specific_config) are not read. A missing try-import is skipped; a
// missing import, which stops Bazel, gives a warning.
func readBazelrc(files []string, workspace string) *bazelrc {
	rc := &bazelrc{}
	seen := map[string]bool{}
	var read func(file string, depth int, optional bool)
	read = func(file string, depth int, optional bool) {
		data, err := os.ReadFile(file)
		if err != nil {
			if !optional {
				rc.warnings = append(rc.warnings, fmt.Sprintf(".bazelrc: %s cannot be read; its options are not used", file))
			}
			return
		}
		if seen[file] || depth > maxBazelrcDepth {
			rc.warnings = append(rc.warnings, fmt.Sprintf(".bazelrc: %s imports itself; Bazel stops", file))
			return
		}
		seen[file] = true
		defer delete(seen, file)
		for _, words := range bazelrcWords(data) {
			if len(words) == 0 {
				continue
			}
			switch words[0] {
			case "import", "try-import":
				if len(words) != 2 {
					continue
				}
				// A relative path is relative to the folder Bazel runs
				// in, not to the importing file (checked with Bazel
				// 9.3.3); jvmup takes that to be the workspace.
				path := strings.ReplaceAll(words[1], "%workspace%", workspace)
				if !filepath.IsAbs(path) {
					path = filepath.Join(workspace, path)
				}
				read(filepath.Clean(path), depth+1, words[0] == "try-import")
				continue
			}
			command, config, _ := strings.Cut(words[0], ":")
			rc.lines = append(rc.lines, bazelrcLine{command: command, config: config, args: words[1:], file: file})
		}
	}
	for _, f := range files {
		read(filepath.Clean(f), 0, true)
	}
	return rc
}

// bazelrcWords splits an rc file into lines of words: a backslash at the
// end of a line continues it, quotes group words, and # outside quotes
// starts a comment (checked with Bazel 9.3.3).
func bazelrcWords(data []byte) [][]string {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\\\n", " ")
	var out [][]string
	sc := bufio.NewScanner(bytes.NewReader([]byte(text)))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var words []string
		var b strings.Builder
		in, quote := false, byte(0)
		line := sc.Text()
	scan:
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case quote != 0:
				if c == quote {
					quote = 0
				} else if c == '\\' && quote == '"' && i+1 < len(line) && strings.IndexByte(`"\$`, line[i+1]) >= 0 {
					i++
					b.WriteByte(line[i])
				} else {
					b.WriteByte(c)
				}
			case c == '\'' || c == '"':
				quote, in = c, true
			case c == '\\' && i+1 < len(line):
				i++
				b.WriteByte(line[i])
				in = true
			case c == '#':
				break scan
			case c == ' ' || c == '\t':
				if in {
					words = append(words, b.String())
					b.Reset()
					in = false
				}
			default:
				b.WriteByte(c)
				in = true
			}
		}
		if in {
			words = append(words, b.String())
		}
		out = append(out, words)
	}
	return out
}

// bazelBuildCommands are the commands whose rc options apply to a build
// (and to fetch, run and test, which inherit them), in Bazel's order: the
// always lines, then common, then build, each in file order (checked with
// Bazel 9.3.3).
var bazelBuildCommands = []string{"always", "common", "build"}

// args returns the options of the given config ("" for the plain lines)
// for a build, with --config expanded where it stands.
func (rc *bazelrc) args(config string, depth int) []string {
	var out []string
	for _, cmd := range bazelBuildCommands {
		for _, l := range rc.lines {
			if l.command != cmd || l.config != config {
				continue
			}
			for i := 0; i < len(l.args); i++ {
				a := l.args[i]
				name := ""
				if v, ok := strings.CutPrefix(a, "--config="); ok {
					name = v
				} else if a == "--config" && i+1 < len(l.args) {
					i++
					name = l.args[i]
				}
				if name == "" {
					out = append(out, a)
					continue
				}
				if depth >= maxBazelrcDepth {
					rc.warnings = append(rc.warnings, fmt.Sprintf(".bazelrc: --config=%s expands itself; Bazel stops", name))
					continue
				}
				out = append(out, rc.args(name, depth+1)...)
			}
		}
	}
	return out
}

// repoEnv returns the environment repository rules see in a build: the
// client's, then each --action_env=NAME=VALUE (before Bazel 9, unless
// --incompatible_repo_env_ignores_action_env; --action_env=NAME changes
// nothing), then each --repo_env: NAME=VALUE sets the variable, NAME takes
// the client's value if it has one, and =NAME removes it. --repo_env wins
// over --action_env whatever their order (checked with Bazel 7.7.3, 8.9.0
// and 9.3.3). Command-line options are not seen.
func (rc *bazelrc) repoEnv(major int, client func(string) (string, bool)) func(string) (string, bool) {
	args := rc.args("", 0)
	type entry struct{ name, value, form string }
	var repo, action []entry
	ignoreAction := major == 0 || major >= 9
	for i := 0; i < len(args); i++ {
		a := args[i]
		var list *[]entry
		var value string
		for flag, l := range map[string]*[]entry{"--repo_env": &repo, "--action_env": &action} {
			if v, ok := strings.CutPrefix(a, flag+"="); ok {
				list, value = l, v
			} else if a == flag && i+1 < len(args) {
				list, value = l, args[i+1]
				i++
			}
		}
		if list != nil {
			e := entry{form: "set"}
			switch {
			case strings.HasPrefix(value, "="):
				e.name, e.form = value[1:], "unset"
			case strings.Contains(value, "="):
				e.name, e.value, _ = strings.Cut(value, "=")
			default:
				e.name, e.form = value, "inherit"
			}
			if e.name != "" {
				*list = append(*list, e)
			}
			continue
		}
		const flag = "incompatible_repo_env_ignores_action_env"
		switch {
		case a == "--"+flag:
			ignoreAction = true
		case a == "--no"+flag:
			ignoreAction = false
		case strings.HasPrefix(a, "--"+flag+"="):
			v := strings.ToLower(strings.TrimPrefix(a, "--"+flag+"="))
			ignoreAction = v == "true" || v == "1" || v == "yes"
		}
	}
	if len(repo) == 0 && (len(action) == 0 || ignoreAction) {
		return client
	}
	set := map[string]*string{}
	put := func(name string, v *string) { set[name] = v }
	if !ignoreAction {
		for _, e := range action {
			if e.form == "set" {
				v := e.value
				put(e.name, &v)
			}
		}
	}
	for _, e := range repo {
		switch e.form {
		case "set":
			v := e.value
			put(e.name, &v)
		case "inherit":
			if v, ok := client(e.name); ok {
				put(e.name, &v)
			}
		case "unset":
			put(e.name, nil)
		}
	}
	return func(name string) (string, bool) {
		if v, ok := set[name]; ok {
			if v == nil {
				return "", false
			}
			return *v, true
		}
		return client(name)
	}
}

// rjeProxyProperties adds the JVM options rules_jvm_external makes of
// http_proxy, https_proxy and no_proxy for coursier, after COURSIER_OPTS,
// as the version in use does (its private/proxy.bzl, or coursier.bzl
// before 2.9, evaluated by Bazel 9.3.3 for 2.9, 3.1, 4.1, 4.2, 4.3, 5.0
// and 7.3). The lower-case variable wins, even when empty. It parses the
// URLs its own way:
//
//   - the user is the text before the first ":" of what comes before the
//     last "@", the password the rest (or the user again, without ":");
//   - the host is what follows the last "@" up to a ":" (a path stays when
//     there is no port), the port what follows that ":" in the part before
//     the first "/" (from 3.1; before, up to the next ":");
//   - before 4.1 a URL without "://" stops the rule, and before 2.9 one
//     without a port too; before 2.9 only the host and port are read;
//   - no_proxy's commas become "|", and ",." becomes "|*." (from 4.3 also
//     a leading "."); 4.2 to 4.5 put the list in quotes, which then belong
//     to its first and last entries;
//   - from 5.0 http(s).proxyProtocol is set to the scheme. Without it
//     coursier's defaults are the same (http for http., https for https.),
//     so the credentials go where they go in 5.0 (checked with 4.5).
//
// http_proxy serves http repositories only. err says why the rule stops.
func rjeProxyProperties(props map[string]jvmProperty, lookupEnv func(string) (string, bool), rje string) error {
	before := func(v string) bool { return rje != "" && version.Compare(rje, v) < 0 }
	get := func(name string) (string, string, bool) {
		if v, ok := lookupEnv(name); ok {
			return v, name, true
		}
		upper := strings.ToUpper(name)
		v, ok := lookupEnv(upper)
		return v, upper, ok
	}
	for _, scheme := range []string{"http", "https"} {
		v, name, _ := get(scheme + "_proxy")
		if v == "" {
			continue
		}
		source := name + ", through rules_jvm_external"
		set := func(key, value string) {
			if value != "" {
				props[scheme+"."+key] = jvmProperty{value, source}
			}
		}
		rest := v
		if _, after, ok := strings.Cut(v, "://"); ok {
			rest = after
		} else if before("4.1") {
			return fmt.Errorf("rules_jvm_external %s stops: %s has no scheme (://)", rje, name)
		}
		if before("2.9") {
			host, port, ok := strings.Cut(rest, ":")
			if !ok {
				return fmt.Errorf("rules_jvm_external %s stops: %s has no port", rje, name)
			}
			set("proxyHost", host)
			set("proxyPort", port)
			continue
		}
		if !before("5.0") {
			set("proxyProtocol", scheme)
		}
		if i := strings.LastIndex(rest, "@"); i >= 0 {
			user, password, ok := strings.Cut(rest[:i], ":")
			if !ok {
				password = user
			}
			set("proxyUser", user)
			set("proxyPassword", password)
		}
		netloc := rest[strings.LastIndex(rest, "@")+1:]
		host, _, _ := strings.Cut(netloc, ":")
		set("proxyHost", host)
		if !before("3.1") {
			netloc, _, _ = strings.Cut(rest, "/")
			netloc = netloc[strings.LastIndex(netloc, "@")+1:]
		}
		if _, after, ok := strings.Cut(netloc, ":"); ok {
			port, _, _ := strings.Cut(after, ":")
			set("proxyPort", port)
		}
	}
	v, name, ok := get("no_proxy")
	// Before 2.9 an empty no_proxy is passed on too.
	if v == "" && !(ok && before("2.9")) {
		return nil
	}
	if strings.HasPrefix(v, ".") && !before("4.3") {
		v = "*" + v
	}
	v = strings.ReplaceAll(strings.ReplaceAll(v, ",", "|"), "|.", "|*.")
	if !before("4.2") && before("5.0") {
		v = "'" + v + "'"
	}
	props["http.nonProxyHosts"] = jvmProperty{v, name + ", through rules_jvm_external"}
	return nil
}

// bazelProxies sets the proxies of a Bazel build's lookups, as its
// resolver finds them:
//
//   - coursier (the default): coursier.jar run with java -jar, with
//     JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, COURSIER_OPTS and the options
//     rules_jvm_external makes of the proxy variables
//     (rjeProxyProperties), all from the repository rule's environment
//     (newBazelSetup); then coursier's proxy setup, from
//     rules_jvm_external 5.0, whose coursier 2.1 has it. coursier 2.0
//     (before 5.0) reads no settings.xml proxy and no scala-cli
//     configuration, and still answers the proxy with -Dhttp.proxyUser,
//     on tunnels too (checked with 4.5);
//   - maven (6.1 and later): before 7.1 maven-resolver's Apache transport
//     uses no proxy at all; from 7.1 the JDK's HttpClient takes the
//     proxy from the Java properties of the pin's JVM (pinProperties) and
//     answers the proxy only from ~/.netrc, which jvmup does not;
//   - gradle (6.8 and later): Gradle, with the same Java properties and
//     Gradle's proxy rules.
//
// Neither the maven nor the gradle resolver reads the proxy variables
// (checked with 6.7 and 7.2 through a logging proxy).
func (s *settings) bazelProxies(opts Options, home string) error {
	b := s.bazel
	s.proxyEnv = false
	switch b.resolver {
	case "maven":
		if b.before("7.1") {
			s.proxyNotes = append(s.proxyNotes, "rules_jvm_external's maven resolver before 7.1 uses no proxy")
			return nil
		}
		// The JDK's HttpClient uses HTTP proxies only.
		for _, d := range jvmProxies(b.pinProperties(), "") {
			if d.scheme != "socket" && !d.socks() {
				s.proxies = append(s.proxies, d)
			}
		}
		return nil
	case "gradle":
		s.proxies, s.socksForProxy = jvmProxies(b.pinProperties(), "gradle"), true
		return nil
	}
	props := jvmProxyProperties("bazel", opts.ProjectDir, home, b.coursierGetenv)
	if err := rjeProxyProperties(props, b.lookupEnv, b.rje); err != nil {
		return err
	}
	if javaHome := b.coursierJavaHome(); javaHome != "" {
		addNetProperties(props, javaHome)
	}
	if b.before("5.0") {
		if coursierAuthenticator(props) {
			allowBasicTunnelling(props, "coursier")
		}
	} else {
		cli := scalaCliConfigFile(runtime.GOOS, home, coursierEnv("bazel", opts.ProjectDir, home, b.coursierGetenv))
		notes, err := coursierProxySetup(props, home, opts.ProjectDir, b.lookupEnv, cli)
		if err != nil {
			return fmt.Errorf("%s stops when it starts: %w", setupToolName("bazel"), err)
		}
		s.proxyNotes = append(s.proxyNotes, notes...)
	}
	s.proxies = jvmProxies(props, "bazel")
	return nil
}

// coursierJavaHome is the JDK whose java runs rules_jvm_external's
// coursier, when it is not Bazel's own (its _java_path): before 6.8, and
// from 6.8 with RJE_COURSIER_USE_JAVA_HOME set to anything, JAVA_HOME,
// else the java on PATH; from 6.8 otherwise Bazel's embedded JDK, whose
// net.properties is the JDK's default, as Bazel refuses an install base
// with a changed file ("corrupt installation"), so "" here. A java on PATH
// that is not a link into a JDK (as macOS's /usr/bin/java) gives "".
// rules_jvm_external finds the embedded java with the test command
// (_is_file: which("test"), then test -f; 6.8 to 7.3), so without a test
// on the repository rule's PATH, or without the embedded java in the
// output base (bazel_nojdk; hasEmbeddedJava), it takes JAVA_HOME or PATH
// too, as on
// Windows without one such as Git's (from the source; not run on
// Windows, and whether Git's test then finds java.exe as java is not
// checked).
func (b *bazelSetup) coursierJavaHome() string {
	if _, legacy := b.lookupEnv("RJE_COURSIER_USE_JAVA_HOME"); !legacy && !b.before("6.8") && b.hasTest() && b.hasEmbeddedJava() {
		return ""
	}
	if javaHome, ok := b.lookupEnv("JAVA_HOME"); ok {
		return javaHome
	}
	name := "java"
	if runtime.GOOS == "windows" {
		name = "java.exe"
	}
	for _, dir := range filepath.SplitList(b.getenv("PATH")) {
		if dir == "" {
			continue
		}
		java := filepath.Join(dir, name)
		if fi, err := os.Stat(java); err != nil || fi.IsDir() {
			continue
		}
		if real, err := filepath.EvalSymlinks(java); err == nil {
			java = real
		}
		return filepath.Dir(filepath.Dir(java))
	}
	return ""
}

// hasEmbeddedJava reports whether Bazel's embedded java is there, as
// rules_jvm_external looks for it (test -f ../bazel_tools/jdk/bin/java
// from its repository, in the output base's external folder; 6.8 to 7.3):
// a Bazel without one (bazel_nojdk) gives JAVA_HOME's java. When the
// output base holds no bazel_tools (Bazel has not run in the workspace,
// or it is not where bazelOutputBase finds it), Bazel's own release is
// taken, which embeds a JDK.
func (b *bazelSetup) hasEmbeddedJava() bool {
	if b.outputBase == "" {
		return true
	}
	tools := filepath.Join(b.outputBase, "external", "bazel_tools")
	if fi, err := os.Stat(tools); err != nil || !fi.IsDir() {
		return true
	}
	java := filepath.Join(tools, "jdk", "bin", "java")
	for _, f := range []string{java, java + ".exe"} {
		if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// bazelOutputBase is the output base Bazel 8.0.0 takes for the workspace
// (blaze.cc, startup_options.cc): the last startup --output_base of the
// rc files, else in the output user root (startup --output_user_root,
// else _bazel_$USER in the output root: $TEST_TMPDIR, else
// $XDG_CACHE_HOME/bazel or ~/.cache/bazel on Linux, /var/tmp on macOS)
// the MD5 of the workspace's path, in hex (GetHashedBaseDir). "" when not
// known, as on Windows without --output_base (Bazel hashes the working
// folder as Windows spells it there, which is not checked).
func bazelOutputBase(workspace string, rc *bazelrc, getenv func(string) string, goos string) string {
	if workspace == "" {
		return ""
	}
	abs := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(workspace, p)
		}
		return filepath.Clean(p)
	}
	var outputBase, userRoot string
	for _, l := range rc.lines {
		if l.command != "startup" || l.config != "" {
			continue
		}
		for i := 0; i < len(l.args); i++ {
			for _, name := range []string{"--output_base", "--output_user_root"} {
				v, ok := strings.CutPrefix(l.args[i], name+"=")
				if !ok && l.args[i] == name && i+1 < len(l.args) {
					v, ok = l.args[i+1], true
					i++
				}
				if !ok {
					continue
				}
				if name == "--output_base" {
					outputBase = abs(v)
				} else {
					userRoot = abs(v)
				}
				break
			}
		}
	}
	if outputBase != "" {
		return outputBase
	}
	if goos == "windows" {
		return ""
	}
	if userRoot == "" {
		user := getenv("USER")
		if user == "" {
			if u, err := osuser.Current(); err == nil {
				user = u.Username
			}
		}
		var root string
		switch {
		case getenv("TEST_TMPDIR") != "":
			root = getenv("TEST_TMPDIR")
		case goos == "darwin":
			root = "/var/tmp"
		default:
			root = getenv("XDG_CACHE_HOME")
			if root == "" && getenv("HOME") != "" {
				root = filepath.Join(getenv("HOME"), ".cache")
			}
			if root != "" {
				root = filepath.Join(root, "bazel")
			}
		}
		if user == "" || root == "" {
			return ""
		}
		userRoot = filepath.Join(root, "_bazel_"+user)
	}
	// Bazel runs in the workspace, whose path it takes from getcwd: links
	// resolved.
	ws := workspace
	if real, err := filepath.EvalSymlinks(workspace); err == nil {
		ws = real
	}
	sum := md5.Sum([]byte(ws))
	return filepath.Join(userRoot, hex.EncodeToString(sum[:]))
}

// hasTest reports whether the repository rule's PATH holds a test
// command, as repository_ctx.which finds it (bazelWhich).
func (b *bazelSetup) hasTest() bool {
	return bazelWhich(b.getenv("PATH"), "test", runtime.GOOS)
}

// bazelWhich reports whether repository_ctx.which finds program on path,
// as Bazel 8.0.0 does (StarlarkBaseExternalContext.which): in the
// absolute entries of PATH only, an executable file of that name, then of
// that name with the executable extension, ".exe" on Windows (a test.cmd
// or test.bat is not found).
func bazelWhich(path, program, goos string) bool {
	names := []string{program}
	if goos == "windows" {
		names = append(names, program+".exe")
	}
	for _, n := range names {
		for _, dir := range strings.Split(path, string(filepath.ListSeparator)) {
			if !filepath.IsAbs(dir) {
				continue
			}
			fi, err := os.Stat(filepath.Join(dir, n))
			if err == nil && fi.Mode().IsRegular() && (goos == "windows" || fi.Mode()&0o111 != 0) {
				return true
			}
		}
	}
	return false
}

// pinProperties are the Java properties of the JVM that
// bazel run @maven//:pin starts for the maven and gradle resolvers:
// JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS of the shell that runs it, then
// (from rules_jvm_external 6.8) the JDK_JAVA_OPTIONS of the repository
// rule, which it puts on the java command line. The pin script passes
// that value unquoted to --jvm_flags, so only its first word is a JVM
// option (a second one stops the pin). Checked with 7.2 through a logging
// proxy, for both resolvers.
func (b *bazelSetup) pinProperties() map[string]jvmProperty {
	props := map[string]jvmProperty{}
	for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		addJVMProperties(props, jvmArgs(os.Getenv(name)), name)
	}
	if !b.before("6.8") {
		if first := strings.Fields(b.getenv("JDK_JAVA_OPTIONS")); len(first) > 0 {
			addJVMProperties(props, first[:1], "JDK_JAVA_OPTIONS of the repository rule")
		}
	}
	return props
}
