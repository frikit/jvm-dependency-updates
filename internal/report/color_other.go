//go:build !windows

package report

import "io"

// colorSupported reports whether ANSI colours can be written to w. Terminals
// outside Windows process them.
func colorSupported(io.Writer) bool { return true }
