package mill

import (
	"context"
	"os"
	"testing"

	"github.com/frikit/jvmup/internal/extract"
)

func TestIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	p, err := Extractor{}.Extract(context.Background(), "../../../testdata/mill-basic", extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			got[d.Group+":"+d.Artifact] = d.Kind
		}
	}
	for coord, kind := range map[string]string{
		"org.typelevel:cats-core_2.13":      "library",
		"org.scalameta:munit_2.13":          "library",
		"com.fasterxml.jackson:jackson-bom": "bom",
		"com.goyeau:mill-scalafix_mill1_3":  "plugin",
		"com.lihaoyi:mill-dist":             "build",
	} {
		if got[coord] != kind {
			t.Errorf("%s: got kind %q, want %q", coord, got[coord], kind)
		}
	}
}
