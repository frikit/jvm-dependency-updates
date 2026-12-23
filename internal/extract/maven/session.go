package maven

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
)

// session is what Maven takes from outside the POM files when it builds a
// model, as far as jvmup can learn it without Maven: the user properties
// (-D in .mvn/maven.config and MAVEN_ARGS), the system properties of
// Maven's JVM (its Java and OS, .mvn/jvm.config, MAVEN_OPTS and the
// environment as env.*), the profiles named with -P or in settings.xml,
// the settings.xml profiles and the local repository. The POM reader
// (static.go) uses it to expand properties, evaluate profile activation
// and find parents and imported BOMs on disk.
type session struct {
	user, system properties
	// env holds the environment variables, for ${NAME}, which Maven
	// expands from the environment when nothing else defines it.
	env properties
	// active and inactive are the profile ids of -P (and the settings'
	// <activeProfiles>) and of -P !id or -P -id.
	active, inactive map[string]bool
	// settingsProfiles are the profiles of settings.xml, the user file's
	// first.
	settingsProfiles []settingsProfile
	// localRepo is the local repository: -Dmaven.repo.local, else
	// settings.xml's <localRepository>, else ~/.m2/repository.
	localRepo string
	// os holds os.name, os.version and os.arch of Maven's JVM, in lower
	// case, for OS activation. They are not system properties here: Java
	// gives them in their own case, which mvn -v does not show.
	os properties
	// pathSep is the path separator of Maven's JVM, for the OS families
	// dos and unix.
	pathSep string
	// unknown names the facts about Maven's JVM that jvmup could not
	// learn (java.version, os.name, os.version, os.arch): a profile whose
	// activation needs one is not evaluated.
	unknown map[string]bool
	// mavenVersion is the version of the Maven that runs the build, "" if
	// unknown.
	mavenVersion string
	// started is false when Maven could not be started at all.
	started bool
	// base is the folder whose .mvn the Maven that runs reads
	// (metadata.MavenBaseDir).
	base string
}

// settingsProfile is a profile of settings.xml: it can set properties and
// repositories, and is activated like a POM profile.
type settingsProfile struct {
	ID                 string       `xml:"id"`
	Activation         *activation  `xml:"activation"`
	Repositories       []repository `xml:"repositories>repository"`
	PluginRepositories []repository `xml:"pluginRepositories>pluginRepository"`
	Properties         struct {
		Entries []property `xml:",any"`
	} `xml:"properties"`
}

// sessionEnv is where newSession looks; tests replace it.
type sessionEnv struct {
	home          string
	environ       []string
	goos, goarch  string
	javaHome      string // JAVA_HOME, for its release file
	settingsFiles []string
	// base is the folder whose .mvn the Maven that runs reads
	// (metadata.MavenBaseDir), "" for the nearest at or above the root.
	base string
	// runtime is what mvn -v said; nil when it did not run.
	runtime *mavenRuntime
	// launcher is the Maven that runs (metadata.MavenLauncher): its rc
	// files set MAVEN_OPTS and MAVEN_ARGS.
	launcher metadata.MavenLauncher
}

// mavenRuntime is what mvn -v prints about Maven and its JVM.
type mavenRuntime struct {
	version, home             string
	javaVersion, javaHome     string
	javaVendor                string // as mvn -v prints it
	osName, osVersion, osArch string
}

var (
	versionLine = regexp.MustCompile(`(?m)^Apache Maven (\S+)`)
	homeLine    = regexp.MustCompile(`(?m)^Maven home: (.+?)\r?$`)
	javaLine    = regexp.MustCompile(`(?m)^Java version: ([^,\r\n]+), vendor: (.*), runtime: (.+?)\r?$`)
	// Maven before 3.5 prints the Java home on a line of its own.
	oldJavaLine  = regexp.MustCompile(`(?m)^Java version: ([^,\r\n]+), vendor: ([^\r\n]*?)\r?$`)
	javaHomeLine = regexp.MustCompile(`(?m)^Java home: (.+?)\r?$`)
	osLine       = regexp.MustCompile(`(?m)^OS name: "([^"]*)", version: "([^"]*)", arch: "([^"]*)"`)
)

// sgr matches the escape sequences that set text attributes: Maven 3.6.3
// prints its version line in bold even with -B and no terminal.
var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// parseRuntime reads the output of mvn -v.
func parseRuntime(out []byte) *mavenRuntime {
	out = sgr.ReplaceAll(out, nil)
	m := versionLine.FindSubmatch(out)
	if m == nil {
		return nil
	}
	rt := &mavenRuntime{version: string(m[1])}
	if m := homeLine.FindSubmatch(out); m != nil {
		rt.home = string(m[1])
	}
	if m := javaLine.FindSubmatch(out); m != nil {
		rt.javaVersion, rt.javaVendor, rt.javaHome = strings.TrimSpace(string(m[1])), string(m[2]), string(m[3])
	} else if m := oldJavaLine.FindSubmatch(out); m != nil {
		rt.javaVersion, rt.javaVendor = strings.TrimSpace(string(m[1])), string(m[2])
		if h := javaHomeLine.FindSubmatch(out); h != nil {
			rt.javaHome = string(h[1])
		}
	}
	if m := osLine.FindSubmatch(out); m != nil {
		rt.osName, rt.osVersion, rt.osArch = string(m[1]), string(m[2]), string(m[3])
	}
	return rt
}

// askRuntime runs mvn -v, which prints the versions of Maven and of the
// Java it runs on, and the OS as Maven sees it (lower case), without
// reading the POM. -q would shorten that, so it is taken out of MAVEN_ARGS
// and of MAVEN_CONFIG, which a JAR-based Maven wrapper passes to Maven.
func askRuntime(ctx context.Context, root, command string) *mavenRuntime {
	cmd := extract.Command(ctx, root, command, "-v", "-B")
	for _, name := range []string{"MAVEN_ARGS", "MAVEN_CONFIG"} {
		args, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		var kept []string
		for _, a := range strings.Fields(args) {
			if a != "-q" && a != "--quiet" {
				kept = append(kept, a)
			}
		}
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, name+"="+strings.Join(kept, " "))
	}
	var out extract.Tail
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := run(cmd); err != nil {
		return nil
	}
	return parseRuntime([]byte(out.String()))
}

// defaultSessionEnv is the environment of this process, with rt (what mvn -v
// said, nil if it did not run or failed) and the settings files Maven reads
// for root, as the rc files of the Maven that command starts leave them. mavenVersion is the version of the Maven that runs, "" if not
// known.
func defaultSessionEnv(root, mavenVersion string, rt *mavenRuntime, command string) sessionEnv {
	home, _ := os.UserHomeDir()
	launcher := metadata.MavenLauncher{Home: mavenHome(rt, root, command), Command: command}
	env := sessionEnv{
		home: home, environ: os.Environ(), goos: runtime.GOOS, goarch: runtime.GOARCH,
		javaHome: metadata.MavenGetenv(root, launcher, "JAVA_HOME"), runtime: rt, launcher: launcher,
	}
	// The Maven that runs decides how .mvn/maven.config is read.
	if rt != nil && rt.version != "" {
		mavenVersion = rt.version
	}
	files := findSettings(root, home, mavenVersion, rt, command)
	// The global settings are those of the Maven that ran mvn -v, which
	// --command may name, unless -gs names a file.
	if rt != nil && rt.home != "" && files.GlobalFrom == "" {
		files.Global = ""
		if conf := filepath.Join(rt.home, "conf", "settings.xml"); exists(conf) {
			files.Global = conf
		}
	}
	env.settingsFiles = []string{files.Global, files.User}
	env.base = metadata.MavenBaseDir(root, mavenVersion, launcher)
	if files.Unreadable != "" {
		// Maven stops on its .mvn/maven.config before it reads any
		// settings (#179).
		env.settingsFiles = nil
	}
	return env
}

// newSession gathers the session for the build in root. known is the
// version of the Maven that runs the build as far as jvmup knows it without
// mvn -v (the wrapper's, when mvnw runs), "" if not known.
func newSession(root, known string, env sessionEnv) *session {
	s := &session{user: properties{}, system: properties{}, env: properties{}, os: properties{}, active: map[string]bool{}, inactive: map[string]bool{},
		unknown: map[string]bool{}, pathSep: ":", started: env.runtime != nil, base: env.base}
	if env.goos == "windows" {
		s.pathSep = ";"
	}
	rt := env.runtime
	if rt == nil {
		rt = fallbackRuntime(env)
	}
	s.mavenVersion = first(rt.version, known)

	// System properties: the JVM's, then -D in jvm.config and MAVEN_OPTS,
	// and the environment as env.NAME (upper case on Windows, as Maven
	// adds it).
	for _, kv := range env.environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if env.goos == "windows" {
			k = strings.ToUpper(k)
		}
		s.env[k] = v
		s.system["env."+k] = v
	}
	lineSep, fileSep := "\n", "/"
	if env.goos == "windows" {
		lineSep, fileSep = "\r\n", `\`
	}
	for k, v := range map[string]string{
		"user.home": env.home, "user.dir": root, "file.separator": fileSep, "path.separator": s.pathSep, "line.separator": lineSep,
		"java.version": rt.javaVersion, "java.home": rt.javaHome, "maven.home": rt.home,
	} {
		if v != "" {
			s.system[k] = v
		}
	}
	for k, v := range map[string]string{"java.version": rt.javaVersion, "os.name": rt.osName, "os.version": rt.osVersion, "os.arch": rt.osArch} {
		if v == "" {
			s.unknown[k] = true
		} else if k != "java.version" {
			s.os[k] = strings.ToLower(v)
		}
	}
	// Maven 3.9 and later read maven.config one option per line and take
	// MAVEN_ARGS; earlier ones split it at white space and ignore MAVEN_ARGS.
	// The Java it runs on decides whether JDK_JAVA_OPTIONS counts.
	launcher := env.launcher
	if launcher.Java == "" {
		launcher.Java = rt.javaVersion
	}
	inv := metadata.ReadMavenInvocation(root, s.mavenVersion, launcher)
	for k, v := range inv.JVMProperties {
		s.system[k] = v
	}
	// User properties: -D in maven.config, then MAVEN_ARGS, which comes
	// after it on the command line and wins. Maven expands their values
	// with the system properties and the other -D values.
	defines, active, inactive := commandLine(append(append([]string{}, inv.Config...), inv.Args...))
	cli := properties{}
	for _, d := range defines {
		cli[d[0]] = d[1]
	}
	values := layer(s.system, cli)
	for k, v := range cli {
		s.user[k] = values.expandAll(v)
	}
	for k, v := range s.user {
		s.system[k] = v
	}
	if s.mavenVersion != "" {
		s.system["maven.version"] = s.mavenVersion
	}
	for _, id := range active {
		s.active[id] = true
	}
	for _, id := range inactive {
		s.inactive[id] = true
	}

	// settings.xml: the global file, then the user file, which wins.
	var localRepo string
	seen := map[string]bool{}
	var profiles [][]settingsProfile
	for _, file := range env.settingsFiles {
		data, err := os.ReadFile(file)
		if file == "" || err != nil {
			continue
		}
		var doc struct {
			LocalRepository string            `xml:"localRepository"`
			Profiles        []settingsProfile `xml:"profiles>profile"`
			ActiveProfiles  []string          `xml:"activeProfiles>activeProfile"`
		}
		if xml.Unmarshal(data, &doc) != nil {
			continue
		}
		expand := layer(s.system, s.user)
		if v := strings.TrimSpace(expand.expandAll(doc.LocalRepository)); v != "" {
			localRepo = v
		}
		for _, id := range doc.ActiveProfiles {
			if id = strings.TrimSpace(expand.expandAll(id)); id != "" {
				s.active[id] = true
			}
		}
		for i := range doc.Profiles {
			p := &doc.Profiles[i]
			p.ID = strings.TrimSpace(p.ID)
			for j, e := range p.Properties.Entries {
				p.Properties.Entries[j].Value = expand.expandAll(strings.TrimSpace(e.Value))
			}
			for _, list := range [][]repository{p.Repositories, p.PluginRepositories} {
				for j, r := range list {
					list[j] = repository{ID: expand.expandAll(strings.TrimSpace(r.ID)), URL: expand.expandAll(strings.TrimSpace(r.URL))}
				}
			}
		}
		profiles = append(profiles, doc.Profiles)
	}
	// The user file's profiles first; a global one with the same id is
	// replaced by it.
	for i := len(profiles) - 1; i >= 0; i-- {
		for _, p := range profiles[i] {
			if !seen[p.ID] {
				seen[p.ID] = true
				s.settingsProfiles = append(s.settingsProfiles, p)
			}
		}
	}
	if v, ok := s.user["maven.repo.local"]; ok {
		localRepo = v
	} else if v, ok := inv.JVMProperties["maven.repo.local"]; ok {
		localRepo = v
	}
	if localRepo == "" {
		localRepo = filepath.Join(first(s.system["user.home"], env.home), ".m2", "repository")
	}
	if !filepath.IsAbs(localRepo) {
		localRepo = filepath.Join(root, localRepo)
	}
	s.localRepo = localRepo
	return s
}

// fallbackRuntime is what jvmup knows about Maven's JVM when mvn -v did not
// run: the Java version in $JAVA_HOME/release, which Maven runs on when
// JAVA_HOME is set, and the OS name and architecture as Java reports them
// on macOS and Linux. The OS version stays unknown, and so does the name
// on other systems (Windows adds its release: "windows 11").
func fallbackRuntime(env sessionEnv) *mavenRuntime {
	rt := &mavenRuntime{}
	if env.javaHome != "" {
		if data, err := os.ReadFile(filepath.Join(env.javaHome, "release")); err == nil {
			sc := bufio.NewScanner(bytes.NewReader(data))
			for sc.Scan() {
				if v, ok := strings.CutPrefix(sc.Text(), "JAVA_VERSION="); ok {
					rt.javaVersion = strings.Trim(strings.TrimSpace(v), `"`)
					rt.javaHome = env.javaHome
				}
			}
		}
	}
	switch env.goos {
	case "darwin":
		rt.osName = "mac os x"
		rt.osArch = map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[env.goarch]
	case "linux":
		rt.osName = "linux"
		rt.osArch = map[string]string{"arm64": "aarch64", "amd64": "amd64"}[env.goarch]
	}
	return rt
}

// commandLine returns the -D definitions, in order, and the profiles
// activated and deactivated with -P in Maven's command-line arguments.
// -P takes a comma-separated list; !id and -id deactivate, +id and ?id
// activate.
func commandLine(args []string) (defines [][2]string, active, inactive []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		var def, prof string
		var isDef, isProf bool
		switch {
		case a == "-D" || a == "--define":
			if i+1 < len(args) {
				i++
				def, isDef = args[i], true
			}
		case strings.HasPrefix(a, "--define="):
			def, isDef = a[len("--define="):], true
		case strings.HasPrefix(a, "-D"):
			def, isDef = a[2:], true
		case a == "-P" || a == "--activate-profiles":
			if i+1 < len(args) {
				i++
				prof, isProf = args[i], true
			}
		case strings.HasPrefix(a, "--activate-profiles="):
			prof, isProf = a[len("--activate-profiles="):], true
		case strings.HasPrefix(a, "-P"):
			prof, isProf = a[2:], true
		}
		if isDef {
			k, v, hasValue := strings.Cut(def, "=")
			if k = strings.TrimSpace(k); k == "" {
				continue
			}
			if !hasValue {
				v = "true"
			}
			defines = append(defines, [2]string{k, v})
		}
		if isProf {
			for _, id := range strings.Split(prof, ",") {
				id = strings.TrimSpace(id)
				on := true
				if strings.HasPrefix(id, "-") || strings.HasPrefix(id, "!") {
					on, id = false, id[1:]
				} else {
					id = strings.TrimPrefix(id, "+")
				}
				id = strings.TrimPrefix(id, "?")
				switch {
				case id == "":
				case on:
					active = append(active, id)
				default:
					inactive = append(inactive, id)
				}
			}
		}
	}
	return defines, active, inactive
}

// layer returns one map with the values of maps, a later one winning.
func layer(maps ...properties) properties {
	out := properties{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}
