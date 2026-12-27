package scripts

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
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
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func extractDir(t *testing.T, files map[string]string) *model.Project {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, files)
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func module(t *testing.T, p *model.Project, name string) model.Module {
	t.Helper()
	for _, m := range p.Modules {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("no module %q in %+v", name, p.Modules)
	return model.Module{}
}

func summaries(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		s := d.Group + ":" + d.Artifact + ":" + d.Version
		for _, extra := range []struct{ k, v string }{{"kind", d.Kind}, {"managed", d.ManagedBy}, {"unchecked", d.UncheckedReason}} {
			if extra.v != "" {
				s += " " + extra.k + "=" + extra.v
			}
		}
		out = append(out, s)
	}
	return out
}

func urls(rs []model.Repository) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.URL)
	}
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\ngot:\n  %s\nwant:\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

const central = "https://repo1.maven.org/maven2/"

func TestExtract(t *testing.T) {
	for _, tc := range []struct {
		name, file, src string
		deps, repos     []string
		warnings        int
	}{
		{
			name: "JBang deps, separators, comments and a BOM",
			file: "hello.java",
			src: `///usr/bin/env jbang "$0" "$@" ; exit $?
//DEPS io.quarkus:quarkus-bom:3.6.0@pom
//DEPS info.picocli:picocli:4.7.5 com.google.guava:guava:33.0.0-jre,org.slf4j:slf4j-api:2.0.9;  "ch.qos.logback:logback-classic:1.4.14" // logging
//DEPS io.quarkus:quarkus-arc
//DEPS io.netty:netty-transport-native-kqueue:4.1.107.Final:osx-aarch_64
//DEPS org.openjfx:javafx-controls:21:${os.detected.jfxname}
//DEPS com.example:lib:${lib.version:1.0}
//DEPS https://github.com/jbangdev/jbang-catalog/tree/main
//DEPS ./lib/local.jar
  //DEPS indented:is:ignored
// DEPS spaced:is:ignored
//DEPSX not:a:directive
class hello {}
`,
			deps: []string{
				"io.quarkus:quarkus-bom:3.6.0 kind=bom",
				"info.picocli:picocli:4.7.5",
				"com.google.guava:guava:33.0.0-jre",
				"org.slf4j:slf4j-api:2.0.9",
				"ch.qos.logback:logback-classic:1.4.14",
				"io.quarkus:quarkus-arc: managed=bom io.quarkus:quarkus-bom",
				"io.netty:netty-transport-native-kqueue:4.1.107.Final",
				"org.openjfx:javafx-controls:21",
				"com.example:lib:${lib.version:1.0} unchecked=version uses a property: ${lib.version:1.0}",
				":https://github.com/jbangdev/jbang-catalog/tree/main: unchecked=URL dependency resolved through JitPack",
				":./lib/local.jar: unchecked=not a Maven coordinate",
			},
			repos: []string{central, "https://jitpack.io/"},
		},
		{
			name: "JBang REPOS replace Central",
			file: "app.jsh",
			src: `//REPOS jitpack,acme=https://user:pw@maven.acme.example/maven ./local-repo
//REPOS google
//DEPS com.github.user:repo:v1.0
`,
			deps:     []string{"com.github.user:repo:v1.0"},
			repos:    []string{"https://jitpack.io/", "https://maven.acme.example/maven", "https://maven.google.com/"},
			warnings: 1,
		},
		{
			name:  "JBang REPOS naming central keep it",
			file:  "App.kt",
			src:   "//REPOS mavencentral,jitpack\r\n//DEPS org.jetbrains.kotlinx:kotlinx-coroutines-core:1.7.3\r\nfun main() {}\r\n",
			deps:  []string{"org.jetbrains.kotlinx:kotlinx-coroutines-core:1.7.3"},
			repos: []string{central, "https://jitpack.io/"},
		},
		{
			name: "JBang @Grab in Java",
			file: "Grabby.java",
			src: `import java.util.*;
@Grapes({
  @Grab(group="org.apache.commons", module="commons-lang3", version="3.14.0"),
  @Grab("com.google.code.gson:gson:2.10.1")
})
// @Grab("commented:out:1")
@GrabResolver(name = "acme", root = "https://repo.acme.example/maven2")
class Grabby { String s = "@Grab(\"in:string:1\")"; }
`,
			deps:  []string{"org.apache.commons:commons-lang3:3.14.0", "com.google.code.gson:gson:2.10.1"},
			repos: []string{"https://repo.acme.example/maven2"},
		},
		{
			name: "Grape annotations",
			file: "tool.groovy",
			src: `@Grapes([
    @Grab(group='org.codehaus.gpars', module='gpars',
          version='1.2.1'),
    @groovy.lang.Grab('org.apache.commons:commons-csv:1.10.0;transitive=false'),
    @Grab("net.sf.json-lib:json-lib:2.2.3:jdk15"),
    @Grab('org.apache.ivy#ivy;2.5.2'),
    @Grab('commons-io:commons-io'),
    @Grab('junit:junit:[4.12,5.0)'),
    @Grab("org.example:lib:${libVersion}"),
    @GrabExclude('xml-apis:xml-apis')
])
@GrabConfig(systemClassLoader=true)
@GrabResolver(name='restlet', root='https://maven.restlet.talend.com')
@GrabResolver('https://jitpack.io')
@GrabResolver(name='ivyish', root='https://ivy.example.com', m2Compatible=false)
/* @Grab('block:comment:1') */
import groovy.json.JsonSlurper
println "done"
`,
			deps: []string{
				"org.codehaus.gpars:gpars:1.2.1",
				"org.apache.commons:commons-csv:1.10.0",
				"net.sf.json-lib:json-lib:2.2.3",
				"org.apache.ivy:ivy:2.5.2",
				"commons-io:commons-io:* unchecked=dynamic version",
				"junit:junit:[4.12,5.0)",
				"org.example:lib:${libVersion} unchecked=coordinate uses string interpolation",
			},
			repos:    []string{central, "https://maven.restlet.talend.com", "https://jitpack.io"},
			warnings: 1,
		},
		{
			name:  "Groovy run by JBang",
			file:  "run.groovy",
			src:   "//DEPS com.example:lib:1.0\n@GrabResolver(name='corp', root='https://repo.example.com/m2')\n@Grab('com.example:other:2.0')\nprintln 1\n",
			deps:  []string{"com.example:lib:1.0", "com.example:other:2.0"},
			repos: []string{"https://repo.example.com/m2"},
		},
		{
			name: "Kotlin script with the default repository",
			file: "plot.main.kts",
			src: `#!/usr/bin/env kotlin
@file:DependsOn("org.jetbrains.lets-plot:lets-plot-kotlin-jvm:4.5.0", "com.squareup.okhttp3:okhttp:4.12.0")
@file:DependsOn(
    "org.jetbrains.kotlinx:kotlinx-html-jvm:0.11.0",
    options = ["scope=compile"]
)
@file : DependsOn("libs/local.jar")
@file:DependsOn("io.netty:netty-tcnative-boringssl-static:jar:linux-x86_64:2.0.61.Final")
// @file:DependsOn("commented:out:1")
val v = "1.0"
println("ok")
`,
			deps: []string{
				"org.jetbrains.lets-plot:lets-plot-kotlin-jvm:4.5.0",
				"com.squareup.okhttp3:okhttp:4.12.0",
				"org.jetbrains.kotlinx:kotlinx-html-jvm:0.11.0",
				":libs/local.jar: unchecked=local file dependency",
				"io.netty:netty-tcnative-boringssl-static:2.0.61.Final",
			},
			repos: []string{central},
		},
		{
			name: "Kotlin script repository replaces Central",
			file: "build-tool.kts",
			src: `@file:Repository("https://jitpack.io")
@file:Repository("/home/me/local-repo")
@file:DependsOn("com.github.ajalt.clikt:clikt:4.2.2")
@file:DependsOn("org.example:lib:$libVersion")
`,
			deps:  []string{"com.github.ajalt.clikt:clikt:4.2.2", "org.example:lib:$libVersion unchecked=coordinate uses string interpolation"},
			repos: []string{"https://jitpack.io"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, map[string]string{tc.file: tc.src})
			if len(p.Modules) != 1 || p.Tool != "scripts" {
				t.Fatalf("project %+v", p)
			}
			// JBang sends a URL's userinfo (#43): the export keeps it, and
			// the rule every model goes through moves it to the build's
			// credentials.
			extract.MoveUserinfo(p)
			if strings.Contains(tc.src, "user:pw@") {
				if p.Build == nil || len(p.Build.Credentials) != 1 || p.Build.Credentials[0].Username != "user" || p.Build.Credentials[0].Password != "pw" {
					t.Errorf("build %+v", p.Build)
				}
			}
			m := module(t, p, tc.file)
			equal(t, "dependencies", summaries(m), tc.deps)
			equal(t, "repositories", urls(m.Repositories), tc.repos)
			if len(p.Warnings) != tc.warnings {
				t.Errorf("warnings: %q", p.Warnings)
			}
			// Grape reads its repositories through Ivy (#37); JBang, also
			// for a Groovy file with //DEPS, does not. JBang's and Kotlin's
			// are marked with their runner, whose JVM reads them (#173).
			grape := (strings.HasSuffix(tc.file, ".groovy") || strings.HasSuffix(tc.file, ".gvy")) && !strings.Contains(tc.src, "//DEPS")
			client := model.ClientJBang
			switch {
			case grape:
				client = model.ClientIvy
			case strings.HasSuffix(tc.file, ".kts"):
				client = model.ClientKotlinScript
			}
			for _, r := range m.Repositories {
				if strings.Contains(r.URL+r.ID, "pw@") {
					t.Errorf("credentials in %+v", r)
				}
				if r.ReadByIvy() != grape || r.Client != client {
					t.Errorf("%s: client %q, want %q", r.URL, r.Client, client)
				}
				// JBang's are marked as its own (#181).
				if jbang := !grape && !strings.HasSuffix(tc.file, ".kts"); (r.Client == model.ClientJBang) != jbang {
					t.Errorf("%s: client %q, want JBang's %v", r.URL, r.Client, jbang)
				}
			}
		})
	}
}

func TestModulesAndLines(t *testing.T) {
	p := extractDir(t, map[string]string{
		"a.java":            "//DEPS a:b:1\nclass a {}\n",
		"tools/x.groovy":    "\n\n@Grab('c:d:2')\nimport x\n",
		"target/skip.java":  "//DEPS skip:me:1\n",
		".hidden/skip.java": "//DEPS skip:me:1\n",
		"build.gradle.kts":  `dependencies { implementation("x:y:1") }` + "\n@file:DependsOn(\"skip:me:1\")\n",
		"notes.groovy":      "// mentions @Grab( in a comment only\n",
		"plain.java":        "class plain {}\n",
	})
	var names []string
	for _, m := range p.Modules {
		names = append(names, m.Name)
	}
	equal(t, "modules", names, []string{"a.java", "tools/x.groovy"})
	d := module(t, p, "tools/x.groovy").Dependencies[0]
	if d.Source == nil || d.Source.Line != 3 || !filepath.IsAbs(d.Source.File) {
		t.Fatalf("source %+v", d.Source)
	}
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"jbang", map[string]string{"hello.java": "//DEPS a:b:1\n"}, true},
		{"grape", map[string]string{"s.groovy": "@Grab('a:b:1')\n"}, true},
		{"kotlin", map[string]string{"s.main.kts": "@file:DependsOn(\"a:b:1\")\n"}, true},
		{"gradle kotlin dsl", map[string]string{"build.gradle.kts": "plugins { java }\n@file:DependsOn(\"a:b:1\")"}, false},
		{"plain java", map[string]string{"A.java": "class A {}"}, false},
		{"script in a subdirectory", map[string]string{"sub/hello.java": "//DEPS a:b:1\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.files)
			if got := (Extractor{}).Detect(dir); got != tc.want {
				t.Fatalf("Detect = %v", got)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"unclosed annotation", map[string]string{"s.groovy": "\n@Grab(group='a', module='b'\nprintln 1\n"}, "s.groovy:2: @Grab: argument list is not closed"},
		{"nothing declared", map[string]string{"A.java": "class A {}"}, "no script"},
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
}

type fakeClient func(context.Context, model.Repository, string, string) ([]string, error)

func (f fakeClient) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return f(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	p := extractDir(t, map[string]string{
		"hello.java":    "//DEPS info.picocli:picocli:4.7.4\n//DEPS ./x.jar\nclass hello {}\n",
		"s.groovy":      "@Grab('commons-io:commons-io:2.15.0')\n@Grab('a:b')\n",
		"plot.main.kts": "@file:DependsOn(\"com.squareup.okhttp3:okhttp:4.12.0\")\n",
	})
	client := fakeClient(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		// Only the Grape script's lookups go through Ivy; JBang's and
		// Kotlin's are marked with their runner (#173).
		want := map[string]string{"commons-io": model.ClientIvy, "info.picocli": model.ClientJBang, "com.squareup.okhttp3": model.ClientKotlinScript}[g]
		if r.Client != want {
			t.Errorf("%s:%s: client %q, want %q", g, a, r.Client, want)
		}
		r.Client = ""
		if r != model.MavenCentral {
			t.Errorf("unexpected repository %+v", r)
		}
		return map[string][]string{
			"info.picocli:picocli":        {"4.7.4", "4.7.5"},
			"commons-io:commons-io":       {"2.15.0"},
			"com.squareup.okhttp3:okhttp": {"4.12.0", "5.0.0"},
		}[g+":"+a], nil
	})
	report := check.Run(context.Background(), p, check.Options{MetadataClient: client})
	var got []string
	for _, r := range report.Results {
		got = append(got, r.Module+" "+r.Dependency.Artifact+" "+r.Status+" "+r.Patch+r.Major+r.Reason)
	}
	equal(t, "results", got, []string{
		"hello.java picocli outdated 4.7.5",
		"hello.java ./x.jar unchecked not a Maven coordinate",
		"plot.main.kts okhttp outdated 5.0.0",
		"s.groovy commons-io current ",
		"s.groovy b unchecked dynamic version",
	})
}

// So is a Kotlin script's (#240).
func TestKotlinUserinfo(t *testing.T) {
	p := extractDir(t, map[string]string{"a.main.kts": "@file:Repository(\"https://user:pw@repo.example/m2/\")\n@file:DependsOn(\"org.example:lib:1.0\")\n"})
	extract.MoveUserinfo(p)
	m := module(t, p, "a.main.kts")
	if want := []model.Repository{{ID: "repo.example", URL: "https://repo.example/m2/", URLUserinfo: true, Client: model.ClientKotlinScript}}; !reflect.DeepEqual(m.Repositories, want) {
		t.Errorf("repositories %+v, want %+v", m.Repositories, want)
	}
	if p.Build == nil || len(p.Build.Credentials) != 1 {
		t.Fatalf("build %+v", p.Build)
	}
	if c := p.Build.Credentials[0]; c.FromURL != "https://repo.example/m2" || c.Username != "user" || c.Password != "pw" {
		t.Errorf("credential for %s", c.FromURL)
	}
}

// A JBang repository with userinfo is the one written, under its ID: a URL
// of Maven Central is not turned into the stock "central" (repo1), whose
// lookups would carry the password to another host and repository (#43).
func TestJBangUserinfoOnCentralURL(t *testing.T) {
	p := extractDir(t, map[string]string{"app.java": "//REPOS corp=https://user:pw@repo.maven.apache.org/maven2/\n//DEPS org.example:lib:1.0\nclass app {}\n"})
	extract.MoveUserinfo(p)
	m := module(t, p, "app.java")
	if want := []model.Repository{{ID: "corp", URL: "https://repo.maven.apache.org/maven2/", URLUserinfo: true, Client: model.ClientJBang}}; !reflect.DeepEqual(m.Repositories, want) {
		t.Errorf("repositories %+v, want %+v", m.Repositories, want)
	}
	if p.Build == nil || len(p.Build.Credentials) != 1 {
		t.Fatalf("build %+v", p.Build)
	}
	if c := p.Build.Credentials[0]; c.RepositoryID != "corp" || c.FromURL != "https://repo.maven.apache.org/maven2" || c.Username != "user" {
		t.Errorf("credential for %s %s", c.RepositoryID, c.FromURL)
	}
}

// A generated source of more than 4 MiB is no error: its start is read
// (#284).
func TestLargeSource(t *testing.T) {
	p := extractDir(t, map[string]string{
		"Main.java":    "//DEPS org.ex:a:1.0\n",
		"gen/Big.java": "//DEPS org.ex:b:1.0\n" + strings.Repeat("// generated\n", 5<<20/13),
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
