package sbt

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestMetaTargetDir(t *testing.T) {
	dir, tmp := t.TempDir(), t.TempDir()
	got, remove, err := metaTargetDir(dir, tmp, "2.1.1")
	if err != nil || got != filepath.Join(tmp, "meta-target") {
		t.Fatalf("same volume: %s, %v", got, err)
	}
	remove()
	// The working directory is on D: and %TEMP% on C: on GitHub's Windows runners.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if strings.EqualFold(filepath.VolumeName(wd), filepath.VolumeName(tmp)) {
		t.Skip("the working directory and the temp directory are on the same volume")
	}
	dir, err = os.MkdirTemp(wd, "jvmup-meta-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if got, _, err := metaTargetDir(dir, tmp, "1.9.9"); err != nil || got != filepath.Join(tmp, "meta-target") {
		t.Fatalf("other volume, sbt 1: %s, %v", got, err)
	}
	got, remove, err = metaTargetDir(dir, tmp, "")
	if err != nil || filepath.Dir(got) != filepath.Join(dir, "project", "target") {
		t.Fatalf("other volume: %s, %v", got, err)
	}
	remove()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Errorf("%s not removed: %v", got, err)
	}
}
