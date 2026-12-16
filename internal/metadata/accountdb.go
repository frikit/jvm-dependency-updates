//go:build (cgo && !osusergo && unix && !android) || (!osusergo && darwin) || windows

package metadata

// accountDatabase is true when os/user asks the system's user database:
// NSS through cgo on Linux, the system's own on macOS and Windows.
const accountDatabase = true
