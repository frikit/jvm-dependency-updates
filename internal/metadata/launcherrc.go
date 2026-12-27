package metadata

import (
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// antSystemConf is the system-wide file Ant's launcher script sources;
// tests replace it.
var antSystemConf = "/etc/ant.conf"

// launcherOpts is the variable the launcher of tool puts on java's command
// line: ANT_OPTS for Ant, JAVA_OPTS for Groovy.
var launcherOpts = map[string]string{"ant": "ANT_OPTS", "grape": "JAVA_OPTS"}

// readLauncherRC reads the rc files the launcher of tool ("ant" or
// "grape") runs before java, for the variables that jvmup reads and they may
// set: the one it puts on java's command line (launcherOpts), and for Ant
// the others of antEnvNames (#115), and the JVM's own (javaLauncherVars). On Unix, Ant's bin/ant sources
// /etc/ant.conf (only when ANT_HOME is not set or is /usr/share/ant), then
// ~/.ant/ant.conf and ~/.antrc, unless it is given --noconfig, which jvmup
// cannot see (checked with Ant 1.10.15: ~/.antrc wins over
// ~/.ant/ant.conf, and --noconfig skips both); Groovy's startGroovy sources
// ~/.groovy/startup (checked with Groovy 6.0.1). On Windows, ant.bat calls
// antrc_pre.bat in %HOME%, in %HOMEDRIVE%%HOMEPATH% and in %USERPROFILE%,
// each folder once, and startGroovy.bat calls preinit.bat, init.bat and
// postinit.bat in %USERPROFILE%\.groovy (from the scripts of Ant 1.10.15
// and Groovy 6.0.1; not run on Windows). They are read as Maven's rc files
// are (readShellRC, readBatchRC): plain assignments only, with a warning
// for what jvmup cannot follow (#142).
func readLauncherRC(tool string, getenv func(string) string, goos string) mavenrc {
	rc := mavenrc{vars: map[string]string{}, read: slices.Concat(antEnvNames, javaLauncherVars), tool: "Ant"}
	if tool == "grape" {
		rc.read, rc.tool = append([]string{launcherOpts[tool]}, javaLauncherVars...), "Groovy"
	}
	lookup := func(n string) string {
		if v, ok := rc.vars[n]; ok {
			return v
		}
		return getenv(n)
	}
	read := func(file, shown string, batch bool) {
		data, err := readfile.Read(file)
		if err != nil {
			return
		}
		if batch {
			readBatchRC(&rc, shown, string(data), lookup)
		} else {
			readShellRC(&rc, shown, string(data), lookup)
		}
	}
	if goos == "windows" {
		switch tool {
		case "ant":
			// The folders as ant.bat compares them, each when it is set
			// and differs from those before it.
			var seen []string
			for _, d := range []struct{ dir, shown string }{
				{lookup("HOME"), "%HOME%"},
				{lookup("HOMEDRIVE") + lookup("HOMEPATH"), "%HOMEDRIVE%%HOMEPATH%"},
				{lookup("USERPROFILE"), "%USERPROFILE%"},
			} {
				if d.dir == "" || slices.Contains(seen, d.dir) {
					seen = append(seen, d.dir)
					continue
				}
				seen = append(seen, d.dir)
				read(filepath.Join(d.dir, "antrc_pre.bat"), d.shown+`\antrc_pre.bat`, true)
			}
		case "grape":
			if profile := lookup("USERPROFILE"); profile != "" {
				for _, f := range []string{"preinit.bat", "init.bat", "postinit.bat"} {
					read(filepath.Join(profile, ".groovy", f), `%USERPROFILE%\.groovy\`+f, true)
				}
			}
		}
		return rc
	}
	home := getenv("HOME")
	switch tool {
	case "ant":
		if h := getenv("ANT_HOME"); h == "" || h == "/usr/share/ant" {
			read(antSystemConf, antSystemConf, false)
		}
		if home != "" {
			read(filepath.Join(home, ".ant", "ant.conf"), "~/.ant/ant.conf", false)
			read(filepath.Join(home, ".antrc"), "~/.antrc", false)
		}
	case "grape":
		if home != "" {
			read(filepath.Join(home, ".groovy", "startup"), "~/.groovy/startup", false)
		}
	}
	return rc
}

// javaLauncherVars are the variables the JVM reads its options from.
var javaLauncherVars = []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS"}

// launcherEnv is getenv as java, started by the launcher of tool, sees
// it after the launcher's rc files ran (readLauncherRC): the variable the
// launcher puts on java's command line (launcherOpts) as they leave it,
// and the JVM's own variables (javaLauncherVars) as they set them, on Unix
// only when they export them or they were already in the environment
// (#142).
func launcherEnv(tool string, getenv func(string) string, goos string) func(string) string {
	rc := readLauncherRC(tool, getenv, goos)
	return func(name string) string {
		v, ok := rc.vars[name]
		if !ok {
			return getenv(name)
		}
		if name == launcherOpts[tool] || goos == "windows" || rc.exported[name] || getenv(name) != "" {
			return v
		}
		if slices.Contains(javaLauncherVars, name) {
			return ""
		}
		return getenv(name)
	}
}

// GroovyProperties returns the Java system properties of the JVM that the
// groovy launcher starts, as far as jvmup can see them: those of
// JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, JAVA_OPTS as startGroovy splits it,
// then _JAVA_OPTIONS, which the JVM reads after its command line, all as
// ~/.groovy/startup (on Windows, the .groovy\*.bat files) leaves them
// (jvmProxyProperties, launcherEnv) (#158). -D options on the command
// line, which jvmup cannot see, come between JAVA_OPTS and _JAVA_OPTIONS.
// The warnings are about what jvmup could not read in those files.
func GroovyProperties(lookupEnv func(string) (string, bool)) (map[string]string, []string) {
	getenv := func(name string) string {
		v, _ := lookupEnv(name)
		return v
	}
	props := map[string]string{}
	for k, p := range jvmProxyProperties("grape", "", "", getenv) {
		props[k] = p.value
	}
	return props, readLauncherRC("grape", getenv, runtime.GOOS).warnings
}

// launcherOptsValue is the value of the variable the launcher of tool puts
// on java's command line, as its rc files leave it (readLauncherRC).
func launcherOptsValue(tool string, getenv func(string) string, goos string) string {
	return launcherEnv(tool, getenv, goos)(launcherOpts[tool])
}

// windowsArgs splits s as the java launcher on Windows splits its command
// line, which ant.bat and startGroovy.bat give ANT_OPTS and JAVA_OPTS to
// unquoted (JLI_CmdToArgs's next_arg in cmdtoargs.c, JDK 21; source
// reading, not run on Windows): space and tab end a word outside double
// quotes; a double quote opens or closes a quoted part, and inside one a
// second double quote right after the closing one is a literal one;
// backslashes are literal except before a double quote, where each pair
// gives one backslash and an odd one left makes the quote literal. Single
// quotes are plain characters. cmd.exe's own special characters (^, &, |,
// <, >, and ! under delayed expansion) are not followed (#142).
func windowsArgs(s string) []string {
	var out []string
	src := []rune(strings.TrimLeft(s, " \t"))
	for len(src) > 0 {
		var b strings.Builder
		backslashes := func(n int) {
			b.WriteString(strings.Repeat(`\`, n))
		}
		separator, done := false, false
		quotes, slashes, n := 0, 0, 0
		var prev rune
		for n < len(src) && !done {
			ch := src[n]
			switch ch {
			case '"':
				if separator {
					done = true
					break
				}
				switch {
				case prev == '\\':
					backslashes(slashes / 2)
					if slashes%2 == 1 {
						b.WriteRune(ch)
					} else {
						quotes++
					}
				case prev == '"' && quotes%2 == 0:
					quotes++
					b.WriteRune(ch)
				case quotes == 0:
					quotes++
				default:
					quotes--
				}
				slashes = 0
			case '\\':
				slashes++
				if separator {
					done = true
				}
			case ' ', '\t':
				if prev == '\\' {
					backslashes(slashes)
				}
				if quotes%2 == 1 {
					b.WriteRune(ch)
				} else {
					separator = true
				}
				slashes = 0
			default:
				switch {
				case prev == '\\':
					backslashes(slashes)
					b.WriteRune(ch)
				case separator:
					done = true
				default:
					b.WriteRune(ch)
				}
				slashes = 0
			}
			if !done {
				prev = ch
				n++
			}
		}
		if prev == '\\' {
			backslashes(slashes)
		}
		out = append(out, b.String())
		src = src[n:]
	}
	return out
}
