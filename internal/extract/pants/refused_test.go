package pants

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A repository URL whose host net/url reads from a password with an
// unencoded / is refused with a warning that quotes it without the
// password; an @ in the path of a dotted host keeps that host.
func TestRefusedRepository(t *testing.T) {
	p := func() *model.Project {
		p := extractDir(t, map[string]string{
			"pants.toml": "[GLOBAL]\npants_version = \"2.20.0\"\n[coursier]\nrepos = [\"https://u:12/Zq9@nexus.example.com/m2\", \"https://a.example.com/m2@v2\"]\n",
			"BUILD":      "jvm_artifact(name = \"a\", group = \"a\", artifact = \"b\", version = \"1\")\n",
		})
		return p
	}()
	out, _ := json.Marshal(p)
	if strings.Contains(string(out), "Zq9") || strings.Contains(string(out), `"url":"https://nexus`) {
		t.Errorf("model: %s", out)
	}
	if !strings.Contains(string(out), `"url":"https://a.example.com/m2@v2"`) {
		t.Errorf("no repository with an @ in its path: %s", out)
	}
	n := 0
	for _, w := range p.Warnings {
		if strings.Contains(w, "https://nexus.example.com/m2 is not searched") {
			n++
		}
	}
	if n == 0 {
		t.Errorf("warnings %q", p.Warnings)
	}
}
