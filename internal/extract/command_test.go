package extract

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as the program a batch file starts: with
// JVMUP_FAKE_ARGS set it writes its arguments there as JSON. With
// JVMUP_FAKE_TOOL it is a build tool.
func TestMain(m *testing.M) {
	if out := os.Getenv("JVMUP_FAKE_ARGS"); out != "" {
		data, _ := json.Marshal(os.Args[1:])
		if err := os.WriteFile(out, data, 0o600); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	switch os.Getenv("JVMUP_FAKE_TOOL") {
	case "detach":
		// A launcher that exits at once, leaving a child that holds its
		// output open.
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "JVMUP_FAKE_TOOL=sleep")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		os.WriteFile(os.Getenv("JVMUP_FAKE_PID"), []byte(strconv.Itoa(os.Getpid())+" "+strconv.Itoa(child.Process.Pid)), 0o600)
		os.Exit(0)
	case "sleep":
		time.Sleep(5 * time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestBatchCommandLine(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, `"C:\a b\x.bat"`},
		{[]string{"-q", ":help"}, `"C:\a b\x.bat" "-q" ":help"`},
		{[]string{`-Dout=C:\t d\m.json`}, `"C:\a b\x.bat" "-Dout=C:\t d\m.json"`},
		{[]string{"{a,b}", "x;y", ""}, `"C:\a b\x.bat" "{a,b}" "x;y" ""`},
		{[]string{`C:\dir\`}, `"C:\a b\x.bat" "C:\dir\\"`},
		{[]string{`R&D (1)`, `a^b|c<d>`}, `"C:\a b\x.bat" "R&D (1)" "a^b|c<d>"`},
		{[]string{`--f="\"C:/R&D x/f.sbt\""`}, `"C:\a b\x.bat" "--f=\"\\\"C:/R&D x/f.sbt\\\"\""`},
		{[]string{`jvmupExport C:\t d\model.json`}, `"C:\a b\x.bat" "jvmupExport C:\t d\model.json"`},
	} {
		got, err := batchCommandLine(`C:\a b\x.bat`, tc.args)
		if err != nil || got != tc.want {
			t.Errorf("%q: got %s, %v; want %s", tc.args, got, err, tc.want)
		}
	}
	for _, args := range [][]string{
		{"100%"},
		{"%PATH%"},
		{"a\nb"},
		{`a"&b`},
		{`x"|"y`},
	} {
		if got, err := batchCommandLine(`C:\x.bat`, args); err == nil {
			t.Errorf("%q: got %s, want an error", args, got)
		}
	}
}

func TestQuoteArg(t *testing.T) {
	for in, want := range map[string]string{
		``:        `""`,
		`a`:       `"a"`,
		`a b`:     `"a b"`,
		`a"b`:     `"a\"b"`,
		`a\"b`:    `"a\\\"b"`,
		`a\b`:     `"a\b"`,
		`a\\`:     `"a\\\\"`,
		`"\"q\""`: `"\"\\\"q\\\"\""`,
	} {
		if got := quoteArg(in); got != want {
			t.Errorf("quoteArg(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestCommandLeavesOtherProgramsAlone(t *testing.T) {
	dir := t.TempDir()
	cmd := Command(t.Context(), dir, os.Args[0], "a b", "c=d")
	if cmd.Err != nil || cmd.SysProcAttr != nil || cmd.Dir != dir || strings.Join(cmd.Args[1:], "|") != "a b|c=d" {
		t.Errorf("unexpected command: %+v", cmd)
	}
}

func TestTempDir(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := TempDir("jvmup-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if canonical, err := filepath.EvalSymlinks(dir); err != nil || canonical != dir {
		t.Errorf("TempDir %s, canonical %s (%v)", dir, canonical, err)
	}
	if !strings.HasPrefix(filepath.Base(dir), "jvmup-test-") {
		t.Errorf("TempDir %s", dir)
	}
}
