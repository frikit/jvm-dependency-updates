package gradle

import (
	"cmp"
	"encoding/json"
	"errors"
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
	data, err := os.ReadFile(file) // written by jvmup.init.gradle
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

// dir is the build's settings directory, by which its includer and
// Gradle's started-<hash>.json name it.
func (e *buildExport) dir() string {
	if e.extras.SettingsDir != "" {
		return e.extras.SettingsDir
	}
	return e.project.Root
}

// readDir lists a folder: os.ReadDir, which tests replace.
var readDir = os.ReadDir

// errListing is the error of matchingFiles for a folder it could not list
// whole.
var errListing = errors.New("list jvmup's Gradle export folder")

// matchingFiles returns the files in dir whose names match pattern, in
// name order. It lists dir by name: dir may hold characters that
// filepath.Glob reads as a pattern (a TMPDIR with [ or ]). When dir cannot
// be listed, or only in part, the error says so, and files are those of
// the part that was: a caller must not take them for all there are.
func matchingFiles(dir, pattern string) ([]string, error) {
	entries, err := readDir(dir)
	var files []string
	for _, e := range entries {
		if ok, _ := filepath.Match(pattern, e.Name()); ok {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", errListing, err)
		// The main build's file (credentials.json for credentials*.json) is
		// looked for by name; the others' names hold a hash.
		if !strings.Contains(pattern, "-*") {
			file := filepath.Join(dir, strings.Replace(pattern, "*", "", 1))
			if _, statErr := os.Stat(file); statErr == nil && !slices.Contains(files, file) {
				files = append(files, file)
				slices.Sort(files)
			}
		}
	}
	return files, err
}

// readExports reads the main build's export and those of the nested builds
// beside it. A folder that cannot be listed fails it: the nested builds'
// modules would be left out.
func readExports(output string) (*buildExport, []*buildExport, error) {
	main, err := readExport(output)
	if err != nil {
		return nil, nil, err
	}
	files, err := matchingFiles(filepath.Dir(output), "nested-*.json")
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

// unreportedBuilds returns the directories of the included builds and
// buildSrc that Gradle started to configure (the init script wrote
// started-<hash>.json in dir, with the build's settings directory) and
// that wrote no export: when Gradle failed, those had not reported their
// credentials. names are those of them that did not finish without a
// failure of their own (finished-<hash>.json): a build whose settings had
// run when another build of the tree failed is masked too, but the note
// does not name it. An included build is named as the main build's export
// names it, else after its directory. When dir cannot be listed, or only
// in part, err says so, and dirs are those of the builds found: which
// builds reported is then not known.
func unreportedBuilds(dir string) (names, dirs []string, err error) {
	var exported, finished []string
	nestedFiles, err1 := matchingFiles(dir, "nested-*.json")
	for _, file := range nestedFiles {
		if e, err := readExport(file); err == nil {
			exported = append(exported, e.dir())
		}
	}
	finishedFiles, err2 := matchingFiles(dir, "finished-*.json")
	for _, file := range finishedFiles {
		if d := markerDir(file); d != "" {
			finished = append(finished, d)
		}
	}
	files, err3 := matchingFiles(dir, "started-*.json")
	err = cmp.Or(err1, err2, err3)
	if len(files) == 0 {
		return nil, nil, err
	}
	var included []includedBuild
	if main, err := readExport(filepath.Join(dir, "model.json")); err == nil {
		included = main.extras.IncludedBuilds
	}
	for _, file := range files {
		started := markerDir(file)
		if started == "" || slices.ContainsFunc(exported, func(d string) bool { return samePath(d, started) }) {
			continue
		}
		dirs = append(dirs, started)
		if slices.ContainsFunc(finished, func(d string) bool { return samePath(d, started) }) {
			continue
		}
		name := "included build " + filepath.Base(started)
		if i := slices.IndexFunc(included, func(b includedBuild) bool { return samePath(b.Dir, started) }); i >= 0 {
			name = "included build " + included[i].Name
		} else if filepath.Base(started) == "buildSrc" {
			name = "buildSrc"
		}
		names = append(names, name)
	}
	return names, dirs, err
}

// startedBuilds returns the directories of every build that Gradle
// started to configure (started-<hash>.json in dir), of the files listed.
func startedBuilds(dir string) []string {
	files, _ := matchingFiles(dir, "started-*.json")
	var dirs []string
	for _, file := range files {
		if d := markerDir(file); d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// markerDir reads the directory that a started- or finished-<hash>.json
// file names, "" when it cannot.
func markerDir(file string) string {
	var marker struct{ Dir string }
	if data, err := os.ReadFile(file); err != nil || json.Unmarshal(data, &marker) != nil {
		return ""
	}
	return marker.Dir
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
			if samePath(e.dir(), filepath.Join(parent.dir(), "buildSrc")) {
				e.path = parent.path + ":buildSrc"
			} else if j := slices.IndexFunc(parent.extras.IncludedBuilds, func(b includedBuild) bool {
				return samePath(b.Dir, e.dir())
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
		e.path = ":" + filepath.Base(e.dir())
	}
	slices.SortStableFunc(nested, func(a, b *buildExport) int { return strings.Compare(a.path, b.path) })
}

// buildscriptModule ends the name of the module that holds a project's
// buildscript classpath, after the project's path, when its repositories are
// not the plugin repositories (jvmup.init.gradle).
const buildscriptModule = " (buildscript)"

// mergeNested adds the nested builds' modules after the main build's,
// marks dependencies that an included build provides, and warns about
// included builds that wrote no export.
func mergeNested(main *buildExport, nested []*buildExport) {
	assignBuildPaths(main, nested)
	p := main.project
	exported := map[string]bool{filepath.Clean(main.dir()): true}
	provided := map[string]string{}
	for _, e := range nested {
		exported[filepath.Clean(e.dir())] = true
		if strings.HasSuffix(e.path, ":buildSrc") {
			continue
		}
		for _, m := range e.extras.Modules {
			if m.Coordinates != "" && !strings.HasPrefix(m.Coordinates, ":") && provided[m.Coordinates] == "" {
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
			if rest := strings.TrimPrefix(m.Name, ":"); rest == "" || rest == buildscriptModule {
				// The root project, or its buildscript classpath.
				m.Name = e.path + rest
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
