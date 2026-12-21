package testcache

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// atExitEnv marks the child process of RemoveAtExit: the test binary run
// again, which does the removals and exits before any test runs. Its value
// is the child's record folder.
const atExitEnv = "JVMUP_TESTCACHE_AT_EXIT"

// entriesFile is the file in a record folder that lists what its test
// process registered, one JSON atExitEntry a line.
const entriesFile = "entries"

func init() {
	rec := os.Getenv(atExitEnv)
	if rec == "" {
		return
	}
	// Ctrl-C reaches the whole process group: the child outlives the test
	// process it waits for.
	signal.Ignore(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	runChild(rec, os.Stdin, time.Second)
	os.Exit(0)
}

// runChild is the child of RemoveAtExit: it removes what its test process
// registers on in (removeAfter), sweeps the other records next to rec, and
// removes rec. Only a record it can hold, in a folder of this user's
// (atExitName), is swept next to and removed: atExitEnv names it.
func runChild(rec string, in io.Reader, pause time.Duration) {
	var held *os.File
	if filepath.IsAbs(rec) && filepath.Base(filepath.Dir(rec)) == atExitName && ownFolder(filepath.Dir(rec)) == nil {
		// While the child holds the record, a sweep leaves it alone.
		held, _ = holdRecord(filepath.Join(rec, entriesFile), os.O_RDONLY)
	}
	swept := make(chan struct{})
	go func() {
		if held != nil {
			sweep(filepath.Dir(rec), rec, time.Now())
		}
		close(swept)
	}()
	removeAfter(in, pause)
	<-swept
	if held == nil {
		return
	}
	held.Close()
	// On Windows the copy of the test binary this child runs stays: the
	// test process removes it after StopAtExit, else the next sweep.
	os.RemoveAll(rec)
}

// atExitEntry is what RemoveAtExit sends its child: the matches of Pattern
// in Dir. StopAtExit sends Done: the tests' cleanups have run.
type atExitEntry struct {
	Dir, Pattern string
	Done         bool `json:",omitempty"`
}

var atExit struct {
	sync.Mutex
	w   *os.File // the pipe to the child
	rec string   // the record folder
	f   *os.File // its entries file, held
	cmd *exec.Cmd
}

// atExitBase is the folder of this user's test processes' record folders,
// in the temp folder the process started with: a test that points TMPDIR at
// a folder of its own, removed at its end, may make the first registration.
var atExitBase = func() string { return filepath.Join(startTemp, atExitName) }

var startTemp = os.TempDir()

// atExitName is per user: the temp folder may be shared (/tmp).
var atExitName = func() string {
	if uid := os.Getuid(); uid >= 0 {
		return fmt.Sprintf("jvmup-at-exit-%d", uid)
	}
	return "jvmup-at-exit"
}()

// copyTestBinary runs the child from a copy of the test binary in its record
// folder: on Windows a running program cannot be removed, and the child
// would keep go test from removing its work folder, where the test binary
// is, after a go test -timeout panic (#72).
var copyTestBinary = runtime.GOOS == "windows"

// sweepGrace is how old a record folder must be before a sweep looks at it:
// a test process makes the folder and then holds its entries file.
const sweepGrace = time.Minute

// lockFile is the file in the record folders' folder whose lock a sweep
// holds while it checks and removes a record's matches, and a registration
// while it writes to its record (#102).
const lockFile = ".lock"

// lockWait is how long lockBase waits for the lock: a sweep removing a large
// cache holds it a while.
var lockWait = 2 * time.Minute

// RemoveAtExit removes the matches of pattern (fs.Glob, slash-separated,
// "." for dir itself) in dir once this test process has ended, however it
// ends: a go test -timeout panic or a signal skips the tests' cleanups. A
// child process, started by the first call, holds the read end of a pipe
// whose write end only this process has; when the pipe closes (this process
// has ended, or StopAtExit was called) the child removes the matches, last
// registered first, and exits.
//
// What is registered is also written to a record folder of this process in
// the temp folder (atExitBase), held by this process and the child while
// they run. When both are killed (#72), the child of a later test process
// sweeps the records that nobody holds: it removes their matches, once, and
// then the records. It leaves a match that a record still held lists (#102):
// a fixed path, not a new temporary one, may be in use again. A sweep
// checks and removes under a lock that a registration also takes, so
// register a fixed path before using it.
func RemoveAtExit(dir, pattern string) error {
	if _, err := path.Match(pattern, ""); err != nil || !fs.ValidPath(pattern) {
		return fmt.Errorf("testcache: bad pattern %q", pattern)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	line, err := json.Marshal(atExitEntry{Dir: dir, Pattern: pattern})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	atExit.Lock()
	defer atExit.Unlock()
	if atExit.w == nil {
		if err := startAtExit(); err != nil {
			return fmt.Errorf("testcache: start the process that cleans up after this one: %w", err)
		}
	}
	_, err = atExit.w.Write(line)
	if atExit.f != nil {
		// Not while a sweep checks and removes: it would miss this entry.
		// Past lockWait (a sweep that hangs) the entry is written anyway.
		if unlock, ok := lockBase(filepath.Dir(atExit.rec)); ok {
			defer unlock()
		}
		if _, ferr := atExit.f.Write(line); ferr != nil {
			err = errors.Join(err, fmt.Errorf("testcache: %s is left if this process and the one that cleans up after it are both killed: %w", dir, ferr))
		}
	}
	return err
}

func startAtExit() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Without a record (its folder is not this user's own, or cannot be
	// made) the child still cleans up after this process, from the test
	// binary itself; only a later sweep cannot.
	rec, f := newRecord()
	if rec != "" && copyTestBinary {
		if copied, err := copyFile(exe, rec); err == nil {
			exe = copied
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		dropRecord(rec, f)
		return err
	}
	defer r.Close()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), atExitEnv+"="+cmp.Or(rec, noRecord))
	cmd.Stdin = r
	// No stdout or stderr: go test waits for every process that holds the
	// test binary's.
	if err := cmd.Start(); err != nil {
		w.Close()
		dropRecord(rec, f)
		return err
	}
	atExit.w, atExit.rec, atExit.f, atExit.cmd = w, rec, f, cmd
	return nil
}

// noRecord is the atExitEnv value of a child without a record.
const noRecord = "-"

// newRecord makes this process's record folder and holds its entries file;
// "" and nil when it cannot.
func newRecord() (string, *os.File) {
	base := atExitBase()
	if ownFolder(base) != nil {
		return "", nil
	}
	rec, err := os.MkdirTemp(base, "")
	if err != nil {
		return "", nil
	}
	f, err := holdRecord(filepath.Join(rec, entriesFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND)
	if err != nil {
		os.RemoveAll(rec)
		return "", nil
	}
	return rec, f
}

func dropRecord(rec string, f *os.File) {
	if f != nil {
		f.Close()
	}
	if rec != "" {
		os.RemoveAll(rec)
	}
}

// ownFolder makes dir, a folder only this user may write to, and checks
// that it is one: a sweep removes what the records in it list.
func ownFolder(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || !owned(dir, fi) {
		return fmt.Errorf("%s is not a folder of this user's only", dir)
	}
	return nil
}

// copyFile copies the program at src into dir, keeping its name.
func copyFile(src, dir string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	dst := filepath.Join(dir, filepath.Base(src))
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return dst, err
}

// StopAtExit does what RemoveAtExit registered now, when the tests have
// run, and waits for it.
func StopAtExit() {
	atExit.Lock()
	defer atExit.Unlock()
	if atExit.w == nil {
		return
	}
	if atExit.f != nil {
		atExit.f.Close()
	}
	atExit.w.Write([]byte(`{"Done":true}` + "\n"))
	atExit.w.Close()
	atExit.cmd.Wait()
	// The child removed the record, but on Windows not the copy it ran,
	// which Windows may hold a moment after the child has ended.
	for end := time.Now().Add(2 * time.Second); atExit.rec != "" && os.RemoveAll(atExit.rec) != nil && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	atExit.w, atExit.rec, atExit.f, atExit.cmd = nil, "", nil, nil
}

// removeAfter reads what to remove from r until it closes, then removes it
// (removeEntries).
func removeAfter(r io.Reader, pause time.Duration) {
	entries, done := readEntries(r)
	removeEntries(entries, done, pause, nil)
}

// readEntries reads atExitEntry lines until r closes or a line is not one
// (cut short by a kill); done reports whether one was Done.
func readEntries(r io.Reader) (entries []atExitEntry, done bool) {
	dec := json.NewDecoder(r)
	for {
		var e atExitEntry
		if dec.Decode(&e) != nil {
			return entries, done
		}
		if e.Done {
			done = true
			continue
		}
		entries = append(entries, e)
	}
}

// removeEntries removes the matches of entries, last registered first: a
// test's Mill daemons stop before the cache they use goes. After the tests'
// cleanups have run (done), once: what is left is what they could not
// remove either. Else the matches are removed again after each pause, for
// at least 4 pauses and up to 29 while some are left: a process that is
// ending may still hold them open, which Windows does not let go, or write
// them (a Mill daemon that was starting). A file held open for longer stays,
// on Windows: the tests' own temporary folders are then left in the temp
// folder. A match that inUse (nil: none) reports, asked just before its
// removal, stays; kept reports whether one did.
func removeEntries(entries []atExitEntry, done bool, pause time.Duration, inUse func(string) bool) (kept bool) {
	for pass := 1; ; pass++ {
		left := false
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			matches, _ := fs.Glob(os.DirFS(e.Dir), e.Pattern)
			for _, m := range matches {
				p := filepath.Join(e.Dir, filepath.FromSlash(m))
				if inUse != nil && inUse(p) {
					kept = true
					continue
				}
				left = true
				os.RemoveAll(p)
			}
		}
		if done || pass >= 30 || pass >= 5 && !left {
			return kept
		}
		time.Sleep(pause)
	}
}

// sweep removes the record folders in base, other than own, of test
// processes that have ended with their child (both killed): the matches of
// what they registered, once, and then the records. A record still held
// (also by another sweep), or made less than sweepGrace before now (its
// process may not hold it yet), is left alone; one without an entries file
// (its child could not remove the copy of the test binary it ran) is
// removed. An entries file that a sweep claimed but did not finish
// (entries.claimed-*) is claimed again.
//
// A path may be in use again (#102): a test process that registers a fixed
// path, not a new temporary one, may run while a record of an ended one
// lists the same path. So a match is left when it is, holds or lies in what
// a record this sweep did not claim lists (inUse): its own, one still held
// (also by another sweep) or made a moment ago. Its record then stays too,
// for a later sweep to finish once that path is no longer listed. A record's
// matches are checked and removed under the lock of base (lockBase), which
// a registration takes too: one made before its path is used is seen.
func sweep(base, own string, now time.Time) {
	type claim struct {
		rec  string
		f    *os.File
		list []atExitEntry
	}
	var claims []claim
	claimed := map[string]bool{}
	des, _ := os.ReadDir(base)
	for _, de := range des {
		rec := filepath.Join(base, de.Name())
		fi, err := os.Lstat(rec)
		if rec == own || err != nil || !fi.IsDir() || now.Sub(fi.ModTime()) < sweepGrace {
			continue
		}
		entries, _ := filepath.Glob(filepath.Join(rec, entriesFile+"*"))
		if len(entries) == 0 {
			os.RemoveAll(rec)
			continue
		}
		f, ok := claimRecord(entries[0])
		if !ok {
			continue
		}
		list, _ := readEntries(f)
		claims = append(claims, claim{rec, f, list})
		claimed[rec] = true
	}
	// Claimed records do not keep each other's matches: they all ended.
	listed := func(p string) bool { return inUse(base, claimed, p) }
	for i, c := range claims {
		unlock, ok := lockBase(base)
		if !ok {
			// The lock is stuck: waiting again for each record would hold
			// up the end of this test process. The records stay.
			for _, c := range claims[i:] {
				c.f.Close()
			}
			return
		}
		kept := removeEntries(c.list, true, 0, listed)
		unlock()
		if kept {
			c.f.Close()
			continue
		}
		// Under the claim: another sweep finds nothing left to claim (on
		// Windows the claimed file goes with the folder, below).
		os.Remove(c.f.Name())
		c.f.Close()
		os.RemoveAll(c.rec)
	}
}

// inUse reports whether removing p would remove something that a record in
// base, other than the claimed ones, lists: a match of its, a folder that
// holds one, or what one may match later. When the records or a path cannot
// be read in full, p counts as in use.
func inUse(base string, claimed map[string]bool, p string) bool {
	// RemoveAll removes a link, not what it leads to.
	parent, err := canonical(filepath.Dir(p))
	if err != nil {
		return true
	}
	p = filepath.Join(parent, filepath.Base(p))
	des, err := os.ReadDir(base)
	if err != nil {
		return true
	}
	for _, de := range des {
		rec := filepath.Join(base, de.Name())
		if claimed[rec] || !de.IsDir() {
			continue
		}
		files, err := os.ReadDir(rec)
		if errors.Is(err, fs.ErrNotExist) {
			// Removed since: its process has ended.
			continue
		}
		if err != nil {
			return true
		}
		for _, file := range files {
			if !strings.HasPrefix(file.Name(), entriesFile) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(rec, file.Name()))
			if errors.Is(err, fs.ErrNotExist) {
				// Claimed by another sweep, under a new name.
				continue
			}
			if err != nil {
				return true
			}
			list, _ := readEntries(bytes.NewReader(data))
			for _, e := range list {
				dirs, err := dirNames(e.Dir)
				if err != nil {
					return true
				}
				for _, dir := range dirs {
					if overlaps(p, dir, e.Pattern) {
						return true
					}
				}
			}
		}
	}
	return false
}

// dirNames are the names of dir to compare a path with: with links
// resolved, and, when dir is a link, the link's own (a record listing the
// same link removes the link).
func dirNames(dir string) ([]string, error) {
	resolved, err := canonical(dir)
	if err != nil {
		return nil, err
	}
	parent, err := canonical(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	return []string{resolved, filepath.Join(parent, filepath.Base(dir))}, nil
}

// foldCase is whether paths that differ only in case name the same file, as
// by default on Windows and macOS: compared folded, a path is kept rather
// than removed.
var foldCase = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

// overlaps reports whether p is dir, holds it, or is, holds or lies in what
// pattern (fs.Glob) may match in dir.
func overlaps(p, dir, pattern string) bool {
	fp, fdir := p, dir
	if foldCase {
		fp, fdir = strings.ToLower(p), strings.ToLower(dir)
	}
	if _, ok := under(fp, fdir); ok {
		return true
	}
	rel, ok := under(fdir, fp)
	if !ok {
		return false
	}
	if foldCase && len(rel) > 0 {
		// The names as p spells them.
		names := strings.Split(filepath.ToSlash(p), "/")
		rel = names[len(names)-len(rel):]
	}
	var elems []string
	if pattern != "." {
		elems = strings.Split(pattern, "/")
	}
	for i := 0; i < len(rel) && i < len(elems); i++ {
		if !match(elems[i], rel[i]) {
			return false
		}
	}
	return true
}

// match is path.Match, and with foldCase also true when the name matches
// with both folded one way: a pattern's character classes keep their
// meaning ([^A] matches a), and a name in another case still matches.
func match(pattern, name string) bool {
	if m, _ := path.Match(pattern, name); m || !foldCase {
		return m
	}
	lower, _ := path.Match(strings.ToLower(pattern), strings.ToLower(name))
	upper, _ := path.Match(strings.ToUpper(pattern), strings.ToUpper(name))
	return lower || upper
}

// under returns the names that lead from dir to p when p is dir or in it.
func under(dir, p string) ([]string, bool) {
	rel, err := filepath.Rel(dir, p)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, false
	}
	if rel == "." {
		return nil, true
	}
	return strings.Split(filepath.ToSlash(rel), "/"), true
}

// canonical is p with links resolved (/var is /private/var on macOS, long
// names for short ones on Windows), as far as it exists; an error when a
// part that exists cannot be read.
func canonical(p string) (string, error) {
	p = filepath.Clean(p)
	rest := ""
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest), nil
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}
