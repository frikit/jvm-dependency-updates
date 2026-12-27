package bld

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestTokenize(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"comments", "a // x\n/* y\n z */ b", "a@1 b@3"},
		{"text block", "s = \"\"\"\n  x\n  \"\"\"; t", "s@1 =@1 \"\\n  x\\n  \"@1 ;@3 t@3"},
		{"escapes", `"a\tb\"c" '\''`, `"a\tb"c"@1 "\\'"@1`},
		{"java escape Go does not know", `"a\sb"`, `"a\\sb"@1`},
		{"unicode identifiers", "café = \"é\";", "café@1 =@1 \"é\"@1 ;@1"},
		{"crlf", "a\r\nb", "a@1 b@2"},
		{"numbers and punctuation", "x(1, 2.5);", "x@1 (@1 1@1 ,@1 2@1 .@1 5@1 )@1 ;@1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, err := tokenize(tc.src)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, tok := range ts {
				s := tok.text
				if tok.str {
					s = strings.ReplaceAll(strings.ReplaceAll(`"`+strings.ReplaceAll(s, `\`, `\\`)+`"`, "\n", `\n`), "\t", `\t`)
				}
				got = append(got, s+"@"+string(rune('0'+tok.line)))
			}
			if g := strings.Join(got, " "); g != tc.want {
				t.Errorf("got  %s\nwant %s", g, tc.want)
			}
		})
	}
	for src, want := range map[string]string{
		"a /* open":     "line 1: unterminated comment",
		"\n\"\"\" open": "line 2: unterminated text block",
		"'a":            "line 1: unterminated string",
		"\"a\nb\"":      "line 1: unterminated string",
		"\"ends in \\":  "line 1: unterminated string",
	} {
		if _, err := tokenize(src); err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %s", src, err, want)
		}
	}
}

func TestBuildClassEdgeCases(t *testing.T) {
	_, got := extractFiles(t, map[string]string{
		"bld": "",
		buildClass: `class AppBuild extends Project {
  static final String V = "1.0";
  static final String W = UNKNOWN + "x";
  public Dependency dependency(String s) { return null; }
  AppBuild() {
    scope(Scope.compile).include(dependency("g", "a", version(1, 2, 3, "beta")));
    scope(runtime).include(dependency("g", "b", snapshot(1, 2)));
    scope(test).include(dependency("g", "c", version(V)));
    scope(provided).include(dependency("g:d:" + V + "@jar"));
    scope(standalone).include(dependency(prefix(), "e", "1"));
    scope(compile).include(dependency("g", "f", W));
    scope(compile).include(dependency("g", "h", version(1, 2, 3, 4, 5)));
    scope(compile).include(dependency("g", "i", version(x(), 1)));
    scope(compile).include(dependency("not coordinates"));
    scope(compile).include(dependency(build("g")));
    scope(compile).include(local("lib/x.jar"));
    scope(compile).include(localModule(path()));
    scope(compile).include(dependency("g", "j", version(1, 2, 3, UNKNOWN)));
    scope(compile).include(dependency("g", "k", "1" "2"));
    scope(compile).include(dependency("g", "l", version(version(version(version(version(version(version(version(version(version(version(version(version(version(version(version(version("9"))))))))))))))))))));
  }
}
`,
	})
	want := []string{
		"g:a:1.2.3-beta compile @6",
		"g:b:1.2-SNAPSHOT runtime @7",
		"g:c:1.0 test @8",
		"g:d:1.0 provided @9",
		":prefix():\"e\": standalone @10 unchecked(coordinates computed by code)",
		"g:f: compile @11 unchecked(version computed by code: unresolved variable UNKNOWN)",
		"g:h: compile @12 unchecked(version computed by code: version(...) with unexpected arguments)",
		"g:i: compile @13 unchecked(version computed by code: version(...) with computed arguments)",
		":not coordinates: compile @14 unchecked(cannot read coordinates not coordinates)",
		":build(\"g\"): compile @15 unchecked(coordinates computed by code: expression build(\"g\"))",
		":lib/x.jar: compile @16 unchecked(local file dependency)",
		":path(): compile @17 unchecked(local file dependency)",
		"g:j: compile @18 unchecked(version computed by code: unresolved variable UNKNOWN)",
		"g:k: compile @19 unchecked(version computed by code: expression \"1\"\"2\")",
		"g:l: compile @20 unchecked(version computed by code: version(...) nested too deeply)",
	}
	if !reflect.DeepEqual(got["src/bld/java/com/example/AppBuild.java"], want) {
		t.Errorf("got  %q\nwant %q", got["src/bld/java/com/example/AppBuild.java"], want)
	}
}

// A repository location that is not an http(s) URL is quoted in a warning;
// credentials in it must not be.
func TestRepositoryWarningIsRedacted(t *testing.T) {
	p, _ := extractFiles(t, map[string]string{
		"lib/bld/bld-wrapper.properties": "bld.extension-x=g:a:1\nbld.repositories=ftp://user:s3cret@host/m2\n",
	})
	if len(p.Warnings) != 1 || strings.Contains(p.Warnings[0], "s3cret") || !strings.Contains(p.Warnings[0], "ftp://host/m2") {
		t.Fatalf("warnings %q", p.Warnings)
	}
}

func TestRepositoriesExpression(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"bld": "",
		buildClass: `class A { A() {
  repositories = List.of(MAVEN_CENTRAL, MAVEN_LOCAL, repository("https://u:p@r.example.com/m2"), new Repository("x"), OTHER);
  this.repositories = List.of(SONATYPE_SNAPSHOTS);
} }`,
	})
	extract.MoveUserinfo(p)
	if len(got) != 1 || len(p.Modules[0].Repositories) != 2 || !p.Modules[0].Repositories[1].URLUserinfo || p.Modules[0].Repositories[1].URL != "https://r.example.com/m2" {
		t.Fatalf("modules %+v", p.Modules)
	}
	if len(p.Warnings) != 2 || !strings.Contains(p.Warnings[0], `repository "x" is not a remote URL`) ||
		!strings.Contains(p.Warnings[1], "repository OTHER is not a known bld repository") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

func TestWrapperEdgeCases(t *testing.T) {
	_, got := extractFiles(t, map[string]string{
		"lib/bld/bld-wrapper.properties": "bld.extensions.ignored=x\nbld.extension-a=g:a, g:b:1 ,\n",
	})
	want := map[string][]string{
		"bld":            {"com.uwyn.rife2:bld: build @1 unchecked(bld-wrapper.properties has no bld.version)"},
		"bld extensions": {"g:a: plugin bld.extension-a @2 unchecked(no version declared)", "g:b:1 plugin bld.extension-a @2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestPropertyKeys(t *testing.T) {
	got := propertyKeys([]byte("# c\n! c\na=1\nb : 2 \\\n  c=3\nd\n e\tx\r\n=nokey\n"))
	if want := []string{"a", "b", "d", "e"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestUnreadableInputs(t *testing.T) {
	dir := write(t, map[string]string{"bld": "", buildClass: "class A { A() { dependency(\"g:a:1\"); } }"})
	if err := os.MkdirAll(filepath.Join(dir, "lib", "bld", "bld-wrapper.properties"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err == nil {
		t.Error("wrapper properties is a directory: no error")
	}
}

func FuzzJavaModule(f *testing.F) {
	for _, s := range []string{
		"class A { A() { scope(test).include(dependency(\"g\", \"a\", version(1, 2, 3, \"beta\"))); } }",
		"static final String V = \"1\"; repositories = List.of(MAVEN_CENTRAL, repository(\"https://x\"));",
		"/* c */ \"\"\"\nx\"\"\" 'c' dependency(snapshot(1), local(\"x\"), bom(\"g:b:1\"))",
		"x = version(version(\"1\")) + \"\\u00e9\"; dependency(x, y,);",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		b := &builder{project: &model.Project{}}
		m, err := b.javaModule("A.java", src)
		if err != nil || m == nil {
			return
		}
		lines := strings.Count(src, "\n") + 1
		for _, d := range m.Dependencies {
			if d.Source == nil || d.Source.Line < 1 || d.Source.Line > lines {
				t.Fatalf("dependency %+v outside %d lines", d, lines)
			}
			if d.Version == "" && d.UncheckedReason == "" && d.ManagedBy == "" {
				t.Fatalf("dependency %+v has no version and no reason", d)
			}
		}
	})
}
