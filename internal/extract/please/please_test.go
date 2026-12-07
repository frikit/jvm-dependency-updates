package please

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func extractDir(t *testing.T, files map[string]string) *model.Project {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// render lists each module as name [repository IDs] and its dependencies.
func render(p *model.Project) string {
	var out []string
	for _, m := range p.Modules {
		var ids []string
		for _, r := range m.Repositories {
			ids = append(ids, r.ID)
		}
		out = append(out, m.Name+" ["+strings.Join(ids, ",")+"]")
		for _, d := range m.Dependencies {
			s := "  " + d.Group + ":" + d.Artifact + ":" + d.Version
			if d.Scope != "" {
				s += " " + d.Scope
			}
			if d.UncheckedReason != "" {
				s += " (" + d.UncheckedReason + ")"
			}
			out = append(out, s+" @"+strconv.Itoa(d.Source.Line))
		}
	}
	return strings.Join(out, "\n")
}

func TestMavenJar(t *testing.T) {
	p := extractDir(t, map[string]string{
		".plzconfig": "[please]\nversion = 17.37.0\n",
		"third_party/java/BUILD": `# Java deps
JUNIT = "4.13.2"
maven_jar(
    name = "junit",
    id = "junit:junit:" + JUNIT,
    test_only = True,
)
maven_jar(name = "guava", id = "com.google.guava:guava:33.0.0-jre:src", hash = "abc")
maven_jar(name = "lic", id = "org.ow2.asm:asm:9.6:src:BSD|MIT")
maven_jar(name = "aar", id = "com.example:lib:1.0@aar")
maven_jar("positional", "org.slf4j:slf4j-api:2.0.9")
maven_jar(name = "var", id = "com.example:x:%s" % X_VERSION)
maven_jar(name = "bad", id = "nope")
maven_jar(name = "own", id = "com.example:y:1", repository = "https://u:p@nexus.example.com/maven")
maven_jar(name = "two", id = "com.example:z:1", repository = ["https://a.example.com", "https://b.example.com"])
`,
		"plz-out/gen/BUILD": `maven_jar(name = "x", id = "skip:me:1")`,
		"app/BUILD.plz":     "maven_jar(name = 'x', id = 'a:b:1')\r\n",
	})
	want := `app/BUILD.plz [central,https://repo.maven.apache.org/maven2]
  a:b:1 @1
third_party/java/BUILD [central,https://repo.maven.apache.org/maven2]
  junit:junit:4.13.2 test @3
  com.google.guava:guava:33.0.0-jre @8
  org.ow2.asm:asm:9.6 @9
  com.example:lib:1.0 @10
  org.slf4j:slf4j-api:2.0.9 @11
  com.example:x:${X_VERSION} (unresolved name X_VERSION) @12
  :nope: (cannot parse Maven id) @13
third_party/java/BUILD (https://nexus.example.com/maven) [https://nexus.example.com/maven]
  com.example:y:1 @14
third_party/java/BUILD (https://a.example.com, https://b.example.com) [https://a.example.com,https://b.example.com]
  com.example:z:1 @15`
	if got := render(p); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestConfig(t *testing.T) {
	cases := []struct{ name, config, files, want string }{
		{"plugin repos", "[Plugin \"java\"]\nMavenRepo = https://nexus.example.com/maven ; comment\nMavenRepo = https://repo1.maven.org/maven2/\n", "BUILD",
			"BUILD [https://nexus.example.com/maven,central]"},
		{"legacy java section", "[java]\ndefaultmavenrepo = https://legacy.example.com/m2\n", "BUILD",
			"BUILD [https://legacy.example.com/m2]"},
		{"build file name", "[parse]\nbuildfilename = BUILD.build\n", "BUILD.build",
			"BUILD.build [central,https://repo.maven.apache.org/maven2]"},
	}
	for _, c := range cases {
		p := extractDir(t, map[string]string{".plzconfig": c.config, c.files: `maven_jar(name = "a", id = "a:b:1")`})
		if got := strings.SplitN(render(p), "\n", 2)[0]; got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{".plzconfig": "", "BUILD": "maven_jar(name = 'a', id = 'a:b:1'\n"}, "BUILD:1: '(' is never closed"},
		{map[string]string{".plzconfig": "[java\n"}, ".plzconfig:1: unterminated section header"},
		{map[string]string{".plzconfig": "", "BUILD": "java_library(name = 'x')"}, "no maven_jar rules found"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		write(t, dir, c.files)
		_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("got %v, want %s", err, c.want)
		}
	}
}

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"BUILD": ""})
	if (Extractor{}).Detect(dir) {
		t.Error("detected without .plzconfig")
	}
	write(t, dir, map[string]string{".plzconfig": ""})
	if !(Extractor{}).Detect(dir) {
		t.Error(".plzconfig not detected")
	}
}

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	p := extractDir(t, map[string]string{
		".plzconfig": "[Plugin \"java\"]\nMavenRepo = https://repo1.maven.org/maven2\n",
		"BUILD":      `maven_jar(name = "junit", id = "junit:junit:4.12")` + "\n" + `maven_jar(name = "own", id = "a:b:1", repository = REPO)`,
	})
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r != model.MavenCentral || g+":"+a != "junit:junit" {
			t.Errorf("unexpected lookup %s %s:%s", r.ID, g, a)
		}
		return []string{"4.12", "4.13.2"}, nil
	})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	if len(report.Errors) > 0 || len(report.Results) != 2 {
		t.Fatalf("report: %+v", report)
	}
	if r := report.Results[0]; r.Status != "outdated" || r.Minor != "4.13.2" {
		t.Errorf("junit: %+v", r)
	}
	if r := report.Results[1]; r.Status != "unchecked" || !strings.Contains(r.Reason, "repository could not be evaluated") {
		t.Errorf("own: %+v", r)
	}
}
