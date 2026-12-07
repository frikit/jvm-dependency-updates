package extract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A launcher batch file under a path with spaces forwards its arguments, as
// gradlew.bat, mvnw.cmd and mill.bat do with %*, to the test binary, which
// must receive each argument unchanged.
func TestCommandRunsBatchFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir with (spaces) & more")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "args out.json")
	t.Setenv("JVMUP_FAKE_ARGS", out)
	for _, name := range []string{"launcher.bat", "launcher.cmd"} {
		launcher := filepath.Join(dir, name)
		if err := os.WriteFile(launcher, []byte("@echo off\r\n\""+exe+"\" %*\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"-q", ":help"},
			{"-Dout=" + filepath.Join(dir, "model.json"), "-Dverbose"},
			{"--ticker", "false", "showNamed", "{a.mvnDeps,b.mvnDeps}"},
			{"x;y", "a,b", "k=v", "R&D (1)", "a^b|c<d>", `C:\trailing\`},
			{"--addPluginSbtFile=" + `"\"C:/R&D x/jvmup-inject.sbt\""`, "jvmupExport " + filepath.Join(dir, "model.json")},
		} {
			os.Remove(out)
			cmd := Command(t.Context(), "", launcher, args...)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s %q: %v\n%s", name, args, err, output)
				continue
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Errorf("%s %q: %v", name, args, err)
				continue
			}
			var got []string
			if err := json.Unmarshal(data, &got); err != nil || !slices.Equal(got, args) {
				t.Errorf("%s: got %q (%v), want %q", name, got, err, args)
			}
		}
	}
}

func TestCommandRejectsPercent(t *testing.T) {
	launcher := filepath.Join(t.TempDir(), "launcher.bat")
	if err := os.WriteFile(launcher, []byte("@echo off\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Command(t.Context(), "", launcher, "100%").Run(); err == nil {
		t.Error("ran with an argument cmd.exe would expand")
	}
}

// A batch file found on PATH ("mvn" for mvn.cmd) is wrapped as well.
func TestCommandFindsBatchFileOnPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "faketool.cmd"), []byte("@echo off\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	cmd := Command(t.Context(), "", "faketool", "a")
	if cmd.Err != nil || cmd.SysProcAttr == nil || cmd.SysProcAttr.CmdLine == "" {
		t.Fatalf("not wrapped: %+v", cmd)
	}
	if err := cmd.Run(); err != nil {
		t.Error(err)
	}
}

// --command .\launcher finds launcher.cmd in the build directory, not in the
// working directory of jvmup, and wraps it.
func TestCommandFindsRelativeBatchFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "build dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "launcher.cmd"), []byte("@echo off\r\n\""+exe+"\" %*\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "args.json")
	t.Setenv("JVMUP_FAKE_ARGS", out)
	cmd := Command(t.Context(), dir, `.\launcher`, "k=v", "a b")
	if cmd.SysProcAttr == nil {
		t.Fatalf("not wrapped: %+v", cmd)
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(data, &got); err != nil || !slices.Equal(got, []string{"k=v", "a b"}) {
		t.Errorf("got %q (%v)", got, err)
	}
}
