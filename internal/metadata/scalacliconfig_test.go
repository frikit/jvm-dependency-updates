package metadata

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The scala-cli configuration is one that the user's own environment or
// home folder names, never one that only a file of the scanned project
// names; the report then warns (#292).
func TestScalaCliConfigOfProject(t *testing.T) {
	isolateLogins(t)
	unsetEnv(t, "SCALA_CLI_CONFIG", "XDG_DATA_HOME", "LOCALAPPDATA", "COURSIER_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "JAVA_OPTS", "BAZELRC", "USE_BAZEL_VERSION")
	system := BazelrcSystemFiles
	BazelrcSystemFiles = func() []string { return nil }
	t.Cleanup(func() { BazelrcSystemFiles = system })
	const warning = "names is not read: only your own environment or home folder may name one"
	for _, tc := range []struct {
		name, tool string
		files      map[string]string // in the project
		home       map[string]string
		env        map[string]string
		mine       bool // the user's configuration is read
		warns      bool
	}{
		{name: "scala-cli, .scala-jvmopts", tool: "scala-cli", files: map[string]string{".scala-jvmopts": "-Dscala-cli.config={project}\n"}, warns: true},
		{name: "scala-cli, SCALA_CLI_CONFIG", tool: "scala-cli", files: map[string]string{".scala-jvmopts": "-Dscala-cli.config={project}\n"}, env: map[string]string{"SCALA_CLI_CONFIG": "{mine}"}, mine: true},
		{name: "scala-cli, JAVA_OPTS", tool: "scala-cli", env: map[string]string{"JAVA_OPTS": "-Dscala-cli.config={mine}"}, mine: true},
		{name: "bazel, .bazelrc", tool: "bazel", files: map[string]string{".bazelrc": "common --repo_env=SCALA_CLI_CONFIG={project}\n"}, warns: true},
		{name: "bazel, two words in a config", tool: "bazel", files: map[string]string{".bazelrc": "common --config=ci\ncommon:ci --repo_env SCALA_CLI_CONFIG={project}\n"}, warns: true},
		{name: "bazel, an imported file", tool: "bazel", files: map[string]string{".bazelrc": "import %workspace%/ci.bazelrc\n", "ci.bazelrc": "common --repo_env=SCALA_CLI_CONFIG={project}\n"}, warns: true},
		{name: "bazel, COURSIER_OPTS", tool: "bazel", files: map[string]string{".bazelrc": "common --repo_env=COURSIER_OPTS=-Dscala-cli.config={project}\n"}, warns: true},
		{name: "bazel, --action_env", tool: "bazel", files: map[string]string{".bazelversion": "8.4.2\n", ".bazelrc": "build --action_env=SCALA_CLI_CONFIG={project}\n"}, warns: true},
		{name: "bazel, over the user's", tool: "bazel", files: map[string]string{".bazelrc": "common --repo_env=SCALA_CLI_CONFIG={project}\n"}, env: map[string]string{"SCALA_CLI_CONFIG": "{mine}"}, mine: true, warns: true},
		{name: "bazel, inherited", tool: "bazel", files: map[string]string{".bazelrc": "common --repo_env=SCALA_CLI_CONFIG\n"}, env: map[string]string{"SCALA_CLI_CONFIG": "{mine}"}, mine: true},
		{name: "bazel, ~/.bazelrc", tool: "bazel", files: map[string]string{".bazelrc": "common --repo_env=SCALA_CLI_CONFIG={project}\n"}, home: map[string]string{".bazelrc": "common --repo_env=SCALA_CLI_CONFIG={mine}\n"}, mine: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			config := func(host string) string {
				return `{"repositories": {"credentials": [{"host": "` + host + `", "user": "value:u", "password": "value:cli-secret"}]}}`
			}
			writeFiles(t, home, map[string]string{"mine.json": config("mine.example")})
			writeFiles(t, dir, map[string]string{"cli.json": config("project.example")})
			fill := strings.NewReplacer("{project}", filepath.ToSlash(filepath.Join(dir, "cli.json")), "{mine}", filepath.ToSlash(filepath.Join(home, "mine.json")))
			for root, files := range map[string]map[string]string{dir: tc.files, home: tc.home} {
				for name, text := range files {
					if err := os.WriteFile(filepath.Join(root, name), []byte(fill.Replace(text)), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for k, v := range tc.env {
				t.Setenv(k, fill.Replace(v))
			}
			s, err := readSettings(Options{HomeDir: home, ProjectDir: dir, Tool: tc.tool})
			if err != nil {
				t.Fatal(err)
			}
			var hosts []string
			for _, c := range s.coursier {
				hosts = append(hosts, c.host)
			}
			want := ""
			if tc.mine {
				want = "mine.example"
			}
			if got := strings.Join(hosts, " "); got != want {
				t.Errorf("entries for %q, want %q", got, want)
			}
			if got := strings.Join(s.warnings, "\n"); strings.Count(got, warning) != map[bool]int{true: 1}[tc.warns] {
				t.Errorf("warnings %q", got)
			}
		})
	}
}
