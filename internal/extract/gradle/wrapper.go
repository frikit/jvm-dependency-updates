package gradle

import (
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// wrapperModuleName names the module that holds the Gradle wrapper version.
const wrapperModuleName = "gradle wrapper"

// Gradle distributions are not published to a Maven repository, but the
// Tooling API is released with every Gradle version under the same number.
var wrapperRepository = model.Repository{ID: "gradle-releases", URL: "https://repo.gradle.org/gradle/libs-releases", Layout: "maven"}

var distributionName = regexp.MustCompile(`^gradle-([0-9][A-Za-z0-9._+-]*)-(?:bin|all)\.zip$`)

// wrapperModule reads gradle/wrapper/gradle-wrapper.properties. It returns
// nil when the build has no wrapper.
func wrapperModule(root string) (*model.Module, error) {
	file := filepath.Join(root, "gradle", "wrapper", "gradle-wrapper.properties")
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := model.Dependency{
		Group: "org.gradle", Artifact: "gradle-tooling-api", Name: "gradle", Kind: model.KindBuildDep,
		Source: &model.Source{File: file, Line: 1}, UncheckedReason: "Gradle wrapper has no distributionUrl",
	}
	// The wrapper loads it from an InputStream: ISO-8859-1.
	if value, line, found := extract.Property([]byte(javaprops.Latin1(data)), "distributionUrl"); found {
		d.Source.Line = line
		d.UncheckedReason = "cannot identify Gradle version in wrapper distributionUrl"
		if u, err := url.Parse(value); err == nil {
			if m := distributionName.FindStringSubmatch(path.Base(u.Path)); m != nil {
				d.Version = m[1]
				d.UncheckedReason = ""
			}
		}
	}
	return &model.Module{
		Name:         wrapperModuleName,
		Dependencies: []model.Dependency{d},
		Repositories: []model.Repository{wrapperRepository},
	}, nil
}
