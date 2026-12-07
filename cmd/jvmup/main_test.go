package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoServer serves maven-metadata.xml for a few coordinates.
func repoServer(t *testing.T) *httptest.Server {
	versions := map[string][]string{
		"/org/typelevel/cats-core_2.13/maven-metadata.xml": {"2.9.0", "2.9.1", "2.10.0", "3.0.0-RC1"},
		"/com/google/guava/guava/maven-metadata.xml":       {"32.0.0-jre", "32.0.1-android", "32.0.1-jre", "33.0.0-jre"},
		"/org/slf4j/slf4j-api/maven-metadata.xml":          {"1.7.36"},
		"/broken/lib/maven-metadata.xml":                   nil,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken/lib/maven-metadata.xml" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		vs, ok := versions[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "<metadata><versioning><versions>")
		for _, v := range vs {
			fmt.Fprintf(w, "<version>%s</version>", v)
		}
		fmt.Fprint(w, "</versions></versioning></metadata>")
	}))
	t.Cleanup(s.Close)
	return s
}

func writeModel(t *testing.T, repoURL string, extra string) string {
	t.Helper()
	m := `{"schemaVersion":1,"tool":"test","modules":[{"name":"core",
	  "repositories":[{"id":"local","url":"` + repoURL + `/"}],
	  "dependencies":[
	    {"group":"org.typelevel","artifact":"cats-core_2.13","name":"cats-core","version":"2.9.0"},
	    {"group":"com.google.guava","artifact":"guava","version":"32.0.0-jre"},
	    {"group":"org.slf4j","artifact":"slf4j-api","version":"1.7.36"}` + extra + `]}]}`
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckModelText(t *testing.T) {
	s := repoServer(t)
	path := writeModel(t, s.URL, "")
	var out, errOut bytes.Buffer
	code := run([]string{"check", "--model", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	text := out.String()
	for _, want := range []string{"org.typelevel:cats-core", "2.9.1", "2.10.0", "33.0.0-jre"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"3.0.0-RC1", "android"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("output must not offer %q:\n%s", unwanted, text)
		}
	}
}

func TestExitCodes(t *testing.T) {
	s := repoServer(t)
	clean := writeModel(t, s.URL, "")
	broken := writeModel(t, s.URL, `,{"group":"broken","artifact":"lib","version":"1.0"}`)
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"--model", clean}, 0},
		{[]string{"--model", clean, "--fail-on-updates"}, 1},
		{[]string{"--model", broken}, 0},
		{[]string{"--model", broken, "--strict"}, 2},
		{[]string{"--model", broken, "--strict", "--fail-on-updates"}, 2},
		{[]string{"--model", clean, "--include", "org.slf4j:*", "--fail-on-updates"}, 0},
		{[]string{"--model", filepath.Join(t.TempDir(), "missing.json")}, 2},
		{[]string{t.TempDir()}, 2}, // no build found
	}
	for _, c := range cases {
		var out, errOut bytes.Buffer
		if got := run(c.args, &out, &errOut); got != c.want {
			t.Errorf("%v: exit %d, want %d\n%s%s", c.args, got, c.want, out.String(), errOut.String())
		}
	}
}

func TestJSONFormat(t *testing.T) {
	s := repoServer(t)
	path := writeModel(t, s.URL, "")
	var out, errOut bytes.Buffer
	if code := run([]string{"--model", path, "--format", "json"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out.String())
	}
}

func TestFlagsAfterDirectory(t *testing.T) {
	var out, errOut bytes.Buffer
	dir := t.TempDir()
	if code := run([]string{dir, "--tool", "nope"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), `unknown tool "nope"`) {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

func TestNoSupportedBuild(t *testing.T) {
	var out, errOut bytes.Buffer
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	code := run([]string{dir}, &out, &errOut)
	if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "no supported build found") || !strings.Contains(errOut.String(), "deps.edn") || !strings.Contains(errOut.String(), "nothing was checked") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

func TestToolWithoutItsBuild(t *testing.T) {
	for _, tool := range []string{"sbt", "mill", "gradle", "maven", "clojure"} {
		var out, errOut bytes.Buffer
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code := run([]string{"--tool", tool, dir}, &out, &errOut)
		if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "no "+tool+" build found") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tool, code, out.String(), errOut.String())
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: the folder was changed: %v", tool, entries)
		}
	}
}

func TestBuildFilesMatchExtractors(t *testing.T) {
	if len(buildFiles) != len(extractors) {
		t.Fatalf("%d build file entries for %d extractors", len(buildFiles), len(extractors))
	}
	for i, e := range extractors {
		if buildFiles[i].tool != e.Name() {
			t.Errorf("entry %d is %q, extractor is %q", i, buildFiles[i].tool, e.Name())
		}
	}
}

// Each warning is shown once: in the report for text and markdown, on stderr
// for JSON (which also has it in project.warnings) and for export.
func TestWarningsOnce(t *testing.T) {
	s := repoServer(t)
	path := filepath.Join(t.TempDir(), "model.json")
	m := `{"schemaVersion":1,"tool":"test","warnings":["build.mill: something odd"],"modules":[{"name":"core",
	  "repositories":[{"id":"local","url":"` + s.URL + `/"}],
	  "dependencies":[{"group":"org.slf4j","artifact":"slf4j-api","version":"1.7.36"}]}]}`
	if err := os.WriteFile(path, []byte(m), 0o644); err != nil {
		t.Fatal(err)
	}
	const warning = "build.mill: something odd"
	cases := []struct {
		args           []string
		stdout, stderr int
	}{
		{[]string{"--model", path}, 1, 0},
		{[]string{"--model", path, "--format", "text"}, 1, 0},
		{[]string{"--model", path, "--format", "markdown"}, 1, 0},
		{[]string{"--model", path, "--format", "json"}, 1, 1}, // stdout: project.warnings
		{[]string{"export", "--model", path}, 1, 1},           // stdout: the model's warnings
	}
	for _, c := range cases {
		var out, errOut bytes.Buffer
		if code := run(c.args, &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d: %s", c.args, code, errOut.String())
		}
		if got := strings.Count(out.String(), warning); got != c.stdout {
			t.Errorf("%v: warning %d times on stdout, want %d:\n%s", c.args, got, c.stdout, out.String())
		}
		if got := strings.Count(errOut.String(), warning); got != c.stderr {
			t.Errorf("%v: warning %d times on stderr, want %d:\n%s", c.args, got, c.stderr, errOut.String())
		}
	}
}
