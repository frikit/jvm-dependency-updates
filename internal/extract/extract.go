// Package extract defines the interface every build-tool exporter implements.
package extract

import (
	"context"
	"io"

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
}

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
