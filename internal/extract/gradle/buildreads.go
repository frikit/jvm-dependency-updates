package gradle

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// gradlePropertyRead matches build code that reads a Gradle property by a
// literal name: findProperty("x"), property("x"),
// providers.gradleProperty("x"), and without a call
// properties["x"], extra["x"] and ext["x"].
var gradlePropertyRead = regexp.MustCompile(`(?:\b(?:findProperty|property|gradleProperty)\s*\(|\b(?:properties|extra|ext)\s*\[)\s*["']([A-Za-z_][A-Za-z0-9_.-]*)["']`)

// delegatedPropertyRead matches a Kotlin property that reads the Gradle
// property of its own name: val token: String by project (or by settings).
var delegatedPropertyRead = regexp.MustCompile(`\b(?:val|var)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?::[^=\n]*?)?\bby\s+(?:project|settings)\b`)

// identifier is a name in Groovy build code. A Groovy build script reads a
// Gradle property by its bare name (password = repoPassword, "$token").
var identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// projectOwnProperties are Gradle properties that set the project's own
// properties (version=1.2.3 in gradle.properties): every build script names
// them, and their values are no secret.
var projectOwnProperties = map[string]bool{"version": true, "group": true, "description": true, "status": true, "buildDir": true}

// versionNumber matches a version number: numbers joined by dots, then
// qualifiers (1.9.0-RC1, 3.3.0.RELEASE, 1.0.0-alpha.1+build.5,
// 2.0.21-jre8), each digits, or up to 10 letters with up to 4 digits after
// them. A Gradle property that a Groovy build script names bare and that
// holds one is no secret when its name says that it is a version
// (versionName: kotlin_version=2.0.21, guavaVersion=33.3.1-jre), unless
// its name is also that of a password or a token. Under another name only
// plainVersion is: a value such as 2.5-Winter2024 is masked there.
var versionNumber = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)+(?:[-+._](?:[A-Za-z]{1,10}[0-9]{0,4}|[0-9]+))*$`)

// plainVersion is a version number of numbers joined by dots alone
// (2.0.21, 4.5.6.7).
var plainVersion = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)+$`)

// versionName reports whether name, of a property, says that it holds a
// version: one of its words is version or ver (kotlin_version,
// guavaVersion, VERSION_JUNIT, springBootVer), not conversionRate.
func versionName(name string) bool {
	var words []string
	start := 0
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case !isAlnum(c):
			words = append(words, name[start:i])
			start = i + 1
		case i > start && isUpper(c) && (!isUpper(name[i-1]) || i+1 < len(name) && isLower(name[i+1])):
			// fooVersion, XMLVersion
			words = append(words, name[start:i])
			start = i
		}
	}
	words = append(words, name[start:])
	return slices.ContainsFunc(words, func(w string) bool { return strings.EqualFold(w, "version") || strings.EqualFold(w, "ver") })
}

func isUpper(c byte) bool { return 'A' <= c && c <= 'Z' }
func isLower(c byte) bool { return 'a' <= c && c <= 'z' }
func isAlnum(c byte) bool { return isUpper(c) || isLower(c) || '0' <= c && c <= '9' }

// includeBuildRead matches includeBuild("path") in a settings script, with
// or without parentheses or file(…).
var includeBuildRead = regexp.MustCompile(`\bincludeBuild\s*\(?\s*(?:file\s*\(\s*)?["']([^"'$\n]+)["']`)

// maskBuildReads takes as secrets the values that the build code of the
// Gradle builds in builds reads by name (extract.ReadNames,
// gradlePropertyRead and delegatedPropertyRead, and the bare names of
// Gradle properties in Groovy build scripts): the build scripts and
// buildSrc of each of builds (the main build in root, then included builds
// outside it; or only the included builds that failed after the main
// build reported) and of the builds their settings scripts include by a
// literal path (includedBuilds), with all the Groovy, Kotlin and Java
// sources of an included build, such as its convention plugins, and the
// init scripts of the Gradle user home. It is for a Gradle run that failed
// or was stopped before the init script wrote the credentials Gradle
// resolved for those builds, which then cannot be masked one by one.
// Values come from the environment, from the gradle.properties files of
// each build (its own, as Gradle reads them) and of the Gradle user home,
// the systemProp. entries of the main build's and the user home's, from
// ORG_GRADLE_PROJECT_<name>, and from the -D options of GRADLE_OPTS,
// JAVA_OPTS, JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS,
// org.gradle.jvmargs and _JAVA_OPTIONS.
// A value that holds no secret, such as a version number, is left out
// (extract.MaskValues).
func maskBuildReads(root string, builds ...string) {
	userHome := os.Getenv("GRADLE_USER_HOME")
	if userHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			userHome = filepath.Join(home, ".gradle")
		}
	}
	var env, props, gradleProps []string
	// words are the names in Groovy build scripts.
	words := map[string]bool{}
	read := func(path string) {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
			return
		}
		data, err := readfile.Read(path)
		if err != nil {
			return
		}
		e, p := extract.ReadNames(data)
		env, props = append(env, e...), append(props, p...)
		for _, re := range []*regexp.Regexp{gradlePropertyRead, delegatedPropertyRead} {
			for _, m := range re.FindAllSubmatch(data, -1) {
				gradleProps = append(gradleProps, string(m[1]))
			}
		}
		if filepath.Ext(path) == ".gradle" {
			for _, w := range identifier.FindAll(data, -1) {
				words[string(w)] = true
			}
		}
	}
	// folders are the names of the folders of the builds' projects (those
	// with a build or settings script), which a project name read by a
	// bare name may equal (rootProject.name = appName); not of other
	// folders (src/main/resources/staging), whose names a password may be.
	folders := map[string]bool{}
	// sources: all Groovy, Kotlin and Java files are build code (an
	// included build); otherwise those of buildSrc only.
	walk := func(top string, sources bool) {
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
				if name := d.Name(); strings.HasPrefix(name, "build.gradle") || strings.HasPrefix(name, "settings.gradle") {
					folders[filepath.Base(filepath.Dir(path))] = true
				}
				read(path)
			case ".groovy", ".kt", ".java":
				// Build logic of buildSrc or an included build; other
				// sources are not build code.
				if sources || slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "buildSrc") {
					read(path)
				}
			}
			return nil
		})
	}
	mainBuild := filepath.Clean(root)
	if real, err := filepath.EvalSymlinks(mainBuild); err == nil {
		mainBuild = real
	}
	builds = includedBuilds(builds)
	for _, b := range builds {
		walk(b, b != mainBuild)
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

	// The properties of the gradle.properties files: those of each build,
	// which Gradle reads for that build, and the user home's.
	propertyFile := func(file string) map[string]string {
		values := map[string]string{}
		if data, err := readfile.Read(file); err == nil {
			// Gradle reads gradle.properties as ISO-8859-1.
			for _, e := range javaprops.Parse(javaprops.Latin1(data)) {
				values[e.Key] = e.Value
			}
		}
		return values
	}
	var homeValues map[string]string
	if userHome != "" {
		homeValues = propertyFile(filepath.Join(userHome, "gradle.properties"))
	}
	gradleValues := map[string][]string{}
	for _, b := range builds {
		for k, v := range propertyFile(filepath.Join(b, "gradle.properties")) {
			gradleValues[k] = append(gradleValues[k], v)
		}
	}
	for k, v := range homeValues {
		gradleValues[k] = append(gradleValues[k], v)
	}
	// The system properties of Gradle's JVM: those of the root build's
	// gradle.properties, the user home's winning, as in Gradle.
	rootValues := propertyFile(filepath.Join(root, "gradle.properties"))
	maps.Copy(rootValues, homeValues)
	// The JVM's options, _JAVA_OPTIONS after its command line; then what
	// Gradle sets once it runs, over them: org.gradle.jvmargs and
	// systemProp.* (checked with Gradle 9.9.4) (#142, #158).
	sysProps, _ := extract.LauncherProperties(os.LookupEnv)
	for _, opts := range []string{os.Getenv("JAVA_OPTS"), os.Getenv("GRADLE_OPTS")} {
		extract.SystemProperties(sysProps, extract.JVMOptions(opts))
	}
	extract.AddJavaOptions(sysProps, os.LookupEnv)
	extract.SystemProperties(sysProps, extract.JVMOptions(rootValues["org.gradle.jvmargs"]))
	for k, v := range rootValues {
		if name, ok := strings.CutPrefix(k, "systemProp."); ok {
			sysProps[name] = v
		}
	}
	extract.MaskReadValues(env, props, sysProps)
	// -Dorg.gradle.project.<name> in GRADLE_OPTS and the like sets the
	// Gradle property <name>.
	for k, v := range sysProps {
		if name, ok := strings.CutPrefix(k, "org.gradle.project."); ok {
			gradleValues[name] = append(gradleValues[name], v)
		}
	}

	// The Gradle properties read: by a literal name, and those with a
	// value that a Groovy build script names, but for a version number
	// (kotlin_version=2.0.21 for "$kotlin_version": versionNumber) and the
	// name of a folder of the builds, such as a project's (appName=app for
	// rootProject.name = appName), which masked would hide every path to
	// that folder.
	var values []string
	valuesOf := func(name string) []string {
		vs := slices.Clone(gradleValues[name])
		if v, ok := os.LookupEnv("ORG_GRADLE_PROJECT_" + name); ok {
			vs = append(vs, v)
		}
		return vs
	}
	for _, name := range gradleProps {
		values = append(values, valuesOf(name)...)
	}
	candidates := slices.Collect(maps.Keys(gradleValues))
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			if name, ok := strings.CutPrefix(k, "ORG_GRADLE_PROJECT_"); ok {
				candidates = append(candidates, name)
			}
		}
	}
	for _, name := range candidates {
		if words[name] && !projectOwnProperties[name] {
			for _, v := range valuesOf(name) {
				// A password-like name is masked whatever its value.
				redact.Property(name, v)
				version := plainVersion.MatchString(v) || versionName(name) && versionNumber.MatchString(v)
				if !version && !folders[v] {
					values = append(values, v)
				}
			}
		}
	}
	extract.MaskValues(values...)
}

// includedBuilds returns roots and the builds that their settings scripts
// include by a literal path (includeBuild("../lib"), also in
// pluginManagement), and those that the included builds include, each
// once: for a Gradle run that stopped before it reported the included
// builds.
func includedBuilds(roots []string) []string {
	var builds []string
	seen := map[string]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 && len(builds) < 256 {
		dir := filepath.Clean(queue[0])
		queue = queue[1:]
		// A linked build is walked at its target: WalkDir does not follow
		// a link at its root.
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			dir = real
		}
		if seen[dir] {
			continue
		}
		seen[dir] = true
		builds = append(builds, dir)
		for _, name := range []string{"settings.gradle", "settings.gradle.kts"} {
			path := filepath.Join(dir, name)
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildFile {
				continue
			}
			data, err := readfile.Read(path)
			if err != nil {
				continue
			}
			for _, m := range includeBuildRead.FindAllSubmatch(data, -1) {
				path := filepath.FromSlash(string(m[1]))
				if !filepath.IsAbs(path) {
					path = filepath.Join(dir, path)
				}
				if info, err := os.Stat(path); err == nil && info.IsDir() {
					queue = append(queue, path)
				}
			}
		}
	}
	return builds
}

// fileExists reports whether path names a file.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
