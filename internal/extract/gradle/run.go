package gradle

import (
	"context"
	"os/exec"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// waitDelay bounds how long run waits for the output pipes to close after the
// build tool exits: a daemon it started may keep them open.
var waitDelay = 5 * time.Second

// run runs cmd, made with ctx (extract.Run).
func run(ctx context.Context, cmd *exec.Cmd) error { return extract.Run(ctx, cmd, waitDelay) }
