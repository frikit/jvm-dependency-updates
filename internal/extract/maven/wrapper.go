package maven

import (
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvmup/internal/model"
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
		Group: "org.apache.maven", Artifact: "apache-maven", Kind: model.KindBuildDep, Scope: "compile",
		Source: &model.Source{File: file, Line: 1}, Unchecked: "Maven wrapper has no distributionUrl",
	}
	// A Java property can span multiple physical lines. Its source is the key's line.
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		firstLine := i + 1
		line := strings.TrimLeft(strings.TrimSuffix(lines[i], "\r"), " \t\f")
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		for i+1 < len(lines) && (len(line)-len(strings.TrimRight(line, `\`)))%2 == 1 {
			i++
			line = line[:len(line)-1] + strings.TrimLeft(strings.TrimSuffix(lines[i], "\r"), " \t\f")
		}
		sep := strings.IndexAny(line, " \t:=")
		if sep < 0 || line[:sep] != "distributionUrl" {
			continue
		}
		value := strings.TrimSpace(line[sep:])
		if strings.HasPrefix(value, "=") || strings.HasPrefix(value, ":") {
			value = strings.TrimSpace(value[1:])
		}
		value = strings.ReplaceAll(value, `\:`, ":")
		d.Source.Line = firstLine
		d.Version = ""
		d.Unchecked = "cannot identify Maven version in wrapper distributionUrl"
		u, err := url.Parse(value)
		if err != nil {
			continue
		}
		if m := distributionName.FindStringSubmatch(path.Base(u.Path)); m != nil {
			d.Version = m[1]
			d.Unchecked = ""
		}
	}
	return d, nil
}
