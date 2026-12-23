package metadata

import (
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// profilePOM is a POM of g:artifact:1 with a parent (none when ""), the
// property pv=base unless own is false, other properties, profiles (each
// the inside of an <activation>, "" for none, and the value it gives pv)
// and a relocation to new-${pv}.
func profilePOM(artifact, parent string, own bool, props string, profiles ...[2]string) string {
	var b strings.Builder
	b.WriteString("<project>")
	if parent != "" {
		b.WriteString("<parent><groupId>g</groupId><artifactId>" + parent + "</artifactId><version>1</version><packaging>pom</packaging></parent>")
	}
	b.WriteString("<groupId>g</groupId><artifactId>" + artifact + "</artifactId><version>1</version><properties>")
	if own {
		b.WriteString("<pv>base</pv>")
	}
	b.WriteString(props + "</properties><profiles>")
	for i, p := range profiles {
		b.WriteString("<profile><id>p" + string(rune('a'+i)) + "</id>")
		if p[0] != "" {
			b.WriteString("<activation>" + p[0] + "</activation>")
		}
		b.WriteString("<properties><pv>" + p[1] + "</pv></properties></profile>")
	}
	b.WriteString("</profiles><distributionManagement><relocation><artifactId>new-${pv}</artifactId></relocation></distributionManagement></project>")
	return b.String()
}

// rawProfilePOM is a POM with the property pv=base, the elements extra and
// the profiles given, relocated to new-${pv}.
func rawProfilePOM(artifact, extra, profiles string) string {
	return "<project><groupId>g</groupId><artifactId>" + artifact + "</artifactId><version>1</version>" + extra +
		"<properties><pv>base</pv></properties><profiles>" + profiles + "</profiles>" +
		"<distributionManagement><relocation><artifactId>new-${pv}</artifactId></relocation></distributionManagement></project>"
}

// Properties of the active profiles of a dependency's POM and of its
// parents, as Maven 3.9.16, 3.10.3 and 4.0.0-rc-7, coursier 2.1.24 and
// Gradle 9.9.4 fill them (mvn dependency:tree, coursier resolve and gradle
// dependencies against a logging repository, on JDK 21 on macOS, #155).
// jvmup leaves a name unresolved where it cannot tell whether a profile
// that sets it is active: the JDK and the OS of coursier's JVM, files for
// Maven before 3.10, the parents' properties for coursier and Maven 4.
func TestRelocationProfiles(t *testing.T) {
	isolateMaven(t)
	t.Setenv("MAVEN_SKIP_RC", "1")
	t.Setenv("JVMUPX", "set")
	t.Setenv("JVMUPEMPTY", "")
	unsetenv(t, "JVMUPNONE")
	// On Windows Maven keeps environment names in upper case: jvmup does
	// not decide env. conditions there.
	noenv, bangnone, emptyBase, emptyNeg := "noenv", "bangnone", "base", "notempty"
	if runtime.GOOS == "windows" {
		noenv, bangnone, emptyBase, emptyNeg = "", "", "", ""
	}
	def := [2]string{"<activeByDefault>true</activeByDefault>", "default"}
	root := t.TempDir()
	poms := map[string]string{
		"default":   profilePOM("default", "", true, "", def),
		"jdk":       profilePOM("jdk", "", true, "", def, [2]string{"<jdk>[17,)</jdk>", "jdk17"}),
		"jdkprefix": profilePOM("jdkprefix", "", true, "", [2]string{"<jdk>2</jdk>", "jdk2"}),
		"jdkneg":    profilePOM("jdkneg", "", true, "", [2]string{"<jdk>!1.8</jdk>", "notjdk8"}),
		"family":    profilePOM("family", "", true, "", [2]string{"<os><family>mac</family></os>", "mac"}),
		"osname":    profilePOM("osname", "", true, "", [2]string{"<os><name>Mac OS X</name><arch>aarch64</arch></os>", "osname"}),
		"absent":    profilePOM("absent", "", true, "", [2]string{"<property><name>!nosuchprop</name></property>", "absent"}),
		"present":   profilePOM("present", "", true, "", [2]string{"<property><name>jvmupflag</name></property>", "present"}),
		"revision":  profilePOM("revision", "", true, "", [2]string{"<property><name>revision</name></property>", "revision"}),
		"file":      profilePOM("file", "", true, "", [2]string{"<file><missing>/nonexistent</missing></file>", "file"}),
		"ownprop":   profilePOM("ownprop", "", true, "<flag>x</flag>", [2]string{"<property><name>flag</name></property>", "ownprop"}),
		"ownneg":    profilePOM("ownneg", "", true, "<flag>x</flag>", [2]string{"<property><name>!flag</name></property>", "ownneg"}),
		"flagparent": `<project><groupId>g</groupId><artifactId>flagparent</artifactId><version>1</version><packaging>pom</packaging>` +
			`<properties><flag>x</flag></properties></project>`,
		"parflag": profilePOM("parflag", "flagparent", true, "", [2]string{"<property><name>flag</name></property>", "parflag"}),
		"defneg":  profilePOM("defneg", "", true, "", def, [2]string{"<property><name>!nosuchprop</name></property>", "absent"}),
		"two": profilePOM("two", "", true, "", [2]string{"<property><name>!nosuchprop</name></property>", "first"},
			[2]string{"<property><name>!nosuchprop2</name></property>", "second"}),
		"profparent": `<project><groupId>g</groupId><artifactId>profparent</artifactId><version>1</version><packaging>pom</packaging>` +
			`<profiles><profile><id>d</id><activation><activeByDefault>true</activeByDefault></activation><properties><pv>fromparent</pv></properties></profile></profiles></project>`,
		"child":   profilePOM("child", "profparent", true, ""),
		"child2":  profilePOM("child2", "profparent", false, ""),
		"noact":   profilePOM("noact", "", true, "", [2]string{"", "noact"}),
		"defcond": profilePOM("defcond", "", true, "", [2]string{"<activeByDefault>true</activeByDefault><jdk>1.8</jdk>", "defcond"}),
		"negval":  profilePOM("negval", "", true, "", [2]string{"<property><name>java.vendor</name><value>!nobody</value></property>", "negval"}),
		"and":     profilePOM("and", "", true, "", [2]string{"<jdk>1.8</jdk><property><name>!nosuchprop</name></property>", "and"}),
		"env":     profilePOM("env", "", true, "", [2]string{"<property><name>!env.JVMUPNONE</name></property>", "noenv"}),
		"envset":  profilePOM("envset", "", true, "", [2]string{"<property><name>env.JVMUPX</name></property>", "envset"}),
		// A variable exported empty is set: <value>!</value> needs a value
		// other than "", which an unset one is not (#168).
		"bangempty": profilePOM("bangempty", "", true, "", [2]string{"<property><name>env.JVMUPEMPTY</name><value>!</value></property>", "bangempty"}),
		"bangnone":  profilePOM("bangnone", "", true, "", [2]string{"<property><name>env.JVMUPNONE</name><value>!</value></property>", "bangnone"}),
		"empty":     profilePOM("empty", "", true, "", [2]string{"<property><name>env.JVMUPEMPTY</name></property>", "empty"}),
		"notempty":  profilePOM("notempty", "", true, "", [2]string{"<property><name>!env.JVMUPEMPTY</name></property>", "notempty"}),
		"builtin":   profilePOM("builtin", "", true, "", [2]string{"<property><name>!user.name</name></property>", "nouser"}),
		"expanded":  profilePOM("expanded", "", true, "", [2]string{"<property><name>${x}</name></property>", "expanded"}),
		"cond":      profilePOM("cond", "", true, "", [2]string{"<condition>true</condition>", "cond"}),
		// A default profile and another active one setting another name.
		"defother": rawProfilePOM("defother", "",
			`<profile><id>a</id><activation><activeByDefault>true</activeByDefault></activation><properties><pv>default</pv></properties></profile>`+
				`<profile><id>b</id><activation><property><name>!nosuchprop</name></property></activation><properties><qv>x</qv></properties></profile>`),
		// Gradle takes a default profile with a ! property as a default one.
		"gdefneg": rawProfilePOM("gdefneg", "",
			`<profile><id>a</id><activation><activeByDefault>true</activeByDefault></activation><properties><pv>default</pv></properties></profile>`+
				`<profile><id>b</id><activation><activeByDefault>true</activeByDefault><property><name>!nosuchprop</name></property></activation><properties><qv>x</qv></properties></profile>`),
		"pkg": rawProfilePOM("pkg", "<packaging>bundle</packaging>",
			`<profile><id>a</id><activation><property><name>packaging</name><value>bundle</value></property></activation><properties><pv>pkg</pv></properties></profile>`),
		// Maven 3.9 and 4 give a parent's profiles the packaging of the
		// requested POM, jar here (#168).
		"pkgpar": `<project><groupId>g</groupId><artifactId>pkgpar</artifactId><version>1</version><packaging>pom</packaging>` +
			`<properties><pv>base</pv></properties><profiles><profile><id>p</id><activation><property><name>packaging</name><value>pom</value></property></activation>` +
			`<properties><pv>parpom</pv></properties></profile><profile><id>j</id><activation><property><name>packaging</name><value>jar</value></property></activation>` +
			`<properties><pv>parjar</pv></properties></profile></profiles></project>`,
		"pkgkid": profilePOM("pkgkid", "pkgpar", false, ""),
		// An empty <os> never holds, so the profile is not active whatever
		// its other conditions (#168).
		"osempty": rawProfilePOM("osempty", "",
			`<profile><id>a</id><activation><os/><property><name>packaging</name><value>jar</value></property></activation><properties><pv>osempty</pv></properties></profile>`),
		"cver": rawProfilePOM("cver", "",
			`<profile><id>a</id><activation><property><name>project.version</name><value>1</value></property></activation><properties><pv>cver</pv></properties></profile>`),
	}
	files := map[string]string{}
	for name, body := range poms {
		files[pomPath(name, "1")] = body
	}
	writeFiles(t, root, files)
	project := t.TempDir()
	writeFiles(t, project, map[string]string{".mvn/maven.config": "-Drevision=1.0\n"})
	repo := model.Repository{ID: "a", URL: fileURL(root)}
	ivy := model.Repository{ID: "a", URL: fileURL(root), Client: model.ClientIvy}
	jvm := &model.BuildConfig{MavenSystemProperties: model.JVMProperties{"java.version": "21.0.13.1", "java.vendor": "Eclipse Adoptium",
		"os.name": "Mac OS X", "os.arch": "aarch64", "path.separator": ":"}}
	for _, tc := range []struct {
		tool, version, artifact string
		want                    string // "" when unresolved
	}{
		{"maven", "3.9.16", "default", "default"},
		{"maven", "3.9.16", "jdk", "jdk17"},
		{"maven", "3.9.16", "jdkprefix", "jdk2"},
		{"maven", "3.9.16", "jdkneg", "notjdk8"},
		{"maven", "3.9.16", "family", "mac"},
		{"maven", "3.9.16", "osname", "osname"},
		{"maven", "3.9.16", "absent", "absent"},
		{"maven", "3.9.16", "present", "base"},
		{"maven", "3.9.16", "revision", "revision"},
		{"maven", "3.9.16", "file", ""},
		{"maven", "3.10.3", "file", "base"},
		{"maven", "4.0.0-rc-7", "file", "base"},
		{"maven", "3.9.16", "ownprop", "base"},
		{"maven", "4.0.0-rc-7", "ownprop", "ownprop"},
		{"maven", "3.10.3", "ownneg", "ownneg"},
		{"maven", "4.0.0-rc-7", "ownneg", "base"},
		{"maven", "3.10.3", "parflag", "base"},
		{"maven", "4.0.0-rc-7", "parflag", ""},
		{"maven", "3.10.3", "defneg", "absent"},
		{"maven", "3.10.3", "two", "second"},
		{"maven", "3.10.3", "child", "base"},
		{"maven", "3.10.3", "child2", "fromparent"},
		{"maven", "3.10.3", "noact", "base"},
		{"maven", "3.10.3", "defcond", "defcond"},
		{"maven", "3.10.3", "negval", "negval"},
		{"maven", "3.10.3", "and", "base"},
		{"maven", "3.10.3", "env", noenv},
		{"maven", "3.10.3", "envset", ""},
		{"maven", "3.8.8", "bangempty", emptyBase},
		{"maven", "3.9.16", "bangempty", emptyBase},
		{"maven", "3.10.3", "bangempty", emptyBase},
		{"maven", "4.0.0-rc-7", "bangempty", emptyBase},
		{"maven", "", "bangempty", emptyBase},
		{"maven", "3.9.16", "bangnone", bangnone},
		{"maven", "4.0.0-rc-7", "bangnone", bangnone},
		{"maven", "3.10.3", "empty", emptyBase},
		{"maven", "3.10.3", "notempty", emptyNeg},
		{"maven", "3.10.3", "builtin", ""},
		{"maven", "3.10.3", "expanded", ""},
		{"maven", "3.10.3", "cond", "base"},
		{"maven", "4.0.0-rc-7", "cond", ""},
		{"maven", "3.10.3", "defother", "base"},
		{"maven", "3.10.3", "gdefneg", "base"},
		{"maven", "3.9.16", "pkg", "pkg"},
		{"maven", "3.8.8", "pkg", "base"},
		{"maven", "3.10.3", "pkg", "base"},
		{"maven", "4.0.0-rc-7", "pkg", "pkg"},
		{"maven", "3.9.16", "pkgkid", "parjar"},
		{"maven", "3.10.3", "pkgkid", "base"},
		{"maven", "4.0.0-rc-7", "pkgkid", "parjar"},
		{"maven", "", "pkgkid", ""},
		{"maven", "3.9.16", "osempty", "base"},
		{"maven", "4.0.0-rc-7", "osempty", "base"},
		{"maven", "", "pkg", ""},
		{"maven", "3.10.3", "cver", "base"},
		{"sbt", "1.11.7", "defother", "default"},
		{"sbt", "1.11.7", "gdefneg", "default"},
		{"sbt", "1.11.7", "cver", "cver"},
		{"gradle", "9.9.4", "defother", "base"},
		{"gradle", "9.9.4", "gdefneg", "default"},
		{"maven", "", "default", "default"},
		{"maven", "", "file", ""},
		{"maven", "", "ownprop", ""},
		{"sbt", "1.11.7", "default", "default"},
		{"sbt", "1.11.7", "jdk", ""},
		{"sbt", "1.11.7", "family", ""},
		{"sbt", "1.11.7", "absent", "absent"},
		{"sbt", "1.11.7", "present", "base"},
		{"sbt", "1.11.7", "file", "base"},
		{"sbt", "1.11.7", "ownprop", "ownprop"},
		{"sbt", "1.11.7", "ownneg", "base"},
		{"sbt", "1.11.7", "parflag", ""},
		{"sbt", "1.11.7", "defneg", "absent"},
		{"sbt", "1.11.7", "two", "second"},
		{"sbt", "1.11.7", "child2", "fromparent"},
		{"sbt", "1.11.7", "negval", "negval"},
		{"sbt", "1.11.7", "and", ""},
		{"gradle", "9.9.4", "default", "default"},
		{"gradle", "9.9.4", "jdk", "default"},
		{"gradle", "9.9.4", "family", "base"},
		{"gradle", "9.9.4", "absent", "absent"},
		{"gradle", "9.9.4", "present", "base"},
		{"gradle", "9.9.4", "file", "base"},
		{"gradle", "9.9.4", "ownprop", "base"},
		{"gradle", "9.9.4", "ownneg", "ownneg"},
		{"gradle", "9.9.4", "defneg", "absent"},
		{"gradle", "9.9.4", "two", "second"},
		{"gradle", "9.9.4", "child", "base"},
		{"gradle", "9.9.4", "child2", "fromparent"},
		{"gradle", "9.9.4", "defcond", "defcond"},
		{"gradle", "9.9.4", "negval", "base"},
		{"gradle", "9.9.4", "and", "and"},
	} {
		opts := Options{HomeDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, ProjectDir: project}
		if tc.tool == "maven" {
			opts.Build = jvm
		}
		c := NewClient(opts)
		var want *Relocation
		if tc.want != "" {
			want = &Relocation{"g", "new-" + tc.want, "1"}
		}
		got, err := c.Relocation(t.Context(), repo, "g", tc.artifact, "1")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s %q %s: got %+v, %v; want %+v", tc.tool, tc.version, tc.artifact, got, err, want)
		}
	}
	// A -Dpackaging user property does not reach a dependency's POM:
	// Maven 3.9 and 4 still take the requested POM's packaging there
	// (checked with Maven 3.9.16 and 4.0.0-rc-7, #178).
	defined := t.TempDir()
	writeFiles(t, defined, map[string]string{".mvn/maven.config": "-Dpackaging=pom\n"})
	for _, tc := range []struct{ version, artifact, want string }{
		{"3.9.16", "pkg", "pkg"}, {"4.0.0-rc-7", "pkg", "pkg"}, {"3.9.16", "pkgkid", "parjar"}, {"4.0.0-rc-7", "pkgkid", "parjar"},
	} {
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version, ProjectDir: defined, Build: jvm})
		if got, err := c.Relocation(t.Context(), repo, "g", tc.artifact, "1"); err != nil || !reflect.DeepEqual(got, &Relocation{"g", "new-" + tc.want, "1"}) {
			t.Errorf("-Dpackaging=pom, %s %s: got %+v, %v; want new-%s", tc.version, tc.artifact, got, err, tc.want)
		}
	}
	// sbt's Ivy applies no profile (checked with sbt 1.9.9). Ant's Ivy
	// keeps Maven's placeholder rules, but its profile activation was not
	// checked: a profile with an activation leaves the names it sets
	// unresolved.
	sbt := NewClient(Options{HomeDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", ProjectDir: project})
	ant := NewClient(Options{HomeDir: t.TempDir(), Tool: "ant", ProjectDir: project})
	base := &Relocation{"g", "new-base", "1"}
	for _, tc := range []struct {
		name     string
		c        *Client
		artifact string
		want     *Relocation
	}{
		{"sbt", sbt, "default", base},
		{"sbt", sbt, "absent", base},
		{"sbt", sbt, "child2", nil},
		{"ant", ant, "default", nil},
		{"ant", ant, "noact", base},
	} {
		if got, err := tc.c.Relocation(t.Context(), ivy, "g", tc.artifact, "1"); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s's Ivy %s: got %+v, %v", tc.name, tc.artifact, got, err)
		}
	}

	// Bazel's maven resolver builds the POM with Maven 3.9's model builder,
	// the system properties of the pin's JVM, which jvmup does not know,
	// and the POM's packaging as the only user property (rules_jvm_external
	// 6.1 to 7.3 and Maven 3.9.10, read in their sources, #168). Only a
	// resolver known to be maven decides.
	bazel := func(resolver, rje string, perRepo map[string]string) *Client {
		return NewClient(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: resolver,
			Build: &model.BuildConfig{RulesJVMExternal: rje, BazelResolvers: perRepo}})
	}
	rje, latest := bazel("maven", "7.3", nil), bazel("maven", "", nil)
	mixed := bazel("coursier", "7.3", map[string]string{"a": model.BazelMixedResolvers})
	for _, tc := range []struct {
		name     string
		c        *Client
		artifact string
		want     *Relocation
	}{
		{"7.3", rje, "default", &Relocation{"g", "new-default", "1"}},
		{"latest", latest, "default", &Relocation{"g", "new-default", "1"}},
		{"7.3", rje, "pkg", &Relocation{"g", "new-pkg", "1"}},
		{"7.3", rje, "pkgkid", &Relocation{"g", "new-parjar", "1"}},
		{"7.3", rje, "osempty", base},
		{"7.3", rje, "noact", base},
		{"7.3", rje, "cond", base},
		{"7.3", rje, "absent", nil},
		{"7.3", rje, "env", nil},
		{"7.3", rje, "jdk", nil},
		{"7.3", rje, "family", nil},
		{"7.3", rje, "file", nil},
		{"7.3", rje, "defother", nil},
		{"mixed", mixed, "default", nil},
		{"mixed", mixed, "noact", base},
	} {
		if got, err := tc.c.Relocation(t.Context(), repo, "g", tc.artifact, "1"); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Bazel's maven resolver %s, %s: got %+v, %v; want %+v", tc.name, tc.artifact, got, err, tc.want)
		}
	}
}

func TestTri(t *testing.T) {
	for _, tc := range []struct{ a, b, and, or tri }{
		{yes, yes, yes, yes}, {yes, no, no, yes}, {no, no, no, no},
		{maybe, yes, maybe, yes}, {maybe, no, no, maybe}, {maybe, maybe, maybe, maybe},
	} {
		if and(tc.a, tc.b) != tc.and || and(tc.b, tc.a) != tc.and || or(tc.a, tc.b) != tc.or || or(tc.b, tc.a) != tc.or {
			t.Errorf("%v %v", tc.a, tc.b)
		}
	}
	if not(yes) != no || not(no) != yes || not(maybe) != maybe {
		t.Error("not")
	}
}

func TestMavenJDKActivation(t *testing.T) {
	for _, tc := range []struct {
		jdk, java string
		want      tri
	}{
		{"21", "21.0.13.1", yes},
		{"2", "21.0.13.1", yes},
		{"1.8", "21.0.13.1", no},
		{"!1.8", "21.0.13.1", yes},
		{"!21", "21.0.13.1", no},
		{"[17,)", "21.0.13.1", yes},
		{"[1.8,17)", "21.0.13.1", no},
		{"(,11]", "1.8.0_472", yes},
		{"[x,)", "21", maybe},
		{"${jdk}", "21", maybe},
		{"21", "", maybe},
	} {
		if got := mavenJDKActivation(tc.jdk, tc.java); got != tc.want {
			t.Errorf("%s on %s: %v", tc.jdk, tc.java, got)
		}
	}
}

func TestMavenOSActivation(t *testing.T) {
	s := func(v string) *string { return &v }
	mac := map[string]string{"os.name": "Mac OS X", "os.arch": "aarch64", "os.version": "15.1", "path.separator": ":"}
	for _, tc := range []struct {
		name   string
		os     pomOS
		system map[string]string
		maven4 bool
		want   tri
	}{
		{"empty never holds", pomOS{}, mac, false, no},
		{"family", pomOS{family: s("mac")}, mac, false, yes},
		{"unix", pomOS{family: s("unix")}, mac, false, yes},
		{"not windows", pomOS{family: s("!windows")}, mac, false, yes},
		{"windows", pomOS{family: s("Windows")}, mac, false, no},
		{"arch", pomOS{name: s("mac os x"), arch: s("aarch64")}, mac, false, yes},
		{"other arch", pomOS{arch: s("amd64")}, mac, false, no},
		{"version", pomOS{version: s("15.1")}, mac, false, yes},
		{"version on Maven 4", pomOS{version: s("15.1")}, mac, true, maybe},
		{"version regex", pomOS{version: s("regex:15.*")}, mac, false, maybe},
		{"name not known", pomOS{name: s("linux")}, map[string]string{}, false, maybe},
		{"one fails", pomOS{name: s("linux"), version: s("regex:x")}, mac, false, no},
	} {
		if got := mavenOSActivation(&tc.os, tc.system, tc.maven4); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestMavenOSFamily(t *testing.T) {
	for _, tc := range []struct {
		family, name, sep string
		want              bool
	}{
		{"windows", "windows 11", ";", true},
		{"win9x", "windows 98", ";", true},
		{"winnt", "windows 11", ";", true},
		{"winnt", "windows 95", ";", false},
		{"dos", "windows 11", ";", false},
		{"dos", "freedos", ";", true},
		{"unix", "linux", ":", true},
		{"unix", "mac os x", ":", true},
		{"unix", "darwin", ":", false},
		{"mac", "darwin", ":", true},
		{"unix", "openvms", ":", false},
		{"openvms", "openvms", ":", true},
		{"tandem", "nonstop_kernel", ":", true},
		{"z/os", "os/390", ":", true},
		{"os/400", "os/400", ":", true},
		{"netware", "netware", ";", true},
		{"os/2", "os/2", ";", true},
		{"linux", "linux", ":", true},
	} {
		if got := MavenOSFamily(tc.family, tc.name, tc.sep); got != tc.want {
			t.Errorf("%s on %q: %v", tc.family, tc.name, got)
		}
	}
}

func TestPropertyActivation(t *testing.T) {
	props := map[string]tri{"set": yes, "empty": yes, "unknown": maybe}
	values := map[string]string{"set": "x"}
	lookup := func(name string) (string, tri) {
		if s, ok := props[name]; ok {
			return values[name], s
		}
		return "", no
	}
	for _, tc := range []struct {
		name, value string
		want        tri
	}{
		{"set", "", yes},
		{"!set", "", no},
		{"empty", "", no},
		{"!empty", "", yes},
		{"none", "", no},
		{"!none", "", yes},
		{"set", "x", yes},
		{"set", "!x", no},
		{"set", "y", no},
		{"none", "!y", yes},
		{"unknown", "", maybe},
		{"!", "", no},
	} {
		if got := propertyActivation(tc.name, tc.value, lookup); got != tc.want {
			t.Errorf("%s=%s: %v", tc.name, tc.value, got)
		}
	}
}
