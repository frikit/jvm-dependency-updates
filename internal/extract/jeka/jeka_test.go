package jeka

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func render(root string, m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		s := fmt.Sprintf("%s:%s:%s", d.Group, d.Artifact, d.Version)
		for _, extra := range []string{d.Kind, d.Scope} {
			if extra != "" {
				s += " " + extra
			}
		}
		if d.Source != nil {
			rel, _ := filepath.Rel(root, d.Source.File)
			s += fmt.Sprintf(" %s@%d", filepath.ToSlash(rel), d.Source.Line)
		}
		if d.ManagedBy != "" {
			s += " managed(" + d.ManagedBy + ")"
		}
		if d.UncheckedReason != "" {
			s += " unchecked(" + d.UncheckedReason + ")"
		}
		out = append(out, s)
	}
	return out
}

func extractFiles(t *testing.T, files map[string]string) (*model.Project, map[string][]string) {
	t.Helper()
	// No user home or environment: the machine's must not change the result.
	p, err := Extractor{}.extract(write(t, files), extract.Options{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, m := range p.Modules {
		got[m.Name] = render(p.Root, m)
	}
	return p, got
}

func TestSingleProject(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"jeka.properties": `# build settings
jeka.version=0.11.76
jeka.java.version=21
jeka.kotlin.version = 2.2.0
guava.version=33.4.8-jre
jeka.classpath=dev.jeka:springboot-plugin \
  com.google.guava:guava:${guava.version}, ../other/jeka-output/other.jar
`,
		"jeka.project.deps": "# deps\r\n" + `[version]
io.micronaut.platform:micronaut-platform:4.9.1@pom
org.slf4j:slf4j-api:2.0.17   # pinned here

[compile]
io.micronaut.serde:micronaut-serde-jackson
org.slf4j:slf4j-api
com.google.guava:guava:${guava.version}
org.lwjgl:lwjgl:natives-linux:3.3.6
org.lwjgl:lwjgl-opengl:natives-linux:jar:3.3.6
!org.unwanted:thing
../shared

[compile-only]
org.projectlombok:lombok:1.18.38

[runtime]
org.postgresql:postgresql:${pg.version}

[test]
org.junit.jupiter:junit-jupiter:5.12.2
`,
	})
	want := []string{
		"dev.jeka:jeka-core:0.11.76 build jeka.properties@2",
		"org.jetbrains.kotlin:kotlin-stdlib:2.2.0 language jeka.properties@4",
		"dev.jeka:springboot-plugin:0.11.76 build jeka.classpath jeka.properties@6 managed(jeka.version)",
		"com.google.guava:guava:33.4.8-jre build jeka.classpath jeka.properties@6",
		":../other/jeka-output/other.jar: build jeka.classpath jeka.properties@6 unchecked(file or project on the JeKa classpath)",
		"io.micronaut.platform:micronaut-platform:4.9.1 bom version jeka.project.deps@3",
		"org.slf4j:slf4j-api:2.0.17 version jeka.project.deps@4",
		"io.micronaut.serde:micronaut-serde-jackson: compile jeka.project.deps@7 managed(bom io.micronaut.platform:micronaut-platform)",
		"org.slf4j:slf4j-api: compile jeka.project.deps@8 managed(dependencyManagement [version])",
		"com.google.guava:guava:33.4.8-jre compile jeka.project.deps@9",
		"org.lwjgl:lwjgl:3.3.6 compile jeka.project.deps@10",
		"org.lwjgl:lwjgl-opengl:3.3.6 compile jeka.project.deps@11",
		":../shared: compile jeka.project.deps@13 unchecked(local project or file dependency)",
		"org.projectlombok:lombok:1.18.38 compile-only jeka.project.deps@16",
		"org.postgresql:postgresql:${pg.version} runtime jeka.project.deps@19 unchecked(unresolved property in version ${pg.version})",
		"org.junit.jupiter:junit-jupiter:5.12.2 test jeka.project.deps@22",
	}
	if g := got[filepath.Base(p.Root)]; !reflect.DeepEqual(g, want) {
		t.Fatalf("got:\n  %s", strings.Join(g, "\n  "))
	}
	if r := p.Modules[0].Repositories; !reflect.DeepEqual(r, []model.Repository{model.MavenCentral}) {
		t.Fatal(r)
	}
	if p.Tool != "jeka" || len(p.Modules) != 1 {
		t.Fatal(p)
	}
}

func TestVersionlessWithoutManagement(t *testing.T) {
	_, got := extractFiles(t, map[string]string{
		"jeka.project.deps": "org.ignored:before-section:1\n[compile]\norg.example:lib\n",
		"jeka.properties":   "jeka.classpath=dev.jeka:sonarqube-plugin\njeka.inject.classpath=a:b:1\n",
	})
	for _, deps := range got {
		want := []string{
			"dev.jeka:sonarqube-plugin: build jeka.classpath jeka.properties@1 managed(jeka.version) unchecked(dev.jeka plugin without a version and no jeka.version)",
			"a:b:1 build jeka.inject.classpath jeka.properties@2 unchecked(jeka.inject.classpath is no longer supported by JeKa; use jeka.classpath)",
			"org.example:lib: compile jeka.project.deps@3 unchecked(no version and no [version] entry)",
		}
		if !reflect.DeepEqual(deps, want) {
			t.Fatalf("got:\n  %s", strings.Join(deps, "\n  "))
		}
	}
}

func TestMultiModule(t *testing.T) {
	p, got := extractFiles(t, map[string]string{
		"jeka.properties":               "jeka.version=0.11.76\n_jeka.child-bases=core, plugins/*\nlib.version=1.2.3\n",
		"jeka.project.deps":             "[version]\norg.example:managed:4.0\n",
		"core/jeka.properties":          "@project.moduleId=dev.example:core\n",
		"core/jeka.project.deps":        "[compile]\norg.example:managed\norg.example:lib:${lib.version}\n",
		"plugins/jeka.properties":       "",
		"plugins/jeka.project.deps":     "[version]\norg.example:three:3\n",
		"plugins/one/jeka.properties":   "",
		"plugins/one/jeka.project.deps": "[compile]\norg.example:one:1\norg.example:managed\norg.example:three\n",
		"plugins/not-a-base/README.md":  "x\n",
		"plugins/two/jeka.project.deps": "[test]\norg.example:two:2\n",
	})
	rootName := filepath.Base(p.Root)
	want := map[string][]string{
		rootName:      {"dev.jeka:jeka-core:0.11.76 build jeka.properties@1", "org.example:managed:4.0 version jeka.project.deps@2"},
		"core":        {"org.example:managed: compile core/jeka.project.deps@2 managed(dependencyManagement [version])", "org.example:lib:1.2.3 compile core/jeka.project.deps@3"},
		"plugins/one": {"org.example:one:1 compile plugins/one/jeka.project.deps@2", "org.example:managed: compile plugins/one/jeka.project.deps@3 managed(dependencyManagement [version])", "org.example:three: compile plugins/one/jeka.project.deps@4 managed(dependencyManagement [version])"},
		"plugins/two": {"org.example:two:2 test plugins/two/jeka.project.deps@2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	if !reflect.DeepEqual(names, []string{rootName, "core", "plugins/one", "plugins/two"}) {
		t.Fatal(names)
	}
}

func TestRepositories(t *testing.T) {
	p, _ := extractFiles(t, map[string]string{
		"jeka.properties": `jeka.repos.download=https://user:pw@my.company/repo1, mavenCentral, jekaGithub, myRepo, nope, file:///tmp/repo
jeka.repos.myRepo=https://my.company/repo2
jeka.repos.myRepo.username=me
`,
	})
	want := []model.Repository{
		{ID: "https://my.company/repo1", URL: "https://my.company/repo1", URLUserinfo: true},
		model.MavenCentral,
		jekaGithub,
		{ID: "myRepo", URL: "https://my.company/repo2"},
	}
	extract.MoveUserinfo(p)
	if r := p.Modules[0].Repositories; !reflect.DeepEqual(r, want) {
		t.Fatal(r)
	}
	if len(p.Warnings) != 2 {
		t.Fatal(p.Warnings)
	}
}

func TestParseCoordinate(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want coordinate
		err  bool
	}{
		{"g:a", coordinate{"g", "a", "", false}, false},
		{"g:a:1", coordinate{"g", "a", "1", false}, false},
		{"g:a:cls:1", coordinate{"g", "a", "1", false}, false},
		{"g:a:cls:jar:1", coordinate{"g", "a", "1", false}, false},
		{"g:a:cls:jar:", coordinate{"g", "a", "", false}, false},
		{"g:a:1@pom", coordinate{"g", "a", "1", true}, false},
		{"g:a::pom:1", coordinate{"g", "a", "1", true}, false},
		{"g:a:b:c:d:e", coordinate{}, true},
		{"g a:b", coordinate{}, true},
		{":a:1", coordinate{}, true},
	} {
		got, err := parseCoordinate(tc.in)
		if (err != nil) != tc.err || !tc.err && got != tc.want {
			t.Errorf("%s: %v %v", tc.in, got, err)
		}
	}
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
	}{{"jeka.properties", true}, {"jeka.project.deps", true}, {"sub/jeka.properties", false}, {"dependencies.txt", false}} {
		if got := (Extractor{}).Detect(write(t, map[string]string{tc.file: ""})); got != tc.want {
			t.Errorf("%s: %v", tc.file, got)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"malformed", map[string]string{"jeka.project.deps": "[compile]\na:b:c:d:e:f\n"}, "jeka.project.deps:2: invalid coordinate"},
		{"versionless version entry", map[string]string{"jeka.project.deps": "[version]\na:b\n"}, "jeka.project.deps:2: [version] entry"},
		{"nothing", map[string]string{"README.md": ""}, "no jeka.properties"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Extractor{}.Extract(t.Context(), write(t, tc.files), extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

type versions map[string][]string

func (v versions) Versions(_ context.Context, r model.Repository, g, a string) ([]string, error) {
	return v[g+":"+a], nil
}

func TestEndToEnd(t *testing.T) {
	dir := write(t, map[string]string{
		"jeka.properties":   "jeka.version=0.11.75\n",
		"jeka.project.deps": "[compile]\ncom.google.guava:guava:33.4.0-jre\n../lib\n[test]\norg.junit.jupiter:junit-jupiter:5.12.2\n",
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	report := check.Run(t.Context(), p, check.Options{MetadataClient: versions{
		"dev.jeka:jeka-core":              {"0.11.75", "0.11.76"},
		"com.google.guava:guava":          {"33.4.0-jre", "33.4.8-jre"},
		"org.junit.jupiter:junit-jupiter": {"5.12.2"},
	}})
	if len(report.Errors) > 0 {
		t.Fatal(report.Errors)
	}
	got := map[string]string{}
	for _, r := range report.Results {
		got[r.Dependency.Group+":"+r.Dependency.Artifact] = r.Status + " " + r.Latest + r.Reason
	}
	want := map[string]string{
		"dev.jeka:jeka-core":              "outdated 0.11.76",
		"com.google.guava:guava":          "outdated 33.4.8-jre",
		":../lib":                         "unchecked local project or file dependency",
		"org.junit.jupiter:junit-jupiter": "current ",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

// Property values keep trailing spaces for credentials (#10); versions
// taken from them through ${...} do not.
func TestInterpolatedVersionTrimmed(t *testing.T) {
	dir := write(t, map[string]string{"jeka.properties": "v=0.11.75 \njeka.version=${v}\nkv=2.1.0\\t\njeka.kotlin.version=${kv}\n"})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range p.Modules[0].Dependencies {
		if strings.TrimSpace(d.Version) != d.Version || d.Version == "" {
			t.Errorf("%s version %q", d.Artifact, d.Version)
		}
	}
}

// The project's tool version is the JeKa the jeka launcher runs:
// jeka.version of the root, a parent's jeka.properties or
// global.properties; none for jeka.distrib.location or "." (#153).
func TestToolVersion(t *testing.T) {
	for _, tc := range []struct {
		name         string
		files        map[string]string
		global, want string
	}{
		{"own", map[string]string{"jeka.properties": "v=0.11.73\njeka.version=${v} \n"}, "", "0.11.73"},
		{"a parent's", map[string]string{"jeka.properties": "jeka.version=0.11.74\n", "app/jeka.properties": "x=1\n"}, "", "0.11.74"},
		{"global.properties", map[string]string{"jeka.properties": "x=1\n"}, "jeka.version=0.11.75\n", "0.11.75"},
		// The version is exported: global.properties fills nothing in.
		{"global.properties, a placeholder", map[string]string{"jeka.properties": "x=1\n"}, "jeka.repos.p.password=s3cret\njeka.version=${jeka.repos.p.password}\n", ""},
		{"own, a placeholder from global.properties", map[string]string{"jeka.properties": "jeka.version=${jeka.repos.p.password}\n"}, "jeka.repos.p.password=s3cret\n", "${jeka.repos.p.password}"},
		{"none", map[string]string{"jeka.properties": "x=1\n"}, "", ""},
		{"the launcher's own", map[string]string{"jeka.properties": "jeka.version=.\n"}, "", ""},
		{"a distribution folder", map[string]string{"jeka.properties": "jeka.version=0.11.73\njeka.distrib.location=/opt/jeka\n"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := write(t, tc.files), write(t, map[string]string{".jeka/global.properties": tc.global})
			root := dir
			if _, ok := tc.files["app/jeka.properties"]; ok {
				root = filepath.Join(dir, "app")
			}
			p, err := Extractor{}.extract(root, extract.Options{}, home, nil)
			if err != nil {
				t.Fatal(err)
			}
			if p.ToolVersion != tc.want {
				t.Errorf("tool version %q, want %q", p.ToolVersion, tc.want)
			}
		})
	}
}

// The dependency engine: Ivy by default before JeKa 0.11.75, the native
// engine from 0.11.75 and only it from 0.11.78; jeka.dep.engine, from
// jeka.properties or a system property, chooses the other (observed with
// JeKa 0.11.73: jeka.dep.engine=native in jeka.properties or JEKA_OPTS)
// (#153).
func TestJekaEngine(t *testing.T) {
	for _, tc := range []struct {
		name, props string
		environ     []string
		want        string
	}{
		{"0.11.73", "jeka.version=0.11.73\n", nil, "ivy"},
		{"0.11.74, native", "jeka.version=0.11.74\njeka.dep.engine=Native \n", nil, "native"},
		{"0.11.73, native in JEKA_OPTS", "jeka.version=0.11.73\n", []string{"JEKA_OPTS=-Djeka.dep.engine=native"}, "native"},
		{"0.11.75", "jeka.version=0.11.75\n", nil, "native"},
		{"0.11.77, ivy", "jeka.version=0.11.77\njeka.dep.engine=ivy\n", nil, "ivy"},
		{"0.11.78, ivy removed", "jeka.version=0.11.78\njeka.dep.engine=ivy\n", nil, "native"},
		{"version not known", "jeka.dep.engine=ivy\n", nil, "native"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Extractor{}.extract(write(t, map[string]string{"jeka.properties": tc.props}), extract.Options{}, t.TempDir(), tc.environ)
			if err != nil {
				t.Fatal(err)
			}
			if p.JekaEngine != tc.want {
				t.Errorf("engine %q, want %q", p.JekaEngine, tc.want)
			}
		})
	}
}

// A link that leads back to a folder already read adds nothing (#287).
func TestChildBasesThroughLinks(t *testing.T) {
	dir := write(t, map[string]string{
		"jeka.properties":     "jeka.child-bases=sub, loop/*\n",
		"sub/jeka.properties": "jeka.classpath=a:b:1\n",
	})
	if err := os.Symlink(dir, filepath.Join(dir, "loop")); err != nil {
		t.Skip(err)
	}
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil || len(p.Modules) != 2 {
		t.Fatalf("got %+v, %v", p, err)
	}
}

// Properties that name each other several times stop growing (#284).
func TestPropertyGrowth(t *testing.T) {
	var b strings.Builder
	b.WriteString("p0=xxxxxxxxxx\nv=1.0\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "p%d=%s\n", i, strings.Repeat(fmt.Sprintf("${p%d}", i-1), 40))
	}
	b.WriteString("jeka.classpath=a:big:${p10} a:b:${v}\n")
	start := time.Now()
	_, got := extractFiles(t, map[string]string{"jeka.properties": b.String()})
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("took %v", took)
	}
	if text := fmt.Sprint(got); len(text) > 1<<20 {
		t.Errorf("%d bytes", len(text))
	}
}
