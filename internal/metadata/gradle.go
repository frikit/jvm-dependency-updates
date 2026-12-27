package metadata

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// gradleProperty is a Gradle project property and where it was read.
type gradleProperty struct{ value, source string }

// readGradleProperties collects the Gradle properties a build sees, as
// GradlePropertiesController orders them (a later source wins): the build
// root's gradle.properties, <Gradle user home>/gradle.properties
// (GRADLE_USER_HOME, default ~/.gradle) and ORG_GRADLE_PROJECT_<name>
// environment variables. -P and -Dorg.gradle.project.<name> are not seen.
func readGradleProperties(projectDir, home string, getenv func(string) string, environ []string) (map[string]gradleProperty, []string) {
	props := map[string]gradleProperty{}
	var notes []string
	userHome := getenv("GRADLE_USER_HOME")
	if userHome == "" {
		userHome = filepath.Join(home, ".gradle")
	}
	for _, f := range []struct{ dir, source string }{
		{projectDir, "the project's gradle.properties"},
		{userHome, "Gradle user home gradle.properties"},
	} {
		if f.dir == "" {
			continue
		}
		data, err := readfile.Read(filepath.Join(f.dir, "gradle.properties"))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				notes = append(notes, f.source+" cannot be read")
			}
			continue
		}
		// Gradle loads it from an InputStream: ISO-8859-1.
		for k, v := range parseProperties(javaprops.Latin1(data)) {
			props[k] = gradleProperty{v, f.source}
		}
	}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if name, ok := strings.CutPrefix(k, "ORG_GRADLE_PROJECT_"); ok && name != "" {
			props[name] = gradleProperty{v, "ORG_GRADLE_PROJECT_" + name}
		}
	}
	return props, notes
}

// gradleImplicitName matches the names Gradle gives repositories the build
// did not name (maven, maven2, ivy, ...) and its shorthand repositories.
var gradleImplicitName = regexp.MustCompile(`^(maven|ivy)[0-9]*$|^(MavenRepo|Google|MavenLocal|BintrayJCenter)$`)

// gradleIdentity reports whether Gradle can read credentials for a
// repository with this name: credentials(PasswordCredentials::class) needs
// letters and digits only. Names Gradle made up are excluded, so a
// <name>Username meant for another build's repository is not sent to a host
// this build never gave credentials.
func gradleIdentity(id string) bool {
	if id == "" || gradleImplicitName.MatchString(id) {
		return false
	}
	for _, r := range id {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
