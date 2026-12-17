package mill

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// killTree makes a cancelled context end cmd's whole process tree:
// mill.bat runs through cmd.exe, which starts Mill's launcher, which starts
// the JVM that runs the build; a kill of cmd.exe alone leaves them running.
// taskkill /T follows the tree from the process jvmup started while it
// still runs. The command line extract.Command set (SysProcAttr) is kept.
func killTree(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
		if os.Getenv("SystemRoot") == "" {
			taskkill = "taskkill.exe"
		}
		kill := exec.Command(taskkill, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		if err := kill.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
