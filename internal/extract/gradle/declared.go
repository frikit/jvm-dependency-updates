package gradle

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// exportExtras holds what the init script writes next to the model for jvmup
// itself. It is read from the same JSON and never reaches the model.
type exportExtras struct {
	// BuildDirectories are the settings directory and every project directory.
	BuildDirectories []string `json:"buildDirectories"`
	// SettingsDir is the build's settings directory, which its includer's
	// IncludedBuilds and Gradle's started-<hash>.json name: its root
	// project may live elsewhere (rootProject.projectDir = file("core")).
	// When it is absent, the root project's directory stands for it.
	SettingsDir string `json:"settingsDir"`
	// IncludedBuilds are the builds this build includes, by name and directory.
	IncludedBuilds []includedBuild `json:"includedBuilds"`
	// ForcedBuilds are the included builds that only jvmup's request for
	// their :help task configures.
	ForcedBuilds []string       `json:"forcedBuilds"`
	Modules      []exportModule `json:"modules"`
}

// exportModule is what the init script writes for jvmup about one module,
// in the order of the model's modules.
type exportModule struct {
	// Coordinates are the project's group:name, which Gradle substitutes
	// for an external dependency when the build is included.
	Coordinates string `json:"coordinates"`
	// RefusedRepository fails the resolution of every dependency of the
	// project (markUnresolvable).
	RefusedRepository *refusedRepository `json:"refusedRepository"`
	// FailingRepositories are the repositories of the project's own list
	// that Gradle fails every request to (scopeFailingRepositories).
	FailingRepositories []failingRepository `json:"failingRepositories"`
	Dependencies        []struct {
		// SourceSetScope marks a dependency in a configuration of a Java or
		// Kotlin source set (implementation, testImplementation, ...).
		SourceSetScope bool `json:"sourceSetScope"`
	} `json:"dependencies"`
}

type includedBuild struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

// buildWords are the words written in a build's own files: build scripts,
// version catalogs and the sources of nested builds (buildSrc, included builds).
type buildWords struct {
	// whole holds tokens such as "detekt-formatting" or "org.ow2.asm".
	whole map[string]bool
	// parts adds the dot-separated pieces, so configurations.detektPlugins
	// names the configuration detektPlugins.
	parts map[string]bool
}

var wordToken = regexp.MustCompile(`[A-Za-z0-9_.~-]+`)

// maxBuildFile skips generated or vendored files that cannot be build logic.
const maxBuildFile = 1 << 20

// skippedDirs never hold build logic that Gradle reads; but build may be the
// package folder of a source, below a project's src.
var skippedDirs = map[string]bool{".git": true, ".gradle": true, "build": true, "node_modules": true, ".idea": true, ".kotlin": true}

func settingsFile(dir string) bool {
	return regularFile(filepath.Join(dir, "settings.gradle")) || regularFile(filepath.Join(dir, "settings.gradle.kts"))
}

func buildFile(dir string) bool {
	return regularFile(filepath.Join(dir, "build.gradle")) || regularFile(filepath.Join(dir, "build.gradle.kts"))
}

// buildDir is a directory with build files. Nested builds (buildSrc and
// included builds) also hold convention plugins, whose Kotlin, Java and Groovy
// sources declare dependencies, so those sources are read too.
type buildDir struct {
	path   string
	nested bool
}

// readBuildWords reads the build files below dirs. The first directory is the
// main build's root; it must exist. A directory below any of them with its own
// settings file, or named buildSrc, is a nested build.
func readBuildWords(dirs []buildDir) (buildWords, error) {
	w := buildWords{whole: map[string]bool{}, parts: map[string]bool{}}
	visited, projects := map[string]bool{}, map[string]bool{}
	for _, dir := range dirs {
		projects[filepath.Clean(dir.path)] = true
	}
	for i, dir := range dirs {
		top := filepath.Clean(dir.path)
		nested := map[string]bool{filepath.Dir(top): dir.nested}
		// sources are the folders in a project's src, up to a project of
		// its own, whose build folder is output again.
		sources := map[string]bool{}
		err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == top {
					return err
				}
				return nil
			}
			if d.IsDir() {
				inSources := sources[filepath.Dir(path)]
				if visited[path] || path != top && skippedDirs[d.Name()] && (d.Name() != "build" || !inSources) {
					return filepath.SkipDir
				}
				visited[path] = true
				sources[path] = path != top && (inSources || d.Name() == "src") && !projects[path] && !settingsFile(path) && !buildFile(path)
				nested[path] = nested[filepath.Dir(path)] || path != top && (d.Name() == "buildSrc" || settingsFile(path))
				return nil
			}
			switch filepath.Ext(path) {
			case ".gradle", ".kts", ".toml":
			case ".kt", ".java", ".groovy":
				if !nested[filepath.Dir(path)] {
					return nil
				}
			default:
				return nil
			}
			if info, err := d.Info(); err != nil || info.Size() > maxBuildFile {
				return nil
			}
			data, err := readfile.Read(path)
			if err != nil {
				return nil
			}
			for _, token := range wordToken.FindAllString(string(data), -1) {
				w.whole[token] = true
				for _, part := range strings.Split(token, ".") {
					w.parts[part] = true
				}
			}
			return nil
		})
		if err != nil && i == 0 {
			return w, err
		}
	}
	return w, nil
}

// pluginTool reports whether d is a dependency a plugin added to one of its
// own tool configurations, such as the asm of binary-compatibility-validator
// or Dokka's own plugins: no build file names its artifact or any of its
// configurations, and none of them belongs to a source set. Any mention keeps
// the dependency.
func (w buildWords) pluginTool(d model.Dependency, sourceSetScope bool) bool {
	if sourceSetScope || d.Kind == model.KindPlugin || d.Kind == model.KindBuildDep || d.Scope == "" || len(w.whole) == 0 {
		return false
	}
	if w.whole[d.Artifact] {
		return false
	}
	for _, scope := range strings.Split(d.Scope, ",") {
		if w.whole[scope] || w.parts[scope] {
			return false
		}
	}
	return true
}

// dropPluginTools removes the dependencies that plugins added to their own
// tool configurations.
func dropPluginTools(p *model.Project, extras *exportExtras, words buildWords) {
	for i := range p.Modules {
		m := &p.Modules[i]
		kept := m.Dependencies[:0]
		for j, d := range m.Dependencies {
			sourceSet := i < len(extras.Modules) && j < len(extras.Modules[i].Dependencies) && extras.Modules[i].Dependencies[j].SourceSetScope
			if !words.pluginTool(d, sourceSet) {
				kept = append(kept, d)
			}
		}
		m.Dependencies = kept
	}
}
