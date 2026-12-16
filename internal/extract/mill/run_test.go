package mill

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

func TestMillCommand(t *testing.T) {
	dir := t.TempDir()
	if got := millCommand(dir, "", "linux"); got != "mill" {
		t.Errorf("no launcher: %s", got)
	}
	for _, f := range []string{"mill", "mill.bat"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ command, goos, want string }{
		{"", "linux", "./mill"},
		{"", "darwin", "./mill"},
		{"", "windows", filepath.Join(dir, "mill.bat")},
		{"/opt/mill", "windows", "/opt/mill"},
	} {
		if got := millCommand(dir, tc.command, tc.goos); got != tc.want {
			t.Errorf("%s %q: got %s, want %s", tc.goos, tc.command, got, tc.want)
		}
	}
}

// The test binary doubles as a fake Mill: JVMUP_FAKE_MILL=version prints a
// version and, like a Mill daemon, leaves a child holding stdout open.
func TestMain(m *testing.M) {
	switch os.Getenv("JVMUP_FAKE_MILL") {
	case "":
		caches := testcache.Take()
		daemons := daemonIDs()
		code := m.Run()
		stopNewDaemons(daemons)
		caches.Clean()
		os.Exit(code)
	case "version":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "JVMUP_FAKE_MILL=sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		fmt.Println("Mill Build Tool version 1.4.1")
	case "probe":
		if len(os.Args) > 1 && os.Args[1] == "--version" {
			fmt.Println("Mill Build Tool version " + os.Getenv("JVMUP_FAKE_VERSION"))
			os.Exit(0)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_MARKER"), nil, 0o600)
		os.Exit(1)
	case "sleep":
		time.Sleep(5 * time.Minute)
	case "script":
		os.Exit(scriptedMill(os.Args[1:]))
	}
	os.Exit(0)
}

func TestVersionProbeWithDaemonHoldingOutput(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("JVMUP_FAKE_MILL", "version")
	t.Setenv("JVMUP_FAKE_PID", pidFile)
	saved := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() {
		waitDelay = saved
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(string(data)); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					p.Kill()
					p.Wait()
				}
			}
		}
	})
	done := make(chan string, 1)
	go func() { done <- probeMillVersion(t.Context(), os.Args[0], t.TempDir()) }()
	select {
	case got := <-done:
		if got != "1.4.1" {
			t.Errorf("version %q", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("probeMillVersion hung on a held pipe")
	}
}

// fixtures are the builds of testdata/ that the integration tests run in
// place; only this package runs them, so stopping their daemons cannot
// disturb another package's tests.
var fixtures = []string{
	filepath.Join("..", "..", "..", "testdata", "mill-basic"),
	filepath.Join("..", "..", "..", "testdata", "mill-java"),
}

// daemonIDs returns the process ID each fixture's Mill daemon recorded.
func daemonIDs() map[string]string {
	ids := map[string]string{}
	for _, dir := range fixtures {
		b, _ := os.ReadFile(filepath.Join(dir, "out", "mill-daemon", "processId"))
		ids[dir] = strings.TrimSpace(string(b))
	}
	return ids
}

// stopNewDaemons stops the Mill daemons the tests started (a process ID that
// was not there before), so an integration run leaves none behind (#47).
func stopNewDaemons(before map[string]string) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		return
	}
	for dir, id := range daemonIDs() {
		if id != "" && id != before[dir] {
			stopDaemon(dir)
		}
	}
}
