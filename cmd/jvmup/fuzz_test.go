package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzFlags runs jvmup check and export with any arguments, followed by
// --model and a model that needs no lookup. Nothing reaches the network or
// a build tool: arguments that are "--" or name a path are skipped, so a
// directory that would be exported is never one with a build. A value flag
// at the end can take --model as its value and leave "--model -" from the
// arguments, so stdin is empty. Whatever the flags, run exits 0, 2 or 3,
// writes nothing to stdout when it fails, and writes valid JSON when it
// writes JSON.
func FuzzFlags(f *testing.F) {
	m := `{"schemaVersion":1,"tool":"test","warnings":["w"],"modules":[{"name":"m","dependencies":[
	  {"group":"g","artifact":"a","version":"1","uncheckedReason":"project dependency"},
	  {"group":"g","artifact":"b","version":"1.+"},
	  {"group":"g","artifact":"c","version":"1","managedBy":"bom g:bom"}]}]}`
	null, err := os.Open(os.DevNull)
	if err != nil {
		f.Fatal(err)
	}
	saved := os.Stdin
	os.Stdin = null
	f.Cleanup(func() { os.Stdin = saved; null.Close() })
	path := filepath.Join(f.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(m), 0o600); err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{
		"", "--format\x00json", "--format=markdown\x00--show-current", "--strict", "--fail-on-updates\x00--strict",
		"--include\x00g:*,[", "--exclude=g:a", "-h", "--timeout\x001s\x00--concurrency=0", "--no-color\x00-v",
		"dir\x00--pre-release", "a\x00b", "--tool\x00sbt\x00--command\x00x", "--model\x00-", "--model\x00-\x00--include", "-format", "--=x", "---x",
	} {
		f.Add(false, s)
		f.Add(true, s)
	}
	f.Fuzz(func(t *testing.T, export bool, joined string) {
		args := strings.Split(joined, "\x00")
		for _, a := range args {
			if a == "--" || a == "." || a == ".." || strings.ContainsAny(a, `/\`) {
				t.Skip()
			}
		}
		sub := "check"
		if export {
			sub = "export"
		}
		full := append(append([]string{sub}, args...), "--model", path)
		var out, errOut bytes.Buffer
		code := run(full, &out, &errOut)
		switch code {
		case 0, 3:
			if out.Len() == 0 {
				t.Fatalf("%q: exit %d with no output: %s", full, code, errOut.String())
			}
		case 2:
			if out.Len() != 0 {
				t.Fatalf("%q: exit 2 with output %q", full, out.String())
			}
		default:
			t.Fatalf("%q: exit %d", full, code)
		}
		if bytes.HasPrefix(out.Bytes(), []byte("{")) && !json.Valid(out.Bytes()) {
			t.Fatalf("%q: invalid JSON %q", full, out.String())
		}
		if export && code == 3 {
			t.Fatalf("%q: export exited 3", full)
		}
	})
}
