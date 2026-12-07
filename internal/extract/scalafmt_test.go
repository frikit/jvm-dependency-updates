package extract

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestScalafmtVersion(t *testing.T) {
	for _, tc := range []struct {
		name, conf string
		version    string
		line       int
		ok         bool
	}{
		{"quoted", "version = \"3.8.3\"\nrunner.dialect = scala213\n", "3.8.3", 1, true},
		{"unquoted", "maxColumn = 120\nversion=3.8.3\n", "3.8.3", 2, true},
		{"colon", "version: \"3.7.17\"", "3.7.17", 1, true},
		{"quoted key", "\"version\" = \"3.8.0\"", "3.8.0", 1, true},
		{"CRLF and comments", "# style\r\n// more\r\nversion = 3.8.3 # pinned\r\n", "3.8.3", 3, true},
		{"trailing comment without space", "version = 3.8.3// pinned", "3.8.3", 1, true},
		{"indented", "  version = \"3.8.3\"\n", "3.8.3", 1, true},
		{"last one wins", "version = 3.7.0\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"inside an object", "fileOverride {\n  \"glob:**/*.sbt\" {\n    version = 2.7.5\n  }\n}\nversion = 3.8.3\n", "3.8.3", 6, true},
		{"only inside an object", "rewrite {\n  version = 1\n}\n", "", 0, false},
		{"one-line object", "align { version = 1 }\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"brace in a string", "project.excludeFilters = [\"{\"]\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"other key with the prefix", "versionOverride = 1\n", "", 0, false},
		{"commented out", "# version = 3.8.3\n", "", 0, false},
		{"substitution", "version = ${?SCALAFMT_VERSION}\n", "${?SCALAFMT_VERSION}", 1, true},
		{"empty", "version = \"\"\n", "", 1, true},
		{"none", "maxColumn = 100\n", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, line, ok := scalafmtVersion(tc.conf)
			if v != tc.version || line != tc.line || ok != tc.ok {
				t.Fatalf("got %q line %d ok %v", v, line, ok)
			}
		})
	}
}

func writeScalafmt(t *testing.T, conf string) string {
	t.Helper()
	root := t.TempDir()
	if conf != "" {
		if err := os.WriteFile(filepath.Join(root, ScalafmtConf), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestScalafmt(t *testing.T) {
	for _, tc := range []struct {
		name, conf, version, unchecked, warning string
		none                                    bool
	}{
		{name: "release", conf: "version = \"3.8.3\"\n", version: "3.8.3"},
		{name: "substitution", conf: "version = ${?V}\n", version: "${?V}", unchecked: "scalafmt version is a substitution"},
		{name: "empty", conf: "version = \"\"\n", unchecked: "scalafmt version is empty"},
		{name: "no version", conf: "maxColumn = 100\n", none: true, warning: "sets no version"},
		{name: "no file", none: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeScalafmt(t, tc.conf)
			d, warning := Scalafmt(root)
			if (tc.warning == "") != (warning == "") || !strings.Contains(warning, tc.warning) {
				t.Fatalf("warning %q", warning)
			}
			if tc.none {
				if d != nil {
					t.Fatalf("unexpected %+v", d)
				}
				return
			}
			want := model.Dependency{
				Group: "org.scalameta", Artifact: "scalafmt-core_2.13", Name: "scalafmt", Version: tc.version,
				Kind: model.KindBuildDep, Source: &model.Source{File: filepath.Join(root, ScalafmtConf), Line: 1}, UncheckedReason: tc.unchecked,
			}
			if d == nil || !reflect.DeepEqual(*d, want) {
				t.Fatalf("got %+v, want %+v", d, want)
			}
		})
	}
}

func TestAddScalafmt(t *testing.T) {
	root := writeScalafmt(t, "version = 3.8.3\n")
	repos := []model.Repository{model.MavenCentral}
	existing := &model.Project{Modules: []model.Module{{Name: "app"}, {Name: "build", Dependencies: []model.Dependency{{Group: "g", Artifact: "a", Version: "1"}}}}}
	AddScalafmt(existing, root, "build", repos)
	if len(existing.Modules) != 2 || len(existing.Modules[1].Dependencies) != 2 || existing.Modules[1].Dependencies[1].Name != "scalafmt" || existing.Modules[1].Repositories != nil {
		t.Fatalf("existing module: %+v", existing.Modules)
	}
	created := &model.Project{Modules: []model.Module{{Name: "app"}}}
	AddScalafmt(created, root, "build", repos)
	if len(created.Modules) != 2 || created.Modules[1].Name != "build" || !reflect.DeepEqual(created.Modules[1].Repositories, repos) || len(created.Modules[1].Dependencies) != 1 {
		t.Fatalf("created module: %+v", created.Modules)
	}
	warned := &model.Project{}
	AddScalafmt(warned, writeScalafmt(t, "maxColumn = 1\n"), "build", repos)
	if len(warned.Modules) != 0 || len(warned.Warnings) != 1 {
		t.Fatalf("no version: %+v", warned)
	}
	untouched := &model.Project{}
	AddScalafmt(untouched, writeScalafmt(t, ""), "build", repos)
	if !reflect.DeepEqual(untouched, &model.Project{}) {
		t.Fatalf("no file: %+v", untouched)
	}
}
