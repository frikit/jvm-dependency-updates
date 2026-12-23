//go:build !js

package testcache

import (
	"os"
	"syscall"
)

// childIgnores are the signals the child of RemoveAtExit ignores: those that
// end a whole process group from a terminal.
var childIgnores = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
