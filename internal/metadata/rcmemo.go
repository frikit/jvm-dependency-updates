package metadata

import (
	"os"
	"slices"
	"sync"
	"time"
)

// rcMemoAfter is how long a read of the rc files must take for its result to be
// kept: a check asks for them more than a hundred times, which takes seconds
// when they source a file of some hundred lines or more (nvm.sh). Small files
// are read each time (#244).
var rcMemoAfter = time.Millisecond

// rcMemos are the results kept, the newest last.
var rcMemos struct {
	sync.Mutex
	list []rcMemo
}

// rcMemo is what readMavenrcOf read, and all it depends on.
type rcMemo struct {
	goos  string
	files []string
	// inputs are the variables of the environment and the files looked at.
	inputs *rcInputs
	rc     mavenrc
}

// rcInputs records what a read of the rc files looks at outside of them.
type rcInputs struct {
	env   map[string]rcEnvValue
	files map[string]os.FileInfo // nil when it cannot be looked at
}

type rcEnvValue struct {
	value string
	set   bool
}

// stat is os.Stat, recorded.
func (in *rcInputs) stat(file string) (os.FileInfo, error) {
	info, err := os.Stat(file)
	if in != nil {
		if _, ok := in.files[file]; !ok {
			in.files[file] = info
		}
	}
	return info, err
}

// lookup is lookupEnv, recorded.
func (in *rcInputs) lookup(lookupEnv func(string) (string, bool)) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, set := lookupEnv(name)
		in.env[name] = rcEnvValue{v, set}
		return v, set
	}
}

// same reports whether everything the read looked at is as it was.
func (in *rcInputs) same(lookupEnv func(string) (string, bool)) bool {
	for name, was := range in.env {
		if v, set := lookupEnv(name); v != was.value || set != was.set {
			return false
		}
	}
	for file, was := range in.files {
		is, err := os.Stat(file)
		if (err != nil) != (was == nil) {
			return false
		}
		if was != nil && (!os.SameFile(was, is) || was.Size() != is.Size() || was.Mode() != is.Mode() || !was.ModTime().Equal(is.ModTime())) {
			return false
		}
	}
	return true
}

// memoRC returns the result kept for the rc files files, or that of read, which
// it keeps when it took long. Nobody changes what a mavenrc holds once it is
// read.
func memoRC(goos string, config bool, files []string, lookupEnv func(string) (string, bool), read func(*rcInputs) mavenrc) mavenrc {
	rcMemos.Lock()
	list := slices.Clone(rcMemos.list)
	rcMemos.Unlock()
	for _, m := range slices.Backward(list) {
		if m.goos == goos && m.rc.config == config && slices.Equal(m.files, files) && m.inputs.same(lookupEnv) {
			return m.rc
		}
	}
	in := &rcInputs{env: map[string]rcEnvValue{}, files: map[string]os.FileInfo{}}
	start := time.Now()
	rc := read(in)
	// What is looked at from here on is no part of the read.
	rc.inputs = nil
	if rc.reads != nil {
		rc.reads.inputs = nil
	}
	if time.Since(start) < rcMemoAfter {
		return rc
	}
	rc.warnings, rc.sets, rc.secrets = slices.Clip(rc.warnings), slices.Clip(rc.sets), slices.Clip(rc.secrets)
	rc.undecided, rc.defining = slices.Clip(rc.undecided), slices.Clip(rc.defining)
	rcMemos.Lock()
	defer rcMemos.Unlock()
	rcMemos.list = append(rcMemos.list, rcMemo{goos, files, in, rc})
	if n := len(rcMemos.list); n > 8 {
		rcMemos.list = slices.Clone(rcMemos.list[n-8:])
	}
	return rc
}
