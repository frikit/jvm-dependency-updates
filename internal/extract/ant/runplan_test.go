package ant

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"time"
)

// The cases were run with Ant 1.10.15, Ivy 2.5.3 and HttpClient 4.5.14
// against a logging server, the client told apart by its requests (#97);
// the script components other than <script> share its ScriptRunnerHelper
// (Ant 1.10.15 sources).
const (
	planIvyXML = `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`
	jdkDef     = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="lib/ivy.jar"/>`
	hcDef      = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
	ivyUse     = `<ivy:settings file="ivysettings.xml"/><ivy:resolve/>`
	// planSettings resolve from Maven Central.
	planSettings = `<ivysettings><resolvers><ibiblio name="central" m2compatible="true"/></resolvers><settings defaultResolver="central"/></ivysettings>`
)

func planProject(attrs, body string) string {
	return `<project ` + attrs + ` xmlns:ivy="antlib:org.apache.ivy.ant">` + body + `</project>`
}

// planClient extracts the build and returns the client of Ivy's
// repositories and the warnings.
func planClient(t *testing.T, build string, jars map[string][]string) (string, []string) {
	t.Helper()
	t.Cleanup(noClasspath)
	dir := t.TempDir()
	// The settings ivyUse names: Ivy fails without them (#144).
	write(t, dir, map[string]string{"build.xml": build, "ivy.xml": planIvyXML, "ivysettings.xml": planSettings})
	if jars == nil {
		jars = map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient}
	}
	for name, classes := range jars {
		writeJar(t, filepath.Join(dir, filepath.FromSlash(name)), classes...)
	}
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	repos := module(t, got, "ivy").Repositories
	if len(repos) != 1 {
		t.Fatalf("repositories %+v", repos)
	}
	return repos[0].Client, got.Warnings
}

// Ivy's definition is the one that runs: a definition in a target Ant does
// not run counts for nothing, and of two that run before the first Ivy
// task the later one wins, as it replaces the tasks the earlier defined.
func TestIvyDefinitionThatRuns(t *testing.T) {
	for _, tc := range []struct {
		name, build, want string
	}{
		{"an unused target written first", planProject(`default="r"`,
			`<target name="unused">`+hcDef+`</target><target name="setup">`+jdkDef+`</target><target name="r" depends="setup">`+ivyUse+`</target>`),
			model.ClientIvy},
		{"a target after the top level", planProject(`default="r"`,
			jdkDef+`<target name="setup">`+hcDef+`</target><target name="r" depends="setup">`+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
		{"the top level before a target", planProject(`default="r"`,
			hcDef+`<target name="setup">`+jdkDef+`</target><target name="r" depends="setup">`+ivyUse+`</target>`),
			model.ClientIvy},
		{"two at the top level", planProject(`default="r"`,
			jdkDef+hcDef+`<target name="r">`+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
		{"after the first Ivy task", planProject(`default="r"`,
			`<target name="r">`+jdkDef+ivyUse+hcDef+`</target>`),
			model.ClientIvy},
		// Not run: Ant cannot define the Ivy tasks then. jvmup takes the
		// first definition in the files.
		{"only in an unused target", planProject(`default="r"`,
			`<target name="unused">`+hcDef+`</target><target name="r">`+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := planClient(t, tc.build, nil); got != tc.want {
				t.Errorf("client %q, want %q", got, tc.want)
			}
		})
	}
}

// A target's if and unless see the properties set outside targets and in
// the targets that ran before it, not those of a target that never runs.
func TestIvyLoaderIfProperties(t *testing.T) {
	const (
		maker  = `<typedef name="x" classname="com.example.X" loaderref="L" classpath="lib/ivy.jar"/>`
		shared = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="L" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
	)
	build := func(depends string) string {
		return planProject(`default="r"`, `<target name="flag"><property name="use.jdk" value="true"/></target>`+
			`<target name="setup" if="use.jdk">`+maker+`</target>`+
			`<target name="r" depends="`+depends+`">`+shared+ivyUse+`</target>`)
	}
	for _, tc := range []struct{ depends, want string }{
		{"setup", model.ClientIvyHTTPClient},
		{"flag,setup", model.ClientIvy},
		{"setup,flag", model.ClientIvyHTTPClient},
	} {
		t.Run(tc.depends, func(t *testing.T) {
			if got, _ := planClient(t, build(tc.depends), nil); got != tc.want {
				t.Errorf("client %q, want %q", got, tc.want)
			}
		})
	}
	// Of two targets that set a property, the one that runs first wins,
	// wherever it is written.
	for _, tc := range []struct{ depends, want string }{
		{"dep,x", model.ClientIvyHTTPClient},
		{"x,dep", model.ClientIvy},
	} {
		build := planProject(`default="r"`, `<target name="x"><property name="cp" value="lib/ivy.jar"/></target>`+
			`<target name="dep"><property name="cp" value="lib/ivy.jar:lib/httpclient.jar"/></target>`+
			`<target name="r" depends="`+tc.depends+`"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${cp}"/>`+ivyUse+`</target>`)
		if got, _ := planClient(t, build, nil); got != tc.want {
			t.Errorf("depends %s: client %q, want %q", tc.depends, got, tc.want)
		}
	}
	// In the same target, a property counts for a definition written after
	// it, here in a fileset's include if.
	fileset := `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant"><classpath><fileset dir="lib">` +
		`<include name="ivy.jar"/><include name="httpclient.jar" if="hc"/></fileset></classpath></taskdef>`
	for _, tc := range []struct{ name, body, want string }{
		{"property after", fileset + `<property name="hc" value="true"/>`, model.ClientIvy},
		{"property before", `<property name="hc" value="true"/>` + fileset, model.ClientIvyHTTPClient},
	} {
		if got, _ := planClient(t, planProject(`default="r"`, `<target name="r">`+tc.body+ivyUse+`</target>`), nil); got != tc.want {
			t.Errorf("%s: client %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Under ant.reuse.loader, a <script> (and the other script components)
// with a classpathref, and XSLT's <factory><attribute classloaderforpath>,
// make the loader "ant.loader.<id>" when they run, which a definition with
// that classpathref then shares; without the property they share nothing.
func TestIvyLoaderScriptAndXSLT(t *testing.T) {
	const (
		reuse = `<property name="ant.reuse.loader" value="true"/>`
		cp    = `<path id="cp"><pathelement location="lib/ivy.jar"/><pathelement location="lib/groovy.jar"/></path>`
		ivy   = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="cp"><classpath><pathelement location="lib/httpclient.jar"/></classpath></taskdef>`
	)
	jars := map[string][]string{"lib/ivy.jar": ivy26, "lib/httpclient.jar": httpClient, "lib/groovy.jar": {"groovy/lang/Script.class"}}
	for _, tc := range []struct {
		name, build, want string
	}{
		{"script", planProject(`default="r"`, reuse+cp+`<target name="setup"><script language="groovy" classpathref="cp">x</script></target><target name="r" depends="setup">`+ivy+ivyUse+`</target>`),
			model.ClientIvy},
		{"script that does not run", planProject(`default="r"`, reuse+cp+`<target name="setup"><script language="groovy" classpathref="cp">x</script></target><target name="r">`+ivy+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
		{"script without ant.reuse.loader", planProject(`default="r"`, cp+`<target name="setup"><script language="groovy" classpathref="cp">x</script></target><target name="r" depends="setup">`+ivy+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
		{"scriptcondition", planProject(`default="r"`, reuse+cp+`<target name="setup"><condition property="c"><scriptcondition language="groovy" classpathref="cp">x</scriptcondition></condition></target><target name="r" depends="setup">`+ivy+ivyUse+`</target>`),
			model.ClientIvy},
		{"xslt", planProject(`default="r"`, reuse+cp+`<target name="setup"><xslt in="a.xml" out="b.xml" style="s.xsl" failOnError="false"><factory><attribute name="x" classloaderforpath="cp"/></factory></xslt></target><target name="r" depends="setup">`+ivy+ivyUse+`</target>`),
			model.ClientIvy},
		{"xslt at the top level", planProject(`default="r"`, reuse+cp+`<xslt in="a.xml" out="b.xml" style="s.xsl" failOnError="false"><factory><attribute name="x" classloaderforpath="cp"/></factory></xslt><target name="r">`+ivy+ivyUse+`</target>`),
			model.ClientIvy},
		{"scriptcondition at the top level", planProject(`default="r"`, reuse+cp+`<condition property="c"><scriptcondition language="groovy" classpathref="cp">x</scriptcondition></condition><target name="r">`+ivy+ivyUse+`</target>`),
			model.ClientIvy},
		{"xslt in a macrodef", planProject(`default="r"`, reuse+cp+`<macrodef name="m"><sequential><xslt in="a.xml" out="b.xml" style="s.xsl"><factory><attribute name="x" classloaderforpath="cp"/></factory></xslt></sequential></macrodef><target name="r">`+ivy+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
		{"xslt without ant.reuse.loader", planProject(`default="r"`, cp+`<target name="setup"><xslt in="a.xml" out="b.xml" style="s.xsl"><factory><attribute name="x" classloaderforpath="cp"/></factory></xslt></target><target name="r" depends="setup">`+ivy+ivyUse+`</target>`),
			model.ClientIvyHTTPClient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := planClient(t, tc.build, jars); got != tc.want {
				t.Errorf("client %q, want %q", got, tc.want)
			}
		})
	}
}

// A definition in a target that Ant does not run by default, which makes
// Ivy's shared loader with a class path that gives Ivy another client,
// gets a warning: run by name first (ant other r), it makes the loader.
func TestIvyLoaderRunByName(t *testing.T) {
	const shared = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="L" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
	for _, tc := range []struct {
		name, cp string
		warn     bool
	}{
		{"another client", "lib/ivy.jar", true},
		{"the same client", "lib/ivy.jar:lib/httpclient.jar", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := planProject(`default="r"`, `<target name="other"><typedef name="x" classname="com.example.X" loaderref="L" classpath="`+tc.cp+`"/></target>`+
				`<target name="r">`+shared+ivyUse+`</target>`)
			got, warnings := planClient(t, build, nil)
			if got != model.ClientIvyHTTPClient {
				t.Errorf("client %q", got)
			}
			warned := false
			for _, w := range warnings {
				if strings.Contains(w, `target "other"`) {
					warned = true
					if !strings.Contains(w, `class loader "L"`) || !strings.Contains(w, "ant other") || !strings.Contains(w, "the JDK's HTTP client rather than Apache HttpClient") {
						t.Errorf("warning %q", w)
					}
				}
			}
			if warned != tc.warn {
				t.Errorf("warnings %q, want the warning: %v", warnings, tc.warn)
			}
		})
	}
}

// Without a default target, the first target that uses an Ivy task and
// runs: one whose if does not hold is passed over for the next.
func TestIvyPlanSkipsTargetThatDoesNotRun(t *testing.T) {
	build := planProject(``, `<target name="a" if="not.set">`+hcDef+ivyUse+`</target><target name="b">`+jdkDef+ivyUse+`</target>`)
	if got, _ := planClient(t, build, nil); got != model.ClientIvy {
		t.Errorf("client %q", got)
	}
}

// An Ivy task outside targets runs as Ant reads the files, before any
// target: a definition outside targets after it, also one in a file
// imported after it, comes too late for it (#115).
func TestIvyPlanTopLevelUse(t *testing.T) {
	const resolve = `<ivy:resolve inline="true" organisation="a" module="b" revision="1"/>`
	importHC := `<project name="other" xmlns:ivy="antlib:org.apache.ivy.ant">` + hcDef + `</project>`
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a definition after the task", map[string]string{"build.xml": planProject(`default="r"`,
			jdkDef+resolve+hcDef+`<target name="r">`+ivyUse+`</target>`)}, model.ClientIvy},
		{"a definition before the task", map[string]string{"build.xml": planProject(`default="r"`,
			jdkDef+hcDef+resolve+`<target name="r"/>`)}, model.ClientIvyHTTPClient},
		{"a file imported after the task", map[string]string{"build.xml": planProject(`default="r"`,
			jdkDef+resolve+`<import file="other.xml"/><target name="r">`+ivyUse+`</target>`), "other.xml": importHC}, model.ClientIvy},
		{"a file imported before the task", map[string]string{"build.xml": planProject(`default="r"`,
			jdkDef+`<import file="other.xml"/>`+resolve+`<target name="r"/>`), "other.xml": importHC}, model.ClientIvyHTTPClient},
		{"a definition in a target", map[string]string{"build.xml": planProject(`default="r"`,
			jdkDef+resolve+`<target name="r">`+hcDef+ivyUse+`</target>`)}, model.ClientIvy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(noClasspath)
			dir := t.TempDir()
			tc.files["ivy.xml"], tc.files["ivysettings.xml"] = planIvyXML, planSettings
			write(t, dir, tc.files)
			writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
			writeJar(t, filepath.Join(dir, "lib", "httpclient.jar"), httpClient...)
			got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if c := module(t, got, "ivy").Repositories[0].Client; c != tc.want {
				t.Errorf("client %q, want %q", c, tc.want)
			}
		})
	}
}

// Ivy's definition is the last that registers the task the build uses, by
// its name and namespace, not the last that defines Ivy's resolve task
// (observed with Ant 1.10.15 and Ivy 2.5.3) (#115).
func TestIvyPlanTaskName(t *testing.T) {
	for _, tc := range []struct {
		name, build, want string
	}{
		{"another name after Ivy's namespace", planProject(`default="r"`,
			jdkDef+`<taskdef name="hcresolve" classname="org.apache.ivy.ant.IvyResolve" classpath="lib/ivy.jar:lib/httpclient.jar"/>`+
				`<target name="r">`+ivyUse+`</target>`), model.ClientIvy},
		{"the task of that name", planProject(`default="r"`,
			jdkDef+`<taskdef name="hcresolve" classname="org.apache.ivy.ant.IvyResolve" classpath="lib/ivy.jar:lib/httpclient.jar"/>`+
				`<target name="r"><hcresolve/></target>`), model.ClientIvyHTTPClient},
		{"another namespace", `<project default="r" xmlns:ivy="antlib:org.apache.ivy.ant" xmlns:x="urn:x">` +
			`<taskdef name="resolve" uri="urn:x" classname="org.apache.ivy.ant.IvyResolve" classpath="lib/ivy.jar"/>` + hcDef +
			`<target name="r"><x:resolve/></target></project>`, model.ClientIvy},
		{"an antlib in another namespace", `<project default="r" xmlns:x="urn:x">` +
			`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="urn:x" classpath="lib/ivy.jar:lib/httpclient.jar"/>` + jdkDef +
			`<target name="r"><x:resolve/></target></project>`, model.ClientIvyHTTPClient},
		{"an antlib in the default namespace", `<project default="r">` +
			`<taskdef resource="org/apache/ivy/ant/antlib.xml" classpath="lib/ivy.jar"/>` + hcDef +
			`<target name="r"><resolve/></target></project>`, model.ClientIvy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := planClient(t, tc.build, nil); got != tc.want {
				t.Errorf("client %q, want %q", got, tc.want)
			}
		})
	}
}

// The warning runs the target as Ant would before the default ones: when
// that changes nothing, it says nothing (#115).
func TestIvyLoaderRunByNameSimulated(t *testing.T) {
	const (
		shared = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="L" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
		jdk    = `<typedef name="x" classname="com.example.X" loaderref="L" classpath="lib/ivy.jar"/>`
		hc     = `<typedef name="y" classname="com.example.Y" loaderref="L" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
		r      = `<target name="r">` + shared + ivyUse + `</target>`
	)
	for _, tc := range []struct {
		name, body string
		warn       bool
	}{
		{"made at the top level", hc + `<target name="other">` + jdk + `</target>` + r, false},
		{"a target that is disabled", `<target name="other" if="not.set">` + jdk + `</target>` + r, false},
		{"its depends make the loader first", `<target name="init">` + hc + `</target><target name="other" depends="init">` + jdk + `</target>` + r, false},
		{"its depends make it with another client", `<target name="init">` + jdk + `</target><target name="other" depends="init">` + hc + `</target>` + r, true},
		{"made first by the target", `<target name="other">` + jdk + `</target>` + r, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, warnings := planClient(t, planProject(`default="r"`, tc.body), nil)
			warned := false
			for _, w := range warnings {
				warned = warned || strings.Contains(w, "Ant does not run that target by default")
			}
			if warned != tc.warn {
				t.Errorf("warnings %q, want the warning: %v", warnings, tc.warn)
			}
		})
	}
}

// ant.reuse.loader and Ant's other properties also come from -D in
// ANT_ARGS (also -Dname value) and from the JVM's system properties
// (ANT_OPTS, JAVA_TOOL_OPTIONS), any value counting; ANT_OPTS and ANT_ARGS
// also from Ant's rc files (observed with Ant 1.10.15 and Ivy 2.5.3: each
// of these made the class path's first loader Ivy's) (#115).
func TestIvyLoaderReuseFromEnvironment(t *testing.T) {
	const body = `<path id="cp"><pathelement location="lib/ivy.jar"/></path>` +
		`<typedef name="x" classname="com.example.X" classpathref="cp"/>` +
		`<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="cp"><classpath><pathelement location="lib/httpclient.jar"/></classpath></taskdef>` + ivyUse + `</target>`
	rcFile := ".antrc"
	if runtime.GOOS == "windows" {
		rcFile = "antrc_pre.bat"
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		rc   string
		want string
	}{
		{"not set", nil, "", model.ClientIvyHTTPClient},
		{"ANT_ARGS", map[string]string{"ANT_ARGS": "-Dant.reuse.loader=false"}, "", model.ClientIvy},
		{"ANT_ARGS, the value apart", map[string]string{"ANT_ARGS": "-emacs -Dant.reuse.loader x"}, "", model.ClientIvy},
		{"ANT_OPTS", map[string]string{"ANT_OPTS": "-Dant.reuse.loader"}, "", model.ClientIvy},
		{"JAVA_TOOL_OPTIONS", map[string]string{"JAVA_TOOL_OPTIONS": "-Dant.reuse.loader=1"}, "", model.ClientIvy},
		{"ANT_OPTS from the rc file", nil, "ANT_OPTS=-Dant.reuse.loader=true", model.ClientIvy},
		{"ANT_ARGS from the rc file", nil, "ANT_ARGS=-Dant.reuse.loader=true", model.ClientIvy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			home := filepath.Join(dir, "home")
			if tc.rc != "" {
				text := tc.rc + "\n"
				if runtime.GOOS == "windows" {
					text = "set " + text
				}
				write(t, home, map[string]string{rcFile: text})
			}
			env := map[string]string{"HOME": home, "USERPROFILE": home, "ANT_HOME": filepath.Join(dir, "anthome")}
			for k, v := range tc.env {
				env[k] = v
			}
			write(t, dir, map[string]string{"build.xml": planProject(`default="r"`, body), "ivy.xml": planIvyXML, "ivysettings.xml": planSettings})
			writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
			writeJar(t, filepath.Join(dir, "lib", "httpclient.jar"), httpClient...)
			lookupEnv = func(n string) (string, bool) { v, ok := env[n]; return v, ok }
			t.Cleanup(noClasspath)
			got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if c := module(t, got, "ivy").Repositories[0].Client; c != tc.want {
				t.Errorf("client %q, want %q", c, tc.want)
			}
		})
	}
}

// -lib in an ANT_ARGS that ~/.antrc sets counts for Ant's class path, and
// a line of the file jvmup cannot read is warned about (#115).
func TestAntrcClassPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell rc file")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	write(t, home, map[string]string{".antrc": "ANT_ARGS=\"-lib " + filepath.Join(dir, "extra") + "\"\ncase x in *) ANT_OPTS=-Dx ;; esac\n"})
	write(t, dir, map[string]string{"build.xml": planProject(`default="r"`, `<target name="r">`+jdkDef+ivyUse+`</target>`), "ivy.xml": planIvyXML, "ivysettings.xml": planSettings})
	writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
	writeJar(t, filepath.Join(dir, "extra", "httpclient.jar"), httpClient...)
	env := map[string]string{"HOME": home, "ANT_HOME": filepath.Join(dir, "anthome")}
	lookupEnv = func(n string) (string, bool) { v, ok := env[n]; return v, ok }
	t.Cleanup(noClasspath)
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// HttpClient on Ant's own class path, which the -lib adds, is found
	// from Ivy's loader, whose parent that is.
	if c := module(t, got, "ivy").Repositories[0].Client; c != model.ClientIvyHTTPClient {
		t.Errorf("client %q", c)
	}
	warned := false
	for _, w := range got.Warnings {
		warned = warned || strings.Contains(w, "~/.antrc line 2")
	}
	if !warned {
		t.Errorf("warnings %q", got.Warnings)
	}
}

// Ant expands a <property>'s value when it sets the property, with the
// properties set by then, and keeps it: outside targets those set before
// it outside targets, in a target those set when the target runs; a
// reference to a property set later stays as written (observed with Ant
// 1.10.15 and <echo>) (#115).
func TestPropertyExpandedWhenSet(t *testing.T) {
	for _, tc := range []struct{ depends, want string }{
		{"x,y", model.ClientIvyHTTPClient},
		{"y,x", model.ClientIvy},
	} {
		build := planProject(`default="r"`, `<target name="x"><property name="hc" value="lib/httpclient.jar"/></target>`+
			`<target name="y"><property name="cp" value="lib/ivy.jar:${hc}"/></target>`+
			`<target name="r" depends="`+tc.depends+`"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${cp}"/>`+ivyUse+`</target>`)
		if got, _ := planClient(t, build, nil); got != tc.want {
			t.Errorf("depends %s: client %q, want %q", tc.depends, got, tc.want)
		}
	}
	// Outside targets: a property of a target, or one set later, is not set
	// yet.
	build := planProject(`default="r"`, `<target name="x"><property name="hc" value="lib/httpclient.jar"/></target>`+
		`<property name="cp" value="lib/ivy.jar:${hc}"/><property name="late" value="${later}"/><property name="later" value="lib/httpclient.jar"/>`+
		`<target name="r" depends="x"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${cp}:${late}"/>`+ivyUse+`</target>`)
	if got, _ := planClient(t, build, nil); got != model.ClientIvy {
		t.Errorf("outside targets: client %q", got)
	}
	// A dependency's version names a property whose value names one set
	// later: it stays unresolved.
	dir := t.TempDir()
	write(t, dir, map[string]string{"build.xml": `<project xmlns:resolver="antlib:org.apache.maven.resolver.ant">` +
		`<property name="v" value="${version}"/><property name="version" value="1.0"/>` +
		`<resolver:resolve><dependencies><dependency groupId="com.example" artifactId="lib" version="${v}"/></dependencies></resolver:resolve></project>`})
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d := module(t, got, "build.xml").Dependencies[0]; d.UncheckedReason != "unresolved property ${version}" {
		t.Errorf("dependency %+v", d)
	}
}

// A property file's values are expanded as Ant loads it, with the
// properties set by then and the file's own, and its path too (observed
// with Ant 1.10.15 and <echo>) (#115).
func TestPropertyFileExpandedWhenLoaded(t *testing.T) {
	dep := `<resolver:resolve><dependencies><dependency groupId="com.example" artifactId="lib" version="${v}"/></dependencies></resolver:resolve>`
	for _, tc := range []struct {
		name, build, props, want, unresolved string
	}{
		{name: "a property set before", build: `<property name="a" value="1"/><property name="v" value="${a}.0"/>`, want: "1.0"},
		{name: "file: one set before and its own", build: `<property name="a" value="1"/><property file="a.properties"/>`,
			props: "w=${a}.2\nv=${w}.3\n", want: "1.2.3"},
		{name: "file: one set later", build: `<property file="a.properties"/><property name="later" value="1.0"/>`,
			props: "v=${later}\n", unresolved: "unresolved property ${later}"},
		{name: "file: its path names one set later", build: `<property file="${d}/a.properties"/><property name="d" value="."/><property name="v" value="2.0"/>`,
			props: "v=1.0\n", want: "2.0"},
		{name: "file: its path names one set in a target", build: `<target name="x"><property name="d" value="."/></target><property file="${d}/a.properties"/><property name="v" value="2.0"/>`,
			props: "v=1.0\n", want: "2.0"},
		{name: "file: its path names one set before", build: `<property name="d" value="."/><property file="${d}/a.properties"/><property name="v" value="2.0"/>`,
			props: "v=1.0\n", want: "1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"build.xml": `<project xmlns:resolver="antlib:org.apache.maven.resolver.ant">` + tc.build + dep + `</project>`}
			if tc.props != "" {
				files["a.properties"] = tc.props
			}
			write(t, dir, files)
			got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			d := module(t, got, "build.xml").Dependencies[0]
			if d.Version != tc.want && tc.want != "" || d.UncheckedReason != tc.unresolved {
				t.Errorf("version %q (%s), want %q (%s)", d.Version, d.UncheckedReason, tc.want, tc.unresolved)
			}
		})
	}
}

// Ivy expands a variable's value again, also one Ant set with a reference
// it could not resolve then (observed with Ant 1.10.15 and Ivy 2.5.3: <echo>
// showed the reference, Ivy's requests the expanded URL) (#115).
func TestIvyExpandsAntValuesAgain(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"build.xml":       `<project><property name="repo" value="${ivy.repo.root}/m2/"/></project>`,
		"ivysettings.xml": `<ivysettings><property name="ivy.repo.root" value="https://repo.example.com"/><resolvers><ibiblio name="r" m2compatible="true" root="${repo}"/></resolvers><settings defaultResolver="r"/></ivysettings>`,
		"ivy.xml":         planIvyXML,
	})
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if u := urls(module(t, got, "ivy").Repositories); len(u) != 1 || u[0] != "https://repo.example.com/m2/" {
		t.Errorf("repositories %q", u)
	}
}

// A password set with -D in ANT_ARGS, also from an rc file, or in the JVM's
// options is a build property: it is kept out of the output (#115).
func TestAntDefinesRedacted(t *testing.T) {
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	rcFile, text := ".antrc", "ANT_ARGS=-Drepo.password=rc-secret-71\n"
	if runtime.GOOS == "windows" {
		rcFile, text = "antrc_pre.bat", "set "+text
	}
	write(t, home, map[string]string{rcFile: text})
	write(t, dir, map[string]string{"build.xml": `<project/>`, "ivy.xml": planIvyXML})
	env := map[string]string{"HOME": home, "USERPROFILE": home, "ANT_HOME": filepath.Join(dir, "anthome"), "JAVA_TOOL_OPTIONS": "-Dproxy.password=jvm-secret-72"}
	lookupEnv = func(n string) (string, bool) { v, ok := env[n]; return v, ok }
	t.Cleanup(noClasspath)
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err != nil {
		t.Fatal(err)
	}
	if got := redact.Values("rc-secret-71 jvm-secret-72"); strings.Contains(got, "secret") {
		t.Errorf("not redacted: %s", got)
	}
}

// A property file whose values name each other many times over is read
// quickly, and Ivy takes the value Ant set, expanding only what is left in
// it (#115).
func TestPropertyFileFrozen(t *testing.T) {
	var text strings.Builder
	for i := range 30 {
		fmt.Fprintf(&text, "p%d=${p%d}${p%d}${p%d}${p%d}${p%d}${p%d}${p%d}${p%d}\n", i, i+1, i+1, i+1, i+1, i+1, i+1, i+1, i+1)
	}
	text.WriteString("p30=x\nloop=${loop}\nodd=$$a$b$\n")
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"build.xml":       `<project><property name="base" value="https://repo.example.com"/><property file="a.properties"/></project>`,
		"a.properties":    text.String() + "repo=${base}/m2/${tail}\n",
		"ivysettings.xml": `<ivysettings><property name="base" value="https://other.example.com" override="true"/><property name="tail" value="t/"/><resolvers><ibiblio name="r" m2compatible="true" root="${repo}"/></resolvers><settings defaultResolver="r"/></ivysettings>`,
		"ivy.xml":         planIvyXML,
	})
	start := time.Now()
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	if u := urls(module(t, got, "ivy").Repositories); len(u) != 1 || u[0] != "https://repo.example.com/m2/t/" {
		t.Errorf("repositories %q", u)
	}
}

// A <property file> in a target is read as the target runs: its path names
// the properties set by then, also by a target written later that runs
// first; as jvmup reads the files, once every property is read (observed
// with Ant 1.10.15 and <echo>) (#132).
func TestPropertyFileInTarget(t *testing.T) {
	const load = `<target name="other"><property name="d" value="other"/></target>` +
		`<target name="load" depends="init"><property file="${d}/x.properties"/></target>` +
		`<target name="init"><property name="d" value="conf"/></target>`
	dir := t.TempDir()
	t.Cleanup(noClasspath)
	write(t, dir, map[string]string{
		"build.xml":       planProject(`default="r"`, `<target name="r" depends="load"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${cp}"/>`+ivyUse+`</target>`+load),
		"ivy.xml":         `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="${v}"/></dependencies></ivy-module>`,
		"ivysettings.xml": planSettings,
		// The run reads conf's; other's, which the first target written
		// that sets d names, gives the JDK's client and another version:
		// Ivy too reads the properties of the targets that run.
		"conf/x.properties":  "cp=lib/ivy.jar:lib/httpclient.jar\nv=1.0\n",
		"other/x.properties": "cp=lib/ivy.jar\nv=9.9\n",
	})
	writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
	writeJar(t, filepath.Join(dir, "lib", "httpclient.jar"), httpClient...)
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := module(t, got, "ivy")
	if c := m.Repositories[0].Client; c != model.ClientIvyHTTPClient {
		t.Errorf("client %q", c)
	}
	if d := m.Dependencies[0]; d.Version != "1.0" || d.UncheckedReason != "" {
		t.Errorf("dependency %+v", d)
	}
	// With Ivy on Ant's own class path, no definition in the files: Ivy
	// still reads the properties of the targets that run.
	dir = t.TempDir()
	write(t, dir, map[string]string{
		"build.xml":          planProject(`default="r"`, `<target name="r" depends="load">`+ivyUse+`</target>`+load),
		"ivy.xml":            `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="${v}"/></dependencies></ivy-module>`,
		"ivysettings.xml":    planSettings,
		"conf/x.properties":  "v=1.0\n",
		"other/x.properties": "v=9.9\n",
	})
	if got, err = (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err != nil {
		t.Fatal(err)
	}
	if d := module(t, got, "ivy").Dependencies[0]; d.Version != "1.0" || d.UncheckedReason != "" {
		t.Errorf("without a definition: dependency %+v", d)
	}
	// The path names a property set only by a target written later: the
	// file is read once every property is.
	dir = t.TempDir()
	write(t, dir, map[string]string{
		"build.xml":         `<project default="load"><target name="load" depends="init"><property file="${d}/x.properties"/></target><target name="init"><property name="d" value="conf"/></target></project>`,
		"ivy.xml":           `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="${v}"/></dependencies></ivy-module>`,
		"conf/x.properties": "v=2.0\n",
	})
	if got, err = (Extractor{}).Extract(t.Context(), dir, extract.Options{}); err != nil {
		t.Fatal(err)
	}
	if d := module(t, got, "ivy").Dependencies[0]; d.Version != "2.0" || d.UncheckedReason != "" {
		t.Errorf("dependency %+v", d)
	}
}

// A definition outside targets sees the properties set before it outside
// targets, for its attributes and for ant.reuse.loader (observed with Ant
// 1.10.15: a class path naming a property set later stays as written, and a
// definition before ant.reuse.loader is set keeps its loader to itself)
// (#132).
func TestTopLevelDefinitionSeesEarlierProperties(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"a class path naming a property set later", `<property name="cp" value="lib/ivy.jar"/>` +
			`<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpath="${cp}:${hc}"/>` +
			`<property name="hc" value="lib/httpclient.jar"/><target name="r">` + ivyUse + `</target>`, model.ClientIvy},
		{"ant.reuse.loader set after a definition", `<path id="cp"><pathelement location="lib/ivy.jar"/></path>` +
			`<typedef name="x" classname="com.example.X" classpathref="cp"/><property name="ant.reuse.loader" value="true"/>` +
			`<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="cp"><classpath><pathelement location="lib/httpclient.jar"/></classpath></taskdef>` + ivyUse + `</target>`,
			model.ClientIvyHTTPClient},
		{"ant.reuse.loader set before it", `<path id="cp"><pathelement location="lib/ivy.jar"/></path><property name="ant.reuse.loader" value="true"/>` +
			`<typedef name="x" classname="com.example.X" classpathref="cp"/>` +
			`<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="cp"><classpath><pathelement location="lib/httpclient.jar"/></classpath></taskdef>` + ivyUse + `</target>`,
			model.ClientIvy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := planClient(t, planProject(`default="r"`, tc.body), nil); got != tc.want {
				t.Errorf("client %q, want %q", got, tc.want)
			}
		})
	}
}

// A task name that Ivy's antlib registers in the default namespace is Ant's
// own until the antlib's definition runs: a <resources> before it is no Ivy
// task, one after it is (observed with Ant 1.10.15 and Ivy 2.5.3: the
// later <resources> refused Ant's nested <file>) (#132).
func TestIvyNamesOnceDefined(t *testing.T) {
	const (
		jdk = `<taskdef resource="org/apache/ivy/ant/antlib.xml" classpath="lib/ivy.jar"/>`
		hc  = `<taskdef resource="org/apache/ivy/ant/antlib.xml" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
		res = `<resources id="x"><file file="a.txt"/></resources>`
	)
	for _, tc := range []struct{ name, body, want string }{
		{"Ant's resources first", res + jdk + hc + `<target name="r"><resolve/></target>`, model.ClientIvyHTTPClient},
		{"Ant's resources first in the target", `<target name="r">` + res + jdk + `<resolve/>` + hc + `</target>`, model.ClientIvy},
		{"Ivy's resources", jdk + res + hc + `<target name="r"><resolve/></target>`, model.ClientIvy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := planClient(t, `<project default="r">`+tc.body+`</project>`, nil); got != tc.want {
				t.Errorf("client %q, want %q", got, tc.want)
			}
		})
	}
}

// The run-by-name warning takes the loader keys of the run it simulates,
// with the properties set as it runs: a loaderref naming a property the
// target's depends set, or ant.reuse.loader set there (observed with Ant
// 1.10.15: ant other r shared the loader) (#132).
func TestIvyLoaderRunByNameKeys(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"a loaderref its depends name", `<target name="a"><property name="k" value="Z"/></target><target name="pre"><property name="k" value="L"/></target>` +
			`<target name="other" depends="pre"><typedef name="x" classname="com.example.X" loaderref="${k}" classpath="lib/ivy.jar"/></target>` +
			`<target name="r" depends="a"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="L" classpath="lib/ivy.jar:lib/httpclient.jar"/>` + ivyUse + `</target>`},
		{"ant.reuse.loader its depends set", `<path id="cp"><pathelement location="lib/ivy.jar"/></path><target name="pre"><property name="ant.reuse.loader" value="true"/></target>` +
			`<target name="other" depends="pre"><typedef name="x" classname="com.example.X" classpathref="cp"/></target>` +
			`<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="cp"><classpath><pathelement location="lib/httpclient.jar"/></classpath></taskdef>` + ivyUse + `</target>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, warnings := planClient(t, planProject(`default="r"`, tc.body), nil)
			if got != model.ClientIvyHTTPClient {
				t.Errorf("client %q", got)
			}
			warned := false
			for _, w := range warnings {
				warned = warned || strings.Contains(w, `target "other"`) && strings.Contains(w, "ant other") && strings.Contains(w, "the JDK's HTTP client rather than Apache HttpClient")
			}
			if !warned {
				t.Errorf("warnings %q", warnings)
			}
		})
	}
}

// A value in a target that names a property of a file that jvmup reads
// late (TestPropertyFileInTarget) is read again then: an inline Ivy
// dependency, a Resolver dependency and the Ivy settings file (#132).
func TestLateTargetValues(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"build.xml": `<project default="r" xmlns:ivy="antlib:org.apache.ivy.ant" xmlns:resolver="antlib:org.apache.maven.resolver.ant">` +
			`<target name="r" depends="load"><ivy:settings file="${d}/ivysettings.xml"/><ivy:resolve inline="true" organisation="com.example" module="lib" revision="${v}"/>` +
			`<resolver:resolve><dependencies><dependency groupId="com.example" artifactId="lib2" version="${v}"/></dependencies></resolver:resolve></target>` +
			`<target name="load" depends="init"><property file="${d}/x.properties"/></target><target name="init"><property name="d" value="conf"/></target></project>`,
		"conf/x.properties":    "v=3.0\n",
		"conf/ivysettings.xml": `<ivysettings><resolvers><ibiblio name="r" m2compatible="true" root="https://repo.example.com/m2/"/></resolvers><settings defaultResolver="r"/></ivysettings>`,
	})
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := module(t, got, "ivy")
	if d := m.Dependencies[0]; d.Version != "3.0" || d.UncheckedReason != "" {
		t.Errorf("inline dependency %+v", d)
	}
	if u := urls(m.Repositories); len(u) != 1 || u[0] != "https://repo.example.com/m2/" {
		t.Errorf("repositories %q", u)
	}
	if d := module(t, got, "build.xml").Dependencies[0]; d.Version != "3.0" || d.UncheckedReason != "" {
		t.Errorf("Resolver dependency %+v", d)
	}
}

// What Ivy's settings set is Ivy's, not a property of the build: it does
// not set ant.reuse.loader for Ant's definitions (#132).
func TestIvySettingsPropertiesStayIvys(t *testing.T) {
	t.Cleanup(noClasspath)
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"build.xml": planProject(`default="r"`, `<path id="cp"><pathelement location="lib/ivy.jar"/></path><typedef name="x" classname="com.example.X" classpathref="cp"/>`+
			`<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" classpathref="cp"><classpath><pathelement location="lib/httpclient.jar"/></classpath></taskdef>`+ivyUse+`</target>`),
		"ivysettings.xml": `<ivysettings><property name="ant.reuse.loader" value="true"/><resolvers><ibiblio name="r" m2compatible="true"/></resolvers><settings defaultResolver="r"/></ivysettings>`,
		"ivy.xml":         planIvyXML,
	})
	writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
	writeJar(t, filepath.Join(dir, "lib", "httpclient.jar"), httpClient...)
	got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if c := module(t, got, "ivy").Repositories[0].Client; c != model.ClientIvyHTTPClient {
		t.Errorf("client %q", c)
	}
}

// A definition whose name names a property registers the name the run
// gives it, also when the first target written that sets the property
// gives another (#132).
func TestIvyNameFromProperty(t *testing.T) {
	build := planProject(`default="r"`, `<target name="u"><property name="nm" value="other"/></target><target name="pre"><property name="nm" value="hcresolve"/></target>`+
		`<target name="r" depends="pre"><taskdef name="${nm}" classname="org.apache.ivy.ant.IvyResolve" classpath="lib/ivy.jar:lib/httpclient.jar"/><hcresolve/>`+jdkDef+`</target>`)
	if got, _ := planClient(t, build, nil); got != model.ClientIvyHTTPClient {
		t.Errorf("client %q", got)
	}
}

// The run-by-name warning also comes for a target whose depends run the
// definition that makes the loader, with what its other depends set
// (#132).
func TestIvyLoaderRunByNameDepends(t *testing.T) {
	build := planProject(`default="r"`, `<target name="pre"><property name="k" value="L"/></target>`+
		`<target name="make"><typedef name="x" classname="com.example.X" loaderref="${k}" classpath="lib/ivy.jar"/></target>`+
		`<target name="other" depends="pre,make"/>`+
		`<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="L" classpath="lib/ivy.jar:lib/httpclient.jar"/>`+ivyUse+`</target>`)
	_, warnings := planClient(t, build, nil)
	warned := false
	for _, w := range warnings {
		warned = warned || strings.Contains(w, `target "make"`) && strings.Contains(w, "(ant other ...)")
	}
	if !warned {
		t.Errorf("warnings %q", warnings)
	}
}
