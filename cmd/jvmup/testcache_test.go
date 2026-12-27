package main

import (
	"os"
	"strings"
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
	// The signal tests start this binary as jvmup.
	if args, ok := os.LookupEnv("JVMUP_TEST_ARGS"); ok {
		os.Exit(run(strings.Split(args, "\n"), os.Stdout, os.Stderr))
	}
	metadata.BazelrcSystemFiles = func() []string { return nil }
	// No .mvn folder above a test's folder, and no MAVEN_BASEDIR (#179).
	mavenBase, err := testcache.MavenBase()
	if err != nil {
		panic(err)
	}
	removeRoot, err := testcache.TempRoot(".bazelversion", ".bazeliskrc")
	if err != nil {
		panic(err)
	}
	code := testcache.Run(m)
	removeRoot()
	mavenBase()
	os.Exit(code)
}
