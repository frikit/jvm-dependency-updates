package sbt

import (
	"slices"
	"testing"
)

func TestInvocation(t *testing.T) {
	props := []string{"-Da=1", "-Db=2"}
	commands := []string{"--addPluginSbtFile=x.sbt", "jvmupExport out.json"}
	for _, tc := range []struct {
		goos, toolOptions string
		args, env         []string
	}{
		{"linux", "", []string{"--server", "--batch", "-Da=1", "-Db=2", "--addPluginSbtFile=x.sbt", "jvmupExport out.json"}, nil},
		{"darwin", "-Xss4m", []string{"--server", "--batch", "-Da=1", "-Db=2", "--addPluginSbtFile=x.sbt", "jvmupExport out.json"}, nil},
		{"windows", "", []string{"--server", "--batch", "--addPluginSbtFile=x.sbt", "jvmupExport out.json"}, []string{"JAVA_TOOL_OPTIONS=-Da=1 -Db=2"}},
		{"windows", "-Xss4m ", []string{"--server", "--batch", "--addPluginSbtFile=x.sbt", "jvmupExport out.json"}, []string{"JAVA_TOOL_OPTIONS=-Xss4m -Da=1 -Db=2"}},
	} {
		args, env := invocation(props, commands, tc.goos, tc.toolOptions)
		if !slices.Equal(args, tc.args) || !slices.Equal(env, tc.env) {
			t.Errorf("%s %q: got %q %q, want %q %q", tc.goos, tc.toolOptions, args, env, tc.args, tc.env)
		}
	}
}
