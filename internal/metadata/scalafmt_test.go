package metadata

import (
	"encoding/hex"
	"reflect"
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
