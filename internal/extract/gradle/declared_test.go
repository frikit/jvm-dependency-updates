package gradle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPluginTool(t *testing.T) {
	words := buildWords{whole: map[string]bool{}, parts: map[string]bool{}}
	for _, token := range []string{"implementation", "detekt-formatting", "configurations.detektPlugins", "org.ow2.asm"} {
		words.whole[token] = true
		for _, part := range strings.Split(token, ".") {
			words.parts[part] = true
		}
	}
	for _, tc := range []struct {
		name      string
		dep       model.Dependency
		sourceSet bool
		drop      bool
	}{
		{"configuration named", model.Dependency{Artifact: "guava", Scope: "implementation"}, false, false},
		{"artifact named", model.Dependency{Artifact: "detekt-formatting", Scope: "detektPlugins2"}, false, false},
		{"configuration named after a dot", model.Dependency{Artifact: "x", Scope: "detektPlugins"}, false, false},
		{"one of several configurations named", model.Dependency{Artifact: "x", Scope: "koverJvmAgent,implementation"}, false, false},
		{"source set configuration", model.Dependency{Artifact: "junit-jupiter", Scope: "testImplementation"}, true, false},
		{"plugin", model.Dependency{Artifact: "x.gradle.plugin", Scope: "plugins", Kind: model.KindPlugin}, false, false},
		{"buildscript classpath", model.Dependency{Artifact: "x", Scope: "classpath", Kind: model.KindBuildDep}, false, false},
		{"no scope", model.Dependency{Artifact: "x"}, false, false},
		{"group named, artifact not", model.Dependency{Group: "org.ow2.asm", Artifact: "asm", Scope: "bcv-rt-jvm-cp"}, false, true},
		{"plugin tool", model.Dependency{Artifact: "kover-jvm-agent", Scope: "koverJvmAgent,koverJvmReporter"}, false, true},
		{"versionless plugin tool", model.Dependency{Artifact: "dokka-base", Scope: "dokkaHtmlPlugin", ManagedBy: "dependencyManagement"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := words.pluginTool(tc.dep, tc.sourceSet); got != tc.drop {
				t.Errorf("pluginTool(%+v) = %v, want %v", tc.dep, got, tc.drop)
			}
		})
	}
	empty := buildWords{whole: map[string]bool{}, parts: map[string]bool{}}
	if empty.pluginTool(model.Dependency{Artifact: "x", Scope: "y"}, false) {
		t.Error("dropped a dependency although no build file was read")
	}
}

func TestReadBuildWords(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFiles(t, root, map[string]string{
		"settings.gradle.kts":                        `include("app")`,
		"build.gradle.kts":                           `plugins { id("root-plugin") }`,
		"gradle/libs.versions.toml":                  `cat = { module = "g:catalog-lib", version = "1" }`,
		"app/build.gradle.kts":                       `dependencies { appScope("g:app-lib:1") }`,
		"app/src/main/kotlin/App.kt":                 `val appSource = "app-source"`,
		"app/build/generated.gradle.kts":             `generatedScope`,
		".gradle/cache.kts":                          `cacheScope`,
		"buildSrc/build.gradle.kts":                  `plugins { "kotlin-dsl" }`,
		"buildSrc/src/main/kotlin/Conv.kt":           `project.dependencies.add("buildSrcScope", "g:buildsrc-lib:1")`,
		"build-logic/settings.gradle.kts":            `rootProject.name = "build-logic"`,
		"build-logic/src/main/java/Conv.java":        `class Conv { String s = "configurations.logicScope"; }`,
		"build-logic/conventions/src/main/Plugin.kt": `val logic = "logic-lib"`,
		"build-logic/conventions/build/Generated.kt": `generated-logic`,
		"README.md":                                   `readme-word`,
		"app/src/main/resources/large.kts":            strings.Repeat("x", maxBuildFile+1),
		"app/src/main/resources/small.kts":            `resource-script`,
		"app/src/main/resources/not-a-build-file.txt": `text-word`,
	})
	writeFiles(t, outside, map[string]string{
		"build.gradle":            `dependencies { flatScope 'g:flat-lib:1' }`,
		"src/main/kotlin/Flat.kt": `val flatSource = "flat-source"`,
	})
	shared := t.TempDir()
	writeFiles(t, shared, map[string]string{
		"settings.gradle.kts":              `rootProject.name = "shared"`,
		"src/main/kotlin/SharedPlugin.kt":  `val shared = "shared-source"`,
		"build/classes/Generated.kt":       `shared-generated`,
		"buildSrc/src/main/kotlin/Deep.kt": `val deep = "deep-source"`,
	})
	w, err := readBuildWords([]buildDir{{path: root}, {path: outside}, {path: root}, {path: shared, nested: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"include", "catalog-lib", "app-lib", "appScope", "buildSrcScope", "buildsrc-lib", "logic-lib", "resource-script", "flatScope", "flat-lib", "configurations.logicScope", "shared-source", "deep-source"} {
		if !w.whole[word] {
			t.Errorf("missing word %q", word)
		}
	}
	if !w.parts["logicScope"] {
		t.Error("missing dot-separated part logicScope")
	}
	for _, word := range []string{"app-source", "flat-source", "shared-generated", "generatedScope", "cacheScope", "generated-logic", "readme-word", "text-word", strings.Repeat("x", maxBuildFile+1)} {
		if w.whole[word] {
			t.Errorf("unexpected word %q", word)
		}
	}
	if _, err := readBuildWords([]buildDir{{path: filepath.Join(root, "missing")}}); err == nil {
		t.Error("no error for a missing build directory")
	}
	if _, err := readBuildWords([]buildDir{{path: root}, {path: filepath.Join(root, "missing")}}); err != nil {
		t.Errorf("error for a missing extra directory: %v", err)
	}
}

// A folder build below a project's src is a package, not output; that of a
// project somewhere below a src is output (#289).
func TestReadBuildWordsPackageBuild(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"settings.gradle.kts": ``,
		"buildSrc/src/main/kotlin/com/example/build/QualityPlugin.kt":     `quality-lib`,
		"buildSrc/src/main/kotlin/com/example/build/more/build/Deeper.kt": `deeper-lib`,
		"buildSrc/build/generated/Accessors.kt":                           `accessors`,
		"src/app/build.gradle":                                            `app-lib`,
		"src/app/build/generated.gradle":                                  `app-output`,
		"src/plain/build/generated.gradle":                                `plain-output`,
		"src/plain/deps.gradle":                                           `plain-lib`,
		"buildSrc/src/logic/settings.gradle":                              ``,
		"buildSrc/src/logic/build/Generated.kt":                           `logic-output`,
		"buildSrc/src/main/kotlin/.gradle/Cache.kt":                       `cache`,
	})
	// src/plain is a project without a build file.
	w, err := readBuildWords([]buildDir{{path: root}, {path: filepath.Join(root, "src", "plain")}})
	if err != nil {
		t.Fatal(err)
	}
	for word, want := range map[string]bool{
		"quality-lib": true, "deeper-lib": true, "app-lib": true, "plain-lib": true,
		"accessors": false, "app-output": false, "plain-output": false, "logic-output": false, "cache": false,
	} {
		if w.whole[word] != want {
			t.Errorf("%s read: %v, want %v", word, w.whole[word], want)
		}
	}
}

func TestDropPluginTools(t *testing.T) {
	root := t.TempDir()
	flat := t.TempDir()
	writeFiles(t, root, map[string]string{
		"settings.gradle": `includeFlat 'lib'`,
		"build.gradle":    `dependencies { implementation 'g:named:1' }`,
	})
	writeFiles(t, flat, map[string]string{"build.gradle": `dependencies { flatScope 'g:flat:1' }`})
	data, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "tool": "gradle", "root": root,
		"buildDirectories": []string{root, flat},
		"modules": []any{map[string]any{"name": ":", "dependencies": []any{
			map[string]any{"group": "g", "artifact": "named", "version": "1", "scope": "implementation"},
			map[string]any{"group": "org.ow2.asm", "artifact": "asm", "version": "9.6", "scope": "bcv-rt-jvm-cp"},
			map[string]any{"group": "g", "artifact": "suite", "version": "1", "scope": "testImplementation", "sourceSetScope": true},
			map[string]any{"group": "g", "artifact": "flat", "version": "1", "scope": "flatScope"},
			map[string]any{"group": "p", "artifact": "p.gradle.plugin", "version": "1", "scope": "plugins", "kind": "plugin"},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	e, err := readExport(file)
	if err != nil {
		t.Fatal(err)
	}
	words, err := readBuildWords([]buildDir{{path: root}, {path: flat}})
	if err != nil {
		t.Fatal(err)
	}
	p := e.project
	dropPluginTools(p, &e.extras, words)
	var got []string
	for _, d := range p.Modules[0].Dependencies {
		got = append(got, d.Artifact)
	}
	if strings.Join(got, " ") != "named suite flat p.gradle.plugin" {
		t.Errorf("kept %v", got)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, internal := range []string{"buildDirectories", "sourceSetScope"} {
		if strings.Contains(string(out), internal) {
			t.Errorf("model contains %s: %s", internal, out)
		}
	}
}
