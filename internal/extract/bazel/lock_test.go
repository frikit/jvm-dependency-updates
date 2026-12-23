package bazel

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
)

// hash is a SHA-256 checksum, as registryFileHashes holds them: Bazel
// crashes at another value (#157).
const hash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// Module resolution can raise rules_jvm_external above the root's
// bazel_dep when another module asks for a later version; MODULE.bazel.lock
// records the version Bazel selected (checked with bazel mod graph on Bazel
// 7.1.2, 7.7.3, 8.9.0 and 9.3.3, the root asking for 6.7 and a
// local_path_override module for 7.1).
func TestLockedVersion(t *testing.T) {
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
bazel_dep(name = "dep", version = "1.0")
local_path_override(module_name = "dep", path = "dep")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	// The shapes of real lock files, trimmed.
	registry := func(selected ...string) string {
		var b strings.Builder
		b.WriteString(`{"lockFileVersion": 28, "registryFileHashes": {`)
		for _, v := range []string{"4.4.2", "6.7", "7.1"} {
			b.WriteString(`"https://bcr.bazel.build/modules/rules_jvm_external/` + v + `/MODULE.bazel": "` + hash + `", `)
		}
		for _, v := range selected {
			b.WriteString(`"https://registry.example/modules/rules_jvm_external/` + v + `/source.json": "` + hash + `", `)
		}
		b.WriteString(`"https://bcr.bazel.build/modules/bazel_skylib/1.8.1/source.json": "` + hash + `"}, "moduleExtensions": {}}`)
		return b.String()
	}
	const graph = `{"lockFileVersion": 6, "moduleDepGraph": {"<root>": {"name": "", "version": "", "deps": {"rules_jvm_external": "rules_jvm_external@7.1", "dep": "dep@_"}},
"rules_jvm_external@7.1": {"name": "rules_jvm_external", "version": "7.1"}, "rules_jvm_external@6.7": {"version": "6.7"}}}`
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	const depModule = "module(name = \"dep\", version = \"1.0\")\nbazel_dep(name = \"rules_jvm_external\", version = \"7.1\")\n"
	// Bazel 7.0 and 7.1 write the hashes of the MODULE.bazel files the
	// graph comes from (lock files 3 and 6, from Bazel 7.0.2 and 7.1.2).
	hashed := func(module, dep string) string {
		return strings.Replace(graph, `{"lockFileVersion": 6,`, `{"lockFileVersion": 6, "moduleFileHash": "`+sum(module)+`", "localOverrideHashes": {"bazel_tools": "1ae6", "dep": "`+sum(dep)+`"},`, 1)
	}
	for _, tc := range []struct {
		name, module, lock string
		want, warning      string
	}{
		{"no lock file", module, "", "6.7", ""},
		// A 7.2 or later lock records no module hashes, so jvmup cannot
		// tell a raise from another module from a stale selection: it
		// keeps the lock's version and says so.
		{"Bazel 7.2 and later: source.json", module, registry("7.1"), "7.1",
			"rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7: another module may ask for it, or the lock may predate a MODULE.bazel change; `bazel mod deps` refreshes the lock file after MODULE.bazel changes"},
		{"Bazel 7.2 and later: source.json of the bazel_dep's version", module, registry("6.7"), "6.7", ""},
		{"Bazel 7.0 and 7.1: moduleDepGraph", module, graph, "7.1", ""},
		{"Bazel 7.0 and 7.1: moduleDepGraph, up to date", module, hashed(module, depModule), "7.1", ""},
		// The dependency that raised it is gone: Bazel 7.1.2 resolves
		// again ("the root MODULE.bazel has been modified").
		{"Bazel 7.0 and 7.1: MODULE.bazel changed", strings.Replace(module, "bazel_dep(name = \"dep\"", "# bazel_dep(name = \"dep\"", 1), hashed(module, depModule), "6.7",
			"MODULE.bazel.lock is out of date (the root MODULE.bazel has been modified)"},
		{"Bazel 7.0 and 7.1: the override's MODULE.bazel changed", module, hashed(module, "module(name = \"dep\", version = \"1.0\")\n"), "6.7",
			"MODULE.bazel.lock is out of date (The MODULE.bazel file has changed for the overriden module: dep)"},
		// Other modules pull rules_jvm_external in: an empty MODULE.bazel
		// locks 4.4.2 on Bazel 7.7.3 and 6.3 on 8.9.0.
		{"a WORKSPACE build: no bazel_dep in the root", "", registry("6.3"), "5.3", ""},
		{"multiple_version_override: the lowest not below the root's", module, registry("6.2", "6.7", "7.1"), "6.7", ""},
		{"out of date", strings.Replace(module, `"6.7"`, `"7.2"`, 1), registry("7.1"), "7.2", "MODULE.bazel.lock selects rules_jvm_external 7.1, older than the bazel_dep's 7.2"},
		{"single_version_override wins", `single_version_override(module_name = "rules_jvm_external", version = "6.9")
` + module, registry("7.1"), "6.9", ""},
		{"archive_override: unknown", module + `archive_override(module_name = "rules_jvm_external", urls = ["https://example.com/rje.zip"])
`, registry("7.1"), "", ""},
		// Bazel takes lockFileVersion from the text: without it, the file
		// is of another schema, and Bazel does not parse it (#129).
		{"not JSON, without lockFileVersion", module, "{", "6.7", "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion -1, not 28)"},
		// Valid JSON of a shape jvmup cannot read: Bazel reads it, or
		// stops, but jvmup cannot tell which.
		{"a shape jvmup cannot read", module, `{"lockFileVersion": 28, "flags": 1}`, "6.7", "MODULE.bazel.lock cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The Bazel release that wrote the lock file (#118).
			bazel := "9.3.3"
			if strings.HasPrefix(tc.lock, `{"lockFileVersion": 6,`) {
				bazel = "7.1.2"
			}
			t.Setenv("USE_BAZEL_VERSION", bazel)
			files := map[string]string{"MODULE.bazel": tc.module, "dep/MODULE.bazel": depModule}
			if tc.want == "5.3" {
				// Bazel 9 reads no WORKSPACE, Bazel 8 with --enable_workspace
				// (#157).
				t.Setenv("USE_BAZEL_VERSION", "8.9.0")
				files[".bazelrc"] = "common --enable_workspace\n"
				files["WORKSPACE"] = `http_archive(name = "rules_jvm_external", strip_prefix = "rules_jvm_external-5.3", url = "https://example.com/rje-5.3.tar.gz")
load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"])
`
			}
			if tc.lock != "" {
				files["MODULE.bazel.lock"] = tc.lock
			}
			p, _ := run(t, files)
			if p.Build.Stop != "" {
				t.Errorf("stop %q", p.Build.Stop)
			}
			if p.Build.RulesJVMExternal != tc.want {
				t.Errorf("version %q, want %q", p.Build.RulesJVMExternal, tc.want)
			}
			got := strings.Join(p.Warnings, "\n")
			if tc.warning == "" && got != "" || !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// Without the exact Bazel version jvmup checks the lock file's schema
// where it can: no Bazel reads one without lockFileVersion, and the newest
// release of a track N.x, or the latest release, reads no older schema
// than the newest jvmup knows in that track. Elsewhere it keeps the lock file's version and says that it
// cannot tell whether Bazel reads it (#118).
func TestLockedVersionUnknownBazel(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	registry := func(schema int, selected string) string {
		return fmt.Sprintf(`{"lockFileVersion": %d, "registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/%s/source.json": "`+hash+`"}}`, schema, selected)
	}
	const graph = `{"lockFileVersion": 6, "moduleDepGraph": {"<root>": {"deps": {"rules_jvm_external": "rules_jvm_external@7.1"}}}}`
	const unversioned = `{"registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json": "` + hash + `"}}`
	const bazelDep = "the rules_jvm_external version is the root module's bazel_dep"
	notKnown := func(shown string, schema int) string {
		return fmt.Sprintf("the exact Bazel version is not known (%s), so jvmup cannot tell whether Bazel reads this lock file's schema (lockFileVersion %d): "+
			"set an exact version in .bazelversion or USE_BAZEL_VERSION", shown, schema)
	}
	for _, tc := range []struct {
		name, bazel, lock, want, warning string
	}{
		{name: "none set", lock: registry(28, "7.1"), want: "7.1", warning: "rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7: " +
			"another module may ask for it, or the lock may predate a MODULE.bazel change; `bazel mod deps` refreshes the lock file after MODULE.bazel changes; " + notKnown("none set", 28)},
		// The latest release, also with no version set, reads no older
		// schema than the newest release jvmup knows.
		{name: "none set and an older schema", lock: registry(26, "7.1"), want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema the latest Bazel, as no version is set, reads (lockFileVersion 26, not 28 or later), so Bazel does not use it; " + bazelDep},
		{name: "latest and a Bazel 7.1 graph", bazel: "latest", lock: graph, want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel latest reads (lockFileVersion 6, not 28 or later), so Bazel does not use it; " + bazelDep},
		{name: "latest-1 and a Bazel 7.1 graph", bazel: "latest-1", lock: graph, want: "7.1",
			warning: "rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7; " + notKnown("latest-1", 6)},
		{name: "the bazel_dep's version", lock: registry(28, "6.7"), want: "6.7"},
		{name: "no lockFileVersion", lock: unversioned, want: "6.7", warning: "MODULE.bazel.lock has no lockFileVersion, so Bazel does not use it; " + bazelDep},
		{name: "no lockFileVersion, a known Bazel", bazel: "9.3.3", lock: unversioned, want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion -1, not 28), so Bazel does not use it; " + bazelDep},
		{name: "a track and an older schema", bazel: "8.x", lock: registry(13, "7.1"), want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 8.x reads (lockFileVersion 13, not 28 or later), so Bazel does not use it; " + bazelDep},
		{name: "a track with candidates and an older schema", bazel: "8.*", lock: registry(24, "7.1"), want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 8.* reads (lockFileVersion 24, not 28 or later), so Bazel does not use it; " + bazelDep},
		{name: "a track and its newest schema", bazel: "9.x", lock: registry(28, "7.1"), want: "7.1", warning: notKnown("9.x", 28)},
		{name: "a track jvmup knows no release of", bazel: "10.x", lock: registry(13, "7.1"), want: "7.1", warning: notKnown("10.x", 13)},
		{name: "a fork's track", bazel: "fork/8.x", lock: registry(13, "7.1"), want: "7.1", warning: notKnown("fork/8.x", 13)},
		// Bazelisk takes bazelbuild to be no fork.
		{name: "bazelbuild's track", bazel: "bazelbuild/8.x", lock: registry(13, "7.1"), want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel bazelbuild/8.x reads (lockFileVersion 13, not 28 or later), so Bazel does not use it; " + bazelDep},
		{name: "bazelbuild's release", bazel: "bazelbuild/8.4.2", lock: registry(13, "7.1"), want: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel bazelbuild/8.4.2 reads (lockFileVersion 13, not 18), so Bazel does not use it; " + bazelDep},
		{name: "a release candidate", bazel: "8.4.0rc1", lock: registry(13, "7.1"), want: "7.1", warning: notKnown("8.4.0rc1", 13)},
		// After a Bazelisk stop the lock file is checked as for any version
		// jvmup cannot tell, which a model keeps (#106).
		{name: "a Bazelisk stop", bazel: "a/b/c", lock: registry(13, "7.1"), want: "7.1", warning: notKnown("Bazelisk stops", 13)},
		{name: "a Bazelisk stop and no lockFileVersion", bazel: "a/b/c", lock: unversioned, want: "6.7", warning: "MODULE.bazel.lock has no lockFileVersion, so Bazel does not use it; " + bazelDep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock})
			if p.Stop != "" || p.RulesJVMExternal != tc.want {
				t.Errorf("model stop %q, rules_jvm_external %q, want %q", p.Stop, p.RulesJVMExternal, tc.want)
			}
			var warnings []string
			for _, w := range p.Warnings {
				if strings.Contains(w, "MODULE.bazel.lock") {
					warnings = append(warnings, w)
				}
			}
			// The lock file's version comes with the warning of a 7.2 or
			// later lock first.
			if tc.warning == "" && len(warnings) != 0 || tc.warning != "" && (len(warnings) != 1 || !strings.HasSuffix(warnings[0], tc.warning)) {
				t.Errorf("warnings %q, want %q", warnings, tc.warning)
			}
		})
	}
}

// Bazel 7.0 and 7.1 also resolve again when a resolution flag differs from
// the one the lock file records (checked with Bazel 7.1.2: common
// --ignore_dev_dependency in .bazelrc makes it "no longer up-to-date
// because: the value of --ignore_dev_dependency flag has been modified").
func TestLockedVersionFlags(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	t.Setenv("USE_BAZEL_VERSION", "7.1.2")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	// The flags of a lock file Bazel 7.1.2 wrote with no flags set.
	const defaults = `{"cmdRegistries":["https://bcr.bazel.build/"],"cmdModuleOverrides":{},"allowedYankedVersions":[],"envVarAllowedYankedVersions":"","ignoreDevDependency":false,"directDependenciesMode":"WARNING","compatibilityMode":"ERROR"}`
	lock := `{"lockFileVersion": 6, "flags": ` + defaults + `, "moduleDepGraph": {"<root>": {"deps": {"rules_jvm_external": "rules_jvm_external@7.1"}}}}`
	for _, tc := range []struct {
		name, rc, env string
		system        string // the system bazelrc
		want, warning string
	}{
		{name: "the flags the lock file records", want: "7.1"},
		// Bazel reads the system bazelrc too (#94).
		{name: "--ignore_dev_dependency in the system bazelrc", system: "common --ignore_dev_dependency\n", want: "6.7", warning: "--ignore_dev_dependency flag"},
		{name: "the workspace's after the system bazelrc", system: "common --ignore_dev_dependency\n", rc: "common --noignore_dev_dependency\n", want: "7.1"},
		{name: "--ignore_dev_dependency", rc: "common --ignore_dev_dependency\n", want: "6.7",
			warning: "MODULE.bazel.lock is out of date (the value of --ignore_dev_dependency flag has been modified)"},
		{name: "another registry", rc: "build --registry=https://registry.example/\n", want: "6.7", warning: "--registry flag has been modified"},
		{name: "a config", rc: "build --config=strict\nbuild:strict --check_direct_dependencies=error\n", want: "6.7", warning: "--check_direct_dependencies flag"},
		{name: "the same values written out", rc: "common --registry https://bcr.bazel.build/ --check_bazel_compatibility=error --noignore_dev_dependency\n", want: "7.1"},
		{name: "BZLMOD_ALLOW_YANKED_VERSIONS", env: "all", want: "6.7", warning: "BZLMOD_ALLOW_YANKED_VERSIONS environment variable has been modified"},
		// Bazel's BooleanConverter (Converters.java in 7.1.2).
		{name: "--ignore_dev_dependency=Y", rc: "common --ignore_dev_dependency=Y\n", want: "6.7", warning: "--ignore_dev_dependency flag"},
		{name: "--ignore_dev_dependency=t", rc: "common --ignore_dev_dependency=t\n", want: "6.7", warning: "--ignore_dev_dependency flag"},
		{name: "--ignore_dev_dependency=N", rc: "common --ignore_dev_dependency=N\n", want: "7.1"},
		// --lockfile_mode=off: Bazel does not read the file.
		{name: "--lockfile_mode=off", rc: "common --lockfile_mode=off\n", want: "6.7", warning: "--lockfile_mode=off: MODULE.bazel.lock is not used"},
		{name: "--lockfile_mode=error and the recorded flags", rc: "common --lockfile_mode=error\n", want: "7.1"},
		{name: "--override_module", rc: "common --override_module=dep=/tmp/dep\n", want: "6.7", warning: "--override_module flag"},
		{name: "--allow_yanked_versions", rc: "common --allow_yanked_versions=a@1,b@2\n", want: "6.7", warning: "--allow_yanked_versions flag"},
		{name: "--check_bazel_compatibility", rc: "common --check_bazel_compatibility=warning\n", want: "6.7", warning: "--check_bazel_compatibility flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", tc.env)
			if tc.system != "" {
				sys := t.TempDir()
				write(t, sys, map[string]string{"bazel.bazelrc": tc.system})
				old := metadata.BazelrcSystemFiles
				t.Cleanup(func() { metadata.BazelrcSystemFiles = old })
				metadata.BazelrcSystemFiles = func() []string { return []string{filepath.Join(sys, "bazel.bazelrc")} }
			}
			p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": lock, ".bazelrc": tc.rc})
			if p.Build.RulesJVMExternal != tc.want {
				t.Errorf("version %q, want %q", p.Build.RulesJVMExternal, tc.want)
			}
			got := strings.Join(p.Warnings, "\n")
			if tc.warning == "" && got != "" || !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// With --lockfile_mode=error Bazel 7.0 and 7.1 stop at an out-of-date
// lock file (BazelDepGraphFunction in 7.1.2; observed with 7.1.2), and so
// does every lookup.
func TestLockedVersionErrorMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	t.Setenv("USE_BAZEL_VERSION", "7.1.2")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	lock := `{"lockFileVersion": 6, "flags": {"cmdRegistries":["https://bcr.bazel.build/"],"cmdModuleOverrides":{},"allowedYankedVersions":[],"envVarAllowedYankedVersions":"","ignoreDevDependency":false,"directDependenciesMode":"WARNING","compatibilityMode":"ERROR"}, "moduleDepGraph": {"<root>": {"deps": {"rules_jvm_external": "rules_jvm_external@7.1"}}}}`
	p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": lock, ".bazelrc": "common --lockfile_mode=error --ignore_dev_dependency\n"})
	want := "Bazel stops: MODULE.bazel.lock is no longer up-to-date because: the value of --ignore_dev_dependency flag has been modified. " +
		"Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	if p.Build.Stop != want {
		t.Errorf("stop %q, want %q", p.Build.Stop, want)
	}
	// A graph from before the root's first rules_jvm_external dependency
	// has no entry for it, and is out of date all the same.
	old := `{"lockFileVersion": 6, "moduleFileHash": "0000", "moduleDepGraph": {"<root>": {"deps": {"dep": "dep@1.0"}}}}`
	p, _ = run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": old, ".bazelrc": "common --lockfile_mode=error\n"})
	want = "Bazel stops: MODULE.bazel.lock is no longer up-to-date because: the root MODULE.bazel has been modified. " +
		"Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	if p.Build.Stop != want {
		t.Errorf("no rules_jvm_external in the graph: stop %q, want %q", p.Build.Stop, want)
	}
	p, _ = run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": old})
	if got := strings.Join(p.Warnings, "\n"); p.Build.Stop != "" || p.Build.RulesJVMExternal != "6.7" ||
		!strings.Contains(got, "MODULE.bazel.lock is out of date (the root MODULE.bazel has been modified)") {
		t.Errorf("no rules_jvm_external in the graph: stop %q, version %q, warnings %q", p.Build.Stop, p.Build.RulesJVMExternal, got)
	}
}

// The Bazel version comes from USE_BAZEL_FALLBACK_VERSION in .bazeliskrc
// too, and Bazelisk's error: fallback stops before Bazel reads the lock.
func TestLockedVersionBazeliskrc(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	t.Setenv("USE_BAZEL_FALLBACK_VERSION", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	const registry = `{"lockFileVersion": 28, "registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json": "` + hash + `"}}`
	const errorFallback = `Bazelisk stops: could not get Bazel version: not allowed to use fallback version "latest" (USE_BAZEL_FALLBACK_VERSION, with no USE_BAZEL_VERSION or .bazelversion)`
	const slashes = `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "https://repo.example/bazel", could not parse version with more than one slash`
	const notKnown = "jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema, and the Bazel version was not known when the model was exported (%s); export it again"
	const errorMode = "common --lockfile_mode=error\n"
	const mayRun = "jvmup stops: Bazel may run with --lockfile_mode=error (%s) and stop at a MODULE.bazel.lock of another schema, and the Bazel version was not known " +
		"when the model was exported (%s); export it again"
	for _, tc := range []struct {
		name, bazeliskrc, version, rc string
		bazelrcEnv                    string            // BAZELRC
		files                         map[string]string // more files in the workspace
		stop, modelStop, rje          string
	}{
		{name: "a fallback", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=silent:8.4.2\n", rc: errorMode,
			stop: "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel. Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."},
		{name: "the last fallback", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=8.4.2\nUSE_BAZEL_FALLBACK_VERSION=8.9.0\n", rc: errorMode, rje: "7.1"},
		// Bazelisk's stop comes first; the model keeps the lock file's,
		// for a Bazel version not known, which check --model reports once
		// Bazelisk no longer stops (#106).
		{name: "an error fallback", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", rc: errorMode,
			stop: errorFallback, modelStop: fmt.Sprintf(notKnown, errorFallback)},
		{name: "a version with more than one slash", version: "https://user:Secr3tPw106@repo.example/bazel", rc: errorMode,
			stop: slashes, modelStop: fmt.Sprintf(notKnown, slashes)},
		// Without --lockfile_mode=error the lock file still gives the
		// rules_jvm_external version, as for any version not known.
		{name: "an error fallback and no error mode", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", stop: errorFallback, rje: "7.1"},
		// Bazel 9 reads --lockfile_mode=error in the BAZELRC files, and a
		// conditional import may give it: the model stops then too.
		{name: "error mode in BAZELRC", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", bazelrcEnv: "extra.bazelrc", files: map[string]string{"extra.bazelrc": errorMode},
			stop: errorFallback, modelStop: fmt.Sprintf(mayRun, "the latest Bazel reads --lockfile_mode=error in the BAZELRC files", errorFallback)},
		{name: "update mode in BAZELRC", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", bazelrcEnv: "extra.bazelrc", files: map[string]string{"extra.bazelrc": "common --lockfile_mode=update\n"},
			stop: errorFallback, rje: "7.1"},
		{name: "a conditional import", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", rc: "common --lockfile_mode=off\ntry-import-if-bazel-version >=9.0.0 %workspace%/extra.bazelrc\n",
			files: map[string]string{"extra.bazelrc": errorMode}, stop: errorFallback, modelStop: "conditional"},
		// The import as the first line, alone or before other options.
		{name: "a conditional import first", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", rc: "try-import-if-bazel-version >=9.0.0 %workspace%/extra.bazelrc\ncommon --registry=https://bcr.bazel.build\n",
			files: map[string]string{"extra.bazelrc": errorMode}, stop: errorFallback, modelStop: "conditional"},
		{name: "a conditional import alone", bazeliskrc: "USE_BAZEL_FALLBACK_VERSION=error:\n", rc: "try-import-if-bazel-version >=9.0.0 %workspace%/extra.bazelrc\n",
			files: map[string]string{"extra.bazelrc": errorMode}, stop: errorFallback, modelStop: "conditional"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.version)
			t.Setenv("BAZELRC", tc.bazelrcEnv)
			files := map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": registry, ".bazelrc": tc.rc, ".bazeliskrc": tc.bazeliskrc}
			maps.Copy(files, tc.files)
			p, _ := run(t, files)
			if tc.modelStop == "conditional" {
				prefix := "jvmup stops: Bazel may run with --lockfile_mode=error (the .bazelrc files may give it: " +
					filepath.Join(p.Root, ".bazelrc") + ": try-import-if-bazel-version >=9.0.0 "
				if p.Build.Stop != tc.stop || !strings.HasPrefix(p.Stop, prefix) || !strings.HasSuffix(p.Stop, "("+errorFallback+"); export it again") {
					t.Errorf("stop %q, model stop %q", p.Build.Stop, p.Stop)
				}
				return
			}
			if p.Build.Stop != tc.stop {
				t.Errorf("stop %q, want %q", p.Build.Stop, tc.stop)
			}
			// The model keeps the lock file's stop, not Bazelisk's, which
			// jvmup check --model reads again (#90).
			want := tc.modelStop
			if !strings.HasPrefix(tc.stop, "Bazelisk stops") {
				want = tc.stop
			}
			if p.Stop != want {
				t.Errorf("model stop %q, want %q", p.Stop, want)
			}
			if tc.rje != "" && p.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.RulesJVMExternal, tc.rje)
			}
		})
	}
}

// --lockfile_mode=error also stops Bazel at a lock file of another schema
// (lockFileVersion; BazelLockFileValue.LOCK_FILE_VERSION of each release),
// and at an out-of-date one whatever overrides rules_jvm_external.
func TestLockedVersionErrorModeSchema(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	const flags = `"flags": {"cmdRegistries":["https://bcr.bazel.build/"],"cmdModuleOverrides":{},"allowedYankedVersions":[],"envVarAllowedYankedVersions":"","ignoreDevDependency":false,"directDependenciesMode":"WARNING","compatibilityMode":"ERROR"}`
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	graph := func(version int, module string) string {
		return fmt.Sprintf(`{"lockFileVersion": %d, "moduleFileHash": "%s", %s, "moduleDepGraph": {"<root>": {"deps": {"rules_jvm_external": "rules_jvm_external@7.1"}}}}`, version, sum(module), flags)
	}
	const registry = `{"lockFileVersion": 28, "registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/6.7/source.json": "` + hash + `"}}`
	const update = "Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	override := `single_version_override(module_name = "rules_jvm_external", version = "6.9")
` + module
	for _, tc := range []struct {
		name, bazel, module, lock, rc string
		stop, version, warning        string
	}{
		{name: "Bazel 7.1 and a Bazel 7.0 lock", bazel: "7.1.2", module: module, lock: graph(3, module), rc: "common --lockfile_mode=error\n",
			stop: "Bazel stops: MODULE.bazel.lock is no longer up-to-date because: the version of the lockfile is not compatible with the current Bazel. " + update},
		{name: "Bazel 7.1 and its own lock", bazel: "7.1.2", module: module, lock: graph(6, module), rc: "common --lockfile_mode=error\n", version: "7.1"},
		{name: "Bazel 8.4 and a Bazel 8.9 lock", bazel: "8.4.2", module: module, lock: registry, rc: "common --lockfile_mode=error\n",
			stop: "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel. " + update},
		{name: "Bazel 8.9 and its own lock", bazel: "8.9.0", module: module, lock: registry, rc: "common --lockfile_mode=error\n", version: "6.7"},
		{name: "an unknown Bazel version", bazel: "8.x", module: module, lock: registry, rc: "common --lockfile_mode=error\n",
			stop: "jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema, and the exact Bazel version is not known (8.x); set an exact version in .bazelversion or USE_BAZEL_VERSION"},
		// Without the user information of a URL (#69); a scheme-relative one
		// is an absolute path to Bazelisk, a local Bazel binary.
		{name: "a scheme-relative URL as the Bazel version", bazel: "//user:Secr3tPw69@repo.example/bazel", module: module, lock: registry, rc: "common --lockfile_mode=error\n",
			stop: "jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema, and the exact Bazel version is not known (//repo.example/bazel); set an exact version in .bazelversion or USE_BAZEL_VERSION"},
		{name: "another schema without error mode", bazel: "7.1.2", module: module, lock: graph(3, module), version: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 7.1.2 reads (lockFileVersion 3, not 6), so Bazel does not use it; the rules_jvm_external version is the root module's bazel_dep"},
		{name: "an override and an out-of-date lock", bazel: "7.1.2", module: override, lock: graph(6, module), rc: "common --lockfile_mode=error\n",
			stop: "Bazel stops: MODULE.bazel.lock is no longer up-to-date because: the root MODULE.bazel has been modified. " + update},
		{name: "an override and its own lock", bazel: "7.1.2", module: override, lock: graph(6, override), rc: "common --lockfile_mode=error\n", version: "6.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			p, dir := run(t, map[string]string{"MODULE.bazel": tc.module, "MODULE.bazel.lock": tc.lock, ".bazelrc": tc.rc})
			if p.Build.Stop != tc.stop {
				t.Errorf("stop %q, want %q", p.Build.Stop, tc.stop)
			}
			// The model carries the stop, also from jvmup export, which
			// writes no build configuration (#90).
			exported, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil {
				t.Fatal(err)
			}
			if p.Stop != tc.stop || exported.Build != nil || exported.Stop != tc.stop {
				t.Errorf("model stop %q, exported %q, want %q", p.Stop, exported.Stop, tc.stop)
			}
			if tc.stop == "" && p.Build.RulesJVMExternal != tc.version {
				t.Errorf("version %q, want %q", p.Build.RulesJVMExternal, tc.version)
			}
			if got := strings.Join(p.Warnings, "\n"); !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// Bazelisk 1.31.0 stops at a version with more than one slash, a URL
// included, before Bazel reads anything; the stop names the URL without
// its user information (#94).
func TestBazelVersionWithMoreThanOneSlash(t *testing.T) {
	t.Setenv("USE_BAZEL_VERSION", "https://user:Secr3tPw69@repo.example/bazel")
	p, _ := run(t, map[string]string{"MODULE.bazel": `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`})
	want := `Bazelisk stops: could not download Bazel: could not parse Bazel fork and version: invalid version "https://repo.example/bazel", ` +
		"could not parse version with more than one slash"
	if p.Build.Stop != want {
		t.Errorf("stop %q, want %q", p.Build.Stop, want)
	}
	if v, stop := metadata.BazelVersion(t.TempDir(), t.TempDir()); v != "" || stop != want {
		t.Errorf("BazelVersion %q, %q", v, stop)
	}
}

// TestMain's empty .bazelversion and .bazeliskrc at the top of the
// temporary folder end Bazelisk's search there: a workspace with none of
// its own gets no version from a file of the developer's above it (#69).
func TestNoBazelVersionAboveTheTempRoot(t *testing.T) {
	for _, name := range []string{".bazelversion", ".bazeliskrc"} {
		if data, err := os.ReadFile(filepath.Join(os.TempDir(), name)); err != nil || len(data) != 0 {
			t.Errorf("%s in the temporary folder: %q %v", name, data, err)
		}
	}
	if v, stop := metadata.BazelVersion(t.TempDir(), t.TempDir()); v != "" || stop != "" {
		t.Errorf("version %q, stop %q", v, stop)
	}
}

// Bazel finds lockFileVersion with a regex on the text, the first match
// anywhere, and parses the JSON only when that is its own schema; it stops
// at a file of its schema that it cannot parse, or whose lockFileVersion
// is beyond Java's int range, in every mode in which it reads the file
// (checked with Bazel 7.0.2, 7.1.2, 7.2.1, 7.7.3, 8.9.0, 9.2.0 and 9.3.3:
// bazel mod graph with each --lockfile_mode; #129).
func TestLockedVersionUnparsable(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	// A merge conflict, as git leaves it.
	conflict := func(schema int) string {
		return fmt.Sprintf("{\n  \"lockFileVersion\": %d,\n<<<<<<< ours\n  \"registryFileHashes\": {},\n=======\n  \"registryFileHashes\": {\"a\": \"b\"},\n>>>>>>> theirs\n  \"moduleExtensions\": {}\n}\n", schema)
	}
	const truncated = "{\n  \"lockFileVersion\": 28,\n  \"registryFileHashes\": {\n"
	const tooLarge = `{"lockFileVersion": 2147483648, "registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json": "` + hash + `"}}`
	const registry = `"registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json": "` + hash + `"}`
	const conflictStop = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: it is not valid JSON (Expected ':' at line 3 column 10). " +
		"This looks like a merge conflict. See https://bazel.build/external/lockfile#merge-conflicts for advice."
	const tooLargeStop = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: its lockFileVersion 2147483648 is too large for Bazel to read. Try deleting it and rerun the build."
	const tooLargeCrash = "Bazel stops: it crashes at a MODULE.bazel.lock whose lockFileVersion 2147483648 is too large for Bazel to read (NumberFormatException)"
	const update = " Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	const bazelDep = "the rules_jvm_external version is the root module's bazel_dep"
	const offWarning = "--lockfile_mode=off: MODULE.bazel.lock is not used; " + bazelDep
	// Bazel 7.2 to 9.2 check registry files against the file with off,
	// but never update it (#145).
	const offReadWarning = "--lockfile_mode=off: Bazel checks registry files against MODULE.bazel.lock but never updates it, " +
		"so jvmup does not take the rules_jvm_external version it records; " + bazelDep
	notKnown := func(shown string) string {
		return "the exact Bazel version is not known (" + shown + "), so jvmup cannot tell whether Bazel stops: set an exact version in .bazelversion or USE_BAZEL_VERSION; " + bazelDep
	}
	const conflictJSON = "it is not valid JSON (Expected ':' at line 3 column 10)"
	for _, tc := range []struct {
		name, bazel, lock, mode string
		stop, rje, warning      string
	}{
		{name: "a merge conflict", bazel: "9.3.3", lock: conflict(28), stop: conflictStop},
		{name: "a merge conflict, error mode", bazel: "9.3.3", lock: conflict(28), mode: "error", stop: conflictStop},
		{name: "a merge conflict, refresh mode", bazel: "8.9.0", lock: conflict(28), mode: "refresh", stop: conflictStop},
		// Bazel 7.0 and 7.1 name no merge conflict.
		{name: "Bazel 7.1 and a merge conflict", bazel: "7.1.2", lock: conflict(6),
			stop: "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: " + conflictJSON + ". Try deleting it and rerun the build."},
		{name: "a truncated file", bazel: "9.3.3", lock: truncated,
			stop: "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: it is not valid JSON (End of input at line 4 column 1). Try deleting it and rerun the build."},
		// --lockfile_mode=off: Bazel 7.0, 7.1 and 9.3 do not read the file,
		// 7.2 to 9.2 do.
		{name: "off, Bazel 9.3", bazel: "9.3.3", lock: conflict(28), mode: "off", rje: "6.7", warning: offWarning},
		{name: "off, Bazel 7.1", bazel: "7.1.2", lock: conflict(6), mode: "off", rje: "6.7", warning: offWarning},
		{name: "off, Bazel 9.2", bazel: "9.2.0", lock: conflict(28), mode: "off", stop: conflictStop},
		{name: "off, Bazel 8.9", bazel: "8.9.0", lock: conflict(28), mode: "off", stop: conflictStop},
		{name: "off, Bazel 7.2", bazel: "7.2.1", lock: conflict(11), mode: "off",
			stop: "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: " + conflictJSON + ". This looks like a merge conflict. See https://bazel.build/external/lockfile#merge-conflicts for advice."},
		{name: "off, Bazel 9.2, a valid file", bazel: "9.2.0", lock: `{"lockFileVersion": 28, ` + registry + `}`, mode: "off", rje: "6.7", warning: offReadWarning},
		// A file of another schema is not parsed.
		{name: "another schema", bazel: "9.3.3", lock: conflict(13), rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion 13, not 28), so Bazel does not use it; " + bazelDep},
		{name: "another schema, error mode", bazel: "9.3.3", lock: conflict(13), mode: "error",
			stop: "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel." + update},
		{name: "another schema, off, Bazel 8.9", bazel: "8.9.0", lock: conflict(13), mode: "off", rje: "6.7", warning: offWarning},
		// Integer.parseInt fails before the schema is compared.
		{name: "lockFileVersion too large", bazel: "9.3.3", lock: tooLarge, stop: tooLargeStop},
		// Bazel 6.4 to 7.1 do not catch the NumberFormatException; 7.2
		// does (checked with Bazel 6.5.0, 7.0.2, 7.1.2 and 7.2.1; #171).
		{name: "lockFileVersion too large, Bazel 7.0", bazel: "7.0.2", lock: tooLarge, stop: tooLargeCrash},
		{name: "lockFileVersion too large, Bazel 7.1", bazel: "7.1.2", lock: tooLarge, stop: tooLargeCrash},
		{name: "lockFileVersion too large, Bazel 7.2", bazel: "7.2.1", lock: tooLarge, stop: tooLargeStop},
		{name: "lockFileVersion too large, a track", bazel: "8.x", lock: tooLarge, stop: tooLargeStop},
		{name: "lockFileVersion too large, off, Bazel 9.3", bazel: "9.3.3", lock: tooLarge, mode: "off", rje: "6.7", warning: offWarning},
		{name: "lockFileVersion too large, off, a fork", bazel: "fork/8.4.2", lock: tooLarge, mode: "off", rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: its lockFileVersion 2147483648 is too large for Bazel to read. With --lockfile_mode=off, Bazel 7.2 to 9.2 still read it, and stop; " + notKnown("fork/8.4.2")},
		{name: "the largest int", bazel: "9.3.3", lock: `{"lockFileVersion": 2147483647}`, rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion 2147483647, not 28)"},
		// The first match of the regex, not the top-level field.
		{name: "the first match is nested", bazel: "9.3.3", lock: `{"moduleExtensions": {"x": {"lockFileVersion": 1}}, "lockFileVersion": 28, ` + registry + `}`, rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion 1, not 28), so Bazel does not use it; " + bazelDep},
		{name: "the first match is nested, error mode", bazel: "9.3.3", lock: `{"moduleExtensions": {"x": {"lockFileVersion": 1}}, "lockFileVersion": 28, ` + registry + `}`, mode: "error",
			stop: "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel." + update},
		{name: "the first match is nested and Bazel's own", bazel: "9.3.3", lock: `{"x": {"lockFileVersion": 28}, "lockFileVersion": 1, ` + registry + `}`, rje: "7.1",
			warning: "rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7"},
		// No space before the colon, nor an escaped name.
		{name: "a space before the colon", bazel: "9.3.3", lock: `{"lockFileVersion" : 28, ` + registry + `}`, rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion -1, not 28)"},
		{name: "an escaped name", bazel: "9.3.3", lock: `{"lock` + "\\" + `u0046ileVersion": 28, ` + registry + `}`, rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion -1, not 28)"},
		{name: "a newline after the colon", bazel: "9.3.3", lock: "{\"lockFileVersion\":\n\t28, " + registry + "}", rje: "7.1",
			warning: "rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7"},
		// A Bazel version jvmup cannot tell: it may parse the file.
		{name: "a track and a merge conflict", bazel: "9.x", lock: conflict(28), rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: " + conflictJSON + ". Bazel stops at it when its schema (lockFileVersion 28) is the one Bazel reads; " + notKnown("9.x")},
		{name: "a track and a merge conflict of an older schema", bazel: "8.x", lock: conflict(13), rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 8.x reads (lockFileVersion 13, not 28 or later), so Bazel does not use it; " + bazelDep},
		{name: "none set, a merge conflict, error mode", lock: conflict(28), mode: "error",
			stop: "jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema, or one it cannot parse, and the exact Bazel version is not known (none set); " +
				"set an exact version in .bazelversion or USE_BAZEL_VERSION"},
		{name: "off, a track that reads the file", bazel: "8.x", lock: conflict(28), mode: "off", rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: " + conflictJSON + ". With --lockfile_mode=off, Bazel 7.2 to 9.2 still read it, and stop when its schema (lockFileVersion 28) is theirs; " + notKnown("8.x")},
		{name: "off, a track that does not", bazel: "9.x", lock: conflict(28), mode: "off", rje: "6.7", warning: offWarning},
		{name: "off, none set", lock: conflict(28), mode: "off", rje: "6.7", warning: offWarning},
		{name: "off, a fork", bazel: "fork/9.2.0", lock: conflict(28), mode: "off", rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: " + conflictJSON + ". With --lockfile_mode=off, Bazel 7.2 to 9.2 still read it, and stop when its schema (lockFileVersion 28) is theirs; " + notKnown("fork/9.2.0")},
		{name: "a Bazelisk stop", bazel: "a/b/c", lock: conflict(28), rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: " + conflictJSON + ". Bazel stops at it when its schema (lockFileVersion 28) is the one Bazel reads; " + notKnown("Bazelisk stops")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			rc := ""
			if tc.mode != "" {
				rc = "common --lockfile_mode=" + tc.mode + "\n"
			}
			p, dir := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock, ".bazelrc": rc})
			if p.Build.Stop != tc.stop && !strings.HasPrefix(p.Build.Stop, "Bazelisk stops") {
				t.Errorf("stop %q, want %q", p.Build.Stop, tc.stop)
			}
			// The model carries the stop, also from jvmup export.
			exported, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil {
				t.Fatal(err)
			}
			if p.Stop != tc.stop || exported.Stop != tc.stop {
				t.Errorf("model stop %q, exported %q, want %q", p.Stop, exported.Stop, tc.stop)
			}
			if tc.stop == "" && p.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.RulesJVMExternal, tc.rje)
			}
			var warnings []string
			for _, w := range p.Warnings {
				if strings.Contains(w, "MODULE.bazel.lock") {
					warnings = append(warnings, w)
				}
			}
			if tc.warning == "" && len(warnings) != 0 || tc.warning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], tc.warning)) {
				t.Errorf("warnings %q, want %q", warnings, tc.warning)
			}
		})
	}
}

// BazelLockFileFunction's LOCKFILE_VERSION_PATTERN: Java's \s matches
// \x0B too, and its \d only ASCII digits (#129).
func TestLockFileVersionIn(t *testing.T) {
	for _, tc := range []struct {
		text, tooLarge string
		have           int
	}{
		{text: `{"lockFileVersion": 28}`, have: 28},
		{text: "{\"lockFileVersion\":\x0B\f\r 13}", have: 13},
		{text: `{"lockFileVersion":007}`, have: 7},
		{text: `{"lockFileVersion": -3}`, have: -1},
		{text: `{"lockFileVersion": "28"}`, have: -1},
		{text: `{"lockFileVersion": ٢٨}`, have: -1},
		{text: `{"lockFileVersion": 99999999999}`, have: -1, tooLarge: "99999999999"},
		{text: `{"a": {"lockFileVersion": 3}, "lockFileVersion": 28}`, have: 3},
	} {
		if have, tooLarge := lockFileVersionIn([]byte(tc.text)); have != tc.have || tooLarge != tc.tooLarge {
			t.Errorf("%q: %d %q, want %d %q", tc.text, have, tooLarge, tc.have, tc.tooLarge)
		}
	}
}

// Which Bazel versions read the lock file with --lockfile_mode=off (#129).
func TestOffReads(t *testing.T) {
	for _, tc := range []struct {
		v         string
		reads, ok bool
	}{
		{"", false, true}, {"latest", false, true},
		{"7.0.2", false, true}, {"7.1.2", false, true}, {"7.2.1", true, true}, {"7.7.3", true, true},
		{"8.0.0", true, true}, {"8.9.0", true, true}, {"9.0.0", true, true}, {"9.2.0", true, true}, {"9.3.3", false, true},
		{"7.x", true, true}, {"8.*", true, true}, {"9.x", false, true},
		// Bazel 6 reads it only with update or error (#157).
		{"6.x", false, true}, {"6.5.0", false, true}, {"6.2.0", false, true}, {"5.x", false, false},
		{"10.x", false, false}, {"9.4.0", false, false},
		{"8.4.0rc1", false, false}, {"latest-1", false, false}, {"fork/8.4.2", false, false},
	} {
		if reads, ok := offReads(tc.v); reads != tc.reads || ok != tc.ok {
			t.Errorf("offReads(%q) = %v, %v, want %v, %v", tc.v, reads, ok, tc.reads, tc.ok)
		}
	}
}

// Bazel reads the lock file of a WORKSPACE build too, so it stops there
// as well; a warning names no bazel_dep the root does not have (#129).
func TestLockedVersionUnparsableWorkspace(t *testing.T) {
	const workspace = `http_archive(name = "rules_jvm_external", strip_prefix = "rules_jvm_external-5.3", url = "https://example.com/rje-5.3.tar.gz")
load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"])
`
	const conflict = "{\n  \"lockFileVersion\": 28,\n<<<<<<< ours\n  \"registryFileHashes\": {}\n=======\n>>>>>>> theirs\n}\n"
	// Bazel 8 reads WORKSPACE with --enable_workspace, Bazel 9 not at all
	// (#157).
	const rc = "common --enable_workspace\n"
	t.Setenv("USE_BAZEL_VERSION", "8.9.0")
	p, _ := run(t, map[string]string{"MODULE.bazel": "", "WORKSPACE": workspace, "MODULE.bazel.lock": conflict, ".bazelrc": rc})
	if !strings.HasPrefix(p.Build.Stop, "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: it is not valid JSON") {
		t.Errorf("stop %q", p.Build.Stop)
	}
	t.Setenv("USE_BAZEL_VERSION", "8.x")
	p, _ = run(t, map[string]string{"MODULE.bazel": "", "WORKSPACE": workspace, "MODULE.bazel.lock": conflict, ".bazelrc": rc})
	got := strings.Join(p.Warnings, "\n")
	if p.Build.Stop != "" || p.Build.RulesJVMExternal != "5.3" || !strings.Contains(got, "MODULE.bazel.lock cannot be parsed") || strings.Contains(got, "bazel_dep") {
		t.Errorf("stop %q, version %q, warnings %q", p.Build.Stop, p.Build.RulesJVMExternal, got)
	}
}

// Bazel 7 and 8 do not read the lock file with --noenable_bzlmod, 9.0 and
// later do; Gson skips a byte order mark and reads the top-level
// lockFileVersion as a Java int (checked with Bazel 7.1.2, 7.7.3, 8.9.0,
// 9.0.0 and 9.3.3; #129).
func TestLockedVersionUnparsableMore(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	conflict := func(schema int) string {
		return fmt.Sprintf("{\n  \"lockFileVersion\": %d,\n<<<<<<< ours\n  \"registryFileHashes\": {}\n=======\n>>>>>>> theirs\n}\n", schema)
	}
	const registry = `"registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json": "` + hash + `"}`
	const conflictStop = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: it is not valid JSON (Expected ':' at line 3 column 10). " +
		"This looks like a merge conflict. See https://bazel.build/external/lockfile#merge-conflicts for advice."
	// With Bzlmod off, Bazel 7 and 8 read neither MODULE.bazel nor the
	// lock file: the WORKSPACE install and its version stand (#145).
	const workspace = `http_archive(name = "rules_jvm_external", strip_prefix = "rules_jvm_external-5.3", url = "https://example.com/rje-5.3.tar.gz")
load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"])
`
	noBzlmod := func(bazel string) string {
		return "--noenable_bzlmod: Bazel " + bazel + " does not read MODULE.bazel, so its maven.install and maven.artifact tags are not checked"
	}
	const above = "rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7"
	for _, tc := range []struct {
		name, bazel, lock, rc string
		workspace             string
		stop, rje, warning    string
	}{
		{name: "no Bzlmod, Bazel 8.9", bazel: "8.9.0", lock: conflict(28), rc: "common --enable_workspace --noenable_bzlmod\n", workspace: workspace, rje: "5.3", warning: noBzlmod("8.9.0")},
		{name: "no Bzlmod, Bazel 7.1, error mode", bazel: "7.1.2", lock: conflict(3), rc: "common --noenable_bzlmod --lockfile_mode=error\n", workspace: workspace, rje: "5.3", warning: noBzlmod("7.1.2")},
		{name: "no Bzlmod, a 7.x track", bazel: "7.x", lock: conflict(13), rc: "common --enable_bzlmod=false\n", workspace: workspace, rje: "5.3", warning: noBzlmod("7.x")},
		{name: "no Bzlmod, Bazel 9.3", bazel: "9.3.3", lock: conflict(28), rc: "common --noenable_bzlmod\n", stop: conflictStop},
		{name: "no Bzlmod, Bazel 9.0, off", bazel: "9.0.0", lock: conflict(26), rc: "common --noenable_bzlmod --lockfile_mode=off\n", stop: conflictStop},
		{name: "no Bzlmod and back", bazel: "8.9.0", lock: conflict(28), rc: "common --noenable_bzlmod\nbuild --enable_bzlmod\n", stop: conflictStop},
		{name: "no Bzlmod, a fork", bazel: "fork/8.9.0", lock: conflict(28), rc: "common --noenable_bzlmod\n", rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: it is not valid JSON (Expected ':' at line 3 column 10). " +
				"With --noenable_bzlmod, Bazel 9.0 and later still read it, and stop when its schema (lockFileVersion 28) is theirs; the exact Bazel version is not known (fork/8.9.0)"},
		{name: "a byte order mark", bazel: "9.3.3", lock: "\uFEFF{\"lockFileVersion\": 28, " + registry + "}", rje: "7.1", warning: above},
		{name: "a top-level lockFileVersion beyond int", bazel: "9.3.3", lock: `{"x": {"lockFileVersion": 28}, "lockFileVersion": 2147483648}`,
			stop: "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: its top-level lockFileVersion 2147483648 is not an int Bazel can read. Try deleting it and rerun the build."},
		{name: "a top-level lockFileVersion of another schema", bazel: "9.3.3", lock: `{"x": {"lockFileVersion": 28}, "lockFileVersion": 1, ` + registry + `}`, rje: "7.1", warning: above},
		{name: "a long lockFileVersion", bazel: "9.3.3", lock: `{"lockFileVersion": ` + strings.Repeat("9", 1000) + `}`,
			stop: "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: its lockFileVersion 999999999999999999999999... is too large for Bazel to read. Try deleting it and rerun the build."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			files := map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock, ".bazelrc": tc.rc}
			if tc.workspace != "" {
				files["WORKSPACE"] = tc.workspace
			}
			p, _ := run(t, files)
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			if tc.stop == "" && p.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.RulesJVMExternal, tc.rje)
			}
			got := strings.Join(p.Warnings, "\n")
			if tc.warning == "" && strings.Contains(got, "MODULE.bazel.lock") || !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

func TestBzlmodOffReads(t *testing.T) {
	for _, tc := range []struct {
		v         string
		reads, ok bool
	}{
		{"", true, true}, {"latest", true, true}, {"7.1.2", false, true}, {"8.9.0", false, true}, {"9.0.0", true, true}, {"9.3.3", true, true},
		{"7.x", false, true}, {"8.*", false, true}, {"9.x", true, true}, {"10.x", false, false}, {"9.4.0", false, false}, {"fork/8.9.0", false, false},
		{"6.5.0", false, true}, {"6.x", false, true}, {"5.x", false, false},
	} {
		if reads, ok := bzlmodOffReads(tc.v); reads != tc.reads || ok != tc.ok {
			t.Errorf("bzlmodOffReads(%q) = %v, %v, want %v, %v", tc.v, reads, ok, tc.reads, tc.ok)
		}
	}
}

// Bazel reads the lock file with Gson's lenient reader: comments and
// unquoted names pass, and so does a quoted top-level lockFileVersion,
// while a comment after the value, a URL twice or a null hash in
// registryFileHashes, or a lockFileVersion Gson cannot read as an int stop
// it. A file Gson reads no value of crashes Bazel 7.7.3 and is another
// schema to 8.9.0 and 9.3.3 (checked with Bazel 7.7.3, 8.9.0 and 9.3.3,
// bazel mod graph; #145).
func TestLockedVersionGson(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	const source = `"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json"`
	lock := func(schema string, extra string) string {
		return "{\n  \"lockFileVersion\": " + schema + ",\n  // a comment\n  # another\n  registryFileHashes: {" + source + ": '" + hash + "'" + extra + "};\n  'moduleExtensions' => {}\n}\n"
	}
	const above = "rules_jvm_external 7.1 comes from MODULE.bazel.lock, above the root module's bazel_dep 6.7"
	const failed = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: "
	const crashed = "Bazel stops: it crashes at a MODULE.bazel.lock whose registryFileHashes holds a value for https://bcr.bazel.build/x that is no SHA-256 checksum (JsonParseException: Invalid checksum)"
	for _, tc := range []struct {
		name, bazel, lock, mode string
		stop, rje, warning      string
	}{
		{name: "lenient JSON", bazel: "9.3.3", lock: lock("28", ""), rje: "7.1", warning: above},
		{name: "lenient JSON, Bazel 7.7", bazel: "7.7.3", lock: lock("13", ""), rje: "7.1", warning: above},
		{name: "a \\v after the colon", bazel: "9.3.3", lock: "{\"lockFileVersion\":\x0b28, \"registryFileHashes\": {" + source + ": \"" + hash + "\"}}", rje: "7.1", warning: above},
		{name: "a quoted top-level lockFileVersion", bazel: "9.3.3", lock: `{"a": {"lockFileVersion": 28}, "lockFileVersion": " 28 ", "registryFileHashes": {` + source + `: "` + hash + `"}}`, rje: "7.1", warning: above},
		{name: "a comment after the value", bazel: "9.3.3", lock: lock("28", "") + "// end\n",
			stop: failed + "it is not valid JSON (Use JsonReader.setLenient(true) to accept malformed JSON at line 8 column 2). Try deleting it and rerun the build."},
		{name: "a URL twice", bazel: "8.9.0", lock: lock("28", ", "+source+": '"+hash+"'"),
			stop: failed + "its registryFileHashes names https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json twice. Try deleting it and rerun the build."},
		{name: "a null hash", bazel: "7.7.3", lock: lock("13", `, "https://bcr.bazel.build/x": null`),
			stop: failed + "its registryFileHashes holds null for https://bcr.bazel.build/x, not a string. Try deleting it and rerun the build."},
		// Bazel takes 64 hexadecimal digits in any case, or "not found",
		// and crashes at anything else, also with --lockfile_mode=off where
		// it reads the file (checked with Bazel 7.7.3, 8.0.0, 8.9.0 and
		// 9.3.3; #157). The value stays out of the message.
		{name: "a checksum too short", bazel: "9.3.3", lock: lock("28", `, "https://bcr.bazel.build/x": "aa"`), stop: crashed},
		{name: "a number", bazel: "8.9.0", lock: lock("28", `, "https://bcr.bazel.build/x": 1234`), stop: crashed},
		{name: "a checksum too short, off mode, Bazel 7.7", bazel: "7.7.3", lock: lock("13", `, "https://bcr.bazel.build/x": "aa"`), mode: "off", stop: crashed},
		{name: "a checksum too short, off mode, Bazel 9.3", bazel: "9.3.3", lock: lock("28", `, "https://bcr.bazel.build/x": "aa"`), mode: "off", rje: "6.7",
			warning: "--lockfile_mode=off: MODULE.bazel.lock is not used"},
		{name: "a checksum in upper case", bazel: "9.3.3", lock: lock("28", `, "https://bcr.bazel.build/x": "`+strings.ToUpper(hash)+`"`), rje: "7.1", warning: above},
		{name: "not found", bazel: "9.3.3", lock: lock("28", `, "https://bcr.bazel.build/x": "not found"`), rje: "7.1", warning: above},
		// A source.json the registry lacks stops Bazel: its version was not
		// selected.
		{name: "a source.json not found", bazel: "9.3.3", lock: strings.Replace(lock("28", ""), "'"+hash+"'", `"not found"`, 1), rje: "6.7"},
		// Bazel 7.0 and 7.1 skip registryFileHashes (checked with Bazel
		// 7.1.2).
		{name: "a checksum too short, Bazel 7.1", bazel: "7.1.2", lock: lock("6", `, "https://bcr.bazel.build/x": "aa", "https://bcr.bazel.build/y": null`), rje: "6.7"},
		// Integer.parseInt takes the decimal digits of any script in the
		// Basic Multilingual Plane (checked with Bazel 7.7.3 and 9.3.3).
		{name: "a top-level lockFileVersion in Arabic-Indic digits", bazel: "9.3.3", lock: `// "lockFileVersion": 28
{"lockFileVersion": "٢٨", "registryFileHashes": {` + source + `: "` + hash + `"}}`, rje: "7.1", warning: above},
		{name: "a top-level lockFileVersion in digits beyond the BMP", bazel: "7.7.3", lock: `// "lockFileVersion": 13
{"lockFileVersion": "𝟏𝟑", "registryFileHashes": {` + source + `: "` + hash + `"}}`,
			stop: failed + "its top-level lockFileVersion is a string, which Bazel cannot read as an int. Try deleting it and rerun the build."},
		{name: "a null hash, another schema", bazel: "9.3.3", lock: lock("13", `, "https://bcr.bazel.build/x": null`), rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 9.3.3 reads (lockFileVersion 13, not 28)"},
		{name: "a top-level lockFileVersion Gson cannot read", bazel: "9.3.3", lock: `{"a": {"lockFileVersion": 28}, "lockFileVersion": "abc"}`,
			stop: failed + "its top-level lockFileVersion is a string, which Bazel cannot read as an int. Try deleting it and rerun the build."},
		// The text of a value stays out of messages: it may hold a secret.
		{name: "a secret in lockFileVersion", bazel: "9.3.3", lock: `{"a": {"lockFileVersion": 28}, "lockFileVersion": "https://user:secret@example.com/"}`,
			stop: failed + "its top-level lockFileVersion is a string, which Bazel cannot read as an int. Try deleting it and rerun the build."},
		{name: "a secret in a hash", bazel: "9.3.3", lock: `{"lockFileVersion": 28, "registryFileHashes": {"https://example.com/x": {"token": "https://user:secret@example.com/"}}}`,
			stop: failed + "its registryFileHashes holds an object for https://example.com/x, not a string. Try deleting it and rerun the build."},
		// Gson reads each top-level lockFileVersion, and names exactly.
		{name: "two top-level lockFileVersions", bazel: "9.3.3", lock: `{"lockFileVersion": 28.5, "lockFileVersion": 28}`,
			stop: failed + "its top-level lockFileVersion 28.5 is not an int Bazel can read. Try deleting it and rerun the build."},
		{name: "a name in another case", bazel: "9.3.3", lock: `{"lockFileVersion": 28, "LOCKFILEVERSION": true, "RegistryFileHashes": {` + source + `: "` + hash + `"}}`, rje: "6.7"},
		{name: "a top-level lockFileVersion of true", bazel: "9.3.3", lock: `{"a": {"lockFileVersion": 28}, "lockFileVersion": true}`,
			stop: failed + "its top-level lockFileVersion is a boolean, which Bazel cannot read as an int. Try deleting it and rerun the build."},
		{name: "a null top-level lockFileVersion", bazel: "9.3.3", lock: `{"a": {"lockFileVersion": 28}, "lockFileVersion": null, "registryFileHashes": {` + source + `: "` + hash + `"}}`, rje: "7.1", warning: above},
		{name: "an array", bazel: "9.3.3", lock: `["lockFileVersion": 28]`, stop: failed + "it holds no JSON object. Try deleting it and rerun the build."},
		{name: "a string", bazel: "9.3.3", lock: `"x" // "lockFileVersion": 28`, stop: failed + "it holds no JSON object. Try deleting it and rerun the build."},
		// So does 7.0 and 7.1, in update and error mode, while with
		// --lockfile_mode=off they do not read it (checked with Bazel 7.0.2
		// and 7.1.2; #157).
		{name: "no value, Bazel 7.0", bazel: "7.0.2", lock: `// "lockFileVersion": 3`,
			stop: "Bazel stops: it crashes at a MODULE.bazel.lock that holds no JSON value (IllegalStateException: Evaluation of SkyKey failed and no dependencies were requested)"},
		{name: "null, Bazel 7.1, error mode", bazel: "7.1.2", lock: `null // "lockFileVersion": 6`, mode: "error",
			stop: "Bazel stops: it crashes at a MODULE.bazel.lock that holds no JSON value (IllegalStateException: Evaluation of SkyKey failed and no dependencies were requested)"},
		{name: "null, Bazel 7.1, off mode", bazel: "7.1.2", lock: `null // "lockFileVersion": 6`, mode: "off", rje: "6.7"},
		{name: "no value, Bazel 7.7", bazel: "7.7.3", lock: `// "lockFileVersion": 13`,
			stop: "Bazel stops: it crashes at a MODULE.bazel.lock that holds no JSON value (IllegalStateException: Evaluation of SkyKey failed and no dependencies were requested)"},
		{name: "null, Bazel 9.2", bazel: "9.2.0", lock: `null // "lockFileVersion": 28`, mode: "off",
			stop: "Bazel stops: it crashes at a MODULE.bazel.lock that holds no JSON value (IllegalStateException: Evaluation of SkyKey failed and no dependencies were requested)"},
		{name: "no value, Bazel 9.3", bazel: "9.3.3", lock: `// "lockFileVersion": 28`, rje: "6.7",
			warning: "MODULE.bazel.lock is not one Bazel 9.3.3 uses (it holds no JSON value), so Bazel does not use it"},
		{name: "no value, Bazel 8.9, error mode", bazel: "8.9.0", lock: `// "lockFileVersion": 28`, mode: "error",
			stop: "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel. Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."},
		{name: "no value, a version not known", bazel: "fork/9.3.3", lock: `// "lockFileVersion": 28`, rje: "6.7",
			warning: "MODULE.bazel.lock cannot be parsed: it holds no JSON value. Bazel stops at it when its schema (lockFileVersion 28) is the one Bazel reads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			rc := ""
			if tc.mode != "" {
				rc = "common --lockfile_mode=" + tc.mode + "\n"
			}
			p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock, ".bazelrc": rc})
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			if tc.stop == "" && p.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.RulesJVMExternal, tc.rje)
			}
			got := strings.Join(p.Warnings, "\n")
			if !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// With --incompatible_use_plus_in_repo_names, Bazel 7.3.1 to 7.7 read the
// schema after their own; 7.3.0 and 8 do not (checked with Bazel 7.3.0,
// 7.3.1, 7.7.3 and 8.9.0, bazel mod graph --lockfile_mode=error; #145).
// Bazel 8.8, 8.9 and 9.3 take a lock file whose module extensions
// generate a repository without a repoRuleId for another schema, 9.2 does
// not (checked with Bazel 8.8.0, 8.9.0, 9.2.0 and 9.3.3).
func TestLockedVersionSchemaChecks(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	lock := func(schema int, spec string) string {
		inputs := `"recordedInputs": []`
		if schema < 16 {
			// A Bazel 7 extension and repository (#171).
			inputs = `"recordedFileInputs": {}, "recordedDirentsInputs": {}, "envVariables": {}`
			spec = `{"bzlFile": "@@//:ext.bzl", "ruleClassName": "_r", "attributes": {}}`
		}
		return fmt.Sprintf(`{"lockFileVersion": %d, "registryFileHashes": {"https://bcr.bazel.build/modules/rules_jvm_external/7.1/source.json": "`+hash+`"},
"moduleExtensions": {"//:ext.bzl%%ext": {"general": {"bzlTransitiveDigest": "eA==", "usagesDigest": "eQ==", %s, "generatedRepoSpecs": {"r": %s}}}}}`, schema, inputs, spec)
	}
	const withID = `{"repoRuleId": "@@//:ext.bzl%_r", "attributes": {}}`
	const withoutID = `{"attributes": {}}`
	const plus = "common --incompatible_use_plus_in_repo_names\n"
	const unsupported = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel. Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	const used = "rules_jvm_external 7.1 comes from MODULE.bazel.lock"
	const failed = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: "
	const retry = " Try deleting it and rerun the build."
	for _, tc := range []struct {
		name, bazel, lock, rc string
		stop, rje, warning    string
	}{
		{name: "plus, Bazel 7.7, its schema", bazel: "7.7.3", lock: lock(13, withID), rc: plus, rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 7.7.3 reads (lockFileVersion 13, not 14)"},
		{name: "plus, Bazel 7.7, the next", bazel: "7.7.3", lock: lock(14, withID), rc: plus, rje: "7.1", warning: used},
		{name: "plus, Bazel 7.7, error mode", bazel: "7.7.3", lock: lock(13, withID), rc: plus + "common --lockfile_mode=error\n", stop: unsupported},
		{name: "plus off, Bazel 7.7", bazel: "7.7.3", lock: lock(13, withID), rc: "common --incompatible_use_plus_in_repo_names=false\n", rje: "7.1", warning: used},
		{name: "plus, Bazel 7.3.0", bazel: "7.3.0", lock: lock(11, withID), rc: plus, rje: "7.1", warning: used},
		{name: "plus, Bazel 7.3.1", bazel: "7.3.1", lock: lock(12, withID), rc: plus, rje: "7.1", warning: used},
		{name: "plus, Bazel 8.9", bazel: "8.9.0", lock: lock(28, withID), rc: plus, rje: "7.1", warning: used},
		{name: "plus, a 7.x track", bazel: "7.x", lock: lock(13, withID), rc: plus, rje: "6.7",
			warning: "MODULE.bazel.lock is not of the schema Bazel 7.x reads (lockFileVersion 13, not 14 or later)"},
		{name: "plus, a 7.x track, the next", bazel: "7.x", lock: lock(14, withID), rc: plus, rje: "7.1", warning: used},
		{name: "no repoRuleId, Bazel 9.3", bazel: "9.3.3", lock: lock(28, withoutID), rje: "6.7",
			warning: "MODULE.bazel.lock is not one Bazel 9.3.3 uses (a repository its module extensions generate has no repoRuleId), so Bazel does not use it"},
		{name: "no repoRuleId, Bazel 8.8, error mode", bazel: "8.8.0", lock: lock(28, withoutID), rc: "common --lockfile_mode=error\n", stop: unsupported},
		{name: "no repoRuleId, Bazel 9.2", bazel: "9.2.0", lock: lock(28, withoutID), rje: "7.1", warning: used},
		{name: "no repoRuleId, a 9.x track", bazel: "9.x", lock: lock(28, withoutID), rje: "6.7",
			warning: "MODULE.bazel.lock is not one Bazel 9.x uses (a repository its module extensions generate has no repoRuleId)"},
		{name: "a repoRuleId, Bazel 9.3", bazel: "9.3.3", lock: lock(28, withID), rje: "7.1", warning: used},
		// Gson fails at these before isValidLockfile.
		{name: "a null repository, Bazel 9.3", bazel: "9.3.3", lock: lock(28, "null"), stop: failed + "a repository its module extensions generate is null." + retry},
		{name: "a null repoRuleId, Bazel 8.9", bazel: "8.9.0", lock: lock(28, `{"repoRuleId": null, "attributes": {}}`),
			stop: failed + "a repository its module extensions generate has a null repoRuleId." + retry},
		{name: "no generatedRepoSpecs, Bazel 8.8", bazel: "8.8.0", lock: strings.Replace(lock(28, withID), `"generatedRepoSpecs"`, `"other"`, 1),
			stop: failed + "a module extension in it has no generatedRepoSpecs." + retry},
		{name: "a null extension, Bazel 9.3", bazel: "9.3.3", lock: `{"lockFileVersion": 28, "moduleExtensions": {"//:ext.bzl%ext": {"general": null}}}`,
			stop: failed + "its moduleExtensions hold null for an extension." + retry},
		{name: "no generatedRepoSpecs, Bazel 9.2", bazel: "9.2.0", lock: strings.Replace(lock(28, withID), `"generatedRepoSpecs"`, `"other"`, 1),
			stop: failed + "a module extension in it has no generatedRepoSpecs." + retry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock, ".bazelrc": tc.rc})
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			if tc.stop == "" && p.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.RulesJVMExternal, tc.rje)
			}
			if got := strings.Join(p.Warnings, "\n"); !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// With --noenable_bzlmod, Bazel 7 and 8 read neither MODULE.bazel nor
// its lock file, and stop when WORKSPACE is off too (--enable_workspace,
// off by default from Bazel 8); Bazel 9 takes the option and reads
// MODULE.bazel (checked with Bazel 7.3.0, 7.7.3, 8.9.0, 9.0.0 and 9.3.3,
// bazel query; #145).
func TestBzlmodOff(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["m:from-module:1"])
`
	const workspace = `http_archive(name = "rules_jvm_external", strip_prefix = "rules_jvm_external-5.3", url = "https://example.com/rje-5.3.tar.gz")
load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["w:from-workspace:1"])
`
	const stop8 = "Bazel stops: Error computing the main repository mapping: error loading package 'external': " +
		"Both --enable_bzlmod and --enable_workspace are disabled, but one of them must be enabled to fetch external dependencies."
	const stop7 = "Bazel stops: error loading package 'external': Package 'external' contains errors (--enable_bzlmod and --enable_workspace are both off)"
	skipped := func(bazel string) string {
		return "--noenable_bzlmod: Bazel " + bazel + " does not read MODULE.bazel, so its maven.install and maven.artifact tags are not checked"
	}
	for _, tc := range []struct {
		name, bazel, rc    string
		modules, rje, stop string
		warning, noWarning string
	}{
		{name: "Bazel 7.7", bazel: "7.7.3", rc: "common --noenable_bzlmod\n", modules: "maven", rje: "5.3", warning: skipped("7.7.3")},
		{name: "Bazel 8.9 with WORKSPACE", bazel: "8.9.0", rc: "common --noenable_bzlmod --enable_workspace\n", modules: "maven", rje: "5.3", warning: skipped("8.9.0")},
		{name: "Bazel 8.9", bazel: "8.9.0", rc: "common --noenable_bzlmod\n", modules: "maven", rje: "5.3", stop: stop8},
		{name: "a 8.x track", bazel: "8.x", rc: "build --experimental_enable_bzlmod=0\n", modules: "maven", rje: "5.3", stop: stop8},
		{name: "Bazel 7.7 without WORKSPACE", bazel: "7.7.3", rc: "common --noenable_bzlmod --noenable_workspace\n", modules: "maven", rje: "5.3", stop: stop7},
		// Bazel 7.0 has no --enable_workspace, and stops at it (checked with
		// Bazel 7.0.2; #157).
		{name: "Bazel 7.0 has no --enable_workspace", bazel: "7.0.2", rc: "common --noenable_bzlmod --noenable_workspace\n", modules: "maven", rje: "5.3",
			stop: "Bazel stops: --noenable_workspace :: Unrecognized option: --noenable_workspace"},
		// Bazel 9 reads no WORKSPACE, Bazel 8 only with --enable_workspace
		// (checked with Bazel 8.0.0, 8.9.0, 9.0.0 and 9.3.3; #157).
		{name: "Bazel 9.3 reads MODULE.bazel", bazel: "9.3.3", rc: "common --noenable_bzlmod\n", modules: "maven", rje: "6.7", noWarning: "--noenable_bzlmod",
			warning: "WORKSPACE: Bazel 9.3.3 does not read WORKSPACE files, so its maven_install rules are not checked"},
		{name: "Bzlmod on again", bazel: "8.9.0", rc: "common --noenable_bzlmod\nbuild --enable_bzlmod\n", modules: "maven", rje: "6.7", noWarning: "--noenable_bzlmod",
			warning: "WORKSPACE: Bazel 8.9.0 reads WORKSPACE files only with --enable_workspace, so its maven_install rules are not checked"},
		{name: "Bzlmod and WORKSPACE on", bazel: "8.9.0", rc: "common --enable_workspace\n", modules: "maven,maven (WORKSPACE)", rje: "6.7"},
		{name: "a version not known", bazel: "fork/8.9.0", rc: "common --noenable_bzlmod\n", modules: "maven,maven (WORKSPACE)", rje: "6.7",
			warning: "--noenable_bzlmod: the exact Bazel version is not known (fork/8.9.0), so jvmup cannot tell whether Bazel reads MODULE.bazel (Bazel 6 to 8 do not, 9.0 and later do); jvmup reads it"},
		// Bazel 6 reads MODULE.bazel only with --enable_bzlmod, and always
		// WORKSPACE (checked with Bazel 6.5.0; #157).
		{name: "Bazel 6.5", bazel: "6.5.0", modules: "maven", rje: "5.3",
			warning: "Bazel 6.5.0 does not read MODULE.bazel without --enable_bzlmod, so its maven.install and maven.artifact tags are not checked"},
		{name: "a 6.x track", bazel: "6.x", rc: "build --enable_bzlmod=no\n", modules: "maven", rje: "5.3", warning: skipped("6.x")},
		{name: "Bazel 6.5 with Bzlmod", bazel: "6.5.0", rc: "common --experimental_enable_bzlmod\n", modules: "maven,maven (WORKSPACE)", rje: "6.7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			p, _ := run(t, map[string]string{"MODULE.bazel": module, "WORKSPACE": workspace, ".bazelrc": tc.rc})
			var modules []string
			for _, m := range p.Modules {
				modules = append(modules, m.Name)
			}
			if got := strings.Join(modules, ","); got != tc.modules {
				t.Errorf("modules %q, want %q", got, tc.modules)
			}
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			if p.Build.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.Build.RulesJVMExternal, tc.rje)
			}
			got := strings.Join(p.Warnings, "\n")
			if !strings.Contains(got, tc.warning) || tc.noWarning != "" && strings.Contains(got, tc.noWarning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
	// Without WORKSPACE installs, nothing is left to check.
	t.Setenv("USE_BAZEL_VERSION", "8.9.0")
	dir := t.TempDir()
	write(t, dir, map[string]string{"MODULE.bazel": module, ".bazelrc": "common --noenable_bzlmod\n"})
	_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err == nil || !strings.Contains(err.Error(), "with --noenable_bzlmod Bazel 8.9.0 does not read MODULE.bazel, and "+stop8) {
		t.Errorf("error %v", err)
	}
}

// With --noenable_bzlmod and a Bazel version jvmup cannot tell, Bazel 7
// and 8 do not read the lock file, so --lockfile_mode=error does not stop
// jvmup; Bazel 9 does read it (#145).
func TestNoBzlmodErrorModeNotKnown(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const workspace = `http_archive(name = "rules_jvm_external", strip_prefix = "rules_jvm_external-5.3", url = "https://example.com/rje-5.3.tar.gz")
load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"])
`
	const lock = `{"lockFileVersion": 28, "registryFileHashes": {}}`
	const rc = "common --noenable_bzlmod --enable_workspace --lockfile_mode=error\n"
	// A Bazel 7.0 or 7.1 graph that is out of date: no stop either.
	const stale = `{"lockFileVersion": 6, "moduleFileHash": "00", "moduleDepGraph": {"<root>": {"deps": {"rules_jvm_external": "rules_jvm_external@7.1"}}}}`
	for _, tc := range []struct{ bazel, lock, stop, warning string }{
		{bazel: "fork/7.1.2", lock: stale, warning: "MODULE.bazel.lock is out of date (the root MODULE.bazel has been modified)"},
		{bazel: "fork/8.9.0", warning: "MODULE.bazel.lock: with --lockfile_mode=error, Bazel 9.0 and later stop at one of another schema, while with --noenable_bzlmod Bazel 7 and 8 do not read it; " +
			"the exact Bazel version is not known (fork/8.9.0)"},
		{bazel: "9.x", stop: "jvmup stops: with --lockfile_mode=error Bazel stops at a MODULE.bazel.lock of another schema, and the exact Bazel version is not known (9.x); set an exact version in .bazelversion or USE_BAZEL_VERSION"},
		{bazel: "8.9.0"},
	} {
		t.Run(tc.bazel, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			files := map[string]string{"MODULE.bazel": "", "WORKSPACE": workspace, "MODULE.bazel.lock": cmp.Or(tc.lock, lock), ".bazelrc": rc}
			if tc.lock != "" {
				files["MODULE.bazel"] = `bazel_dep(name = "rules_jvm_external", version = "6.7")` + "\n"
			}
			if tc.bazel == "9.x" {
				// Bazel 9 reads no WORKSPACE (#157).
				files["MODULE.bazel"] = `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")` + "\n" + `maven.install(artifacts = ["a:b:1"])` + "\n"
			}
			p, _ := run(t, files)
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			if got := strings.Join(p.Warnings, "\n"); !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

func TestPlusSchemaAndChecks(t *testing.T) {
	for v, want := range map[string]bool{"7.3.0": false, "7.3.1": true, "7.3.2": true, "7.4.1": true, "7.7.3": true, "7.2.1": false,
		"8.9.0": false, "6.5.0": false, "6.x": false, "7.x": true, "7.*": true, "8.x": false, "": false, "latest": false, "7.8.0": false, "fork/7.7.3": false} {
		if got := plusSchema(v); got != want {
			t.Errorf("plusSchema(%q) = %v", v, got)
		}
	}
	for _, tc := range []struct {
		v          string
		checks, ok bool
	}{
		{"8.7.0", false, true}, {"8.8.0", true, true}, {"8.9.0", true, true}, {"9.0.0", false, true}, {"9.2.0", false, true}, {"9.3.3", true, true},
		{"7.7.3", false, true}, {"", true, true}, {"latest", true, true}, {"7.x", false, true}, {"8.*", true, true}, {"9.x", true, true},
		{"10.x", false, false}, {"9.4.0", false, false}, {"fork/9.3.3", false, false},
		{"6.5.0", false, true}, {"6.x", false, true}, {"5.x", false, false},
	} {
		if checks, ok := checksLockfile(tc.v); checks != tc.checks || ok != tc.ok {
			t.Errorf("checksLockfile(%q) = %v, %v", tc.v, checks, ok)
		}
	}
}

// Which WORKSPACE file Bazel reads: Bazel 6 and 7.0 always, 7.1 to 7.7
// unless --noenable_workspace, 8 only with --enable_workspace, 9 never;
// with Bzlmod on, WORKSPACE.bzlmod replaces WORKSPACE and WORKSPACE.bazel
// (checked with bazel query and WORKSPACE files that fail, Bazel 6.5.0,
// 7.0.2, 7.7.3, 8.0.0, 8.9.0, 9.0.0 and 9.3.3; #157).
func TestWorkspaceRead(t *testing.T) {
	install := func(a string) string {
		return `load("@rules_jvm_external//:defs.bzl", "maven_install")` + "\n" + `maven_install(artifacts = ["w:` + a + `:1"])` + "\n"
	}
	const module = `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["m:module:1"])
`
	for _, tc := range []struct {
		name, bazel, rc string
		files           map[string]string
		dirs            []string
		deps, stop      string
		warning, err    string
	}{
		{name: "Bazel 7.7", bazel: "7.7.3", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1,w:plain:1"},
		{name: "Bazel 7.7 without WORKSPACE", bazel: "7.7.3", rc: "common --noenable_workspace\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1",
			warning: "WORKSPACE: Bazel 7.7.3 does not read WORKSPACE files with --noenable_workspace, so its maven_install rules are not checked"},
		{name: "Bazel 8.9", bazel: "8.9.0", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1",
			warning: "WORKSPACE: Bazel 8.9.0 reads WORKSPACE files only with --enable_workspace, so its maven_install rules are not checked"},
		{name: "Bazel 8.9 with WORKSPACE", bazel: "8.9.0", rc: "build --enable_workspace\n", files: map[string]string{"WORKSPACE.bazel": install("bazel")}, deps: "m:module:1,w:bazel:1"},
		{name: "an 8.x track", bazel: "8.x", files: map[string]string{"WORKSPACE.bazel": install("bazel")}, deps: "m:module:1",
			warning: "WORKSPACE.bazel: Bazel 8.x reads WORKSPACE files only with --enable_workspace"},
		{name: "Bazel 9.0 takes the option and ignores it", bazel: "9.0.0", rc: "common --enable_workspace\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1",
			warning: "WORKSPACE: Bazel 9.0.0 does not read WORKSPACE files, so its maven_install rules are not checked"},
		{name: "no version", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1",
			warning: "WORKSPACE: the latest Bazel, as no version is set, does not read WORKSPACE files (set an older version in .bazelversion or USE_BAZEL_VERSION for them), so its maven_install rules are not checked"},
		{name: "Bazel 7.1 without WORKSPACE", bazel: "7.1.2", rc: "common --noenable_workspace\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1",
			warning: "WORKSPACE: Bazel 7.1.2 does not read WORKSPACE files with --noenable_workspace"},
		{name: "Bazel 5", bazel: "5.4.1", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			warning: "Bazel 5.4.1 does not read MODULE.bazel without --experimental_enable_bzlmod, so its maven.install and maven.artifact tags are not checked"},
		{name: "Bazel 5 and --enable_workspace", bazel: "5.4.1", rc: "common --noenable_workspace\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			stop: "Bazel stops: --noenable_workspace :: Unrecognized option: --noenable_workspace"},
		// Bazel 5 reads MODULE.bazel only with --experimental_enable_bzlmod,
		// and WORKSPACE.bzlmod for WORKSPACE then; it stops at
		// --enable_bzlmod. Bazel 4 reads no MODULE.bazel (checked with Bazel
		// 4.2.4 and 5.4.1; #171).
		{name: "Bazel 5 with Bzlmod", bazel: "5.4.1", rc: "common --experimental_enable_bzlmod\n",
			files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "m:module:1,w:bzlmod:1"},
		{name: "Bazel 5 and --enable_bzlmod", bazel: "5.4.1", rc: "build --enable_bzlmod\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			stop: "Bazel stops: --enable_bzlmod :: Unrecognized option: --enable_bzlmod", warning: "without --experimental_enable_bzlmod"},
		{name: "a 5.x track", bazel: "5.x", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			warning: "Bazel 5.x does not read MODULE.bazel without --experimental_enable_bzlmod"},
		{name: "Bazel 4", bazel: "4.2.4", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			warning: "Bazel 4.2.4 does not read MODULE.bazel, so its maven.install and maven.artifact tags are not checked"},
		{name: "Bazel 4 and --experimental_enable_bzlmod", bazel: "4.2.4", rc: "common --experimental_enable_bzlmod\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			stop: "Bazel stops: --experimental_enable_bzlmod :: Unrecognized option: --experimental_enable_bzlmod", warning: "Bazel 4.2.4 does not read MODULE.bazel,"},
		// Review of #157.
		{name: "a series jvmup does not know, Bzlmod off", bazel: "6.7.0", rc: "common --noenable_bzlmod\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			warning: "--noenable_bzlmod: Bazel 6.7.0 does not read MODULE.bazel, so its maven.install and maven.artifact tags are not checked"},
		{name: "Bazel 5, Bzlmod off", bazel: "5.4.1", rc: "common --experimental_enable_bzlmod=false\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "w:plain:1",
			warning: "--noenable_bzlmod: Bazel 5.4.1 does not read MODULE.bazel"},
		{name: "a version not known, Bzlmod off", bazel: "fork/7.7.3", rc: "common --noenable_bzlmod\n",
			files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "m:module:1,w:plain:1",
			warning: "WORKSPACE: the exact Bazel version is not known (fork/7.7.3)"},
		{name: "a version with user information", bazel: "u:s3cret@fork/8.9.0", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1,w:plain:1",
			warning: "WORKSPACE: the exact Bazel version is not known (fork/8.9.0)"},
		{name: "a WORKSPACE directory Bazel 9 does not read", bazel: "9.3.3", dirs: []string{"WORKSPACE"}, deps: "m:module:1"},
		{name: "a WORKSPACE directory Bazel 8 does not read", bazel: "8.9.0", dirs: []string{"WORKSPACE.bzlmod", "WORKSPACE"}, deps: "m:module:1"},
		{name: "a WORKSPACE directory, no version", dirs: []string{"WORKSPACE"}, deps: "m:module:1"},
		{name: "a WORKSPACE.bzlmod directory counts as missing", bazel: "7.7.3", dirs: []string{"WORKSPACE.bzlmod"}, files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1,w:plain:1"},
		{name: "a WORKSPACE.bazel directory counts as missing", bazel: "8.9.0", rc: "common --enable_workspace\n", dirs: []string{"WORKSPACE.bazel"}, files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1,w:plain:1"},
		{name: "a WORKSPACE directory Bazel reads", bazel: "7.7.3", dirs: []string{"WORKSPACE"}, err: readDirError()},
		{name: "a major jvmup does not know yet", bazel: "12.0.0", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1",
			warning: "WORKSPACE: Bazel 12.0.0 does not read WORKSPACE files, so its maven_install rules are not checked"},
		{name: "an empty WORKSPACE is no news", bazel: "9.3.3", files: map[string]string{"WORKSPACE": "# empty\n"}, deps: "m:module:1"},
		{name: "a version not known", bazel: "fork/8.9.0", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1,w:plain:1",
			warning: "WORKSPACE: the exact Bazel version is not known (fork/8.9.0), so jvmup cannot tell whether Bazel reads it (Bazel 8 only with --enable_workspace, 9 and later not at all); jvmup reads it"},
		{name: "WORKSPACE.bzlmod", bazel: "7.7.3", files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bazel": install("bazel"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "m:module:1,w:bzlmod:1"},
		{name: "WORKSPACE.bzlmod, Bazel 7.0", bazel: "7.0.2", files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "m:module:1,w:bzlmod:1"},
		{name: "WORKSPACE.bzlmod, Bzlmod off", bazel: "7.7.3", rc: "common --noenable_bzlmod\n", files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "w:plain:1"},
		{name: "WORKSPACE.bzlmod, Bazel 6.5", bazel: "6.5.0", files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "w:plain:1"},
		{name: "WORKSPACE.bzlmod, Bazel 6.5 with Bzlmod", bazel: "6.5.0", rc: "common --enable_bzlmod\n", files: map[string]string{"WORKSPACE": install("plain"), "WORKSPACE.bzlmod": install("bzlmod")}, deps: "m:module:1,w:bzlmod:1"},
		// Bazel 6 and 7.0 do not know the option (checked with 6.5.0 and 7.0.2).
		{name: "Bazel 6.5 and --enable_workspace", bazel: "6.5.0", rc: "common --enable_bzlmod --enable_workspace=yes\n", files: map[string]string{"WORKSPACE": install("plain")}, deps: "m:module:1,w:plain:1",
			stop: "Bazel stops: --enable_workspace=yes :: Unrecognized option: --enable_workspace=yes"},
		// Nothing else to check.
		{name: "only WORKSPACE, Bazel 9.3", bazel: "9.3.3", files: map[string]string{"MODULE.bazel": "", "WORKSPACE": install("plain")},
			err: "; Bazel 9.3.3 does not read WORKSPACE files, so the maven_install rules in WORKSPACE are not checked"},
		{name: "only WORKSPACE, Bazel 6.5", bazel: "6.5.0", files: map[string]string{"MODULE.bazel": module, "WORKSPACE": "# empty\n"},
			err: "no rules_jvm_external maven_install found in", warning: "Bazel 6.5.0 does not read MODULE.bazel without --enable_bzlmod"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			files := map[string]string{"MODULE.bazel": module, ".bazelrc": tc.rc}
			maps.Copy(files, tc.files)
			dir := t.TempDir()
			write(t, dir, files)
			for _, d := range tc.dirs {
				if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				if tc.warning != "" && !strings.Contains(err.Error(), tc.warning) {
					t.Errorf("error %v, want %q", err, tc.warning)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range p.Modules {
				for _, d := range m.Dependencies {
					got = append(got, d.Group+":"+d.Artifact+":"+d.Version)
				}
			}
			if strings.Join(got, ",") != tc.deps {
				t.Errorf("deps %q, want %q", strings.Join(got, ","), tc.deps)
			}
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			warnings := strings.Join(p.Warnings, "\n")
			if tc.warning == "" && strings.Contains(warnings, "WORKSPACE") || !strings.Contains(warnings, tc.warning) {
				t.Errorf("warnings %q, want %q", warnings, tc.warning)
			}
		})
	}
}

// Bazel 6 reads the lock file only with Bzlmod on and --lockfile_mode=update
// or error (off by default but in 6.3.0); 6.4 and 6.5 read schema 3, as 7.0
// does, and name it "Lock file" in their messages (checked with Bazel
// 6.5.0); 6.0 and 6.1 have none, and 6.2 and 6.3 read any schema, which
// jvmup does not model (RepositoryOptions and BazelLockFileFunction from
// 6.0.0 to 6.5.0; #157).
func TestLockedVersionBazel6(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	sum := sha256.Sum256([]byte(module))
	graph := func(schema int, moduleHash string) string {
		return fmt.Sprintf(`{"lockFileVersion": %d, "moduleFileHash": "%s", "moduleDepGraph": {"<root>": {"deps": {"rules_jvm_external": "rules_jvm_external@7.1"}}}}`, schema, moduleHash)
	}
	current, stale := graph(3, hex.EncodeToString(sum[:])), graph(3, "00")
	const update = " Please run `bazel mod deps --lockfile_mode=update` to update your lockfile."
	for _, tc := range []struct {
		name, bazel, rc, lock string
		rje, stop, warning    string
	}{
		{name: "off by default", bazel: "6.5.0", rc: "common --enable_bzlmod\n", lock: current, rje: "6.7",
			warning: "--lockfile_mode=off (the default of Bazel 6.5.0): MODULE.bazel.lock is not used"},
		{name: "update", bazel: "6.5.0", rc: "common --enable_bzlmod --lockfile_mode=update\n", lock: current, rje: "7.1"},
		{name: "update, Bazel 6.6", bazel: "6.6.0", rc: "common --enable_bzlmod --lockfile_mode=update\n", lock: current, rje: "7.1"},
		{name: "a 6.x track, update", bazel: "6.x", rc: "common --enable_bzlmod --lockfile_mode=update\n", lock: current, rje: "7.1"},
		{name: "out of date, error mode", bazel: "6.5.0", rc: "common --enable_bzlmod --lockfile_mode=error\n", lock: stale, rje: "6.7",
			stop: "Bazel stops: Lock file is no longer up-to-date because: the root MODULE.bazel has been modified." + update},
		{name: "another schema, error mode", bazel: "6.4.0", rc: "common --enable_bzlmod --lockfile_mode=error\n", lock: graph(6, "00"), rje: "6.7",
			stop: "Bazel stops: Lock file is no longer up-to-date because: the version of the lockfile is not compatible with the current Bazel." + update},
		{name: "no lock file in 6.1", bazel: "6.1.0", rc: "common --enable_bzlmod\n", lock: stale, rje: "6.7",
			warning: "Bazel 6.1.0 has no lock file, so MODULE.bazel.lock is not used"},
		// Bazel 6.0 and 6.1 do not know --lockfile_mode (checked with Bazel
		// 6.0.0 and 6.1.2; #171).
		{name: "no --lockfile_mode in 6.1", bazel: "6.1.0", rc: "common --enable_bzlmod --lockfile_mode=error\n", lock: stale, rje: "6.7",
			stop: "Bazel stops: --lockfile_mode=error :: Unrecognized option: --lockfile_mode=error"},
		{name: "6.3.0 reads it by default", bazel: "6.3.0", rc: "common --enable_bzlmod\n", lock: current, rje: "6.7",
			warning: "MODULE.bazel.lock: Bazel 6.3.0 reads it whatever its schema, which jvmup does not model, so jvmup cannot tell whether Bazel stops at it; the rules_jvm_external version is the root module's bazel_dep"},
		{name: "6.3.2 does not", bazel: "6.3.2", rc: "common --enable_bzlmod\n", lock: current, rje: "6.7", warning: "(the default of Bazel 6.3.2)"},
		{name: "6.2 in error mode", bazel: "6.2.1", rc: "common --enable_bzlmod --lockfile_mode=error\n", lock: stale, rje: "6.7",
			warning: "MODULE.bazel.lock: Bazel 6.2.1 reads it whatever its schema"},
		{name: "Bzlmod off: no lock file read", bazel: "6.5.0", rc: "common --lockfile_mode=error\n", lock: stale},
		// Bazel 5 reads no lock file, not even a broken one (checked with
		// Bazel 5.4.1; #171).
		{name: "no lock file in 5.4", bazel: "5.4.1", rc: "common --experimental_enable_bzlmod\n", lock: "{", rje: "6.7",
			warning: "Bazel 5.4.1 has no lock file, so MODULE.bazel.lock is not used"},
		{name: "no lock file in a 5.x track", bazel: "5.x", rc: "common --experimental_enable_bzlmod\n", lock: "{", rje: "6.7",
			warning: "Bazel 5.x has no lock file"},
		// Bazel 6.0 to 6.2 skip always lines (checked with Bazel 6.0.0, 6.1.2
		// and 6.2.0; #171).
		{name: "always lines in 6.1", bazel: "6.1.0", rc: "common --enable_bzlmod\nalways --lockfile_mode=error\n", lock: stale, rje: "6.7",
			warning: "Bazel 6.1.0 has no lock file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			files := map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock, ".bazelrc": tc.rc,
				"WORKSPACE": `maven_install(artifacts = ["w:x:1"])` + "\n"}
			p, _ := run(t, files)
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			if p.Build.RulesJVMExternal != tc.rje {
				t.Errorf("rules_jvm_external %q, want %q", p.Build.RulesJVMExternal, tc.rje)
			}
			if got := strings.Join(p.Warnings, "\n"); !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// Bazel stops at the first option of the .bazelrc files it does not know:
// --experimental_enable_bzlmod, --registry, --check_direct_dependencies
// and --ignore_dev_dependency from 5.0, --enable_bzlmod,
// --override_module, --allow_yanked_versions and
// --check_bazel_compatibility from 6.0, --lockfile_mode from 6.2,
// --enable_workspace from 7.1 and --incompatible_use_plus_in_repo_names
// from 7.3 (checked with Bazel 4.2.4, 5.4.1, 6.0.0, 6.1.2, 6.2.0, 7.0.2,
// 7.2.1 and 7.3.0; #171). A track is its newest release.
func TestOptionStop(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	unknown := func(arg string) string { return "Bazel stops: " + arg + " :: Unrecognized option: " + arg }
	for _, tc := range []struct {
		name, bazel, rc, stop string
	}{
		{name: "plus names, Bazel 7.2", bazel: "7.2.1", rc: "common --incompatible_use_plus_in_repo_names\n", stop: unknown("--incompatible_use_plus_in_repo_names")},
		{name: "plus names off, Bazel 7.2", bazel: "7.2.1", rc: "build --noincompatible_use_plus_in_repo_names\n", stop: unknown("--noincompatible_use_plus_in_repo_names")},
		{name: "plus names, Bazel 7.3", bazel: "7.3.0", rc: "common --incompatible_use_plus_in_repo_names\n"},
		{name: "plus names, a 7.x track", bazel: "7.x", rc: "common --incompatible_use_plus_in_repo_names\n"},
		{name: "plus names, a 6.x track", bazel: "6.x", rc: "common --enable_bzlmod --incompatible_use_plus_in_repo_names\n", stop: unknown("--incompatible_use_plus_in_repo_names")},
		{name: "lock file mode, two words, Bazel 6.1", bazel: "6.1.2", rc: "common --enable_bzlmod --lockfile_mode error\n", stop: unknown("--lockfile_mode")},
		{name: "lock file mode, Bazel 6.2", bazel: "6.2.0", rc: "common --enable_bzlmod --lockfile_mode=update\n"},
		{name: "the first one, Bazel 5", bazel: "5.4.1", rc: "common --registry=https://registry.example/ --check_direct_dependencies=off\ncommon --allow_yanked_versions=all --enable_bzlmod\n",
			stop: unknown("--allow_yanked_versions=all")},
		{name: "override, Bazel 5", bazel: "5.4.1", rc: "build --ignore_dev_dependency --override_module=a=/x\n", stop: unknown("--override_module=a=/x")},
		{name: "compatibility, Bazel 5", bazel: "5.4.1", rc: "common --check_bazel_compatibility=warning\n", stop: unknown("--check_bazel_compatibility=warning")},
		{name: "registry, Bazel 4", bazel: "4.2.4", rc: "common --registry=https://registry.example/\n", stop: unknown("--registry=https://registry.example/")},
		{name: "a version not known", bazel: "fork/6.0.0", rc: "common --enable_bzlmod --lockfile_mode=update\n"},
		// Bazel before 6.3 skips always lines (checked with 6.2.0 and 7.0.2).
		{name: "an always line, Bazel 6.2", bazel: "6.2.0", rc: "always --incompatible_use_plus_in_repo_names\n"},
		{name: "an always line, Bazel 7.0", bazel: "7.0.2", rc: "always --incompatible_use_plus_in_repo_names\n", stop: unknown("--incompatible_use_plus_in_repo_names")},
		{name: "an option jvmup does not read", bazel: "6.0.0", rc: "common --enable_bzlmod --no_such_option\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			p, _ := run(t, map[string]string{"MODULE.bazel": module, ".bazelrc": tc.rc, "WORKSPACE": `maven_install(artifacts = ["w:x:1"])` + "\n"})
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
		})
	}
	// A credential in an option is not shown.
	if got := unknownOption("--registry=https://u:Secr3tPw171@registry.example/", "4.2.4"); !got {
		t.Error("--registry is not known to Bazel 4")
	}
	t.Setenv("USE_BAZEL_VERSION", "4.2.4")
	for _, rc := range []string{
		"common --registry=https://u:Secr3tPw171@registry.example/\n",
		`common "--registry=https://u:Secr3t Pw171@registry.example/"` + "\n",
		`common '--registry=https://u:Secr3t"Pw171@registry.example/'` + "\n",
		"common --registry=https://u:Secr3t<Pw171>@registry.example/\n",
		"common --registry=https://u:Secr3t`Pw171@registry.example/\n",
		"common --registry=//u:Secr3tPw171@registry.example/\n",
		"common --registry=https:/u:Secr3tPw171@registry.example/\n",
		"common --registry=u:Secr3tPw171@registry.example/\n",
		"common --registry=https://u:Secr3t@Pw171@registry.example/\n",
		`common "--override_module=a=https://u:Secr3t Pw171@registry.example/"` + "\n",
	} {
		p, _ := run(t, map[string]string{"MODULE.bazel": module, ".bazelrc": rc, "WORKSPACE": `maven_install(artifacts = ["w:x:1"])` + "\n"})
		if strings.Contains(p.Build.Stop, "Pw171") || strings.Contains(p.Stop, "Pw171") || !strings.Contains(p.Build.Stop, "=***@registry.example/ :: Unrecognized option: --") {
			t.Errorf("%q: stop %q", rc, p.Build.Stop)
		}
	}
}

// Bazel crashes at a lock file key it cannot read, and at a lockFileVersion
// too large for an int in 6.4 to 7.1; it stops at a field of the wrong
// kind in the schemas of 7.2 to 8.7 too (checked with Bazel 6.5.0, 7.0.2,
// 7.1.2, 7.2.1, 7.7.3, 8.0.0, 8.4.2, 8.7.0, 8.9.0, 9.1.0 and 9.3.3; #171).
func TestLockedVersionCrashes(t *testing.T) {
	t.Setenv("BZLMOD_ALLOW_YANKED_VERSIONS", "")
	const module = `bazel_dep(name = "rules_jvm_external", version = "6.7")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	const crash = "Bazel stops: it crashes at a MODULE.bazel.lock whose "
	const failed = "Bazel stops: Failed to read and parse the MODULE.bazel.lock file: "
	const retry = " Try deleting it and rerun the build."
	lock := func(schema int, top string) string {
		return fmt.Sprintf(`{"lockFileVersion": %d, "registryFileHashes": {}, %s}`, schema, top)
	}
	for _, tc := range []struct {
		name, bazel, lock, stop string
		warning, noWarning      string
	}{
		{name: "an extension ID without %, Bazel 9.3", bazel: "9.3.3", lock: lock(28, `"moduleExtensions": {"//:ext.bzl": {}}`),
			stop: crash + "moduleExtensions name an extension ID Bazel cannot read (IndexOutOfBoundsException)"},
		{name: "an extension ID that is no label, Bazel 7.7", bazel: "7.7.3", lock: lock(13, `"moduleExtensions": {"foo%ext": {}}`),
			stop: crash + "moduleExtensions name an extension ID Bazel cannot read (JsonParseException: Unable to parse ModuleExtensionID bzl file label)"},
		{name: "a ~ in the repository, Bazel 8.0", bazel: "8.0.0", lock: lock(16, `"moduleExtensions": {"@@a~b//:ext.bzl%ext": {}}`),
			stop: crash + "moduleExtensions name an extension ID Bazel cannot read (JsonParseException: Unable to parse ModuleExtensionID bzl file label)"},
		{name: "a ~ in the repository, Bazel 7.7", bazel: "7.7.3", lock: lock(13, `"moduleExtensions": {"@@a~b//:ext.bzl%ext": {}}`)},
		{name: "a yanked version without @, Bazel 8.9", bazel: "8.9.0", lock: lock(28, `"selectedYankedVersions": {"a": "r"}`),
			stop: crash + "selectedYankedVersions name a module Bazel cannot read (IndexOutOfBoundsException)"},
		{name: "a yanked version Bazel cannot parse, Bazel 8.4", bazel: "8.4.2", lock: lock(18, `"selectedYankedVersions": {"a@1..0": "r"}`),
			stop: crash + "selectedYankedVersions name a module Bazel cannot read (JsonParseException: Unable to parse ModuleKey)"},
		{name: "a version number too large for an int, Bazel 8.0", bazel: "8.0.0", lock: lock(16, `"selectedYankedVersions": {"a@99999999999": "r"}`),
			stop: failed + "its selectedYankedVersions name a module whose version has a number too large for Bazel to read." + retry},
		{name: "a version number too large for an int, Bazel 8.4", bazel: "8.4.2", lock: lock(18, `"selectedYankedVersions": {"a@99999999999": "r"}`)},
		{name: "a facts key without %, Bazel 8.7", bazel: "8.7.0", lock: lock(24, `"facts": {"//:ext.bzl": {}}`),
			stop: crash + "facts name an extension ID Bazel cannot read (IndexOutOfBoundsException)"},
		{name: "facts are not read by Bazel 8.4", bazel: "8.4.2", lock: lock(18, `"facts": {"//:ext.bzl": {}}`)},
		{name: "no envVariables, Bazel 7.2", bazel: "7.2.1", lock: lock(11, `"moduleExtensions": {"//:ext.bzl%ext": {"general": {"bzlTransitiveDigest": "eA==", "usagesDigest": "eQ==", `+
			`"recordedFileInputs": {}, "recordedDirentsInputs": {}, "generatedRepoSpecs": {}}}}`),
			stop: failed + "a module extension in it has no envVariables." + retry},
		{name: "another schema is not checked", bazel: "8.9.0", lock: lock(24, `"selectedYankedVersions": {"a": "r"}`)},
		// A track warns, as for any problem (#145).
		{name: "a track reads its newest schema", bazel: "9.x", lock: lock(28, `"selectedYankedVersions": {"a": "r"}`),
			warning: "MODULE.bazel.lock cannot be parsed: its selectedYankedVersions name a module Bazel cannot read"},
		{name: "a track, another schema", bazel: "8.x", lock: lock(24, `"selectedYankedVersions": {"a": "r"}`), noWarning: "cannot be parsed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			p, _ := run(t, map[string]string{"MODULE.bazel": module, "MODULE.bazel.lock": tc.lock})
			if p.Build.Stop != tc.stop || p.Stop != tc.stop {
				t.Errorf("stop %q, model stop %q, want %q", p.Build.Stop, p.Stop, tc.stop)
			}
			got := strings.Join(p.Warnings, "\n")
			if !strings.Contains(got, tc.warning) || tc.noWarning != "" && strings.Contains(got, tc.noWarning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// readDirError is what reading a directory as a file says.
func readDirError() string {
	if runtime.GOOS == "windows" {
		return "Incorrect function"
	}
	return "is a directory"
}
