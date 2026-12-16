package mill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// waitDelay bounds how long run waits for the output pipes to close after the
// build tool exits: a daemon it started may keep them open.
var waitDelay = 5 * time.Second

// run runs cmd with WaitDelay set. A build tool that exited successfully but
// left a child process holding its output open has succeeded.
func run(cmd *exec.Cmd) error {
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}

// launchFailed is what the Mill launcher prints when its daemon did not
// start in time, as on a busy CI machine. Nothing of the build ran.
const launchFailed = "server launch failed"

// runMill runs Mill with args in dir and returns its stdout and stderr. A
// run whose daemon failed to launch is run once more, so that a slow start
// does not turn into a partial export.
func runMill(ctx context.Context, dir, bin string, log io.Writer, args ...string) ([]byte, *tail, error) {
	return runMillEnv(ctx, dir, bin, log, nil, args...)
}

// runMillEnv is runMill with the environment env (nil: jvmup's own).
func runMillEnv(ctx context.Context, dir, bin string, log io.Writer, env []string, args ...string) ([]byte, *tail, error) {
	for attempt := 1; ; attempt++ {
		cmd := extract.Command(ctx, dir, bin, args...)
		cmd.Env = env
		var stdout bytes.Buffer
		stderr := &tail{}
		cmd.Stdout = &stdout
		var sinks io.Writer = stderr
		if log != nil {
			sinks = io.MultiWriter(log, stderr)
		}
		// The log and the tail of errors, redacted before the tail cuts
		// it (redact.Writer).
		output := redact.NewWriter(sinks)
		cmd.Stderr = output
		err := run(cmd)
		output.Close(err != nil)
		if err != nil && attempt == 1 && ctx.Err() == nil && strings.Contains(stderr.String(), launchFailed) {
			if log != nil {
				fmt.Fprintln(log, "jvmup: the Mill daemon did not start; trying again")
			}
			continue
		}
		return stdout.Bytes(), stderr, err
	}
}
