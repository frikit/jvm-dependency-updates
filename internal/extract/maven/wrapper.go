package maven

import (
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

var distributionName = regexp.MustCompile(`^apache-maven-([0-9][A-Za-z0-9._+-]*)-bin\.(?:zip|tar\.gz)$`)

func wrapperDependency(root string) (*model.Dependency, error) {
	file := filepath.Join(root, ".mvn", "wrapper", "maven-wrapper.properties")
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := &model.Dependency{
		Group: "org.apache.maven", Artifact: "apache-maven", Kind: model.KindBuildDep,
		Source: &model.Source{File: file, Line: 1}, Unchecked: "Maven wrapper has no distributionUrl",
	}
	value, line, found := extract.Property(data, "distributionUrl")
	if !found {
		return d, nil
	}
	d.Source.Line = line
	d.Unchecked = "cannot identify Maven version in wrapper distributionUrl"
	if u, err := url.Parse(value); err == nil {
		if m := distributionName.FindStringSubmatch(path.Base(u.Path)); m != nil {
			d.Version = m[1]
			d.Unchecked = ""
		}
	}
	return d, nil
}
