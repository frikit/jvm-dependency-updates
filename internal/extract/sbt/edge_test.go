package sbt

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestReadSbtVersion(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"plain", "sbt.version=1.10.0\n", "1.10.0"},
		{"spaces", "  sbt.version = 1.10.0  \n", "1.10.0"},
		{"colon", "sbt.version: 2.0.0\n", "2.0.0"},
		{"whitespace separator", "sbt.version 1.9.9\n", "1.9.9"},
		{"crlf", "# c\r\nsbt.version=1.9.9\r\n", "1.9.9"},
		{"last wins", "sbt.version=1.8.0\nsbt.version=1.9.9\n", "1.9.9"},
		{"commented out", "#sbt.version=1.9.9\n! sbt.version=1.8\n", ""},
		{"other keys only", "sbt.version.extra=1\nsbt.versions=2\n", ""},
		{"continued line", "sbt.version=1.\\\n  10.0\n", "1.10.0"},
		{"empty", "", ""},
		// java.util.Properties does not skip a byte order mark either.
		{"byte order mark", "\ufeffsbt.version=1.9.9\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "project"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "project", "build.properties"), []byte(tc.in), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := readSbtVersion(dir); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if got := (Extractor{}).Detect(dir); got != (tc.want != "") {
				t.Errorf("Detect = %v", got)
			}
		})
	}
	if got := readSbtVersion(t.TempDir()); got != "" {
		t.Errorf("no file: %q", got)
	}
}

func TestDetectBuildSbt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "build.sbt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !(Extractor{}).Detect(dir) || (Extractor{}).Name() != "sbt" {
		t.Error("build.sbt not detected")
	}
}

func TestExtractErrors(t *testing.T) {
	for _, tc := range []struct {
		name, mode, content, want string
	}{
		{"tool fails", "fail", "", "sbt export failed"},
		{"no model", "exit", "", "sbt export wrote no model"},
		{"bad json", "write", "{not json", "sbt export: bad JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := fakeTool(t, tc.mode, "jvmupExport ", tc.content)
			var log bytes.Buffer
			_, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if tc.mode == "fail" && (!strings.Contains(err.Error(), "late-message") || !strings.Contains(log.String(), "early-message")) {
				t.Errorf("log not kept: %v / %q", err, log.String())
			}
		})
	}
}

func TestExtractNoTempDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, missing)
	}
	if _, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{Command: "unused"}); err == nil {
		t.Fatal("no error without a temporary directory")
	}
}

func TestDepEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   rawDep
		want string
	}{
		{"artifact defaults to name", rawDep{Group: "g", Name: "n", Version: "1"}, "g:n:1 library compile none"},
		{"no version", rawDep{Group: "g", Name: "n"}, "g:n: library compile none unchecked=no version"},
		{"version placeholder", rawDep{Group: "g", Name: "n", Version: "$version"}, "g:n:$version library compile none unchecked=no version"},
		{"scala3 library", rawDep{Group: "org.scala-lang", Name: "scala3-library", Artifact: "scala3-library_3", Version: "3.3.4", CrossVersion: "binary"}, "org.scala-lang:scala3-library_3:3.3.4 language compile binary"},
		{"unknown cross version kept", rawDep{Group: "g", Name: "n", Version: "1", CrossVersion: "for3Use2_13"}, "g:n:1 library compile for3Use2_13"},
		{"plain attributes", rawDep{Group: "g", Name: "p", Version: "1", Attributes: map[string]string{"sbtVersion": "1.0", "scalaVersion": "2.12"}}, "g:p_2.12_1.0:1 plugin compile none ivy=p/scala_2.12/sbt_1.0"},
		{"only sbtVersion", rawDep{Group: "g", Name: "p", Version: "1", Attributes: map[string]string{"e:sbtVersion": "1.0"}}, "g:p:1 library compile none"},
		{"artifact differs from name", rawDep{Group: "g", Name: "p", Artifact: "p_2.12_1.0", Version: "1", Attributes: map[string]string{"e:sbtVersion": "1.0", "e:scalaVersion": "2.12"}}, "g:p_2.12_1.0:1 library compile none"},
		{"scope mapping", rawDep{Group: "g", Name: "n", Version: "1", Scope: "it,test"}, "g:n:1 library it none"},
	} {
		d := dep(tc.in, model.KindLibrary)
		got := d.Group + ":" + d.Artifact + ":" + d.Version + " " + d.Kind + " " + d.Scope + " " + d.CrossVersion
		if d.IvyModule != "" {
			got += " ivy=" + d.IvyModule
		}
		if d.UncheckedReason != "" {
			got += " unchecked=" + d.UncheckedReason
		}
		if got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestIsPlugin(t *testing.T) {
	for _, tc := range []struct {
		d    rawDep
		want bool
	}{
		{rawDep{Artifact: "sbt-x_sbt2_3"}, true},
		{rawDep{Artifact: "sbt-x_2.12_1.0"}, true},
		{rawDep{Artifact: "x", Attributes: map[string]string{"sbtVersion": "1.0"}}, true},
		{rawDep{Artifact: "circe-core_2.12"}, false},
	} {
		if got := isPlugin(tc.d); got != tc.want {
			t.Errorf("%+v: %v", tc.d, got)
		}
	}
}

func TestToModelEdgeCases(t *testing.T) {
	raw := &rawExport{
		Warnings: []string{"w"},
		Modules: []rawModule{{
			Name: "m", ScalaVersion: "3.3.4",
			Repositories: []rawRepo{{ID: "x", URL: ""}, {ID: "public", URL: "https://example.com/m2"}, {ID: "ivy", URL: "https://example.com/ivy", Layout: "ivy"}},
			CrossBuilds:  []rawCross{{ScalaVersion: "3.3.4"}, {ScalaVersion: ""}, {ScalaVersion: "2.13.16", ScalaBinaryVersion: "2.13"}},
		}},
	}
	p := toModel(filepath.FromSlash("/b"), raw)
	if p.ToolVersion != "" || len(p.Modules) != 1 || len(p.Warnings) != 1 {
		t.Fatalf("project %+v", p)
	}
	m := p.Modules[0]
	if len(m.Repositories) != 2 || m.Repositories[0].ID != "public" || m.Repositories[1].Layout != "ivy" {
		t.Errorf("repositories %+v", m.Repositories)
	}
	if len(m.CrossBuilds) != 1 || m.CrossBuilds[0].ScalaVersion != "2.13.16" || m.CrossBuilds[0].Dependencies == nil {
		t.Errorf("cross builds %+v", m.CrossBuilds)
	}
}

func TestTailBuffer(t *testing.T) {
	var b tailBuffer
	if b.Tail(3) != "" {
		t.Error("empty buffer")
	}
	b.WriteString("1\n2\n3\n4\n")
	if got := b.Tail(2); got != "3\n4" {
		t.Errorf("got %q", got)
	}
	if got := b.Tail(10); got != "1\n2\n3\n4" {
		t.Errorf("got %q", got)
	}
}
