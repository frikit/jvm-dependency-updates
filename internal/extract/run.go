package extract

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

// Run runs cmd, the command of a build tool made with ctx (Command). Once
// it has exited, Run waits for waitDelay at most for its output pipes to
// close: a child of it may keep them open, such as a daemon it started. A
// build tool that exited successfully but left such a child has succeeded,
// unless ctx was cancelled meanwhile.
//
// When ctx is cancelled, every process the command started is stopped, not
// only the launcher (killTree): the JVM that a launcher starts would
// otherwise run on. That holds too once the launcher has exited while a
// child still holds its output, a time in which exec no longer watches ctx
// (on Windows only when the launcher could be put in a Job Object, see
// killTree). Nothing is stopped without a cancel.
func Run(ctx context.Context, cmd *exec.Cmd, waitDelay time.Duration) error {
	cmd.WaitDelay = waitDelay
	return runTree(ctx, cmd, killTree(cmd))
}

// runTree is Run with the tree killTree made for cmd.
func runTree(ctx context.Context, cmd *exec.Cmd, tree processTree) error {
	if tree.release != nil {
		defer tree.release()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if tree.started != nil {
		if err := tree.started(); err != nil {
			cmd.Process.Kill()
			cmd.Wait()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
	if stopTree := tree.stop; stopTree != nil {
		stopped := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(stopped)
			stopTree()
		})
		defer func() {
			if !stop() {
				<-stopped
			} else if ctx.Err() != nil {
				// Cancelled, but the stop came first.
				stopTree()
			}
		}()
	}
	err := cmd.Wait()
	if ctx.Err() != nil && (err == nil || errors.Is(err, exec.ErrWaitDelay)) {
		return ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}

// processTree is how Run stops every process of a command (killTree). A
// nil field does nothing.
type processTree struct {
	// started runs once the command has started, before anything else. An
	// error means that the command cannot run: Run kills it.
	started func() error
	// stop stops every process of the command, also once the launcher has
	// exited.
	stop func()
	// release frees what killTree took, once the command has ended.
	release func()
}
