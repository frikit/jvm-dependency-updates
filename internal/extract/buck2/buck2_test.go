package buck2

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
			if d.UncheckedReason != "" {
				s += " (" + d.UncheckedReason + ")"
			}
			out = append(out, s+" @"+strconv.Itoa(d.Source.Line))
		}
	}
	return strings.Join(out, "\n")
}

func TestMvnURLs(t *testing.T) {
	p := extractDir(t, map[string]string{
		".buckconfig": "[cells]\nroot = .\n",
		"third-party/BUCK": `# third-party jars
GUAVA = "33.0.0-jre"
remote_file(
    name = "guava.jar",
    url = "mvn:com.google.guava:guava:jar:" + GUAVA,
    sha1 = "abc",
)
remote_file(name = "jetty-src", url = 'mvn:org.eclipse.jetty.aggregate:jetty-all:src:9.2.10.v20150310', sha1 = "x")
remote_file(name = "groovysh", url = "mvn:org.codehaus.groovy:groovy-groovysh:jar:indy:2.4.1", sha1 = "x")
http_file(name = "h", urls = ["mvn:com.example:h:jar:1.0", "https://mirror.example.com/h-1.0.jar"], sha256 = "x")
remote_jar(name = "j", url = "mvn:com.example:j:jar:%s" % J_VERSION)
remote_file(name = "plain", url = "https://example.com/tool.zip", sha1 = "x")
remote_file(name = "bad", url = "mvn:com.example:bad", sha1 = "x")
remote_file(name = "host", url = "mvn:https://maven-repo.com:org.eclipse.jetty:jetty-io:jar:9.4.0", sha1 = "x")
remote_file(name = "port", url = "mvn:https://user:pw@nexus.example.com:8443/repository/maven:com.example:p:jar:sources:2.0", sha1 = "x")
`,
		"buck-out/BUCK": `remote_file(name = "x", url = "mvn:skip:me:jar:1")`,
		"app/TARGETS":   "remote_file(name = 'x', url = 'mvn:a:b:jar:1')\r\n",
	})
	want := `app/TARGETS [central]
  a:b:1 @1
third-party/BUCK [central]
  com.google.guava:guava:33.0.0-jre @5
  org.eclipse.jetty.aggregate:jetty-all:9.2.10.v20150310 @8
  org.codehaus.groovy:groovy-groovysh:2.4.1 @9
  com.example:h:1.0 @10
  com.example:j:${J_VERSION} (unresolved name J_VERSION) @11
  :mvn:com.example:bad: (cannot parse mvn: URL) @13
third-party/BUCK (https://maven-repo.com) [https://maven-repo.com]
  org.eclipse.jetty:jetty-io:9.4.0 @14
third-party/BUCK (https://nexus.example.com:8443/repository/maven) [https://nexus.example.com:8443/repository/maven]
  com.example:p:2.0 @15`
	if got := render(p); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestConfig(t *testing.T) {
	build := `remote_file(name = "a", url = "mvn:a:b:jar:1")` + "\n" + `remote_file(name = "c", url = "mvn:https://other.example.com/m2:c:d:jar:1")`
	cases := []struct{ name, config, file, want string }{
		{"maven_repo", "[http]\n  maven_repo = https://nexus.example.com/maven\n", "BUCK",
			"BUCK [https://nexus.example.com/maven]\n  a:b:1 @1\nBUCK (https://other.example.com/m2) [https://other.example.com/m2]\n  c:d:1 @2"},
		{"override", "[http]\nmaven_repo_override = https://proxy.example.com/m2\n", "BUCK",
			"BUCK (https://proxy.example.com/m2) [https://proxy.example.com/m2]\n  a:b:1 @1\n  c:d:1 @2"},
		{"buildfile name", "[buildfile]\nname = BUILD\n", "BUILD",
			"BUILD [central]\n  a:b:1 @1\nBUILD (https://other.example.com/m2) [https://other.example.com/m2]\n  c:d:1 @2"},
	}
	for _, c := range cases {
		p := extractDir(t, map[string]string{".buckconfig": c.config, c.file: build})
		if got := render(p); got != c.want {
			t.Errorf("%s: got\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{".buckconfig": "", "BUCK": "remote_file(url = \"mvn:a:b:jar:1)\n"}, "BUCK:1: unterminated string"},
		{map[string]string{".buckconfig": "[http\n"}, ".buckconfig:1: unterminated section header"},
		{map[string]string{".buckconfig": "", "BUCK": `java_library(name = "x")`}, "no remote_file, remote_jar or http_file"},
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
	write(t, dir, map[string]string{"BUCK": ""})
	if (Extractor{}).Detect(dir) {
		t.Error("detected without .buckconfig")
	}
	write(t, dir, map[string]string{".buckconfig": ""})
	if !(Extractor{}).Detect(dir) {
		t.Error(".buckconfig not detected")
	}
}

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	p := extractDir(t, map[string]string{
		".buckconfig": "",
		"BUCK":        `remote_file(name = "guava", url = "mvn:com.google.guava:guava:jar:32.0.0-jre", sha1 = "x")`,
	})
	client := source(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		if r != model.MavenCentral || g+":"+a != "com.google.guava:guava" {
			t.Errorf("unexpected lookup %s %s:%s", r.ID, g, a)
		}
		return []string{"32.0.0-jre", "33.0.0-jre"}, nil
	})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	if len(report.Errors) > 0 || len(report.Results) != 1 {
		t.Fatalf("report: %+v", report)
	}
	if r := report.Results[0]; r.Status != "outdated" || r.Major != "33.0.0-jre" || r.Module != "BUCK" {
		t.Errorf("result: %+v", r)
	}
}
