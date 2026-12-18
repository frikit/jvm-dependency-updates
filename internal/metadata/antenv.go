package metadata

import "slices"

// antEnvNames are the variables of Ant's launcher that jvmup reads: the
// JVM's options, Ant's arguments, its installation and the class path.
var antEnvNames = []string{"ANT_OPTS", "ANT_ARGS", "ANT_HOME", "CLASSPATH"}

// AntGetenv returns getenv with ANT_OPTS, ANT_ARGS, ANT_HOME and CLASSPATH
// as the files Ant's launcher runs first leave them (readLauncherRC), and the
// warnings about what jvmup could not read in them.
func AntGetenv(getenv func(string) string, goos string) (func(string) string, []string) {
	rc := readLauncherRC("ant", getenv, goos)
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

// GroovyGetenv returns getenv with JAVA_OPTS as ~/.groovy/startup (on
// Windows, the .groovy\*.bat files), which the groovy launcher runs first,
// leaves it (readLauncherRC), and the warnings about what jvmup could not
// read in it.
func GroovyGetenv(getenv func(string) string, goos string) (func(string) string, []string) {
	rc := readLauncherRC("grape", getenv, goos)
	return func(name string) string {
		if v, ok := rc.vars[name]; ok && name == "JAVA_OPTS" {
			return v
		}
		return getenv(name)
	}, rc.warnings
}
