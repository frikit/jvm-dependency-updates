//go:build !unix && !windows

package testcache

// lockBase does nothing where records are never claimed, so never swept.
func lockBase(string) (unlock func(), ok bool) { return func() {}, true }
