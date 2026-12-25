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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	signal.Ignore(childIgnores...)
	runChild(rec, os.Getenv(legacyEnv), os.Stdin, time.Second)
	os.Exit(0)
}

// runChild is the child of RemoveAtExit: it removes what its test process
// registers on in, sweeps the other records next to rec, those of ended
// test processes in legacy (a folder of records that older test binaries
// kept, or "") moved there first (adoptLegacy), and removes rec.
// Only a record in a folder of this user's (atExitName) is swept next to and
// removed: atExitEnv names it. With one, what another running test
// process's record lists stays (removeOwn); without one, all that was
// registered goes (removeAfter).
func runChild(rec, legacy string, in io.Reader, pause time.Duration) {
	base := filepath.Dir(rec)
	if !filepath.IsAbs(rec) || filepath.Base(base) != atExitName || ownFolder(base) != nil {
		removeAfter(in, pause)
		return
	}
	if legacy != "" && !prepareLegacy(legacy) {
		legacy = ""
	}
	bases := recordBases(base, legacy)
	// While the child holds the record, a sweep leaves it alone. On Windows
	// a moment's look at it (openElsewhere) keeps it from being opened. When
	// it cannot be held, the child still removes under a claim, with the
	// check of live records (#133).
	var held *os.File
	for end := time.Now().Add(time.Second); ; time.Sleep(20 * time.Millisecond) {
		var err error
		if held, err = holdStart(filepath.Join(rec, entriesFile)); err == nil || time.Now().After(end) {
			break
		}
	}
	swept := make(chan struct{})
	go func() {
		now := time.Now()
		if legacy != "" && legacy != base {
			adoptLegacy(legacy, base, now)
		}
		sweep(bases, rec, now)
		close(swept)
	}()
	entries, done := readEntries(in)
	if held != nil {
		held.Close()
	}
	// On Windows the copy of the test binary this child runs stays: the test
	// process removes it after StopAtExit, else the next sweep.
	removeOwn(bases, rec, entries, done, pause)
	<-swept
}

// holdStart holds the child's own record at its start (holdRecord); tests
// replace it.
var holdStart = func(path string) (*os.File, error) { return holdRecord(path, os.O_RDONLY) }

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
	exe string // the copy of the test binary the child runs, if any
}

// atExitBase is the folder of this user's test processes' record folders,
// in the user cache folder the process started with (the temp folder
// without one): the same for test processes started with different temp
// folders, so a sweep sees every record that may list a path in use (#116),
// and the same when a test points HOME or TMPDIR at a folder of its own,
// removed at its end, before the first registration.
var atExitBase = func() string { return filepath.Join(startBase, atExitName) }

// startBase is the folder atExitBase is in.
var startBase = func() string {
	if dir, err := os.UserCacheDir(); err == nil {
		return dir
	}
	return os.TempDir()
}()

// legacyBase is where test binaries before #116 kept their records: in the
// temp folder the process started with. The child moves the records of
// ended test processes there into its own folder, which its sweep then
// removes as its own (#133), records held there keep what they list, and
// its lock is taken for each removal (legacyLock, #146). It may be
// atExitBase (no user cache folder): its records are then those of base,
// and its lock is still taken.
var legacyBase = func() string { return filepath.Join(startTemp, atExitName) }

// startTemp is the temp folder the process started with.
var startTemp = os.TempDir()

// legacyEnv is the environment variable that names legacyBase for the
// child, "" for none.
const legacyEnv = "JVMUP_TESTCACHE_LEGACY"

// lockFile is the file in legacyBase whose lock test binaries of #102
// take while they write to their record, and their sweeps while they check
// and remove a record's matches. A removal here checks and removes under it
// too (legacyLock): such a binary waits for nothing else, and would not
// see a path it registers meanwhile go (#146). Those of #72 take no lock
// and wait for nothing: what they register is protected by nothing.
const lockFile = ".lock"

// legacyLockWait is how long a removal waits for the lock of legacyBase,
// which a sweep of a #102 binary holds while it removes a record's matches;
// past it the match is kept, and later removals of the process try the lock
// only once.
var legacyLockWait = 2 * time.Minute

// legacyLockStuck is set once a wait for the lock of legacyBase has failed.
var legacyLockStuck atomic.Bool

// lockBase takes the lock of the folder of records base (lockFile), waiting
// up to legacyLockWait; unlock releases it. A folder that is no longer
// there needs none: no record in it can list a path.
func lockBase(base string) (unlock func(), ok bool) {
	end := time.Now().Add(legacyLockWait)
	for {
		unlock, ok, err := lockFileNow(filepath.Join(base, lockFile))
		if ok {
			return unlock, true
		}
		if errors.Is(err, fs.ErrNotExist) {
			return func() {}, true
		}
		if err != nil || legacyLockStuck.Load() || time.Now().After(end) {
			legacyLockStuck.Store(true)
			return nil, false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// legacyLock is how a removal that bases may count takes the lock of their
// old folder of records (bases[1], legacyBase), nil without one.
func legacyLock(bases []string) func() (func(), bool) {
	if len(bases) < 2 {
		return nil
	}
	return func() (func(), bool) { return lockBase(bases[1]) }
}

// prepareLegacy makes the old folder of records legacy when it is not there
// yet (ownFolder), so that its lock can be taken: a test binary of #102
// started later makes it and registers under that lock (#146); and reports
// whether it may be taken over (legacyFolder).
func prepareLegacy(legacy string) bool {
	if !filepath.IsAbs(legacy) || filepath.Base(legacy) != atExitName {
		return false
	}
	if _, err := os.Lstat(legacy); errors.Is(err, fs.ErrNotExist) && ownFolder(legacy) != nil {
		return false
	}
	return legacyFolder(legacy)
}

// legacyFolder reports whether the records in dir may be taken over as
// legacyBase: a folder named for this user's records, not a link, of this
// user's only. It is not made here (prepareLegacy), and it is never
// removed: in a temp folder others may write to (/tmp) another user could
// make one of the same name in its place.
func legacyFolder(dir string) bool {
	if !filepath.IsAbs(dir) || filepath.Base(dir) != atExitName {
		return false
	}
	fi, err := os.Lstat(dir)
	return err == nil && fi.IsDir() && owned(dir, fi)
}

// adoptLegacy moves the records of ended test processes in legacy into
// base: as sweep would claim them, under the claim each is written to a
// new record folder in base, aged past sweepGrace, and then removed. The
// sweep that follows claims and removes them in base, where every
// registration sees its claims, whatever temp folder its process started
// with; a claim in legacy, of one test process's temp folder, would be
// seen by few (#133). A record not moved stays for a later child.
func adoptLegacy(legacy, base string, now time.Time) {
	eachRecord(legacy, func(rec string) (busy bool) {
		fi, err := os.Lstat(rec)
		if err != nil || !fi.IsDir() || now.Sub(fi.ModTime()) < sweepGrace {
			return false
		}
		entries, err := entriesFiles(rec)
		if err != nil {
			return false
		}
		if len(entries) == 0 {
			removeRecord(rec)
			return false
		}
		f, ok := claimEntries(entries)
		if !ok {
			return true
		}
		if list, _ := readEntries(f); len(list) == 0 || adoptRecord(base, list, now) == nil {
			dropClaimed(f, rec)
		} else {
			f.Close()
		}
		return false
	})
}

// eachRecord calls claim for each entry of base, a folder of records, and
// again for up to lookWait for those it reports busy: whose entries file
// could not be claimed. A test process or its child holds it, another
// cleanup has claimed it, or one only looks at it this moment (recordHeld),
// which tells nothing: the record of an ended test process would stay for a
// later sweep (#199). A look is not told from a claim: except on Windows, it
// takes the same lock for a moment. The look may be this child's own, whose
// removals run beside its sweep (#243).
func eachRecord(base string, claim func(rec string) (busy bool)) {
	des, _ := readRecords(base)
	var busy []string
	for _, de := range des {
		if rec := filepath.Join(base, de.Name()); claim(rec) {
			busy = append(busy, rec)
		}
	}
	for end := time.Now().Add(lookWait); len(busy) > 0 && time.Now().Before(end); {
		tryPause(5 * time.Millisecond)
		busy = slices.DeleteFunc(busy, func(rec string) bool { return !claim(rec) })
	}
}

// lookWait is how long eachRecord tries again the records it could not
// claim, all of them together: a look takes no time, unless the process that
// looks is held up.
var lookWait = 100 * time.Millisecond

// readRecords is os.ReadDir for a folder of records or a record folder,
// which other cleanups read and remove meanwhile (readDirShared, lookAgain).
func readRecords(dir string) (des []fs.DirEntry, err error) {
	err = lookAgain(func() error {
		des, err = readDirShared(dir)
		return err
	})
	return des, err
}

// readRecord reads the entries file at path, as readRecords reads its folder.
func readRecord(path string) (data []byte, err error) {
	err = lookAgain(func() error {
		data, err = readShared(path)
		return err
	})
	return data, err
}

// lookAgain runs look, and again for up to deniedWait while it fails with
// anything but fs.ErrNotExist: Windows denies access to a file or folder
// from the moment it is marked for removal until it is gone. Taken for an
// error, that would make every path count as in use (inUse), and a sweep
// hand over a record whose paths nothing uses (#199).
func lookAgain(look func() error) error {
	for end := time.Now().Add(deniedWait); ; tryPause(5 * time.Millisecond) {
		if err := look(); err == nil || errors.Is(err, fs.ErrNotExist) || !time.Now().Before(end) {
			return err
		}
	}
}

// deniedWait is how long lookAgain tries: not at all but on Windows, where
// only what is denied for good takes as long.
var deniedWait = func() time.Duration {
	if runtime.GOOS == "windows" {
		return 200 * time.Millisecond
	}
	return 0
}()

// adoptRecord writes a record folder in base that lists list, as old as an
// ended test process's.
func adoptRecord(base string, list []atExitEntry, now time.Time) error {
	rec, err := os.MkdirTemp(base, "")
	if err != nil {
		return err
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	for _, e := range list {
		enc.Encode(e)
	}
	old := now.Add(-2 * sweepGrace)
	if err = os.WriteFile(filepath.Join(rec, entriesFile), data.Bytes(), 0o600); err == nil {
		err = os.Chtimes(rec, old, old)
	}
	if err != nil {
		removeRecord(rec)
	}
	return err
}

// recordBases are the folders of records to look at: base, and legacy when
// there is one, also when it is base: its lock is taken (legacyLock).
func recordBases(base, legacy string) []string {
	if legacy == "" {
		return []string{base}
	}
	return []string{base, legacy}
}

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

// claimWait is how long a registration waits for a cleanup that may remove
// the same path (waitClaims): one removing a large cache takes a while.
var claimWait = 2 * time.Minute

// claimOwnWait is how long a child tries to claim its own record while
// others look at it a moment (claimOwn).
var claimOwnWait = 5 * time.Second

// RemoveAtExit removes the matches of pattern (fs.Glob, slash-separated,
// "." for dir itself) in dir once this test process has ended, however it
// ends: a go test -timeout panic or a signal skips the tests' cleanups. A
// child process, started by the first call, holds the read end of a pipe
// whose write end only this process has; when the pipe closes (this process
// has ended, or StopAtExit was called) the child removes the matches, last
// registered first, and exits.
//
// What is registered is also written to a record folder of this process in
// the user cache folder (atExitBase), held by this process and the child
// while they run. When both are killed (#72), the child of a later test
// process sweeps the records that nobody holds: it removes their matches,
// once, and then the records. A fixed path, not a new temporary one, may be
// in use by two test processes, or again (#102): the child and a sweep
// leave a match that a record still held lists (#116), each under a claim
// of the record whose matches it removes. A registration waits for a claim
// that may remove its path, so register a fixed path before using it.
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
	if atExit.w == nil {
		if err := startAtExit(); err != nil {
			atExit.Unlock()
			return fmt.Errorf("testcache: start the process that cleans up after this one: %w", err)
		}
	}
	// The record first: the child removes only what it is sent, so what it
	// removes is in the record it claims.
	rec := ""
	if atExit.f != nil {
		rec = atExit.rec
		if _, ferr := atExit.f.Write(line); ferr != nil {
			err = fmt.Errorf("testcache: %s is left if this process and the one that cleans up after it are both killed: %w", dir, ferr)
			rec = ""
		}
	}
	_, werr := atExit.w.Write(line)
	atExit.Unlock()
	err = errors.Join(werr, err)
	if rec != "" {
		// Written first: a cleanup that claims a record from now on sees
		// this entry; one that claimed before may be removing the path.
		// Other registrations of this process do not wait meanwhile.
		err = errors.Join(err, waitClaims([]string{filepath.Dir(rec)}, rec, atExitEntry{Dir: dir, Pattern: pattern}))
	}
	return err
}

// waitClaims waits until no cleanup holds the claim of a record in bases,
// other than own, that lists what may overlap e's matches: it may have
// checked them before e was written, and be removing them. It waits up to
// claimWait, and once for each claim: one that outlasts it is stuck (a test
// run suspended mid-cleanup, say), and the error reports what it may still
// remove. Waiting for claims that list other paths would hold up every
// registration for a cleanup's slowest removal.
func waitClaims(bases []string, own string, e atExitEntry) error {
	for end := time.Now().Add(claimWait); ; time.Sleep(10 * time.Millisecond) {
		claims := overlappingClaims(bases, own, e)
		if len(claims) == 0 {
			return nil
		}
		stuckClaims.Lock()
		waited := !slices.ContainsFunc(claims, func(c string) bool { return !stuckClaims.m[c] })
		if waited || time.Now().After(end) {
			if stuckClaims.m == nil {
				stuckClaims.m = map[string]bool{}
			}
			for _, c := range claims {
				stuckClaims.m[c] = true
			}
			stuckClaims.Unlock()
			return fmt.Errorf("testcache: %s may still be removed by a cleanup that has not finished in %v (%s)", e.Dir, claimWait, strings.Join(claims, ", "))
		}
		stuckClaims.Unlock()
	}
}

// stuckClaims are the claims a registration waited claimWait for in vain:
// later registrations do not wait for them again.
var stuckClaims struct {
	sync.Mutex
	m map[string]bool
}

// overlappingClaims returns the entries files in bases, other than own's,
// whose claim a cleanup holds now and that list what may overlap e's
// matches (entriesOverlap). What cannot be read in full may be such a claim:
// the folder of records, a record folder, or an entries file.
func overlappingClaims(bases []string, own string, e atExitEntry) []string {
	var claims []string
	for _, base := range bases {
		claims = append(claims, baseClaims(base, own, e)...)
	}
	return claims
}

// baseClaims is overlappingClaims for the records in base.
func baseClaims(base, own string, e atExitEntry) []string {
	des, err := readRecords(base)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return []string{base}
	}
	var claims []string
	for _, de := range des {
		rec := filepath.Join(base, de.Name())
		if rec == own || !de.IsDir() {
			continue
		}
		files, err := readRecords(rec)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			claims = append(claims, rec)
			continue
		}
		for _, file := range files {
			name := filepath.Join(rec, file.Name())
			if !strings.HasPrefix(file.Name(), entriesFile) || !claimHeld(name) {
				continue
			}
			data, err := readRecord(name)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			list, _ := readEntries(bytes.NewReader(data))
			if err != nil || slices.ContainsFunc(list, func(t atExitEntry) bool { return entriesOverlap(e, t) }) {
				claims = append(claims, name)
			}
		}
	}
	return claims
}

// entriesOverlap reports whether a match of a may be, hold or lie in a
// match of b, now or later: compared by their folders and patterns, and by
// the matches there are now with links resolved (a match may be a link to
// a folder elsewhere). When a path cannot be read, they may.
func entriesOverlap(a, b atExitEntry) bool {
	as, err := dirNames(a.Dir)
	if err != nil {
		return true
	}
	bs, err := dirNames(b.Dir)
	if err != nil {
		return true
	}
	for _, x := range as {
		for _, y := range bs {
			if dirsOverlap(x, a.Pattern, y, b.Pattern) {
				return true
			}
		}
	}
	for _, pair := range [][2]atExitEntry{{a, b}, {b, a}} {
		listed, err := lists(pair[1])
		if err != nil {
			return true
		}
		ms, _ := fs.Glob(os.DirFS(pair[0].Dir), pair[0].Pattern)
		for _, m := range ms {
			if listed(filepath.Join(pair[0].Dir, filepath.FromSlash(m))) {
				return true
			}
		}
	}
	return false
}

// dirsOverlap reports whether what pattern pa may match in folder a and what
// pattern pb may match in folder b may be, hold or lie in each other. When a
// is or lies in b, its matches are the names that lead from b to a and then
// what pa matches; they and what pb matches are compared name by name from
// b, as far as both go: two names when equal, a name and a pattern's part
// when it matches, two parts with wildcards always (they may match the same
// name). So in one folder a and b do not overlap, a and a/b do (#133). The
// other way round likewise.
func dirsOverlap(a, pa, b, pb string) bool {
	if rel, ok := relNames(b, a); ok {
		return partsOverlap(append(nameParts(rel), patternParts(pa)...), patternParts(pb))
	}
	if rel, ok := relNames(a, b); ok {
		return partsOverlap(append(nameParts(rel), patternParts(pb)...), patternParts(pa))
	}
	return false
}

// part is a name in a path, or a part of a pattern between slashes; name
// when it matches only itself.
type part struct {
	s    string
	name bool
}

func nameParts(names []string) []part {
	parts := make([]part, len(names))
	for i, n := range names {
		parts[i] = part{n, true}
	}
	return parts
}

// patternParts are the parts of pattern, none for "."; a part without
// wildcards or escapes is a name.
func patternParts(pattern string) []part {
	if pattern == "." {
		return nil
	}
	var parts []part
	for _, s := range strings.Split(pattern, "/") {
		parts = append(parts, part{s, !strings.ContainsAny(s, `*?[\`)})
	}
	return parts
}

// partsOverlap reports whether paths x and y may lead along each other: each
// part may match the same name as the other's at its place, as far as both
// go.
func partsOverlap(x, y []part) bool {
	for i := 0; i < len(x) && i < len(y); i++ {
		if !sameName(x[i], y[i]) {
			return false
		}
	}
	return true
}

// sameName reports whether x and y may match the same name.
func sameName(x, y part) bool {
	switch {
	case x.name && y.name:
		return x.s == y.s || foldCase && strings.EqualFold(x.s, y.s)
	case x.name:
		return mayMatch(y.s, x.s)
	case y.name:
		return mayMatch(x.s, y.s)
	}
	return true
}

// mayMatch is match, and true for a pattern that is not one: a record may
// be cut short.
func mayMatch(pattern, name string) bool {
	if _, err := path.Match(pattern, ""); err != nil {
		return true
	}
	return match(pattern, name)
}

// relNames returns the names that lead from dir to p, as p spells them,
// when p is dir or lies in it; with foldCase compared folded.
func relNames(dir, p string) ([]string, bool) {
	fp, fdir := p, dir
	if foldCase {
		fp, fdir = strings.ToLower(p), strings.ToLower(dir)
	}
	rel, ok := under(fdir, fp)
	if !ok || !foldCase || len(rel) == 0 {
		return rel, ok
	}
	names := strings.Split(filepath.ToSlash(p), "/")
	return names[len(names)-len(rel):], true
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
	copied := ""
	if rec != "" && copyTestBinary {
		if c, err := copyFile(exe, rec); err == nil {
			exe, copied = c, c
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		dropRecord(rec, f)
		return err
	}
	defer r.Close()
	cmd := exec.Command(exe)
	cmd.Env = append(childEnv(os.Environ()), atExitEnv+"="+cmp.Or(rec, noRecord), legacyEnv+"="+legacyBase())
	cmd.Stdin = r
	// No stdout or stderr: go test waits for every process that holds the
	// test binary's.
	if err := cmd.Start(); err != nil {
		w.Close()
		dropRecord(rec, f)
		return err
	}
	atExit.w, atExit.rec, atExit.f, atExit.cmd, atExit.exe = w, rec, f, cmd, copied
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
		removeRecord(rec)
		return "", nil
	}
	return rec, f
}

func dropRecord(rec string, f *os.File) {
	if f != nil {
		f.Close()
	}
	if rec != "" {
		removeRecord(rec)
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
	// The child removed the record, unless it kept a path for a later
	// cleanup (one in use, or whose removal failed, #165), but on Windows
	// not the copy it ran, which Windows may hold a moment after the child
	// has ended.
	if atExit.exe != "" {
		for end := time.Now().Add(2 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if err := os.Remove(atExit.exe); err == nil || errors.Is(err, fs.ErrNotExist) || time.Now().After(end) {
				break
			}
		}
		removeEmpty(atExit.rec)
	}
	atExit.w, atExit.rec, atExit.f, atExit.cmd, atExit.exe = nil, "", nil, nil, ""
}

// removeAfter reads what to remove from r until it closes, then removes it
// (removeEntries).
func removeAfter(r io.Reader, pause time.Duration) {
	entries, done := readEntries(r)
	removeEntries(entries, done, pause)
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
// folder.
func removeEntries(entries []atExitEntry, done bool, pause time.Duration) {
	for pass := 1; ; pass++ {
		left, _ := removePass(entries, nil, nil)
		if lastPass(pass, done, left) {
			return
		}
		pauseFor(pause)
	}
}

func lastPass(pass int, done, left bool) bool {
	return done || pass >= 30 || pass >= 5 && !left
}

// pauseFor is time.Sleep, between two passes of a removal; tests replace it
// to do something then, whatever the speed of the machine (#199).
var pauseFor = time.Sleep

// removeAll is os.RemoveAll; tests replace it to hold a removal.
var removeAll = os.RemoveAll

// removePass removes the matches of entries once, last registered first,
// except those that inUse (nil: none) reports, asked just before each
// removal. It returns those it kept, in the order of removal: those, and
// those whose removal failed and that are still there (a file held open on
// Windows), so that a record handed over lists them for a later cleanup to
// try again (#165). left reports whether it tried to remove any. With lock,
// each is checked and removed under it (removeUnless).
func removePass(entries []atExitEntry, inUse func(string) bool, lock func() (func(), bool)) (left bool, kept []string) {
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		matches, _ := fs.Glob(os.DirFS(e.Dir), e.Pattern)
		for _, m := range matches {
			p := filepath.Join(e.Dir, filepath.FromSlash(m))
			k, tried := removeUnless(p, inUse, lock)
			if k {
				kept = append(kept, p)
			}
			left = left || tried
		}
	}
	return left, kept
}

// removeUnless removes p unless inUse (nil: none) reports it. kept reports
// whether p is still there: in use, or its removal failed; tried whether
// its removal was tried. With lock (legacyLock) both are done under it, and
// p is kept when it cannot be taken.
func removeUnless(p string, inUse func(string) bool, lock func() (func(), bool)) (kept, tried bool) {
	if lock != nil {
		unlock, ok := lock()
		if !ok {
			return true, false
		}
		defer unlock()
	}
	if inUse != nil && inUse(p) {
		return true, false
	}
	return removeAll(p) != nil && present(p), true
}

// present reports whether p is there, or whether that cannot be told.
func present(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, fs.ErrNotExist)
}

// removeOwn is removeEntries for a child with a record, rec in bases[0],
// once its test process has ended: two running test processes may share a
// fixed path (#116). It leaves a match that a record in bases a running
// test process or its child holds now lists (inUse), and checks and removes
// under a claim of rec, as a sweep does, so that a registration of an
// overlapping path made meanwhile waits (waitClaims); the claim is let go
// between passes. A record nobody holds, or that a cleanup has claimed,
// does not keep a match: its process has ended (two that share a path may
// end together), or it has just been made, and a registration made after
// the check waits for the claim. Then rec goes, unless a match was kept in
// the last pass or rec could not be claimed (a sweep has it): it stays for
// a later sweep. What rec lists is removed too.
//
// A match kept in the last pass is checked again, without the claim
// between checks, for up to keptWait (#133): the test process whose record
// kept it may be ending too, and its child, which then finds rec no longer
// held, removes the match. Only the matches kept are checked again: the
// others were removed, and what appears there now is not this child's to
// remove. Past keptWait the child hands rec over (handOver): it then lists
// only what is still kept, and a cleanup that ends later, such as the child
// of the test process that kept it, finishes it at once (#146). A match
// whose removal failed and that is still there (a file held open on
// Windows) is kept the same way: tried again, and then handed over for a
// later cleanup to try again, not dropped with rec (#165).
//
// A sweep may claim rec between passes and hand it over listing only what
// it kept (#156). A registration waits only for what a claimed record
// lists, so once the child finds rec handed over it removes only that: the
// matches rec lists now, and of those it kept, the ones rec still lists.
//
// Every child with a record ends by finishing the records handed over
// (sweepHanded), its own too: one that hands over first and checks after,
// and one that lets go of its record first and checks after, cannot both
// miss the other. Each match is checked and removed under the lock of the
// old folder of records (legacyLock), when bases has one.
func removeOwn(bases []string, rec string, entries []atExitEntry, done bool, pause time.Duration) {
	if !canClaim {
		removeEntries(entries, done, pause)
		os.RemoveAll(rec)
		return
	}
	defer sweepHanded(bases)
	listed := func(p string) bool {
		return inUse(bases, func(r, file string) bool { return r != rec && recordHeld(file) }, p)
	}
	lock := legacyLock(bases)
	var keptEnd time.Time
	var kept []string
	for pass := 1; ; pass++ {
		f, err := claimOwn(rec)
		if err != nil {
			return
		}
		if isHanded(f.Name()) {
			// A sweep handed rec over between passes, listing only what it
			// kept (#156): a registration waits only for what the claim
			// lists now, and the rest is no longer this child's to remove.
			list, _ := readEntries(f)
			entries = list
			kept = slices.DeleteFunc(kept, func(p string) bool { return !listedIn(list, p) })
		} else if pass == 1 {
			// The record is written before the child is sent an entry: it
			// lists one more when the test process ended in between.
			if list, _ := readEntries(f); len(list) > len(entries) {
				entries = list
			}
		}
		var left bool
		if keptEnd.IsZero() {
			left, kept = removePass(entries, listed, lock)
		} else {
			kept = removeKept(kept, listed, lock)
		}
		if !keptEnd.IsZero() || lastPass(pass, done, left) {
			if len(kept) == 0 {
				dropClaimed(f, rec)
				return
			}
			if keptEnd.IsZero() {
				keptEnd = time.Now().Add(keptWait)
			}
			if time.Now().After(keptEnd) {
				handOver(f, rec, kept)
				return
			}
			f.Close()
			pauseFor(keptPause)
			continue
		}
		f.Close()
		pauseFor(pause)
	}
}

// listedIn reports whether p is a match of an entry of list, as a record
// handed over lists it (handOver): in its folder, by its name.
func listedIn(list []atExitEntry, p string) bool {
	return slices.ContainsFunc(list, func(e atExitEntry) bool {
		return e.Dir == filepath.Dir(p) && match(e.Pattern, filepath.Base(p))
	})
}

// removeKept removes the paths of kept that are there and that inUse no
// longer reports, under lock (removeUnless), and returns those it keeps:
// those, and those whose removal failed again.
func removeKept(kept []string, inUse func(string) bool, lock func() (func(), bool)) []string {
	var still []string
	for _, p := range kept {
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if k, _ := removeUnless(p, inUse, lock); k {
			still = append(still, p)
		}
	}
	return still
}

// handedFile is the entries file of a record handed over (handOver): its
// test process has ended, and what it lists is only what the last removals
// of its matches kept, its child's or a sweep's (#156).
// Test binaries before #146 take it for an entries file like any other.
const handedFile = entriesFile + ".handed"

// lastClaim is the time in the last name claimedName gave.
var lastClaim atomic.Int64

// claimedName is a new name for the entries file at path once this process
// claims it: its name before any claim, the process and the time, which is
// later than in every name before. The clock alone does not do: on Windows
// it may stand still between the two claims of a record handed over twice,
// and the second file cannot take the name of the first, which is open
// (#220).
func claimedName(path string) string {
	for {
		last := lastClaim.Load()
		now := max(time.Now().UnixNano(), last+1)
		if lastClaim.CompareAndSwap(last, now) {
			return filepath.Join(filepath.Dir(path), fmt.Sprintf("%s.claimed-%d-%d", unclaimedName(filepath.Base(path)), os.Getpid(), now))
		}
	}
}

// unclaimedName is the name of an entries file before a cleanup claimed it
// under a new one (on Windows, claimRecord).
func unclaimedName(name string) string {
	if i := strings.Index(name, ".claimed-"); i >= 0 {
		return name[:i]
	}
	return name
}

// handedOver reports whether entries, the entries files of a record
// (entriesFiles), are of one handed over (handOver), also when a cleanup
// has claimed it, and when it has more than one handed file (#165).
func handedOver(entries []string) bool {
	return len(entries) > 0 && isHanded(entries[0])
}

// isHanded reports whether the entries file at path is a handed file
// (handOver), claimed or not.
func isHanded(path string) bool {
	return unclaimedName(filepath.Base(path)) == handedFile
}

// handOver ends removals that kept paths, a child's of its own record or a
// sweep's of an ended one, under the claim f of the record rec: rec comes
// to list only kept, in handedFile, and the entries file f goes. A cleanup
// finishes a record handed over without waiting sweepGrace (sweep), while
// a record not handed over may be of a child between its passes, which a
// removal of its record would end. A sweep may hand over the record of
// such a child, as it may remove one whose matches it removed all of: the
// child goes on, under a claim of the record handed over, with only what
// it lists now (removeOwn), and in the end removes the record or hands it
// over again listing what it keeps itself. When the list cannot be
// written, rec stays as it is, for a later sweep.
func handOver(f *os.File, rec string, kept []string) {
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	// kept is in the order of removal, last registered first: listed in
	// the order of registration, a later removal keeps that order.
	for _, p := range slices.Backward(kept) {
		enc.Encode(atExitEntry{Dir: filepath.Dir(p), Pattern: quoteMeta(filepath.Base(p))})
	}
	// Written whole under another name first: a cleanup reads the file
	// without the claim to see what it lists.
	tmp := filepath.Join(rec, ".handing")
	handed := filepath.Join(rec, handedFile)
	err := os.WriteFile(tmp, data.Bytes(), 0o600)
	if err == nil {
		err = os.Rename(tmp, handed)
	}
	if err != nil || f.Name() == handed {
		// Not written; or f, a record handed over before, was replaced.
		os.Remove(tmp)
		f.Close()
		return
	}
	// Windows removes a file only once it is closed: the claimed file is
	// then let go a moment before it goes, and a cleanup that claims it
	// meanwhile is a sweep of an ended record.
	os.Remove(f.Name())
	f.Close()
	os.Remove(f.Name())
}

// quoteMeta is name as a pattern that matches only name.
func quoteMeta(name string) string {
	var b strings.Builder
	for _, r := range name {
		if strings.ContainsRune(`*?[\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// keptWait is how long removeOwn checks a match kept in its last pass
// again, every keptPause.
var keptWait = 2 * time.Second

const keptPause = 50 * time.Millisecond

// claimOwn claims the entries file of the child's own record rec, as a
// sweep claims one (claimRecord), trying for up to claimOwnWait while a
// process looks at it a moment, or rec cannot be read; an error when it
// cannot, such as when a sweep has claimed it.
func claimOwn(rec string) (*os.File, error) {
	for end := time.Now().Add(claimOwnWait); ; time.Sleep(10 * time.Millisecond) {
		entries, err := entriesFiles(rec)
		if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
			return nil, fmt.Errorf("testcache: %s has no entries", rec)
		}
		if err == nil {
			if f, ok := claimEntries(entries); ok {
				return f, nil
			}
		}
		if time.Now().After(end) {
			return nil, fmt.Errorf("testcache: %s is held", rec)
		}
	}
}

// entriesFiles are the entries files in rec: entriesFile, or one a cleanup
// claimed under a new name. rec is read as it is, not as a pattern: the user
// cache folder may have [ in its name. Once rec has been handed over
// (handOver), only its handed file counts: the entries file it replaced
// stays when the cleanup that handed it over was killed before removing
// it, and lists what is no longer rec's (#156).
//
// A record may have more than one handed file (#165), on Windows, where a
// claim renames the file: a cleanup that hands over again a record handed
// over before writes a new handed file, and is killed before it removes
// the one it claimed. The newest comes first (newestFirst): what it lists
// is what is still rec's, and the others are stale (claimEntries).
//
// An error, when rec cannot be read, does not mean that it has none: a
// record without entries is removed (sweepRecords).
func entriesFiles(rec string) ([]string, error) {
	des, err := readRecords(rec)
	if err != nil {
		return nil, err
	}
	var files, handed []string
	for _, de := range des {
		if strings.HasPrefix(de.Name(), entriesFile) {
			files = append(files, filepath.Join(rec, de.Name()))
			if isHanded(de.Name()) {
				handed = append(handed, files[len(files)-1])
			}
		}
	}
	if len(handed) > 0 {
		return newestFirst(handed), nil
	}
	return files, nil
}

// newestFirst orders the handed files of a record newest first: by the
// time they were written, which a claim (a rename) keeps, and of two
// written at once the one not claimed first, as handOver writes that one
// last. One that cannot be read comes last.
func newestFirst(handed []string) []string {
	if len(handed) < 2 {
		return handed
	}
	written := map[string]time.Time{}
	for _, h := range handed {
		if fi, err := os.Lstat(h); err == nil {
			written[h] = fi.ModTime()
		}
	}
	slices.SortStableFunc(handed, func(a, b string) int {
		if c := written[b].Compare(written[a]); c != 0 {
			return c
		}
		return cmp.Compare(strings.Count(filepath.Base(a), ".claimed-"), strings.Count(filepath.Base(b), ".claimed-"))
	})
	return handed
}

// claimEntries claims a record by its entries files, entries
// (entriesFiles): the first, whose list counts, and then every other, a
// stale handed file, which it removes (#165). When one cannot be claimed,
// held or gone, it lets go of what it claimed and reports false: another
// cleanup has the record, or claimed (renamed, on Windows) one of its
// files since entries was read, such as the newest, which this claim may
// have taken for a stale one, and its order is out of date. On Windows
// the first then stays claimed but not held, for a later cleanup to claim
// again. A record not handed over has one entries file: only the first is
// claimed.
func claimEntries(entries []string) (*os.File, bool) {
	f, ok := claimRecord(entries[0])
	if !ok || !isHanded(entries[0]) {
		return f, ok
	}
	for _, stale := range entries[1:] {
		g, ok := claimRecord(stale)
		if !ok {
			f.Close()
			return nil, false
		}
		// Windows removes a file only once it is closed.
		os.Remove(g.Name())
		g.Close()
		os.Remove(g.Name())
	}
	return f, true
}

// sweep removes the record folders in bases[0], other than own, of test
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
// handed over listing only the matches kept (handOver, #156), for a later
// cleanup to finish once they are no longer listed. Records
// are claimed before any is checked, and a registration waits for a claim
// that may remove its path (waitClaims): one made before its path is used
// is seen. Nothing else waits for a sweep, which may take a while to remove
// a large cache (#116). It sweeps bases[0]; the records in all bases count
// (legacyBase, #133), and each match is checked and removed under the lock
// of the old folder of records (legacyLock, #146).
//
// A record handed over (handOver), whose child has ended, is swept however
// young: no test process will hold it.
func sweep(bases []string, own string, now time.Time) {
	sweepRecords(bases, own, now, false)
}

// sweepHanded is sweep for the records handed over only (#146).
// A record handed over that another cleanup has claimed is tried again
// for up to handedWait: that cleanup may have checked its paths while a
// test process that has ended since still listed them, and keep it.
func sweepHanded(bases []string) {
	for end := time.Now().Add(handedWait); sweepRecords(bases, "", time.Now(), true) && time.Now().Before(end); {
		pauseFor(20 * time.Millisecond)
	}
}

// handedWait is how long sweepHanded tries again a record handed over that
// another cleanup has claimed.
var handedWait = 5 * time.Second

// sweepRecords is sweep, of the records handed over only with handedOnly.
// contested reports whether, with handedOnly, one could not be claimed. A record
// that keeps a path is handed over, again for one handed over before,
// listing only what it keeps (handOver, #156): a match removed now and made
// again later is not its. What it keeps includes a match whose removal
// failed (removePass), which a later cleanup then tries again (#165): one
// that can never be removed keeps its record, and that of every other test
// process that registered it, with no age limit, each claimed and tried
// again by every cleanup that ends; removed by hand, the next cleanup
// removes the records. A record a sweep claims is of a test process
// that has ended, and its child has ended or is between passes (handOver).
func sweepRecords(bases []string, own string, now time.Time, handedOnly bool) (contested bool) {
	type claim struct {
		rec  string
		f    *os.File
		list []atExitEntry
	}
	var claims []claim
	claimed := map[string]bool{}
	for _, base := range bases[:1] {
		eachRecord(base, func(rec string) (busy bool) {
			fi, err := os.Lstat(rec)
			if rec == own || err != nil || !fi.IsDir() {
				return false
			}
			entries, err := entriesFiles(rec)
			if err != nil {
				return false
			}
			handed := handedOver(entries)
			if !handed && (handedOnly || now.Sub(fi.ModTime()) < sweepGrace) {
				return false
			}
			if len(entries) == 0 {
				removeRecord(rec)
				return false
			}
			f, ok := claimEntries(entries)
			if !ok {
				if handedOnly {
					// Tried again by sweepHanded.
					contested = true
					return false
				}
				return true
			}
			list, _ := readEntries(f)
			claims = append(claims, claim{rec, f, list})
			claimed[rec] = true
			return false
		})
	}
	// Claimed records do not keep each other's matches: they all ended.
	listed := func(p string) bool {
		return inUse(bases, func(rec, _ string) bool { return !claimed[rec] }, p)
	}
	lock := legacyLock(bases)
	for _, c := range claims {
		if _, kept := removePass(c.list, listed, lock); len(kept) > 0 {
			handOver(c.f, c.rec, kept)
			continue
		}
		dropClaimed(c.f, c.rec)
	}
	return contested
}

// dropClaimed removes the record rec, whose entries file f is claimed:
// under the claim, so that another cleanup finds nothing left to claim (on
// Windows the claimed file goes with the folder, after the claim).
func dropClaimed(f *os.File, rec string) {
	os.Remove(f.Name())
	f.Close()
	removeRecord(rec)
}

// removeRecord removes the record folder rec with what is in it, and its
// folder also when another cleanup reads it at that moment (removeEmpty).
func removeRecord(rec string) {
	if os.RemoveAll(rec) == nil {
		return
	}
	// os.RemoveAll may have stopped at the folder itself, before what is in
	// it: which of the two errors Windows gives for a folder that is open
	// decides that.
	des, _ := readRecords(rec)
	for _, de := range des {
		os.RemoveAll(filepath.Join(rec, de.Name()))
	}
	removeEmpty(rec)
}

// removeEmpty removes the record folder rec when it is empty, trying for up
// to emptyWait: Windows removes no folder that os.ReadDir has open, only
// what is in it (#199). The cleanups of test binaries before readDirShared
// read it that way to see what its record lists (inUse), and another program
// may have it open. A folder that
// is not empty is left at once: it holds the copy of the test binary its
// child runs, or a list that another cleanup has claimed or handed over. A
// folder left empty goes with a sweep after sweepGrace.
func removeEmpty(rec string) {
	for end := time.Now().Add(emptyWait); ; tryPause(5 * time.Millisecond) {
		if err := os.Remove(rec); err == nil || errors.Is(err, fs.ErrNotExist) || time.Now().After(end) {
			return
		}
		if des, err := readRecords(rec); err == nil && len(des) > 0 {
			return
		}
	}
}

// emptyWait is how long removeEmpty tries.
var emptyWait = 2 * time.Second

// tryPause is time.Sleep, between two tries of what another cleanup may be
// in the way of for a moment (removeEmpty, eachRecord, lookAgain); tests
// replace it, apart from pauseFor, whose pauses they count.
var tryPause = time.Sleep

// inUse reports whether removing p would remove something that a record in
// bases lists, of the entries files that count (rec, its folder, and file):
// a match of its, a folder that holds one, or what one may match later.
// When the records or a path cannot be read in full, p counts as in use;
// a folder of records after the first that is not there holds none
// (legacyBase).
func inUse(bases []string, counts func(rec, file string) bool, p string) bool {
	if _, err := pathNames(p); err != nil {
		return true
	}
	for i, base := range bases {
		des, err := readRecords(base)
		if i > 0 && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || baseInUse(base, des, counts, p) {
			return true
		}
	}
	return false
}

// baseInUse is inUse for the records in base, des.
func baseInUse(base string, des []fs.DirEntry, counts func(rec, file string) bool, p string) bool {
	for _, de := range des {
		rec := filepath.Join(base, de.Name())
		if !de.IsDir() {
			continue
		}
		files, err := readRecords(rec)
		if errors.Is(err, fs.ErrNotExist) {
			// Removed since: its process has ended.
			continue
		}
		if err != nil {
			return true
		}
		for _, file := range files {
			name := filepath.Join(rec, file.Name())
			if !strings.HasPrefix(file.Name(), entriesFile) || !counts(rec, name) {
				continue
			}
			data, err := readRecord(name)
			if errors.Is(err, fs.ErrNotExist) {
				// Claimed by another sweep, under a new name.
				continue
			}
			if err != nil {
				return true
			}
			list, _ := readEntries(bytes.NewReader(data))
			for _, e := range list {
				if listed, err := lists(e); err != nil || listed(p) {
					return true
				}
			}
		}
	}
	return false
}

// lists returns whether removing a path would remove something that e
// lists: a match of its, a folder that holds one, or what it may match
// later. Paths are compared as written and with links resolved (a link is
// what removing it takes, not what it leads to), and with the matches there
// are now, links in them resolved too. A path that cannot be read counts.
func lists(e atExitEntry) (func(p string) bool, error) {
	dirs, err := dirNames(e.Dir)
	if err != nil {
		return nil, err
	}
	var matches []string
	ms, _ := fs.Glob(os.DirFS(e.Dir), e.Pattern)
	for _, m := range ms {
		names, err := pathNames(filepath.Join(e.Dir, filepath.FromSlash(m)))
		if err != nil {
			return nil, err
		}
		matches = append(matches, names...)
	}
	return func(p string) bool {
		names, err := pathNames(p)
		if err != nil {
			return true
		}
		for _, name := range names {
			if slices.ContainsFunc(dirs, func(dir string) bool { return overlaps(name, dir, e.Pattern) }) ||
				slices.ContainsFunc(matches, func(m string) bool { return overlaps(name, m, ".") }) {
				return true
			}
		}
		return false
	}, nil
}

// pathNames are the names of p to compare: as written, and with the links
// that lead to it resolved, not p itself.
func pathNames(p string) ([]string, error) {
	parent, err := canonical(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	return []string{filepath.Clean(p), filepath.Join(parent, filepath.Base(p))}, nil
}

// dirNames are the names of dir to compare a path with: as written, with
// links resolved, and, when dir is a link, the link's own (a record listing
// the same link removes the link).
func dirNames(dir string) ([]string, error) {
	resolved, err := canonical(dir)
	if err != nil {
		return nil, err
	}
	parent, err := canonical(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	return []string{filepath.Clean(dir), resolved, filepath.Join(parent, filepath.Base(dir))}, nil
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
