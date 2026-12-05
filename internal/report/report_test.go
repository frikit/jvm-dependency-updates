package report

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/frikit/jvmup/internal/check"
	"github.com/frikit/jvmup/internal/model"
)

func example() *check.Report {
	p := &model.Project{SchemaVersion: 1, Tool: "sbt", Warnings: []string{"export warning"}, Modules: []model.Module{}}
	mk := func(module, a, v, status string) check.Result {
		return check.Result{Module: module, Dependency: model.Dependency{Group: "org.test", Artifact: a, Version: v}, Status: status}
	}
	lib := mk("app", "cats-core_2.13", "2.9.0", "outdated")
	lib.Dependency.Name = "cats-core"
	lib.Patch = "2.9.1"
	lib.Minor = "2.13.0"
	lib.Latest = lib.Minor
	lib.RepositoryID = "central"
	plugin := mk("app", "formatter", "1", "outdated")
	plugin.Dependency.Kind = model.KindPlugin
	plugin.Major = "2"
	plugin.Latest = "2"
	plugin.RepositoryID = "plugins"
	absent := mk("app", "internal", "1", "missing")
	absent.Reason = "missing from declared repositories"
	dynamic := mk("tools", "changing", "1.+", "unchecked")
	dynamic.Reason = "dynamic version"
	current := mk("app", "stable", "3", "current")
	return &check.Report{Project: p, Results: []check.Result{lib, plugin, absent, dynamic, current}, Errors: []string{"org.test:internal (backup): HTTP 500"}}
}

func TestGolden(t *testing.T) {
	for _, format := range []string{"text", "markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			var b bytes.Buffer
			if err := Write(&b, example(), format, Options{}); err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/" + format + ".golden")
			if err != nil {
				t.Fatal(err)
			}
			if b.String() != string(want) {
				t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
			}
		})
	}
}

func TestDisplayOptions(t *testing.T) {
	for _, format := range []string{"", "text", "markdown", "json"} {
		var plain, shown bytes.Buffer
		if err := Write(&plain, example(), format, Options{}); err != nil {
			t.Fatal(err)
		}
		if err := Write(&shown, example(), format, Options{ShowCurrent: true, Color: true}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(plain.String(), "stable") || !strings.Contains(shown.String(), "stable") {
			t.Error(format, "current visibility")
		}
		if strings.Contains(plain.String(), "\x1b") || strings.Contains(shown.String(), "\x1b") != (format == "" || format == "text") {
			t.Error(format, "color")
		}
	}
}

func TestMarkdownEscaping(t *testing.T) {
	r := example()
	r.Results[2].Reason = "unknown|scope\nnext"
	var b bytes.Buffer
	if err := Write(&b, r, "markdown", Options{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `unknown\|scope`) || strings.Contains(b.String(), "scope\nnext") {
		t.Error(b.String())
	}
}

type brokenWriter struct{}

var errWrite = errors.New("write failed")

func (brokenWriter) Write(p []byte) (int, error) { return 0, errWrite }

func TestWriteErrors(t *testing.T) {
	for _, format := range []string{"text", "markdown", "json"} {
		if err := Write(brokenWriter{}, example(), format, Options{}); !errors.Is(err, errWrite) {
			t.Error(format, err)
		}
	}
	if err := Write(&bytes.Buffer{}, example(), "toml", Options{}); err == nil {
		t.Error("accepted unknown format")
	}
}

func TestJSONRedactsRepositoryCredentials(t *testing.T) {
	r := example()
	repo := model.Repository{URL: "https://reader:private-pass@repo.example/maven?token=private-token"}
	r.Project.Modules = []model.Module{{Name: "app", Repositories: []model.Repository{repo}, PluginRepositories: []model.Repository{repo}}}
	var b bytes.Buffer
	if err := Write(&b, r, "json", Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "private-") || !strings.Contains(b.String(), "repo.example/maven") {
		t.Error("repository secrets in report")
	}
	if r.Project.Modules[0].Repositories[0] != repo {
		t.Error("mutated input")
	}
}
