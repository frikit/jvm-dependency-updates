package amper

import (
	"errors"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// library is one [libraries] entry of the project catalog, with the line
// its version is declared on.
type library struct {
	group, artifact, version string
	file                     string
	line                     int
}

// readCatalog reads the project catalog, libs.versions.toml in the root or
// in gradle/. Only [versions] and [libraries] are used, as in the Kotlin
// Toolchain. Keys are returned in accessor form: ktor-client_core is
// ktor.client.core.
func readCatalog(root string) (map[string]library, error) {
	for _, name := range []string{"libs.versions.toml", filepath.Join("gradle", "libs.versions.toml")} {
		file := filepath.Join(root, name)
		data, err := readfile.Read(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return catalogLibraries(file, string(data)), nil
	}
	return nil, nil
}

func accessor(alias string) string {
	return strings.NewReplacer("-", ".", "_", ".").Replace(alias)
}

func catalogLibraries(file, data string) map[string]library {
	entries := readCatalogEntries(data)
	libs := make(map[string]library)
	for a, e := range entries {
		if a.section != "libraries" {
			continue
		}
		lib := library{file: file}
		v := e.first("version", "version.strictly", "version.require", "version.prefer")
		if ref := e["version.ref"].text; ref != "" {
			v = entries[catalogAlias{"versions", ref}].first("", "strictly", "require", "prefer")
		}
		coordinate := e["module"]
		if shorthand := e[""]; shorthand.text != "" {
			coordinate = shorthand
			if parts := strings.Split(shorthand.text, ":"); len(parts) == 3 {
				coordinate.text = parts[0] + ":" + parts[1]
				v = shorthand
				v.text = parts[2]
			}
		}
		if coordinate.text != "" {
			lib.group, lib.artifact, _ = strings.Cut(coordinate.text, ":")
			lib.line = coordinate.line
		} else {
			lib.group, lib.artifact, lib.line = e["group"].text, e["name"].text, e["group"].line
		}
		if v.text != "" {
			lib.version, lib.line = v.text, v.line
		}
		libs[accessor(a.name)] = lib
	}
	return libs
}

// The reader below is the part of the Gradle exporter's catalog indexer
// that collects string assignments per [section] and alias.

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

type catalogAlias struct{ section, name string }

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

// maxCatalogPath bounds the keys of nested inline tables. Each level copies
// the path, so without a bound a line of a few kilobytes of { took
// quadratic time and memory.
const maxCatalogPath = 32

func catalogAssignments(tokens []string, path []string, record func([]string, string)) []string {
	if len(path) > maxCatalogPath {
		return nil
	}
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
		key := append(slices.Clone(path), catalogPath(tokens[:eq])...)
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
