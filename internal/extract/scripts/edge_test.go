package scripts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Repositories whose password net/url cannot parse (a bad % escape) or
// reads as the host (an unencoded /) are refused, and every warning quotes
// the URL without the password.
func TestUnparsableRepositoryWarningsAreRedacted(t *testing.T) {
	p := extractDir(t, map[string]string{
		"a.java":     "//REPOS https://user:s3cret%zz@jbang.example.com/m2\n//DEPS g:a:1\n",
		"b.groovy":   "@GrabResolver(name = 'r', root = 'https://user:s3cret%zz@grape.example.com/m2')\n@Grab('g:b:1')\nprintln 1\n",
		"c.groovy":   "@GrabResolver(root = 'https://user:s3cret@ivy.example.com/', m2Compatible = false)\n@Grab('g:c:1')\n",
		"d.main.kts": "@file:Repository(\"ftp://user:s3cret@kts.example.com/m2\")\n@file:DependsOn(\"g:d:1\")\n",
		"e.java":     "//REPOS https://user:12/s3cret@slash.example.com/m2\n//DEPS g:e:1\n",
	})
	if len(p.Warnings) != 5 {
		t.Fatalf("warnings %q", p.Warnings)
	}
	out, _ := json.Marshal(p)
	if strings.Contains(string(out), "s3cret") {
		t.Errorf("credentials in the model: %s", out)
	}
	for _, host := range []string{"jbang.example.com", "grape.example.com", "slash.example.com"} {
		if strings.Contains(string(out), `"url":"https://`+host) || !strings.Contains(string(out), "https://"+host+"/m2 is not searched") {
			t.Errorf("%s not refused: %s", host, out)
		}
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "s3cret") || strings.Contains(w, "user:") {
			t.Errorf("credentials in %q", w)
		}
	}
}

func TestFlavourOf(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       flavour
	}{
		{"build.gradle.kts", "@file:DependsOn(\"g:a:1\")", none},
		{"x.main.kts", "@file:DependsOn(\"g:a:1\")", kotlin},
		{"x.kts", "@DependsOn(\"g:a:1\")", kotlin},
		{"x.kts", "println(1)", none},
		{"x.java", "//DEPS g:a:1\n", jbang},
		{"x.jsh", "  //DEPS g:a:1\n", none},
		{"x.kt", "@Grab(\"g:a:1\")", jbang},
		{"x.groovy", "//REPOS central\n@Grab('g:a:1')", jbang},
		{"x.gvy", "@groovy.lang.Grapes([@Grab('g:a:1')])", grape},
		{"x.groovy", "println 1", none},
		{"x.scala", "//DEPS g:a:1\n", none},
	} {
		if got := flavourOf(tc.name, []byte(tc.data)); got != tc.want {
			t.Errorf("%s %q: %v, want %v", tc.name, tc.data, got, tc.want)
		}
	}
}

func TestExtractWalk(t *testing.T) {
	p := extractDir(t, map[string]string{
		"a.java":                  "//DEPS g:a:1\r\n",
		"mentions.java":           "// see //DEPS in the docs\nclass M {}\n",
		"repos-only.java":         "//REPOS https://r.example.com/m2\n",
		".hidden/b.java":          "//DEPS g:b:1\n",
		"target/c.java":           "//DEPS g:c:1\n",
		"node_modules/d.java":     "//DEPS g:d:1\n",
		"sub/e.java":              "//DEPS g:e:1\n",
		"sub/.scala-build/f.java": "//DEPS g:f:1\n",
	})
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	if got := strings.Join(names, " "); got != "a.java repos-only.java sub/e.java" {
		t.Errorf("modules %s", got)
	}
	if m := module(t, p, "repos-only.java"); m.Dependencies == nil || len(m.Dependencies) != 0 {
		t.Errorf("repos-only dependencies %#v", m.Dependencies)
	}
	if _, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{}); err == nil || !strings.Contains(err.Error(), "no script with") {
		t.Errorf("empty: %v", err)
	}
}

func TestDetectEdgeCases(t *testing.T) {
	if (Extractor{}).Detect(filepath.Join(t.TempDir(), "missing")) {
		t.Error("missing directory detected")
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"sub/a.java": "//DEPS g:a:1\n", "notes.txt": "//DEPS g:a:1\n"})
	if (Extractor{}).Detect(dir) {
		t.Error("detected a script below the root")
	}
}

func TestUnreadableScript(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions are not enforced")
	}
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.java": "//DEPS g:a:1\n"})
	if err := os.Chmod(filepath.Join(dir, "a.java"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil || !os.IsPermission(err) {
		t.Errorf("got %v", err)
	}
}

func TestParseGrab(t *testing.T) {
	for in, want := range map[string]string{
		"g:a:1":                          "g a 1  ",
		"g#a;1":                          "g a 1  ",
		"g:a:1:jdk8@pom":                 "g a 1 jdk8 pom",
		"g:a:1;transitive=false":         "g a 1  ",
		"g:a;conf=default;changing=true": "g a *  ",
		"g:a":                            "g a *  ",
		"transitive=false":               "  *  ",
		"":                               "  *  ",
	} {
		c := parseGrab(in, "*")
		if got := strings.Join([]string{c.group, c.artifact, c.version, c.classifier, c.ext}, " "); got != want {
			t.Errorf("parseGrab(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTokens(t *testing.T) {
	got := tokens(`a, b;c "d e" 'f g'  h`)
	if strings.Join(got, "|") != "a|b|c|d e|f g|h" {
		t.Errorf("got %q", got)
	}
}

func FuzzScripts(f *testing.F) {
	for _, s := range []string{
		"//DEPS g:a:1 g:b:${v} https://github.com/x/y\n//REPOS central,mine=https://u:p@r.example.com/m2\n@Grab('g:c:1')\n",
		"@GrabResolver(name = 'r', root = 'https://r.example.com/m2')\n@Grapes([@Grab(group = 'g', module = 'a', version = '1')])\n",
		"@file:Repository(\"https://r.example.com/m2\")\n@file:DependsOn(\"g:a:jar:1\", \"lib/\")\n/* @DependsOn(\"x\") */ \"\"\"${x}\"\"\"\n",
		"@file:Repository(\"https://r.example.com/m2\", options = [\"username=\\u0061 password\", $$\"\"\"password=${'$'}X\"\"\" + \"y\"])\n",
		"@Grab(value = \"g:a:${v}\") @GrabResolver('''https://x''')",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		lines := strings.Count(src, "\n") + 1
		for _, run := range []func(*script) error{(*script).jbang, grapeDefault, (*script).kotlin} {
			s := &script{file: "S", src: src, logins: &kotlinLogins{}}
			if err := run(s); err != nil {
				continue
			}
			for _, d := range s.deps {
				if d.Source == nil || d.Source.Line < 1 || d.Source.Line > lines {
					t.Fatalf("dependency %+v outside %d lines", d, lines)
				}
			}
		}
	})
}

// grapeDefault reads a Grape script with Groovy's default settings.
func grapeDefault(s *script) error {
	return s.grape(&grapeState{read: true, repos: []model.Repository{model.MavenCentral}})
}
