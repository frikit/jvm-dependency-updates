package gradle

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

type catalogCoordinate struct {
	group, artifact, version string
	plugin                   bool
}

func catalogKey(d model.Dependency) catalogCoordinate {
	return catalogCoordinate{d.Group, d.Artifact, d.Version, d.Kind == model.KindPlugin}
}

type catalogFile struct {
	file  string
	lines map[catalogCoordinate]int
}

func readCatalog(root string) (*catalogFile, error) {
	file := filepath.Join(root, "gradle", "libs.versions.toml")
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &catalogFile{file, catalogLines(string(data))}, nil
}

// addCatalogSources points dependencies at their line in gradle/libs.versions.toml:
// that of the module's own build first, then the main build's, which nested
// builds often import.
func addCatalogSources(p *model.Project, buildRoots map[string]string) error {
	catalogs := map[string]*catalogFile{}
	for build, root := range buildRoots {
		c, err := readCatalog(root)
		if err != nil {
			return err
		}
		catalogs[build] = c
	}
	main, err := readCatalog(p.Root)
	if err != nil {
		return err
	}
	for _, m := range p.Modules {
		for i := range m.Dependencies {
			d := &m.Dependencies[i]
			for _, c := range []*catalogFile{catalogs[m.Build], main} {
				if c == nil {
					continue
				}
				if line := c.lines[catalogKey(*d)]; line != 0 {
					d.Source = &model.Source{File: c.file, Line: line}
					break
				}
			}
		}
	}
	return nil
}

type catalogValue struct {
	text string
	line int
}

type catalogEntry map[string]catalogValue

func (e catalogEntry) first(keys ...string) catalogValue {
	for _, key := range keys {
		if v := e[key]; v.text != "" {
			return v
		}
	}
	return catalogValue{}
}

// Gradle already validated the catalog. Index string assignments for source
// locations only. Keep quoted values intact, including ranges and comments.
var catalogToken = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'[^']*'|#[^\n]*|[\w-]+|[^\s]`)

func unquote(s string) string {
	if strings.HasPrefix(s, "'") {
		return strings.Trim(s, "'")
	}
	if strings.HasPrefix(s, `"`) {
		v, _ := strconv.Unquote(s)
		return v
	}
	return s
}

func catalogPath(tokens []string) []string {
	var path []string
	for _, token := range tokens {
		if token != "." {
			path = append(path, unquote(token))
		}
	}
	return path
}

// Walk dotted keys and inline tables on one line. Non-string values (such
// as a list of rejected versions) do not supply a dependency coordinate.
func catalogAssignments(tokens []string, path []string, record func([]string, string)) []string {
	for len(tokens) > 0 {
		switch tokens[0] {
		case "}":
			return tokens[1:]
		case ",":
			tokens = tokens[1:]
			continue
		}
		eq := slices.Index(tokens, "=")
		if eq < 1 || eq+1 >= len(tokens) {
			break
		}
		key := append(path, catalogPath(tokens[:eq])...)
		value := tokens[eq+1]
		tokens = tokens[eq+2:]
		switch value {
		case "{":
			tokens = catalogAssignments(tokens, key, record)
		case "[":
			end := slices.Index(tokens, "]")
			if end < 0 {
				return nil
			}
			tokens = tokens[end+1:]
		default:
			if value[0] == '"' || value[0] == '\'' {
				record(key, unquote(value))
			}
		}
	}
	return nil
}

type catalogAlias struct{ section, name string }

func readCatalogEntries(data string) map[catalogAlias]catalogEntry {
	entries := make(map[catalogAlias]catalogEntry)
	var section []string
	for i, line := range strings.Split(data, "\n") {
		tokens := catalogToken.FindAllString(line, -1)
		if n := len(tokens); n > 0 && tokens[n-1][0] == '#' {
			tokens = tokens[:n-1]
		}
		if len(tokens) == 0 {
			continue
		}
		if tokens[0] == "[" && tokens[len(tokens)-1] == "]" {
			section = catalogPath(tokens[1 : len(tokens)-1])
			continue
		}
		catalogAssignments(tokens, section, func(path []string, value string) {
			if len(path) < 2 {
				return
			}
			a := catalogAlias{path[0], path[1]}
			if entries[a] == nil {
				entries[a] = catalogEntry{}
			}
			entries[a][strings.Join(path[2:], ".")] = catalogValue{value, i + 1}
		})
	}
	return entries
}

func catalogLines(data string) map[catalogCoordinate]int {
	entries := readCatalogEntries(data)
	lines := make(map[catalogCoordinate]int)
	for a, e := range entries {
		if a.section != "libraries" && a.section != "plugins" {
			continue
		}
		key := catalogCoordinate{plugin: a.section == "plugins"}
		v := e.first("version", "version.strictly", "version.require", "version.prefer")
		if ref := e["version.ref"].text; ref != "" {
			v = entries[catalogAlias{"versions", ref}].first("", "strictly", "require", "prefer")
		}
		coordinate := e["module"].text
		if key.plugin {
			coordinate = e["id"].text
		}
		if shorthand := e[""]; shorthand.text != "" {
			cut := strings.LastIndexByte(shorthand.text, ':')
			if cut < 0 {
				continue
			}
			coordinate = shorthand.text[:cut]
			v = catalogValue{shorthand.text[cut+1:], shorthand.line}
		}
		if key.plugin {
			key.group, key.artifact = coordinate, coordinate+".gradle.plugin"
		} else if coordinate != "" {
			key.group, key.artifact, _ = strings.Cut(coordinate, ":")
		} else {
			key.group, key.artifact = e["group"].text, e["name"].text
		}
		// Gradle's strict shorthand is "strict!!preferred".
		key.version, _, _ = strings.Cut(v.text, "!!")
		if key.group != "" && key.artifact != "" && key.version != "" && (lines[key] == 0 || v.line < lines[key]) {
			lines[key] = v.line
		}
	}
	return lines
}
