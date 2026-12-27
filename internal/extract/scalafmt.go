package extract

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// ScalafmtConf is the scalafmt configuration file in a build root.
const ScalafmtConf = ".scalafmt.conf"

// Scalafmt reads the top-level `version` of root/.scalafmt.conf and returns
// it as the scalafmt-core dependency scalafmt downloads for that version.
// It returns nil and no warning when the file does not exist, and nil and a
// warning when the file cannot be read or sets no version.
func Scalafmt(root string) (*model.Dependency, string) {
	file := filepath.Join(root, ScalafmtConf)
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, fmt.Sprintf("%s: %v; the scalafmt version is not checked", file, err)
	}
	version, line, ok := scalafmtVersion(string(data))
	if !ok {
		return nil, fmt.Sprintf("%s sets no version; the scalafmt version is not checked", file)
	}
	d := &model.Dependency{
		Group: "org.scalameta", Artifact: "scalafmt-core_2.13", Name: "scalafmt", Version: version,
		Kind: model.KindBuildDep, Source: &model.Source{File: file, Line: line},
	}
	switch {
	case strings.Contains(version, "${"):
		d.UncheckedReason = "scalafmt version is a substitution"
	case version == "":
		d.UncheckedReason = "scalafmt version is empty"
	}
	return d, ""
}

// AddScalafmt adds the scalafmt version of root to the module named module,
// creating that module with repos when the project has none of that name.
// A warning goes to the project's warnings.
func AddScalafmt(p *model.Project, root, module string, repos []model.Repository) {
	d, warning := Scalafmt(root)
	if warning != "" {
		p.Warnings = append(p.Warnings, warning)
	}
	if d == nil {
		return
	}
	for i := range p.Modules {
		if p.Modules[i].Name == module {
			p.Modules[i].Dependencies = append(p.Modules[i].Dependencies, *d)
			return
		}
	}
	p.Modules = append(p.Modules, model.Module{Name: module, Dependencies: []model.Dependency{*d}, Repositories: repos})
}

// scalafmtVersion finds the last top-level `version = "x"` (or `version: x`)
// of a HOCON file and its 1-based line. Keys inside objects, comments and
// other keys are skipped.
func scalafmtVersion(src string) (version string, line int, ok bool) {
	depth := 0
	for i, raw := range strings.Split(src, "\n") {
		text := strings.TrimSuffix(raw, "\r")
		if depth == 0 {
			if v, found := versionValue(text); found {
				version, line, ok = v, i+1, true
			}
		}
		depth += braceDelta(text)
		if depth < 0 {
			depth = 0
		}
	}
	return version, line, ok
}

// versionValue parses one line of the form `version = value`.
func versionValue(text string) (string, bool) {
	s := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(s, `"version"`):
		s = s[len(`"version"`):]
	case strings.HasPrefix(s, "version"):
		s = s[len("version"):]
	default:
		return "", false
	}
	s = strings.TrimLeft(s, " \t")
	if s == "" || (s[0] != '=' && s[0] != ':') {
		return "", false // another key, such as versionOverride
	}
	s = strings.TrimSpace(s[1:])
	if strings.HasPrefix(s, `"`) {
		end := strings.Index(s[1:], `"`)
		if end < 0 {
			return "", false
		}
		return s[1 : 1+end], true
	}
	if strings.HasPrefix(s, "${") {
		if i := strings.Index(s, "}"); i >= 0 {
			return s[:i+1], true
		}
		return s, true
	}
	end := len(s)
	for _, stop := range []string{"#", "//", ",", " ", "\t"} {
		if i := strings.Index(s, stop); i >= 0 && i < end {
			end = i
		}
	}
	return s[:end], true
}

// braceDelta counts object braces outside strings and comments.
func braceDelta(text string) int {
	n := 0
	quoted := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quoted:
			if c == '\\' {
				i++
			} else if c == '"' {
				quoted = false
			}
		case c == '"':
			quoted = true
		case c == '#' || (c == '/' && i+1 < len(text) && text[i+1] == '/'):
			return n
		case c == '$' && i+1 < len(text) && text[i+1] == '{':
			if end := strings.IndexByte(text[i:], '}'); end >= 0 {
				i += end
			}
		case c == '{':
			n++
		case c == '}':
			n--
		}
	}
	return n
}
