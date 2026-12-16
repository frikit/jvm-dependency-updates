package mill

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The scalafmt version goes to the mill module, with Mill's default
// repositories (Maven Central here). The fixture is copied,
// so testdata keeps no .scalafmt.conf.
func TestIntegrationScalafmt(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := t.TempDir()
	realMill(t, dir)
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "mill-basic", "build.mill"))
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"build.mill": string(data), ".scalafmt.conf": "version = \"3.8.3\"\n"})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			if d.Artifact == "scalafmt-core_2.13" {
				if m.Name != toolModule || len(m.Repositories) != 1 || m.Repositories[0] != model.MavenCentral || d.Version != "3.8.3" || d.Kind != "build" || d.Source.Line != 1 {
					t.Fatalf("scalafmt in %s: %+v", m.Name, d)
				}
				return
			}
		}
	}
	t.Fatalf("no scalafmt row: %+v", p.Modules)
}
