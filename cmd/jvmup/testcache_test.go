package main

import (
	"os"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// The integration tests run real build tools against local test servers;
// their entries in the user's dependency caches are removed afterwards (#47).
// The machine's system bazelrc stays out of the Bazel tests, which run no
// Bazel (#94), and so do a .bazelversion or .bazeliskrc above the
// temporary folder, which would end Bazelisk's search there (#106).
func TestMain(m *testing.M) {
	metadata.BazelrcSystemFiles = func() []string { return nil }
	removeRoot, err := testcache.TempRoot(".bazelversion", ".bazeliskrc")
	if err != nil {
		panic(err)
	}
	code := testcache.Run(m)
	removeRoot()
	os.Exit(code)
}
