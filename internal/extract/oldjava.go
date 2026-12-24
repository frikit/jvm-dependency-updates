package extract

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// oldestJava is the oldest Java whose rules jvmup's lookups follow.
const oldestJava = 17

// OldJavaWarning is the project warning of a build whose tool ("sbt",
// "Maven") runs on a Java before 17; none otherwise, also when the version
// is not known. version is a java.version, as the tool said it or as
// JavaVersion reads it.
//
// The exporter that knows the JVM adds it to the model, for jvmup export
// too. jvmup check --model shows the model's warnings and adds none of its
// own: the build may have run on another machine, whose JDK the folders and
// JAVA_HOME here say nothing about.
func OldJavaWarning(tool, version string) []string {
	if n := JavaFeature(version); n == 0 || n >= oldestJava {
		return nil
	}
	return []string{fmt.Sprintf("%s runs on Java %s; jvmup supports Java %d and later, and looks versions up as if %s ran on Java %d", tool, version, oldestJava, tool, oldestJava)}
}

// JavaFeature is the feature release of a java.version: 21 of 21.0.13, 25
// of 25-ea and 25+36, 1 of 1.8.0_402; 0 when it does not start with one.
func JavaFeature(v string) int {
	if i := strings.IndexAny(v, ".-+"); i >= 0 {
		v = v[:i]
	}
	n, err := strconv.Atoi(v)
	if err != nil || v[0] == '0' {
		return 0
	}
	return n
}

// JavaVersion is the java.version of the JDK in javaHome, as its release
// file gives it (JAVA_VERSION); "" when javaHome is empty or has no such
// file. The java.home of a JDK 8's JVM is the jre folder in it, and the
// release file is one folder up (observed with Zulu 8u514).
func JavaVersion(javaHome string) string {
	if javaHome == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(javaHome, "release"))
	if err != nil && filepath.Base(javaHome) == "jre" {
		data, err = os.ReadFile(filepath.Join(filepath.Dir(filepath.Clean(javaHome)), "release"))
	}
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "JAVA_VERSION="); ok {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}
