package extract

import (
	"os/exec"
	"syscall"
)

// wrapBatch makes cmd run its batch file through cmd.exe /d /s /c with a
// command line built by batchCommandLine.
func wrapBatch(cmd *exec.Cmd, args []string) {
	line, err := batchCommandLine(cmd.Path, args)
	if err != nil {
		cmd.Err = err
		return
	}
	cmd.Path = comSpec()
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + line + `"`}
}
