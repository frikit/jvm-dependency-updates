package check

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Versions with a revision stamp (the Google API client libraries) or a
// commit hash (Jenkins plugins) are compared. The lists in testdata are
// those of the public maven-metadata.xml files, shortened, in their order.
func TestStampedVersions(t *testing.T) {
	const drive, compute, workflow, okhttp = "google-api-services-drive", "google-api-services-compute", "workflow-api", "okhttp-api"
	for _, tc := range []struct {
		artifact, current   string
		pre                 bool
		patch, minor, major string
		latest              string
	}{
		{artifact: drive, current: "v3-rev20230822-2.0.0", patch: "v3-rev20261011-2.0.0", minor: "v3-rev20261211-2.9.4", latest: "v3-rev20261211-2.9.4"},
		{artifact: drive, current: "v3-rev20261206-2.9.3", patch: "v3-rev20261211-2.9.4", latest: "v3-rev20261211-2.9.4"},
		{artifact: drive, current: "v3-rev99-1.22.0", minor: "v3-rev99-1.23.0", major: "v3-rev20261211-2.9.4", latest: "v3-rev20261211-2.9.4"},
		{artifact: drive, current: "v3-rev20261211-2.9.4"},
		// Another API is not an update, not even when this one has none.
		{artifact: drive, current: "v2-rev20230822-2.0.0", patch: "v2-rev20260916-2.0.0", minor: "v2-rev20261211-2.9.4", latest: "v2-rev20261211-2.9.4"},
		{artifact: drive, current: "v2-rev20261211-2.9.4"},
		{artifact: drive, current: "v1-rev174-1.22.0"},
		// A later revision with an older client is none either.
		{artifact: compute, current: "beta-rev20261007-2.9.2", patch: "beta-rev20261106-2.9.4", latest: "beta-rev20261106-2.9.4"},
		{artifact: drive, current: "v1-rev172-1.22.0", patch: "v1-rev174-1.22.0", latest: "v1-rev174-1.22.0"},
		{artifact: drive, current: "v1-rev173-1.21.0", patch: "v1-rev174-1.21.0", minor: "v1-rev174-1.22.0", latest: "v1-rev174-1.22.0"},
		// Pre-releases are those of the client, not of the API.
		{artifact: compute, current: "beta-rev97-1.21.0", patch: "beta-rev99-1.21.0", minor: "beta-rev99-1.22.0", major: "beta-rev20261106-2.9.4", latest: "beta-rev20261106-2.9.4"},
		{artifact: compute, current: "preview-rev20261028-2.9.2", patch: "preview-rev20261106-2.9.4", latest: "preview-rev20261106-2.9.4"},
		{artifact: compute, current: "v1beta16-rev15-1.17.0-rc", patch: "v1beta16-rev16-1.17.0-rc", latest: "v1beta16-rev16-1.17.0-rc"},
		{artifact: drive, current: "v1-rev114-1.18.0-rc", patch: "v1-rev174-1.18.0-rc", minor: "v1-rev174-1.22.0", latest: "v1-rev174-1.22.0"},
		{artifact: workflow, current: "1182.v41475e53ea_43", major: "1429.v7a_1b_efb_a_f7c5", latest: "1429.v7a_1b_efb_a_f7c5"},
		{artifact: workflow, current: "1322.v857eeeea_9902", major: "1429.v7a_1b_efb_a_f7c5", latest: "1429.v7a_1b_efb_a_f7c5"},
		{artifact: workflow, current: "1429.v7a_1b_efb_a_f7c5"},
		{artifact: okhttp, current: "4.11.0-153.v66a_9580f1a_a_0", patch: "4.11.0-189.v976fa_d3379d6", minor: "4.12.0-195.vc02552c04ffd", major: "5.5.0-242.v1482d48d3ea_3", latest: "5.5.0-242.v1482d48d3ea_3"},
		{artifact: okhttp, current: "3.14.9", patch: "3.14.9-20211029", major: "5.5.0-242.v1482d48d3ea_3", latest: "5.5.0-242.v1482d48d3ea_3"},
		{artifact: okhttp, current: "4.9.3-105.vb96869f8ac3a", pre: true, patch: "4.9.3-108.v0feda04578cf", minor: "4.12.0-195.vc02552c04ffd", major: "5.5.0-242.v1482d48d3ea_3", latest: "5.5.0-242.v1482d48d3ea_3"},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", tc.artifact+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		listed := strings.Fields(string(data))
		reversed := slices.Clone(listed)
		slices.Reverse(reversed)
		for _, vs := range [][]string{listed, reversed} {
			p := project(model.Dependency{Group: "g", Artifact: tc.artifact, Version: tc.current})
			got := Run(t.Context(), p, Options{AllowPreRelease: tc.pre, MetadataClient: source(func(context.Context, model.Repository, string, string) ([]string, error) {
				return vs, nil
			})}).Results[0]
			status := "outdated"
			if tc.latest == "" {
				status = "current"
			}
			if got.Status != status || got.Patch != tc.patch || got.Minor != tc.minor || got.Major != tc.major || got.Latest != tc.latest {
				t.Errorf("%s %s: %+v", tc.artifact, tc.current, got)
			}
		}
	}
}
