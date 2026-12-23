package metadata

import (
	"os"
	"path/filepath"
	"slices"
)

// antSystemConf is the system-wide file Ant's launcher script sources.
var antSystemConf = "/etc/ant.conf"

// antEnvNames are the variables of Ant's launcher that jvmup reads: the
// JVM's options, Ant's arguments, its installation and the class path.
var antEnvNames = []string{"ANT_OPTS", "ANT_ARGS", "ANT_HOME", "CLASSPATH"}

// readAntrc reads the files Ant's launcher runs before it starts Ant, as
// readMavenrc reads Maven's (#115). The Unix bin/ant sources /etc/ant.conf
// when ANT_HOME is not set or is /usr/share/ant, then $HOME/.ant/ant.conf
// and $HOME/.antrc (shell files); ant.bat calls antrc_pre.bat in %HOME%,
// in %HOMEDRIVE%%HOMEPATH% and in %USERPROFILE%, each folder once (batch
// files; the scripts of Ant 1.10.15). ant --noconfig, which skips them on
// Unix, is not seen.
func readAntrc(getenv func(string) string, goos string) mavenrc {
	rc := mavenrc{vars: map[string]string{}, read: antEnvNames, tool: "Ant"}
	lookup := func(name string) string {
		if v, ok := rc.vars[name]; ok {
			return v
		}
		return getenv(name)
	}
	if goos == "windows" {
		var dirs []string
		for _, d := range []struct{ dir, name string }{
			{getenv("HOME"), "%HOME%"},
			{getenv("HOMEDRIVE") + getenv("HOMEPATH"), "%HOMEDRIVE%%HOMEPATH%"},
			{getenv("USERPROFILE"), "%USERPROFILE%"},
		} {
			if d.dir == "" || slices.Contains(dirs, d.dir) {
				continue
			}
			dirs = append(dirs, d.dir)
			if data, err := os.ReadFile(filepath.Join(d.dir, "antrc_pre.bat")); err == nil {
				readBatchRC(&rc, d.name+`\antrc_pre.bat`, string(data), lookup)
			}
		}
		return rc
	}
	type file struct{ path, name string }
	var files []file
	if h := getenv("ANT_HOME"); h == "" || h == "/usr/share/ant" {
		files = append(files, file{antSystemConf, antSystemConf})
	}
	if home := getenv("HOME"); home != "" {
		files = append(files, file{filepath.Join(home, ".ant", "ant.conf"), "~/.ant/ant.conf"}, file{filepath.Join(home, ".antrc"), "~/.antrc"})
	}
	for _, f := range files {
		if data, err := os.ReadFile(f.path); err == nil {
			readShellRC(&rc, f.name, string(data), lookup)
		}
	}
	return rc
}

// AntGetenv returns getenv with ANT_OPTS, ANT_ARGS, ANT_HOME and CLASSPATH
// as the files Ant's launcher runs first leave them (readAntrc), and the
// warnings about what jvmup could not read in them.
func AntGetenv(getenv func(string) string, goos string) (func(string) string, []string) {
	rc := readAntrc(getenv, goos)
	return func(name string) string {
		if v, ok := rc.vars[name]; ok && slices.Contains(antEnvNames, name) {
			return v
		}
		return getenv(name)
	}, rc.warnings
}

// AntSystemProperties are the -D options Ant's JVM starts with: those of
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and then ANT_OPTS, a later one
// winning, as jvmProxyProperties reads them, with ANT_OPTS as Ant's rc
// files leave it; getenv is the process environment. Ant makes every system
// property a property of the build (Project.setSystemProperties in Ant
// 1.10.15).
func AntSystemProperties(getenv func(string) string) map[string]string {
	out := map[string]string{}
	for k, p := range jvmProxyProperties("ant", "", "", getenv) {
		out[k] = p.value
	}
	return out
}

// GroovyGetenv returns getenv with JAVA_OPTS as ~/.groovy/startup, which
// the Unix groovy launcher sources first (startGroovy in Groovy 6.0.1),
// leaves it, read as readAntrc reads Ant's files, and the warnings about
// what jvmup could not read in it.
func GroovyGetenv(getenv func(string) string, goos string) (func(string) string, []string) {
	rc := mavenrc{vars: map[string]string{}, read: []string{"JAVA_OPTS"}, tool: "Groovy"}
	if home := getenv("HOME"); home != "" && goos != "windows" {
		if data, err := os.ReadFile(filepath.Join(home, ".groovy", "startup")); err == nil {
			readShellRC(&rc, "~/.groovy/startup", string(data), func(name string) string {
				if v, ok := rc.vars[name]; ok {
					return v
				}
				return getenv(name)
			})
		}
	}
	return func(name string) string {
		if v, ok := rc.vars[name]; ok && name == "JAVA_OPTS" {
			return v
		}
		return getenv(name)
	}, rc.warnings
}
