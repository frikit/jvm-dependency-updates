package ant

import (
	"strings"
	"testing"
)

// The cases were run with Ant 1.10.15 and Ivy 2.5.3 (#144).

// Ant resolves the file of a <property file>, of Ivy's <settings> and of
// Resolver's <dependencies file> against the project's basedir, also in
// a file imported from another folder, and with <project basedir>.
func TestFilesAgainstBasedir(t *testing.T) {
	p := extractDir(t, map[string]string{
		"build.xml": `<project default="r" basedir="base" xmlns:ivy="antlib:org.apache.ivy.ant" xmlns:resolver="antlib:org.apache.maven.resolver.ant">` +
			`<import file="sub/inc.xml"/><property file="main.properties"/>` +
			`<target name="r" depends="inner"><ivy:resolve inline="true" organisation="com.example" module="lib" revision="${top}.${inT}.${main}"/></target></project>`,
		"sub/inc.xml": `<project name="inc" xmlns:ivy="antlib:org.apache.ivy.ant" xmlns:resolver="antlib:org.apache.maven.resolver.ant">` +
			`<property file="p.properties"/><target name="inner"><property file="q.properties"/><ivy:settings file="s.xml"/>` +
			`<resolver:resolve><dependencies file="deps.txt"/></resolver:resolve></target></project>`,
		"base/p.properties":    "top=1\n",
		"sub/p.properties":     "top=9\n",
		"base/q.properties":    "inT=2\n",
		"sub/q.properties":     "inT=9\n",
		"base/main.properties": "main=3\n",
		"main.properties":      "main=9\n",
		"base/s.xml":           `<ivysettings><resolvers><ibiblio name="r" m2compatible="true" root="https://base.example.com/m2/"/></resolvers><settings defaultResolver="r"/></ivysettings>`,
		"sub/s.xml":            `<ivysettings><resolvers><ibiblio name="r" m2compatible="true" root="https://sub.example.com/m2/"/></resolvers><settings defaultResolver="r"/></ivysettings>`,
		"base/deps.txt":        "com.example:base:1.0\n",
		"sub/deps.txt":         "com.example:sub:1.0\n",
	})
	m := module(t, p, "ivy")
	equal(t, "ivy", summaries(m), []string{"com.example:lib:1.2.3"})
	equal(t, "repositories", urls(m.Repositories), []string{"https://base.example.com/m2/"})
	equal(t, "build.xml", summaries(module(t, p, "build.xml")), []string{"com.example:base:1.0"})
}

// An inline dependency reads the properties set when its task runs: those
// of the targets that ran before it, not those of a target written first
// that does not run, nor one set after the task; outside targets those set
// before it there. A dependency in a target that the default run does not
// run reads those of its own target's run.
func TestInlineDependenciesReadTheRun(t *testing.T) {
	p := extractDir(t, map[string]string{
		"build.xml": `<project default="r" xmlns:ivy="antlib:org.apache.ivy.ant" xmlns:resolver="antlib:org.apache.maven.resolver.ant">` +
			`<property name="t" value="1"/><ivy:resolve inline="true" organisation="com.example" module="top" revision="${t}${late}"/><property name="late" value="x"/>` +
			`<target name="other"><property name="v" value="9"/></target><target name="a"><property name="v" value="1"/></target>` +
			`<target name="r" depends="a"><ivy:resolve inline="true" organisation="com.example" module="lib" revision="${v}"/>` +
			`<resolver:resolve><dependencies><dependency groupId="com.example" artifactId="lib2" version="${v}${w}"/></dependencies></resolver:resolve>` +
			`<property name="w" value="late"/></target>` +
			`<target name="own" depends="other"><ivy:resolve inline="true" organisation="com.example" module="own" revision="${v}"/></target></project>`,
	})
	equal(t, "ivy", summaries(module(t, p, "ivy")), []string{
		"com.example:top:1${late} unchecked=unresolved property ${late}",
		"com.example:lib:1",
		"com.example:own:9",
	})
	equal(t, "build.xml", summaries(module(t, p, "build.xml")), []string{"com.example:lib2:1${w} unchecked=unresolved property ${w}"})
}

// Ivy loads its settings when the first task that uses them runs, not at
// <settings>, with the properties set by then; <configure> loads them at
// once. A resolve reads ivy.xml with those set when it runs: a target that
// runs after the first resolve sets nothing for it (observed: the first
// resolve looked for a#b;1${v2}), nor does the default run for a resolve
// outside targets.
func TestIvyReadsPropertiesWhenItsTaskRuns(t *testing.T) {
	const (
		ivyXML   = `<ivy-module version="2.0"><info organisation="x" module="y"/><dependencies><dependency org="com.example" name="lib" rev="${v}${v2}"/></dependencies></ivy-module>`
		settings = `<ivysettings><resolvers><ibiblio name="r" m2compatible="true" root="https://${repo}.example.com/m2/"/></resolvers><settings defaultResolver="r"/></ivysettings>`
		targets  = `<target name="t1"><property name="repo" value="r1"/><property name="v" value="1"/></target>` +
			`<target name="r"><ivy:resolve/></target><target name="t2"><property name="v2" value="2"/></target><target name="r2"><ivy:resolve/></target>` +
			`<target name="all" depends="s,t1,r,t2,r2"/>`
	)
	for _, tc := range []struct {
		name, body, dep string
		repos           []string
	}{
		{"settings declared before", `<target name="s"><ivy:settings file="ivysettings.xml"/></target>` + targets,
			"com.example:lib:1${v2} unchecked=unresolved property ${v2}", []string{"https://r1.example.com/m2/"}},
		{"configure loads them at once", `<target name="s"><ivy:configure file="ivysettings.xml"/></target>` + targets,
			"com.example:lib:1${v2} unchecked=unresolved property ${v2}", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractDir(t, map[string]string{
				"build.xml":       planProject(`default="all"`, tc.body),
				"ivy.xml":         ivyXML,
				"ivysettings.xml": settings,
			})
			m := module(t, p, "ivy")
			equal(t, "dependencies", summaries(m), []string{tc.dep})
			equal(t, "repositories", urls(m.Repositories), tc.repos)
			if tc.repos == nil && !strings.Contains(strings.Join(p.Warnings, "\n"), "${repo}") {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
	// Outside targets: the default run comes after the resolve.
	p := extractDir(t, map[string]string{
		"build.xml":       planProject(`default="d"`, `<property name="repo" value="r1"/><ivy:settings file="ivysettings.xml"/><ivy:resolve/><target name="d"><property name="v" value="1"/></target>`),
		"ivy.xml":         ivyXML,
		"ivysettings.xml": settings,
	})
	m := module(t, p, "ivy")
	equal(t, "outside targets", summaries(m), []string{"com.example:lib:${v}${v2} unchecked=unresolved property ${v}"})
	equal(t, "outside targets: repositories", urls(m.Repositories), []string{"https://r1.example.com/m2/"})
}

// A BOM read once every file is read is counted once, under the name it
// reads, also for the dependencies it manages.
func TestBOMReadOnce(t *testing.T) {
	p := extractDir(t, map[string]string{
		"build.xml": `<project default="r" xmlns:resolver="antlib:org.apache.maven.resolver.ant">` +
			`<target name="r" depends="init"><resolver:resolve><dependencies>` +
			`<dependency groupId="${g}" artifactId="bom" version="1.0" type="pom" scope="import"/>` +
			`<dependency groupId="com.example" artifactId="lib"/></dependencies></resolver:resolve></target>` +
			`<target name="init"><property name="g" value="com.example"/></target></project>`,
	})
	equal(t, "build.xml", summaries(module(t, p, "build.xml")), []string{
		"com.example:bom:1.0 kind=bom scope=import",
		"com.example:lib: managed=bom com.example:bom",
	})
}
