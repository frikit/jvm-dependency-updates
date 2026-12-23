package metadata

import (
	"errors"
	"net/url"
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
// distribution). The folders are named as Maven Wrapper names them, by the
// file name of distributionUrl's path. The wrapper is the one that runs the
// build (mavenWrapperDir): in dir or a parent folder (#169).
func wrapperUnlistedWarning(dir, home string, env mavenEnv) string {
	wrapper := mavenWrapperDir(dir, env.goos)
	if wrapper == "" {
		return ""
	}
	props := filepath.Join(wrapper, ".mvn", "wrapper", "maven-wrapper.properties")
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
	if !env.config && env.goos != "windows" && shellDistributionURL(data) == "" {
		// The script-only mvnw stops: "cannot read distributionUrl
		// property" (#179).
		return "the Maven wrapper's mvnw reads no distributionUrl line in " + props + " (it reads a line only when a line feed ends it, and only distributionUrl=… as written) and stops: jvmup reads no global settings for this build"
	}
	// The file name of the URL's path, without a query or a fragment
	// (PathAssembler.getBaseName of maven-wrapper.jar).
	base, _, _ := strings.Cut(dist, "#")
	base, _, _ = strings.Cut(base, "?")
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		base = u.EscapedPath()
	}
	name := strings.TrimSuffix(strings.TrimSuffix(path.Base(base), ".zip"), ".tar.gz")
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
			if !wrapperFolderShown(dist, d) {
				folder = "in " + filepath.Dir(folder)
			}
			return "the Maven wrapper's distribution folder " + folder + " cannot be listed, and no folder in it named by the hash of distributionUrl holds conf/settings.xml: jvmup reads no global settings for this build, so mirrors, servers and proxies that the wrapper's Maven reads there are not used"
		}
	}
	return ""
}

// wrapperFolderShown reports whether a warning may name the folder that a
// wrapper names after dist, the distributionUrl: only when the name starts
// the file name at the end of the URL's path, and nothing says that this
// file name may be a part of the user information, of a parameter or of the
// query. A value the wrapper cannot use may put any of these there (a ?, #
// or / in a password, no scheme, no path), and the name alone does not tell,
// so the value as written decides (#159).
func wrapperFolderShown(dist, folder string) bool {
	urlPath, rest := dist, ""
	if i := strings.IndexAny(dist, "?#"); i >= 0 {
		urlPath, rest = dist[:i], dist[i:]
	}
	_, urlPath, _ = strings.Cut(urlPath, "://")
	i := strings.LastIndex(urlPath, "/")
	file := urlPath[i+1:]
	return i >= 0 && strings.HasPrefix(file, folder) && !strings.ContainsAny(file, "@:;&=%") && !strings.Contains(rest, "@")
}
