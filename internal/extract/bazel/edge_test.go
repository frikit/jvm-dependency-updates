package bazel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

func TestCoordinate(t *testing.T) {
	src := &model.Source{File: "WORKSPACE", Line: 1}
	for in, want := range map[string]string{
		"g:a":                        "g:a:",
		"g:a:1.0":                    "g:a:1.0",
		"g:a:1.0@aar":                "g:a:1.0",
		"g:a:jar:1.0":                "g:a:1.0",
		"g:a:test-jar:1.0":           "g:a:1.0",
		"g:a:1.0:sources":            "g:a:1.0",
		"g:a:1.0:sources@jar":        "g:a:1.0",
		"g:a:pom:tests:1.0":          "g:a:1.0",
		"g:a:x:y:z:1":                ":g:a:x:y:z:1: cannot parse Maven coordinate",
		"nocolon":                    ":nocolon: cannot parse Maven coordinate",
		"org.clojure:clojure:1.12.0": "org.clojure:clojure:1.12.0 language",
	} {
		d := coordinate(starlark.Value{Kind: starlark.String, Str: in}, src)
		got := d.Group + ":" + d.Artifact + ":" + d.Version
		if d.Kind != model.KindLibrary && d.Kind != "" {
			got += " " + d.Kind
		}
		if d.UncheckedReason != "" {
			got += " " + d.UncheckedReason
		}
		if got != want {
			t.Errorf("coordinate(%q) = %q, want %q", in, got, want)
		}
	}
	d := coordinate(starlark.Value{Kind: starlark.String, Str: "g:a:${V}", Unknown: "unresolved name V"}, src)
	if d.Version != "${V}" || d.UncheckedReason != "unresolved name V" {
		t.Errorf("unresolved: %+v", d)
	}
}

func TestIsExtensionAndLabelPath(t *testing.T) {
	for _, tc := range []struct {
		label string
		self  bool
		want  bool
	}{
		{"@rules_jvm_external//:extensions.bzl", false, true},
		{"@@rules_jvm_external+//:extensions.bzl", false, true},
		{"@rules_jvm_external//:other.bzl", false, false},
		{"//:extensions.bzl", true, true},
		{"//:extensions.bzl", false, false},
		{":extensions.bzl", true, true},
		{":extensions.bzl", false, false},
	} {
		if got := isExtension(tc.label, tc.self); got != tc.want {
			t.Errorf("isExtension(%q, %v) = %v", tc.label, tc.self, got)
		}
	}
	root := filepath.FromSlash("/r")
	for label, want := range map[string]string{
		"//bazel:java.MODULE.bazel": filepath.Join(root, "bazel", "java.MODULE.bazel"),
		"@//:x.MODULE.bazel":        filepath.Join(root, "x.MODULE.bazel"),
		"@@//a/b:c/d.MODULE.bazel":  filepath.Join(root, "a", "b", "c", "d.MODULE.bazel"),
		"//:../escape.MODULE.bazel": "",
		"//pkg":                     "",
		"//pkg:":                    "",
		"@other//:x.MODULE.bazel":   "",
	} {
		got, ok := labelPath(root, starlark.Value{Kind: starlark.String, Str: label})
		if got != want || ok != (want != "") {
			t.Errorf("labelPath(%q) = %q, %v; want %q", label, got, ok, want)
		}
	}
	if _, ok := labelPath(root, starlark.Value{Kind: starlark.Unknown, Expr: "L"}); ok {
		t.Error("unknown label resolved")
	}
}

func TestBzlmodEdgeCases(t *testing.T) {
	p, _ := run(t, map[string]string{"MODULE.bazel": "\ufeff" + `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(
    name = NAME,
    repositories = [
        "m2Local",
        maven.repository(url = "https://u:p@nexus.example.com/m2"),
        {"repo_url": "https://other.example.com/m2"},
        None,
        "https://repo1.maven.org/maven2",
    ] + MORE,
    boms = ["g:bom:1", BOM],
    artifacts = [
        {"group": "g", "artifact": "dict", "version": "1"},
        maven.artifact(group = "g", artifact = "t", version = "1", testonly = True),
        other.thing(),
        V,
    ] + EXTRA,
)
maven.install(name = "second", artifacts = ARTIFACTS, boms = 1)
include(LABEL)
if X:
    maven.install(artifacts = ["hidden:x:1"])
`})
	if len(p.Modules) != 2 {
		t.Fatalf("modules %+v", p.Modules)
	}
	m := p.Modules[0]
	if got := strings.Join(deps(m), " | "); got != "g:bom:1 bom @MODULE.bazel:11 | g:dict:1 @MODULE.bazel:13 | g:t:1 test @MODULE.bazel:14" {
		t.Errorf("deps %s", got)
	}
	if ids := repoIDs(m); ids != "https://nexus.example.com/m2,https://other.example.com/m2,central" {
		t.Errorf("repositories %s", ids)
	}
	w := strings.Join(p.Warnings, "\n")
	for _, want := range []string{
		"repository name ${NAME} could not be evaluated",
		"m2Local repository",
		"repositories partly evaluated: unresolved name MORE",
		"repository  could not be evaluated: not a string",
		"boms entry could not be evaluated: unresolved name BOM",
		"unsupported artifact other.thing(...)",
		"artifacts entry could not be evaluated: unresolved name V",
		"artifacts could not be evaluated: unresolved name ARTIFACTS",
		"boms could not be evaluated",
		"include of  was not followed",
		"maven.install in a if block was not read",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("no warning %q in\n%s", want, w)
		}
	}
	if strings.Contains(w, "u:p@") {
		t.Errorf("credentials in warnings:\n%s", w)
	}
}

func TestUnreadableFiles(t *testing.T) {
	workspaceBazel(t)
	for _, name := range []string{"MODULE.bazel", "WORKSPACE"} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil {
			t.Errorf("%s is a directory: no error", name)
		}
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"MODULE.bazel": `include("//:missing.MODULE.bazel")`,
	})
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), "missing.MODULE.bazel") {
		t.Errorf("missing include: %v", err)
	}
	write(t, dir, map[string]string{"MODULE.bazel": "", "WORKSPACE": "maven_install(artifacts = ['a:b:1'\n"})
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), "is never closed") {
		t.Errorf("bad WORKSPACE: %v", err)
	}
}

func TestIncludeCycle(t *testing.T) {
	p, _ := run(t, map[string]string{
		"MODULE.bazel": `include("//:a.MODULE.bazel")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`,
		"a.MODULE.bazel": `include("//:MODULE.bazel")`,
	})
	if len(p.Modules) != 1 || len(p.Modules[0].Dependencies) != 1 {
		t.Errorf("modules %+v", p.Modules)
	}
}
