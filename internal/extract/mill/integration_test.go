package mill

import (
	"context"
	"os"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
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

func TestIntegrationJavaOnly(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	p, err := Extractor{}.Extract(context.Background(), "../../../testdata/mill-java", extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	app := p.Modules[0]
	scopes := map[string]string{}
	for _, d := range app.Dependencies {
		scopes[d.Artifact] = d.Scope
	}
	for artifact, scope := range map[string]string{"slf4j-api": "compile", "lombok": "provided", "logback-classic": "runtime", "jackson-bom": "import"} {
		if scopes[artifact] != scope {
			t.Errorf("%s: scope %q, want %q", artifact, scopes[artifact], scope)
		}
	}
	if len(app.Repositories) != 2 || len(p.Warnings) != 0 {
		t.Errorf("repositories %v, warnings %v", app.Repositories, p.Warnings)
	}
}
