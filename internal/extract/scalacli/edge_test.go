package scalacli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestDirectiveEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		deps   []string
		repos  []string
		binary string
	}{
		{
			name: "empty settings, native without a version, unknown scopes and directives",
			files: map[string]string{"main.scala": `//> using scala
//> using platform native
//> using platform js
//> using dep org.scala-lang.modules::scala-xml::2.3.0
//> using compileOnly.dep org.example::macros:1.0
//> using scalafix.dep com.github.liancheng::organize-imports:0.6.0
//> using scalafix.dep org.example:plain-rule:1.0
//> using unknown.dep org.example::ignored:1.0
//>using dep org.example::no-space:1.0
//> usingdep org.example::ignored-three:1.0
//> using
// > using dep org.example::comment:1.0
//> using dep "org.example::quoted:1.0" org.example::"esc\"aped":1.0,
`},
			deps: []string{
				"org.scala-lang.modules:scala-xml_native0.5_3:2.3.0",
				"org.example:macros_3:1.0 scope=compileOnly",
				"com.github.liancheng:organize-imports_3:0.6.0 scope=scalafix unchecked=scalafix rule: the Scala suffix depends on scalafix",
				"org.example:plain-rule:1.0 scope=scalafix",
				// Pinned: no space is needed between //> and using.
				"org.example:no-space_3:1.0",
				"org.example:quoted_3:1.0",
				`org.example:esc"aped_3:1.0`,
			},
			repos:  []string{central},
			binary: "3",
		},
		{
			name: "toolkit forms and repositories by name",
			files: map[string]string{"project.scala": `//> using scala 2.13.16
//> using toolkit typelevel
//> using test.toolkit org.example:latest
//> using repositories clojars google bintray:foo bintray:org/repo ivy2Local
//> using repository clojars
`},
			deps: []string{
				"org.scala-lang:scala-library:2.13.16 kind=language",
				"org.typelevel:toolkit_2.13:default unchecked=toolkit version 'default' is fixed by the scala-cli release",
				"org.typelevel:toolkit-test_2.13:default scope=test unchecked=toolkit version 'default' is fixed by the scala-cli release",
				// latest.release is left to the check, which reports it as dynamic.
				"org.example:toolkit-test_2.13:latest.release scope=test",
			},
			repos: []string{central, "https://repo.clojars.org/", "https://dl.google.com/dl/android/maven2/",
				"https://dl.bintray.com/foo/maven/", "https://dl.bintray.com/org/repo/"},
			binary: "2.13",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, tc.files)
			m := p.Modules[0]
			equal(t, "dependencies", summaries(m), tc.deps)
			equal(t, "repositories", urls(m.Repositories), tc.repos)
			if m.ScalaBinaryVersion != tc.binary {
				t.Errorf("binary %q", m.ScalaBinaryVersion)
			}
		})
	}
}

// A file: repository is local and skipped without a warning; an Ivy one and
// an unknown one are warned about.
func TestRepositoryKinds(t *testing.T) {
	b := newBuild()
	src := &model.Source{File: "p.scala", Line: 2}
	for _, v := range []string{"file:///tmp/m2", "m2Local", "ivy:file:///x", "sftp://h/x", "jitpack", "jitpack"} {
		b.repository(v, src)
	}
	if len(b.repos) != 1 || b.repos[0].ID != "jitpack" || len(b.warnings) != 2 {
		t.Errorf("repos %+v, warnings %q", b.repos, b.warnings)
	}
}

func TestDetectEdgeCases(t *testing.T) {
	if (Extractor{}).Detect(filepath.Join(t.TempDir(), "missing")) {
		t.Error("detected a missing directory")
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.scala": "object A", "sub/b.scala": "//> using dep a::b:1\n", "notes.txt": "//> using dep a::b:1\n"})
	if (Extractor{}).Detect(dir) {
		t.Error("detected directives only below the directory or in other files")
	}
}

func TestExtractErrors(t *testing.T) {
	if _, err := (Extractor{}).Extract(context.Background(), filepath.Join(t.TempDir(), "missing"), extract.Options{}); err == nil {
		t.Error("no error for a missing directory")
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.scala": "//> using dep a::b:1\n"})
	if err := os.Mkdir(filepath.Join(dir, "dir.scala"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory named like a source is walked, not read.
	if p, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{}); err != nil || len(p.Modules[0].Dependencies) != 1 {
		t.Errorf("%+v, %v", p, err)
	}
	// Only settings: no dependencies, an empty list.
	p := extractDir(t, map[string]string{"project.scala": "//> using scala 3.3.4\n"})
	if deps := p.Modules[0].Dependencies; deps == nil {
		t.Error("nil dependencies")
	}
}

// A repository keeps its scheme as written (#120).
func TestRepositoryWrittenScheme(t *testing.T) {
	b := newBuild()
	b.repository("HTTP://repo.example/m2/", &model.Source{File: "p.scala", Line: 1})
	if len(b.repos) != 1 || b.repos[0].URL != "HTTP://repo.example/m2/" {
		t.Errorf("repos %+v", b.repos)
	}
}

// The directives scala-cli 1.20.0 reads (#287).
func TestDirectivesBeforeCode(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"header", "#!/usr/bin/env -S scala-cli shebang\n/* a block\n//> using dep block\n*/\n// a comment\n//> using dep a\n   //> using dep b\n\n/* c */ //> using dep behind\npackage x\n//> using dep late\nval s = \"\"\"\n//> using dep text\n\"\"\"\n", "6:a 7:b"},
		{"nested comment", "/* a /* b */\n//> using dep no\n*/\n//> using dep yes\n", "4:yes"},
		{"code behind a comment", "/* a */ package x\n//> using dep no\n", ""},
		{"exec header", "#!/bin/sh\nexec scala \"$0\"\n!#\n//> using dep yes\n", "4:yes"},
		{"open comment", "//> using dep yes\n/* a", "1:yes"},
		{"byte order mark and CRLF", "\ufeff//> using dep a\r\n//> using dep b\r\n", "1:a 2:b"},
		{"empty", "", ""},
	} {
		var got []string
		for _, d := range directives([]byte(tc.src)) {
			got = append(got, fmt.Sprintf("%d:%s", d.line, strings.Join(d.values, ",")))
		}
		if s := strings.Join(got, " "); s != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, s, tc.want)
		}
	}
}

// A generated source of more than 4 MiB is no error: its start is read
// (#284).
func TestLargeSource(t *testing.T) {
	p := extractDir(t, map[string]string{
		"project.scala": "//> using dep org.ex:a:1.0\n",
		"gen/Big.scala": "//> using dep org.ex:b:1.0\n" + strings.Repeat("// generated\n", 5<<20/13),
	})
	n := 0
	for _, m := range p.Modules {
		for _, d := range m.Dependencies {
			if d.Group == "org.ex" {
				n++
			}
		}
	}
	if n != 2 {
		t.Errorf("%d dependencies, want 2", n)
	}
}
