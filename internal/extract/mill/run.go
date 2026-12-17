package mill

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// waitDelay bounds how long run waits for the output pipes to close after
// Mill exits: a child of the launcher may keep them open, such as a daemon
// it started (see launchFailed for when one may start).
var waitDelay = 5 * time.Second

// run runs cmd with WaitDelay set. A build tool that exited successfully but
// left a child process holding its output open has succeeded.
//
// When ctx is cancelled, every process the command started is stopped, not
// only the launcher (killTree): the JVM that Mill's launcher starts would
// otherwise run on and hold the lock on Mill's output folder until its task
// ends.
func run(cmd *exec.Cmd) error {
	cmd.WaitDelay = waitDelay
	killTree(cmd)
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}

// launchFailed is what the Mill launcher prints when its daemon did not
// start in time, as on a busy CI machine. Nothing of the build ran. Only a
// run without a flag of daemonFree starts a daemon: on Windows with Mill
// 1.0.0 to 1.0.4 (see taskArgs), or with a Mill that ignores the flag.
const launchFailed = "server launch failed"

// heldLog holds the output of each Mill run for the -v log, in order, until
// Extract knows the credentials Mill resolved, which jvmup's plugin reports
// in the last run; replay then passes each run's output on, redacted at once
// (extract.HeldLog). A nil heldLog holds nothing: there is no log.
type heldLog struct {
	dir  string
	runs []heldRun
}

// heldRun is the output of one run, cut when the run failed, or a line of
// jvmup's own (note).
type heldRun struct {
	log  *extract.HeldLog
	cut  bool
	note string
}

// start holds the output of a new run.
func (h *heldLog) start() (*extract.HeldLog, error) {
	if h == nil {
		return nil, nil
	}
	l, err := extract.HoldLog(h.dir)
	if err != nil {
		return nil, err
	}
	h.runs = append(h.runs, heldRun{log: l})
	return l, nil
}

// end marks the run of l cut.
func (h *heldLog) end(l *extract.HeldLog, cut bool) {
	if h != nil && len(h.runs) > 0 && h.runs[len(h.runs)-1].log == l {
		h.runs[len(h.runs)-1].cut = cut
	}
}

// note holds a line of jvmup's own.
func (h *heldLog) note(line string) {
	if h != nil {
		h.runs = append(h.runs, heldRun{note: line + "\n"})
	}
}

// replay passes what is held on to w, redacted with the secrets known by
// now, and closes the files.
func (h *heldLog) replay(w io.Writer) {
	if h == nil {
		return
	}
	for _, r := range h.runs {
		if r.log == nil {
			io.WriteString(w, r.note)
			continue
		}
		r.log.Replay(w, r.cut)
	}
	h.runs = nil
}

// runMill runs Mill with args in dir and returns its stdout and stderr. A
// run that may start a daemon (args hold no flag of daemonFree) whose
// daemon failed to launch is run once more, so that a slow start does not
// turn into a partial export. stderr goes to log, held there, and
// to the tail returned, redacted with the secrets known when it was written,
// for errors.
func runMill(ctx context.Context, dir, bin string, log *heldLog, args ...string) ([]byte, *tail, error) {
	return runMillEnv(ctx, dir, bin, log, nil, args...)
}

// runMillEnv is runMill with the environment env (nil: jvmup's own).
func runMillEnv(ctx context.Context, dir, bin string, log *heldLog, env []string, args ...string) ([]byte, *tail, error) {
	for attempt := 1; ; attempt++ {
		cmd := extract.Command(ctx, dir, bin, args...)
		cmd.Env = env
		var stdout bytes.Buffer
		stderr := &tail{}
		cmd.Stdout = &stdout
		// The tail of errors, redacted before the tail cuts it
		// (redact.Writer).
		output := redact.NewWriter(stderr)
		cmd.Stderr = output
		held, err := log.start()
		if err != nil {
			return nil, stderr, err
		}
		if held != nil {
			cmd.Stderr = io.MultiWriter(held, output)
		}
		err = run(cmd)
		output.Close(err != nil)
		log.end(held, err != nil)
		if err != nil && attempt == 1 && ctx.Err() == nil && mayStartDaemon(args) && strings.Contains(stderr.String(), launchFailed) {
			log.note("jvmup: the Mill daemon did not start; trying again")
			continue
		}
		return stdout.Bytes(), stderr, err
	}
}

// mayStartDaemon reports whether a Mill run with args may start a daemon:
// they hold no flag of daemonFree.
func mayStartDaemon(args []string) bool {
	return !slices.ContainsFunc(args, func(a string) bool { return slices.Contains(daemonFree, a) })
}
