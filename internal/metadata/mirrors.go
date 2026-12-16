package metadata

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// coursierMirror is one mirror of coursier's mirror.properties (see
// coursier's paths/Mirror.java and params/{Maven,Tree}Mirror.scala).
type coursierMirror struct {
	name string
	from []string // without a trailing /; "*" (maven only) is every repository
	to   string   // without a trailing /
	tree bool     // tree: a prefix match that keeps the rest of the path
	file string   // for messages
}

// coursierTools are the build tools that resolve with coursier and so use
// its mirrors.
var coursierTools = map[string]bool{"sbt": true, "mill": true, "scala-cli": true, "bleep": true, "pants": true, "bazel": true}

// readCoursierMirrors reads coursier's mirror files, as CoursierEnv does:
// the file named by COURSIER_MIRRORS, else mirror.properties in each config
// directory (COURSIER_CONFIG_DIR, or the OS's), plus the file named by
// COURSIER_EXTRA_MIRRORS. Entries that cannot be used are skipped with a
// warning.
func readCoursierMirrors(goos, home string, getenv func(string) string) ([]coursierMirror, []string) {
	var files []string
	if f := getenv("COURSIER_MIRRORS"); f != "" {
		files = append(files, f)
	} else {
		for _, dir := range coursierConfigDirs(goos, home, getenv) {
			files = append(files, filepath.Join(dir, "mirror.properties"))
		}
	}
	if f := getenv("COURSIER_EXTRA_MIRRORS"); f != "" {
		files = append(files, f)
	}
	var mirrors []coursierMirror
	var warnings []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			warnings = append(warnings, "coursier mirror file "+f+" cannot be read")
			continue
		}
		// coursier loads it from an InputStream: ISO-8859-1.
		m, w := parseCoursierMirrors(javaprops.Latin1(data), f)
		mirrors = append(mirrors, m...)
		warnings = append(warnings, w...)
	}
	return mirrors, warnings
}

// coursierProperties maps the environment variables coursier reads to the
// Java properties that stand in for them when the variable is not set.
var coursierProperties = map[string]string{
	"COURSIER_MIRRORS":       "coursier.mirrors",
	"COURSIER_EXTRA_MIRRORS": "coursier.mirrors.extra",
	"COURSIER_CONFIG_DIR":    "coursier.config-dir",
	"SCALA_CLI_CONFIG":       "scala-cli.config",
}

// coursierEnv returns getenv, falling back to the Java properties coursier
// reads in the build tool's JVM: -D options in mill-jvm-opts
// (millJVMOptions), JDK_JAVA_OPTIONS and JAVA_OPTS for Mill; in .scala-jvmopts, the
// java.properties of its configuration, JAVA_OPTS and JDK_JAVA_OPTIONS, or
// before the sub-command, for scala-cli (which applies them to its own
// coursier);
// and for sbt only under lm-coursier's shaded names
// (-Dlmcoursier.internal.shaded.coursier.mirrors), as shading renamed
// them (checked with Mill 1.4.1, scala-cli 1.19.0 and sbt 1.9.9, 1.13.2
// and 2.1.2); for rules_jvm_external's coursier.jar, the -D options of
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and COURSIER_OPTS. Pants passes the
// properties of [coursier].jvm_options in getenv itself (toolEnv). Others
// read no properties here.
func coursierEnv(tool, projectDir, home string, getenv func(string) string) func(string) string {
	props := map[string]jvmProperty{}
	prefix := ""
	switch tool {
	case "mill":
		props = jvmProxyProperties(tool, projectDir, home, getenv)
	case "bazel":
		// rules_jvm_external's coursier.jar: JAVA_TOOL_OPTIONS,
		// JDK_JAVA_OPTIONS and COURSIER_OPTS.
		props = jvmProxyProperties(tool, projectDir, home, getenv)
	case "sbt":
		props = jvmProxyProperties(tool, projectDir, home, getenv)
		prefix = "lmcoursier.internal.shaded."
	case "scala-cli":
		props = jvmProxyProperties(tool, projectDir, home, getenv)
	}
	return func(name string) string {
		if v := getenv(name); v != "" {
			return v
		}
		if p, ok := coursierProperties[name]; ok && !(prefix != "" && name == "SCALA_CLI_CONFIG") {
			return props[prefix+p].value
		}
		return ""
	}
}

// scalaCliConfigFile is the scala-cli configuration coursier reads mirrors
// from (CoursierPaths.scalaConfigFile): SCALA_CLI_CONFIG, else
// secrets/config.json in scala-cli's data directory.
func scalaCliConfigFile(goos, home string, getenv func(string) string) string {
	if f := getenv("SCALA_CLI_CONFIG"); f != "" {
		return f
	}
	var dir string
	switch goos {
	case "darwin":
		dir = filepath.Join(home, "Library", "Application Support", "ScalaCli")
	case "windows":
		local := getenv("LOCALAPPDATA")
		if local == "" {
			return ""
		}
		dir = filepath.Join(local, "ScalaCli", "data")
	default:
		base := getenv("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(home, ".local", "share")
		}
		dir = filepath.Join(base, "scalacli")
	}
	return filepath.Join(dir, "secrets", "config.json")
}

// scalaCliJavaProperties returns the java.properties of scala-cli's
// configuration as -D options, which scala-cli sets on itself: entries
// key=value (scala-cli config java.properties).
func scalaCliJavaProperties(file string) ([]string, string) {
	data, err := os.ReadFile(file)
	if file == "" || err != nil {
		return nil, ""
	}
	var doc struct {
		Java struct {
			Properties []string `json:"properties"`
		} `json:"java"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil, ""
	}
	var args []string
	for _, p := range doc.Java.Properties {
		if k, _, ok := strings.Cut(p, "="); ok && k != "" {
			args = append(args, "-D"+p)
		}
	}
	return args, "java.properties in " + file
}

// readScalaCliMirrors reads repositories.mirrors of scala-cli's
// configuration ("scala-cli --power config repositories.mirrors"), which
// coursier applies after its mirror files for every tool that resolves
// with it. Each entry is <to>=<from>;<from>..., a maven mirror unless it
// starts with tree:.
func readScalaCliMirrors(file string) ([]coursierMirror, []string) {
	if file == "" {
		return nil, nil
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []string{"scala-cli configuration " + file + " cannot be read"}
	}
	var doc struct {
		Repositories struct {
			Mirrors []string `json:"mirrors"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, []string{"scala-cli configuration " + file + " is not valid JSON; its repositories.mirrors are not used"}
	}
	var out []coursierMirror
	var warnings []string
	for i, entry := range doc.Repositories.Mirrors {
		name := fmt.Sprintf("repositories.mirrors entry %d", i+1)
		m := coursierMirror{name: name, file: file}
		rest := entry
		if r, ok := strings.CutPrefix(rest, "tree:"); ok {
			rest, m.tree = r, true
		} else {
			rest = strings.TrimPrefix(rest, "maven:")
		}
		to, from, ok := strings.Cut(rest, "=")
		m.to = strings.TrimSuffix(strings.TrimSpace(to), "/")
		for _, f := range strings.Split(from, ";") {
			if f = strings.TrimSuffix(strings.TrimSpace(f), "/"); f != "" {
				m.from = append(m.from, f)
			}
		}
		u, err := url.Parse(m.to)
		if !ok || len(m.from) == 0 || err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			warnings = append(warnings, "coursier mirror "+name+" in "+file+" not used: it needs the form <to>=<from>, with an http(s) <to> without credentials")
			continue
		}
		out = append(out, m)
	}
	return out, warnings
}

// parseCoursierMirrors reads <name>.from (URLs separated by ;), <name>.to and
// <name>.type (tree, the default, or maven). coursier reads the names in
// hash order; jvmup sorts them, so overlapping mirrors may pick another
// mirror than coursier does.
func parseCoursierMirrors(text, file string) ([]coursierMirror, []string) {
	props := parseProperties(text)
	var names []string
	for k := range props {
		if name, ok := strings.CutSuffix(k, ".to"); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out []coursierMirror
	var warnings []string
	for _, name := range names {
		m := coursierMirror{name: name, to: strings.TrimSuffix(strings.TrimSpace(props[name+".to"]), "/"), file: file}
		for _, f := range strings.Split(props[name+".from"], ";") {
			if f = strings.TrimSuffix(strings.TrimSpace(f), "/"); f != "" {
				m.from = append(m.from, f)
			}
		}
		switch t := strings.TrimSpace(props[name+".type"]); t {
		case "", "tree":
			m.tree = true
		case "maven":
		default:
			warnings = append(warnings, "coursier mirror "+name+" in "+file+" not used: unknown type "+t)
			continue
		}
		u, err := url.Parse(m.to)
		if len(m.from) == 0 || err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			warnings = append(warnings, "coursier mirror "+name+" in "+file+" not used: it needs a .from and an http(s) .to without credentials")
			continue
		}
		out = append(out, m)
	}
	return out, warnings
}

// replace returns the repository the mirror serves r from, if it mirrors r.
// A maven mirror replaces a Maven repository whose root is one of from (or
// any, for *); a tree mirror replaces a root equal to or under one of from,
// keeping the rest of its path, for Ivy repositories too. The mirror is
// named by its host, like other repositories the build does not name.
//
// written is r's URL as the build wrote it, when its query held credential
// parameters that the model's URL lost (extract.MoveUserinfo), or "": then
// coursier compares that URL, so only a from that is exactly it matches,
// not the bare URL; the mirror gets none of its query.
func (m coursierMirror) replace(r model.Repository, written string) (model.Repository, bool) {
	root := strings.TrimSuffix(r.URL, "/")
	exact := func(f string) bool {
		if written != "" {
			return strings.TrimSuffix(written, "/") == f
		}
		return root == f
	}
	for _, f := range m.from {
		var to string
		switch {
		case m.tree && exact(f):
			to = m.to
		case m.tree && strings.HasPrefix(root, f+"/"):
			to = m.to + root[len(f):]
		case !m.tree && !r.Ivy() && (f == "*" || exact(f)):
			to = m.to
		default:
			continue
		}
		u, _ := url.Parse(m.to)
		host, port := u.Hostname(), u.Port()
		id := host
		if port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
			id = net.JoinHostPort(host, port)
		}
		return model.Repository{ID: id, URL: to, Layout: r.Layout, Content: r.Content}, true
	}
	return r, false
}

// mirrorMode is how a build tool applies the <mirrors> of Maven's
// settings.xml.
type mirrorMode int

const (
	// mavenMirrors match mirrorOf against repository IDs, as Maven Resolver
	// does (Maven, the Clojure CLI, JBang, the resolver Ant tasks).
	mavenMirrors mirrorMode = iota
	// noMirrors: the tool does not read settings.xml mirrors.
	noMirrors
	// coursierMirrors match mirrorOf against the repository's root URL or
	// "central", as coursier 2.1.25 and later do (MavenSettingsMirror).
	coursierMirrors
)

// noMirrorTools do not apply settings.xml mirrors (checked with Gradle
// 9.9 and 8.14 and Mill 1.4.1, whose coursier leaves them out; the others
// from their sources: Pants and rules_jvm_external ship coursier 2.1.24,
// which predates them).
var noMirrorTools = map[string]string{
	"gradle": "Gradle", "mill": "Mill", "pants": "Pants", "bazel": "Bazel",
	"leiningen": "Leiningen", "amper": "Amper", "jeka": "JeKa", "bld": "bld",
	"buck2": "Buck2", "please": "Please",
}

// settingsMirrorMode returns how the build tool applies settings.xml
// mirrors. scala-cli 1.19 (coursier 2.1.26) and bleep use coursier's;
// sbt does from 1.13.2 (lm-coursier with coursier 2.1.27), not before,
// and sbt 2 only when COURSIER_MAVEN_SETTINGS is set (sbt/sbt#9821). The
// Ant and script readers keep Maven's rule: the resolver Ant tasks and
// JBang apply them, Ivy and Grape do not.
func settingsMirrorMode(tool, toolVersion string, getenv func(string) string) mirrorMode {
	if _, ok := noMirrorTools[tool]; ok {
		return noMirrors
	}
	switch tool {
	case "scala-cli", "bleep":
		return coursierMirrors
	case "sbt":
		switch {
		case strings.HasPrefix(toolVersion, "1.") && version.Compare(toolVersion, "1.13.2") >= 0:
			return coursierMirrors
		case strings.HasPrefix(toolVersion, "2.") && strings.TrimSpace(getenv("COURSIER_MAVEN_SETTINGS")) != "":
			return coursierMirrors
		}
		return noMirrors
	}
	return mavenMirrors
}

var toolNames = map[string]string{"maven": "Maven", "clojure": "the Clojure CLI", "ant": "Ant", "scripts": "the script runner"}

// toolName names a build tool in messages.
func toolName(tool string) string {
	if n, ok := noMirrorTools[tool]; ok {
		return n
	}
	if n, ok := toolNames[tool]; ok {
		return n
	}
	return tool
}

// coursierSettingsFile returns the settings.xml whose mirrors coursier
// reads, as CoursierEnv.defaultMavenSettingsFile does: the file
// COURSIER_MAVEN_SETTINGS names ("" when it disables them with false, off
// or 0), else settings.xml in CS_MAVEN_HOME, MAVEN_HOME or ~/.m2, the
// first that exists. coursier reads that one file only.
func coursierSettingsFile(home string, getenv func(string) string) string {
	if v := strings.TrimSpace(getenv("COURSIER_MAVEN_SETTINGS")); v != "" {
		switch strings.ToLower(v) {
		case "false", "off", "0":
			return ""
		case "true", "on", "1":
		default:
			return v
		}
	}
	user := filepath.Join(home, ".m2", "settings.xml")
	for _, dir := range []string{getenv("CS_MAVEN_HOME"), getenv("MAVEN_HOME")} {
		if dir = strings.TrimSpace(dir); dir != "" && isFile(filepath.Join(dir, "settings.xml")) {
			return filepath.Join(dir, "settings.xml")
		}
	}
	return user
}

// coursierWellKnown are the repositories coursier gives a Maven ID.
var coursierWellKnown = map[string]string{
	"https://repo1.maven.org/maven2":       "central",
	"http://repo1.maven.org/maven2":        "central",
	"https://repo.maven.apache.org/maven2": "central",
	"http://repo.maven.apache.org/maven2":  "central",
}

// coursierMirrorOf reports whether a settings.xml mirrorOf matches the
// repository at root, as coursier's MavenSettingsMirror does: the
// repository is known by its root URL (without a trailing /) and, for
// Maven Central, by "central". As in Maven, an exact entry or a negation
// decides, while * and external:* (not file: or localhost) and
// external:http:* match unless a later negation says otherwise.
func coursierMirrorOf(mirrorOf, root string) bool {
	root = strings.TrimSuffix(root, "/")
	ids := map[string]bool{root: true}
	if id, ok := coursierWellKnown[root]; ok {
		ids[id] = true
	}
	normalize := func(p string) string {
		p = strings.TrimSpace(p)
		if len(p) > 1 && p[0] == '!' {
			return "!" + strings.TrimSuffix(p[1:], "/")
		}
		return strings.TrimSuffix(p, "/")
	}
	if all := normalize(mirrorOf); all == "*" || ids[all] {
		return true
	}
	u, err := url.Parse(root)
	scheme, host := "", ""
	if err == nil {
		scheme, host = strings.ToLower(u.Scheme), u.Hostname()
	}
	local := host == "localhost" || host == "127.0.0.1"
	match := false
	for _, p := range strings.Split(mirrorOf, ",") {
		p = normalize(p)
		switch {
		case p == "":
		case len(p) > 1 && p[0] == '!':
			if ids[p[1:]] {
				return false
			}
		case ids[p]:
			return true
		case p == "*",
			p == "external:*" && err == nil && scheme != "" && scheme != "file" && !local,
			p == "external:http:*" && err == nil && (scheme == "http" || scheme == "dav" || scheme == "dav+http") && !local:
			match = true
		}
	}
	return match
}

// usedByCoursier reports whether coursier keeps a settings.xml mirror:
// it leaves out blocked mirrors and those whose mirrorOfLayouts exclude
// the default layout.
func (m mirror) usedByCoursier() bool {
	if strings.EqualFold(strings.TrimSpace(m.Blocked), "true") {
		return false
	}
	layouts := strings.TrimSpace(m.MirrorOfLayouts)
	return layouts == "" || coursierLayout(layouts)
}

// coursierLayout reports whether mirrorOfLayouts admits the default
// layout, with the mirrorOf rules.
func coursierLayout(layouts string) bool {
	match := false
	for _, p := range strings.Split(layouts, ",") {
		switch p = strings.TrimSpace(p); {
		case p == "!default":
			return false
		case p == "default":
			return true
		case p == "*":
			match = true
		}
	}
	return match
}
