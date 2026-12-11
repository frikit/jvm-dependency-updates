package metadata

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Credentials the build tool resolved win over the files jvmup reads, by
// repository ID for a declared repository and else by host; JVMUP_REPO_*
// still wins over them.
func TestBuildCredentials(t *testing.T) {
	s := settings{
		Servers: []server{{ID: "corp", Username: "file-user", Password: "file-pass"}},
		build: []model.Credential{
			{RepositoryID: "corp", Username: "build-user", Password: "build-pass", Source: "Gradle's credentials for repository corp"},
			{RepositoryID: "empty", Username: "", Password: "x"},
			{RepositoryID: "pinned", Host: "pinned.example", Username: "pinned-user", Password: "p"},
			{Host: "Repo.Example:8443", Username: "host-user", Password: "host-pass", Source: "sbt credentials for repo.example"},
			{Host: "other.example", Username: "other-user", Password: "other-pass"},
		},
	}
	u := func(raw string) *url.URL {
		v, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		id       string
		url      string
		declared bool
		user     string
		source   string
	}{
		{"corp", "https://corp.example/m2/", true, "build-user", "Gradle's credentials for repository corp"},
		// A mirror stands in for corp: its ID is not the repository's.
		{"corp", "https://corp.example/m2/", false, "file-user", "settings.xml server corp"},
		{"empty", "https://none.example/", true, "", ""},
		{"pinned", "https://pinned.example/m2/", true, "pinned-user", ""},
		// Same ID on another host: not sent.
		{"pinned", "https://elsewhere.example/m2/", true, "", ""},
		{"any", "https://repo.example:8443/maven/", true, "host-user", "sbt credentials for repo.example"},
		{"any", "https://OTHER.example/maven/", true, "other-user", ""},
		{"any", "https://repo.example/maven/", true, "", ""},
	} {
		t.Run(fmt.Sprintf("%s %s %v", tc.id, tc.url, tc.declared), func(t *testing.T) {
			c, _ := s.credentials(tc.id, u(tc.url), tc.declared)
			if c.Username != tc.user || c.source != tc.source {
				t.Errorf("got %q from %q, want %q from %q", c.Username, c.source, tc.user, tc.source)
			}
		})
	}
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "env-user")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "env-pass")
	if c, _ := s.credentials("corp", u("https://corp.example/m2/"), true); c.Username != "env-user" || c.Password != "env-pass" {
		t.Errorf("JVMUP_REPO_CORP_*: got %q", c.Username)
	}
}

// Build credentials never show their secrets when printed.
func TestBuildConfigHidesSecrets(t *testing.T) {
	b := &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "u-secret", Password: "p-secret"}}, MavenSettings: []byte("<password>p-secret</password>")}
	for _, out := range []string{fmt.Sprint(b), fmt.Sprintf("%v %+v %#v", b, b, b), fmt.Sprintf("%v %+v %#v", b.Credentials, b.Credentials[0], b.Credentials[0])} {
		if strings.Contains(out, "secret") {
			t.Errorf("printed a secret: %s", out)
		}
	}
	p := model.Project{Build: b}
	if out := fmt.Sprintf("%+v", p); strings.Contains(out, "secret") {
		t.Errorf("project printed a secret: %s", out)
	}
}
