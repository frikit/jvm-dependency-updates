package check

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// mavenRepository serves maven-metadata.xml and POMs. Paths absent from
// files answer 404, POMs whose path contains "fail" answer 500.
func mavenRepository(t *testing.T, files map[string]string) (*httptest.Server, func() map[string]int) {
	t.Helper()
	var mu sync.Mutex
	requests := map[string]int{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		requests[path]++
		mu.Unlock()
		switch body, ok := files[path]; {
		case strings.Contains(path, "fail") && strings.HasSuffix(path, ".pom"):
			w.WriteHeader(http.StatusInternalServerError)
		case ok:
			fmt.Fprint(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(requests)
	}
}

func versionsXML(vs ...string) string {
	return "<metadata><versioning><versions><version>" + strings.Join(vs, "</version><version>") + "</version></versions></versioning></metadata>"
}

func prerequisite(maven string) string {
	if maven == "" {
		return "<project></project>"
	}
	return "<project><prerequisites><maven>" + maven + "</maven></prerequisites><properties><mavenVersion>4.0.0-rc-6</mavenVersion></properties></project>"
}

func TestMavenRequirements(t *testing.T) {
	files := map[string]string{
		"p/compiler/maven-metadata.xml":                     versionsXML("1.0.0", "1.0.1", "1.2.0", "2.0.0", "3.0.0-beta-1"),
		"p/compiler/1.0.1/compiler-1.0.1.pom":               prerequisite("3.6.3"),
		"p/compiler/1.2.0/compiler-1.2.0.pom":               prerequisite("[3.9.0,)"),
		"p/compiler/2.0.0/compiler-2.0.0.pom":               prerequisite("${mavenVersion}"),
		"p/compiler/3.0.0-beta-1/compiler-3.0.0-beta-1.pom": prerequisite("4.1.0"),
		"p/plain/maven-metadata.xml":                        versionsXML("1.0", "1.1"),
		"p/plain/1.1/plain-1.1.pom":                         prerequisite(""),
		"p/nopom/maven-metadata.xml":                        versionsXML("1.0", "1.1"),
		"p/failing/maven-metadata.xml":                      versionsXML("1.0", "1.1"),
		"p/lib/maven-metadata.xml":                          versionsXML("1.0", "2.0"),
		"p/lib/2.0/lib-2.0.pom":                             prerequisite("9.0"),
	}
	plugin := func(a, v string) model.Dependency {
		return model.Dependency{Group: "p", Artifact: a, Version: v, Kind: model.KindPlugin}
	}
	compiler := plugin("compiler", "1.0.0")
	for _, tc := range []struct {
		name          string
		tool, maven   string
		pre           bool
		deps          []model.Dependency
		want          map[string]map[string]string // artifact -> requiresMaven
		pomsRequested int
	}{
		{name: "Maven 3.8", tool: "maven", maven: "3.8.8", deps: []model.Dependency{compiler},
			want: map[string]map[string]string{"compiler": {"1.2.0": "3.9.0", "2.0.0": "4.0.0-rc-6"}}, pomsRequested: 3},
		{name: "Maven 3.9", tool: "maven", maven: "3.9.11", deps: []model.Dependency{compiler},
			want: map[string]map[string]string{"compiler": {"2.0.0": "4.0.0-rc-6"}}, pomsRequested: 3},
		{name: "Maven 3.9.0 meets 3.9.0", tool: "maven", maven: "3.9", deps: []model.Dependency{compiler},
			want: map[string]map[string]string{"compiler": {"2.0.0": "4.0.0-rc-6"}}, pomsRequested: 3},
		{name: "a release meets its candidate", tool: "maven", maven: "4.0.0", deps: []model.Dependency{compiler},
			want: map[string]map[string]string{}, pomsRequested: 3},
		{name: "pre-release offered", tool: "maven", maven: "4.0.0", pre: true, deps: []model.Dependency{compiler},
			want: map[string]map[string]string{"compiler": {"3.0.0-beta-1": "4.1.0"}}, pomsRequested: 3},
		// Only Latest is read, for relocations.
		{name: "unknown build Maven", tool: "maven", deps: []model.Dependency{compiler},
			want: map[string]map[string]string{}, pomsRequested: 1},
		{name: "not Maven", tool: "gradle", maven: "3.8.8", deps: []model.Dependency{compiler},
			want: map[string]map[string]string{}, pomsRequested: 1},
		{name: "no prerequisites, no POM, failed POM", tool: "maven", maven: "3.0",
			deps: []model.Dependency{plugin("plain", "1.0"), plugin("nopom", "1.0"), plugin("failing", "1.0")},
			want: map[string]map[string]string{}, pomsRequested: 3},
		{name: "libraries are not read", tool: "maven", maven: "3.0",
			deps: []model.Dependency{{Group: "p", Artifact: "lib", Version: "1.0"}},
			want: map[string]map[string]string{}, pomsRequested: 1},
		{name: "plugin declared twice", tool: "maven", maven: "3.8.8", deps: []model.Dependency{compiler, compiler},
			want: map[string]map[string]string{"compiler": {"1.2.0": "3.9.0", "2.0.0": "4.0.0-rc-6"}}, pomsRequested: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, requests := mavenRepository(t, files)
			p := &model.Project{Tool: tc.tool, ToolVersion: tc.maven, Modules: []model.Module{{
				Name: "app", Dependencies: tc.deps, Repositories: []model.Repository{{ID: "central", URL: s.URL}},
			}}}
			client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir()})
			r := Run(t.Context(), p, Options{MetadataClient: client, AllowPreRelease: tc.pre})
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
				if !maps.Equal(res.RequiresMaven, want) {
					t.Errorf("%s: requiresMaven %v, want %v", res.Dependency.Artifact, res.RequiresMaven, want)
				}
			}
			// Each POM is read once, by the relocation and requirement passes
			// together.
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

// prerequisiteStub answers every POM with the same Maven prerequisite and
// counts the reads.
type prerequisiteStub struct {
	maven   string
	reads   int
	parents []string // the IDs of the parent repositories of the last read
}

func (s *prerequisiteStub) MavenPrerequisite(_ context.Context, _ model.Repository, _, _, _ string, parents ...model.Repository) (string, error) {
	s.reads++
	s.parents = nil
	for _, r := range parents {
		s.parents = append(s.parents, r.ID)
	}
	return s.maven, nil
}

// The label comes from the repository that offered the version, the first
// that lists it; an Ivy repository there has no POM, so no label.
func TestMavenRequirementsOfferingRepository(t *testing.T) {
	ivy := model.Repository{ID: "ivy", URL: "https://ivy.invalid/", Layout: model.LayoutIvy}
	maven := model.Repository{ID: "maven", URL: "https://maven.invalid/"}
	failed := model.Repository{ID: "failed", URL: "https://failed.invalid/"}
	lookupIn := func(r model.Repository) *lookup {
		l := &lookup{coordinate: coordinate{r, "p", "compiler"}, versions: []string{"1.0.0", "1.2.0"}}
		if r == failed {
			l.versions, l.err = nil, errors.New("unreachable")
		}
		return l
	}
	// Parents are looked for in every Maven-layout repository of the
	// lookups, also one whose lookup failed.
	for _, tc := range []struct {
		name    string
		repos   []model.Repository
		want    map[string]string
		reads   int
		parents []string
	}{
		{"Ivy first", []model.Repository{ivy, maven}, nil, 0, nil},
		{"Maven first", []model.Repository{maven, ivy}, map[string]string{"1.2.0": "3.9.0"}, 1, []string{"maven"}},
		{"failed lookup first", []model.Repository{failed, maven}, map[string]string{"1.2.0": "3.9.0"}, 1, []string{"failed", "maven"}},
	} {
		var lookups []*lookup
		for _, r := range tc.repos {
			lookups = append(lookups, lookupIn(r))
		}
		results := []Result{{Status: "outdated", Minor: "1.2.0", Latest: "1.2.0",
			Dependency: model.Dependency{Group: "p", Artifact: "compiler", Version: "1.0.0", Kind: model.KindPlugin}}}
		client := &prerequisiteStub{maven: "3.9.0"}
		mavenRequirements(t.Context(), client, "3.8.8", results, [][]*lookup{lookups}, []pomParents{parentsOf([][]*lookup{lookups}, nil)}, 0)
		if !maps.Equal(results[0].RequiresMaven, tc.want) || client.reads != tc.reads || !slices.Equal(client.parents, tc.parents) {
			t.Errorf("%s: %v after %d reads (parents %v), want %v", tc.name, results[0].RequiresMaven, client.reads, client.parents, tc.want)
		}
	}
}
