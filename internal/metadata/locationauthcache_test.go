package metadata

import (
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The repository's own credentials, once accepted at a host, fill Maven's
// AuthCache as a Location's userinfo does: a later Location's userinfo for
// that host goes with the first request, for the whole build in 3.9 and
// for that repository in 3.10, and on a redirect to the same host takes
// the place of the repository's own credentials, which went at once from
// the cache. In the lookup that filled it they answered a 401 and stay on
// a redirect to the same host. Maven 3.8 keeps nothing (observed with
// Maven 3.8.8, 3.9.11 and 3.10.3 against a logging server) (#176).
func TestLocationUserinfoAfterOwnAccepted(t *testing.T) {
	clearProxyEnv(t)
	h := newLocationHosts(t)
	own, tok := basicBytes("own:ownsecret"), basicBytes("tok:pw")
	for _, tc := range []struct {
		version string
		want    []string
	}{
		{"3.10.3", []string{
			"a /r1/sh/a/maven-metadata.xml " + own, "a /auth/sh/a/maven-metadata.xml " + own,
			"a /r1/sh/b/maven-metadata.xml " + own, "a /auth/sh/b/maven-metadata.xml " + tok,
			"b /rb/x/a/maven-metadata.xml " + own,
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
		}},
		{"3.9.11", []string{
			"a /r1/sh/a/maven-metadata.xml " + own, "a /auth/sh/a/maven-metadata.xml " + own,
			"a /r1/sh/b/maven-metadata.xml " + own, "a /auth/sh/b/maven-metadata.xml " + tok,
			"b /rb/x/a/maven-metadata.xml " + own,
			"b /auth/p/a/maven-metadata.xml " + tok,
		}},
		{"3.8.8", []string{
			"a /r1/sh/a/maven-metadata.xml " + own, "a /auth/sh/a/maven-metadata.xml " + own,
			"a /r1/sh/b/maven-metadata.xml " + own, "a /auth/sh/b/maven-metadata.xml " + own,
			"b /rb/x/a/maven-metadata.xml " + own,
			"b /auth/p/a/maven-metadata.xml", "b /auth/p/a/maven-metadata.xml " + tok,
		}},
	} {
		t.Run(tc.version, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			for _, id := range []string{"R1", "RB"} {
				t.Setenv("JVMUP_REPO_"+id+"_USERNAME", "own")
				t.Setenv("JVMUP_REPO_"+id+"_PASSWORD", "ownsecret")
			}
			unsetRepoEnv(t, "r2")
			h.seen("")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version})
			for _, l := range []struct {
				repo            model.Repository
				group, artifact string
			}{
				{model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}, "sh", "a"},
				{model.Repository{ID: "r1", URL: h.a.URL + "/r1/"}, "sh", "b"},
				{model.Repository{ID: "rb", URL: h.b.URL + "/rb/"}, "x", "a"},
				{model.Repository{ID: "r2", URL: h.a.URL + "/r2/"}, "p", "a"},
			} {
				if _, err := c.Versions(t.Context(), l.repo, l.group, l.artifact); err != nil && !strings.Contains(err.Error(), "HTTP 401") {
					t.Errorf("%v: %v", l, err)
				}
			}
			var got []string
			for _, r := range h.seen("") {
				if !strings.HasPrefix(r, "a /r2/") {
					got = append(got, r)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("requests\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}
