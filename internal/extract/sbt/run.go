package sbt

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// metaTargetDir returns the directory the meta-build compiles the injected
// plugin to, and a function that removes it. It is in tmp unless tmp is on
// another volume than the build in dir (Windows: a project on D: and %TEMP%
// on C:) and the build does not pin sbt 1.x. sbt 2 stores the meta-build's
// output relative to the build's output directory and fails across drives
// ("'other' has different root"), so then it is a new directory in
// project/target, which sbt itself writes to on every load, and it is removed
// after the run.
func metaTargetDir(dir, tmp, sbtVersion string) (string, func(), error) {
	if strings.EqualFold(filepath.VolumeName(dir), filepath.VolumeName(tmp)) || strings.HasPrefix(sbtVersion, "1.") {
		return filepath.Join(tmp, "meta-target"), func() {}, nil
	}
	parent := filepath.Join(dir, "project", "target")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", nil, err
	}
	target, err := os.MkdirTemp(parent, "jvmup-meta-")
	if err != nil {
		return "", nil, err
	}
	remove := func() {
		// A file still open on Windows makes the first attempt fail.
		for range 5 {
			if os.RemoveAll(target) == nil {
				return
			}
			time.Sleep(time.Second)
		}
	}
	return target, remove, nil
}

// invocation returns the arguments and the extra environment that run sbt
// with the JVM system properties props and the sbt commands. --server: sbt 2
// runners default to the thin client. --batch: never wait for input.
//
// The sbt runner script for Unix passes -D arguments to the JVM. sbt.bat on
// Windows passes them on to sbt as commands, which sbt rejects ("Not a valid
// command"), so there they go in JAVA_TOOL_OPTIONS, which every JVM reads,
// after the value toolOptions it already has.
func invocation(props, commands []string, goos, toolOptions string) (args, env []string) {
	args = []string{"--server", "--batch"}
	if goos != "windows" {
		return append(append(args, props...), commands...), nil
	}
	options := strings.TrimSpace(strings.TrimSpace(toolOptions) + " " + strings.Join(props, " "))
	return append(args, commands...), []string{"JAVA_TOOL_OPTIONS=" + options}
}

// waitDelay bounds how long run waits for the output pipes to close after the
// build tool exits: a daemon it started may keep them open.
var waitDelay = 5 * time.Second

// run runs cmd with WaitDelay set. A build tool that exited successfully but
// left a child process holding its output open has succeeded.
func run(cmd *exec.Cmd) error {
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}
