//go:build unix

package mill

import (
	"os/exec"
	"syscall"
)

// killTree starts cmd in a process group of its own and makes a cancelled
// context kill the whole group: Mill's launcher (the native one, or ./mill
// running it) starts the JVM that runs the build as its child, which a kill
// of the launcher alone leaves running.
//
// In a group of its own, Mill no longer gets the signals a terminal sends
// to jvmup's group (Ctrl-C, a hangup): jvmup turns them into the
// cancellation (cmd/jvmup).
func killTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		// The group's ID is the launcher's process ID.
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
