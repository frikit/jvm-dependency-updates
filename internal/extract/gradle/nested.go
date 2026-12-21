package gradle

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// buildExport is the file one build of the build tree wrote: the main build's
// model.json or an included build's or buildSrc's nested-<hash>.json.
type buildExport struct {
	project *model.Project
	extras  exportExtras
	// path is the build's path in the build tree, as Gradle prints it in task
	// paths: "" for the main build, ":build-logic", ":libs-build:buildSrc".
	path string
}

func readExport(file string) (*buildExport, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read Gradle export: %w", err)
	}
	p, err := parseModel(data)
	if err != nil {
		return nil, err
	}
	e := &buildExport{project: p}
	if err := json.Unmarshal(data, &e.extras); err != nil {
		return nil, fmt.Errorf("decode Gradle export: %w", err)
	}
	return e, nil
}

// readExports reads the main build's export and those of the nested builds
// in dir, ordered by build path.
func readExports(output string) (*buildExport, []*buildExport, error) {
	main, err := readExport(output)
	if err != nil {
		return nil, nil, err
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(output), "nested-*.json"))
	if err != nil {
		return nil, nil, err
	}
	var nested []*buildExport
	for _, file := range files {
		e, err := readExport(file)
		if err != nil {
			return nil, nil, err
		}
		nested = append(nested, e)
	}
	return main, nested, nil
}

// unreportedBuilds returns the names and directories of the included
// builds and buildSrc that Gradle started to configure (the init script
// wrote started-<hash>.json in dir) and that wrote no export: when Gradle
// failed, those had not reported their credentials. An included build is
// named as the main build's export names it, else after its directory.
func unreportedBuilds(dir string) (names, dirs []string) {
	// By name: dir may hold characters that filepath.Glob reads as a
	// pattern.
	entries, _ := os.ReadDir(dir)
	var files, exported []string
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "started-") && strings.HasSuffix(name, ".json"):
			files = append(files, filepath.Join(dir, name))
		case strings.HasPrefix(name, "nested-") && strings.HasSuffix(name, ".json"):
			if e, err := readExport(filepath.Join(dir, name)); err == nil {
				exported = append(exported, e.project.Root)
			}
		}
	}
	if len(files) == 0 {
		return nil, nil
	}
	var included []includedBuild
	if main, err := readExport(filepath.Join(dir, "model.json")); err == nil {
		included = main.extras.IncludedBuilds
	}
	for _, file := range files {
		var started struct{ Dir string }
		if data, err := os.ReadFile(file); err != nil || json.Unmarshal(data, &started) != nil || started.Dir == "" {
			continue
		}
		if slices.ContainsFunc(exported, func(root string) bool { return samePath(root, started.Dir) }) {
			continue
		}
		name := "included build " + filepath.Base(started.Dir)
		if i := slices.IndexFunc(included, func(b includedBuild) bool { return samePath(b.Dir, started.Dir) }); i >= 0 {
			name = "included build " + included[i].Name
		} else if filepath.Base(started.Dir) == "buildSrc" {
			name = "buildSrc"
		}
		names, dirs = append(names, name), append(dirs, started.Dir)
	}
	return names, dirs
}

// samePath compares directories as Gradle reported them.
func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

// assignBuildPaths names nested builds after their place in the build tree:
// an included build gets its includer's path plus its name, buildSrc gets its
// owner's path plus ":buildSrc". Gradle rejects an included build named like a
// project of the main build, and buildSrc is a reserved project name, so the
// names cannot clash with the main build's modules. A build that cannot be
// placed is named after its directory.
func assignBuildPaths(main *buildExport, nested []*buildExport) {
	placed := []*buildExport{main}
	pending := slices.Clone(nested)
	for i := 0; i < len(placed) && len(pending) > 0; i++ {
		parent := placed[i]
		pending = slices.DeleteFunc(pending, func(e *buildExport) bool {
			if samePath(e.project.Root, filepath.Join(parent.project.Root, "buildSrc")) {
				e.path = parent.path + ":buildSrc"
			} else if j := slices.IndexFunc(parent.extras.IncludedBuilds, func(b includedBuild) bool {
				return samePath(b.Dir, e.project.Root)
			}); j >= 0 {
				e.path = parent.path + ":" + parent.extras.IncludedBuilds[j].Name
			} else {
				return false
			}
			placed = append(placed, e)
			return true
		})
	}
	for _, e := range pending {
		e.path = ":" + filepath.Base(e.project.Root)
	}
	slices.SortStableFunc(nested, func(a, b *buildExport) int { return strings.Compare(a.path, b.path) })
}

// mergeNested adds the nested builds' modules after the main build's,
// marks dependencies that an included build provides, and warns about
// included builds that wrote no export.
func mergeNested(main *buildExport, nested []*buildExport) {
	assignBuildPaths(main, nested)
	p := main.project
	exported := map[string]bool{filepath.Clean(p.Root): true}
	provided := map[string]string{}
	for _, e := range nested {
		exported[filepath.Clean(e.project.Root)] = true
		if strings.HasSuffix(e.path, ":buildSrc") {
			continue
		}
		for _, m := range e.extras.Modules {
			if !strings.HasPrefix(m.Coordinates, ":") && provided[m.Coordinates] == "" {
				provided[m.Coordinates] = e.path
			}
		}
	}
	for _, e := range append([]*buildExport{main}, nested...) {
		for _, b := range e.extras.IncludedBuilds {
			if !exported[filepath.Clean(b.Dir)] {
				exported[filepath.Clean(b.Dir)] = true
				p.Warnings = append(p.Warnings, fmt.Sprintf("Gradle included build %s (%s) was not configured; its dependencies are not reported", b.Name, b.Dir))
			}
		}
	}
	for _, e := range nested {
		for _, m := range e.project.Modules {
			if m.Name == ":" {
				m.Name = e.path
			} else {
				m.Name = e.path + m.Name
			}
			m.Build = e.path
			p.Modules = append(p.Modules, m)
		}
	}
	if len(provided) == 0 {
		return
	}
	for i := range p.Modules {
		// Substitution applies across the main build and its included builds.
		if strings.HasSuffix(p.Modules[i].Build, ":buildSrc") {
			continue
		}
		for j := range p.Modules[i].Dependencies {
			d := &p.Modules[i].Dependencies[j]
			// Versionless declarations stay managed, as before.
			if build := provided[d.Group+":"+d.Artifact]; build != "" && d.Version != "" && d.ManagedBy == "" &&
				d.Kind != model.KindPlugin && d.Kind != model.KindBuildDep && build != p.Modules[i].Build {
				d.UncheckedReason = "Built by included build " + build
			}
		}
	}
}
