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

// run runs cmd, made with ctx, with WaitDelay set. A build tool that exited
// successfully but left a child process holding its output open has
// succeeded, unless ctx was cancelled meanwhile.
//
// When ctx is cancelled, every process the command started is stopped, not
// only the launcher (killTree): the JVM that Mill's launcher starts would
// otherwise run on and hold the lock on Mill's output folder until its task
// ends. That holds too once the launcher has exited while a child still
// holds its output, a time in which exec no longer watches ctx (on Windows
// only when the launcher could be put in a Job Object, see killTree).
func run(ctx context.Context, cmd *exec.Cmd) error {
	cmd.WaitDelay = waitDelay
	tree := killTree(cmd)
	if tree.release != nil {
		defer tree.release()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if tree.started != nil {
		if err := tree.started(); err != nil {
			cmd.Process.Kill()
			cmd.Wait()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
	if stopTree := tree.stop; stopTree != nil {
		stopped := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(stopped)
			stopTree()
		})
		defer func() {
			if !stop() {
				<-stopped
			} else if ctx.Err() != nil {
				// Cancelled, but the stop came first.
				stopTree()
			}
		}()
	}
	err := cmd.Wait()
	if ctx.Err() != nil && (err == nil || errors.Is(err, exec.ErrWaitDelay)) {
		return ctx.Err()
	}
	if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}

// processTree is how run stops every process of a command (killTree). A
// nil field does nothing.
type processTree struct {
	// started runs once the command has started, before anything else. An
	// error means that the command cannot run: run kills it.
	started func() error
	// stop stops every process of the command, also once the launcher has
	// exited.
	stop func()
	// release frees what killTree took, once the command has ended.
	release func()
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

// session is what the Mill runs of one export learn from each other. A nil
// session learns nothing.
type session struct {
	// mill1 is set once Mill refused -i next to the build's mill-opts
	// --no-daemon (flagRefused), which shows Mill 1.x: the later runs get
	// --no-daemon at once, not one refused launch each.
	mill1 bool
	// nested is set when a task of the same build started jvmup (nestedIn):
	// every run gets --no-build-lock.
	nested bool
}

// args are the arguments a run in dir gets for args: -i becomes the
// build's --no-daemon once Mill refused it (mill1), and --no-build-lock
// comes after the flag of daemonFree and --ticker false (nested).
func (s *session) args(dir string, args []string) []string {
	if s != nil && s.nested && !slices.Contains(args, noBuildLock) {
		lead := flagIndex(args) + 1
		if i := slices.Index(args, "--ticker"); i >= 0 {
			lead = max(lead, i+2)
		}
		args = slices.Insert(slices.Clone(args), lead, noBuildLock)
	}
	if i := flagIndex(args); s != nil && s.mill1 && i >= 0 && args[i] == "-i" && optsFlag(dir) == "--no-daemon" {
		args = slices.Clone(args)
		args[i] = "--no-daemon"
	}
	return args
}

// runMill runs Mill with args in dir and returns its stdout and stderr. A
// run that may start a daemon (args hold no flag of daemonFree) whose
// daemon failed to launch is run once more, so that a slow start does not
// turn into a partial export. stderr goes to log, held there, and
// to the tail returned, redacted with the secrets known when it was written,
// for errors.
func runMill(ctx context.Context, dir, bin string, log *heldLog, s *session, args ...string) ([]byte, *tail, error) {
	return runMillEnv(ctx, dir, bin, log, s, nil, args...)
}

// runMillEnv is runMill with the environment env (nil: jvmup's own).
func runMillEnv(ctx context.Context, dir, bin string, log *heldLog, s *session, env []string, args ...string) ([]byte, *tail, error) {
	args = s.args(dir, args)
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
		err = run(ctx, cmd)
		output.Close(err != nil)
		log.end(held, err != nil)
		if err != nil && attempt == 1 && ctx.Err() == nil && mayStartDaemon(args) && strings.Contains(stderr.String(), launchFailed) {
			log.note("jvmup: the Mill daemon did not start; trying again")
			continue
		}
		if i := flagIndex(args); err != nil && attempt == 1 && ctx.Err() == nil && i >= 0 && args[i] == "-i" &&
			strings.Contains(stderr.String(), flagRefused) && optsFlag(dir) == "--no-daemon" {
			log.note("jvmup: Mill refused -i next to the build's mill-opts --no-daemon; trying again with --no-daemon")
			if s != nil {
				s.mill1 = true
			}
			args = slices.Clone(args)
			args[i] = "--no-daemon"
			continue
		}
		return stdout.Bytes(), stderr, err
	}
}

// flagRefused is how Mill 1.x stops when it is given two different flags of
// daemonFree, its own mill-opts included: "Only one of -i/--interactive,
// --no-daemon or --bsp may be given" (Mill 1.0.0 and 1.0.6), "... or
// --no-server may be given" (1.4.1), before it runs anything. Mill 0.x
// does not know --no-daemon and never says so.
//
// A Mill of unknown version runs with -i, even when the build's mill-opts
// hold --no-daemon (see noDaemon); this refusal shows that it is Mill 1.x,
// which then runs the command, and the later ones of the export (session),
// with the build's --no-daemon.
const flagRefused = "Only one of -i/--interactive, --no-daemon or "

// flagIndex is the index in args of the flag of daemonFree that taskArgs
// put first or after --ticker false, or -1.
func flagIndex(args []string) int {
	for _, i := range []int{0, 2} {
		if i < len(args) && slices.Contains(daemonFree, args[i]) && (i == 0 || args[0] == "--ticker") {
			return i
		}
	}
	return -1
}

// mayStartDaemon reports whether a Mill run with args may start a daemon:
// they hold no flag of daemonFree.
func mayStartDaemon(args []string) bool {
	return !slices.ContainsFunc(args, func(a string) bool { return slices.Contains(daemonFree, a) })
}
