package check

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestContentRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rule          model.ContentRule
		group, module string
		want          bool
		err           bool
	}{
		{"group", model.ContentRule{Group: "com.android"}, "com.android", "a", true, false},
		{"group is not a prefix", model.ContentRule{Group: "com.android"}, "com.android.tools", "a", false, false},
		{"other group", model.ContentRule{Group: "com.android"}, "com.androidx", "a", false, false},
		{"subgroups", model.ContentRule{Group: "com.android", Match: model.MatchSubgroups}, "com.android.tools", "a", true, false},
		{"subgroups itself", model.ContentRule{Group: "com.android", Match: model.MatchSubgroups}, "com.android", "a", true, false},
		{"subgroups needs a dot", model.ContentRule{Group: "com.android", Match: model.MatchSubgroups}, "com.androidx", "a", false, false},
		{"module", model.ContentRule{Group: "g", Artifact: "m"}, "g", "m", true, false},
		{"other module", model.ContentRule{Group: "g", Artifact: "m"}, "g", "n", false, false},
		{"regex group", model.ContentRule{Group: `org\.jetbrains\..*`, Match: model.MatchRegex}, "org.jetbrains.kotlin", "x", true, false},
		{"regex is anchored", model.ContentRule{Group: `jetbrains`, Match: model.MatchRegex}, "org.jetbrains", "x", false, false},
		{"regex alternation is anchored", model.ContentRule{Group: `a|b`, Match: model.MatchRegex}, "ab", "x", false, false},
		{"regex module", model.ContentRule{Group: "org.jetbrains.kotlin", Artifact: ".*-for-ide", Match: model.MatchRegex}, "org.jetbrains.kotlin", "kotlin-compiler-for-ide", true, false},
		{"regex module mismatch", model.ContentRule{Group: "org.jetbrains.kotlin", Artifact: ".*-for-ide", Match: model.MatchRegex}, "org.jetbrains.kotlin", "kotlin-stdlib", false, false},
		// includeModule("com.example", "m") is stored as a regex, so the dot matches any character.
		{"includeModule dot", model.ContentRule{Group: "com.example", Artifact: "m", Match: model.MatchRegex}, "comXexample", "m", true, false},
		{"lookahead", model.ContentRule{Group: `(?!x).*`, Match: model.MatchRegex}, "g", "m", false, true},
		{"intersection", model.ContentRule{Group: `[a-z&&[^b]]+`, Match: model.MatchRegex}, "g", "m", false, true},
		{"unknown kind", model.ContentRule{Group: "g", Match: "glob"}, "g", "m", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ruleMatches(tc.rule, tc.group, tc.module)
			if got != tc.want || (err != nil) != tc.err {
				t.Fatal(got, err)
			}
		})
	}
}

func TestAdmits(t *testing.T) {
	include := []model.ContentRule{{Group: "com.android", Match: model.MatchSubgroups}}
	for _, tc := range []struct {
		name    string
		content *model.RepositoryContent
		group   string
		want    bool
	}{
		{"no filter", nil, "x", true},
		{"included", &model.RepositoryContent{Include: include}, "com.android.tools", true},
		{"not included", &model.RepositoryContent{Include: include}, "x", false},
		{"excluded", &model.RepositoryContent{Exclude: include}, "com.android", false},
		{"not excluded", &model.RepositoryContent{Exclude: include}, "x", true},
		{"included and excluded", &model.RepositoryContent{Include: include, Exclude: []model.ContentRule{{Group: "com.android.tools"}}}, "com.android.tools", false},
		{"versions only", &model.RepositoryContent{SnapshotsOnly: true}, "x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := admits(tc.content, tc.group, "m"); got != tc.want || err != nil {
				t.Fatal(got, err)
			}
		})
	}
}

func TestServedVersions(t *testing.T) {
	versions := []string{"1.0", "1.1-SNAPSHOT", "2.0"}
	for _, tc := range []struct {
		name    string
		content *model.RepositoryContent
		want    []string
	}{
		{"no filter", nil, versions},
		{"releases", &model.RepositoryContent{ReleasesOnly: true}, []string{"1.0", "2.0"}},
		{"snapshots", &model.RepositoryContent{SnapshotsOnly: true}, []string{"1.1-SNAPSHOT"}},
		{"groups only", &model.RepositoryContent{Include: []model.ContentRule{{Group: "g"}}}, versions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := servedVersions(tc.content, versions); !slices.Equal(got, tc.want) {
				t.Fatal(got)
			}
		})
	}
	if got := servedVersions(&model.RepositoryContent{SnapshotsOnly: true}, []string{"1.0"}); got != nil {
		t.Fatal("an emptied listing must be absent", got)
	}
}

// A coordinate is sent only to the repositories whose content filters admit
// it; lookups are shared across modules whose filters differ.
func TestContentRouting(t *testing.T) {
	google := model.Repository{ID: "google", URL: "https://google.invalid", Content: &model.RepositoryContent{
		Include: []model.ContentRule{{Group: "com.android", Match: model.MatchSubgroups}}}}
	central := model.Repository{ID: "central", URL: "https://central.invalid", Content: &model.RepositoryContent{
		Exclude: []model.ContentRule{{Group: "com.android", Match: model.MatchSubgroups}}}}
	snapshots := model.Repository{ID: "snapshots", URL: "https://snapshots.invalid", Content: &model.RepositoryContent{SnapshotsOnly: true}}
	plain := model.Repository{ID: "central", URL: "https://central.invalid"}
	p := &model.Project{Modules: []model.Module{
		{Name: "app", Repositories: []model.Repository{google, central, snapshots}, Dependencies: []model.Dependency{
			{Group: "com.android.tools", Artifact: "r8", Version: "1.0"},
			{Group: "org.slf4j", Artifact: "slf4j-api", Version: "1.0"},
		}},
		{Name: "lib", Repositories: []model.Repository{plain}, Dependencies: []model.Dependency{
			{Group: "org.slf4j", Artifact: "slf4j-api", Version: "1.0"},
		}},
		{Name: "only-google", Repositories: []model.Repository{google}, Dependencies: []model.Dependency{
			{Group: "org.slf4j", Artifact: "slf4j-api", Version: "1.0"},
		}},
	}}
	var mu sync.Mutex
	calls := map[string][]string{}
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r.Content != nil {
			t.Errorf("content filter passed to the client for %s", r.ID)
		}
		mu.Lock()
		calls[g+":"+a] = append(calls[g+":"+a], r.ID)
		mu.Unlock()
		if r.ID == "snapshots" {
			return []string{"1.1-SNAPSHOT"}, nil
		}
		return []string{"1.0", "2.0"}, nil
	})
	report := Run(t.Context(), p, Options{MetadataClient: client})
	// The snapshots-only repository serves no release.
	want := map[string][]string{
		"com.android.tools:r8": {"google"},
		"org.slf4j:slf4j-api":  {"central"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
	var got [][3]string
	for _, r := range report.Results {
		got = append(got, [3]string{r.Status, r.Latest, r.Reason})
	}
	wantResults := [][3]string{
		{"outdated", "2.0", ""},
		{"outdated", "2.0", ""},
		{"outdated", "2.0", ""},
		{"unchecked", "", "excluded from every declared repository by content filters"},
	}
	if !reflect.DeepEqual(got, wantResults) || len(report.Errors) > 0 {
		t.Fatal(got, report.Errors)
	}
	// Pre-releases, snapshots among them, make it worth asking.
	clear(calls)
	report = Run(t.Context(), p, Options{MetadataClient: client, AllowPreRelease: true})
	for _, ids := range calls {
		slices.Sort(ids)
	}
	want = map[string][]string{
		"com.android.tools:r8": {"google", "snapshots"},
		"org.slf4j:slf4j-api":  {"central", "snapshots"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal(calls)
	}
	if r := report.Results[1]; r.Latest != "2.0" {
		t.Fatal("a snapshot below the latest release", r)
	}
}

func TestContentSnapshotVersions(t *testing.T) {
	releases := model.Repository{ID: "releases", URL: "https://releases.invalid", Content: &model.RepositoryContent{ReleasesOnly: true}}
	snapshots := model.Repository{ID: "snapshots", URL: "https://snapshots.invalid", Content: &model.RepositoryContent{SnapshotsOnly: true}}
	p := &model.Project{Modules: []model.Module{{Name: "app", Repositories: []model.Repository{releases, snapshots},
		Dependencies: []model.Dependency{{Group: "g", Artifact: "a", Version: "1.0-SNAPSHOT"}}}}}
	// Both repositories list everything; each serves only its kind of version.
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		return []string{"1.0-SNAPSHOT", "1.0", "1.1-SNAPSHOT"}, nil
	})
	r := Run(t.Context(), p, Options{MetadataClient: client}).Results[0]
	if r.Status != "outdated" || r.Latest != "1.1-SNAPSHOT" || r.RepositoryID != "snapshots" {
		t.Fatal(r)
	}
	p.Modules[0].Repositories = []model.Repository{releases}
	r = Run(t.Context(), p, Options{MetadataClient: client}).Results[0]
	if r.Status != "outdated" || r.Latest != "1.0" || r.RepositoryID != "releases" {
		t.Fatal(r)
	}
}

func TestContentRegexError(t *testing.T) {
	bad := model.Repository{ID: "bad", URL: "https://bad.invalid", Content: &model.RepositoryContent{
		Include: []model.ContentRule{{Group: `(?<=x)y`, Match: model.MatchRegex}}}}
	p := project(library("a", "1"))
	p.Modules[0].Repositories = append(repos("one"), bad)
	asked := false
	report := Run(t.Context(), p, Options{MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
		asked = true
		return nil, nil
	})})
	r := report.Results[0]
	if asked || r.Status != "unchecked" || r.Reason != `content filter of repository bad: cannot evaluate the regular expression "(?<=x)y"` {
		t.Fatal(asked, r)
	}
}
