package mill

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

func TestIntegration(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-basic")
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	got := map[string]string{}
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			got[d.Group+":"+d.Artifact] = d.Kind
		}
	}
	for coord, kind := range map[string]string{
		"org.typelevel:cats-core_2.13":      "library",
		"org.scalameta:munit_2.13":          "library",
		"com.fasterxml.jackson:jackson-bom": "bom",
		"com.goyeau:mill-scalafix_mill1_3":  "plugin",
		"com.lihaoyi:mill-dist":             "build",
	} {
		if got[coord] != kind {
			t.Errorf("%s: got kind %q, want %q", coord, got[coord], kind)
		}
	}
}

func TestIntegrationJavaOnly(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-java")
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	app := p.Modules[0]
	scopes := map[string]string{}
	for _, d := range app.Dependencies {
		scopes[d.Artifact] = d.Scope
	}
	for artifact, scope := range map[string]string{"slf4j-api": "compile", "lombok": "provided", "logback-classic": "runtime", "jackson-bom": "import"} {
		if scopes[artifact] != scope {
			t.Errorf("%s: scope %q, want %q", artifact, scopes[artifact], scope)
		}
	}
	if len(app.Repositories) != 2 || len(p.Warnings) != 0 {
		t.Errorf("repositories %v, warnings %v", app.Repositories, p.Warnings)
	}
}

// A daemon the user already runs in the project is neither stopped nor
// replaced by an export (#81): the same daemon answers the next command.
func TestIntegrationKeepsRunningDaemon(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-java")
	// The daemon must outlive the export, which takes minutes on a Windows
	// runner: the tests' own minute without a client (testcache) is too
	// short. The test's cleanup stops it.
	t.Setenv("MILL_SERVER_TIMEOUT_MILLIS", "1800000")
	runWithDaemon(t, dir)
	before := daemonProcess(t, dir)
	if before == "" {
		t.Fatal("mill started no daemon")
	}
	if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := daemonProcess(t, dir); got != before {
		t.Fatalf("daemon process %q after the export, want %q", got, before)
	}
	runWithDaemon(t, dir)
	if got := daemonProcess(t, dir); got != before {
		t.Errorf("the next command started daemon %q, so %q stopped", got, before)
	}
}

// noDaemonStarted fails the test when a Mill daemon was started in dir. It
// must run before the test's cleanup, which stops the daemon (#55).
func noDaemonStarted(t *testing.T, dir string) {
	t.Helper()
	if id := daemonProcess(t, dir); id != "" {
		t.Errorf("the export left Mill daemon %s running in %s (#81)", id, dir)
	}
}

// daemonProcess is the process ID that out/mill-daemon/processId in dir
// holds (Mill 1.0.0 writes "pid" in front), or "" when no daemon was
// started there. A running daemon exits when the file is removed.
func daemonProcess(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "out", "mill-daemon", "processId"))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(strings.TrimSpace(string(data)), "pid")
}

// runWithDaemon runs a Mill command in dir as a user does, with its daemon.
func runWithDaemon(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := extract.Command(ctx, dir, millCommand(dir, "", runtime.GOOS), "--ticker", "false", "resolve", "__")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := run(cmd); err != nil {
		t.Fatalf("mill resolve __: %v\n%s", err, out.String())
	}
}

// A build whose .mill-opts already runs Mill without a daemon is exported
// with that flag: Mill stops when it is given two different ones (#81).
func TestIntegrationMillOptsWithoutDaemon(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	dir := fixture(t, "mill-java")
	if err := os.WriteFile(filepath.Join(dir, ".mill-opts"), []byte("-i\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	noDaemonStarted(t, dir)
	if len(p.Warnings) != 0 || len(p.Modules) == 0 || len(p.Modules[0].Dependencies) != 4 {
		t.Errorf("warnings %v, modules %+v", p.Warnings, p.Modules)
	}
}
