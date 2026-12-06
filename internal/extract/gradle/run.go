package gradle

import (
	"errors"
	"os/exec"
	"time"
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
