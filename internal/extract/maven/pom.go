package maven

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

type coordinate struct {
	Group    string `xml:"groupId"`
	Artifact string `xml:"artifactId"`
	Version  string `xml:"version"`
}

type entry struct {
	pos    position
	origin string // id of the POM that set the version (effective POM)
	// declared is where the entry itself was declared (effective POM);
	// artifactLine is the line of its <artifactId> (raw POM).
	declared     origin
	artifactLine int
	// execution is the execution id of an annotation processor path, empty
	// for the plugin's own configuration.
	execution string
	coordinate
	Scope      string `xml:"scope"`
	Type       string `xml:"type"`
	Classifier string `xml:"classifier"`
	// Deps are a plugin's <dependencies>; Paths are the annotationProcessorPaths
	// of its configuration and its executions' configurations.
	Deps, Paths []entry
}

type property struct {
	pos     position
	XMLName xml.Name
	Value   string `xml:",chardata"`
}

type repository struct {
	ID  string `xml:"id"`
	URL string `xml:"url"`
}

type pom struct {
	coordinate
	Parent     entry    `xml:"parent"`
	Modules    []string `xml:"modules>module"`
	Properties struct {
		Entries []property `xml:",any"`
	} `xml:"properties"`
	Dependencies       []entry      `xml:"dependencies>dependency"`
	Managed            []entry      `xml:"dependencyManagement>dependencies>dependency"`
	Plugins            []entry      `xml:"build>plugins>plugin"`
	ManagedPlugins     []entry      `xml:"build>pluginManagement>plugins>plugin"`
	Extensions         []entry      `xml:"build>extensions>extension"`
	Reporting          []entry      `xml:"reporting>plugins>plugin"`
	Repositories       []repository `xml:"repositories>repository"`
	PluginRepositories []repository `xml:"pluginRepositories>pluginRepository"`
	Profiles           []profile    `xml:"profiles>profile"`
}

// profile holds the declarations of a raw POM's profile. Maven merges the
// active ones into the effective POM.
type profile struct {
	ID             string  `xml:"id"`
	Dependencies   []entry `xml:"dependencies>dependency"`
	Managed        []entry `xml:"dependencyManagement>dependencies>dependency"`
	Plugins        []entry `xml:"build>plugins>plugin"`
	ManagedPlugins []entry `xml:"build>pluginManagement>plugins>plugin"`
	Reporting      []entry `xml:"reporting>plugins>plugin"`
}

func effectiveProjects(r io.Reader) ([]pom, error) {
	var document struct {
		XMLName xml.Name
		pom
		Projects []pom `xml:"project"`
	}
	if err := xml.NewDecoder(r).Decode(&document); err != nil {
		return nil, err
	}
	switch document.XMLName.Local {
	case "project":
		return []pom{document.pom}, nil
	case "projects":
		return document.Projects, nil
	default:
		return nil, fmt.Errorf("unexpected effective POM root <%s>", document.XMLName.Local)
	}
}

var expr = regexp.MustCompile(`\$\{([^{}]+)\}`)

type properties map[string]string

func (p pom) values() properties {
	values := properties{}
	for _, prop := range p.Properties.Entries {
		values[prop.XMLName.Local] = strings.TrimSpace(prop.Value)
	}
	values["project.groupId"] = p.Group
	values["project.artifactId"] = p.Artifact
	values["project.version"] = p.Version
	values["project.parent.groupId"] = p.Parent.Group
	values["project.parent.artifactId"] = p.Parent.Artifact
	values["project.parent.version"] = p.Parent.Version
	return values
}

func (v properties) expand(s string) string {
	return expr.ReplaceAllStringFunc(strings.TrimSpace(s), func(match string) string {
		if value, ok := v[match[2:len(match)-1]]; ok {
			return value
		}
		return match
	})
}

type modulePOM struct {
	path           string
	data           []byte
	raw, effective pom
	props          properties
}

// readProject reads the effective POM Maven wrote for the build in root.
// base is the folder whose .mvn that Maven reads (metadata.MavenBaseDir),
// "" for the nearest at or above root; known its version, "" if not known.
func readProject(root, base, known string, r io.Reader) (*model.Project, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	effective, err := effectiveProjects(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	candidates := make(map[string][]pom)
	local := make(map[coordinate]bool)
	for _, p := range effective {
		candidates[p.Artifact] = append(candidates[p.Artifact], p)
		local[p.coordinate] = true
	}
	project := &model.Project{Tool: "maven", Root: root, SchemaVersion: model.SchemaVersion}
	var modules []modulePOM
	byGAV := make(map[coordinate]modulePOM)
	var visit func(path string, top bool) error
	visit = func(path string, top bool) error {
		m, err := func() (modulePOM, error) {
			data, err := readfile.Read(path)
			if err != nil {
				return modulePOM{}, err
			}
			var raw pom
			if err := xml.Unmarshal(data, &raw); err != nil {
				return modulePOM{}, fmt.Errorf("%s: %w", path, err)
			}
			choices := candidates[strings.TrimSpace(raw.Artifact)]
			if strings.Contains(raw.Artifact, "${") {
				choices = effective
			}
			m, err := matchModule(path, raw, choices)
			m.data = data
			return m, err
		}()
		if err != nil {
			if top {
				return err
			}
			// Reactor projects left without a module POM are reported below.
			project.Warnings = append(project.Warnings, err.Error()+"; skipped")
			return nil
		}
		gav := m.effective.coordinate
		if _, seen := byGAV[gav]; seen {
			return fmt.Errorf("duplicate reactor module at %s", path)
		}
		modules = append(modules, m)
		byGAV[gav] = m
		// Modules of active profiles appear only in the effective <modules>.
		// Modules of inactive profiles are not in the reactor and are not followed.
		seen := map[string]bool{}
		for _, child := range slices.Concat(m.raw.Modules, m.effective.Modules) {
			childPath := filepath.Join(filepath.Dir(path), m.props.expand(child))
			if info, err := os.Stat(childPath); err == nil && info.IsDir() {
				childPath = filepath.Join(childPath, "pom.xml")
			}
			if seen[childPath] {
				continue
			}
			seen[childPath] = true
			if err := visit(childPath, false); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(filepath.Join(root, "pom.xml"), true); err != nil {
		return nil, err
	}
	for _, p := range effective {
		if _, ok := byGAV[p.coordinate]; !ok {
			project.Warnings = append(project.Warnings,
				fmt.Sprintf("Maven reactor project %s has no matching module POM; not exported", p.coordinate.id()))
		}
	}
	for _, m := range modules {
		project.Modules = append(project.Modules, m.export(local, byGAV))
	}
	wrapper, err := wrapperDependency(root, runtime.GOOS)
	if err != nil {
		return nil, err
	}
	if wrapper != nil {
		project.Modules[0].Dependencies = append(project.Modules[0].Dependencies, *wrapper)
	}
	project.ToolVersion = first(known, mavenVersion(data, runningWrapper(root, wrapper)))
	extensions, warning, err := coreExtensions(root, base, project.ToolVersion)
	if err != nil {
		return nil, err
	}
	if warning != "" {
		project.Warnings = append(project.Warnings, warning)
	}
	project.Modules[0].Dependencies = append(project.Modules[0].Dependencies, extensions...)
	return project, nil
}

// A version supplied via -Drevision can be absent from the effective properties.
// In that case group and artifact alone must identify a unique reactor project.
func matchModule(path string, raw pom, choices []pom) (modulePOM, error) {
	var matches []modulePOM
	for _, p := range choices {
		v := p.values()
		if p.Group != v.expand(first(raw.Group, raw.Parent.Group)) || p.Artifact != v.expand(raw.Artifact) {
			continue
		}
		version := v.expand(first(raw.Version, raw.Parent.Version))
		if p.Version == version || strings.Contains(version, "${") {
			matches = append(matches, modulePOM{path: path, raw: raw, effective: p, props: v})
		}
	}
	if len(matches) != 1 {
		return modulePOM{}, fmt.Errorf("%s (%s): expected one effective project, found %d", path, raw.Artifact, len(matches))
	}
	return matches[0], nil
}

func first(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return strings.TrimSpace(s)
}

func repositories(entries []repository) []model.Repository {
	var repos []model.Repository
	for _, r := range entries {
		repos = append(repos, model.Repository{ID: strings.TrimSpace(r.ID), URL: strings.TrimSpace(r.URL)})
	}
	return repos
}
