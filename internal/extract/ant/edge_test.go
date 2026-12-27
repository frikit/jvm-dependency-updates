package ant

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Ant build.xml forms the readers skip or warn about, and the ones they
// follow into other files.
func TestBuildXMLEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    map[string]string
		deps     []string
		warnings []string // substrings, in order
	}{
		{
			name: "properties: location, sub-build values ignored, $$ escape, unterminated reference",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <property name="v" location="1.0"/>
  <target name="t"><ant><property name="w" value="2.0"/></ant></target>
  <r:dependencies>
    <r:dependency coords="a:b:${v}"/>
    <r:dependency coords="a:c:${w}"/>
    <r:dependency groupId="a" artifactId="d" version="$${v}"/>
    <r:dependency groupId="a" artifactId="e" version="1$"/>
    <r:dependency groupId="a" artifactId="f" version="${v"/>
    <r:dependency groupId="a" artifactId="g" version="$v"/>
  </r:dependencies>
</project>`},
			deps: []string{"a:b:1.0", "a:c:${w} unchecked=unresolved property ${w}", "a:d:${v}", "a:e:1$", "a:f:${v", "a:g:$v"},
		},
		{
			name: "nested and recursive references",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <property name="major" value="2"/>
  <property name="v" value="${major}.1"/>
  <property name="loop" value="${loop}"/>
  <property name="half" value="${major}.${nope}"/>
  <r:dependencies>
    <r:dependency coords="a:b:${v}"/>
    <r:dependency coords="a:c:${loop}"/>
    <r:dependency coords="a:d:${half}"/>
  </r:dependencies>
</project>`},
			deps: []string{"a:b:2.1", "a:c:${loop} unchecked=unresolved property ${loop}", "a:d:2.${nope} unchecked=unresolved property ${nope}"},
		},
		{
			name: "imports: found, missing, optional, unresolved",
			files: map[string]string{
				"build.xml": `<project>
  <import file="common.xml"/>
  <import file="gone.xml"/>
  <import file="maybe.xml" optional="true"/>
  <include file="${nope}/x.xml"/>
  <import file="common.xml"/>
</project>`,
				"common.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant"><r:dependencies><r:dependency coords="a:b:1"/></r:dependencies></project>`,
			},
			deps:     []string{"a:b:1"},
			warnings: []string{"build.xml:3: imported file gone.xml not found", "build.xml:5: imported file ${nope}/x.xml not found"},
		},
		{
			name: "dependencies from a text file",
			files: map[string]string{
				"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <property name="list" value="deps.txt"/>
  <r:dependencies file="${list}"/>
  <r:dependencies file="missing.txt"/>
</project>`,
				"deps.txt": "# libraries\na:b:1\n\na:c:2:test  # trailing comment\na:d:3:jar:linux:runtime\n",
			},
			deps:     []string{"a:b:1", "a:c:2 scope=test", "a:d:3 scope=runtime"},
			warnings: []string{"dependencies file not found: "},
		},
		{
			name: "POMs are not read here",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <r:pom file="pom.xml" id="pom"/>
  <r:dependencies pomRef="pom"/>
  <r:dependency groupId="a" artifactId="b" version="1" id="single"/>
</project>`},
			deps:     []string{"a:b:1"},
			warnings: []string{"build.xml:2: dependencies in pom.xml are not read here", "build.xml:3: dependencies taken from a POM are not read here"},
		},
		{
			name: "repository references",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <r:remoterepo id="central" url="https://repo.maven.apache.org/maven2/"/>
  <r:remoterepo id="user@corp" url="https://nexus.example.com:8443/m2"/>
  <r:remoterepo id="corp" url="https://nexus.example.com:8443/m2/"/>
  <r:remoterepo id="local" url="file:///tmp/m2"/>
  <r:remoterepo id="later" url="https://later.example.com/"/>
  <r:remoterepos id="all"><r:remoterepo refid="central"/><r:remoterepo refid="user@corp"/><r:remoterepo refid="corp"/><r:remoterepo refid="local"/><r:remoterepos refid="all"/></r:remoterepos>
  <r:dependencies id="deps"><r:dependency coords="a:b:1"/></r:dependencies>
  <target name="t"><r:resolve dependenciesref="deps"><r:remoterepos refid="all"/><r:remoterepo refid="nope"/></r:resolve></target>
</project>`},
			deps:     []string{"a:b:1"},
			warnings: []string{`build.xml:9: repository reference "nope" not found`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, tc.files)
			var got []string
			for _, m := range p.Modules {
				got = append(got, summaries(m)...)
			}
			equal(t, "dependencies", got, tc.deps)
			if len(p.Warnings) != len(tc.warnings) {
				t.Fatalf("warnings %q, want %q", p.Warnings, tc.warnings)
			}
			for i, w := range tc.warnings {
				if !strings.Contains(p.Warnings[i], w) {
					t.Errorf("warning %q lacks %q", p.Warnings[i], w)
				}
			}
		})
	}
}

// Repositories of a resolve task: Maven Central by any of its URLs, an ID
// with userinfo replaced by the host, duplicates dropped, file: skipped.
func TestResolveRepositories(t *testing.T) {
	p := extractDir(t, map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <r:remoterepos id="all">
    <r:remoterepo id="c" url="http://repo1.maven.org/maven2"/>
    <r:remoterepo id="user@corp" url="https://nexus.example.com:8443/m2"/>
    <r:remoterepo id="corp" url="https://nexus.example.com:8443/m2/"/>
    <r:remoterepo id="local" url="file:///tmp/m2"/>
  </r:remoterepos>
  <r:dependencies id="deps"><r:dependency coords="a:b:1"/></r:dependencies>
  <target name="t"><r:resolve dependenciesref="deps"><r:remoterepos refid="all"/></r:resolve></target>
</project>`})
	var got []string
	for _, r := range p.Modules[0].Repositories {
		got = append(got, r.ID+" "+r.URL)
	}
	equal(t, "repositories", got, []string{"central " + model.MavenCentral.URL, "nexus.example.com:8443 https://nexus.example.com:8443/m2"})
	if len(p.Warnings) != 0 {
		t.Errorf("warnings %q", p.Warnings)
	}
}

// Ivy settings includes and resolvers jvmup cannot read are warned about.
func TestIvySettingsEdgeCases(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "abs.xml")
	write(t, dir, map[string]string{"abs.xml": `<ivysettings><resolvers><ibiblio name="abs" m2compatible="true" root="https://abs.example.com/m2/"/></resolvers></ivysettings>`})
	absURL := "file://" + filepath.ToSlash(abs)
	if !strings.HasPrefix(absURL, "file:///") {
		absURL = "file:///" + filepath.ToSlash(abs)
	}
	p := extractDir(t, map[string]string{
		"ivysettings.xml": `<ivysettings>
  <properties file="ivy.properties"/>
  <include url="https://example.com/ivysettings.xml"/>
  <include url="` + absURL + `"/>
  <include file="` + abs + `"/>
  <include file="${unset.dir}/more.xml"/>
  <include file="missing.xml"/>
  <include file="broken.xml"/>
  <resolvers>
    <ibiblio name="custom" m2compatible="true" pattern="[organisation]/[module]/[revision]/[artifact].[ext]"/>
    <ibiblio name="m2" m2compatible="true" pattern="[organisation]/[module]/[revision]/[artifact]-[revision](-[classifier]).[ext]" root="${repo.root}"/>
    <ibiblio name="bad" m2compatible="true" root="ftp://files.example.com/m2/"/>
    <ibiblio name="local" m2compatible="true" root="file:/tmp/m2/"/>
    <dual name="d"><filesystem name="fs"/></dual>
  </resolvers>
</ivysettings>`,
		"ivy.properties": "repo.root = https://props.example.com/m2/\n",
		"broken.xml":     "<ivysettings>",
		"ivy.xml":        `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`,
	})
	m := module(t, p, "ivy")
	equal(t, "repositories", urls(m.Repositories), []string{"https://abs.example.com/m2/", "https://props.example.com/m2/"})
	for i, want := range []string{
		"included Ivy settings https://example.com/ivysettings.xml were not read",
		"cannot read included Ivy settings ${unset.dir}/more.xml: unresolved ${unset.dir}",
		"included Ivy settings " + filepath.Join(filepath.Dir(m.Dependencies[0].Source.File), "missing.xml") + " not found",
		"broken.xml:1: ",
		`Ivy resolver "custom" uses a custom pattern`,
		`Ivy resolver "bad" has a root jvmup cannot use: ftp://files.example.com/m2/`,
		`Ivy resolver "fs" (filesystem) uses a layout jvmup cannot read`,
	} {
		if i >= len(p.Warnings) || !strings.Contains(p.Warnings[i], want) {
			t.Errorf("warning %d: want %q in %q", i, want, p.Warnings)
		}
	}
	if len(p.Warnings) != 7 {
		t.Errorf("%d warnings: %q", len(p.Warnings), p.Warnings)
	}
}

func TestReadErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"ivy.xml of another kind", map[string]string{"ivy.xml": "<project/>"}, "ivy.xml:1: expected <ivy-module>, found <project>"},
		{"unsupported encoding", map[string]string{"build.xml": `<?xml version="1.0" encoding="EBCDIC-US"?><project><dependencies/></project>`}, `unsupported encoding "EBCDIC-US"`},
		{"broken import", map[string]string{"build.xml": `<project><import file="other.xml"/><dependencies/></project>`, "other.xml": "<project>"}, "other.xml:1: "},
		{"no element", map[string]string{"build.xml": "<!-- <dependencies> -->"}, "build.xml: no XML element"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			_, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
	// A directory that does not exist.
	if _, err := (Extractor{}).Extract(context.Background(), filepath.Join(t.TempDir(), "none"), extract.Options{}); err == nil {
		t.Error("no error for a missing directory")
	}
	// An unreadable ivy.xml is an error, not an empty build.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "ivy.xml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{}); err == nil {
		t.Error("no error for an ivy.xml directory")
	}
}

func TestHelpers(t *testing.T) {
	for v, want := range map[string]bool{
		"": false, " ": false, "1.0": false, "latest.integration": true, "1.+": true, "*": true,
		"[1.0,2.0)": true, "]1.0,2.0[": true, "(,2.0]": true, "1.0-rc": false,
	} {
		if got := dynamicRevision(v); got != want {
			t.Errorf("dynamicRevision(%q) = %v", v, got)
		}
	}
	abs := filepath.Join(t.TempDir(), "a", "..", "b.xml")
	if got := resolvePath(filepath.Join("x", "build.xml"), abs); got != filepath.Clean(abs) {
		t.Errorf("resolvePath(abs) = %q", got)
	}
	if got := resolvePath(filepath.Join("x", "build.xml"), "c.xml"); got != filepath.Join("x", "c.xml") {
		t.Errorf("resolvePath(rel) = %q", got)
	}
	for label, want := range map[string]bool{"ISO-8859-1": true, "cp1252": true, "US-ASCII": true, "UTF-8": false, "utf-16": false} {
		if got := singleByte(label); got != want {
			t.Errorf("singleByte(%q) = %v", label, got)
		}
	}
	for _, tc := range []struct{ raw, goos, want string }{
		{"file:///C:/ivy/settings.xml", "windows", filepath.FromSlash("C:/ivy/settings.xml")},
		{"file:/C:/ivy/settings.xml", "windows", filepath.FromSlash("C:/ivy/settings.xml")},
		{"file:///home/me/settings.xml", "windows", filepath.FromSlash("/home/me/settings.xml")},
		{"file:///C:/ivy/settings.xml", "linux", filepath.FromSlash("/C:/ivy/settings.xml")},
		{"file:///home/me/settings.xml", "linux", filepath.FromSlash("/home/me/settings.xml")},
	} {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := fileURLPath(u, tc.goos); got != tc.want {
			t.Errorf("fileURLPath(%s, %s) = %q, want %q", tc.raw, tc.goos, got, tc.want)
		}
	}
	at := lineCounter([]byte("a\nb\nc"))
	for _, tc := range [][2]int{{0, 1}, {2, 2}, {1, 2}, {100, 3}} {
		if got := at(int64(tc[0])); got != tc[1] {
			t.Errorf("line at %d = %d, want %d", tc[0], got, tc[1])
		}
	}
}

// Properties that name each other several times stop growing (#284).
func TestPropertyGrowth(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<project xmlns:ivy="antlib:org.apache.ivy.ant"><property name="p0" value="xxxxxxxxxx"/>`)
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&b, `<property name="p%d" value="%s"/>`, i, strings.Repeat(fmt.Sprintf("${p%d}", i-1), 40))
	}
	b.WriteString(`<property name="v" value="1.0"/><target name="t">`)
	b.WriteString(`<ivy:cachepath inline="true" organisation="a" module="big" revision="${p9}"/>`)
	b.WriteString(`<ivy:cachepath inline="true" organisation="a" module="b" revision="${v}"/></target></project>`)
	start := time.Now()
	p := extractDir(t, map[string]string{"build.xml": b.String()})
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("took %v", took)
	}
	var got string
	for _, m := range p.Modules {
		got += strings.Join(summaries(m), "\n") + "\n"
	}
	if !strings.Contains(got, "a:b:1.0") || len(got) > 1<<20 {
		t.Errorf("%d bytes: %.300s", len(got), got)
	}
}

// Reading many targets, each with a dependency, does not work out again
// for each dependency what ran before (#284).
func TestManyTargets(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<project default="t59" xmlns:ivy="antlib:org.apache.ivy.ant">`)
	for i := range 60 {
		fmt.Fprintf(&b, `<target name="t%d" depends="t%d"><property name="v%d" value="1.%d"/>`, i, max(i-1, 0), i, i)
		if i == 0 {
			b.Reset()
			b.WriteString(`<project default="t59" xmlns:ivy="antlib:org.apache.ivy.ant"><target name="t0"><property name="v0" value="1.0"/>`)
		}
		for j := range 10 {
			fmt.Fprintf(&b, `<ivy:cachepath inline="true" organisation="a" module="m%d-%d" revision="${v%d}"/>`, i, j, i)
		}
		b.WriteString(`</target>`)
	}
	b.WriteString(`</project>`)
	start := time.Now()
	p := extractDir(t, map[string]string{"build.xml": b.String()})
	t.Log(time.Since(start))
	n, last := 0, ""
	for _, m := range p.Modules {
		for _, s := range summaries(m) {
			n++
			last = s
		}
	}
	if n != 600 || !strings.Contains(last, "a:m59-9:1.59") {
		t.Errorf("%d dependencies, last %q", n, last)
	}
}
