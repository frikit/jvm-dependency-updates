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
