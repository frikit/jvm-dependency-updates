package main

import (
	"os"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// The integration tests run real build tools against local test servers;
// their entries in the user's dependency caches are removed afterwards (#47).
func TestMain(m *testing.M) {
	done := testcache.Use()
	code := m.Run()
	done()
	os.Exit(code)
}
