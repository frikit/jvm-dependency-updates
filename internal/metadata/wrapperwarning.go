package metadata

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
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
	data, err := readfile.Read(props)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "the Maven wrapper's " + props + " cannot be read: jvmup reads no global settings for this build, so mirrors, servers and proxies that the wrapper's Maven reads there are not used"
	}
	values := parseProperties(javaprops.Latin1(data))
	dist := values["distributionUrl"]
	if dist == "" {
		return ""
	}
	if !env.config && env.goos != "windows" && shellDistributionURL(data) == "" {
		// The script-only mvnw stops: "cannot read distributionUrl
		// property" (#179).
		return "the Maven wrapper's mvnw reads no distributionUrl line in " + props + " (it reads a line only when a line feed ends it, and only distributionUrl=… as written) and stops: jvmup reads no global settings for this build"
	}
	script, jar := wrapperDistFolders(wrapper, dir, home, env, values)
	for _, folder := range []string{script, jar} {
		if folder == "" {
			continue
		}
		if _, err := os.ReadDir(folder); err != nil && !errors.Is(err, os.ErrNotExist) {
			if !wrapperFolderShown(dist, filepath.Base(folder)) {
				// On Windows a \ in the value splits the folder's name, and
				// filepath.Dir would keep its start.
				if filepath.Separator == '\\' && strings.Contains(dist, `\`) {
					folder = "in the wrapper's cache"
				} else {
					folder = "in " + filepath.Dir(folder)
				}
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
// so the value as written decides (#159). The script-only wrapper takes what
// follows the last slash of the whole value, also of a query, whose end may
// start the file name too (#167).
func wrapperFolderShown(dist, folder string) bool {
	urlPath, rest := dist, ""
	if i := strings.IndexAny(dist, "?#"); i >= 0 {
		urlPath, rest = dist[:i], dist[i:]
	}
	_, urlPath, _ = strings.Cut(urlPath, "://")
	i := strings.LastIndex(urlPath, "/")
	file := urlPath[i+1:]
	return i >= 0 && strings.HasPrefix(file, folder) && !strings.ContainsAny(file, "@:;&=%") && !strings.ContainsAny(rest, `@/\`)
}
