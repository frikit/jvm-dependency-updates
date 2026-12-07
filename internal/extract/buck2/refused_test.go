package buck2

import (
	"encoding/json"
	"strings"
	"testing"
)

// A repository URL whose host net/url reads from a password with an
// unencoded / is refused with a warning that quotes it without the
// password; an @ in the path of a dotted host keeps that host.
func TestRefusedRepository(t *testing.T) {
	p := extractDir(t, map[string]string{".buckconfig": "", "BUCK": `remote_file(name = "a", url = "mvn:https://u:12/Zq9@nexus.example.com/m2:g:a:jar:1", sha1 = "x")
remote_file(name = "b", url = "mvn:https://a.example.com/m2@v2:g:b:jar:1", sha1 = "x")`})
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
