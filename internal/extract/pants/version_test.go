package pants

import (
	"context"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// The Pants version is the one the pants launcher runs: PANTS_VERSION when
// set and not empty, else [GLOBAL].pants_version of pants.toml only
// (scie-pants src/main.rs and src/config.rs), so that the lookups retry as
// its coursier does (#44).
func TestPantsVersion(t *testing.T) {
	for _, tc := range []struct{ name, toml, rc, env, want string }{
		{"pants.toml", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", "", "2.30.1"},
		{"PANTS_VERSION wins", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", "2.31.0", "2.31.0"},
		{"an empty PANTS_VERSION is not set", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", " ", "2.30.1"},
		{"not from an rc file", "[GLOBAL]\npants_version = \"2.30.1\"\n", "[GLOBAL]\npants_version = \"2.29.0\"\n", "", "2.30.1"},
		{"none", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PANTS_VERSION", tc.env)
			t.Setenv("HOME", t.TempDir())
			dir := t.TempDir()
			files := map[string]string{"pants.toml": tc.toml, "BUILD": "jvm_artifact(name='x', group='com.example', artifact='lib', version='1.0')\n"}
			if tc.rc != "" {
				files[".pants.rc"] = tc.rc
			}
			write(t, dir, files)
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if p.ToolVersion != tc.want {
				t.Errorf("ToolVersion %q, want %q", p.ToolVersion, tc.want)
			}
		})
	}
}
