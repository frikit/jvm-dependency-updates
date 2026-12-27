//go:build !unix && !windows

package extract

import "os/exec"

// killTree leaves cmd as it is: a cancelled context kills the launcher only.
func killTree(*exec.Cmd) processTree { return processTree{} }
