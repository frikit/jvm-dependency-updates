package ant

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Tests never read the real ANT_HOME, ~/.ant/lib or the ant on PATH.
func TestMain(m *testing.M) {
	noClasspath()
	os.Exit(m.Run())
}

func noClasspath() {
	lookupEnv = func(string) (string, bool) { return "", false }
	userHome = func() (string, error) { return "", errors.New("no home") }
	lookPath = func(string) (string, error) { return "", errors.New("not found") }
}

// writeJar writes a jar holding the classes.
func writeJar(t *testing.T, path string, classes ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, c := range classes {
		if _, err := w.Create(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

var (
	ivy26      = []string{ivyClass, ivy25Class}
	ivy24      = []string{ivyClass}
	httpClient = []string{httpClientClass}
)

// Ivy 2.5 and later read the repositories with Apache HttpClient 4 when
// its class loader finds HttpClient: on Ant's own class path ($ANT_HOME/lib,
// ~/.ant/lib, -lib, CLASSPATH), or on the <taskdef> class path when Ivy is
// loaded from there too (#43; observed with Ant 1.10.18, Ivy 2.5.3 and
// 2.6.0 and HttpClient 4.5.14).
func TestIvyClient(t *testing.T) {
	t.Cleanup(noClasspath)
	const ivyXML = `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`
	taskdef := func(cp string) string {
		return `<project xmlns:ivy="antlib:org.apache.ivy.ant">` + cp + `<target name="r"><ivy:resolve/></target></project>`
	}
	byRef := taskdef(`<path id="ivy.lib.path"><fileset dir="lib" includes="*.jar"/></path>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="ivy.lib.path"/>`)
	byAttr := taskdef(`<property name="ivy.jar" value="lib/ivy.jar"/>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${ivy.jar}"/>`)
	nested := taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant">
<classpath><pathelement location="lib/ivy.jar"/><fileset dir="hc"><include name="**/*.jar"/></fileset></classpath></taskdef>`)
	for _, tc := range []struct {
		name    string
		build   string
		jars    map[string][]string // relative to the build, or under "home/", "anthome/", "extra/"
		env     map[string]string
		antPath bool // ant on PATH, a Homebrew-style link to anthome/libexec
		want    string
	}{
		{"no HttpClient", byRef, map[string][]string{"lib/ivy.jar": ivy26}, nil, false, model.ClientIvy},
		{"the taskdef class path", byRef, map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"a nested class path", nested, map[string][]string{"lib/ivy.jar": ivy26, "hc/sub/httpclient-4.5.14.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"ANT_HOME/lib", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "anthome/lib/httpclient.jar": httpClient}, map[string]string{"ANT_HOME": "anthome"}, false, model.ClientIvyHTTPClient},
		{"the ant on PATH", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "anthome/libexec/lib/ant-launcher.jar": nil, "anthome/libexec/lib/httpclient.jar": httpClient}, nil, true, model.ClientIvyHTTPClient},
		{"~/.ant/lib", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "home/.ant/lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"-nouserlib", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "home/.ant/lib/httpclient.jar": httpClient}, map[string]string{"ANT_ARGS": "-nouserlib"}, false, model.ClientIvy},
		{"-lib in ANT_ARGS", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "extra/httpclient.jar": httpClient}, map[string]string{"ANT_ARGS": "-lib extra"}, false, model.ClientIvyHTTPClient},
		{"CLASSPATH", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "extra/httpclient.jar": httpClient}, map[string]string{"CLASSPATH": "extra/httpclient.jar"}, false, model.ClientIvyHTTPClient},
		{"-noclasspath", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "extra/httpclient.jar": httpClient}, map[string]string{"CLASSPATH": "extra/httpclient.jar", "ANT_ARGS": "-noclasspath"}, false, model.ClientIvy},
		// Ant's class loaders ask their parent first: Ivy on Ant's class
		// path does not see the taskdef's jars.
		{"Ivy on Ant's class path", byRef, map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient, "extra/ivy.jar": ivy26}, map[string]string{"ANT_ARGS": "-lib extra"}, false, model.ClientIvy},
		{"Ivy before 2.5", byRef, map[string][]string{"lib/ivy.jar": ivy24, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		// A path that refers to itself, an unknown path, a property that is
		// not set and a folder of classes are read as Ant reads them.
		{"a class folder", taskdef(`<path id="a"><path refid="a"/><path refid="none"/><pathelement path="${unset}"/><fileset dir="${unset}"/>
<pathelement location="lib/ivy.jar"/><pathelement location="classes"/></path>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="a"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "classes/empty.jar": nil, "classes/" + httpClientClass: nil}, nil, false, model.ClientIvyHTTPClient},
		{"ant on PATH outside an installation", byAttr, map[string][]string{"lib/ivy.jar": ivy26}, nil, true, model.ClientIvy},
		// Ant adds a CLASSPATH folder itself, not the jars in it: only -lib
		// reads a folder's jars (Launcher.addPath in Ant 1.10) (#43).
		{"a CLASSPATH folder", byAttr, map[string][]string{"lib/ivy.jar": ivy26, "extra/httpclient.jar": httpClient}, map[string]string{"CLASSPATH": "extra"}, false, model.ClientIvy},
		// A task's class path is relative to the project's basedir, also in
		// an imported file (#43).
		{"a taskdef in an imported file", `<project xmlns:ivy="antlib:org.apache.ivy.ant"><import file="build/ivy-tasks.xml"/><target name="r"><ivy:resolve/></target></project>`,
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"the project's basedir", `<project basedir="tools" xmlns:ivy="antlib:org.apache.ivy.ant"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="lib/ivy.jar:lib/httpclient.jar"/><target name="r"><ivy:resolve/></target></project>`,
			map[string][]string{"tools/lib/ivy.jar": ivy26, "tools/lib/httpclient.jar": httpClient, "lib/ivy.jar": ivy26}, nil, false, model.ClientIvyHTTPClient},
		// A fileset's patterns match the path below its folder, with Ant's
		// ** and excludes (#43).
		{"fileset excludes", taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib" includes="runtime/**/*.jar" excludes="**/httpclient*.jar"/></classpath></taskdef>`),
			map[string][]string{"lib/runtime/ivy.jar": ivy26, "lib/runtime/x/httpclient-4.5.14.jar": httpClient}, nil, false, model.ClientIvy},
		{"fileset folders", taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib"><include name="runtime/*.jar"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/runtime/ivy.jar": ivy26, "lib/other/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		// ${basedir} is the project's basedir too (ProjectHelper2 in Ant
		// 1.10.15 sets it from <project basedir>) (#43).
		{"the basedir property", `<project basedir="tools" xmlns:ivy="antlib:org.apache.ivy.ant"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${basedir}/lib/ivy.jar:${basedir}/lib/httpclient.jar"/><target name="r"><ivy:resolve/></target></project>`,
			map[string][]string{"tools/lib/ivy.jar": ivy26, "tools/lib/httpclient.jar": httpClient, "lib/ivy.jar": ivy26}, nil, false, model.ClientIvyHTTPClient},
		// Properties in a fileset's patterns are expanded (#43).
		{"fileset excludes from a property", taskdef(`<property name="excluded.jars" value="**/httpclient*.jar"/><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib" includes="**/*.jar" excludes="${excluded.jars}"><exclude name="${excluded.jars}"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/x/httpclient-4.5.14.jar": httpClient}, nil, false, model.ClientIvy},
		// The launcher puts CLASSPATH and -lib before ~/.ant/lib and
		// $ANT_HOME/lib (Launcher.getJarArray in Ant 1.10.15): the first
		// Ivy wins (#43).
		{"-lib before ANT_HOME/lib", byAttr, map[string][]string{"anthome/lib/ivy.jar": ivy24, "extra/ivy.jar": ivy26, "extra/httpclient.jar": httpClient},
			map[string]string{"ANT_HOME": "anthome", "ANT_ARGS": "-lib extra"}, false, model.ClientIvyHTTPClient},
		{"~/.ant/lib before ANT_HOME/lib", byAttr, map[string][]string{"anthome/lib/ivy.jar": ivy24, "home/.ant/lib/ivy.jar": ivy26, "home/.ant/lib/httpclient.jar": httpClient},
			map[string]string{"ANT_HOME": "anthome"}, false, model.ClientIvyHTTPClient},
		{"another taskdef", taskdef(`<taskdef name="x" classname="com.example.X" classpath="lib/httpclient.jar"/>`), map[string][]string{"lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		// A nested <include> or <exclude> counts only when its if and unless
		// hold (PatternSet.NameEntry.valid in Ant 1.10) (#43).
		{"exclude if, property unset", taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib"><exclude name="**/httpclient*.jar" if="use.jdk"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"exclude if, property set", taskdef(`<property name="use.jdk" value="anything"/><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib"><exclude name="**/httpclient*.jar" if="use.jdk"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		{"exclude unless, property unset", taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib"><exclude name="**/httpclient*.jar" unless="use.hc"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		{"exclude unless, property set", taskdef(`<property name="use.hc" value="x"/><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib"><exclude name="**/httpclient*.jar" unless="use.hc"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"include if false", taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><pathelement location="lib/ivy.jar"/><fileset dir="hc"><include name="*.jar" if="false"/></fileset></classpath></taskdef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "hc/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		// Each taskdef has a loader of its own: HttpClient on another Ivy
		// task's class path is not on the resolve task's (#43).
		{"separate Ivy taskdefs", taskdef(`<taskdef name="resolve" classname="org.apache.ivy.ant.IvyResolve" uri="antlib:org.apache.ivy.ant" classpath="lib/ivy.jar"/>
<taskdef name="report" classname="org.apache.ivy.ant.IvyReport" uri="antlib:org.apache.ivy.ant" classpath="lib/ivy.jar:lib/httpclient.jar"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		// A loader shared through loaderref is made by the first definition
		// that runs with it, whatever that defines; a later one's class path
		// is ignored (ClasspathUtils.getClassLoaderForPath in Ant 1.10.15;
		// observed with Ant 1.10.15, Ivy 2.5.3 and HttpClient 4.5.14: Ivy sent
		// US-ASCII credentials) (#54).
		{"a shared loader made by another definition", taskdef(`<typedef name="x" classname="com.example.X" loaderref="shared"><classpath><fileset dir="lib" includes="*.jar"/></classpath></typedef>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"a shared loader made by Ivy's definition", taskdef(`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/>
<typedef name="x" classname="com.example.X" loaderref="shared"><classpath><fileset dir="lib" includes="*.jar"/></classpath></typedef>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
		{"a shared loader made by a componentdef", taskdef(`<componentdef name="x" classname="com.example.X" loaderref="shared" classpath="lib/ivy.jar:lib/httpclient.jar"/>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		// Definitions outside targets run while Ant parses the file, before
		// any target (#54).
		{"a shared loader made outside a target", `<project xmlns:ivy="antlib:org.apache.ivy.ant"><target name="init"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/></target>
<typedef name="x" classname="com.example.X" loaderref="shared"><classpath><fileset dir="lib" includes="*.jar"/></classpath></typedef>
<target name="r" depends="init"><ivy:resolve/></target></project>`,
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		// With the property ant.reuse.loader set, a classpathref keeps its
		// loader under "ant.loader." and the path's id (#54).
		{"ant.reuse.loader", taskdef(`<property name="ant.reuse.loader" value="true"/><path id="ivy.path"><pathelement location="lib/ivy.jar"/></path>
<typedef name="x" classname="com.example.X" loaderref="ant.loader.ivy.path" classpath="lib/ivy.jar:lib/httpclient.jar"/>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="ivy.path"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		// A reference named by a property is expanded (#54).
		{"a shared loader's classpathref from a property", taskdef(`<property name="cp.id" value="all"/><path id="all"><fileset dir="lib" includes="*.jar"/></path>
<typedef name="x" classname="com.example.X" loaderref="shared" classpathref="${cp.id}"/>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvyHTTPClient},
		{"no ant.reuse.loader", taskdef(`<path id="ivy.path"><pathelement location="lib/ivy.jar"/></path>
<typedef name="x" classname="com.example.X" loaderref="ant.loader.ivy.path" classpath="lib/ivy.jar:lib/httpclient.jar"/>
<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="ivy.path"/>`),
			map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}, nil, false, model.ClientIvy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"ivy.xml": ivyXML, "build.xml": tc.build,
				"build/ivy-tasks.xml": `<project><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="lib/ivy.jar;lib/httpclient.jar"/></project>`,
				"tools/ivy.xml":       ivyXML})
			for jar, classes := range tc.jars {
				writeJar(t, filepath.Join(dir, filepath.FromSlash(jar)), classes...)
			}
			lookupEnv = func(name string) (string, bool) {
				v, ok := tc.env[name]
				switch name {
				case "ANT_HOME", "CLASSPATH":
					if ok {
						v = filepath.Join(dir, v)
					}
				case "ANT_ARGS":
					if v == "-lib extra" {
						v = "-lib " + filepath.Join(dir, "extra")
					}
				}
				return v, ok
			}
			userHome = func() (string, error) { return filepath.Join(dir, "home"), nil }
			lookPath = func(string) (string, error) { return "", errors.New("not found") }
			if tc.antPath {
				if runtime.GOOS == "windows" {
					t.Skip("symbolic links")
				}
				// Homebrew links bin/ant to a script beside libexec, which
				// holds the installation.
				os.MkdirAll(filepath.Join(dir, "anthome", "bin"), 0o755)
				os.WriteFile(filepath.Join(dir, "anthome", "bin", "ant"), []byte("#!/bin/sh\nexec libexec/bin/ant\n"), 0o755)
				os.MkdirAll(filepath.Join(dir, "path"), 0o755)
				link := filepath.Join(dir, "path", "ant")
				if err := os.Symlink(filepath.Join(dir, "anthome", "bin", "ant"), link); err != nil {
					t.Fatal(err)
				}
				lookPath = func(string) (string, error) { return link, nil }
			}
			got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			repos := module(t, got, "ivy").Repositories
			if len(repos) != 1 || repos[0].Client != tc.want {
				t.Errorf("repositories %+v, want client %q", repos, tc.want)
			}
		})
	}
}

// Ant's own patterns: ** is any number of folders, * and ? stay within
// one, a pattern ending in / is that folder's tree, and a pattern without
// a folder matches only the fileset's own folder (#43).
func TestAntPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"*.jar", "a.jar", true},
		{"*.jar", "sub/a.jar", false},
		{"**/*.jar", "a.jar", true},
		{"**/*.jar", "x/y/a.jar", true},
		{"runtime/**/*.jar", "runtime/a.jar", true},
		{"runtime/**/*.jar", "runtime/x/y/a.jar", true},
		{"runtime/**/*.jar", "other/a.jar", false},
		{"runtime/", "runtime/x/a.jar", true},
		{"**/httpclient*.jar", "runtime/x/httpclient-4.5.14.jar", true},
		{"r?ntime/*.jar", "runtime/a.jar", true},
		{"**", "x/a.jar", true},
		{`runtime\*.jar`, "runtime/a.jar", true},
	} {
		if got := antMatch(tc.pattern, tc.path); got != tc.want {
			t.Errorf("antMatch(%q, %q) = %v", tc.pattern, tc.path, got)
		}
	}
}

// A task's path is split as Ant's PathTokenizer splits it: at ; and :,
// keeping a Windows drive letter's colon on Windows (#43).
func TestAntPathTokens(t *testing.T) {
	for _, tc := range []struct {
		in   string
		dos  bool
		want []string
	}{
		{"lib/ivy.jar:lib/hc.jar;x", false, []string{"lib/ivy.jar", "lib/hc.jar", "x"}},
		{`C:\lib\ivy.jar:D:\lib\hc.jar`, true, []string{`C:\lib\ivy.jar`, `D:\lib\hc.jar`}},
		{`C:\lib\ivy.jar;c:/x`, true, []string{`C:\lib\ivy.jar`, "c:/x"}},
		{`a:b`, true, []string{"a", "b"}},
		{`C:\x`, false, []string{"C", `\x`}},
		{"", false, nil},
	} {
		if got := antPathTokens(tc.in, tc.dos); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("antPathTokens(%q, %v) = %q, want %q", tc.in, tc.dos, got, tc.want)
		}
	}
}

// A fileset whose folder has an unresolved property gives nothing; an
// absolute path is taken as it is (#43).
func TestTaskPaths(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"lib/a.jar": "x"})
	b := &build{props: &props{}, basedir: filepath.Join(dir, "elsewhere")}
	if got := b.fileset(&node{attrs: map[string]string{"dir": "${missing}"}}); got != nil {
		t.Errorf("fileset %q", got)
	}
	abs := filepath.Join(dir, "lib")
	if got := b.resolve(abs); got != abs {
		t.Errorf("resolve %q", got)
	}
	if got := b.fileset(&node{attrs: map[string]string{"dir": abs}}); len(got) != 1 {
		t.Errorf("fileset %q", got)
	}
}
