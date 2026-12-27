package check

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func scalaDep(group, name, artifact, version string) model.Dependency {
	return model.Dependency{Group: group, Name: name, Artifact: artifact, Version: version}
}

// crossModule is core in testdata/sbt1-cross: Scala 2.13.12, cross-built for
// 2.12.18 and 3.3.1.
func crossModule() model.Module {
	lib213 := scalaDep("org.scala-lang", "scala-library", "scala-library", "2.13.12")
	cats := func(suffix string) model.Dependency {
		return scalaDep("org.typelevel", "cats-core", "cats-core_"+suffix, "2.9.0")
	}
	guava := scalaDep("com.google.guava", "guava", "guava", "32.0.0-jre")
	kp := func(full string) model.Dependency {
		d := scalaDep("org.typelevel", "kind-projector", "kind-projector_"+full, "0.13.2")
		d.Scope = "compiler-plugin"
		return d
	}
	return model.Module{
		Name: "core", ScalaVersion: "2.13.12", Repositories: repos("central"),
		Dependencies: []model.Dependency{lib213, cats("2.13"), guava, kp("2.13.12")},
		CrossBuilds: []model.CrossBuild{
			{ScalaVersion: "2.12.18", Dependencies: []model.Dependency{
				scalaDep("org.scala-lang", "scala-library", "scala-library", "2.12.18"), cats("2.12"), guava,
				scalaDep("org.scala-lang.modules", "scala-collection-compat", "scala-collection-compat_2.12", "2.11.0"), kp("2.12.18"),
			}},
			{ScalaVersion: "3.3.1", Dependencies: []model.Dependency{
				scalaDep("org.scala-lang", "scala3-library", "scala3-library_3", "3.3.1"), cats("3"), guava,
			}},
		},
	}
}

func TestRows(t *testing.T) {
	type want struct {
		artifact string
		cross    []string
		scala    []string
	}
	summarise := func(rs []row) []want {
		var out []want
		for _, r := range rs {
			w := want{artifact: r.dep.Artifact, scala: r.scalaVersions}
			for _, c := range r.cross {
				w.cross = append(w.cross, c.Artifact)
			}
			out = append(out, w)
		}
		return out
	}
	plain := crossModule()
	plain.CrossBuilds = nil
	for _, tc := range []struct {
		name   string
		module model.Module
		want   []want
	}{
		{"no cross builds", plain, []want{{"scala-library", nil, nil}, {"cats-core_2.13", nil, nil}, {"guava", nil, nil}, {"kind-projector_2.13.12", nil, nil}}},
		{"cross builds", crossModule(), []want{
			// Each Scala version has its own scala-library version: a row each.
			{"scala-library", nil, []string{"2.13.12"}},
			// Declared everywhere: one row, every other artifact joins it.
			{"cats-core_2.13", []string{"cats-core_2.12", "cats-core_3"}, nil},
			// Same physical artifact everywhere: nothing to add.
			{"guava", nil, nil},
			// Scala 2 only.
			{"kind-projector_2.13.12", []string{"kind-projector_2.12.18"}, []string{"2.13.12", "2.12.18"}},
			// Only in cross builds, in the order they list them.
			{"scala-library", nil, []string{"2.12.18"}},
			{"scala-collection-compat_2.12", nil, []string{"2.12.18"}},
			{"scala3-library_3", nil, []string{"3.3.1"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 3 { // map iteration must not change the order
				if got := summarise(rows(tc.module)); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got  %+v\nwant %+v", got, tc.want)
				}
			}
		})
	}
}

// versions serves fixed versions per artifact; an artifact without an entry
// is missing, and a nil entry fails.
func versions(m map[string][]string) source {
	return func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		vs, ok := m[a]
		if !ok {
			return nil, nil
		}
		if vs == nil {
			return nil, errors.New("HTTP 500")
		}
		return vs, nil
	}
}

func catsModule(name string, cross ...string) model.Module {
	m := model.Module{Name: name, ScalaVersion: "2.13.12", Repositories: repos("central"),
		Dependencies: []model.Dependency{scalaDep("org.typelevel", "cats-core", "cats-core_2.13", "2.9.0")}}
	for _, suffix := range cross {
		m.CrossBuilds = append(m.CrossBuilds, model.CrossBuild{ScalaVersion: suffix,
			Dependencies: []model.Dependency{scalaDep("org.typelevel", "cats-core", "cats-core_"+suffix, "2.9.0")}})
	}
	return m
}

func TestCrossUpdatesCommonToAllArtifacts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		available     map[string][]string
		status        string
		patch, minor  string
		reason        string
		incomplete    []string
		errorsContain string
	}{
		{name: "common update only",
			available: map[string][]string{
				"cats-core_2.13": {"2.9.0", "2.9.1", "2.10.0", "2.13.0"},
				"cats-core_3":    {"2.9.0", "2.9.1", "2.10.0"},
			},
			status: "outdated", patch: "2.9.1", minor: "2.10.0"},
		{name: "newer only for the cross artifact",
			available: map[string][]string{
				"cats-core_2.13": {"2.9.0"},
				"cats-core_3":    {"2.9.0", "2.10.0"},
			},
			status: "unchecked", reason: "newer versions are not published for every Scala version, e.g. 2.10.0 is not published as org.typelevel:cats-core_2.13"},
		{name: "no common update",
			available: map[string][]string{
				"cats-core_2.13": {"2.9.0", "2.10.0"},
				"cats-core_3":    {"2.9.0"},
			},
			status: "unchecked", reason: "newer versions are not published for every Scala version, e.g. 2.10.0 is not published as org.typelevel:cats-core_3"},
		{name: "current everywhere",
			available: map[string][]string{"cats-core_2.13": {"2.8.0", "2.9.0"}, "cats-core_3": {"2.9.0"}},
			status:    "current"},
		{name: "cross artifact lookup failed",
			available: map[string][]string{"cats-core_2.13": {"2.9.0", "2.10.0"}, "cats-core_3": nil},
			status:    "unchecked", reason: "repository lookup failed for org.typelevel:cats-core_3", errorsContain: "cats-core_3 (central): HTTP 500"},
		{name: "cross artifact missing",
			available: map[string][]string{"cats-core_2.13": {"2.9.0", "2.10.0"}},
			status:    "missing", reason: "org.typelevel:cats-core_3 is missing from declared repositories"},
		{name: "cross artifact metadata empty",
			available: map[string][]string{"cats-core_2.13": {"2.9.0", "2.10.0"}, "cats-core_3": {}},
			status:    "unchecked", reason: "metadata for org.typelevel:cats-core_3 contains no versions"},
		{name: "main artifact missing",
			available: map[string][]string{"cats-core_3": {"2.9.0"}},
			status:    "missing", reason: "missing from declared repositories"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &model.Project{Modules: []model.Module{catsModule("core", "3")}}
			report := Run(t.Context(), p, Options{MetadataClient: versions(tc.available)})
			if len(report.Results) != 1 {
				t.Fatal(report.Results)
			}
			r := report.Results[0]
			if r.Status != tc.status || r.Patch != tc.patch || r.Minor != tc.minor || r.Reason != tc.reason ||
				!reflect.DeepEqual(r.FailedRepositories, tc.incomplete) || !reflect.DeepEqual(r.CrossArtifacts, []string{"org.typelevel:cats-core_3"}) || r.ScalaVersions != nil {
				t.Fatalf("%+v", r)
			}
			if got := strings.Join(report.Errors, "\n"); !strings.Contains(got, tc.errorsContain) || (tc.errorsContain == "" && got != "") {
				t.Fatalf("errors %q", got)
			}
			// The repository that answered for the main artifact is named
			// even when a cross artifact leaves the row undecided.
			if want := "central"; tc.name == "main artifact missing" && r.RepositoryID != "" || tc.name != "main artifact missing" && r.RepositoryID != want {
				t.Fatalf("repositoryId %q", r.RepositoryID)
			}
		})
	}
}

// One repository fails for the cross artifact while another answers: the row
// is decided, and says which repository it was decided without.
func TestCrossIncompleteRepository(t *testing.T) {
	p := &model.Project{Modules: []model.Module{catsModule("core", "3")}}
	p.Modules[0].Repositories = repos("one", "two")
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r.ID == "two" && a == "cats-core_3" {
			return nil, errors.New("timeout")
		}
		return []string{"2.9.0", "2.10.0"}, nil
	})
	report := Run(t.Context(), p, Options{MetadataClient: client})
	r := report.Results[0]
	if r.Status != "outdated" || r.Minor != "2.10.0" || !reflect.DeepEqual(r.FailedRepositories, []string{"two"}) {
		t.Fatalf("%+v", r)
	}
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "1 result may be stale") {
		t.Fatal(report.Errors)
	}
}

// Lookups are shared between modules: restricting one module's versions to
// those its cross builds have must not change another module's result.
func TestCrossDoesNotAffectSharedLookups(t *testing.T) {
	p := &model.Project{Modules: []model.Module{catsModule("cross", "3"), catsModule("plain"), catsModule("again", "2.12")}}
	client := versions(map[string][]string{
		"cats-core_2.13": {"2.9.0", "2.10.0", "2.13.0"},
		"cats-core_3":    {"2.9.0", "2.10.0"},
		"cats-core_2.12": {"2.9.0", "2.10.0", "2.13.0"},
	})
	report := Run(t.Context(), p, Options{MetadataClient: client})
	got := map[string]string{}
	for _, r := range report.Results {
		got[r.Module] = r.Latest
	}
	if want := map[string]string{"cross": "2.10.0", "plain": "2.13.0", "again": "2.13.0"}; !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

// Rows found only in cross builds are checked against their own artifacts and
// labelled with their Scala versions; the module's rows keep their order.
func TestCrossOnlyRows(t *testing.T) {
	p := &model.Project{Modules: []model.Module{crossModule()}}
	client := versions(map[string][]string{
		"scala-library":                {"2.12.18", "2.12.21", "2.13.12", "2.13.18", "3.0.0"},
		"cats-core_2.13":               {"2.9.0", "2.13.0"},
		"cats-core_2.12":               {"2.9.0", "2.13.0"},
		"cats-core_3":                  {"2.9.0", "2.13.0"},
		"guava":                        {"32.0.0-jre"},
		"kind-projector_2.13.12":       {"0.13.2", "0.13.3", "0.13.4"},
		"kind-projector_2.12.18":       {"0.13.2", "0.13.3"},
		"scala-collection-compat_2.12": {"2.11.0", "2.14.0"},
		"scala3-library_3":             {"3.3.1", "3.3.9"},
	})
	report := Run(t.Context(), p, Options{MetadataClient: client})
	var got []string
	for _, r := range report.Results {
		got = append(got, strings.Join([]string{r.Dependency.Artifact, r.Dependency.Version, r.Status, r.Latest, strings.Join(r.ScalaVersions, "+")}, " "))
	}
	want := []string{
		"scala-library 2.13.12 outdated 2.13.18 2.13.12",
		"cats-core_2.13 2.9.0 outdated 2.13.0 ",
		"guava 32.0.0-jre current  ",
		// 0.13.4 is not published for 2.12.18.
		"kind-projector_2.13.12 0.13.2 outdated 0.13.3 2.13.12+2.12.18",
		"scala-library 2.12.18 outdated 2.12.21 2.12.18",
		"scala-collection-compat_2.12 2.11.0 outdated 2.14.0 2.12.18",
		"scala3-library_3 3.3.1 outdated 3.3.9 3.3.1",
	}
	if !reflect.DeepEqual(got, want) || len(report.Errors) > 0 {
		t.Fatalf("got\n%s\nerrors %v", strings.Join(got, "\n"), report.Errors)
	}
}

// Filters apply to the row's own dependency, as without cross builds.
func TestCrossFilters(t *testing.T) {
	p := &model.Project{Modules: []model.Module{crossModule()}}
	client := versions(map[string][]string{})
	report := Run(t.Context(), p, Options{MetadataClient: client, Exclude: []string{"org.scala-lang:*"}})
	for _, r := range report.Results {
		if r.Dependency.Group == "org.scala-lang" {
			t.Fatalf("excluded row %+v", r)
		}
	}
	if len(report.Results) != 4 {
		t.Fatal(len(report.Results))
	}
}

// A declaration missing from the module's own build but present in two cross
// builds is one row: labelled with both, offered only common versions.
func TestCrossOnlyInSeveralCrossBuilds(t *testing.T) {
	m := crossModule()
	m.CrossBuilds[1].Dependencies = append(m.CrossBuilds[1].Dependencies,
		scalaDep("org.scala-lang.modules", "scala-collection-compat", "scala-collection-compat_3", "2.11.0"))
	var compat []row
	for _, r := range rows(m) {
		if r.dep.Name == "scala-collection-compat" {
			compat = append(compat, r)
		}
	}
	if len(compat) != 1 || compat[0].dep.Artifact != "scala-collection-compat_2.12" || len(compat[0].cross) != 1 ||
		compat[0].cross[0].Artifact != "scala-collection-compat_3" || !reflect.DeepEqual(compat[0].scalaVersions, []string{"2.12.18", "3.3.1"}) {
		t.Fatalf("%+v", compat)
	}
	m.Dependencies, m.CrossBuilds[0].Dependencies = nil, m.CrossBuilds[0].Dependencies[3:4]
	m.CrossBuilds[1].Dependencies = m.CrossBuilds[1].Dependencies[3:]
	report := Run(t.Context(), &model.Project{Modules: []model.Module{m}}, Options{MetadataClient: versions(map[string][]string{
		"scala-collection-compat_2.12": {"2.11.0", "2.12.0", "2.14.0"},
		"scala-collection-compat_3":    {"2.11.0", "2.12.0"},
	})})
	if len(report.Results) != 1 {
		t.Fatal(report.Results)
	}
	r := report.Results[0]
	if r.Status != "outdated" || r.Latest != "2.12.0" || !reflect.DeepEqual(r.ScalaVersions, []string{"2.12.18", "3.3.1"}) ||
		!reflect.DeepEqual(r.CrossArtifacts, []string{"org.scala-lang.modules:scala-collection-compat_3"}) {
		t.Fatalf("%+v", r)
	}
}

// A cross artifact missing from a module whose repositories are incomplete
// leaves the row unchecked, not missing.
func TestCrossMissingFromIncompleteRepositories(t *testing.T) {
	m := catsModule("core", "3")
	m.RepositoriesIncomplete = "repositoriesTask not read"
	report := Run(t.Context(), &model.Project{Modules: []model.Module{m}},
		Options{MetadataClient: versions(map[string][]string{"cats-core_2.13": {"2.9.0", "2.10.0"}})})
	r := report.Results[0]
	if r.Status != "unchecked" || r.Reason != "org.typelevel:cats-core_3 is missing from declared repositories; repositoriesTask not read" ||
		report.Missing() != 0 || report.Unchecked() != 1 {
		t.Fatalf("%+v", r)
	}
}

// The release of a pre-release, which Maven sorts below 1.0-dev, is offered
// to a cross-built row only when every artifact has it, and wins over later
// pre-releases of itself.
func TestCrossReleaseOfPreRelease(t *testing.T) {
	const notPublished = "newer versions are not published for every Scala version, e.g. 1.0 is not published as com.example:lib_"
	for _, tc := range []struct {
		current, main, cross  string
		pre                   bool
		status, patch, reason string
	}{
		{"1.0-dev", "1.0-dev 1.0", "1.0-dev", false, "unchecked", "", notPublished + "3"},
		{"1.0-dev", "1.0-dev", "1.0-dev 1.0", false, "unchecked", "", notPublished + "2.13"},
		{"1.0-dev", "1.0-dev 1.0", "1.0-dev 1.0-dev2", false, "unchecked", "", notPublished + "3"},
		{"1.0-dev", "1.0-dev 1.0-dev2 1.0", "1.0-dev 1.0-dev2", false, "outdated", "1.0-dev2", ""},
		{"1.0-dev", "1.0-dev 1.0-dev2 1.0", "1.0-dev 1.0 1.0-dev2", false, "outdated", "1.0", ""},
		{"1.0", "1.0 1.0-dev2", "1.0", true, "current", "", ""},
		{"1.0", "1.0 1.0-dev2", "1.0 1.0-dev2", true, "current", "", ""},
	} {
		permutations(strings.Fields(tc.main), func(main []string) {
			m := model.Module{Name: "core", ScalaVersion: "2.13.12", Repositories: repos("central"),
				Dependencies: []model.Dependency{scalaDep("com.example", "lib", "lib_2.13", tc.current)},
				CrossBuilds:  []model.CrossBuild{{ScalaVersion: "3.3.1", Dependencies: []model.Dependency{scalaDep("com.example", "lib", "lib_3", tc.current)}}}}
			r := Run(t.Context(), &model.Project{Modules: []model.Module{m}}, Options{AllowPreRelease: tc.pre,
				MetadataClient: versions(map[string][]string{"lib_2.13": main, "lib_3": strings.Fields(tc.cross)})}).Results[0]
			if r.Status != tc.status || r.Patch != tc.patch || r.Latest != tc.patch || r.Reason != tc.reason {
				t.Errorf("%s in %v and %s: %+v", tc.current, main, tc.cross, r)
			}
		})
	}
}
