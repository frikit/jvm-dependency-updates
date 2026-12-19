package ant

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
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
	write(t, dir, map[string]string{"build.xml": build, "ivy.xml": planIvyXML})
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
