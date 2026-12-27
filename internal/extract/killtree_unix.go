//go:build unix

package extract

import (
	"os/exec"
	"syscall"
)

// killTree starts cmd in a session, and so a process group, of its own and
// makes a cancelled context kill the whole group: a launcher (Mill's, or a wrapper script that
// does not replace itself with the JVM) starts the JVM that runs the build
// as its child, which a kill of the launcher alone leaves running. It
// returns that kill as stop for Run, which also needs it once the launcher
// has exited. A Gradle daemon has a session of its own, which this leaves,
// also when cmd started it: Gradle cancels the build in it when its client
// is gone.
//
// So the tool no longer gets the signals a terminal sends to jvmup's group
// (Ctrl-C, a hangup): jvmup turns them into the cancellation (cmd/jvmup).
// A session has no terminal: what asks on /dev/tty (git or ssh for a
// password) fails at once. In a mere group of its own (Setpgid) the
// terminal would stop it, and jvmup would wait for ever (seen with a build
// of sbt 1.13.2, macOS).
func killTree(cmd *exec.Cmd) processTree {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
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
