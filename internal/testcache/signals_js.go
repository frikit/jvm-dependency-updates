package testcache

import (
	"os"
	"syscall"
)

// childIgnores are the signals the child of RemoveAtExit ignores: js has no
// SIGHUP.
var childIgnores = []os.Signal{os.Interrupt, syscall.SIGTERM}
