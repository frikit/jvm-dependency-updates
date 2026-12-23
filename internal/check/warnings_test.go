package check

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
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

// A warning a POM read keeps reaches the report: rules_jvm_external's
// maven resolver from 7.1 takes the POM's 403 as "not found" (#181).
func TestPOMWarnings(t *testing.T) {
	for _, k := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".pom") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	build := &model.BuildConfig{RulesJVMExternal: "7.3"}
	p := &model.Project{Tool: "bazel", Build: build, Modules: []model.Module{{
		Name: "app", Dependencies: []model.Dependency{{Group: "g", Artifact: "a", Version: "1.0"}},
		Repositories: []model.Repository{{ID: "corp", URL: s.URL}},
	}}}
	client := metadata.NewClient(metadata.Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "bazel", BazelResolver: "maven", Build: build})
	r := Run(t.Context(), p, Options{MetadataClient: client})
	if len(r.Errors) > 0 || len(r.Results) != 1 || r.Results[0].Status != "outdated" {
		t.Fatalf("errors %q, results %+v", r.Errors, r.Results)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "repository corp answered HTTP 403") || !strings.Contains(w, "rules_jvm_external's maven resolver takes as not found") {
		t.Errorf("warnings %q", p.Warnings)
	}
}
