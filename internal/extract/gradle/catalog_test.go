package gradle

import (
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestCatalogLocations(t *testing.T) {
	const catalog = `[libraries]
short = 'org.example:short:1'
ref = { name = "by-name", version.ref = "shared", group = 'org.example' }
inline = { version = "3", module = "org.example:inline" } # version.ref = "shared"
[libraries.table]
module = "org.example:table"
version = { strictly = "[1,2)", prefer = "1.5" }
[plugins]
short = "com.example.plugin:2"
reference = { id = 'com.example.ref', version = { ref = "shared" } }
[versions]
shared = "4"
`
	lines := catalogLines(catalog)
	for _, tc := range []struct {
		group, artifact, version string
		plugin                   bool
		line                     int
	}{
		{"org.example", "short", "1", false, 2},
		{"org.example", "by-name", "4", false, 12},
		{"org.example", "inline", "3", false, 4},
		{"org.example", "table", "[1,2)", false, 7},
		{"com.example.plugin", "com.example.plugin.gradle.plugin", "2", true, 9},
		{"com.example.ref", "com.example.ref.gradle.plugin", "4", true, 12},
		{"com.example.ref", "com.example.ref.gradle.plugin", "4", false, 0},
		{"org.example", "by-name", "3", false, 0},
	} {
		d := model.Dependency{Group: tc.group, Artifact: tc.artifact, Version: tc.version}
		if tc.plugin {
			d.Kind = model.KindPlugin
		}
		if got := lines[catalogKey(d)]; got != tc.line {
			t.Errorf("%+v: line %d, want %d", d, got, tc.line)
		}
	}
}
