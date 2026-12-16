package ant

import (
	"context"
	"os"
	"path/filepath"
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

// summary renders a dependency compactly for table comparisons.
func summary(d model.Dependency) string {
	s := d.Group + ":" + d.Artifact + ":" + d.Version
	for _, extra := range []struct{ k, v string }{{"kind", d.Kind}, {"scope", d.Scope}, {"managed", d.ManagedBy}, {"unchecked", d.UncheckedReason}} {
		if extra.v != "" {
			s += " " + extra.k + "=" + extra.v
		}
	}
	return s
}

func summaries(m model.Module) []string {
	var out []string
	for _, d := range m.Dependencies {
		out = append(out, summary(d))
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

func TestIvy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    map[string]string
		deps     []string
		repos    []string
		warnings int
	}{
		{
			name: "defaults to Central without settings",
			files: map[string]string{"ivy.xml": `<?xml version="1.0"?>
<ivy-module version="2.0">
  <info organisation="org.demo" module="app"/>
  <!-- <dependency org="x" name="commented" rev="1"/> -->
  <dependencies defaultconf="compile->default">
    <dependency org="com.google.guava" name="guava" rev="33.0.0-jre"/>
    <dependency org="junit"
                name="junit" rev="4.13.2" conf="test->default;runtime->*"/>
    <dependency name="sibling" rev="1.0"/>
    <dependency org="a" name="nested"  rev="2.0"><conf name="test" mapped="default"/></dependency>
    <exclude org="commons-logging"/>
    <override org="x" module="y" rev="1"/>
  </dependencies>
</ivy-module>`},
			deps: []string{
				"com.google.guava:guava:33.0.0-jre scope=compile",
				"junit:junit:4.13.2 scope=test,runtime",
				"org.demo:sibling:1.0 scope=compile",
				"a:nested:2.0 scope=test",
			},
			repos: []string{central},
		},
		{
			name: "dynamic revisions",
			files: map[string]string{"ivy.xml": `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies>
<dependency org="a" name="b" rev="latest.integration"/>
<dependency org="a" name="c" rev="latest.milestone"/>
<dependency org="a" name="d" rev="1.+"/>
<dependency org="a" name="e" rev="[1.0,2.0["/>
<dependency org="a" name="f" rev="]1.0,2.0]"/>
<dependency org="a" name="g" rev="1.0"/>
</dependencies></ivy-module>`},
			deps: []string{
				"a:b:latest.integration unchecked=dynamic version",
				"a:c:latest.milestone unchecked=dynamic version",
				"a:d:1.+ unchecked=dynamic version",
				"a:e:[1.0,2.0[ unchecked=dynamic version",
				"a:f:]1.0,2.0] unchecked=dynamic version",
				"a:g:1.0",
			},
			repos: []string{central},
		},
		{
			name: "properties from build.xml, property files and ivysettings",
			files: map[string]string{
				"build.xml": `<project name="p" xmlns:ivy="antlib:org.apache.ivy.ant">
  <property name="guava.version" value="33.0.0-jre"/>
  <property name="guava.version" value="ignored, first definition wins"/>
  <property file="versions.properties"/>
  <target name="resolve"><ivy:resolve/></target>
</project>`,
				"versions.properties": "# comment\r\nslf4j.version = 2.0.9\r\n",
				"ivysettings.xml": `<ivysettings>
  <property name="junit.version" value="4.13.2"/>
  <settings defaultResolver="main"/>
  <resolvers><ibiblio name="central" m2compatible="true"/></resolvers>
</ivysettings>`,
				"ivy.xml": `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies>
<dependency org="com.google.guava" name="guava" rev="${guava.version}"/>
<dependency org="org.slf4j" name="slf4j-api" rev="${slf4j.version}"/>
<dependency org="junit" name="junit" rev="${junit.version}"/>
<dependency org="x" name="y" rev="${missing.version}"/>
</dependencies></ivy-module>`,
			},
			deps: []string{
				"com.google.guava:guava:33.0.0-jre",
				"org.slf4j:slf4j-api:2.0.9",
				"junit:junit:4.13.2",
				"x:y:${missing.version} unchecked=unresolved property ${missing.version}",
			},
			repos: []string{central},
		},
		{
			name: "ivysettings resolvers",
			files: map[string]string{
				"ivysettings.xml": `<ivysettings>
  <property name="repo.host" value="maven.example.com"/>
  <credentials host="maven.example.com" username="u" passwd="secret"/>
  <resolvers>
    <chain name="main">
      <ibiblio name="company" m2compatible="true" root="https://user:pw@${repo.host}/releases/"/>
      <ibiblio name="legacy"/>
      <url name="custom"><artifact pattern="https://x.example.com/[module]/[artifact].[ext]"/></url>
      <filesystem name="local"><artifact pattern="/tmp/[module]/[artifact].[ext]"/></filesystem>
      <resolver ref="company"/>
    </chain>
  </resolvers>
</ivysettings>`,
				"ivy.xml": `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`,
			},
			deps:     []string{"a:b:1"},
			repos:    []string{"https://maven.example.com/releases/"},
			warnings: 3,
		},
		{
			name: "stock settings include and a settings file named in build.xml",
			files: map[string]string{
				"build.xml": `<project xmlns:ivy="antlib:org.apache.ivy.ant"><ivy:settings file="conf/my-ivysettings.xml"/></project>`,
				"conf/my-ivysettings.xml": `<ivysettings>
  <include url="${ivy.default.settings.dir}/ivysettings-public.xml"/>
  <include file="more.xml"/>
</ivysettings>`,
				"conf/more.xml": `<ivysettings><resolvers><ibiblio name="jitpack" root="https://jitpack.io/" m2compatible="true"/></resolvers></ivysettings>`,
				"ivy.xml":       `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`,
			},
			deps:  []string{"a:b:1"},
			repos: []string{central, "https://jitpack.io/"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, tc.files)
			m := module(t, p, "ivy")
			equal(t, "dependencies", summaries(m), tc.deps)
			equal(t, "repositories", urls(m.Repositories), tc.repos)
			if len(p.Warnings) != tc.warnings {
				t.Errorf("warnings: %q", p.Warnings)
			}
			for _, w := range p.Warnings {
				if strings.Contains(w, "secret") || strings.Contains(w, "pw@") {
					t.Errorf("credentials in warning %q", w)
				}
			}
		})
	}
}

func TestIvyLines(t *testing.T) {
	p := extractDir(t, map[string]string{"ivy.xml": "<ivy-module version=\"2.0\">\r\n<dependencies>\r\n\r\n<dependency\r\n org=\"a\" name=\"b\" rev=\"1\"/>\r\n</dependencies></ivy-module>"})
	d := module(t, p, "ivy").Dependencies[0]
	if d.Source == nil || d.Source.Line != 4 || !strings.HasSuffix(d.Source.File, "ivy.xml") {
		t.Fatalf("source: %+v", d.Source)
	}
}

func TestBuildXML(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		deps  []string
		repos []string
	}{
		{
			name: "resolver ant tasks with coords and attributes",
			files: map[string]string{"build.xml": `<?xml version="1.0" encoding="ISO-8859-1"?>
<project xmlns:resolver="antlib:org.apache.maven.resolver.ant" name="caf` + "\xe9" + `">
  <property name="lang3.version" value="3.18.0"/>
  <resolver:dependencies id="compile">
    <resolver:dependency coords="org.apache.commons:commons-lang3:${lang3.version}"/>
    <resolver:dependency coords="junit:junit:4.13.2:test"/>
    <resolver:dependency coords="io.netty:netty-transport-native-epoll:4.1.100.Final:jar:linux-x86_64:runtime"/>
    <resolver:dependency groupId="com.google.guava" artifactId="guava" version="33.0.0-jre" scope="provided">
      <resolver:exclusion coords="com.google.code.findbugs:jsr305"/>
    </resolver:dependency>
    <resolver:dependency coords="x:y:${nope}"/>
    <resolver:dependency refid="other"/>
  </resolver:dependencies>
  <target name="resolve"><resolver:resolve dependenciesref="compile"/></target>
</project>`},
			deps: []string{
				"org.apache.commons:commons-lang3:3.18.0",
				"junit:junit:4.13.2 scope=test",
				"io.netty:netty-transport-native-epoll:4.1.100.Final scope=runtime",
				"com.google.guava:guava:33.0.0-jre scope=provided",
				"x:y:${nope} unchecked=unresolved property ${nope}",
			},
			repos: []string{central},
		},
		{
			name: "BOM through dependencyManagement",
			files: map[string]string{"build.xml": `<project xmlns:repo='antlib:org.apache.maven.resolver.ant'>
  <repo:dependencyManagement id='dm'>
    <repo:dependencies>
      <repo:dependency groupId='org.junit' artifactId='junit-bom' version='5.12.2' type='pom' scope='import'/>
      <repo:dependency groupId='org.slf4j' artifactId='slf4j-api' version='2.0.9'/>
    </repo:dependencies>
  </repo:dependencyManagement>
  <repo:dependencies id='compile'>
    <repo:dependency groupId='org.slf4j' artifactId='slf4j-api'/>
    <repo:dependency groupId='org.junit.jupiter' artifactId='junit-jupiter-engine' scope='test'/>
  </repo:dependencies>
</project>`},
			deps: []string{
				"org.junit:junit-bom:5.12.2 kind=bom scope=import",
				"org.slf4j:slf4j-api:2.0.9 scope=dependencyManagement",
				"org.slf4j:slf4j-api: managed=dependencyManagement",
				"org.junit.jupiter:junit-jupiter-engine: scope=test managed=bom org.junit:junit-bom",
			},
			repos: []string{central},
		},
		{
			name: "declared repositories and resolve tasks",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <r:remoterepo id="company" url="https://deploy:token@repo.example.com/maven/"/>
  <r:remoterepos id="all"><r:remoterepo refid="company"/></r:remoterepos>
  <r:dependencies id="d"><r:dependency coords="a:b:1"/></r:dependencies>
  <target name="t">
    <r:resolve><r:remoterepos refid="all"/><r:dependencies refid="d"/></r:resolve>
    <r:deploy><r:remoterepo id="dist" url="https://dist.example.com/"/></r:deploy>
  </target>
</project>`},
			deps:  []string{"a:b:1"},
			repos: []string{"https://repo.example.com/maven/"},
		},
		{
			name: "repository definitions only count where a resolve uses them",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <r:remoterepo id="rao" url="https://repository.apache.org/content/groups/public/"/>
  <r:remoterepo id="distrepo" url="https://dist.example.com/"/>
  <r:remoterepo id="unused" url="https://unused.example.com/"/>
  <r:remoterepos id="all"><r:remoterepo refid="rao"/></r:remoterepos>
  <r:dependencies id="d"><r:dependency coords="a:b:1"/></r:dependencies>
  <target name="t">
    <r:resolve dependenciesref="d"/>
    <r:resolve><r:remoterepos refid="all"/><r:remoterepo refid="missing"/></r:resolve>
    <r:deploy><r:remoterepo refid="distrepo"/></r:deploy>
  </target>
</project>`},
			deps:  []string{"a:b:1"},
			repos: []string{central, "https://repository.apache.org/content/groups/public/"},
		},
		{
			name: "redefined resolver.repositories",
			files: map[string]string{"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant">
  <r:remoterepos id="resolver.repositories"><r:remoterepo id="mirror" url="https://mirror.example.com/maven2/"/></r:remoterepos>
  <r:dependencies id="d"><r:dependency coords="a:b:1"/></r:dependencies>
  <r:resolve dependenciesref="d"/>
</project>`},
			deps:  []string{"a:b:1"},
			repos: []string{"https://mirror.example.com/maven2/"},
		},
		{
			name: "maven-ant-tasks, imports and a dependencies text file",
			files: map[string]string{
				"build.xml": `<project xmlns:artifact="antlib:org.apache.maven.artifact.ant">
  <import file="common.xml"/>
  <import file="missing.xml" optional="true"/>
  <artifact:dependencies pathId="cp">
    <artifact:remoteRepository id="jboss" url="https://repository.jboss.org/nexus/content/groups/public/"/>
    <dependency groupId="junit" artifactId="junit" version="${junit.version}" scope="test"/>
    <dependency groupId="local" artifactId="tools" version="1.0" scope="system" systemPath="${basedir}/lib/tools.jar"/>
  </artifact:dependencies>
  <resolve xmlns="antlib:org.apache.maven.resolver.ant"><dependencies file="deps.txt"/></resolve>
</project>`,
				"common.xml": `<project><property name="junit.version" value="4.13.2"/></project>`,
				"deps.txt":   "# deps\norg.slf4j:slf4j-api:2.0.9 # logging\n\ncom.h2database:h2:2.2.224:test\n",
			},
			deps: []string{
				"junit:junit:4.13.2 scope=test",
				"local:tools:1.0 scope=system unchecked=system-scoped dependency",
				"org.slf4j:slf4j-api:2.0.9",
				"com.h2database:h2:2.2.224 scope=test",
			},
			// The plain <resolve> names no repositories, so Central is used too.
			repos: []string{"https://repository.jboss.org/nexus/content/groups/public/", central},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, tc.files)
			m := module(t, p, "build.xml")
			equal(t, "dependencies", summaries(m), tc.deps)
			equal(t, "repositories", urls(m.Repositories), tc.repos)
		})
	}
}

func TestInlineIvy(t *testing.T) {
	p := extractDir(t, map[string]string{"build.xml": `<project xmlns:ivy="antlib:org.apache.ivy.ant">
  <ivy:cachepath organisation="org.apache.commons" module="commons-lang3" revision="3.18.0" inline="true" pathid="p"/>
  <ivy:resolve><dependency org="junit" name="junit" rev="latest.release"/></ivy:resolve>
</project>`})
	m := module(t, p, "ivy")
	equal(t, "dependencies", summaries(m), []string{
		"org.apache.commons:commons-lang3:3.18.0",
		"junit:junit:latest.release unchecked=dynamic version",
	})
	equal(t, "repositories", urls(m.Repositories), []string{central})
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"ivy.xml", map[string]string{"ivy.xml": "<ivy-module/>"}, true},
		{"build.xml with resolver dependencies", map[string]string{"build.xml": `<project><r:dependency coords="a:b:1"/></project>`}, true},
		{"build.xml with inline ivy", map[string]string{"build.xml": `<project><ivy:cachepath inline="true"/></project>`}, true},
		{"plain build.xml", map[string]string{"build.xml": `<project><target name="compile"><javac srcdir="src"/></target></project>`}, false},
		{"ivy.xml in a subdirectory only", map[string]string{"sub/ivy.xml": "<ivy-module/>"}, false},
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
		{"malformed ivy.xml", map[string]string{"ivy.xml": "<ivy-module>\n<dependencies>\n<dependency org=\"a\" name=\"b\" rev=\"1\">\n</dependencies>\n</ivy-module>"}, "ivy.xml:4:"},
		{"bad coords", map[string]string{"build.xml": "<project>\n<dependencies>\n<dependency coords=\"a:b\"/>\n</dependencies></project>"}, "build.xml:3: bad dependency coordinates"},
		{"nothing declared", map[string]string{"build.xml": "<project/>"}, "no ivy.xml"},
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
		"ivy.xml": `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies>
<dependency org="com.google.guava" name="guava" rev="32.0.0-jre"/>
<dependency org="a" name="dyn" rev="latest.integration"/>
</dependencies></ivy-module>`,
		"build.xml": `<project xmlns:r="antlib:org.apache.maven.resolver.ant"><r:dependencies><r:dependency coords="junit:junit:4.13.2:test"/></r:dependencies></project>`,
	})
	client := fakeClient(func(_ context.Context, r model.Repository, g, a string) ([]string, error) {
		// Ivy's repositories are read through Ivy.
		if want := map[bool]string{true: model.ClientIvy, false: ""}[g != "junit"]; r.Client != want {
			t.Errorf("%s:%s: repository %+v, want client %q", g, a, r, want)
		}
		r.Client = ""
		if r != model.MavenCentral {
			t.Errorf("unexpected repository %+v", r)
		}
		switch g + ":" + a {
		case "com.google.guava:guava":
			return []string{"32.0.0-jre", "33.0.0-jre"}, nil
		case "junit:junit":
			return []string{"4.13.2"}, nil
		}
		return nil, nil
	})
	report := check.Run(context.Background(), p, check.Options{MetadataClient: client})
	var got []string
	for _, r := range report.Results {
		got = append(got, r.Module+" "+r.Dependency.Artifact+" "+r.Status+" "+r.Latest+r.Reason)
	}
	equal(t, "results", got, []string{
		"ivy guava outdated 33.0.0-jre",
		"ivy dyn unchecked dynamic version",
		"build.xml junit current ",
	})
	if len(report.Errors) > 0 {
		t.Errorf("errors: %v", report.Errors)
	}
}
