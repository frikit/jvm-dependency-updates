package pants

import (
	"context"
	"os"
	"strings"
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
		// The launcher reads the root pants.toml whatever
		// PANTS_CONFIG_FILES says (#44).
		{"pants.toml left out of PANTS_CONFIG_FILES", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", "", "2.30.1"},
		// The launcher reads the file PANTS_TOML names instead
		// (scie-pants 0.13.4 src/config.rs L62-81) (#44).
		{"PANTS_TOML", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", "", "2.29.0"},
		{"PANTS_VERSION over PANTS_TOML", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", "2.31.0", "2.31.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PANTS_TOML", "")
			os.Unsetenv("PANTS_TOML")
			if strings.Contains(tc.name, "PANTS_TOML") {
				t.Setenv("PANTS_TOML", "ci/pants.ci.toml")
			}
			t.Setenv("PANTS_VERSION", tc.env)
			t.Setenv("PANTS_CONFIG_FILES", `["other.toml"]`)
			if tc.name != "pants.toml left out of PANTS_CONFIG_FILES" {
				os.Unsetenv("PANTS_CONFIG_FILES")
			}
			t.Setenv("HOME", t.TempDir())
			dir := t.TempDir()
			files := map[string]string{"pants.toml": tc.toml, "other.toml": "", "ci/pants.ci.toml": "[GLOBAL]\npants_version = \"2.29.0\"\n",
				"BUILD": "jvm_artifact(name='x', group='com.example', artifact='lib', version='1.0')\n"}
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

// The coursier Pants runs is [coursier].version (PANTS_COURSIER_VERSION,
// an rc file), "v2.1.24" and the like, else its Pants version's default;
// the model records it, also for jvmup export, so that the lookups retry
// and send credentials as that coursier does (#44).
func TestPantsCoursierVersion(t *testing.T) {
	for _, tc := range []struct{ name, toml, rc, env, want string }{
		{"Pants 2.31's default", "[GLOBAL]\npants_version = \"2.31.0\"\n", "", "", "2.1.24"},
		{"Pants 2.30's default", "[GLOBAL]\npants_version = \"2.30.1\"\n", "", "", "2.1.6"},
		{"Pants 2.17's default", "[GLOBAL]\npants_version = \"2.17.1\"\n", "", "", "2.1.0-M5-18-gfebf9838c"},
		{"Pants 2.11's default", "[GLOBAL]\npants_version = \"2.11.0\"\n", "", "", "2.0.16-169-g194ebc55c"},
		{"Pants 2.8's default", "[GLOBAL]\npants_version = \"2.8.0\"\n", "", "", "2.0.13"},
		{"no Pants version", "", "", "", ""},
		{"pants.toml", "[coursier]\nversion = \"v2.1.27\"\n", "", "", "2.1.27"},
		{"an rc file", "[coursier]\nversion = \"v2.1.27\"\n", "[coursier]\nversion = \"v2.1.26\"\n", "", "2.1.26"},
		{"PANTS_COURSIER_VERSION", "[coursier]\nversion = \"v2.1.27\"\n", "", "v2.1.24", "2.1.24"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PANTS_VERSION", "")
			t.Setenv("PANTS_CONFIG_FILES", "")
			os.Unsetenv("PANTS_CONFIG_FILES")
			t.Setenv("PANTS_COURSIER_VERSION", tc.env)
			if tc.env == "" {
				os.Unsetenv("PANTS_COURSIER_VERSION")
			}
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
			if p.CoursierVersion != tc.want {
				t.Errorf("coursier %q, want %q", p.CoursierVersion, tc.want)
			}
			p, err = Extractor{}.Extract(context.Background(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil || p.CoursierVersion != tc.want {
				t.Errorf("export: %q %v", p.CoursierVersion, err)
			}
		})
	}
}
