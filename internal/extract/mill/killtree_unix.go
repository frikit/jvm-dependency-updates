//go:build unix

package mill

import (
	"os/exec"
	"syscall"
)

// killTree starts cmd in a process group of its own and makes a cancelled
// context kill the whole group: Mill's launcher (the native one, or ./mill
// running it) starts the JVM that runs the build as its child, which a kill
// of the launcher alone leaves running. It returns that kill as stop for
// run, which also needs it once the launcher has exited.
//
// In a group of its own, Mill no longer gets the signals a terminal sends
// to jvmup's group (Ctrl-C, a hangup): jvmup turns them into the
// cancellation (cmd/jvmup).
func killTree(cmd *exec.Cmd) processTree {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	// The group's ID is the launcher's process ID; it is not reused while a
	// process of the group runs.
	kill := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel = func() error {
		if err := kill(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return processTree{stop: func() { kill() }}
}
