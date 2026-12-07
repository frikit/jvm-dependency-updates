//go:build !windows

package extract

import "os/exec"

// wrapBatch does nothing outside Windows: no batch file is run there.
func wrapBatch(*exec.Cmd, []string) {}
