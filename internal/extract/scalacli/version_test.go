package scalacli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// The scala-cli of the developer's PATH stays out of the other tests.
func TestMain(m *testing.M) {
	launcherVersion = func(string, string) string { return "" }
	os.Exit(m.Run())
}

// The project's tool version is that of the scala-cli that runs (--command,
// else scala-cli on PATH), so that the lookups send credentials and retry
// as its coursier does: scala-cli 1.19.0 sends coursier's credentials over
// HTTP after a 404, 1.20.0 (coursier 2.1.27) only over HTTPS. As for the
// other file-based builds, nothing is run: the version comes from the
// launcher script (scala-cli.sh: SCALA_CLI_VERSION) or Homebrew's Cellar
// path, and is unknown otherwise (#44).
func TestScalaCliVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links")
	}
	real := staticVersion
	t.Cleanup(func() { launcherVersion = func(string, string) string { return "" } })
	tmp := t.TempDir()
	ran := filepath.Join(tmp, "ran")
	write := func(path, content string) string {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Each would print 1.99.0 if run.
	probe := "[ \"$1 $2\" = \"version --cli-version\" ] && echo 1.99.0; touch " + ran + "\n"
	script := write(filepath.Join(tmp, "script", "scala-cli"), "#!/usr/bin/env bash\nset -eu\n\nSCALA_CLI_VERSION=\"1.18.0\"\n"+probe)
	nightly := write(filepath.Join(tmp, "nightly", "scala-cli"), "#!/usr/bin/env bash\nSCALA_CLI_VERSION=\"nightly\"\n"+probe)
	cellar := write(filepath.Join(tmp, "Cellar", "scala-cli", "1.19.0_1", "bin", "scala-cli"), "#!/bin/sh\n"+probe)
	link := filepath.Join(tmp, "bin", "scala-cli")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cellar, link); err != nil {
		t.Fatal(err)
	}
	other := write(filepath.Join(tmp, "other", "scala-cli"), "#!/bin/sh\n"+probe)
	t.Setenv("PATH", filepath.Dir(link))
	for _, tc := range []struct{ name, bin, want string }{
		{"launcher script", script, "1.18.0"},
		{"nightly", nightly, ""},
		{"Homebrew, through its link", link, "1.19.0"},
		{"Homebrew, on PATH", "scala-cli", "1.19.0"},
		{"unknown", other, ""},
		{"missing", filepath.Join(tmp, "none"), ""},
	} {
		if got := real(tc.bin, tmp); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	dir := t.TempDir()
	write(filepath.Join(dir, "x.scala"), "//> using dep com.example::lib:1.0\n")
	launcherVersion = real
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: script})
	if err != nil {
		t.Fatal(err)
	}
	if p.ToolVersion != "1.18.0" {
		t.Errorf("ToolVersion %q", p.ToolVersion)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("scala-cli was run")
	}
}

// The Windows launcher, scala-cli.bat, names its version with
// set "SCALA_CLI_VERSION=..." (scala-cli's scala-cli.bat); it is read, not
// run, also when PATH finds it as scala-cli on Windows (#44).
func TestScalaCliBatchLauncherVersion(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "scala-cli.bat")
	content := "@echo off\r\n\r\nrem This is the launcher script of Scala CLI.\r\n\r\nsetlocal enabledelayedexpansion\r\n\r\nset \"SCALA_CLI_VERSION=1.20.0\"\r\n\r\nset SCALA_CLI_URL=https://repo.example/v%SCALA_CLI_VERSION%/scala-cli.bat\r\n%SCALA_CLI_BIN_PATH% %*\r\n"
	if err := os.WriteFile(bat, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain.cmd")
	if err := os.WriteFile(plain, []byte("@echo off\r\nset SCALA_CLI_VERSION=1.18.0\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ bin, want string }{{bat, "1.20.0"}, {plain, "1.18.0"}} {
		if got := staticVersion(tc.bin, dir); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.bin, got, tc.want)
		}
	}
	if runtime.GOOS == "windows" {
		t.Setenv("PATH", dir)
		if got := staticVersion("scala-cli", t.TempDir()); got != "1.20.0" {
			t.Errorf("scala-cli on PATH: %q, want 1.20.0", got)
		}
	}
}
