package metadata

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
)

// wrapperUnlistedWarning is the warning for the Maven build in dir whose
// global settings come from its Maven wrapper's distribution
// (globalSettings), when none was found there and a folder of the
// wrapper's cache that would hold it cannot be listed: jvmup then reads no
// global settings, while Maven reads those of the distribution it runs
// (#159); or when its maven-wrapper.properties cannot be read. "" otherwise,
// also when the folders do not exist (the wrapper has not downloaded the
// distribution). The folders are named as wrapperGlobalSettings names
// them.
func wrapperUnlistedWarning(dir, home string, env mavenEnv) string {
	if dir == "" || !hasWrapperScript(dir) {
		return ""
	}
	props := filepath.Join(dir, ".mvn", "wrapper", "maven-wrapper.properties")
	data, err := os.ReadFile(props)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "the Maven wrapper's " + props + " cannot be read: jvmup reads no global settings for this build, so mirrors, servers and proxies that the wrapper's Maven reads there are not used"
	}
	dist := parseProperties(javaprops.Latin1(data))["distributionUrl"]
	if dist == "" {
		return ""
	}
	name := strings.TrimSuffix(strings.TrimSuffix(path.Base(dist), ".zip"), ".tar.gz")
	cache := env.getenv("MAVEN_USER_HOME")
	if cache == "" {
		cache = filepath.Join(home, ".m2")
	}
	for _, d := range []string{strings.TrimSuffix(name, "-bin"), name} {
		if d == "." || d == ".." {
			continue
		}
		folder := filepath.Join(cache, "wrapper", "dists", d)
		if _, err := os.ReadDir(folder); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "the Maven wrapper's distribution folder " + folder + " cannot be listed, and no folder in it named by the hash of distributionUrl holds conf/settings.xml: jvmup reads no global settings for this build, so mirrors, servers and proxies that the wrapper's Maven reads there are not used"
		}
	}
	return ""
}
