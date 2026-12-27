package amper

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestErrorsEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"module not a map", map[string]string{"module.yaml": "- a\n"}, "module.yaml: line 1: expected a map"},
		{"apply not a list", map[string]string{"module.yaml": "apply: x\n"}, "line 1: apply must be a list"},
		{"apply empty path", map[string]string{"module.yaml": "apply:\n  - ''\n"}, "line 2: apply needs template paths"},
		{"dependencies not a list", map[string]string{"module.yaml": "dependencies: a:b:1\n"}, "line 1: dependencies must be a list"},
		{"bom without coordinates", map[string]string{"module.yaml": "dependencies:\n  - bom: ''\n"}, "line 2: bom needs coordinates"},
		{"repositories not a list", map[string]string{"module.yaml": "repositories: x\n"}, "line 1: repositories must be a list"},
		{"repository without url", map[string]string{"module.yaml": "repositories:\n  - id: x\n"}, "line 2: a repository needs a url"},
		{"repository without scheme", map[string]string{"module.yaml": "repositories:\n  - nexus.example.com/m2\n"}, `line 2: invalid repository url "nexus.example.com/m2"`},
		{"module path not text", map[string]string{"project.yaml": "modules:\n  - [a]\n"}, "line 2: a module must be a path"},
		{"bad glob", map[string]string{"project.yaml": "modules:\n  - 'a['\n"}, "line 2: syntax error in pattern"},
		{"bad project yaml", map[string]string{"project.yaml": "modules: [\n"}, "project.yaml: line 1: unterminated flow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extractor{}.Extract(t.Context(), write(t, tc.files), extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// A URL whose password net/url rejects (a bad % escape) or reads as the
// host (an unencoded /) is refused with a warning that quotes it without the
// password; an @ in the path of a dotted host keeps that host.
func TestRepositoryPasswordsRefused(t *testing.T) {
	for _, raw := range []string{"https://user:s3cret%zz@nexus.example.com/m2", "https://user:12/s3cret@nexus.example.com/m2", "https://user:s3cret@nexus.example.com/%zz"} {
		dir := write(t, map[string]string{"module.yaml": "repositories:\n  - " + raw + "\n"})
		p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
		if err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(p)
		if strings.Contains(string(out), "s3cret") || strings.Contains(string(out), `"url":"https://nexus`) ||
			len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "is not searched") {
			t.Errorf("%s: %s", raw, out)
		}
	}
	dir := write(t, map[string]string{"module.yaml": "repositories:\n  - https://nexus.example.com/m2@v2\n"})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil || len(p.Warnings) != 0 || !slices.Contains(p.Modules[0].Repositories, model.Repository{ID: "https://nexus.example.com/m2@v2", URL: "https://nexus.example.com/m2@v2"}) {
		t.Errorf("got %+v, %v", p, err)
	}
}

func TestUnreadableInputs(t *testing.T) {
	for _, name := range []string{"project.yaml", "libs.versions.toml"} {
		t.Run(name, func(t *testing.T) {
			dir := write(t, map[string]string{"module.yaml": "dependencies:\n  - a:b:1\n"})
			if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil {
				t.Fatalf("%s is a directory: no error", name)
			}
		})
	}
}

func TestModuleEdgeCases(t *testing.T) {
	_, got := extractFiles(t, map[string]string{
		"project.yaml": "modules:\n  - '{app,lib}'\n  - app\n",
		"app/module.yaml": "apply:\n  - ../t.module-template.yaml\n  - //t.module-template.yaml\n" +
			"dependencies:\n  - swiftPackage:\n      path: ./local\n  - $libs.nocoords\n  - a\n  - :b:1\n  - a:b:c:d:e\n  - g:a:1@jvm\n" +
			"test-dependencies:\n",
		"lib/module.yaml":        "",
		"t.module-template.yaml": "dependencies:\n  - t:once:1\n",
		"libs.versions.toml":     "[versions]\nv = '2.0' # quoted\n[libraries]\nnocoords = { version.ref = \"v\" }\n",
	})
	want := map[string][]string{
		"app": {
			"t:once:1 dependencies t.module-template.yaml@2",
			":./local: dependencies app/module.yaml@5 unchecked(Swift package, not a Maven dependency)",
			":$libs.nocoords:2.0 dependencies libs.versions.toml@2 unchecked(catalog entry has no module coordinates)",
			":a: dependencies app/module.yaml@8 unchecked(cannot read coordinates a)",
			"::b:1: dependencies app/module.yaml@9 unchecked(cannot read coordinates :b:1)",
			":a:b:c:d:e: dependencies app/module.yaml@10 unchecked(cannot read coordinates a:b:c:d:e)",
			"g:a:1 dependencies app/module.yaml@11",
		},
		"lib": {},
	}
	for k, v := range got {
		if len(v) == 0 {
			got[k] = []string{}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestExpandBraces(t *testing.T) {
	for in, want := range map[string][]string{
		"a":           {"a"},
		"{a,b}/c":     {"a/c", "b/c"},
		"x{1,2}{a,b}": {"x1a", "x1b", "x2a", "x2b"},
		"open{":       {"open{"},
		"close}":      {"close}"},
		"{}":          {""},
	} {
		if got, ok := expandBraces(in); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("expandBraces(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCatalogEdgeCases(t *testing.T) {
	libs := catalogLibraries("f", `[versions]
ktor = { strictly = "3.0.0" }
[libraries]
a = { module = "g:a", version.ref = "ktor" } # comment
b = { group = 'g', name = "b", version = { prefer = "1.0" } }
c = { module = "g:c", version = { require = "2.0", reject = ["2.1", "2.2"] } }
d = "g:d"
e-f_g = "g:e:3"
"quoted" = "g:q:1"
top = "ignored"
[plugins]
p = "g:p:1"
`)
	got := map[string]string{}
	for k, l := range libs {
		got[k] = l.group + ":" + l.artifact + ":" + l.version
	}
	want := map[string]string{
		"a": "g:a:3.0.0", "b": "g:b:1.0", "c": "g:c:2.0", "d": "g:d:", "e.f.g": "g:e:3", "quoted": "g:q:1",
		"top": "ignored::", // a shorthand without a colon is all group
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// Deeply nested inline tables used to copy the key path at every level,
// quadratic in the line length; a line of a few megabytes ran out of memory.
func TestCatalogHostileNesting(t *testing.T) {
	libs := catalogLibraries("f", "[libraries]\na = "+strings.Repeat("{b = ", 300_000)+"\"x\"\nok = \"g:a:1\"\n")
	if len(libs) != 1 || libs["ok"].version != "1" {
		t.Fatalf("got %v", libs)
	}
	deep := "[libraries]\na = { module = \"g:a\", x = " + strings.Repeat("{ y = ", maxCatalogPath) + "\"z\"\n"
	if libs := catalogLibraries("f", deep); libs["a"].artifact != "a" {
		t.Errorf("entries before the bound are kept: %v", libs)
	}
}

func FuzzCatalogLibraries(f *testing.F) {
	for _, s := range []string{
		"[versions]\nktor = \"3.2.0\"\n[libraries]\nktor-client = { module = \"io.ktor:ktor-client-core\", version.ref = \"ktor\" }\n",
		"[libraries]\nb = { group = 'g', name = \"b\", version = { prefer = \"1.0\" } }\nd = \"g:d:1\" # c\n",
		"[libraries]\nc = { module = \"g:c\", version = { require = \"2.0\", reject = [\"2.1\"] } }\n",
		"[libraries]\na = {{{{ b = \"\\u00e9\" }}}}\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		lines := strings.Count(data, "\n") + 1
		for k, l := range catalogLibraries("f", data) {
			if l.line < 0 || l.line > lines || l.file != "f" {
				t.Fatalf("%s: %+v outside %d lines", k, l, lines)
			}
		}
	})
}

func TestTooManyAlternatives(t *testing.T) {
	dir := write(t, map[string]string{"project.yaml": "modules:\n  - \"" + strings.Repeat("{a,b}", 40) + "\"\n"})
	if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{}); err == nil || !strings.Contains(err.Error(), "project.yaml: line 2: more than 1000 alternatives in a path") {
		t.Errorf("error %v", err)
	}
}
