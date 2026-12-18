package check

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestScalaRule(t *testing.T) {
	for _, tc := range []struct {
		tool, toolVersion string
		scala3, lib       string // the POM's scala3-library_3 and scala-library
		build             string
		applies           bool
		need              string
	}{
		// The compiler of Scala 3.3 cannot read TASTy from 3.9, with any tool.
		{"sbt", "1.13.2", "3.9.0", "", "3.3.7", true, "3.9.0"},
		{"mill", "1.1.0", "3.9.0", "", "3.3.7", true, "3.9.0"},
		{"", "", "3.4.0", "", "3.3.7", true, "3.4.0"},
		{"sbt", "1.13.2", "3.10.1", "", "3.9.0", true, "3.10.1"},
		// From Scala 3.8 the standard library is scala-library 3.x.
		{"sbt", "1.13.2", "", "3.10.1", "3.9.0", true, "3.10.1"},
		{"sbt", "1.13.2", "3.9.0", "3.10.1", "3.3.7", true, "3.10.1"},
		// A later patch on the same minor compiles with sbt 1 ...
		{"sbt", "1.13.2", "3.3.8", "", "3.3.1", true, ""},
		{"mill", "1.1.0", "3.3.8", "", "3.3.1", true, ""},
		// ... but sbt 2.1 refuses a later scala3-library ...
		{"sbt", "2.1.3", "3.3.8", "", "3.3.1", true, "3.3.8"},
		{"sbt", "2.1.0-M1", "3.3.8", "", "3.3.1", true, "3.3.8"},
		{"sbt", "2.0.12", "3.3.8", "", "3.3.1", true, ""},
		{"sbt", "2.1.3", "3.3.8", "", "3.3.8", true, ""},
		{"sbt", "2.1.3", "3.3.1", "", "3.3.8", true, ""},
		{"sbt", "2.1.3", "3.8.0", "", "3.8.0-RC1", true, "3.8.0"},
		// ... and checks only scala3-library, not scala-library.
		{"sbt", "2.1.3", "", "3.9.1", "3.9.0", true, ""},
		{"sbt", "2.1.3", "3.9.0", "3.9.1", "3.9.0", true, ""},
		// A Scala 2 library in a Scala 3 build is not compared.
		{"sbt", "2.1.3", "", "2.13.18", "3.3.7", true, ""},
		// scala-cli's launcher defaults name no minor version.
		{"", "", "3.9.0", "", "3", false, ""},
		{"", "", "3.9.0", "", "3.nightly", false, ""},
		{"", "", "3.9.0", "", "3.lts", false, ""},
		// Scala 2.13: sbt 1.10.0 and later refuse a newer scala-library.
		{"sbt", "1.13.2", "", "2.13.18", "2.13.12", true, "2.13.18"},
		{"sbt", "1.10.0", "", "2.13.18", "2.13.12", true, "2.13.18"},
		{"sbt", "2.1.3", "", "2.13.18", "2.13.12", true, "2.13.18"},
		{"sbt", "1.13.2", "", "2.13.12", "2.13.12", true, ""},
		{"sbt", "1.9.9", "", "2.13.18", "2.13.12", false, ""},
		{"sbt", "", "", "2.13.18", "2.13.12", false, ""},
		{"mill", "1.1.0", "", "2.13.18", "2.13.12", false, ""},
		{"sbt", "1.13.2", "3.9.0", "", "2.13.12", true, ""},
		// Scala 2.12 stays forward compatible.
		{"sbt", "1.13.2", "", "2.12.21", "2.12.18", false, ""},
		{"sbt", "1.13.2", "3.9.0", "", "", false, ""},
	} {
		rule := scalaRule{tc.tool, tc.toolVersion}
		if got := rule.applies(tc.build); got != tc.applies {
			t.Errorf("%s %s, Scala %s: applies %v, want %v", tc.tool, tc.toolVersion, tc.build, got, tc.applies)
		}
		libs := metadata.ScalaLibraries{Scala3Library: tc.scala3, Library: tc.lib}
		if got := rule.need(libs, tc.build); got != tc.need {
			t.Errorf("%s %s, Scala %s, POM %+v: need %q, want %q", tc.tool, tc.toolVersion, tc.build, libs, got, tc.need)
		}
	}
}

func TestScalaSeries(t *testing.T) {
	for v, want := range map[string]string{"3.9.0": "3.9", "3.10.1-RC1": "3.10", "3.4": "3.4", "3": "3", "2.13.18": "2.13", "": ""} {
		if got := scalaSeries(v); got != want {
			t.Errorf("scalaSeries(%q) = %q, want %q", v, got, want)
		}
	}
}

// scalaPOM is a POM that depends on the Scala standard library lib:v.
func scalaPOM(lib, v string) string {
	return "<project><dependencies><dependency><groupId>org.scala-lang</groupId><artifactId>" + lib +
		"</artifactId><version>" + v + "</version></dependency></dependencies></project>"
}

func TestScalaRequirements(t *testing.T) {
	files := map[string]string{
		// As com.softwaremill.sttp.client4:core_3: 4.0.x is built with 3.3,
		// 4.1 with 3.9; 5.0.0 with the Scala 3 scala-library of 3.8 and later.
		"g/core_3/maven-metadata.xml":             versionsXML("4.0.15", "4.0.27", "4.1.6", "5.0.0"),
		"g/core_3/4.0.27/core_3-4.0.27.pom":       scalaPOM("scala3-library_3", "3.3.8"),
		"g/core_3/4.1.6/core_3-4.1.6.pom":         scalaPOM("scala3-library_3", "3.9.0"),
		"g/core_3/5.0.0/core_3-5.0.0.pom":         scalaPOM("scala-library", "3.10.1"),
		"g/core_2.13/maven-metadata.xml":          versionsXML("4.0.15", "4.0.27", "4.1.6", "5.0.0"),
		"g/core_2.13/4.0.27/core_2.13-4.0.27.pom": scalaPOM("scala-library", "2.13.16"),
		"g/core_2.13/4.1.6/core_2.13-4.1.6.pom":   scalaPOM("scala-library", "2.13.18"),
		"g/core_2.13/5.0.0/core_2.13-5.0.0.pom":   scalaPOM("scala-library", "2.13.18"),
		"g/core_2.12/maven-metadata.xml":          versionsXML("4.0.15", "4.1.6"),
		"g/core_2.12/4.1.6/core_2.12-4.1.6.pom":   scalaPOM("scala-library", "2.12.21"),
		"g/java/maven-metadata.xml":               versionsXML("1.0", "1.1", "2.0"),
		"g/plugin_3/maven-metadata.xml":           versionsXML("1.0", "2.0"),
		"g/plugin_3/2.0/plugin_3-2.0.pom":         scalaPOM("scala3-library_3", "3.9.0"),
		"g/failing_3/maven-metadata.xml":          versionsXML("1.0", "2.0"),
		"g/only3_3/maven-metadata.xml":            versionsXML("1.0", "2.0"),
		"g/only3_3/2.0/only3_3-2.0.pom":           scalaPOM("scala3-library_3", "3.9.0"),
	}
	lib := func(a, v string) model.Dependency {
		return model.Dependency{Group: "g", Artifact: a, Name: strings.Split(a, "_")[0], Version: v}
	}
	core3, core213 := lib("core_3", "4.0.15"), lib("core_2.13", "4.0.15")
	for _, tc := range []struct {
		name          string
		tool, version string
		module        model.Module
		want          map[string]map[string][]string // artifact -> requiresScala
		pomsRequested int
	}{
		{name: "Scala 3.3 with sbt 1", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}},
			want:   map[string]map[string][]string{"core_3": {"4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 3},
		{name: "Scala 3.3 with sbt 2.1", tool: "sbt", version: "2.1.3",
			module: model.Module{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}},
			want:   map[string]map[string][]string{"core_3": {"4.0.27": {"3.3.8"}, "4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 3},
		{name: "Scala 3.3 with Mill", tool: "mill", version: "1.1.0",
			module: model.Module{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}},
			want:   map[string]map[string][]string{"core_3": {"4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 3},
		{name: "Scala 3.9", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "3.9.0", Dependencies: []model.Dependency{core3}},
			want:   map[string]map[string][]string{"core_3": {"5.0.0": {"3.10.1"}}}, pomsRequested: 3},
		{name: "Scala 2.13 with sbt 1.13", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "2.13.16", Dependencies: []model.Dependency{core213}},
			want:   map[string]map[string][]string{"core_2.13": {"4.1.6": {"2.13.18"}, "5.0.0": {"2.13.18"}}}, pomsRequested: 3},
		// Only Latest is read, for relocations.
		{name: "Scala 2.13 with sbt 1.9", tool: "sbt", version: "1.9.9",
			module: model.Module{ScalaVersion: "2.13.12", Dependencies: []model.Dependency{core213}},
			want:   map[string]map[string][]string{}, pomsRequested: 1},
		{name: "Scala 2.13 with Mill", tool: "mill", version: "1.1.0",
			module: model.Module{ScalaVersion: "2.13.12", Dependencies: []model.Dependency{core213}},
			want:   map[string]map[string][]string{}, pomsRequested: 1},
		{name: "Scala 2.12", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "2.12.18", Dependencies: []model.Dependency{lib("core_2.12", "4.0.15")}},
			want:   map[string]map[string][]string{}, pomsRequested: 1},
		{name: "no Scala version", tool: "sbt", version: "1.13.2",
			module: model.Module{Dependencies: []model.Dependency{core3}},
			want:   map[string]map[string][]string{}, pomsRequested: 1},
		// Java libraries, plugins and failed POMs are not labelled; only
		// Latest of the Java library and the plugin is read.
		{name: "not a Scala library", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{
				lib("java", "1.0"), {Group: "g", Artifact: "plugin_3", Version: "1.0", Kind: model.KindPlugin}, lib("failing_3", "1.0")}},
			want: map[string]map[string][]string{}, pomsRequested: 3},
		{name: "declared twice", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3, core3}},
			want:   map[string]map[string][]string{"core_3": {"4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 3},
		// Each artifact of a cross-built row is compared with its own Scala.
		{name: "cross build", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "2.13.16", Dependencies: []model.Dependency{core213},
				CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}}}},
			want: map[string]map[string][]string{"core_2.13": {
				"4.1.6": {"2.13.18", "3.9.0"}, "5.0.0": {"2.13.18", "3.10.1"}}}, pomsRequested: 6},
		{name: "cross build, Scala 3 alone needs more", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "2.13.18", Dependencies: []model.Dependency{core213},
				CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}}}},
			want: map[string]map[string][]string{"core_2.13": {"4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 6},
		// A row only a cross build declares uses that build's Scala, not the
		// module's.
		{name: "declared by a cross build only", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "2.13.16", Dependencies: []model.Dependency{},
				CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{lib("only3_3", "1.0")}}}},
			want: map[string]map[string][]string{"only3_3": {"2.0": {"3.9.0"}}}, pomsRequested: 1},
		// A Scala 2.13 build that uses the _3 artifact (for2_13Use3) next to
		// a Scala 3 build: the Scala 3 build's version decides.
		{name: "for2_13Use3", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "2.13.16", Dependencies: []model.Dependency{core3},
				CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}}}},
			want: map[string]map[string][]string{"core_3": {"4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 3},
		// scala-cli's "3" names no minor version: only Latest is read.
		{name: "Scala 3 launcher default", tool: "scala-cli",
			module: model.Module{ScalaVersion: "3", Dependencies: []model.Dependency{core3}},
			want:   map[string]map[string][]string{}, pomsRequested: 1},
		// Two cross builds on the same artifact: the lower Scala decides.
		{name: "same artifact for two Scala 3 versions", tool: "sbt", version: "1.13.2",
			module: model.Module{ScalaVersion: "3.9.0", Dependencies: []model.Dependency{core3},
				CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{core3}}}},
			want: map[string]map[string][]string{"core_3": {"4.1.6": {"3.9.0"}, "5.0.0": {"3.10.1"}}}, pomsRequested: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, requests := mavenRepository(t, files)
			m := tc.module
			m.Name = "app"
			m.Repositories = []model.Repository{{ID: "central", URL: s.URL}}
			p := &model.Project{Tool: tc.tool, ToolVersion: tc.version, Modules: []model.Module{m}}
			client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir()})
			r := Run(t.Context(), p, Options{MetadataClient: client})
			if len(r.Errors) > 0 {
				t.Errorf("errors: %q", r.Errors)
			}
			for _, res := range r.Results {
				if res.Status != "outdated" {
					t.Errorf("%s: %s %s", res.Dependency.Artifact, res.Status, res.Reason)
				}
				want := tc.want[res.Dependency.Artifact]
				if len(want) == 0 {
					want = nil
				}
				if !maps.EqualFunc(res.RequiresScala, want, slices.Equal) {
					t.Errorf("%s: requiresScala %v, want %v", res.Dependency.Artifact, res.RequiresScala, want)
				}
			}
			poms := 0
			for path, n := range requests() {
				if strings.HasSuffix(path, ".pom") {
					poms++
					if n != 1 {
						t.Errorf("%s requested %d times", path, n)
					}
				}
			}
			if poms != tc.pomsRequested {
				t.Errorf("read %d POMs, want %d: %v", poms, tc.pomsRequested, requests())
			}
		})
	}
}

// The Scala version of each artifact of a row is the lowest of the builds
// that use it.
func TestRowsScala(t *testing.T) {
	dep := func(a string) model.Dependency {
		return model.Dependency{Group: "g", Artifact: a, Name: strings.Split(a, "_")[0], Version: "1"}
	}
	m := model.Module{ScalaVersion: "2.13.16", Dependencies: []model.Dependency{dep("a_2.13")},
		CrossBuilds: []model.CrossBuild{
			{ScalaVersion: "3.9.0", Dependencies: []model.Dependency{dep("a_3"), dep("b_3")}},
			{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{dep("a_3"), dep("b_3")}},
			{ScalaVersion: "2.13.12", Dependencies: []model.Dependency{dep("a_2.13")}},
		}}
	got := rows(m)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	if want := []string{"2.13.12", "3.3.7"}; !slices.Equal(got[0].scala, want) {
		t.Errorf("a: %q, want %q", got[0].scala, want)
	}
	if want := []string{"3.3.7"}; !slices.Equal(got[1].scala, want) || len(got[1].cross) != 0 {
		t.Errorf("b: %q %v, want %q", got[1].scala, got[1].cross, want)
	}
	// for2_13Use3: the _3 artifact keeps the Scala 3 version, whichever
	// build is the module's own.
	shared := rows(model.Module{ScalaVersion: "2.13.12", Dependencies: []model.Dependency{dep("c_3")},
		CrossBuilds: []model.CrossBuild{
			{ScalaVersion: "3.9.0", Dependencies: []model.Dependency{dep("c_3")}},
			{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{dep("c_3")}},
			{ScalaVersion: "2.12.18", Dependencies: []model.Dependency{dep("c_3")}},
		}})
	if want := []string{"3.3.7"}; len(shared) != 1 || !slices.Equal(shared[0].scala, want) {
		t.Errorf("for2_13Use3: %+v", shared)
	}
	if !lowerScala("c_3", "3.3.7", "") || lowerScala("c_3", "", "3.3.7") {
		t.Error("lowerScala with an unknown Scala version")
	}
	plain := rows(model.Module{ScalaVersion: "3.3.7", Dependencies: []model.Dependency{dep("a_3")}})
	if want := []string{"3.3.7"}; len(plain) != 1 || !slices.Equal(plain[0].scala, want) {
		t.Errorf("no cross builds: %+v", plain)
	}
}

// scalaStub answers every POM with the same Scala libraries and counts the
// reads.
type scalaStub struct {
	libs    metadata.ScalaLibraries
	reads   int
	parents []string // the IDs of the parent repositories of the last read
}

func (s *scalaStub) ScalaLibrary(_ context.Context, _ model.Repository, _, _, _ string, parents ...model.Repository) (metadata.ScalaLibraries, error) {
	s.reads++
	s.parents = nil
	for _, r := range parents {
		s.parents = append(s.parents, r.ID)
	}
	return s.libs, nil
}

// The label comes from the repository that offered the version, the first
// that lists it; an Ivy repository there has no POM, so no label.
func TestScalaRequirementsOfferingRepository(t *testing.T) {
	ivy := model.Repository{ID: "ivy", URL: "https://ivy.invalid/", Layout: model.LayoutIvy}
	maven := model.Repository{ID: "maven", URL: "https://maven.invalid/"}
	other := model.Repository{ID: "other", URL: "https://other.invalid/"}
	lookupIn := func(r model.Repository) *lookup {
		return &lookup{coordinate: coordinate{r, "g", "core_3"}, versions: []string{"4.0.15", "4.1.6"}}
	}
	for _, tc := range []struct {
		name  string
		repos []model.Repository
		want  map[string][]string
		reads int
	}{
		{"Ivy first", []model.Repository{ivy, maven}, nil, 0},
		{"Maven first", []model.Repository{maven, ivy}, map[string][]string{"4.1.6": {"3.9.0"}}, 1},
		{"other Maven repository", []model.Repository{maven, other}, map[string][]string{"4.1.6": {"3.9.0"}}, 1},
	} {
		var lookups []*lookup
		for _, r := range tc.repos {
			lookups = append(lookups, lookupIn(r))
		}
		results := []Result{{Status: "outdated", Minor: "4.1.6", Latest: "4.1.6",
			Dependency: model.Dependency{Group: "g", Artifact: "core_3", Version: "4.0.15", Kind: model.KindLibrary}}}
		client := &scalaStub{libs: metadata.ScalaLibraries{Scala3Library: "3.9.0"}}
		scalaRequirements(t.Context(), client, scalaRule{"sbt", "1.13.2"}, results, [][][]*lookup{{lookups}}, [][]string{{"3.3.7"}}, []pomParents{parentsOf([][]*lookup{lookups}, nil)}, 0)
		var parents []string // parents are looked for in the Maven-layout repositories
		for _, r := range tc.repos {
			if !r.Ivy() && client.reads > 0 {
				parents = append(parents, r.ID)
			}
		}
		if !maps.EqualFunc(results[0].RequiresScala, tc.want, slices.Equal) || client.reads != tc.reads || !slices.Equal(client.parents, parents) {
			t.Errorf("%s: %v after %d reads (parents %v), want %v", tc.name, results[0].RequiresScala, client.reads, client.parents, tc.want)
		}
	}
}
