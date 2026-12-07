package sbt

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
)

// The project and the injected plugin file live under paths with spaces, so
// the quoted --addPluginSbtFile value must survive the sbt launcher (sbt.bat
// on Windows).
func TestIntegrationPathWithSpaces(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", "sbt1-basic"))
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != dir {
		t.Errorf("root %q, want %q", p.Root, dir)
	}
	for _, a := range []string{"cats-core_2.13", "sbt-scalafmt_2.12_1.0", "sbt"} {
		if find(p, a) == nil {
			t.Errorf("%s missing", a)
		}
	}
}
