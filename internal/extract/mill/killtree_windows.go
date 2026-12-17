package mill

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// killTree makes a cancelled context end cmd's whole process tree:
// mill.bat runs through cmd.exe, which starts Mill's launcher, which starts
// the JVM that runs the build; a kill of cmd.exe alone leaves them running.
// taskkill /T follows the tree from the process jvmup started while it
// still runs. The command line extract.Command set (SysProcAttr) is kept.
//
// It returns nil: once the launcher has exited, taskkill no longer finds
// its tree, and its process ID may belong to another process by then.
func killTree(cmd *exec.Cmd) (stopTree func()) {
	cmd.Cancel = func() error {
		taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
		if os.Getenv("SystemRoot") == "" {
			taskkill = "taskkill.exe"
		}
		// Go waits for the launcher (WaitDelay) only once Cancel returns.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		kill := exec.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		if err := kill.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return nil
}
