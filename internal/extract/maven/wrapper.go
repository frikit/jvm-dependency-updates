package maven

import (
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

var distributionName = regexp.MustCompile(`^apache-maven-([0-9][A-Za-z0-9._+-]*)-bin\.(?:zip|tar\.gz)$`)

// wrapperDependency reads the properties of the wrapper that runs the build
// in root on goos: those next to the script mavenCommand runs there (mvnw,
// or mvnw.cmd on Windows) in root or a parent directory up to the
// repository root, else root's own. The other system's script runs nothing
// here, so a parent's properties next to it alone are not read (#179).
func wrapperDependency(root, goos string) (*model.Dependency, error) {
	dir := extract.WrapperDir(root, wrapperName(goos))
	if dir == "" {
		dir = root
	}
	file := filepath.Join(dir, ".mvn", "wrapper", "maven-wrapper.properties")
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := &model.Dependency{
		Group: "org.apache.maven", Artifact: "apache-maven", Kind: model.KindBuildDep,
		Source: &model.Source{File: file, Line: 1}, UncheckedReason: "Maven wrapper has no distributionUrl",
	}
	// The wrapper loads it from an InputStream: ISO-8859-1.
	value, line, found := extract.Property([]byte(javaprops.Latin1(data)), "distributionUrl")
	if !found {
		return d, nil
	}
	d.Source.Line = line
	d.UncheckedReason = "cannot identify Maven version in wrapper distributionUrl"
	if u, err := url.Parse(value); err == nil {
		if m := distributionName.FindStringSubmatch(path.Base(u.Path)); m != nil {
			d.Version = m[1]
			d.UncheckedReason = ""
		}
	}
	return d, nil
}

// superPOM matches the origin comment a verbose effective POM gives values
// from Maven's super POM: "org.apache.maven:maven-model-builder:3.9.11:super-pom"
// in Maven 3, "org.apache.maven:maven-api-impl:<version>:super-pom-4.0.0" in Maven 4.
var superPOM = regexp.MustCompile(`<!--\s*org\.apache\.maven:[A-Za-z0-9._-]+:([0-9][A-Za-z0-9._+-]*):super-pom\b`)

// mavenVersion is the Maven version the build uses: the distribution of
// wrapper (the properties of the wrapper that runs the build, or nil),
// else the version of the Maven that wrote the effective POM. "" when
// neither is known.
func mavenVersion(effective []byte, wrapper *model.Dependency) string {
	if wrapper != nil && wrapper.UncheckedReason == "" && wrapper.Version != "" {
		return wrapper.Version
	}
	if m := superPOM.FindSubmatch(effective); m != nil {
		return string(m[1])
	}
	return ""
}

// wrapperVersion is the Maven version of the wrapper that runs the build in
// root, "" if there is none or it names no version.
func wrapperVersion(root string) string {
	if w, err := wrapperDependency(root, runtime.GOOS); err == nil {
		return mavenVersion(nil, runningWrapper(root, w))
	}
	return ""
}

// runningWrapper returns w, the build's wrapper properties, when a wrapper
// script runs the build, else nil: without mvnw jvmup runs mvn, and the
// Maven version (which decides how .mvn/maven.config is read) is mvn's.
func runningWrapper(root string, w *model.Dependency) *model.Dependency {
	if extract.WrapperDir(root, wrapperName(runtime.GOOS)) == "" {
		return nil
	}
	return w
}

// wrapperName is the Maven wrapper script the export runs on goos
// (mavenCommand): mvnw, or mvnw.cmd on Windows.
func wrapperName(goos string) string {
	if goos == "windows" {
		return "mvnw.cmd"
	}
	return "mvnw"
}
