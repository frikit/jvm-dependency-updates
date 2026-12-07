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
	for fixture, want := range map[string][]string{
		"sbt1-basic": {"cats-core_2.13", "sbt-scalafmt_2.12_1.0", "sbt"},
		"sbt2-basic": {"cats-effect_3", "sbt-scalafmt_sbt2_3", "sbt"},
	} {
		t.Run(fixture, func(t *testing.T) {
			dir := extracttest.CopyWithSpaces(t, filepath.Join("..", "..", "..", "testdata", fixture))
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: os.Stderr})
			if err != nil {
				t.Fatal(err)
			}
			if p.Root != dir {
				t.Errorf("root %q, want %q", p.Root, dir)
			}
			for _, a := range want {
				if find(p, a) == nil {
					t.Errorf("%s missing", a)
				}
			}
			assertNoMetaTarget(t, dir)
		})
	}
}

// assertNoMetaTarget checks that the export left no meta-build output in the
// project (see metaTargetDir).
func assertNoMetaTarget(t *testing.T, dir string) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(dir, "project", "target", "jvmup-meta-*")); len(left) > 0 {
		t.Errorf("left in the project: %v", left)
	}
}
