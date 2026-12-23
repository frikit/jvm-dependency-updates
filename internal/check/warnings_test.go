package check

import (
	"context"
	"reflect"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

type warningSource struct{ source }

func (warningSource) Warnings() []string { return []string{"coursier mirror x not used"} }

// A client's configuration warnings go into the report's warnings.
func TestClientWarnings(t *testing.T) {
	src := warningSource{source(func(context.Context, model.Repository, string, string) ([]string, error) {
		return []string{"1"}, nil
	})}
	p := project(library("a", "1"))
	Run(t.Context(), p, Options{MetadataClient: src})
	if want := []string{"coursier mirror x not used"}; !reflect.DeepEqual(p.Warnings, want) {
		t.Errorf("warnings %v", p.Warnings)
	}
	// One the export gave already is not repeated.
	p = project(library("a", "1"))
	p.Warnings = []string{"coursier mirror x not used"}
	Run(t.Context(), p, Options{MetadataClient: src})
	if want := []string{"coursier mirror x not used"}; !reflect.DeepEqual(p.Warnings, want) {
		t.Errorf("warnings %v", p.Warnings)
	}
}
