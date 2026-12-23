//go:build !unix && !windows

package testcache

// lockFileNow takes nothing where records are never claimed, so never swept.
func lockFileNow(string) (unlock func(), ok bool, err error) { return func() {}, true, nil }
