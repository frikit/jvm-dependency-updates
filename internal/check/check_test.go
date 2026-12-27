package check

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func repos(ids ...string) []model.Repository {
	var rs []model.Repository
	for _, id := range ids {
		rs = append(rs, model.Repository{ID: id, URL: "https://" + id + ".invalid"})
	}
	return rs
}

func library(a, v string) model.Dependency {
	return model.Dependency{Group: "org.typelevel", Artifact: a, Version: v}
}

func project(ds ...model.Dependency) *model.Project {
	return &model.Project{Modules: []model.Module{{Name: "app", Repositories: repos("one", "two"), Dependencies: ds}}}
}

func TestCheckUnionAndDedup(t *testing.T) {
	dep := library("cats_2.13", "1.0")
	p := project(dep)
	p.Modules = append(p.Modules, p.Modules[0])
	p.Modules[1].Name = "next"
	calls := map[string]int{}
	var mu sync.Mutex
	client := source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
		mu.Lock()
		calls[r.ID]++
		mu.Unlock()
		if g != "org.typelevel" || a != "cats_2.13" {
			t.Errorf("wrong coordinate %s:%s", g, a)
		}
		if r.ID == "one" {
			return []string{"1.0.1", "1.3", "2", "10-RC1"}, nil
		}
		return []string{"1.0.3", "1.2", "3", "4-jre"}, nil
	})
	report := Run(t.Context(), p, Options{MetadataClient: client})
	if report.Project != p || report.Outdated() != 2 || report.Unchecked() != 0 || len(report.Errors) > 0 || len(report.Results) != 2 {
		t.Fatal(report)
	}
	withKind := dep
	withKind.Kind = model.KindLibrary
	for i, r := range report.Results {
		if r.Module != p.Modules[i].Name || r.Dependency != withKind || r.Status != "outdated" || r.Patch != "1.0.3" || r.Minor != "1.3" || r.Major != "3" || r.Latest != "3" || r.RepositoryID != "two" {
			t.Fatal(r)
		}
	}
	if !reflect.DeepEqual(calls, map[string]int{"one": 1, "two": 1}) {
		t.Fatal(calls)
	}
}

func TestRepositoryRouting(t *testing.T) {
	for _, fallback := range []bool{true, false} {
		p := project(library("lib", "1"), library("plugin", "1"), library("build", "1"))
		p.Modules[0].Dependencies[1].Kind = model.KindPlugin
		p.Modules[0].Dependencies[2].Kind = model.KindBuildDep
		if !fallback {
			p.Modules[0].PluginRepositories = repos("plugins")
		}
		r := Run(t.Context(), p, Options{MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
			wantPlugins := a != "lib" && !fallback
			if wantPlugins != (r.ID == "plugins") {
				t.Errorf("wrong route %s %s", a, r.ID)
			}
			return []string{"1"}, nil
		})})
		if r.Outdated() != 0 || r.Unchecked() != 0 || len(r.Results) != 3 {
			t.Fatal(r)
		}
	}
}

// Plugin repositories that were declared but are not all searched: with
// none left, plugins and build dependencies are unchecked with the reason,
// never looked up in the library repositories; with some left, one that
// none of them has is unchecked, not missing (#46).
func TestPluginRepositoriesIncomplete(t *testing.T) {
	const why = "jvmup did not search plugin repository https://plugins.example.com/m2"
	for _, tc := range []struct {
		name    string
		plugins []model.Repository
		status  []string // lib, plugin, build
		reason  string
	}{
		{"none left", nil, []string{"current", "unchecked", "unchecked"}, why},
		{"one left, missing", repos("gone"), []string{"current", "unchecked", "unchecked"}, "missing from declared repositories; " + why},
		{"one left, found", repos("plugins"), []string{"current", "current", "current"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := project(library("lib", "1"), library("plugin", "1"), library("build", "1"))
			m := &p.Modules[0]
			m.Dependencies[1].Kind = model.KindPlugin
			m.Dependencies[2].Kind = model.KindBuildDep
			m.PluginRepositories = tc.plugins
			m.PluginRepositoriesIncomplete = why
			r := Run(t.Context(), p, Options{MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
				if (a == "lib") != (r.ID == "one" || r.ID == "two") {
					t.Errorf("%s looked up in %s", a, r.ID)
				}
				if r.ID == "gone" {
					return nil, nil
				}
				return []string{"1"}, nil
			})})
			for i, res := range r.Results {
				if res.Status != tc.status[i] || i > 0 && res.Reason != tc.reason || i == 0 && res.Reason != "" {
					t.Errorf("%s: %s %q", res.Dependency.Artifact, res.Status, res.Reason)
				}
			}
		})
	}
}

// Each list has its own reason: a library repository left out leaves a
// library no listed one has unchecked, but not a plugin missing from a
// complete plugin list, and the reverse (#46).
func TestRepositoriesIncompleteEachList(t *testing.T) {
	const libWhy, pluginWhy = "jvmup did not search repository https://lib.example.com/m2", "jvmup did not search plugin repository https://plugins.example.com/m2"
	for _, tc := range []struct {
		name               string
		libIncomplete      string
		librariesOnly      bool
		pluginIncomplete   string
		libStatus, libWhy  string
		plugStatus, plugWh string
	}{
		{"library list incomplete", libWhy, true, "", "unchecked", "missing from declared repositories; " + libWhy, "missing", "missing from declared repositories"},
		{"plugin list incomplete", "", false, pluginWhy, "missing", "missing from declared repositories", "unchecked", "missing from declared repositories; " + pluginWhy},
		// jvmup 0.10.10 to 0.12.1 wrote a refused plugin repository into
		// repositoriesIncomplete: a model without the marker is read as
		// before, the reason covering plugins too.
		{"a model from before per-list reasons", libWhy, false, "", "unchecked", "missing from declared repositories; " + libWhy, "unchecked", "missing from declared repositories; " + libWhy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := project(library("lib", "1"), library("plugin", "1"))
			m := &p.Modules[0]
			m.Dependencies[1].Kind = model.KindPlugin
			m.PluginRepositories = repos("gone")
			m.RepositoriesIncomplete, m.PluginRepositoriesIncomplete = tc.libIncomplete, tc.pluginIncomplete
			m.RepositoriesIncompleteLibrariesOnly = tc.librariesOnly
			r := Run(t.Context(), p, Options{MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
				return nil, nil
			})})
			got := []string{r.Results[0].Status, r.Results[0].Reason, r.Results[1].Status, r.Results[1].Reason}
			if want := []string{tc.libStatus, tc.libWhy, tc.plugStatus, tc.plugWh}; !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestUncheckedAndMissing(t *testing.T) {
	for _, tc := range []struct {
		name           string
		rs             []model.Repository
		d              model.Dependency
		status, reason string
		errors         int
		incomplete     string // the module's RepositoriesIncomplete
	}{
		{"no repos", nil, library("a", "1"), "unchecked", "no repositories declared", 0, ""},
		{"dynamic", repos("fail"), library("a", "1.+"), "unchecked", "dynamic version", 0, ""},
		{"exporter", repos("fail"), model.Dependency{UncheckedReason: "local project"}, "unchecked", "local project", 0, ""},
		{"all missing", repos("gone", "absent"), library("a", "1"), "missing", "missing from declared repositories", 0, ""},
		{"all failed", repos("fail"), library("a", "1"), "unchecked", "repository lookup failed", 1, ""},
		{"failed and missing", repos("fail", "gone"), library("a", "1"), "unchecked", "repository lookup failed", 1, ""},
		{"empty index", repos("empty"), library("a", "1"), "unchecked", "metadata contains no versions", 0, ""},
		{"partial", repos("ok", "fail"), library("a", "1"), "outdated", "", 1, ""},
		// A module that resolves from repositories the model cannot list
		// leaves a dependency none of the listed ones has undecided.
		{"missing from incomplete", repos("gone"), library("a", "1"), "unchecked", "missing from declared repositories; repositoriesTask not read", 0, "repositoriesTask not read"},
		{"found in incomplete", repos("ok", "gone"), library("a", "1"), "outdated", "", 0, "repositoriesTask not read"},
		{"failed in incomplete", repos("fail"), library("a", "1"), "unchecked", "repository lookup failed", 1, "repositoriesTask not read"},
		{"no repos, incomplete", nil, library("a", "1"), "unchecked", "no repositories declared; repository left out", 0, "repository left out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := project(tc.d)
			p.Modules[0].Repositories = tc.rs
			p.Modules[0].RepositoriesIncomplete = tc.incomplete
			r := Run(t.Context(), p, Options{MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
				switch r.ID {
				case "ok":
					return []string{"2"}, nil
				case "empty":
					return []string{}, nil
				case "fail":
					return nil, errors.New("denied")
				}
				return nil, nil
			})})
			got := r.Results[0]
			if got.Status != tc.status || got.Reason != tc.reason || len(r.Errors) != tc.errors ||
				r.Unchecked() != btoi(tc.status == "unchecked") || r.Missing() != btoi(tc.status == "missing") {
				t.Fatal(got, r.Errors)
			}
		})
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestCandidatePolicies(t *testing.T) {
	for _, tc := range []struct {
		name, group, artifact, current string
		available                      []string
		allow                          bool
		latest, major                  string
	}{
		{"stable", "g", "a", "1", []string{"1.1-RC1"}, false, "", ""},
		{"opt in", "g", "a", "1", []string{"1.1-RC1"}, true, "1.1-RC1", ""},
		{"prerelease upgrade", "g", "a", "1-RC1", []string{"1-RC2", "1"}, false, "1", ""},
		{"keep flavour", "g", "a", "1-jre", []string{"2", "2-jre", "3-android", "4-jre-RC1"}, false, "2-jre", "2-jre"},
		{"scala binary line", "org.scala-lang", "scala-library", "2.12.1", []string{"2.12.20", "2.13.2", "3.0"}, true, "2.12.20", ""},
		{"other group", "other", "scala-library", "2.12", []string{"3.0"}, false, "3.0", "3.0"},
		{"date-numbered upload", "commons-collections", "commons-collections", "3.2.1", []string{"3.2.2", "20031027.000000", "20040616"}, false, "3.2.2", ""},
		{"date-numbered timestamp", "asm", "asm", "3.1", []string{"3.3.1", "20041228.180559"}, false, "3.3.1", ""},
		{"date-numbered current", "org.json", "json", "20231013", []string{"20240303", "20250107"}, false, "20250107", "20250107"},
		{"calendar version", "g", "a", "1.0", []string{"2023.0.1"}, false, "2023.0.1", "2023.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := project(model.Dependency{Group: tc.group, Artifact: tc.artifact, Version: tc.current})
			r := Run(t.Context(), p, Options{AllowPreRelease: tc.allow, MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) { return tc.available, nil })})
			if got := r.Results[0]; got.Latest != tc.latest || got.Major != tc.major {
				t.Fatal(got)
			}
		})
	}
}

func TestCoordinateFilters(t *testing.T) {
	p := project(library("keep", "1"), library("skip", "1"), model.Dependency{Group: "other", Artifact: "keep", Version: "1"})
	r := Run(t.Context(), p, Options{Include: []string{"org.typelevel:*"}, Exclude: []string{"*:skip"}, MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
		if g != "org.typelevel" || a != "keep" {
			t.Error("filtered coordinate reached lookup")
		}
		return []string{"1"}, nil
	})})
	if len(r.Results) != 1 || r.Results[0].Status != "current" {
		t.Fatal(r)
	}
}

func TestCoordinateFiltersMatchReportedName(t *testing.T) {
	wrapper := model.Dependency{Group: "org.gradle", Artifact: "gradle-tooling-api", Name: "gradle", Version: "8.5"}
	cats := model.Dependency{Group: "org.typelevel", Artifact: "cats-core_2.13", Name: "cats-core", Version: "2.9.0"}
	none := source(func(context.Context, model.Repository, string, string) ([]string, error) { return nil, nil })
	for _, tc := range []struct {
		include, exclude []string
		want             int
	}{
		{nil, []string{"org.gradle:gradle"}, 1},
		{nil, []string{"org.gradle:gradle-tooling-api"}, 1},
		{[]string{"org.typelevel:cats-core"}, nil, 1},
		{[]string{"org.typelevel:cats-core_2.13"}, nil, 1},
		{nil, []string{"*:cats-core"}, 1},
	} {
		r := Run(t.Context(), project(wrapper, cats), Options{Include: tc.include, Exclude: tc.exclude, MetadataClient: none})
		if len(r.Results) != tc.want {
			t.Errorf("include %v exclude %v: %+v", tc.include, tc.exclude, r.Results)
		}
	}
}

func TestDefaultClientUsesModuleFileRepository(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "org", "typelevel", "cats_2.13", "2.10.0"), 0700); err != nil {
		t.Fatal(err)
	}
	p := project(library("cats_2.13", "2.9.0"), library("absent", "1"))
	p.Modules[0].Repositories = []model.Repository{{ID: "mavenLocal", URL: (&url.URL{Scheme: "file", Path: root}).String()}}
	r := Run(t.Context(), p, Options{})
	if len(r.Errors) != 0 || r.Outdated() != 1 || r.Unchecked() != 0 || r.Missing() != 1 || r.Results[0].Minor != "2.10.0" || r.Results[0].RepositoryID != "mavenLocal" || r.Results[1].Status != "missing" {
		t.Fatalf("%+v", r)
	}
}

func TestManagedOwnersSkipLookup(t *testing.T) {
	for _, owner := range []string{"parent org.springframework.boot:spring-boot-starter-parent", "dependencyManagement", "pluginManagement", "bom org.example:versions", "platform(project(:versions))", "plugin org.playframework:sbt-plugin (play.core.PlayVersion.pekkoVersion)"} {
		t.Run(owner, func(t *testing.T) {
			dep := library("owned", "1")
			dep.ManagedBy = owner
			unresolved := dep
			unresolved.Version = ""
			unresolved.UncheckedReason = "no version"
			property := library("user-owned", "1")
			property.ManagedBy = "property jackson.version"
			r := Run(t.Context(), project(dep, unresolved, property), Options{MetadataClient: source(func(ctx context.Context, repo model.Repository, g, a string) ([]string, error) {
				if a != "user-owned" {
					t.Errorf("metadata lookup for %s", a)
				}
				return []string{"2"}, nil
			})})
			if len(r.Results) != 3 || r.Results[0].Status != "managed" || r.Results[1].Status != "managed" || r.Results[2].Latest != "2" || r.Unchecked() != 0 || r.Outdated() != 1 {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestKindDefaultsToLibrary(t *testing.T) {
	cases := []struct{ kind, want string }{
		{"", model.KindLibrary},
		{model.KindLibrary, model.KindLibrary},
		{model.KindPlugin, model.KindPlugin},
		{model.KindBOM, model.KindBOM},
		{model.KindBuildDep, model.KindBuildDep},
		{model.KindScala, model.KindScala},
	}
	for _, c := range cases {
		d := library("a", "1")
		d.Kind = c.kind
		unchecked := d
		unchecked.UncheckedReason = "local project"
		p := project(d, unchecked)
		r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
			return []string{"1"}, nil
		})})
		for _, res := range r.Results {
			if res.Dependency.Kind != c.want {
				t.Errorf("kind %q: result kind %q, want %q", c.kind, res.Dependency.Kind, c.want)
			}
		}
		// The model itself is left as it was read.
		if got := p.Modules[0].Dependencies[0].Kind; got != c.kind {
			t.Errorf("kind %q: the model's kind became %q", c.kind, got)
		}
	}
}

func TestManagedOwners(t *testing.T) {
	cases := []struct {
		owner string
		want  bool
	}{
		{"parent org.springframework.boot:spring-boot-starter-parent", true},
		{"parent", true},
		{"dependencyManagement", true},
		{"dependencyManagement [version]", true},
		{"pluginManagement", true},
		{"bom org.example:versions", true},
		{"bom com.example:a, com.example:b", true},
		{"platform", true},
		{"platform(project(:versions))", true},
		{"plugin org.playframework:sbt-plugin (play.core.PlayVersion.pekkoVersion)", true},
		{"plugin play.core.PlayVersion.current", true},
		{"plugins", false},
		{"plugin-x", false},
		{"", false},
		{"bombastic", false},
		{"parentheses", false},
		{"platforms", false},
		{"bom-generator", false},
		{"bom_x", false},
		{"bom.x", false},
		{"bom2", false},
		{"Bom x", false},
		{"property jackson.version", false},
		{"managed-dependencies", false},
		{"jeka.version", false},
	}
	for _, c := range cases {
		if got := managed(c.owner); got != c.want {
			t.Errorf("managed(%q) = %v, want %v", c.owner, got, c.want)
		}
	}
}

func TestRepositoryErrorsAreGrouped(t *testing.T) {
	p := project(library("a", "1"), library("b", "1"), library("c", "1"))
	r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return nil, errors.New("metadata request returned HTTP 402")
	})})
	if len(r.Errors) != 2 || !strings.Contains(r.Errors[0], "3 lookups") || !strings.Contains(r.Errors[1], "3 lookups") {
		t.Fatalf("errors: %q", r.Errors)
	}
}

func TestIvyRepositoryUsesIvyModule(t *testing.T) {
	d := model.Dependency{Group: "uk.gov.hmrc", Artifact: "sbt-auto-build_2.12_1.0", IvyModule: "sbt-auto-build/scala_2.12/sbt_1.0", Version: "3.0.0", Kind: model.KindPlugin}
	p := &model.Project{Modules: []model.Module{{Name: "build", Dependencies: []model.Dependency{d},
		Repositories: []model.Repository{{ID: "m2", URL: "https://m2.invalid/"}, {ID: "ivy", URL: "https://ivy.invalid/", Layout: "ivy"}}}}}
	var asked []string
	var mu sync.Mutex
	r := Run(t.Context(), p, Options{MetadataClient: source(func(_ context.Context, repo model.Repository, g, a string) ([]string, error) {
		mu.Lock()
		asked = append(asked, repo.ID+"="+a)
		mu.Unlock()
		if repo.Layout == "ivy" {
			return []string{"3.0.0", "3.1.0"}, nil
		}
		return nil, nil
	})})
	if r.Results[0].Latest != "3.1.0" {
		t.Fatalf("result %+v, asked %v", r.Results[0], asked)
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"ivy=sbt-auto-build/scala_2.12/sbt_1.0", "m2=sbt-auto-build_2.12_1.0"}) {
		t.Fatalf("asked %v", asked)
	}
}

func TestOnlyOtherFlavoursAreNotCurrent(t *testing.T) {
	p := project(model.Dependency{Group: "g", Artifact: "a", Version: "1.0-jre"})
	r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return []string{"1.0-jre", "2.0-android"}, nil
	})})
	if got := r.Results[0]; got.Status != "unchecked" || !strings.Contains(got.Reason, "2.0-android") {
		t.Fatalf("%+v", got)
	}
}

func TestOnlyDateNumberedNewerIsCurrent(t *testing.T) {
	p := project(model.Dependency{Group: "commons-collections", Artifact: "commons-collections", Version: "3.2.2"})
	r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return []string{"3.2.1", "3.2.2", "20040616"}, nil
	})})
	if got := r.Results[0]; got.Status != "current" || got.Latest != "" {
		t.Fatalf("%+v", got)
	}
}

func TestReleaseOfUnknownQualifierPreRelease(t *testing.T) {
	p := project(model.Dependency{Group: "g", Artifact: "a", Version: "0.11.10-dev"})
	r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return []string{"0.11.9", "0.11.10-dev", "0.11.10"}, nil
	})})
	if got := r.Results[0]; got.Status != "outdated" || got.Patch != "0.11.10" {
		t.Fatalf("%+v", got)
	}
}

// permutations calls f with every order of vs.
func permutations(vs []string, f func([]string)) {
	var walk func(int)
	walk = func(k int) {
		if k == len(vs) {
			f(vs)
			return
		}
		for i := k; i < len(vs); i++ {
			vs[k], vs[i] = vs[i], vs[k]
			walk(k + 1)
			vs[k], vs[i] = vs[i], vs[k]
		}
	}
	walk(0)
}

// A release wins over the pre-releases of itself whose name Maven sorts
// above it, in its column and as the newest version, in whatever order the
// metadata lists them.
func TestReleaseWinsOverItsPreReleases(t *testing.T) {
	for _, tc := range []struct {
		current, versions   string
		pre                 bool
		patch, minor, major string
	}{
		{"3.0.0-SNAP4", "3.0.0-SNAP4 3.0.0-SNAP13 3.0.0", false, "3.0.0", "", ""},
		{"3.0.0-SNAP4", "3.0.0-SNAP4 3.0.0-SNAP13", false, "3.0.0-SNAP13", "", ""},
		{"1.0-dev", "1.0-dev 1.0-dev2 1.0", false, "1.0", "", ""},
		{"1.0-dev", "1.0-dev2 1.0.0 1.0-preview1 1.0-SNAPSHOT", false, "1.0.0", "", ""},
		{"4.0.0-preview1", "4.0.0-preview1 4.0.0-preview2 4.0.0-RC1 4.0.0 4.0.0-sp1", false, "4.0.0-sp1", "", ""},
		{"4.0.0-preview1", "4.0.0-preview2 4.0.0 4.1.0-eap1 4.1.0", false, "4.0.0", "4.1.0", ""},
		{"2.1.0-RC1", "2.1.0-RC1 2.1.0-RC2 2.1.0", false, "2.1.0", "", ""},
		{"3.0.0", "3.0.0-SNAP13 3.0.0", true, "", "", ""},
		{"1.0", "1.0-dev 1.0-dev2 1.0", true, "", "", ""},
		{"3.5.0", "3.5.0 4.0.0-preview1 4.0.0-preview2 4.0.0", true, "", "", "4.0.0"},
		{"3.5.0", "3.5.0 4.0.0-preview1 4.0.0-preview2 4.0.0", false, "", "", "4.0.0"},
		{"3.5.0", "3.5.0 3.5.1-ea 4.0.0-preview2 4.0-dev", true, "3.5.1-ea", "", "4.0.0-preview2"},
		{"0.12.17-2-7c55e0", "0.12.16 0.12.17", false, "", "", ""},
	} {
		permutations(strings.Fields(tc.versions), func(vs []string) {
			p := project(model.Dependency{Group: "g", Artifact: "a", Version: tc.current})
			r := Run(t.Context(), p, Options{AllowPreRelease: tc.pre, MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
				return vs, nil
			})})
			latest, status := cmp.Or(tc.major, tc.minor, tc.patch), "outdated"
			if latest == "" {
				status = "current"
			}
			if got := r.Results[0]; got.Patch != tc.patch || got.Minor != tc.minor || got.Major != tc.major || got.Latest != latest || got.Status != status {
				t.Errorf("%s in %v (pre-releases %v): %+v", tc.current, vs, tc.pre, got)
			}
		})
	}
}

func TestRepositoryIDCredentialsRedacted(t *testing.T) {
	d := model.Dependency{Group: "g", Artifact: "a", Version: "1"}
	p := &model.Project{Modules: []model.Module{{Name: "m", Dependencies: []model.Dependency{d},
		Repositories: []model.Repository{{ID: "https://reader:secret@repo.invalid/m2", URL: "https://reader:secret@repo.invalid/m2"}}}}}
	r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return nil, errors.New("boom")
	})})
	if len(r.Errors) != 1 || strings.Contains(r.Errors[0], "secret") {
		t.Fatalf("%q", r.Errors)
	}
	// A password with an unencoded / or @ is removed whole, though net/url
	// reads part of it as host, port or path; so is the mirror's.
	for _, id := range []string{"https://reader:12/secret@repo.invalid/m2", "https://reader:se/cret@repo.invalid/m2", "https://reader:s@e/cret@repo.invalid/m2"} {
		p.Modules[0].Repositories[0].ID = id
		r := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
			return nil, fmt.Errorf("boom%w", &metadata.Error{Mirror: id})
		})})
		if len(r.Errors) != 1 || strings.Contains(r.Errors[0], "cret") || !strings.Contains(r.Errors[0], "https://repo.invalid/m2 via mirror https://repo.invalid/m2") {
			t.Errorf("%s: %q", id, r.Errors)
		}
	}
}

func TestRepositoryID(t *testing.T) {
	// Repository "one" has an ID; the other has none and is named by its host,
	// as in error messages.
	repositories := []model.Repository{
		{ID: "one", URL: "https://one.invalid/"},
		{URL: "https://reader:secret@repo.example.com:8443/m2/"},
	}
	type answer struct {
		versions []string
		err      error
	}
	cases := []struct {
		name      string
		version   string
		one, host answer
		status    string
		id        string
	}{
		{"latest wins", "1.0", answer{versions: []string{"1.0", "1.1"}}, answer{versions: []string{"1.0", "2.0"}}, "outdated", "repo.example.com"},
		{"latest from the one with an ID", "1.0", answer{versions: []string{"1.0", "3.0"}}, answer{versions: []string{"2.0"}}, "outdated", "one"},
		{"current: the one that lists it", "1.0", answer{versions: []string{"0.9"}}, answer{versions: []string{"1.0"}}, "current", "repo.example.com"},
		{"current but not listed: the first that answered", "1.0", answer{err: errors.New("HTTP 500")}, answer{versions: []string{"0.9"}}, "current", "repo.example.com"},
		{"metadata without versions", "1.0", answer{versions: []string{}}, answer{}, "unchecked", "one"},
		{"other qualifier", "1.0-jre", answer{versions: []string{"2.0-android"}}, answer{}, "unchecked", "one"},
		{"missing", "1.0", answer{}, answer{}, "missing", ""},
		{"every lookup failed", "1.0", answer{err: errors.New("HTTP 500")}, answer{err: errors.New("HTTP 500")}, "unchecked", ""},
		{"not looked up", "1.+", answer{versions: []string{"1.0"}}, answer{}, "unchecked", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &model.Project{Modules: []model.Module{{Name: "app", Repositories: repositories,
				Dependencies: []model.Dependency{{Group: "g", Artifact: "a", Version: c.version}}}}}
			r := Run(t.Context(), p, Options{MetadataClient: source(func(_ context.Context, repo model.Repository, _, _ string) ([]string, error) {
				a := c.host
				if repo.ID == "one" {
					a = c.one
				}
				return a.versions, a.err
			})})
			got := r.Results[0]
			if got.Status != c.status || got.RepositoryID != c.id {
				t.Errorf("status %q, repositoryId %q; want %q, %q", got.Status, got.RepositoryID, c.status, c.id)
			}
		})
	}
}

type relocatingSource struct {
	source
	mu        sync.Mutex
	requested []string
}

func (s *relocatingSource) Relocation(_ context.Context, r model.Repository, g, a, v string, parents ...model.Repository) (*metadata.Relocation, error) {
	s.mu.Lock()
	line := r.ID + " " + g + ":" + a + ":" + v + " parents"
	for _, p := range parents {
		line += " " + p.ID
	}
	s.requested = append(s.requested, line)
	s.mu.Unlock()
	switch {
	case a == "broken":
		return nil, errors.New("HTTP 500")
	case g == "org.hibernate" && v == "7.4.17.Final":
		return &metadata.Relocation{Group: "org.hibernate.orm", Artifact: "hibernate-core", Version: v}, nil
	}
	return nil, nil
}

func TestRelocationOfLatest(t *testing.T) {
	versions := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r.ID == "two" {
			return []string{"5.6.15.Final", "7.4.17.Final"}, nil
		}
		return []string{"5.6.15.Final"}, nil
	})
	client := &relocatingSource{source: versions}
	p := project(
		model.Dependency{Group: "org.hibernate", Artifact: "hibernate-core", Version: "5.6.15.Final"},
		model.Dependency{Group: "org.hibernate", Artifact: "hibernate-core", Version: "5.6.15.Final", Scope: "test"},
		model.Dependency{Group: "g", Artifact: "broken", Version: "1"},
		model.Dependency{Group: "g", Artifact: "current", Version: "7.4.17.Final"},
	)
	r := Run(t.Context(), p, Options{MetadataClient: client})
	if len(r.Errors) != 0 {
		t.Fatal(r.Errors)
	}
	want := &metadata.Relocation{Group: "org.hibernate.orm", Artifact: "hibernate-core", Version: "7.4.17.Final"}
	for _, i := range []int{0, 1} {
		if got := r.Results[i]; got.Status != "outdated" || got.Major != "7.4.17.Final" || !reflect.DeepEqual(got.Relocation, want) {
			t.Fatalf("%+v", got)
		}
	}
	for _, i := range []int{2, 3} {
		if r.Results[i].Relocation != nil {
			t.Fatalf("%+v", r.Results[i])
		}
	}
	slices.Sort(client.requested)
	if !reflect.DeepEqual(client.requested, []string{"two g:broken:7.4.17.Final parents one two", "two org.hibernate:hibernate-core:7.4.17.Final parents one two"}) {
		t.Fatal(client.requested)
	}
}

// Gradle looks a parent POM up in every repository of the module whose
// content filter admits the parent, also one that excludes the dependency
// (#141): the client gets them all, in order, filters kept.
func TestRelocationParentsKeepContentFilters(t *testing.T) {
	deps := model.Repository{ID: "deps", URL: "https://deps.invalid", Content: &model.RepositoryContent{
		Include: []model.ContentRule{{Group: "org.hibernate"}}}}
	parents := model.Repository{ID: "parents", URL: "https://parents.invalid", Content: &model.RepositoryContent{
		Include: []model.ContentRule{{Group: "org.hibernate.parents"}}}}
	client := &parentsSource{source: source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		return []string{"5.6.15.Final", "7.4.17.Final"}, nil
	})}
	p := project(model.Dependency{Group: "org.hibernate", Artifact: "hibernate-core", Version: "5.6.15.Final"})
	p.Modules[0].Repositories = []model.Repository{parents, deps}
	Run(t.Context(), p, Options{MetadataClient: client})
	if !reflect.DeepEqual(client.parents, []model.Repository{parents, deps}) || client.repo.Content != nil {
		t.Fatalf("repository %+v, parents %+v", client.repo, client.parents)
	}
}

type parentsSource struct {
	source
	repo    model.Repository
	parents []model.Repository
}

func (s *parentsSource) Relocation(_ context.Context, r model.Repository, _, _, _ string, parents ...model.Repository) (*metadata.Relocation, error) {
	s.repo, s.parents = r, parents
	return nil, nil
}

func TestFailedRepositories(t *testing.T) {
	answers := map[string][]string{"ok": {"1", "2"}, "same": {"1"}, "flavour": {"2-jre"}, "empty": {}}
	for _, tc := range []struct {
		name       string
		rs         []model.Repository
		version    string
		status     string
		incomplete []string
		errors     []string
	}{
		{"outdated", repos("ok", "fail"), "1", "outdated", []string{"fail"},
			[]string{"org.typelevel:a (fail): denied (1 result may be stale)"}},
		{"current", repos("fail", "same"), "1", "current", []string{"fail"},
			[]string{"org.typelevel:a (fail): denied (1 result may be stale)"}},
		{"only other flavours", repos("flavour", "fail"), "1", "unchecked", []string{"fail"},
			[]string{"org.typelevel:a (fail): denied (1 result may be stale)"}},
		{"two failures", repos("fail", "ok", "down"), "1", "outdated", []string{"fail", "down"},
			[]string{"org.typelevel:a (fail): denied (1 result may be stale)", "org.typelevel:a (down): denied (1 result may be stale)"}},
		{"no answer", repos("fail", "gone"), "1", "unchecked", nil,
			[]string{"org.typelevel:a (fail): denied"}},
		{"empty index", repos("empty", "fail"), "1", "unchecked", nil,
			[]string{"org.typelevel:a (fail): denied"}},
		{"no failure", repos("ok", "gone"), "1", "outdated", nil, nil},
		{"host for empty ID", []model.Repository{{URL: "https://user:pw@fail.example/m2"}, {ID: "ok", URL: "https://ok.invalid"}}, "1", "outdated", []string{"fail.example"},
			[]string{"org.typelevel:a (fail.example): denied (1 result may be stale)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := project(library("a", tc.version))
			p.Modules[0].Repositories = tc.rs
			r := Run(t.Context(), p, Options{MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
				if r.ID == "fail" || r.ID == "down" || r.ID == "" {
					return nil, errors.New("denied")
				}
				return answers[r.ID], nil
			})})
			got := r.Results[0]
			if got.Status != tc.status || !reflect.DeepEqual(got.FailedRepositories, tc.incomplete) || !reflect.DeepEqual(r.Errors, append([]string{}, tc.errors...)) {
				t.Fatalf("got %+v, errors %q", got, r.Errors)
			}
		})
	}
}

func TestStaleCountAndMirrorInErrorLine(t *testing.T) {
	p := project(library("a", "1"), library("b", "1"), library("c", "1"))
	p.Modules[0].Repositories = repos("ok", "private")
	r := Run(t.Context(), p, Options{MetadataClient: source(func(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
		switch {
		case r.ID == "private":
			return nil, fmt.Errorf("metadata request returned HTTP 401%w", &metadata.Error{StatusCode: 401, Mirror: "corp"})
		case a == "c":
			return nil, nil // only the failed repository could have it
		}
		return []string{"1"}, nil
	})})
	want := []string{"private via mirror corp: metadata request returned HTTP 401 (3 lookups, e.g. org.typelevel:a; 2 results may be stale)"}
	if !reflect.DeepEqual(r.Errors, want) || r.Unchecked() != 1 || r.Results[0].Status != "current" || r.Results[1].Status != "current" {
		t.Fatalf("errors %q, results %+v", r.Errors, r.Results)
	}
	for i, res := range r.Results {
		if want := []string{"private"}; i < 2 && !reflect.DeepEqual(res.FailedRepositories, want) || i == 2 && res.FailedRepositories != nil {
			t.Errorf("result %d: %+v", i, res)
		}
	}
}

// buildStopSource stops before anything resolves.
type buildStopSource struct{ source }

func (buildStopSource) ModuleStop(model.Module) string { return "the tool stops" }
func (buildStopSource) BuildStop() string              { return "the tool stops" }

// A build tool that stops before it resolves anything leaves every row
// unchecked, versionless BOM-managed ones too, and the report has the
// reason as an error, once (#50).
func TestBuildStop(t *testing.T) {
	repo := []model.Repository{model.MavenCentral}
	p := &model.Project{Modules: []model.Module{
		{Name: "a", Dependencies: []model.Dependency{{Group: "g", Artifact: "bom", Version: "1.0", Kind: model.KindBOM},
			{Group: "g", Artifact: "managed", ManagedBy: "bom g:bom"}}, Repositories: repo},
		{Name: "b", Dependencies: []model.Dependency{{Group: "g", Artifact: "lib", Version: "1.0"}}, Repositories: repo,
			// A row its cross build alone declares stops too.
			CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.4", Dependencies: []model.Dependency{{Group: "g", Artifact: "cross", ManagedBy: "bom g:bom"}}}}},
	}}
	asked := false
	client := buildStopSource{func(context.Context, model.Repository, string, string) ([]string, error) {
		asked = true
		return []string{"1.0"}, nil
	}}
	r := Run(t.Context(), p, Options{MetadataClient: client})
	if len(r.Results) != 4 || asked || !slices.Equal(r.Errors, []string{"the tool stops"}) {
		t.Fatalf("results %+v, errors %q, looked up %v", r.Results, r.Errors, asked)
	}
	for _, res := range r.Results {
		if res.Status != "unchecked" || res.Reason != "the tool stops" {
			t.Errorf("result %+v", res)
		}
	}
}

// stopSource stops before one module resolves.
type stopSource struct{ source }

func (stopSource) ModuleStop(m model.Module) string {
	if m.Name == "stops" {
		return "the tool stops"
	}
	return ""
}

// A module the build tool stops at has every dependency unchecked with the
// reason; the others are checked, also where they share a coordinate.
func TestModuleStop(t *testing.T) {
	repo := []model.Repository{model.MavenCentral}
	p := &model.Project{Modules: []model.Module{
		{Name: "stops", Dependencies: []model.Dependency{{Group: "g", Artifact: "private", Version: "1.0"},
			{Group: "g", Artifact: "managed", ManagedBy: "bom g:bom"}}, Repositories: repo},
		{Name: "goes", Dependencies: []model.Dependency{{Group: "g", Artifact: "public", Version: "1.0"}}, Repositories: repo},
	}}
	var mu sync.Mutex
	var asked []string
	client := stopSource{func(_ context.Context, _ model.Repository, g, a string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, g+":"+a)
		return []string{"1.0", "1.1"}, nil
	}}
	r := Run(t.Context(), p, Options{MetadataClient: client})
	if len(r.Results) != 3 || r.Results[0].Status != "unchecked" || r.Results[0].Reason != "the tool stops" ||
		r.Results[1].Status != "unchecked" || r.Results[1].Reason != "the tool stops" || r.Results[2].Status != "outdated" {
		t.Errorf("results %+v", r.Results)
	}
	if !slices.Equal(asked, []string{"g:public"}) {
		t.Errorf("looked up %v", asked)
	}
	if p.Modules[0].Dependencies[0].UncheckedReason != "" {
		t.Errorf("the project changed")
	}
}

// A parent is looked for in the repositories the module declares for the
// result, in order, content filters kept, but not in an Ivy repository.
// Repositories that differ only in how their credentials are declared, or
// in their content filters, are different lists.
func TestParentsOf(t *testing.T) {
	plain := model.Repository{ID: "plain", URL: "https://plain.invalid/"}
	filtered := model.Repository{ID: "filtered", URL: "https://filtered.invalid/", Content: &model.RepositoryContent{
		Include: []model.ContentRule{{Group: "g"}}}}
	ivy := model.Repository{ID: "ivy", URL: "https://ivy.invalid/", Layout: model.LayoutIvy}
	other := model.Repository{ID: "other", URL: "https://other.invalid/"}
	p := parentsOf([]model.Repository{filtered, plain, ivy, plain, other})
	if !reflect.DeepEqual(p.repos, []model.Repository{filtered, plain, other}) {
		t.Errorf("got %+v", p.repos)
	}
	withUserinfo := plain
	withUserinfo.URLUserinfo = true
	withQuery := plain
	withQuery.QueryCredentials = "token"
	withFilter := plain
	withFilter.Content = &model.RepositoryContent{ReleasesOnly: true}
	otherFilter := plain
	otherFilter.Content = &model.RepositoryContent{SnapshotsOnly: true}
	// Rules that would read alike written out without quotes.
	regex := plain
	regex.Content = &model.RepositoryContent{Include: []model.ContentRule{{Group: "g|x Artifact:.*", Artifact: "a", Match: model.MatchRegex}}}
	otherRegex := plain
	otherRegex.Content = &model.RepositoryContent{Include: []model.ContentRule{{Group: "g|x", Artifact: ".* Artifact:a", Match: model.MatchRegex}}}
	keys := map[string]bool{}
	for _, r := range []model.Repository{plain, withUserinfo, withQuery, withFilter, otherFilter, regex, otherRegex} {
		keys[parentsOf([]model.Repository{r}).key] = true
	}
	if len(keys) != 7 {
		t.Errorf("keys %v", keys)
	}
}

// lookupRepos are the repositories of lookups, in order.
func lookupRepos(lookups []*lookup) []model.Repository {
	var repos []model.Repository
	for _, l := range lookups {
		repos = append(repos, l.repo)
	}
	return repos
}
