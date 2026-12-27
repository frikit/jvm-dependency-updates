package maven

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// extensionsMaven is the first Maven that reads .mvn/extensions.xml:
// Maven 3.2.5 ignores the file, 3.3.1 and 3.3.9 resolve the extensions it
// lists (checked through a logging repository).
const extensionsMaven = "3.3.1"

// coreExtensions reads the build extensions in .mvn/extensions.xml. Maven
// loads them before it reads any POM, so they are not in the effective POM.
// Like Maven, it uses the .mvn folder of base, the folder whose .mvn the
// Maven that runs reads (metadata.MavenBaseDir, also for its maven.config
// and jvm.config, #179), or with base "" the nearest directory at or above
// root that has one. mavenVersion is the version of the Maven that runs the
// build, "" if not known (taken as a current one): a Maven older than
// extensionsMaven ignores the file, and warning then says so.
func coreExtensions(root, base, mavenVersion string) (deps []model.Dependency, warning string, err error) {
	dir := root
	for base == "" {
		if info, err := os.Stat(filepath.Join(dir, ".mvn")); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, "", nil
		}
		dir = parent
	}
	if base != "" {
		dir = base
	}
	file := filepath.Join(dir, ".mvn", "extensions.xml")
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if mavenVersion != "" && version.Compare(mavenVersion, extensionsMaven) < 0 {
		return nil, fmt.Sprintf("%s not reported: Maven %s does not read it (Maven %s and later do)", file, mavenVersion, extensionsMaven), nil
	}
	var doc struct {
		Extensions []entry `xml:"extension"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, "", fmt.Errorf("%s: %w", file, err)
	}
	for _, e := range doc.Extensions {
		d := model.Dependency{
			Group:    strings.TrimSpace(e.Group),
			Artifact: strings.TrimSpace(e.Artifact),
			Version:  strings.TrimSpace(e.Version),
			Kind:     model.KindBuildDep,
			Source:   &model.Source{File: file, Line: e.pos.startLine(data)},
		}
		switch {
		case strings.Contains(d.Group+d.Artifact+d.Version, "${"):
			d.UncheckedReason = "Maven property in .mvn/extensions.xml"
		case d.Version == "":
			d.UncheckedReason = "extension has no version"
		}
		deps = append(deps, d)
	}
	return deps, "", nil
}
