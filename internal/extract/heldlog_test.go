package extract

import (
	"bytes"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// A held log is redacted once the secrets are known, all of it at once:
// a password that a pattern would cut in two (?token= in it) and one cut
// short at the end of a failed run are masked whole (#52).
func TestHeldLog(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	held, err := HoldLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	held.Write([]byte("resolved Late-Secret-1\nGET https://h/m2?x=1&pre?token=Late-Secret-2 failed\nlast Late-Sec"))
	redact.Secret("Late-Secret-1", "pre?token=Late-Secret-2", "Late-Secret-3")
	var out bytes.Buffer
	if err := held.Replay(&out, true); err != nil || out.String() != "resolved ***\nGET https://h/m2?x=1&*** failed\nlast ***" {
		t.Errorf("replayed %q, %v", out.String(), err)
	}
	// Each log has a file of its own, only the user can read (Mill holds
	// one a run).
	other, err := HoldLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if other.f.Name() == held.f.Name() {
		t.Error("two held logs share a file")
	}
	if info, err := other.f.Stat(); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Errorf("held log file %v, %v", info.Mode(), err)
	}
	if err := held.Replay(&out, false); err == nil {
		t.Error("replayed a closed log")
	}
}
