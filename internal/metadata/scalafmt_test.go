package metadata

import (
	"encoding/hex"
	"reflect"
	"slices"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// sbt-scalafmt before 2.6 downloads scalafmt with scalafmt-dynamic's own
// coursier: a repository gets the first of the project's own credentials
// for its host, on the first request, whatever the realm; the build's
// other credentials are not sent (observed with sbt 1.12.15 and
// sbt-scalafmt 2.5.6). Those credentials are keyed to the repository and
// the client, so a repository of the same ID that sbt reads gets none of
// them (#43).
func TestScalafmtDynamicCredentials(t *testing.T) {
	hexOf := func(s string) []string { return []string{hex.EncodeToString([]byte(s))} }
	for _, tc := range []struct {
		name   string
		client string
		creds  []model.Credential
		want   [][]string
	}{
		{"the project's credentials", model.ClientScalafmtDynamic,
			[]model.Credential{{RepositoryID: "mine", Host: "127.0.0.1", Username: "root", Password: "p", Client: model.ClientScalafmtDynamic, CoursierRedirects: true}},
			[][]string{hexOf("root:p")}},
		{"not the build's", model.ClientScalafmtDynamic,
			[]model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "build", Password: "p"}},
			[][]string{nil}},
		{"not to sbt's lookups", "",
			[]model.Credential{{RepositoryID: "mine", Host: "127.0.0.1", Username: "root", Password: "p", Client: model.ClientScalafmtDynamic, CoursierRedirects: true}},
			[][]string{nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, `Basic realm="R"`)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.12.15", Build: &model.BuildConfig{Credentials: tc.creds}})
			c.Versions(t.Context(), model.Repository{ID: "mine", URL: srv.URL + "/m2/", Client: tc.client}, "org.scalameta", "scalafmt-core_2.13")
			got := seen()
			if len(got) == 0 || !reflect.DeepEqual(got[:1], tc.want) {
				t.Errorf("Authorization %q, want %q first", got, tc.want)
			}
			// Nothing after the challenge either.
			for _, g := range got {
				if tc.want[0] == nil && g != nil {
					t.Errorf("Authorization %q, want none", got)
					break
				}
			}
		})
	}
}

// Two projects' scalafmt lookups of one repository ID and URL are told
// apart by their scope: each sends its own project's credentials, and
// neither reuses the other's answer (#43).
func TestScalafmtDynamicScope(t *testing.T) {
	hexOf := func(s string) []string { return []string{hex.EncodeToString([]byte(s))} }
	srv, seen := ivyRepo(t, 401, `Basic realm="R"`)
	creds := []model.Credential{
		{RepositoryID: "corp", Host: "127.0.0.1", Username: "root", Password: "p", Client: model.ClientScalafmtDynamic, CoursierRedirects: true},
		{RepositoryID: "corp", RepositoryScope: "core", Host: "127.0.0.1", Username: "core", Password: "q", Client: model.ClientScalafmtDynamic, CoursierRedirects: true},
	}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.12.15", Build: &model.BuildConfig{Credentials: creds}})
	repo := model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientScalafmtDynamic}
	c.Versions(t.Context(), repo, "org.scalameta", "scalafmt-core_2.13")
	repo.Scope = "core"
	c.Versions(t.Context(), repo, "org.scalameta", "scalafmt-core_2.13")
	repo.Scope = "other"
	c.Versions(t.Context(), repo, "org.scalameta", "scalafmt-core_2.13")
	// A lookup may make more than one request: compare the runs.
	got := slices.CompactFunc(seen(), func(a, b []string) bool { return slices.Equal(a, b) })
	if want := [][]string{hexOf("root:p"), hexOf("core:q"), nil}; !reflect.DeepEqual(got, want) {
		t.Errorf("Authorization %q, want %q", got, want)
	}
}

// A project credential for sbt-scalafmt's resolver named central at
// another path of Maven Central's host goes to that resolver alone, not to
// the Central that scalafmt-dynamic's coursier asks by default, which has
// the same ID, host and scope (#43).
func TestScalafmtDynamicCredentialURL(t *testing.T) {
	srv, seen := ivyRepo(t, 401, `Basic realm="R"`)
	creds := []model.Credential{{RepositoryID: "central", RepositoryURL: srv.URL + "/custom/", Host: "127.0.0.1", Username: "u", Password: "p", Client: model.ClientScalafmtDynamic, CoursierRedirects: true}}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.12.15", Build: &model.BuildConfig{Credentials: creds}})
	c.Versions(t.Context(), model.Repository{ID: "central", URL: srv.URL + "/maven2/", Client: model.ClientScalafmtDynamic}, "org.scalameta", "scalafmt-core_2.13")
	for _, g := range seen() {
		if g != nil {
			t.Fatalf("the default Central got Authorization %q", seen())
		}
	}
	c.Versions(t.Context(), model.Repository{ID: "central", URL: srv.URL + "/custom", Client: model.ClientScalafmtDynamic}, "org.scalameta", "scalafmt-core_2.13")
	if got := seen(); got[len(got)-1] == nil {
		t.Errorf("the resolver got no Authorization: %q", got)
	}
}
