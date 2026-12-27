package jeka

import (
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"path/filepath"
	"runtime"
	"strings"
)

// goos is the operating system the jeka launcher runs on.
func (e Extractor) goos() string {
	if e.os != "" {
		return e.os
	}
	return runtime.GOOS
}

// exactEnvironment holds the environment variables by their own names.
func exactEnvironment(environ []string) map[string]string {
	env := map[string]string{}
	for _, kv := range environ {
		if name, value, ok := strings.Cut(kv, "="); ok && name != "" {
			env[name] = value
		}
	}
	return env
}

// javaHome is the JDK the jeka launcher runs JeKa on for the build in dir
// (compute_JAVA_CMD of bin/jeka in 0.11.79), with home the user's home:
//
//   - JEKA_JDK_HOME;
//   - else, when jeka.java.version is not set and JAVA_HOME is, JAVA_HOME;
//   - else the path of jeka.jdk.<version> (the version without spaces,
//     21 when not set);
//   - else the JDK JeKa downloads to, and then finds in, its cache:
//     jdks/<jeka.java.distrib, temurin by default>-<version> in
//     JEKA_CACHE_DIR, else in the cache folder of JEKA_USER_HOME
//     (~/.jeka).
//
// Observed with JeKa 0.11.79 and a JDK whose conf/net.properties sets
// jdk.httpclient.redirects.retrylimit: JeKa's HttpClient follows that
// limit when the JDK comes from JEKA_JDK_HOME, JAVA_HOME, jeka.jdk.21 or
// the cache (#181). jeka.ps1, the Windows launcher, picks it its own way
// (jeka.jdk.home, never JAVA_HOME): "" there, as when not known.
func (x *extractor) javaHome(dir, home, goos string) string {
	if goos == "windows" {
		return ""
	}
	if v := x.exactEnv["JEKA_JDK_HOME"]; v != "" {
		return v
	}
	ver := strings.ReplaceAll(x.launcherProp(dir, "jeka.java.version"), " ", "")
	if ver == "" {
		if v := x.exactEnv["JAVA_HOME"]; v != "" {
			return v
		}
		ver = "21"
	}
	if v := x.launcherProp(dir, "jeka.jdk."+ver); v != "" {
		return v
	}
	distrib := x.launcherProp(dir, "jeka.java.distrib")
	if distrib == "" {
		distrib = "temurin"
	}
	cache := x.exactEnv["JEKA_CACHE_DIR"]
	if cache == "" {
		user := x.exactEnv["JEKA_USER_HOME"]
		if user == "" {
			if home == "" {
				return ""
			}
			user = filepath.Join(home, ".jeka")
		}
		cache = filepath.Join(user, "cache")
	}
	return filepath.Join(cache, "jdks", distrib+"-"+ver)
}

// launcherProp is key as the jeka launcher reads it
// (get_prop_value_from_base_dir of bin/jeka in 0.11.79): an environment
// variable of that very name; else the first line of dir's jeka.properties
// that starts with key=, its value as written; else that of each parent
// folder's jeka.properties, as long as the parent has one; else that of
// global.properties. An empty value counts as not set. A -D option on the
// command line, which comes first, is not known here.
func (x *extractor) launcherProp(dir, key string) string {
	if v := x.exactEnv[key]; v != "" {
		return v
	}
	for d := dir; ; {
		data, _ := readfile.Read(filepath.Join(d, propertiesFile))
		if v := launcherLine(data, key); v != "" {
			return v
		}
		parent := filepath.Dir(d)
		if parent == d || !isFile(filepath.Join(parent, propertiesFile)) {
			break
		}
		d = parent
	}
	return launcherLine(x.global, key)
}

// launcherLine is the value of the first line of data that starts with
// key=, as grep "^key=" finds it.
func launcherLine(data []byte, key string) string {
	for line := range strings.SplitSeq(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}
	return ""
}
