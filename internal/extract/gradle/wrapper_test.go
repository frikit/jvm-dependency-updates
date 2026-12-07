package gradle

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWrapperModule(t *testing.T) {
	root := t.TempDir()
	if m, err := wrapperModule(root); m != nil || err != nil {
		t.Fatalf("no wrapper: %+v, %v", m, err)
	}
	dir := filepath.Join(root, "gradle", "wrapper")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "gradle-wrapper.properties")
	for _, tc := range []struct {
		name, content, version string
		line                   int
	}{
		{"bin", "distributionBase=GRADLE_USER_HOME\ndistributionUrl=https\\://services.gradle.org/distributions/gradle-8.5-bin.zip\n", "8.5", 2},
		{"all and patch", "distributionUrl=https\\://services.gradle.org/distributions/gradle-9.1.0-all.zip\nnetworkTimeout=10000\n", "9.1.0", 1},
		{"release candidate on a mirror", "distributionUrl=https://mirror.example.invalid/gradle/gradle-9.2.0-rc-1-bin.zip?x=1\n", "9.2.0-rc-1", 1},
		{"custom distribution", "distributionUrl=https://example.invalid/company-gradle-8.5.zip\n", "", 1},
		{"no distribution", "distributionBase=GRADLE_USER_HOME\n", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			m, err := wrapperModule(root)
			if err != nil {
				t.Fatal(err)
			}
			if m == nil || m.Name != wrapperModuleName || len(m.Dependencies) != 1 || len(m.Repositories) != 1 || m.Repositories[0] != wrapperRepository {
				t.Fatalf("module: %+v", m)
			}
			d := m.Dependencies[0]
			if d.Group != "org.gradle" || d.Artifact != "gradle-tooling-api" || d.Name != "gradle" || d.Kind != "build" ||
				d.Version != tc.version || (d.UncheckedReason == "") != (tc.version != "") || d.Source.File != file || d.Source.Line != tc.line {
				t.Fatalf("dependency: %+v", d)
			}
		})
	}
}
