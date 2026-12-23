//go:build !unix && !windows

package testcache

// Records are never claimed here (canClaim): no cleanup holds a claim, and a
// record may be held by anyone.

func claimHeld(string) bool { return false }

func recordHeld(string) bool { return true }
