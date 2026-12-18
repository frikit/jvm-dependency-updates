package check

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A bad pattern and a missing project are errors in the report, not panics;
// nothing is looked up.
func TestRunInputErrors(t *testing.T) {
	never := source(func(context.Context, model.Repository, string, string) ([]string, error) {
		t.Error("looked up")
		return nil, nil
	})
	r := Run(t.Context(), project(library("a", "1")), Options{Include: []string{"["}, Exclude: []string{"ok:*", `x\`}, MetadataClient: never})
	if len(r.Results) != 0 || !reflect.DeepEqual(r.Errors, []string{
		`invalid coordinate filter "[": syntax error in pattern`,
		`invalid coordinate filter "x\\": syntax error in pattern`,
	}) {
		t.Errorf("%+v", r)
	}
	r = Run(t.Context(), nil, Options{MetadataClient: never})
	if r.Project != nil || len(r.Results) != 0 || !reflect.DeepEqual(r.Errors, []string{"no project supplied"}) {
		t.Errorf("%+v", r)
	}
	// A project without modules is an empty, successful check.
	r = Run(t.Context(), &model.Project{}, Options{MetadataClient: never})
	if len(r.Results) != 0 || len(r.Errors) != 0 || r.Results == nil || r.Errors == nil {
		t.Errorf("%+v", r)
	}
}

// A version of only whitespace is no version.
func TestBlankVersion(t *testing.T) {
	r := Run(t.Context(), project(library("a", " \t")), Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		t.Error("looked up")
		return nil, nil
	})})
	if got := r.Results[0]; got.Status != "unchecked" || got.Reason != "no version declared" {
		t.Errorf("%+v", got)
	}
}

// A canceled check fails every lookup with the context's error, reads no
// POM, and still reports every row.
func TestCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := project(library("a", "1"), library("b", "1"))
	p.Tool, p.ToolVersion = "maven", "3.8.8"
	p.Modules[0].Dependencies[1].Kind = model.KindPlugin
	client := &pomClient{versions: map[string][]string{"a": {"2"}, "b": {"2"}}}
	r := Run(ctx, p, Options{MetadataClient: client, Concurrency: -1})
	if len(r.Results) != 2 || r.Unchecked() != 2 || len(r.Errors) != 2 || !strings.Contains(r.Errors[0], "context canceled") {
		t.Errorf("%+v", r)
	}
	if client.versionCalls != 0 || client.pomCalls != 0 {
		t.Errorf("%d version and %d POM reads", client.versionCalls, client.pomCalls)
	}
}

// pomClient answers every interface of a metadata client and counts calls.
type pomClient struct {
	versions               map[string][]string
	versionCalls, pomCalls int
}

func (c *pomClient) Versions(_ context.Context, _ model.Repository, _, a string) ([]string, error) {
	c.versionCalls++
	return c.versions[a], nil
}

func (c *pomClient) Relocation(context.Context, model.Repository, string, string, string, ...model.Repository) (*metadata.Relocation, error) {
	c.pomCalls++
	return nil, nil
}

func (c *pomClient) MavenPrerequisite(context.Context, model.Repository, string, string, string, ...model.Repository) (string, error) {
	c.pomCalls++
	return "", nil
}

func (c *pomClient) ScalaLibrary(context.Context, model.Repository, string, string, string, ...model.Repository) (metadata.ScalaLibraries, error) {
	c.pomCalls++
	return metadata.ScalaLibraries{}, nil
}

// A cross artifact that content filters exclude from every repository makes
// the whole row unchecked, with no cross artifacts.
func TestCrossArtifactExcludedByContent(t *testing.T) {
	cats213 := model.Dependency{Group: "org.typelevel", Artifact: "cats-core_2.13", Name: "cats-core", Version: "2.9.0"}
	cats3 := cats213
	cats3.Artifact = "cats-core_3"
	only213 := &model.RepositoryContent{Include: []model.ContentRule{{Group: "org.typelevel", Artifact: "cats-core_2.13"}}}
	p := &model.Project{Modules: []model.Module{{Name: "core", ScalaVersion: "2.13.12",
		Repositories: []model.Repository{{ID: "r", URL: "https://r.invalid/", Content: only213}},
		Dependencies: []model.Dependency{cats213},
		CrossBuilds:  []model.CrossBuild{{ScalaVersion: "3.3.1", Dependencies: []model.Dependency{cats3}}}}}}
	r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return []string{"2.9.0", "2.10.0"}, nil
	})})
	got := r.Results[0]
	if len(r.Results) != 1 || got.Status != "unchecked" || got.Reason != "excluded from every declared repository by content filters" || got.CrossArtifacts != nil {
		t.Errorf("%+v", r.Results)
	}
}

// The Scala library stays on its binary line, whatever the shape of the
// versions around it.
func TestScalaLibraryLine(t *testing.T) {
	for _, tc := range []struct {
		current string
		offered []string
		latest  string
	}{
		{"2.13.12", []string{"2.13.16", "2.14.0", "3.3.1", "2.12.20"}, "2.13.16"},
		{"02.012.1", []string{"2.12.20", "2.13.16"}, "2.12.20"},
		{"2.12.18", []string{"v2.12.20", "x", "2.12"}, ""},
		{"2", []string{"2.13.16", "3"}, ""},
		{"3.3.1", []string{"3.6.4", "4.0.0"}, "3.6.4"},
		{"2.13.12", []string{"2.013.20"}, "2.013.20"},
	} {
		d := model.Dependency{Group: "org.scala-lang", Artifact: "scala-library", Version: tc.current}
		r := Run(t.Context(), project(d), Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
			return tc.offered, nil
		})})
		if got := r.Results[0].Latest; got != tc.latest {
			t.Errorf("%s offered %q: latest %q, want %q", tc.current, tc.offered, got, tc.latest)
		}
	}
	for v, want := range map[string]string{"": "", "x1": "", "007": "7", "000": "0", "12a": "12", "2": "2"} {
		if got := scalaMajor(v); got != want {
			t.Errorf("scalaMajor(%q) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[string]string{"2": "2", "2.x": "2.", "2.13.1": "2.13", "3.3.1": "3", "": ""} {
		if got := scalaLine(v); got != want {
			t.Errorf("scalaLine(%q) = %q, want %q", v, got, want)
		}
	}
}

// Cross-build declarations are matched by name, or by artifact when the
// exporter gives no name.
func TestDeclaredDefaultsToArtifact(t *testing.T) {
	if got := declared(model.Dependency{Group: "g", Artifact: "a_3", Version: "1"}); got != (declaration{"g", "a_3", "1"}) {
		t.Errorf("%+v", got)
	}
}
