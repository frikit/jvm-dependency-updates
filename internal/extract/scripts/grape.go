package scripts

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/ant"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// What the Grape settings are found with; tests replace them.
var (
	lookupEnv = os.LookupEnv
	userHome  = os.UserHomeDir
)

// grapeState holds the Ivy settings that Groovy's Grape reads for every
// script of a run, read once.
type grapeState struct {
	root            string
	skipCredentials bool
	read            bool
	repos           []model.Repository
	credentials     []model.Credential
	warnings        []string
	// incomplete says why Grape may read repositories jvmup does not know
	// (model.Module's RepositoriesIncomplete).
	incomplete string
	// settings are the user's settings file, for its <modules> routes.
	settings ant.IvySettings
	// engine says why jvmup cannot tell what a grab asks: Groovy grabs
	// with another engine, or not at all.
	engine string
}

// route returns the resolver other than downloadGrapes that the settings'
// <modules> send a grab to, or "": GrapeIvy makes downloadGrapes only the
// default resolver, and Ivy asks a module's own resolver instead
// (IvySettings.getResolverName in Ivy 2.5.3). unknown says why the grab
// may go elsewhere all the same.
func (g *grapeState) route(group, artifact, version string) (resolver, unknown string) {
	return g.settings.Route(group, artifact, version, "downloadGrapes")
}

// repositories returns the repositories of Grape's settings: Maven Central
// for Groovy's packaged settings (defaultGrapeConfig.xml, whose chain ends
// in it), else the Maven-layout resolvers of the user's settings file,
// which replaces them, with its <credentials>.
func (g *grapeState) repositories() []model.Repository {
	if !g.read {
		g.read = true
		g.load()
	}
	return append([]model.Repository(nil), g.repos...)
}

func (g *grapeState) load() {
	g.repos = []model.Repository{model.MavenCentral}
	props, rcWarnings := groovyProperties()
	g.warnings = append(g.warnings, rcWarnings...)
	if g.engine = grapeEngine(props); g.engine != "" {
		g.repos = nil
		g.warnings = append(g.warnings, g.engine)
		return
	}
	file, vars, unseen := grapeConfig(g.root, props)
	if unseen == "" && file == "" && len(rcWarnings) > 0 {
		// A line of ~/.groovy/startup jvmup cannot follow may name other
		// settings (grape.config in JAVA_OPTS) (#115).
		unseen = "~/.groovy/startup may set JAVA_OPTS where jvmup cannot follow it, so Grape's settings are not known; jvmup asks only the scripts' own resolvers"
	}
	if unseen != "" {
		// Settings jvmup cannot read replace Maven Central too: ask only
		// the scripts' own resolvers rather than send their coordinates to
		// Central.
		g.repos = nil
		g.incomplete = unseen
		g.warnings = append(g.warnings, unseen)
	}
	if file == "" {
		return
	}
	// Grape asks the resolver downloadGrapes alone, whatever the settings'
	// defaultResolver (observed with Groovy 6.0.1).
	s, err := ant.ReadIvySettings(file, vars, g.skipCredentials, "downloadGrapes")
	if err != nil {
		// Groovy loads its packaged settings instead.
		g.warnings = append(g.warnings, fmt.Sprintf("Grape settings %s cannot be read, so Groovy's default settings are used: %v", file, err))
		return
	}
	g.repos, g.credentials, g.incomplete, g.settings = s.Repositories, s.Credentials, s.Incomplete, s
	g.warnings = append(g.warnings, s.Warnings...)
}

// grapeConfig returns the Ivy settings file Grape reads, "" for Groovy's
// packaged settings, the Ivy variables it is read with (user.home and
// user.home.url), and why jvmup cannot read the settings Grape reads, as
// GrapeIvy in Groovy 6.0.1 finds it: the system
// property grape.config (a file, relative to the scripts' folder here;
// "default" and "relaxed" name packaged settings; a missing file gives the
// packaged default), else grapeConfig.xml in grape.root, else in
// groovy.root, else in ~/.groovy. The system properties are those of
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and JAVA_OPTS (also as
// ~/.groovy/startup sets it), which the groovy launcher passes on; -D
// options on its command line are not seen.
func grapeConfig(root string, props map[string]string) (file string, vars map[string]string, unseen string) {
	home := props["user.home"]
	if home == "" {
		home, _ = userHome()
	}
	vars = map[string]string{"user.home": home}
	if u := fileURL(home); u != "" {
		vars["user.home.url"] = u
	}
	resolve := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}
	if gc, ok := props["grape.config"]; ok && gc != "" {
		switch {
		case gc == "default" || gc == "relaxed":
			return "", vars, ""
		case strings.HasPrefix(gc, "classpath:"):
			return "", vars, "Grape reads its settings from Groovy's class path (grape.config=" + gc + "), which jvmup cannot read; jvmup asks only the scripts' own resolvers"
		}
		if f := resolve(gc); isFile(f) {
			return f, vars, ""
		}
		return "", vars, ""
	}
	dir := props["grape.root"]
	if dir == "" {
		dir = props["groovy.root"]
	}
	if dir == "" {
		if home == "" {
			return "", vars, ""
		}
		dir = filepath.Join(home, ".groovy")
	}
	if f := filepath.Join(resolve(dir), "grapeConfig.xml"); isFile(f) {
		return f, vars, ""
	}
	return "", vars, ""
}

// groovyProperties returns the system properties the groovy launcher
// passes on: those of JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and JAVA_OPTS,
// and warnings about lines of ~/.groovy/startup jvmup cannot follow.
func groovyProperties() (map[string]string, []string) {
	props, _ := extract.LauncherProperties(lookupEnv)
	// JAVA_OPTS as ~/.groovy/startup, which the launcher sources first,
	// leaves it (#115).
	getenv, warnings := metadata.GroovyGetenv(func(name string) string {
		v, _ := lookupEnv(name)
		return v
	}, runtime.GOOS)
	// The launcher splits JAVA_OPTS at white space, without quotes.
	extract.SystemProperties(props, strings.Fields(getenv("JAVA_OPTS")))
	return props, warnings
}

// grapeEngine says why jvmup cannot model Groovy's grabs, or "": Groovy
// grabs with the engine the system property groovy.grape.impl names,
// GrapeIvy by default, and not at all with groovy.grape.enable=false
// (Grape.getInstance and Grape.enableGrapes in Groovy 6; GrapeIvy was
// groovy.grape.GrapeIvy before 6).
func grapeEngine(props map[string]string) string {
	if v, ok := props["groovy.grape.enable"]; ok && !strings.EqualFold(v, "true") {
		return "Grape is turned off (groovy.grape.enable=" + v + "), so jvmup does not look up grabs"
	}
	switch impl := props["groovy.grape.impl"]; impl {
	case "", "groovy.grape.ivy.GrapeIvy", "groovy.grape.GrapeIvy":
		return ""
	default:
		return "Grape grabs with " + impl + " (groovy.grape.impl), which jvmup does not model, so jvmup does not look up grabs"
	}
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// fileURL is Java's File.toURI() of an absolute folder, without the
// trailing slash, as GrapeIvy sets user.home.url.
func fileURL(dir string) string {
	if dir == "" {
		return ""
	}
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file:" + strings.TrimSuffix(p, "/")
}
