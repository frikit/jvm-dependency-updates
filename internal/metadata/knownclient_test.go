package metadata

import (
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A repository whose client jvmup does not know, from a model a later
// jvmup wrote, or scalafmt-dynamic for a tool other than sbt, is read with
// the tool's usual client: for a tool that resolves with coursier,
// coursier's hops, which send no Location userinfo, not even after a 401,
// and follow no redirect to a Location written HTTP:// (#151).
func TestUnknownClientIsTheUsualOne(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	for _, tc := range []struct{ tool, version, client string }{
		{"scala-cli", "1.20.0", "future"},
		{"mill", "1.4.1", "future"},
		{"sbt", "1.13.2", "future"},
		{"mill", "1.4.1", model.ClientScalafmtDynamic},
		{"scala-cli", "1.20.0", model.ClientScalafmtDynamic},
	} {
		t.Run(tc.tool+"/"+tc.client, func(t *testing.T) {
			srv, sent := locationServer(t)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/chal/", Client: tc.client}, "g", "a")
			got := sent()
			if len(got) == 0 || err == nil || !strings.Contains(err.Error(), "HTTP 401") {
				t.Errorf("sent %q, error %v; want the 401", got, err)
			}
			for _, a := range got {
				if a != "" {
					t.Errorf("sent %q", a)
				}
			}
			_, err = c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/upper/", Client: tc.client}, "g", "a")
			if want := "redirect not followed: coursier follows none to a Location whose scheme is not written in lower case (HTTP://)"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error %v, want %q", err, want)
			}
		})
	}
}

func TestKnownClient(t *testing.T) {
	for _, tc := range []struct{ tool, client, want string }{
		{"sbt", "future", ""},
		{"sbt", model.ClientScalafmtDynamic, model.ClientScalafmtDynamic},
		{"mill", model.ClientScalafmtDynamic, ""},
		{"ant", model.ClientIvy, model.ClientIvy},
		{"scripts", model.ClientIvyHTTPClient, model.ClientIvyHTTPClient},
		{"maven", "", ""},
	} {
		c := NewClient(Options{Tool: tc.tool})
		if got := c.knownClient(model.Repository{Client: tc.client}).Client; got != tc.want {
			t.Errorf("%s %q: %q, want %q", tc.tool, tc.client, got, tc.want)
		}
	}
}
