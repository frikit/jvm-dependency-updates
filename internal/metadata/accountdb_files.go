//go:build !((cgo && !osusergo && unix && !android) || (!osusergo && darwin) || windows)

package metadata

// accountDatabase is false when os/user reads /etc/passwd only, as in a
// Linux build without cgo.
const accountDatabase = false
