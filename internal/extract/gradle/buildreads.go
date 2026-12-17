package gradle

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
)

// gradlePropertyRead matches build code that reads a Gradle property by a
// literal name: findProperty("x"), property("x"),
// providers.gradleProperty("x").
var gradlePropertyRead = regexp.MustCompile(`\b(?:findProperty|property|gradleProperty)\s*\(\s*["']([A-Za-z_][A-Za-z0-9_.-]*)["']`)

// maskBuildReads takes as secrets the values that the build code of the
// Gradle build in roots[0] reads by name (extract.ReadNames and
// gradlePropertyRead): the build scripts and buildSrc of each of roots (the
// build, then included builds outside it), and the init scripts of the
// Gradle user home. It is for a Gradle run that failed or was stopped
// before the init script wrote the credentials Gradle resolved, which then
// cannot be masked one by one. Values come from the environment, from the
// systemProp. and other entries of the gradle.properties files of root and
// the Gradle user home, from ORG_GRADLE_PROJECT_<name>, and from the -D
// options of GRADLE_OPTS, JAVA_OPTS, JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS and
// org.gradle.jvmargs.
func maskBuildReads(roots ...string) {
	root := roots[0]
	userHome := os.Getenv("GRADLE_USER_HOME")
	if userHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			userHome = filepath.Join(home, ".gradle")
		}
	}
	var env, props, gradleProps []string
	read := func(path string) {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		e, p := extract.ReadNames(data)
		env, props = append(env, e...), append(props, p...)
		for _, m := range gradlePropertyRead.FindAllSubmatch(data, -1) {
			gradleProps = append(gradleProps, string(m[1]))
		}
	}
	walk := func(top string) {
		filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != top && skippedDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(path) {
			case ".gradle", ".kts":
				read(path)
			case ".groovy", ".kt", ".java":
				// Build logic of buildSrc; other sources are not build code.
				if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "buildSrc") {
					read(path)
				}
			}
			return nil
		})
	}
	walked := map[string]bool{}
	for _, r := range roots {
		if r = filepath.Clean(r); !walked[r] {
			walked[r] = true
			walk(r)
		}
	}
	if userHome != "" {
		read(filepath.Join(userHome, "init.gradle"))
		read(filepath.Join(userHome, "init.gradle.kts"))
		if entries, err := os.ReadDir(filepath.Join(userHome, "init.d")); err == nil {
			for _, e := range entries {
				read(filepath.Join(userHome, "init.d", e.Name()))
			}
		}
	}

	// The properties of the gradle.properties files, the user home's
	// winning, as in Gradle.
	gradleValues := map[string]string{}
	files := []string{filepath.Join(root, "gradle.properties")}
	if userHome != "" {
		files = append(files, filepath.Join(userHome, "gradle.properties"))
	}
	for _, file := range files {
		if data, err := os.ReadFile(file); err == nil {
			// Gradle reads gradle.properties as ISO-8859-1.
			for _, e := range javaprops.Parse(javaprops.Latin1(data)) {
				gradleValues[e.Key] = e.Value
			}
		}
	}
	sysProps, _ := extract.LauncherProperties(os.LookupEnv)
	for k, v := range gradleValues {
		if name, ok := strings.CutPrefix(k, "systemProp."); ok {
			sysProps[name] = v
		}
	}
	for _, opts := range []string{os.Getenv("JAVA_OPTS"), os.Getenv("GRADLE_OPTS"), gradleValues["org.gradle.jvmargs"]} {
		extract.SystemProperties(sysProps, extract.JVMOptions(opts))
	}
	extract.MaskReadValues(env, props, sysProps)
	var values []string
	for _, name := range gradleProps {
		if v, ok := os.LookupEnv("ORG_GRADLE_PROJECT_" + name); ok {
			values = append(values, v)
		}
		if v, ok := gradleValues[name]; ok {
			values = append(values, v)
		}
	}
	extract.MaskValues(values...)
}

// fileExists reports whether path names a file.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
