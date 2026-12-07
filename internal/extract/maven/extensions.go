package maven

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// coreExtensions reads the build extensions in .mvn/extensions.xml. Maven
// loads them before it reads any POM, so they are not in the effective POM.
// Like Maven, it uses the .mvn directory of the nearest directory at or above
// root that has one.
func coreExtensions(root string) ([]model.Dependency, error) {
	dir := root
	for {
		if info, err := os.Stat(filepath.Join(dir, ".mvn")); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, nil
		}
		dir = parent
	}
	file := filepath.Join(dir, ".mvn", "extensions.xml")
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Extensions []entry `xml:"extension"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var deps []model.Dependency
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
	return deps, nil
}
