package check

import (
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Only OSSRH's Nexus addresses (/service/local/) are retired; its content
// addresses still redirect to Maven Central or answer 404.
func TestRetired(t *testing.T) {
	for url, want := range map[string]bool{
		"https://oss.sonatype.org/service/local/repositories/releases/content/":     true,
		"https://s01.oss.sonatype.org/service/local/repositories/snapshots/content": true,
		"https://OSS.SONATYPE.ORG:443/service/local/staging/deploy/maven2/":         true,
		"https://oss.sonatype.org/content/repositories/releases/":                   false,
		"https://s01.oss.sonatype.org/content/repositories/snapshots/":              false,
		"https://central.sonatype.com/repository/maven-snapshots/":                  false,
		"https://example.org/service/local/repositories/releases/content/":          false,
		"::not a url": false,
	} {
		if got := retired(model.Repository{URL: url}) != ""; got != want {
			t.Errorf("%s: retired %v, want %v", url, got, want)
		}
	}
	repos := []model.Repository{{ID: "a", URL: "https://a.example/"}, {ID: "b", URL: "https://a.example/"}}
	if got := liveRepositories(repos, map[string]string{}); &got[0] != &repos[0] {
		t.Error("a list without retired repositories is copied")
	}
}
