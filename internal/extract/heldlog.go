package extract

import (
	"io"
	"os"
	"path/filepath"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// HeldLog holds a build tool's output, as written, in a file only the user
// can read, until jvmup knows the secrets the tool resolved (the
// credentials it wrote for jvmup): a build may print a password jvmup could
// not know before the tool ran. Replay then redacts all of it at once,
// for the -v log and the end an error quotes, so that no secret is cut in
// two by a pattern masked before it was known.
type HeldLog struct{ f *os.File }

// HoldLog creates the file of a HeldLog in dir, a temporary directory
// that jvmup removes.
func HoldLog(dir string) (*HeldLog, error) {
	f, err := os.OpenFile(filepath.Join(dir, "held.log"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	return &HeldLog{f: f}, nil
}

// Write holds p.
func (h *HeldLog) Write(p []byte) (int, error) { return h.f.Write(p) }

// Replay passes what is held on to w through a redact.Writer, which masks
// the secrets known by now; cut tells that the output was cut short (the
// tool failed or was stopped). It closes the file.
func (h *HeldLog) Replay(w io.Writer, cut bool) error {
	defer h.f.Close()
	if _, err := h.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r := redact.NewWriter(w)
	_, err := io.Copy(r, h.f)
	r.Close(cut)
	return err
}

// Close closes the file, for a log not passed on.
func (h *HeldLog) Close() { h.f.Close() }
