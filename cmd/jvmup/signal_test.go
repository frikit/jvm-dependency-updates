//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Ctrl-C during the lookups stops the check: exit 2 and a line that says so,
// whatever the other flags, and no report of rows that only the stop left
// unchecked.
func TestInterruptedLookups(t *testing.T) {
	e2eHome(t, nil)
	for _, format := range []string{"text", "markdown", "json"} {
		repo := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			syscall.Kill(os.Getpid(), syscall.SIGINT)
			<-r.Context().Done()
		}))
		path := writeJSON(t, modelOf(moduleOf("m", []obj{repoOf("r", repo.URL+"/")}, dep("org.example", "lib", "1.0"))))
		r := cli(t, "--model", path, "--format", format, "--strict", "--fail-on-updates")
		repo.Close()
		if r.code != 2 || r.stderr != "jvmup: the check was stopped before every lookup had ended; nothing is reported\n" {
			t.Errorf("%s: exit %d, stderr %q", format, r.code, r.stderr)
		}
		if format != "json" {
			if r.stdout != "" {
				t.Errorf("%s: stdout %q", format, r.stdout)
			}
			continue
		}
		var rep jsonReport
		if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil || len(rep.Results) != 0 || len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0], "stopped") {
			t.Errorf("json: %v\n%s", err, r.stdout)
		}
	}
}

// startJvmup starts jvmup as a process of its own, which a signal can end.
func startJvmup(t *testing.T, cmd *exec.Cmd, args ...string) (wait func() error) {
	t.Helper()
	cmd.Env = append(os.Environ(), "JVMUP_TEST_ARGS="+strings.Join(args, "\n"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { cmd.Process.Kill() })
	return func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Second):
			cmd.Process.Kill()
			<-done
			return errors.New("still running 20 s after the signal")
		}
	}
}

func endedBy(err error, sig syscall.Signal) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == sig
}

// stopSignals are the signals that stop jvmup, without those this test run
// ignores (nohup, a background job): a process it starts ignores them too.
func stopSignals() []syscall.Signal {
	return slices.DeleteFunc([]syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}, func(s syscall.Signal) bool { return signal.Ignored(s) })
}

// A signal ends jvmup while it reads a model from stdin.
func TestSignalsWhileReading(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e2eHome(t, nil)
	for _, sig := range stopSignals() {
		cmd := exec.Command(exe)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		wait := startJvmup(t, cmd, "check", "--model", "-")
		// More than a pipe holds: once it is written, jvmup reads.
		if _, err := in.Write(bytes.Repeat([]byte(" "), 1<<20)); err != nil {
			t.Fatal(err)
		}
		cmd.Process.Signal(sig)
		if err := wait(); !endedBy(err, sig) {
			t.Errorf("stdin, %v: %v", sig, err)
		}
	}
}

// An export that runs the build tool is cancelled by the signals, also where
// a Maven build would be read from its files instead, and its temporary files
// are removed.
func TestSignalCancelsBuildTool(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e2eHome(t, nil)
	tmp := t.TempDir()
	started := filepath.Join(t.TempDir(), "started")
	t.Setenv("TMPDIR", tmp)
	lein := filepath.Join(os.Getenv("HOME"), ".lein")
	if err := os.MkdirAll(lein, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lein, "credentials.clj.gpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	const pom = `<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>a</artifactId><version>1</version></project>`
	for _, tc := range []struct {
		tool, wrapper string
		files         map[string]string
	}{
		{"gradle", "gradlew", map[string]string{"settings.gradle": ""}},
		{"maven", "mvnw", map[string]string{"pom.xml": pom}},
		// Too old to ask for the model: it is asked only which Java it
		// runs, and the POM files are read whatever it says.
		{"maven", "mvnw", map[string]string{"pom.xml": pom, ".mvn/wrapper/maven-wrapper.properties": "distributionUrl=https://repo.maven.apache.org/maven2/org/apache/maven/apache-maven/3.0.5/apache-maven-3.0.5-bin.zip\n"}},
		{"leiningen", "gpg.sh", map[string]string{"project.clj": `(defproject a "1" :dependencies [[org.ex/a "1"]] :repositories [["corp" {:url "https://repo.example/" :creds :gpg}]])`}},
	} {
		dir := writeProject(t, tc.files)
		t.Setenv("LEIN_GPG", filepath.Join(dir, tc.wrapper))
		if err := os.WriteFile(filepath.Join(dir, tc.wrapper), []byte("#!/bin/sh\n: > '"+started+"'\nexec sleep 60\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, sig := range stopSignals() {
			os.Remove(started)
			cmd := exec.Command(exe)
			var out, errOut bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errOut
			wait := startJvmup(t, cmd, "check", dir)
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(started); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the build tool did not start")
				}
			}
			cmd.Process.Signal(sig)
			err := wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), tc.tool+" build: ") {
				t.Errorf("%s, %v: %v, stdout %q, stderr %q", tc.tool, sig, err, out.String(), errOut.String())
			}
			if left, _ := os.ReadDir(tmp); len(left) != 0 {
				t.Errorf("%s, %v: left %v", tc.tool, sig, left)
			}
		}
	}
}

// Folder names with control characters (no Windows folder has one) are shown
// without them in the list of builds below a directory.
func TestFolderNamesWithControlCharacters(t *testing.T) {
	dir := writeProject(t, map[string]string{"a\x1b[2J\n0 outdated/pom.xml": "<project/>"})
	r := cli(t, dir)
	if r.code != 2 || strings.Contains(r.stderr, "\x1b") || !strings.Contains(r.stderr, filepath.Join(dir, `a\x1b[2J\n0 outdated`)+" (maven)\n") {
		t.Errorf("%+v", r)
	}
}
