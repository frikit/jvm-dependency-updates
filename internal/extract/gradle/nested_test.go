package gradle

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type testBuild struct {
	root     string
	settings string            // the settings directory, when it is not root
	included map[string]string // name -> directory
	modules  map[string]string // project path -> group:name
	deps     map[string][]string
}

// writeExport writes a build's export as the init script does.
func writeExport(t *testing.T, file string, b testBuild) {
	t.Helper()
	var included []map[string]string
	for name, dir := range b.included {
		included = append(included, map[string]string{"name": name, "dir": dir})
	}
	var modules []map[string]any
	paths := make([]string, 0, len(b.modules))
	for path := range b.modules {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		deps := []map[string]string{}
		for _, coordinate := range b.deps[path] {
			parts := strings.Split(coordinate, ":")
			deps = append(deps, map[string]string{"group": parts[0], "artifact": parts[1], "version": parts[2], "scope": "implementation"})
		}
		modules = append(modules, map[string]any{"name": path, "coordinates": b.modules[path], "dependencies": deps})
	}
	export := map[string]any{"schemaVersion": 1, "tool": "gradle", "root": b.root, "modules": modules, "includedBuilds": included}
	if b.settings != "" {
		export["settingsDir"] = b.settings
	}
	data, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMergeNested(t *testing.T) {
	root := filepath.FromSlash("/work/app")
	dir := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	shared := filepath.FromSlash("/work/shared")
	// A folder name that filepath.Glob would read as a pattern (#117).
	tmp := filepath.Join(t.TempDir(), "out[1]")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(tmp, "model.json")
	writeExport(t, output, testBuild{
		root: root,
		included: map[string]string{"build-logic": dir("build-logic"), "libs": dir("libs"), "shared": shared, "skipped": dir("skipped"),
			"moved": dir("moved")},
		modules: map[string]string{":": ":app", ":app": "com.example:app"},
		deps: map[string][]string{":app": {
			"com.example:core:1.0", "com.example:shared:2.0", "com.example:managed:", "org.example:other:1.0",
		}},
	})
	nested := map[string]testBuild{
		"a": {root: dir("libs"), included: map[string]string{"deep": dir("libs/deep")}, modules: map[string]string{":": "libs:libs", ":core": "com.example:core"},
			deps: map[string][]string{":core": {"com.example:shared:2.0"}}},
		"b": {root: dir("libs/deep"), modules: map[string]string{":": "deep:deep"}},
		"c": {root: dir("buildSrc"), modules: map[string]string{":": ":buildSrc"}, deps: map[string][]string{":": {"com.example:core:1.0"}}},
		// Its projects' buildscript classpaths are modules of their own (#267).
		"d": {root: dir("build-logic"), modules: map[string]string{":": ":build-logic", ": (buildscript)": "", ":lib (buildscript)": ""}},
		"e": {root: dir("libs/buildSrc"), modules: map[string]string{":": ":buildSrc"}},
		"f": {root: shared, modules: map[string]string{":": "com.example:shared"}},
		"g": {root: filepath.FromSlash("/elsewhere/orphan"), modules: map[string]string{":": "orphan:orphan"}},
		// Its settings script moves the root project (rootProject.projectDir
		// = file("core")): it is named and found by its settings directory,
		// as the includer names it (#117).
		"h": {root: dir("moved/core"), settings: dir("moved"), modules: map[string]string{":": "com.example:moved"}},
	}
	for name, b := range nested {
		writeExport(t, filepath.Join(tmp, "nested-"+name+".json"), b)
	}
	main, builds, err := readExports(output)
	if err != nil {
		t.Fatal(err)
	}
	mergeNested(main, builds)
	p := main.project

	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name+"="+m.Build)
	}
	want := []string{":=", ":app=", ":build-logic=:build-logic", ":build-logic (buildscript)=:build-logic", ":build-logic:lib (buildscript)=:build-logic", ":buildSrc=:buildSrc", ":libs=:libs", ":libs:core=:libs",
		":libs:buildSrc=:libs:buildSrc", ":libs:deep=:libs:deep", ":moved=:moved", ":orphan=:orphan", ":shared=:shared"}
	if !slices.Equal(names, want) {
		t.Errorf("modules\n got %v\nwant %v", names, want)
	}

	unchecked := map[string]string{}
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			unchecked[m.Name+" "+d.Artifact] = d.UncheckedReason
		}
	}
	for key, reason := range map[string]string{
		":app core":         "Built by included build :libs",
		":app shared":       "Built by included build :shared",
		":app managed":      "", // versionless: stays managed
		":app other":        "",
		":libs:core shared": "Built by included build :shared",
		":buildSrc core":    "", // buildSrc resolves its dependencies itself
	} {
		if unchecked[key] != reason {
			t.Errorf("%s: unchecked %q, want %q", key, unchecked[key], reason)
		}
	}

	wantWarning := fmt.Sprintf("Gradle included build skipped (%s) was not configured; its dependencies are not reported", dir("skipped"))
	if !slices.Equal(p.Warnings, []string{wantWarning}) {
		t.Errorf("warnings %q, want %q", p.Warnings, wantWarning)
	}
}

func TestMergeNestedWithoutNestedBuilds(t *testing.T) {
	output := filepath.Join(t.TempDir(), "model.json")
	writeExport(t, output, testBuild{root: filepath.FromSlash("/work/app"), modules: map[string]string{":": ":app"},
		deps: map[string][]string{":": {"g:a:1"}}})
	main, nested, err := readExports(output)
	if err != nil || len(nested) != 0 {
		t.Fatalf("nested %v, err %v", nested, err)
	}
	before, _ := json.Marshal(main.project)
	mergeNested(main, nested)
	after, _ := json.Marshal(main.project)
	if string(before) != string(after) {
		t.Errorf("model changed:\n%s\n%s", before, after)
	}
}

func TestReadExportsRejectsInvalidNestedExport(t *testing.T) {
	tmp := t.TempDir()
	output := filepath.Join(tmp, "model.json")
	writeExport(t, output, testBuild{root: filepath.FromSlash("/work/app"), modules: map[string]string{":": ":app"}})
	if err := os.WriteFile(filepath.Join(tmp, "nested-x.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readExports(output); err == nil {
		t.Error("accepted an invalid nested export")
	}
}

func TestCatalogSourcesOfNestedBuilds(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"gradle/libs.versions.toml":             "[libraries]\nshared = \"g:shared:1\"\nmain = \"g:main:1\"\n",
		"build-logic/gradle/libs.versions.toml": "[libraries]\n\nshared = \"g:shared:1\"\n",
	})
	dep := func(artifact string) model.Dependency {
		return model.Dependency{Group: "g", Artifact: artifact, Version: "1"}
	}
	p := &model.Project{Root: root, Modules: []model.Module{
		{Name: ":", Dependencies: []model.Dependency{dep("shared")}},
		{Name: ":build-logic", Build: ":build-logic", Dependencies: []model.Dependency{dep("shared"), dep("main")}},
	}}
	if err := addCatalogSources(p, map[string]string{":build-logic": filepath.Join(root, "build-logic")}); err != nil {
		t.Fatal(err)
	}
	mainCatalog := filepath.Join(root, "gradle", "libs.versions.toml")
	logicCatalog := filepath.Join(root, "build-logic", "gradle", "libs.versions.toml")
	for _, tc := range []struct {
		d    model.Dependency
		file string
		line int
	}{
		{p.Modules[0].Dependencies[0], mainCatalog, 2},
		{p.Modules[1].Dependencies[0], logicCatalog, 3},
		{p.Modules[1].Dependencies[1], mainCatalog, 3},
	} {
		if tc.d.Source == nil || tc.d.Source.File != tc.file || tc.d.Source.Line != tc.line {
			t.Errorf("%s: source %+v, want %s:%d", tc.d.Artifact, tc.d.Source, tc.file, tc.line)
		}
	}
}

// The export folder is listed only in part: readExports fails rather than
// leave out nested builds, and unreportedBuilds and the readers of the
// credentials, masked values and problems say so, with what was found and
// the main build's file of each found by name (#130).
func TestPartlyListedExportFolder(t *testing.T) {
	tmp := t.TempDir()
	output := filepath.Join(tmp, "model.json")
	lib := filepath.FromSlash("/work/lib")
	writeExport(t, output, testBuild{root: filepath.FromSlash("/work/app"), modules: map[string]string{":": ":app"}})
	started, _ := json.Marshal(map[string]string{"dir": lib})
	writeFile(t, filepath.Join(tmp, "started-1.json"), string(started))
	writeFile(t, filepath.Join(tmp, "credentials.json"), `[{"id":"corp","url":"https://repo.example/m2","username":"u","password":"p4ssw0rd"}]`)
	// The main build's credentials.json is looked for by name.
	failListing(t, "credentials.json")
	if _, _, err := readExports(output); err == nil || !strings.Contains(err.Error(), "listing broke off") {
		t.Errorf("readExports: %v", err)
	}
	if _, dirs, err := unreportedBuilds(tmp); err == nil || !slices.Equal(dirs, []string{lib}) {
		t.Errorf("unreportedBuilds: %q, %v", dirs, err)
	}
	if dirs := startedBuilds(tmp); !slices.Equal(dirs, []string{lib}) {
		t.Errorf("startedBuilds: %q", dirs)
	}
	if entries, ok := readCredentials(tmp); ok || len(entries) != 1 {
		t.Errorf("readCredentials: %v, %v", entries, ok)
	}
	if _, ok := readSecrets(tmp); ok {
		t.Error("readSecrets: ok")
	}
	if _, ok := readMasked(tmp); ok {
		t.Error("readMasked: ok")
	}
	want := []string{"the problems Gradle 8.5 had reading repository credentials could not be read"}
	if got := problemWarnings(tmp, "8.5"); !slices.Equal(got, want) {
		t.Errorf("problemWarnings: %q", got)
	}
}
