package metadata

import (
	"bufio"
	"cmp"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	osuser "os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/netrc"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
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
	// major is Bazel's major version (bazelMajor): 0 for the latest, -1
	// when the selector does not tell; version is the selector.
	major   int
	version string
	// lookupEnv is the environment of the repository rule that runs
	// coursier, and of coursier: jvmup's own with the --repo_env (and,
	// before Bazel 9, --action_env) options of the .bazelrc files.
	lookupEnv func(string) (string, bool)
	// ownEnv is lookupEnv without what the project's rc files set to name a
	// scala-cli configuration (scalaCliConfig), nil when Bazel stops first.
	ownEnv func(string) (string, bool)
	// warnings are .bazelrc problems, and stop why Bazelisk or Bazel stops
	// at those files, or jvmup at the repository environment they give
	// ("" when none does): every lookup then fails. Bazel reads the lock
	// file after them, and then fetches: archiveNetrcStop, which reads
	// the .netrc of the downloads, comes last (#118).
	warnings []string
	stop     string
	// uncertain says why jvmup cannot tell the repository environment: it
	// then sends no ~/.netrc or coursier credentials (withheldFor).
	uncertain []string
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
	// A saved model (jvmup check --model) has no Build, only its own.
	b := &bazelSetup{rje: strings.TrimSpace(opts.RulesJVMExternal), resolver: "coursier"}
	if opts.Build != nil && strings.TrimSpace(opts.Build.RulesJVMExternal) != "" {
		b.rje = strings.TrimSpace(opts.Build.RulesJVMExternal)
	}
	switch r := opts.BazelResolver; r {
	case "maven", "gradle", "coursier":
		b.resolver, b.resolverKnown = r, true
	}
	version, versionStop, versionWarning := bazelVersion(opts.ProjectDir, home, os.LookupEnv)
	if versionStop != "" {
		// Bazelisk stops before Bazel reads anything, after its fallback
		// warning (#106).
		b.stop, b.lookupEnv = versionStop, os.LookupEnv
		if versionWarning != "" {
			b.warnings = []string{versionWarning}
		}
		return b
	}
	b.major = bazelMajor(version)
	b.version = version
	rc := loadBazelrc(opts.ProjectDir, home, version, os.LookupEnv)
	env := rc.repoEnv(b.major, os.LookupEnv)
	own := rc.withoutProjectConfig().repoEnv(b.major, os.LookupEnv)
	if b.major == -1 && rc.stop == "" {
		// Bazel before 8 reads non-ASCII values as ISO-8859-1.
		for _, name := range bazelEnvNames {
			if v, ok := env(name); ok && !isASCII(v) {
				rc.fail("jvmup stops: %s is not ASCII, which Bazel before 8 passes on differently, and the Bazel version %q is not known; "+
					"set an exact version in .bazelversion or USE_BAZEL_VERSION", name, redact.URL(version))
				break
			}
		}
	}
	// After the expansion, which adds its own.
	b.warnings, b.stop, b.uncertain = rc.warnings, rc.stop, rc.uncertain
	if versionWarning != "" {
		b.warnings = append([]string{versionWarning}, b.warnings...)
	}
	if b.major > 0 && b.major < 8 {
		env, own = bazelLatin1Env(env), bazelLatin1Env(own)
	}
	b.lookupEnv, b.ownEnv = env, own
	b.outputBase = bazelOutputBase(opts.ProjectDir, rc, os.Getenv, runtime.GOOS)
	b.overrideCoursier()
	return b
}

// archiveNetrcStop says why Bazel's own archive downloads stop, "" when
// they do not: http_archive (utils.bzl get_auth) reads the
// file $NETRC of the repository rule's environment names, else .netrc in
// its HOME (USERPROFILE on Windows), with parse_netrc, for every archive
// it fetches, rules_jvm_external's included, whatever the installs say
// (utils.bzl in 7.1.2, 7.7.1, 8.4.2 and 9.0.0; observed with 8.9.0: a
// "port" token failed every fetch, and with $NETRC naming a good file only
// the install that reads ~/.netrc failed). jvmup takes
// the build to fetch: every lookup fails with Bazel's reason.
//
// A $NETRC that is set is read as given, also when it is empty (get_auth
// tests "NETRC" in the environment): a file that does not exist stops
// every fetch, and an empty or relative path names a file in the folder of
// the repository being fetched, which does not exist yet, so it stops too
// (observed with Bazel 7.7.1 and 9.3.3: FileNotFoundException for the
// file, for external/<repository>, and for external/<repository>/<path>).
// A relative path that leaves that folder (../../.netrc) names a file of
// the output base (bazelOutputBase).
// A ~/.netrc that does not exist is no file (read_user_netrc).
func (b *bazelSetup) archiveNetrcStop() string {
	name := "$NETRC"
	var text string
	var err error
	if file, set := b.lookupEnv("NETRC"); set {
		switch {
		case file == "":
			return "Bazel stops: $NETRC is set but empty, so Bazel reads the folder of the repository it fetches as the file"
		case !filepath.IsAbs(file):
			// From the repository's folder, <output base>/external/<name>
			// (StarlarkBaseExternalContext's path): a path that stays in it
			// names nothing yet, one that leaves it a file of the output
			// base.
			const repo = "\x00repository"
			rel := filepath.Clean(filepath.Join("external", repo, file))
			if strings.HasPrefix(rel, filepath.Join("external", repo)) || strings.HasPrefix(rel, "..") {
				return "Bazel stops: $NETRC is a relative path, which Bazel reads from the folder of the repository it fetches, where there is no such file"
			}
			if b.outputBase == "" {
				return "jvmup stops: $NETRC is a relative path, which Bazel reads from the folder of the repository it fetches, and jvmup does not know Bazel's output base; set an absolute path"
			}
			file = filepath.Join(b.outputBase, rel)
		}
		var data []byte
		data, err = readfile.Read(file)
		text = string(data)
	} else {
		home := "HOME"
		if runtime.GOOS == "windows" {
			home = "USERPROFILE"
		}
		dir := b.getenv(home)
		if dir == "" {
			return ""
		}
		name = "~/.netrc"
		text, err = netrc.Read(netrc.Path(dir))
	}
	if err != nil {
		return fmt.Sprintf("Bazel stops: %s cannot be read", name)
	}
	if _, err := netrc.ParseStarlark(text); err != nil {
		return fmt.Sprintf("Bazel stops: %s has %v", name, err)
	}
	return ""
}

// bazelEnvNames are the variables of the repository rule that jvmup reads.
var bazelEnvNames = []string{"HOME", "USERPROFILE", "NETRC", "http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY",
	"COURSIER_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "COURSIER_MIRRORS",
	"COURSIER_EXTRA_MIRRORS", "COURSIER_MAVEN_SETTINGS", "CS_MAVEN_HOME", "MAVEN_HOME", "SCALA_CLI_CONFIG", "XDG_CONFIG_HOME",
	"XDG_DATA_HOME", "APPDATA", "LOCALAPPDATA"}

// accountHome is the user.home of a JVM started with this HOME: the JDK
// takes the account's home directory (getpwuid on Linux, the account's on
// macOS and Windows), and $HOME only without an account record or when
// the home is shorter than two characters (java_props_md.c). Observed with
// the maven resolver of rules_jvm_external 7.2 on Bazel 8.9.0, on macOS and
// Linux: with HOME changed, the pin read no ~/.netrc from it, unless
// -Duser.home named it. ok is false when jvmup cannot tell (userHome).
var accountHome = jvmUserHome

func jvmUserHome(home string) (string, bool) {
	if runtime.GOOS == "windows" {
		u, err := osuser.Current()
		return userHome(u, err, accountDatabase, home)
	}
	if !accountDatabase && runtime.GOOS == "linux" {
		// /etc/passwd gives the JVM's account only when NSS reads passwd
		// from files alone.
		data, err := os.ReadFile(nsswitchFile)
		if err != nil || !nsswitchFilesOnly(string(data)) {
			return "", false
		}
	}
	// Not user.Current, which falls back to $HOME without cgo.
	u, err := osuser.LookupId(strconv.Itoa(os.Getuid()))
	return userHome(u, err, accountDatabase, home)
}

var nsswitchFile = "/etc/nsswitch.conf"

// nsswitchFilesOnly reports whether nsswitch.conf takes passwd from files
// alone (nsswitch.conf(5); an [action] item names no source).
func nsswitchFilesOnly(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		name, sources, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) != "passwd" {
			continue
		}
		found := false
		for _, s := range strings.Fields(sources) {
			switch {
			case strings.HasPrefix(s, "[") || strings.HasSuffix(s, "]"):
			case s == "files":
				found = true
			default:
				return false
			}
		}
		return found
	}
	return false
}

// userHome is the JDK's user.home from the account lookup's result. With
// the system's user database (database: NSS through cgo, macOS's and
// Windows' own) a missing record means the JDK takes $HOME too. Without
// it, as in a Linux build without cgo, Go reads /etc/passwd only, and an
// account of another source (LDAP, SSSD) has a home jvmup cannot tell: ok
// is false.
func userHome(u *osuser.User, err error, database bool, home string) (dir string, ok bool) {
	switch {
	case err == nil && len(u.HomeDir) >= 2:
		return u.HomeDir, true
	case err == nil || database:
		return home, true
	}
	return "", false
}

// loadBazelrc reads the rc files Bazel reads for a workspace: the system's,
// the workspace's and the home folder's (bazelrcFiles), then from Bazel 9
// those BAZELRC names, separated by commas, a relative path from the
// workspace (option_processor.cc; checked with 9.3.3: an empty item is
// skipped, a file that cannot be read stops Bazel). With BAZELRC set and
// a Bazel version that does not tell, jvmup cannot tell the environment.
func loadBazelrc(dir, home, version string, lookupEnv func(string) (string, bool)) *bazelrc {
	files := bazelrcFiles(dir, home)
	var stop, uncertain string
	if env, _ := lookupEnv("BAZELRC"); env != "" {
		switch major := bazelMajor(version); {
		case major == -1:
			uncertain = fmt.Sprintf("BAZELRC is set, which Bazel reads from 9.0 only, and the Bazel version %q is not known", redact.URL(version))
		case major == 0 || major >= 9:
			for _, f := range strings.Split(env, ",") {
				if f == "" {
					continue
				}
				if !filepath.IsAbs(f) {
					f = filepath.Join(dir, f)
				}
				if !isFile(f) {
					stop = fmt.Sprintf("Bazel stops: Unable to read .bazelrc file '%s' (BAZELRC)", f)
					break
				}
				files = append(files, f)
			}
		}
	}
	rc := readBazelrc(files, dir, version)
	if stop != "" {
		// The client stops before it reads any file.
		rc.stop = stop
	}
	if uncertain != "" {
		rc.uncertain = append(rc.uncertain, uncertain)
	}
	return rc
}

// BazelrcSystemFiles are the system rc files Bazel reads first for every
// workspace (bazelrcSystemFiles). Tests replace it to leave the machine's
// own out.
var BazelrcSystemFiles = func() []string { return bazelrcSystemFiles(runtime.GOOS, os.Getenv) }

// bazelrcSystemFiles is Bazel's system rc file: /etc/bazel.bazelrc, and
// %ProgramData%\bazel.bazelrc on Windows (none when ProgramData is not
// set, as the unexpanded name names no file).
func bazelrcSystemFiles(goos string, getenv func(string) string) []string {
	if goos != "windows" {
		return []string{"/etc/bazel.bazelrc"}
	}
	if pd := getenv("ProgramData"); pd != "" {
		return []string{filepath.Join(pd, "bazel.bazelrc")}
	}
	return nil
}

// bazelrcFiles are the rc files Bazel reads for a workspace, in order.
func bazelrcFiles(dir, home string) []string {
	files := slices.Clone(BazelrcSystemFiles())
	if dir != "" {
		files = append(files, filepath.Join(dir, ".bazelrc"))
	}
	if home != "" {
		files = append(files, filepath.Join(home, ".bazelrc"))
	}
	return files
}

// BazelVersion is the Bazel version selector Bazelisk runs for the
// workspace dir, "" when none is set (the latest); stop is Bazelisk's
// error when it runs no Bazel (USE_BAZEL_FALLBACK_VERSION=error:...).
func BazelVersion(dir, home string) (version, stop string) {
	version, stop, _ = bazelVersion(dir, home, os.LookupEnv)
	return version, stop
}

// BazelOptions returns the options the .bazelrc files give a build of the
// workspace dir (its always, common and build lines, configs expanded), as
// the lookups read them. Command-line options are not seen.
//
// When Bazelisk runs no Bazel, the Bazel version is not known (#106):
// options are then those of a version jvmup cannot tell, latest those the
// latest Bazel reads (BAZELRC files too), and uncertain why the files may
// give still others, such as a conditional import ("" when they may not).
// latest is never nil after a Bazelisk stop, even when the files give no
// option before a conditional import, so a caller can tell the stop (#106).
func BazelOptions(dir, home string) (options, latest []string, uncertain string) {
	version, stop, _ := bazelVersion(dir, home, os.LookupEnv)
	if stop == "" {
		return loadBazelrc(dir, home, version, os.LookupEnv).args(), nil, ""
	}
	rc := loadBazelrc(dir, home, bazelUnknownVersion, os.LookupEnv)
	latestRc := loadBazelrc(dir, home, "", os.LookupEnv)
	uncertain = cmp.Or(rc.stop, latestRc.stop)
	for _, prefix := range []string{"jvmup stops: ", "Bazel stops: "} {
		uncertain = strings.TrimPrefix(uncertain, prefix)
	}
	latest = latestRc.args()
	if latest == nil {
		latest = []string{}
	}
	return rc.args(), latest, uncertain
}

// bazelUnknownVersion stands for a Bazel version jvmup cannot tell
// (bazelMajor -1).
const bazelUnknownVersion = "unknown"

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

// bazelVersion is the Bazel version Bazelisk runs for a build in
// projectDir, as Bazelisk 1.31.0's GetBazelVersion picks it (checked with
// that release): USE_BAZEL_VERSION, else the first line of the nearest
// .bazelversion, else USE_BAZEL_FALLBACK_VERSION. Each setting is the
// first non-empty value of the environment, the nearest .bazeliskrc and
// the home folder's .bazeliskrc. The version is "" when none is set (the
// latest); stop is Bazelisk's error when it runs no Bazel at all, also
// for a version it cannot parse (bazeliskParseStop), and warning the one
// Bazelisk logs for a warn: fallback, also before it stops at the
// fallback version (GetBazelVersion logs it before GetBazelInstallation
// parses the version, in Bazelisk 1.31.0's source; #106).
func bazelVersion(projectDir, home string, lookupEnv func(string) (string, bool)) (version, stop, warning string) {
	version, stop, warning = bazelVersionSelector(projectDir, home, lookupEnv)
	if stop == "" {
		if stop = bazeliskParseStop(version, runtime.GOOS, lookupEnv); stop != "" {
			return "", stop, warning
		}
	}
	return version, stop, warning
}

// bazeliskParseStop is Bazelisk 1.31.0's error for a version it cannot
// run, "" when it can (core.go GetBazelInstallation, checked in its
// source): a version that starts with ~ is a path in the home folder
// (go-homedir 1.1.0's Expand, which takes ~ alone or before / or \ only,
// and the home folder from HOME, else on Windows USERPROFILE or
// HOMEDRIVE and HOMEPATH); an absolute path is a local Bazel binary; any
// other version is [fork/]version, so more than one / stops it, a URL
// included (parseBazelForkAndVersion).
func bazeliskParseStop(v, goos string, lookupEnv func(string) (string, bool)) string {
	path := v
	if strings.HasPrefix(v, "~") {
		if len(v) > 1 && v[1] != '/' && v[1] != '\\' {
			return "Bazelisk stops: could not expand home directory in path: cannot expand user-specific home dir"
		}
		home, _ := lookupEnv("HOME")
		if home == "" && goos == "windows" {
			home, _ = lookupEnv("USERPROFILE")
			if home == "" {
				drive, _ := lookupEnv("HOMEDRIVE")
				p, _ := lookupEnv("HOMEPATH")
				if drive == "" || p == "" {
					return "Bazelisk stops: could not expand home directory in path: HOMEDRIVE, HOMEPATH, or USERPROFILE are blank"
				}
				home = drive + p
			}
		}
		if home == "" {
			// Outside Windows the account's home folder, an absolute path.
			return ""
		}
		path = filepath.Join(home, v[1:])
	}
	if filepath.IsAbs(path) || strings.Count(v, "/") <= 1 {
		return ""
	}
	return fmt.Sprintf("Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: "+
		"invalid version %q, could not parse version with more than one slash", redact.URL(v))
}

// bazelLocalBinary reports whether Bazelisk takes the version v as a path
// to a local Bazel binary, whose version it does not know ("unknown"): an
// absolute path, or one in the home folder (bazeliskParseStop).
func bazelLocalBinary(v string) bool {
	return strings.HasPrefix(v, "~") || filepath.IsAbs(v)
}

// bazelVersionSelector is bazelVersion before Bazelisk reads the version
// it picked.
func bazelVersionSelector(projectDir, home string, lookupEnv func(string) (string, bool)) (version, stop, warning string) {
	get, stop := bazeliskConfig(projectDir, home, lookupEnv)
	if stop != "" {
		return "", stop, ""
	}
	if v := get("USE_BAZEL_VERSION"); v != "" {
		return v, "", ""
	}
	if file := findUp(projectDir, ".bazelversion"); file != "" {
		first, err := firstLine(file)
		if err != nil {
			return "", fmt.Sprintf("Bazelisk stops: could not get Bazel version: %v", err), ""
		}
		if first != "" {
			return first, "", ""
		}
	}
	format := get("USE_BAZEL_FALLBACK_VERSION")
	if format == "" {
		return "", "", ""
	}
	// MODE:VERSION, where a value without ":" is silent:VALUE and an empty
	// version the latest.
	mode, v, ok := strings.Cut(format, ":")
	if !ok {
		mode, v = "silent", mode
	}
	v = cmp.Or(v, "latest")
	switch mode {
	case "silent":
		return v, "", ""
	case "warn":
		return v, "", fmt.Sprintf("Bazelisk: used fallback version %q (USE_BAZEL_FALLBACK_VERSION=warn:...)", redact.URL(v))
	case "error":
		return "", fmt.Sprintf("Bazelisk stops: could not get Bazel version: not allowed to use fallback version %q "+
			"(USE_BAZEL_FALLBACK_VERSION, with no USE_BAZEL_VERSION or .bazelversion)", redact.URL(v)), ""
	}
	return "", fmt.Sprintf("Bazelisk stops: could not get Bazel version: invalid fallback version format %q (effectively %q)",
		redact.URL(format), redact.URL(mode+":"+v)), ""
}

// firstLine is the first line of file as Bazelisk reads .bazelversion:
// one bufio.Scanner line, without its "\n" or a "\r" before it and not
// trimmed otherwise, an error past the scanner's 64 KiB.
func firstLine(file string) (string, error) {
	f, err := readfile.Open(file)
	if err != nil {
		return "", fmt.Errorf("could not read %s: %v", file, err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Scan()
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("could not read version from file %s: %v", file, err)
	}
	return scanner.Text(), nil
}

// bazeliskConfig is Bazelisk's layered configuration: a setting is the
// first non-empty value of the environment, the nearest .bazeliskrc in
// projectDir or a folder above it, and the home folder's .bazeliskrc.
// stop is Bazelisk's error for a .bazeliskrc it cannot read.
func bazeliskConfig(projectDir, home string, lookupEnv func(string) (string, bool)) (get func(string) string, stop string) {
	paths := []string{findUp(projectDir, ".bazeliskrc")}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".bazeliskrc"))
	}
	var files []map[string]string
	for _, file := range paths {
		if file == "" {
			continue
		}
		values, err := readBazeliskrc(file)
		if err != nil {
			return nil, fmt.Sprintf("Bazelisk stops: %v", err)
		}
		files = append(files, values)
	}
	return func(name string) string {
		if v, _ := lookupEnv(name); v != "" {
			return v
		}
		for _, values := range files {
			if v := values[name]; v != "" {
				return v
			}
		}
		return ""
	}, ""
}

// readBazeliskrc reads a .bazeliskrc as Bazelisk's config.parseFileConfig
// does: KEY=VALUE lines, both trimmed, the last line of a key winning
// (also when its value is empty); lines starting with # and lines without
// = are skipped. A missing file has no values.
func readBazeliskrc(file string) (map[string]string, error) {
	values := map[string]string{}
	data, err := readfile.Read(file)
	if errors.Is(err, fs.ErrNotExist) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			values[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return values, nil
}

// findUp is the nearest regular file (not a folder) named name in dir or
// a folder above it, as Bazelisk's ws.FindFile finds it from the
// workspace; "" when there is none.
func findUp(dir, name string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		file := filepath.Join(dir, name)
		if info, err := os.Stat(file); err == nil && !info.IsDir() {
			return file
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// bazelMajor is the major version of a Bazelisk version selector
// (README, "How does Bazelisk know which Bazel version to run"), with an
// optional fork/ prefix: an exact version (7.4.1, 8.0.0rc3,
// 5.0.0-pre.20210317.1) or a series (8.x, 8.*). It is 0 for the latest
// release or newer (none set, latest, last_rc, last_green, rolling), and
// -1 when the selector does not tell: a commit hash, latest-N, a name
// Bazelisk does not know, or a local Bazel binary (bazelLocalBinary),
// whatever its file name.
func bazelMajor(v string) int {
	if bazelLocalBinary(v) {
		return -1
	}
	if i := strings.LastIndex(v, "/"); i >= 0 {
		v = v[i+1:]
	}
	switch v {
	case "", "latest", "last_rc", "last_green", "last_downstream_green", "rolling":
		return 0
	}
	m := bazelSelector.FindStringSubmatch(v)
	if m == nil {
		return -1
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return -1
	}
	return n
}

// bazelSelector is a Bazelisk exact version or series; a commit hash is
// 40 hex digits, so never one.
var bazelSelector = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(?:[x*]|(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:rc[0-9]+|-pre\.[0-9.]+)?)$`)

// bazelLatin1Env is the environment as Bazel before 8 passes it on: it
// reads each value's UTF-8 bytes as ISO-8859-1 characters and passes them
// on as UTF-8, so é (C3 A9) reaches coursier's JVM as Ã© (observed with
// Bazel 6.5.0 and 7.7.3 in the proxy credentials of http_proxy,
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and COURSIER_OPTS; Bazel 8.9.0 and
// 9.3.3 pass them unchanged).
func bazelLatin1Env(lookupEnv func(string) (string, bool)) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := lookupEnv(name)
		if !ok {
			return v, ok
		}
		return latin1Chars(v), true
	}
}

// latin1Chars reads each byte of s as an ISO-8859-1 character, as Bazel
// before 8 reads text it passes on.
func latin1Chars(s string) string {
	if isASCII(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteRune(rune(s[i]))
	}
	return b.String()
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
	// version is the Bazel version selector the files are read for.
	version  string
	lines    []bazelrcLine
	warnings []string
	// stop is why Bazel stops at these files (or why jvmup cannot read
	// them), "" when it does not.
	stop string
	// uncertain says why jvmup cannot tell the repository environment
	// these files give (withheldFor).
	uncertain []string
	// platform is the config --enable_platform_specific_config expands:
	// linux, macos, windows, freebsd or openbsd.
	platform string
	// byConfig indexes the lines for a build by config ("" for none), in
	// expansion order: always, common, then build lines, each in file
	// order.
	byConfig map[string][]*bazelrcLine
}

type bazelrcLine struct {
	command, config string
	args            []string
	file            string
	// project is set for a line of the workspace's own files, and of those
	// they import.
	project bool
}

// maxBazelrcFiles and maxBazelrcBytes cap the rc files jvmup reads, imports
// included: Bazel imports a file each time a line names it.
const (
	maxBazelrcFiles = 1000
	maxBazelrcBytes = 64 << 20
)

// maxBazelrcArgs caps the options and config names the configs expand
// to: Bazel expands a config each time it is named, so configs that name
// the next one twice grow exponentially without a cycle.
const maxBazelrcArgs = 1 << 16

// bazelPlatform is the config name Bazel gives the OS for
// --enable_platform_specific_config (ConfigExpander).
func bazelPlatform(goos string) string {
	if goos == "darwin" {
		return "macos"
	}
	return goos
}

// fail records the first reason Bazel stops.
func (rc *bazelrc) fail(format string, args ...any) {
	if rc.stop == "" {
		rc.stop = fmt.Sprintf(format, args...)
	}
}

// readBazelrc reads the rc files Bazel reads, in its order: the system
// rc, the workspace's .bazelrc and ~/.bazelrc, each with the files it
// imports where the import stands, as Bazel's rc_file.cc does (Bazel 9,
// checked with 9.3.3):
// a missing try-import is skipped; a missing import, an import loop and an
// import line with the wrong number of words stop Bazel, and so the
// lookups. try-import-if-bazel-version CONDITION PATH (Bazel 9) imports
// PATH when version (the Bazel version, "" when not known: the latest)
// meets CONDITION (Bazel 8.7 and later); when jvmup does not know the exact
// version and PATH exists, it stops: the file may change what the lookups
// send and where.
func readBazelrc(files []string, workspace, version string) *bazelrc {
	rc := &bazelrc{platform: bazelPlatform(runtime.GOOS), version: version}
	var stack []string
	count, size := 0, 0
	var read func(file string, optional, project bool)
	read = func(file string, optional, project bool) {
		if rc.stop != "" {
			return
		}
		if slices.Contains(stack, file) {
			rc.fail("Bazel stops: import loop detected at %s", file)
			return
		}
		if count++; count > maxBazelrcFiles {
			rc.fail("jvmup stops: the .bazelrc files import more than %d files", maxBazelrcFiles)
			return
		}
		data, err := readFileLimit(file, maxBazelrcBytes-size)
		if errors.Is(err, errTooLarge) {
			rc.fail("jvmup stops: the .bazelrc files hold more than %d MiB", maxBazelrcBytes>>20)
			return
		}
		if err != nil {
			if !optional {
				rc.fail("Bazel stops: the .bazelrc import %s cannot be read", file)
			}
			return
		}
		size += len(data)
		project = project || inFolder(workspace, file)
		stack = append(stack, file)
		defer func() { stack = stack[:len(stack)-1] }()
		for _, words := range bazelrcWords(data) {
			if rc.stop != "" {
				return
			}
			command := words[0]
			// Bazel before 8.7.0 has no conditional import: the line is
			// one of an unknown command, which nothing reads (checked with
			// 7.0.2 and 7.1.2; rc_file.cc from 8.7.0).
			conditional := command == "try-import-if-bazel-version" && bazelHasConditionalImport(version)
			if command != "import" && command != "try-import" && !conditional {
				// A line without options records nothing: build:corp alone
				// does not define corp (rc_file.cc).
				if len(words) > 1 {
					cmd, config, _ := strings.Cut(command, ":")
					rc.lines = append(rc.lines, bazelrcLine{command: cmd, config: config, args: words[1:], file: file, project: project})
				}
				continue
			}
			want := 2
			if command == "try-import-if-bazel-version" {
				want = 3
			}
			if len(words) != want {
				rc.fail("Bazel stops: Invalid import declaration in config file '%s'", file)
				return
			}
			target := words[1]
			if command == "try-import-if-bazel-version" {
				target = words[2]
			}
			// A relative path is relative to the folder Bazel runs in, not
			// to the importing file (checked with Bazel 9.3.3); jvmup takes
			// that to be the workspace.
			path := strings.ReplaceAll(target, "%workspace%", workspace)
			if !filepath.IsAbs(path) {
				path = filepath.Join(workspace, path)
			}
			path = filepath.Clean(path)
			if command == "try-import-if-bazel-version" {
				match, err := bazelVersionMatches(version, words[1])
				if err != nil {
					rc.fail("Bazel stops: %v in config file '%s': condition %s", err, file, words[1])
					return
				}
				if !validSemver(version) {
					// The file may set HOME, a proxy or credentials for the
					// lookups: without the exact version jvmup cannot tell
					// whether Bazel reads it. A missing file changes nothing.
					if _, err := os.Stat(path); err == nil {
						rc.fail("jvmup stops: %s: try-import-if-bazel-version %s %s may apply, and the exact Bazel version is not known (%q); "+
							"set one in .bazelversion or USE_BAZEL_VERSION", file, words[1], target, redact.URL(version))
						return
					}
					continue
				}
				if !match {
					continue
				}
			}
			read(path, command != "import", project)
		}
	}
	for _, f := range files {
		read(filepath.Clean(f), true, false)
	}
	return rc
}

var errTooLarge = errors.New("too large")

// bazelHasConditionalImport reports whether Bazel version (as Bazelisk
// takes it) may read try-import-if-bazel-version, which rc_file.cc has
// from 8.7.0. Only an exact version before it, or a series before 8
// (7.7.3, the latest 7, ignores the line), is known not to.
func bazelHasConditionalImport(version string) bool {
	if bazelLocalBinary(version) {
		return true
	}
	if i := strings.LastIndex(version, "/"); i >= 0 {
		version = version[i+1:]
	}
	if a, ok := parseSemver(version); ok {
		b, _ := parseSemver("8.7.0")
		return a.compare(b) >= 0
	}
	major := bazelMajor(version)
	if major <= 0 {
		return true
	}
	if major < 8 {
		return false
	}
	if major > 8 || strings.HasSuffix(version, ".x") || strings.HasSuffix(version, ".*") {
		return true
	}
	// 8.y.zrcN: before 8.7.0 unless y is 7 or more.
	minor, _ := strconv.Atoi(strings.Split(version, ".")[1])
	return minor >= 7
}

// readFileLimit reads file, or fails with errTooLarge past limit bytes.
func readFileLimit(file string, limit int) ([]byte, error) {
	f, err := readfile.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.IsDir() {
		return nil, errors.New("a directory")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

// bazelVersionCondition is a try-import-if-bazel-version condition.
var bazelVersionCondition = regexp.MustCompile(`^(<=?|>=?|==|!=|~)(\S+)$`)

// bazelVersionMatches reports whether Bazel version meets condition, as
// rc_file.cc's BazelVersionMatchesCondition does; an error is Bazel's for
// a condition it cannot read. With version "" or not a semantic version
// it only checks the condition. Checked with Bazel 8.9.0 and 9.3.3.
func bazelVersionMatches(version, condition string) (bool, error) {
	m := bazelVersionCondition.FindStringSubmatch(condition)
	if m == nil {
		return false, errors.New("Invalid version condition")
	}
	op, want := m[1], m[2]
	if op == "~" {
		switch strings.Count(want, ".") {
		case 0:
			want += ".0.0"
		case 1:
			want += ".0"
		}
	}
	w, ok := parseSemver(want)
	if !ok {
		return false, errors.New("Invalid import declaration (not a semantic version)")
	}
	v, ok := parseSemver(version)
	if !ok {
		return false, nil
	}
	c := v.compare(w)
	switch op {
	case "<":
		return c < 0, nil
	case "<=":
		return c <= 0, nil
	case ">":
		return c > 0, nil
	case ">=":
		return c >= 0, nil
	case "==":
		return c == 0, nil
	case "!=":
		return c != 0, nil
	}
	// ~8 is 8.x; ~8.1 and ~8.1.4 stay below 8.2.
	next := semver{w.major + 1, 0, 0, ""}
	if strings.Count(m[2], ".") > 0 {
		next = semver{w.major, w.minor + 1, 0, ""}
	}
	return c >= 0 && v.compare(next) < 0, nil
}

// semver is a semantic version: MAJOR.MINOR.PATCH with an optional
// pre-release (build metadata dropped).
type semver struct {
	major, minor, patch int
	pre                 string
}

var semverPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

func validSemver(s string) bool { _, ok := parseSemver(s); return ok }

func parseSemver(s string) (semver, bool) {
	m := semverPattern.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	n := func(x string) int { v, _ := strconv.Atoi(x); return v }
	return semver{n(m[1]), n(m[2]), n(m[3]), m[4]}, true
}

// compare orders versions as semantic versioning does: a pre-release
// before its release, its dot-separated parts numerically when numeric.
func (a semver) compare(b semver) int {
	if c := cmp.Compare(a.major, b.major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.minor, b.minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.patch, b.patch); c != 0 {
		return c
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1
	case b.pre == "":
		return -1
	}
	ap, bp := strings.Split(a.pre, "."), strings.Split(b.pre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		an, aErr := strconv.Atoi(ap[i])
		bn, bErr := strconv.Atoi(bp[i])
		var c int
		switch {
		case aErr == nil && bErr == nil:
			c = cmp.Compare(an, bn)
		case aErr == nil:
			c = -1
		case bErr == nil:
			c = 1
		default:
			c = strings.Compare(ap[i], bp[i])
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

// bazelrcWords splits an rc file into the words of its lines, as Bazel's
// rc_file.cc and Tokenize do (Bazel 9): a backslash before a line end
// joins the lines, nothing in between; each line is trimmed; outside
// quotes a space, tab or \r separates words and # starts a comment;
// single and double quotes group a word; a backslash takes the next
// character as it is, in quotes too, and a backslash at the end is
// dropped. An empty word ("") is no word, and a line without words is
// left out.
func bazelrcWords(data []byte) [][]string {
	text := strings.ReplaceAll(string(data), "\\\r\n", "")
	text = strings.ReplaceAll(text, "\\\n", "")
	var out [][]string
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimFunc(line, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
		var words []string
		i := 0
		for i < len(line) {
			for i < len(line) && strings.IndexByte(" \n\t\r", line[i]) >= 0 {
				i++
			}
			if i == len(line) || line[i] == '#' {
				break
			}
			var b strings.Builder
			quote := byte(0)
			for i < len(line) && (quote != 0 || strings.IndexByte(" \n\t\r", line[i]) < 0) {
				c := line[i]
				switch {
				case c == '\\':
					i++
					if i < len(line) {
						b.WriteByte(line[i])
						i++
					}
				case quote != 0:
					if c == quote {
						quote = 0
					} else {
						b.WriteByte(c)
					}
					i++
				case c == '#':
					i = len(line)
				case c == '\'' || c == '"':
					quote = c
					i++
				default:
					b.WriteByte(c)
					i++
				}
			}
			if b.Len() > 0 {
				words = append(words, b.String())
			}
		}
		if len(words) > 0 {
			out = append(out, words)
		}
	}
	return out
}

// bazelBuildCommands are the commands whose rc options apply to a build
// (and to fetch, run and test, which inherit them), in Bazel's order: the
// always lines, then common, then build, each in file order (checked with
// Bazel 9.3.3).
var bazelBuildCommands = []string{"always", "common", "build"}

// bazelReadsAlways says whether the Bazel version selector v reads the
// always lines: from 6.3, while older releases skip them as lines of a
// command they do not know (BlazeOptionHandler, read at 6.2.0, 6.2.1 and
// 6.3.0; checked with Bazel 5.4.1, 6.0.0, 6.1.2 and 6.2.0, which run with
// an option they do not know in an always line, and 6.5.0 and 7.0.2,
// which stop at it; #171). A track is its newest release; a version
// jvmup cannot tell, and the latest, read them, Bazel 0.x does not.
func bazelReadsAlways(v string) bool {
	major := bazelMajor(v)
	// bazelMajor is 0 for the latest release too, and for a real 0.x.
	if major < 0 || major > 6 || major == 0 && !bazelSelector.MatchString(v[strings.LastIndex(v, "/")+1:]) {
		return true
	}
	if major < 6 {
		return false
	}
	_, rest, _ := strings.Cut(v[strings.LastIndex(v, "/")+1:], ".")
	minor, _, _ := strings.Cut(rest, ".")
	n, err := strconv.Atoi(minor)
	return err != nil || n >= 3
}

// args returns the options of the rc lines for a build, as Bazel's
// ConfigExpander has them (Bazel 7, 8 and 9; checked with 7.7.3, 8.9.0 and
// 9.3.3):
//
//   - --config=name expands the name's lines (common:name, then
//     build:name) where it stands, also inside another config, and as
//     often as it is named. A config that names itself through its
//     expansion, a name no line defines, and --config name as two words
//     inside a definition stop Bazel.
//   - --enable_platform_specific_config, when its last value is true,
//     expands the config of the OS (macos, linux, windows, ...) where that
//     last value stands, if some line defines it.
//
// The expansion is capped (maxBazelrcArgs): past it, jvmup stops rather
// than use part of the options.
func (rc *bazelrc) args() []string {
	rc.byConfig = map[string][]*bazelrcLine{}
	for _, cmd := range bazelBuildCommands {
		if cmd == "always" && !bazelReadsAlways(rc.version) {
			continue
		}
		for i := range rc.lines {
			if l := &rc.lines[i]; l.command == cmd {
				rc.byConfig[l.config] = append(rc.byConfig[l.config], l)
			}
		}
	}
	e := expansion{rc: rc, budget: maxBazelrcArgs, active: map[string]bool{}}
	if !e.expand("") {
		return nil
	}
	enabled, at := false, -1
	for i, a := range e.out {
		if v, ok := bazelBool(a, "enable_platform_specific_config"); ok {
			enabled, at = v, i
		}
	}
	if !enabled || !rc.defined(rc.platform) {
		return e.out
	}
	out := e.out
	e.out = nil
	e.stack = append(e.stack, rc.platform)
	e.active[rc.platform] = true
	if !e.expand(rc.platform) {
		return nil
	}
	return slices.Concat(out[:at+1], e.out, out[at+1:])
}

// BazelBool reads a boolean Bazel option --name, --noname or
// --name=value as Bazel's BooleanConverter does (Converters.java in 7.1.2:
// true, t, yes, y or 1, and false, f, no, n or 0, in any case); ok is false
// for other options, and for a value Bazel stops at.
func BazelBool(a, name string) (value, ok bool) { return bazelBool(a, name) }

func bazelBool(a, name string) (value, ok bool) {
	switch a {
	case "--" + name:
		return true, true
	case "--no" + name:
		return false, true
	}
	v, found := strings.CutPrefix(a, "--"+name+"=")
	if !found {
		return false, false
	}
	switch strings.ToLower(v) {
	case "true", "t", "yes", "y", "1":
		return true, true
	case "false", "f", "no", "n", "0":
		return false, true
	}
	return false, false
}

// defined reports whether some line for a build defines config.
func (rc *bazelrc) defined(config string) bool { return len(rc.byConfig[config]) > 0 }

// expansion is one run of args: the options so far, the work left, and
// the configs being expanded (stack, in order, and active).
type expansion struct {
	rc     *bazelrc
	out    []string
	budget int
	stack  []string
	active map[string]bool
}

// expand appends the options of config's lines ("" for the plain lines),
// expanding --config where it stands. It returns false when Bazel stops
// or the expansion is too large (rc.stop says why).
func (e *expansion) expand(config string) bool {
	rc := e.rc
	for _, l := range rc.byConfig[config] {
		for i := 0; i < len(l.args); i++ {
			if e.budget == 0 {
				rc.fail("jvmup stops: the .bazelrc configs expand to more than %d options and configs", maxBazelrcArgs)
				return false
			}
			// An option or a config named: either is work.
			e.budget--
			a := l.args[i]
			name, isConfig := strings.CutPrefix(a, "--config=")
			if a == "--config" {
				if config != "" || i+1 == len(l.args) {
					rc.fail("Bazel stops: in file %s, the definition of config %s expands to another config that either has no value or is not in the form --config=value", l.file, config)
					return false
				}
				i++
				name, isConfig = l.args[i], true
			}
			if !isConfig {
				e.out = append(e.out, a)
				continue
			}
			if e.active[name] {
				rc.fail("Bazel stops: Config expansion has a cycle: config value %s expands to itself, see inheritance chain [%s]", name, strings.Join(e.stack, ", "))
				return false
			}
			if !rc.defined(name) {
				rc.fail("Bazel stops: Config value '%s' is not defined in any .rc file", name)
				return false
			}
			e.stack = append(e.stack, name)
			e.active[name] = true
			ok := e.expand(name)
			e.stack = e.stack[:len(e.stack)-1]
			delete(e.active, name)
			if !ok {
				return false
			}
		}
	}
	return true
}

// repoEnv returns the environment repository rules see in a build: the
// client's, then each --action_env=NAME=VALUE (before Bazel 9, unless
// --incompatible_repo_env_ignores_action_env; --action_env=NAME changes
// nothing), then each --repo_env: NAME=VALUE sets the variable, NAME takes
// the client's value if it has one, and =NAME removes it. --repo_env wins
// over --action_env whatever their order (checked with Bazel 7.7.3, 8.9.0
// and 9.3.3). With --experimental_strict_repo_env (Bazel 8.6 and later) the
// client's environment is only PATH, and PATHEXT on Windows
// (CommandEnvironment ALWAYS_INHERITED_REPO_ENV; checked with Bazel 9.3.3:
// HOME, NETRC and COURSIER_OPTS are unset, in os.environ and in execute,
// unless --repo_env names them). Command-line options are not seen.
func (rc *bazelrc) repoEnv(major int, client func(string) (string, bool)) func(string) (string, bool) {
	args := rc.args()
	type entry struct{ name, value, form string }
	var repo, action []entry
	ignoreAction := major == 0 || major >= 9
	ignoreSet, strict := false, false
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
		if v, ok := bazelBool(a, flag); ok {
			ignoreAction, ignoreSet = v, true
		}
		if v, ok := bazelBool(a, "experimental_strict_repo_env"); ok {
			strict = v
		}
	}
	base := client
	if strict {
		base = func(name string) (string, bool) {
			if name == "PATH" || name == "PATHEXT" && runtime.GOOS == "windows" {
				return client(name)
			}
			return "", false
		}
	}
	if major == -1 && len(action) > 0 && !ignoreSet {
		// Bazel 9 ignores --action_env here, Bazel 8 and earlier do not.
		rc.fail("jvmup stops: --action_env sets the repository environment before Bazel 9 only, and the Bazel version %q is not known; "+
			"set an exact version in .bazelversion or USE_BAZEL_VERSION", redact.URL(rc.version))
		return base
	}
	if !ignoreAction {
		// --action_env==NAME: Bazel 9.3 removes NAME from the repository
		// environment; jvmup does not know what earlier versions do.
		for _, e := range action {
			if e.form == "unset" {
				rc.uncertain = append(rc.uncertain, fmt.Sprintf("--action_env==%s removes a variable from the repository environment, which jvmup does not model", e.name))
			}
		}
	}
	if len(repo) == 0 && (len(action) == 0 || ignoreAction) {
		return base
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
		return base(name)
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

// hideRJEProxyHost hides what rjeProxyProperties took from the user or
// password of a proxy variable. A password with a / may give the port its
// first characters, and before 2.9 the host is the user (#115). The host and
// port as written are those after the last @ (a # is kept: rules_jvm_external
// does not end them there, and #BEEF is a port). Another host is replaced by the
// variable's whole value, so that requests fail with a message that shows
// nothing of it (proxyDef.unusable). Another port that the JVM reads as a
// number (jvmInteger, also hexadecimal) is marked (cutProxyPort), as
// _JAVA_OPTIONS or coursier's settings.xml proxy may still give another host
// and leave the port as it is (#158); no other port is used or shown.
func hideRJEProxyHost(props map[string]jvmProperty, lookupEnv func(string) (string, bool)) {
	const suffix = ", through rules_jvm_external"
	for _, scheme := range []string{"http", "https"} {
		for _, key := range []string{scheme + ".proxyHost", scheme + ".proxyPort"} {
			p := props[key]
			name, ok := strings.CutSuffix(p.source, suffix)
			if !ok {
				continue
			}
			raw, _ := lookupEnv(name)
			at := strings.LastIndexByte(raw, '@')
			if at < 0 {
				continue
			}
			authority := raw[at+1:]
			if i := strings.IndexAny(authority, "/?"); i >= 0 {
				authority = authority[:i]
			}
			host, port, _ := strings.Cut(authority, ":")
			if key == scheme+".proxyHost" {
				if p.value != host {
					props[key] = jvmProperty{raw, p.source}
				}
			} else if _, number := jvmInteger(p.value); number && p.value != port {
				props[key] = jvmProperty{cutProxyPort, p.source}
			}
		}
	}
}

// bazelProxies sets the proxies of a Bazel build's lookups, as its
// resolver finds them:
//
//   - coursier (the default): coursier.jar run with java -jar, with
//     JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, COURSIER_OPTS, the options
//     rules_jvm_external makes of the proxy variables
//     (rjeProxyProperties) and _JAVA_OPTIONS, which the JVM reads last,
//     all from the repository rule's environment (newBazelSetup); then coursier's proxy setup, from
//     rules_jvm_external 5.0, whose coursier 2.1 has it. coursier 2.0
//     (before 5.0) reads no settings.xml proxy and no scala-cli
//     configuration, and still answers the proxy with -Dhttp.proxyUser,
//     on tunnels too (checked with 4.5);
//   - maven (6.1 and later): before 7.1 maven-resolver's Apache transport
//     uses no proxy at all; from 7.1 the JDK's HttpClient takes the
//     proxy from the Java properties of the pin's JVM (pinProperties) and
//     answers the proxy only from ~/.netrc;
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
		// The JDK's HttpClient uses HTTP proxies only. Its Authenticator
		// answers a 407 with the ~/.netrc entry of the proxy's host, which
		// the JDK sends unless jdk.http.auth.*.disabledSchemes refuses
		// Basic: for a tunnel (an https repository) by default (observed
		// with 7.2: ISO-8859-1 to an http repository's proxy, nothing on a
		// CONNECT).
		props := b.pinProperties()
		for _, d := range jvmProxies(props, "") {
			if d.scheme == "socket" || d.socks() {
				continue
			}
			if e, ok := s.netrcResolver[d.proxy.Hostname()]; ok {
				if name, off := basicDisabled(props, d.scheme); off {
					d.noAuth = "the JDK does not send its ~/.netrc credentials through a tunnel: " + name + " disables Basic authentication by default"
					if p, ok := props[name]; ok {
						d.noAuth = "its ~/.netrc credentials are not sent, as -D" + name + " (" + p.source + ") disables Basic authentication"
					}
				} else {
					d.proxy.User = url.UserPassword(s.netrcUser(e), e.Password)
				}
			}
			s.proxies = append(s.proxies, d)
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
	hideRJEProxyHost(props, b.lookupEnv)
	// The JVM reads _JAVA_OPTIONS after the command line, where those
	// options are (#158).
	if v := b.coursierGetenv("_JAVA_OPTIONS"); v != "" {
		addJVMProperties(props, jvmArgs(v), "_JAVA_OPTIONS")
	}
	if javaHome := b.coursierJavaHome(); javaHome != "" {
		addNetProperties(props, javaHome)
	}
	if b.before("5.0") {
		if coursierAuthenticator(props) {
			allowBasicTunnelling(props, "coursier")
		}
	} else {
		cli := s.scalaCliConfig("bazel", opts.ProjectDir, home, b.coursierGetenv)
		notes, err := coursierProxySetup(props, home, opts.ProjectDir, b.lookupEnv, cli)
		if err != nil {
			return fmt.Errorf("%s stops when it starts: %w", setupToolName("bazel"), err)
		}
		s.proxyNotes = append(s.proxyNotes, notes...)
	}
	s.proxies = jvmProxies(props, "bazel")
	s.authPref = jdkAuthPreference(props)
	return nil
}

// coursierJavaHome is the JDK whose java runs rules_jvm_external's
// coursier, when it is not Bazel's own (its _java_path): before 6.8, and
// from 6.8 with RJE_COURSIER_USE_JAVA_HOME set to anything, JAVA_HOME,
// else the java repository_ctx.which finds on PATH (an executable file in
// an absolute entry; bazelWhichPath); from 6.8 otherwise Bazel's embedded JDK, whose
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
	// repository_ctx.which("java"), as for test.
	java := bazelWhichPath(b.getenv("PATH"), "java", runtime.GOOS)
	if java == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(java); err == nil {
		java = real
	}
	return filepath.Dir(filepath.Dir(java))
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

// bazelWhich reports whether repository_ctx.which finds program on path
// (bazelWhichPath).
func bazelWhich(path, program, goos string) bool { return bazelWhichPath(path, program, goos) != "" }

// bazelWhichPath is the file repository_ctx.which finds for program on
// path, as Bazel 8.0.0 finds it (StarlarkBaseExternalContext.which): in
// the absolute entries of PATH only, a file of that name its owner may
// execute (the 0100 bit, as UnixFileSystem.isExecutable reads it), then
// of that name with the executable extension, ".exe" on Windows (a
// test.cmd or test.bat is not found); "" when there is none.
func bazelWhichPath(path, program, goos string) string {
	names := []string{program}
	if goos == "windows" {
		names = append(names, program+".exe")
	}
	for _, n := range names {
		for _, dir := range strings.Split(path, string(filepath.ListSeparator)) {
			if !filepath.IsAbs(dir) {
				continue
			}
			file := filepath.Join(dir, n)
			fi, err := os.Stat(file)
			// Bazel's UnixFileSystem.isExecutable: the owner's bit.
			if err == nil && fi.Mode().IsRegular() && (goos == "windows" || fi.Mode()&0o100 != 0) {
				return file
			}
		}
	}
	return ""
}

// pinProperties are the Java properties of the JVM that
// bazel run @maven//:pin starts for the maven and gradle resolvers, a
// later one winning:
//
//   - JAVA_TOOL_OPTIONS of the shell that runs it, which the JVM reads
//     first;
//   - JDK_JAVA_OPTIONS of that shell, which the java launcher puts before
//     the command line;
//   - JVM_FLAGS of that shell, which the java_binary launcher puts first
//     on the command line, split on white space with quotes kept as they
//     are (java_stub_template.txt of rules_java 8.14.0 and of Bazel
//     6.5.0, unquoted ${JVM_FLAGS}; Bazel 8.4.2's Windows launcher splits
//     it on spaces);
//   - from rules_jvm_external 6.8, the JDK_JAVA_OPTIONS of the
//     repository rule, which the pin script puts after them with
//     --jvm_flags. It passes that value unquoted, so only its first word
//     is a JVM option (a second one stops the pin). Checked with 7.2
//     through a logging proxy, for both resolvers;
//   - _JAVA_OPTIONS of the shell, which the JVM applies after the command
//     line.
//
// The order of the variables and the command line is the JVM's (checked
// with JDK 21 and 25), and Bazel's client passes _JAVA_OPTIONS on as it
// passes the other two (blaze.cc in 8.4.2) (#158); JVM_FLAGS and
// _JAVA_OPTIONS were read in the sources, not run in a pin (#178).
// JVM_FLAGS lands on the same command line as the repository rule's
// JDK_JAVA_OPTIONS, which reached the gradle resolver's Gradle too (it runs
// Gradle through the Tooling API, GradleProject of 7.3). The resolver
// target's own jvm_flags (none in rules_jvm_external 7.3) are not read.
func (b *bazelSetup) pinProperties() map[string]jvmProperty {
	props := map[string]jvmProperty{}
	for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		addJVMProperties(props, jvmArgs(os.Getenv(name)), name)
	}
	addJVMProperties(props, strings.Fields(os.Getenv("JVM_FLAGS")), "JVM_FLAGS")
	if !b.before("6.8") {
		if first := strings.Fields(b.getenv("JDK_JAVA_OPTIONS")); len(first) > 0 {
			addJVMProperties(props, first[:1], "JDK_JAVA_OPTIONS of the repository rule")
		}
	}
	addJVMProperties(props, jvmArgs(os.Getenv("_JAVA_OPTIONS")), "_JAVA_OPTIONS")
	return props
}

// readBazelNetrc reads ~/.netrc as the build's installs do (bazelNetrc):
//
//   - the coursier resolver, with use_credentials_from_home_netrc_file =
//     True (4.5 and later), reads .netrc in the HOME (on Windows
//     USERPROFILE) of the repository rule's environment, which .bazelrc can
//     change, with Bazel's parse_netrc, and passes each machine that has a
//     login and a password to coursier as --credentials "machine
//     login:password", after coursier's own credentials, over http too
//     (observed with 6.7). A token parse_netrc does not know stops the
//     rule: the lookups of those installs' repositories fail (netrcStop).
//     Bazel before 8 reads the file's bytes as ISO-8859-1 and writes them
//     to coursier as UTF-8, so é goes as Ã© (observed with 7.7.3; 8.9.0
//     sends é);
//   - the maven and gradle resolvers read .netrc in the user.home of the
//     pin's JVM with their NetrcParser; a file it cannot parse gives no
//     credentials at all. The maven resolver also answers its proxy from it
//     (bazelProxies).
//
// The default entry is not used: jvmup sends credentials only to a host
// named for them.
func (s *settings) readBazelNetrc(opts Options, home string) {
	b := s.bazel
	// Bazel's own downloads read it whatever jvmup sends.
	registerNetrcSecrets(netrc.Path(home))
	for _, name := range []string{"HOME", "USERPROFILE"} {
		if dir := b.getenv(name); dir != "" && dir != home {
			registerNetrcSecrets(netrc.Path(dir))
		}
	}
	if opts.Build != nil {
		s.bazelNetrc = opts.Build.BazelNetrc
	}
	var coursier, resolver bool
	if opts.Build != nil {
		coursier = len(opts.Build.BazelNetrcModules) > 0
		s.bazelNetrcModules = opts.Build.BazelNetrcModules
		for id, r := range opts.Build.BazelResolvers {
			if r == model.BazelMixedResolvers {
				if s.bazelMixed == nil {
					s.bazelMixed = map[string]bool{}
				}
				s.bazelMixed[id] = true
			}
		}
	}
	for _, mode := range s.bazelNetrc {
		coursier = coursier || mode == "coursier"
		resolver = resolver || mode == "resolver"
	}
	if coursier && !b.before("4.5") {
		s.netrcCoursier, s.netrcStop = b.coursierNetrc()
		// rules_jvm_external passes each entry to its coursier as
		// --credentials "machine login:password" (coursier.bzl in 6.7):
		// coursier before 2.1.27 reads no scheme or port there, and
		// compares the host as written, in the same case (toolCoursier;
		// from coursier's sources) (#104).
		v, _ := toolCoursier("bazel", b.coursier, b.rje, true, "")
		old := coursierBefore(v, "2.1.27")
		for i, cc := range s.netrcCoursier {
			if old && !coursierOldInlineHost.MatchString(cc.written) {
				s.netrcCoursier, s.netrcStop = nil, fmt.Sprintf("rules_jvm_external's coursier stops: it cannot read the ~/.netrc entry for machine %s as credentials", cc.written)
				break
			}
			// Sent over http too only by a coursier before 2.1.27, whose
			// https-only default is false.
			s.netrcCoursier[i].exact, s.netrcCoursier[i].hostOnly, s.netrcCoursier[i].httpsOnly = true, old, !old
		}
	}
	if resolver || b.resolver == "maven" {
		dir, known := accountHome(home)
		why := "the home directory of this account is not known: this jvmup reads /etc/passwd only, and nsswitch.conf may take accounts from elsewhere"
		if p, ok := b.pinProperties()["user.home"]; ok {
			// Netrc.java reads <user.home>/.netrc: an empty or relative
			// user.home is a path from the pin's working directory.
			dir, known = p.value, filepath.IsAbs(p.value)
			why = "the pin's -Duser.home is not an absolute path, so its ~/.netrc depends on the pin's working directory"
		}
		if !known {
			why += "; jvmup sends no ~/.netrc credentials for rules_jvm_external's maven and gradle resolvers, and a dependency not found there is unchecked"
			s.withheldResolver = why
			s.warnings = append(s.warnings, why)
			s.notes = append(s.notes, why)
			return
		}
		text, err := netrc.Read(netrc.Path(dir))
		if err != nil {
			s.notes = append(s.notes, "~/.netrc cannot be read")
			return
		}
		machines, _, err := netrc.ParseJava(text)
		if err != nil {
			s.notes = append(s.notes, fmt.Sprintf("~/.netrc cannot be parsed (%v), so rules_jvm_external's resolver reads no credentials from it", err))
			return
		}
		s.netrcResolver = machines
		s.netrcAccount = b.resolver == "maven" && !b.before("7.1")
	}
}

// coursierNetrc reads ~/.netrc as rules_jvm_external's coursier resolver
// does (get_home_netrc_contents in coursier.bzl): .netrc in HOME, on
// Windows USERPROFILE, of the repository rule's environment; nothing when
// that is empty or the file does not exist. stop says why the rule stops.
func (b *bazelSetup) coursierNetrc() (creds []coursierCredential, stop string) {
	name := "HOME"
	if runtime.GOOS == "windows" {
		name = "USERPROFILE"
	}
	dir := b.getenv(name)
	if dir == "" {
		return nil, ""
	}
	text, err := netrc.Read(netrc.Path(dir))
	if err != nil {
		return nil, "rules_jvm_external stops: ~/.netrc cannot be read"
	}
	if b.major > 0 && b.major < 8 {
		text = latin1Chars(text)
	} else if b.major == -1 && !isASCII(text) {
		return nil, fmt.Sprintf("jvmup stops: ~/.netrc is not ASCII, which Bazel before 8 reads differently, and the Bazel version %q is not known; "+
			"set an exact version in .bazelversion or USE_BAZEL_VERSION", redact.URL(b.version))
	}
	entries, err := netrc.ParseStarlark(text)
	if err != nil {
		return nil, fmt.Sprintf("rules_jvm_external stops: ~/.netrc has %v", err)
	}
	for _, e := range entries {
		if e.Machine == "" || !e.HasLogin || !e.HasPassword {
			continue
		}
		parsed, notes := parseCoursierInline(e.Machine + " " + e.Login + ":" + e.Password)
		if len(notes) > 0 || len(parsed) != 1 {
			return nil, fmt.Sprintf("rules_jvm_external's coursier stops: it cannot read the ~/.netrc entry for machine %s as credentials", e.Machine)
		}
		c := parsed[0]
		c.httpsOnly, c.source = false, "~/.netrc (use_credentials_from_home_netrc_file)"
		creds = append(creds, c)
	}
	return creds, ""
}

// netrcUser is the user the maven and gradle resolvers send for a
// ~/.netrc entry: its login, or from 7.1 the maven resolver's HttpDownloader
// its account when it has one.
func (s *settings) netrcUser(e netrc.Entry) string {
	if s.netrcAccount && e.Account != "" {
		return e.Account
	}
	return e.Login
}
