package sbt

import (
	"context"
	"os"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func find(p *model.Project, artifact string) *model.Dependency {
	for _, m := range p.Modules {
		for i := range m.Dependencies {
			if m.Dependencies[i].Artifact == artifact {
				return &m.Dependencies[i]
			}
		}
	}
	return nil
}

func TestIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	cases := map[string][]string{
		"../../../testdata/sbt1-basic": {"cats-core_2.13", "munit_2.13", "guava", "slf4j-api", "sbt-scalafmt_2.12_1.0", "sbt"},
		"../../../testdata/sbt2-basic": {"cats-effect_3", "core_3", "munit_3", "sbt-scalafmt_sbt2_3", "sbt"},
	}
	for dir, want := range cases {
		t.Run(dir, func(t *testing.T) {
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range want {
				if find(p, a) == nil {
					t.Errorf("%s missing", a)
				}
			}
		})
	}
}
