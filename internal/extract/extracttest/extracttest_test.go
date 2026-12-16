package extracttest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The Mill daemon's processId file is removed just before the go test
// deadline, which stops the daemon even when a test's cleanup never runs
// (#55); a timer stopped in time removes nothing.
func TestStopBefore(t *testing.T) {
	out := t.TempDir()
	id := filepath.Join(out, "mill-daemon", "processId")
	if err := os.MkdirAll(filepath.Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func() {
		if err := os.WriteFile(id, []byte("1234"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if !stopBefore(time.Now().Add(time.Hour), out).Stop() {
		t.Fatal("timer fired early")
	}
	if _, err := os.Stat(id); err != nil {
		t.Fatalf("stopped timer removed the file: %v", err)
	}
	stopBefore(time.Now().Add(200*time.Millisecond), out)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(id); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("processId file not removed before the deadline")
		}
	}
	write()
	stopDaemons(out)
	if _, err := os.Stat(id); !os.IsNotExist(err) {
		t.Errorf("stopDaemons kept the processId file: %v", err)
	}
}
