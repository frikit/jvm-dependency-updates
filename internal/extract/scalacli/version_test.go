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
	probeVersion = func(context.Context, string, string) string { return "" }
	os.Exit(m.Run())
}

// The project's tool version is that of the scala-cli that runs (--command,
// else scala-cli on PATH), so that the lookups send credentials and retry
// as its coursier does: scala-cli 1.19.0 sends coursier's credentials over
// HTTP after a 404, 1.20.0 (coursier 2.1.27) only over HTTPS (#44).
func TestScalaCliVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for scala-cli")
	}
	probe := probeVersion
	t.Cleanup(func() { probeVersion = probe })
	probeVersion = func(context.Context, string, string) string { return "" }
	real := runVersion
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "scala-cli")
	write := func(script string) {
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, script, want string }{
		{"1.19.0", "[ \"$1 $2\" = \"version --cli-version\" ] && echo 1.19.0\n", "1.19.0"},
		{"fails", "exit 1\n", ""},
		{"not a version", "echo 'Scala CLI version: 1.19.0'\n", ""},
	} {
		write(tc.script)
		if got := real(context.Background(), bin, dir); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "x.scala"), []byte("//> using dep com.example::lib:1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write("echo 1.19.0\n")
	probeVersion = real
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	if p.ToolVersion != "1.19.0" {
		t.Errorf("ToolVersion %q", p.ToolVersion)
	}
}
