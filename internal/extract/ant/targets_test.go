package ant

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A shared loader is made by the first definition that runs with it, and
// definitions in targets run in the order Ant runs the targets: depends
// first, left to right, each target once; a target that does not run, or
// whose if does not hold, makes none (observed with Ant 1.10.15 and Ivy
// 2.5.3) (#70).
func TestIvyLoaderTargetOrder(t *testing.T) {
	t.Cleanup(noClasspath)
	const (
		ivyXML = `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`
		ivyDef = `<taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/>`
		hcDef  = `<typedef name="x" classname="com.example.X" loaderref="shared" classpath="lib/ivy.jar:lib/httpclient.jar"/>`
		use    = `<ivy:resolve/>`
	)
	project := func(attrs, body string) string {
		return `<project ` + attrs + ` xmlns:ivy="antlib:org.apache.ivy.ant">` + body + `</project>`
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a depends written later runs first", map[string]string{"build.xml": project(`default="r"`,
			`<target name="init" depends="setup">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target><target name="setup">`+hcDef+`</target>`)},
			model.ClientIvyHTTPClient},
		{"a target that does not run", map[string]string{"build.xml": project(`default="r"`,
			`<target name="setup">`+hcDef+`</target><target name="init">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target>`)},
			model.ClientIvy},
		{"the default target's depends, left to right", map[string]string{"build.xml": project(`default="r"`,
			`<target name="init">`+ivyDef+`</target><target name="r" depends="setup, init">`+use+`</target><target name="setup">`+hcDef+`</target>`)},
			model.ClientIvyHTTPClient},
		{"after Ivy's target", map[string]string{"build.xml": project(`default="r"`,
			`<target name="init">`+ivyDef+`</target><target name="r" depends="init,setup">`+use+`</target><target name="setup">`+hcDef+`</target>`)},
			model.ClientIvy},
		// Without a default target, the first target that uses an Ivy task
		// and runs Ivy's definition.
		{"no default target", map[string]string{"build.xml": project(``,
			`<target name="setup">`+hcDef+`</target><target name="init">`+ivyDef+`</target><target name="r" depends="setup,init">`+use+`</target>`)},
			model.ClientIvyHTTPClient},
		{"a default target that does not run Ivy's", map[string]string{"build.xml": project(`default="clean"`,
			`<target name="clean"/><target name="setup">`+hcDef+`</target><target name="init">`+ivyDef+`</target><target name="r" depends="setup,init">`+use+`</target>`)},
			model.ClientIvyHTTPClient},
		{"if does not hold", map[string]string{"build.xml": project(`default="r"`,
			`<target name="setup" if="not.set">`+hcDef+`</target><target name="init" depends="setup">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target>`)},
			model.ClientIvy},
		{"unless does not hold", map[string]string{"build.xml": project(`default="r"`,
			`<property name="skip" value="x"/><target name="setup" unless="skip">`+hcDef+`</target><target name="init" depends="setup">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target>`)},
			model.ClientIvy},
		{"earlier in Ivy's own target", map[string]string{"build.xml": project(`default="r"`,
			`<target name="init"><sequential>`+hcDef+`</sequential>`+ivyDef+`</target><target name="r" depends="init">`+use+`</target>`)},
			model.ClientIvyHTTPClient},
		{"an extension point", map[string]string{"build.xml": project(`default="r"`,
			`<extension-point name="prepare"/><target name="init" depends="prepare">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target><target name="setup" extensionOf="prepare">`+hcDef+`</target>`)},
			model.ClientIvyHTTPClient},
		// The main file's target wins over an imported one of the same name,
		// wherever the <import> stands; the imported one keeps its prefixed
		// name.
		{"an imported target the main file overrides", map[string]string{
			"build.xml":  project(`default="r"`, `<import file="common.xml"/><target name="setup"/><target name="init" depends="setup">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target>`),
			"common.xml": `<project name="common"><target name="setup">` + hcDef + `</target></project>`},
			model.ClientIvy},
		{"an imported target by its prefixed name", map[string]string{
			"build.xml":  project(`default="r"`, `<import file="common.xml"/><target name="setup"/><target name="init" depends="common.setup">`+ivyDef+`</target><target name="r" depends="init">`+use+`</target>`),
			"common.xml": `<project name="common"><target name="setup">` + hcDef + `</target></project>`},
			model.ClientIvyHTTPClient},
		{"an imported target", map[string]string{
			"build.xml":  project(`default="r"`, `<import file="common.xml"/><target name="r" depends="init">`+use+`</target>`),
			"common.xml": `<project name="common"><target name="init" depends="setup">` + ivyDef + `</target><target name="setup">` + hcDef + `</target></project>`},
			model.ClientIvyHTTPClient},
		// An included file's targets and their depends carry the prefix.
		{"an included target", map[string]string{
			"build.xml":  project(`default="r"`, `<include file="common.xml" as="c"/><target name="setup"/><target name="r" depends="c.init">`+use+`</target>`),
			"common.xml": `<project><target name="init" depends="setup">` + ivyDef + `</target><target name="setup">` + hcDef + `</target></project>`},
			model.ClientIvyHTTPClient},
		// Nested includes add their prefixes (outer.inner.setup); a file
		// included without as takes its project name, and one imported
		// without as from an included file takes that file's prefix too
		// (ant -p with Ant 1.10.15).
		{"nested includes", map[string]string{
			"build.xml": project(`default="r"`, `<include file="a.xml" as="outer"/><target name="r" depends="outer.inner.setup,outer.pe.setup,outer.td">`+ivyDef+use+`</target>`),
			"a.xml":     `<project name="pa"><include file="b.xml" as="inner"/><include file="e.xml"/><import file="d.xml"/></project>`,
			"b.xml":     `<project><target name="setup"/></project>`,
			"e.xml":     `<project name="pe"><target name="setup"/></project>`,
			"d.xml":     `<project name="pd"><target name="td">` + hcDef + `</target></project>`},
			model.ClientIvyHTTPClient},
		// Each target runs once (c), a prefixSeparator names the imported
		// target, and an included target extends the included extension
		// point by its prefixed name (Ant 1.10.15 runs c, a, cm::setup, b,
		// i.ext, i.ep, r). Ant refuses a target without a name; jvmup
		// skips it.
		{"diamond depends, prefixSeparator, included extension", map[string]string{
			"build.xml": project(`default="r"`, `<import file="common.xml" prefixSeparator="::"/><include file="inc.xml" as="i"/><target/>`+
				`<target name="a" depends="c"/><target name="b" depends="c, cm::setup"/><target name="c"/><target name="r" depends="a,b,i.ep">`+ivyDef+use+`</target>`),
			"common.xml": `<project name="cm"><target name="setup"/></project>`,
			"inc.xml":    `<project><extension-point name="ep"/><target name="ext" extensionOf="ep">` + hcDef + `</target></project>`},
			model.ClientIvyHTTPClient},
		{"an included extension point that does not run", map[string]string{
			"build.xml": project(`default="r"`, `<include file="inc.xml" as="i"/><target name="r">`+ivyDef+use+`</target>`),
			"inc.xml":   `<project><extension-point name="ep"/><target name="ext" extensionOf="ep">` + hcDef + `</target></project>`},
			model.ClientIvy},
		{"nested include, setup first", map[string]string{
			"build.xml": project(`default="r"`, `<include file="a.xml" as="outer"/><target name="r" depends="outer.inner.setup">`+ivyDef+use+`</target>`),
			"a.xml":     `<project name="pa"><include file="b.xml" as="inner"/></project>`,
			"b.xml":     `<project><target name="setup">` + hcDef + `</target></project>`},
			model.ClientIvyHTTPClient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.files["ivy.xml"] = ivyXML
			write(t, dir, tc.files)
			writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
			writeJar(t, filepath.Join(dir, "lib", "httpclient.jar"), httpClient...)
			got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if repos := module(t, got, "ivy").Repositories; len(repos) != 1 || repos[0].Client != tc.want {
				t.Errorf("repositories %+v, want client %q", repos, tc.want)
			}
		})
	}
}

// A shared loader made first by a definition without Ivy on its class path
// leaves Ant unable to define the Ivy tasks ("failed to create task or type
// antlib:org.apache.ivy.ant:settings"; observed with Ant 1.10.15 and Ivy
// 2.5.3): jvmup says so, but only when it read that class path whole and
// Ant's own class path has no Ivy (#70).
func TestIvyLoaderWithoutIvy(t *testing.T) {
	t.Cleanup(noClasspath)
	const ivyXML = `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`
	build := func(makerCP string) string {
		return `<project default="r" xmlns:ivy="antlib:org.apache.ivy.ant">
<target name="init" depends="setup"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/></target>
<target name="r" depends="init"><ivy:resolve/></target>
<target name="setup"><typedef name="x" classname="com.example.X" loaderref="shared" classpath="` + makerCP + `"/></target></project>`
	}
	// A top-level <sequential> runs as Ant reads the file, before every
	// target.
	const sequential = `<project default="r" xmlns:ivy="antlib:org.apache.ivy.ant">
<target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/ivy.jar"/><ivy:resolve/></target>
<sequential><typedef name="x" classname="com.example.X" loaderref="shared" classpath="lib/other.jar"/></sequential></project>`
	for _, tc := range []struct {
		name, build string
		antHome     bool
		warn        bool
		// manifest gives lib/other.jar a manifest naming ivy.jar in its
		// Class-Path, which Ant's loader follows.
		manifest bool
	}{
		{"maker without Ivy", build("lib/other.jar"), false, true, false},
		{"maker with Ivy", build("lib/ivy.jar"), false, false, false},
		{"Ivy on Ant's class path", build("lib/other.jar"), true, false, false},
		{"a jar jvmup cannot see", build("lib/other.jar:lib/later.jar"), false, false, false},
		{"an undefined property", build("lib/other.jar:${tools.dir}/x.jar"), false, false, false},
		{"Ivy's own definition", `<project default="r" xmlns:ivy="antlib:org.apache.ivy.ant"><target name="r"><taskdef resource="org/apache/ivy/ant/antlib.xml" uri="antlib:org.apache.ivy.ant" loaderref="shared" classpath="lib/other.jar"/><ivy:resolve/></target></project>`, false, false, false},
		{"maker in a top-level sequential", sequential, false, true, false},
		{"Ivy through a manifest Class-Path", build("lib/other.jar"), false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"build.xml": tc.build, "ivy.xml": ivyXML})
			writeJar(t, filepath.Join(dir, "lib", "ivy.jar"), ivy26...)
			writeJar(t, filepath.Join(dir, "lib", "other.jar"), "com/example/X.class")
			if tc.manifest {
				writeManifestJar(t, filepath.Join(dir, "lib", "other.jar"), "Manifest-Version: 1.0\r\nclass-path: ivy.jar\r\n")
			}
			if tc.antHome {
				writeJar(t, filepath.Join(dir, "anthome", "lib", "ivy.jar"), ivy26...)
				lookupEnv = func(name string) (string, bool) {
					if name == "ANT_HOME" {
						return filepath.Join(dir, "anthome"), true
					}
					return "", false
				}
				t.Cleanup(noClasspath)
			}
			got, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			warned := false
			for _, w := range got.Warnings {
				if strings.Contains(w, "Ant cannot define the Ivy tasks") {
					warned = true
					if !strings.Contains(w, `class loader "shared"`) || !strings.Contains(w, "<typedef> at ") {
						t.Errorf("warning %q", w)
					}
				}
			}
			if warned != tc.warn {
				t.Errorf("warnings %q, want the warning: %v", got.Warnings, tc.warn)
			}
		})
	}
}

// writeManifestJar writes a jar that holds only a manifest.
func writeManifestJar(t *testing.T, path, manifest string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	m, err := w.Create("META-INF/MANIFEST.MF")
	if err == nil {
		_, err = io.WriteString(m, manifest)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
}
