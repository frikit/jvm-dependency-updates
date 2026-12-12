package extract

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestPropertyEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, data, value string
		line              int
		found             bool
	}{
		{"escapes", `key=a\tb\nc\rd\fe\:f\=g\\h\u00e9` + "\n", "a\tb\nc\rd\fe:f=g\\hé", 1, true},
		{"escaped trailing backslash pair then text", "key=a\\\\\\\n  b\n", `a\b`, 1, true},
		// Java drops a continuing backslash at the end of the text.
		{"continuation at end of file", "key=a\\", "a", 1, true},
		{"continuation over blank line", "key=a\\\n\nother=b\n", "a", 1, true},
		{"crlf continuation", "key=a\\\r\n  b\r\n", "ab", 1, true},
		{"leading whitespace and form feed", " \t\fkey=v\n", "v", 1, true},
		{"separator with spaces", "key \t=\t v \n", "v", 1, true},
		{"colon after whitespace", "key : v\n", "v", 1, true},
		{"second separator kept", "key==v\n", "=v", 1, true},
		{"value with separators", "key=a=b:c d\n", "a=b:c d", 1, true},
		{"unicode", "key=日本\n", "日本", 1, true},
		{"line of a continued key", "x=1\\\nkey=2\nkey=3\n", "3", 3, true},
		// A key alone on its line is present with an empty value, as in
		// java.util.Properties, and overrides an earlier value.
		{"key without separator", "key\n", "", 1, true},
		{"key without separator at end of file", "key=1\nkey", "", 2, true},
		{"key without separator, crlf", "key\r\n", "", 1, true},
		{"continued key alone", "ke\\\n  y\n", "", 1, true},
		{"longer key alone", "keys\n", "", 0, false},
		// java.util.Properties skips no byte order mark either: it is part
		// of the first key.
		{"byte order mark", "\ufeffkey=v\n", "", 0, false},
		{"empty", "", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, line, found := Property([]byte(tc.data), "key")
			if value != tc.value || line != tc.line || found != tc.found {
				t.Fatalf("got %q line %d found %v", value, line, found)
			}
		})
	}
}

func FuzzProperty(f *testing.F) {
	for _, s := range []string{
		"a=1\nkey=value\n", "key : https\\://host/x\r\n", "# c\nkey=one\\\n    two\n", "key=a\\\\\nother=b\n",
		"key=1\n!key=2\nkey=3\n", "key=\\u00e9\\t\\", "\ufeffkey\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		value, line, found := Property([]byte(data), "key")
		lines := strings.Count(data, "\n") + 1
		if found && (line < 1 || line > lines) || !found && (line != 0 || value != "") {
			t.Fatalf("got %q line %d found %v for %d lines", value, line, found, lines)
		}
	})
}

func TestScalafmtVersionEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, src, version string
		line               int
		ok                 bool
	}{
		{"unterminated quote", "version = \"3.8.3\n", "", 0, false},
		{"unterminated substitution", "version = ${X\n", "${X", 1, true},
		{"value then comma", "version = 3.8.3, maxColumn = 1\n", "3.8.3", 1, true},
		{"tab before value", "version\t=\t3.8.3\n", "3.8.3", 1, true},
		{"append is another key", "version += 1\n", "", 0, false},
		{"escaped quote keeps depth", "a = \"\\\"{\"\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"substitution brace not counted", "a = ${b}\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"unbalanced close resets depth", "}\n}\nversion = 3.8.3\n", "3.8.3", 3, true},
		{"brace in comment", "a = 1 # {\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"brace after slash comment", "a = 1 // {\nversion = 3.8.3\n", "3.8.3", 2, true},
		{"very long line", "version = " + strings.Repeat("9", 100000) + "\n", strings.Repeat("9", 100000), 1, true},
		// Questionable, pinned: a byte order mark hides the first key.
		{"byte order mark", "\ufeffversion = 3.8.3\n", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version, line, ok := scalafmtVersion(tc.src)
			if version != tc.version || line != tc.line || ok != tc.ok {
				t.Fatalf("got %.40q line %d ok %v", version, line, ok)
			}
		})
	}
}

func FuzzScalafmtVersion(f *testing.F) {
	for _, s := range []string{
		"version = \"3.8.3\"\nrunner.dialect = scala213\n",
		"fileOverride {\n  \"glob:**/*.sbt\" {\n    version = 2.7.5\n  }\n}\nversion = 3.8.3\n",
		"version = ${?SCALAFMT_VERSION}\n", "a = \"\\\"{\"\n// {\n}}\nversion: x # c\r\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		version, line, ok := scalafmtVersion(src)
		if ok && (line < 1 || line > strings.Count(src, "\n")+1) || !ok && (line != 0 || version != "") {
			t.Fatalf("got %q line %d ok %v", version, line, ok)
		}
		if strings.ContainsAny(version, "\n") {
			t.Fatalf("version %q spans lines", version)
		}
	})
}

func TestScalaBinaryAndArtifact(t *testing.T) {
	for in, want := range map[string]string{"": "", "3": "3", "3.3.4": "3", "2.13.16": "2.13", "2.12": "2.12", "2": "2", "2.13.0-RC1": "2.13", "30.1": "30.1"} {
		if got := ScalaBinary(in); got != want {
			t.Errorf("ScalaBinary(%q) = %q, want %q", in, got, want)
		}
	}
	for _, tc := range [][5]string{
		{"cats-core", "2.13.16", "binary", "", "cats-core_2.13"},
		{"semanticdb-scalac", "2.13.16", "full", "", "semanticdb-scalac_2.13.16"},
		{"cats-core", "3.3.4", "binary", "sjs1", "cats-core_sjs1_3"},
		{"guava", "3.3.4", "", "", "guava"},
		{"x", "", "binary", "", "x_"},
	} {
		if got := ScalaArtifact(tc[0], tc[1], tc[2], tc[3]); got != tc[4] {
			t.Errorf("ScalaArtifact%q = %q, want %q", tc[:4], got, tc[4])
		}
	}
}

func TestTempDirError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, missing)
	}
	if dir, err := TempDir("x-"); err == nil {
		t.Fatalf("created %s in a missing directory", dir)
	}
}

func TestComSpec(t *testing.T) {
	t.Setenv("ComSpec", filepath.FromSlash("/x/cmd.exe"))
	if got := comSpec(); got != filepath.FromSlash("/x/cmd.exe") {
		t.Errorf("got %q", got)
	}
	t.Setenv("ComSpec", "")
	t.Setenv("SystemRoot", filepath.FromSlash("/w"))
	if got := comSpec(); got != filepath.Join(filepath.FromSlash("/w"), "System32", "cmd.exe") {
		t.Errorf("got %q", got)
	}
}

// A relative launcher path is resolved in the build directory, not the
// working directory, so a batch file there is recognised.
func TestCommandRelativeLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("covered by the Windows tests, where the batch file is wrapped")
	}
	dir := t.TempDir()
	launcher := filepath.Join(dir, "mvnw.cmd")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := Command(t.Context(), dir, "./mvnw.cmd", "-v")
	if cmd.Path != launcher || cmd.Dir != dir || cmd.Err != nil {
		t.Errorf("path %q dir %q err %v", cmd.Path, cmd.Dir, cmd.Err)
	}
	// Not found in dir: left to exec, which reports it when started.
	cmd = Command(t.Context(), "", "./missing.cmd")
	if cmd.Path != "./missing.cmd" {
		t.Errorf("path %q", cmd.Path)
	}
}

func TestAddCredentials(t *testing.T) {
	p := &model.Project{}
	AddCredentials(p)
	if p.Build != nil {
		t.Fatal("no credentials must leave Build nil")
	}
	a := model.Credential{RepositoryID: "corp", Host: "repo.example.com", Username: "u", Password: "p", Source: "s"}
	b := a
	b.Password = "other"
	h := a
	h.Username, h.Password, h.Headers = "", "", map[string]string{"X-Token": "t"}
	h2 := h
	h2.Headers = map[string]string{"X-Token": "t"}
	AddCredentials(p, a, model.Credential{RepositoryID: "anon", Host: "repo.example.com"}, a, b, h)
	AddCredentials(p, a, h2)
	if want := []model.Credential{a, b, h}; !slices.EqualFunc(p.Build.Credentials, want, model.Credential.Equal) {
		t.Fatalf("credentials %v, want %v", p.Build.Credentials, want)
	}
}
