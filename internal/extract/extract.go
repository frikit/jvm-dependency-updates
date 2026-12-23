// Package extract defines the interface every build-tool exporter implements.
package extract

import (
	"context"
	"io"
	"slices"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Options are passed to every exporter.
type Options struct {
	// Log receives the build tool's own output (stdout+stderr). Never parse
	// JSON from it: exporters write their model to a temp file instead.
	Log io.Writer
	// Command overrides the build tool executable (e.g. "./gradlew"). Empty
	// means: prefer the project wrapper, then the tool on PATH.
	Command string
	// SkipBuildConfig leaves out model.Project.Build: what the build tool
	// resolved only for jvmup's own lookups (credentials, settings). jvmup
	// export sets it, since it looks nothing up; it saves a second build
	// tool start where one is needed.
	SkipBuildConfig bool
	// Warned is called with each warning of the model that the exporter
	// already wrote to Log, so that it is not printed twice.
	Warned func(warning string)
}

// AddCredentials appends credentials the build declares to p.Build, in
// order and without repeating an identical entry: the same repository is
// often declared by several modules. Entries without a username or a
// header are dropped, since jvmup never sends them.
func AddCredentials(p *model.Project, creds ...model.Credential) {
	for _, c := range creds {
		if c.Empty() {
			continue
		}
		if p.Build == nil {
			p.Build = &model.BuildConfig{}
		}
		if !slices.ContainsFunc(p.Build.Credentials, c.Equal) {
			p.Build.Credentials = append(p.Build.Credentials, c)
		}
	}
}

// PartialError is returned by an exporter whose build tool failed but that
// still read part of the build another way. Project holds what it read, with
// a warning that says what is missing; Err is the build tool's failure. A
// check reports the project and the error, and fails as for Err.
type PartialError struct {
	Project *model.Project
	Err     error
}

func (e *PartialError) Error() string { return e.Err.Error() }

func (e *PartialError) Unwrap() error { return e.Err }

// Extractor exports a build's declared dependencies as a model.Project.
type Extractor interface {
	// Name is the tool name: sbt, mill, maven, gradle.
	Name() string
	// Detect reports whether dir is the root of a build this exporter handles.
	Detect(dir string) bool
	// Extract runs the build tool (or parses files) and returns the model.
	// Implementations must set SchemaVersion, Tool and Root.
	Extract(ctx context.Context, dir string, opts Options) (*model.Project, error)
}
