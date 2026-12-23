package maven

import (
	"encoding/xml"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// activationOf reads an <activation> element.
func activationOf(t *testing.T, x string) *activation {
	t.Helper()
	var a activation
	if err := xml.Unmarshal([]byte(x), &a); err != nil {
		t.Fatal(err)
	}
	return &a
}

// Each condition as Maven 3.10.3's activators evaluate it, on Java
// 21.0.13.1 and macOS 27.2.1 on aarch64; every condition present must hold.
func TestActivationConditions(t *testing.T) {
	dir := t.TempDir()
	writePOMs(t, dir, map[string]string{"src/main/java/A.java": ""})
	s := &session{
		system:  properties{"java.version": "21.0.13.1", "from.system": "s", "user.home": "/home/me"},
		os:      properties{"os.name": "mac os x", "os.version": "27.2.1", "os.arch": "aarch64"},
		unknown: map[string]bool{}, pathSep: ":",
	}
	c := activationContext{s: s, user: properties{"ci": "true", "empty": "", "packaging": "jar"}, dir: dir, project: properties{"jdk": "21", "rel": "src"}}
	for _, tc := range []struct {
		activation string
		want       bool
	}{
		{`<activation/>`, false},
		{`<activation><activeByDefault>true</activeByDefault></activation>`, false},
		// JDK: a prefix, !prefix, ranges (the first three numbers).
		{`<activation><jdk>21</jdk></activation>`, true},
		{`<activation><jdk>2</jdk></activation>`, true},
		{`<activation><jdk>17</jdk></activation>`, false},
		{`<activation><jdk>!1.8</jdk></activation>`, true},
		{`<activation><jdk>!21</jdk></activation>`, false},
		{`<activation><jdk>${jdk}</jdk></activation>`, true},
		{`<activation><jdk>[17,)</jdk></activation>`, true},
		{`<activation><jdk>[17,</jdk></activation>`, true},
		{`<activation><jdk>(,17]</jdk></activation>`, false},
		{`<activation><jdk>[1.8,11)</jdk></activation>`, false},
		{`<activation><jdk>[21,22)</jdk></activation>`, true},
		{`<activation><jdk>(21,22)</jdk></activation>`, true},
		{`<activation><jdk>(21.0.13,22)</jdk></activation>`, false},
		{`<activation><jdk>(21.0.12,22)</jdk></activation>`, true},
		{`<activation><jdk>[21.0.13,21.0.13]</jdk></activation>`, true},
		{`<activation><jdk>[,21.0.13]</jdk></activation>`, true},
		{`<activation><jdk>[x,22)</jdk></activation>`, false},
		{`<activation><jdk>[21</jdk></activation>`, true},
		// OS: family, name, arch, version, each negatable, all must match.
		{`<activation><os><family>mac</family></os></activation>`, true},
		{`<activation><os><family>unix</family></os></activation>`, true},
		{`<activation><os><family>Windows</family></os></activation>`, false},
		{`<activation><os><family>!windows</family></os></activation>`, true},
		{`<activation><os><family>dos</family></os></activation>`, false},
		{`<activation><os><family>os x</family></os></activation>`, true},
		{`<activation><os><name>Mac OS X</name><arch>aarch64</arch></os></activation>`, true},
		{`<activation><os><name>mac os x</name><arch>amd64</arch></os></activation>`, false},
		{`<activation><os><name>!linux</name><arch>!amd64</arch></os></activation>`, true},
		{`<activation><os><version>27.2.1</version></os></activation>`, true},
		{`<activation><os><version>!27.2.1</version></os></activation>`, false},
		{`<activation><os><version>regex:2\d\..*</version></os></activation>`, true},
		{`<activation><os><version>regex:2\d</version></os></activation>`, false},
		{`<activation><os/></activation>`, false},
		// Property: user, then system properties; never the POM's own.
		{`<activation><property><name>ci</name></property></activation>`, true},
		{`<activation><property><name>!ci</name></property></activation>`, false},
		{`<activation><property><name>empty</name></property></activation>`, false},
		{`<activation><property><name>!empty</name></property></activation>`, true},
		{`<activation><property><name>nothere</name></property></activation>`, false},
		{`<activation><property><name>!nothere</name></property></activation>`, true},
		{`<activation><property><name>ci</name><value>true</value></property></activation>`, true},
		{`<activation><property><name>ci</name><value>!true</value></property></activation>`, false},
		{`<activation><property><name>nothere</name><value>!x</value></property></activation>`, true},
		{`<activation><property><name>from.system</name><value>s</value></property></activation>`, true},
		{`<activation><property><name>jdk</name></property></activation>`, false},
		{`<activation><property><name>packaging</name><value>jar</value></property></activation>`, true},
		{`<activation><property><name></name></property></activation>`, false},
		{`<activation><property><name>!</name></property></activation>`, false},
		// File: <exists> wins over <missing>; relative to the project.
		{`<activation><file><exists>${basedir}/src/main/java</exists></file></activation>`, true},
		{`<activation><file><exists>${project.basedir}/src/test</exists></file></activation>`, false},
		{`<activation><file><exists>${rel}/main</exists></file></activation>`, true},
		{`<activation><file><missing>src/test</missing></file></activation>`, true},
		{`<activation><file><exists>src/test</exists><missing>src/test</missing></file></activation>`, false},
		{`<activation><file/></activation>`, false},
		// Every condition present must hold.
		{`<activation><jdk>21</jdk><property><name>ci</name></property></activation>`, true},
		{`<activation><jdk>21</jdk><property><name>nothere</name></property></activation>`, false},
		{`<activation><activeByDefault>true</activeByDefault><jdk>21</jdk></activation>`, true},
	} {
		got, why := c.conditions(activationOf(t, tc.activation))
		if got != tc.want || why != "" {
			t.Errorf("%s: got %v (%s), want %v", tc.activation, got, why, tc.want)
		}
	}
}

// A repository POM ignores the user properties and has no project
// directory; a value that needs a fact jvmup does not know is not
// evaluated, and says why.
func TestActivationExternalAndUnknown(t *testing.T) {
	s := &session{system: properties{"from.system": "s"}, os: properties{}, unknown: map[string]bool{"java.version": true, "os.name": true, "os.version": true, "os.arch": true}, pathSep: ":"}
	c := activationContext{s: s, user: properties{"ci": "true"}, external: true}
	for _, tc := range []struct {
		activation string
		want       bool
		why        string
	}{
		{`<activation><property><name>ci</name></property></activation>`, false, ""},
		{`<activation><property><name>from.system</name></property></activation>`, true, ""},
		{`<activation><file><exists>${basedir}/x</exists></file></activation>`, false, ""},
		{`<activation><file><exists>x</exists></file></activation>`, false, ""},
		{`<activation><jdk>21</jdk></activation>`, false, "Java version"},
		{`<activation><os><family>unix</family></os></activation>`, false, "os.name"},
		{`<activation><os><arch>amd64</arch></os></activation>`, false, "os.arch"},
		{`<activation><os><version>1</version></os></activation>`, false, "os.version"},
		{`<activation><os><name>linux</name></os></activation>`, false, "os.name"},
	} {
		got, why := c.conditions(activationOf(t, tc.activation))
		if got != tc.want || (tc.why == "") != (why == "") || !strings.Contains(why, tc.why) {
			t.Errorf("%s: got %v %q", tc.activation, got, why)
		}
	}
	// A regular expression Go cannot read (Java's lookarounds, say) is not
	// evaluated.
	c.s.unknown = map[string]bool{}
	c.s.os = properties{"os.version": "1"}
	if got, why := c.conditions(activationOf(t, `<activation><os><version>regex:(?!x).*</version></os></activation>`)); got || !strings.Contains(why, "regular expression") {
		t.Errorf("regex: %v %q", got, why)
	}
	c.s.unknown = map[string]bool{"os.name": true}
	// On Windows the family is known without the name.
	s.pathSep = ";"
	if got, why := c.conditions(activationOf(t, `<activation><os><family>windows</family></os></activation>`)); !got || why != "" {
		t.Errorf("windows family: %v %q", got, why)
	}
	if got, why := c.conditions(activationOf(t, `<activation><os><family>unix</family></os></activation>`)); got || why != "" {
		t.Errorf("unix family on windows: %v %q", got, why)
	}
}

// Profile selection: -P activates and deactivates; profiles active by
// default stay off when another profile of the same POM is active, but
// not because of a settings profile.
func TestSelectProfiles(t *testing.T) {
	s := &session{system: properties{}, os: properties{}, unknown: map[string]bool{"java.version": true}, pathSep: ":",
		active: map[string]bool{"named": true, "killed": true}, inactive: map[string]bool{"killed": true, "def-off": true}}
	c := activationContext{s: s, user: properties{"ci": "1"}}
	byDefault := activationOf(t, `<activation><activeByDefault>true</activeByDefault></activation>`)
	ci := activationOf(t, `<activation><property><name>ci</name></property></activation>`)
	off := activationOf(t, `<activation><property><name>off</name></property></activation>`)
	jdk := activationOf(t, `<activation><jdk>21</jdk></activation>`)
	for _, tc := range []struct {
		name   string
		ids    []string
		acts   []*activation
		pom    bool
		active []int
		why    []int
	}{
		{"default alone", []string{"d", "x"}, []*activation{byDefault, off}, true, []int{0}, nil},
		{"default and an active one", []string{"d", "c"}, []*activation{byDefault, ci}, true, []int{1}, nil},
		{"named with -P", []string{"d", "named"}, []*activation{byDefault, nil}, true, []int{1}, nil},
		{"deactivated wins", []string{"killed", "d"}, []*activation{ci, byDefault}, true, []int{1}, nil},
		{"default deactivated", []string{"def-off", "d"}, []*activation{byDefault, byDefault}, true, []int{1}, nil},
		{"settings default stays", []string{"d", "c"}, []*activation{byDefault, ci}, false, []int{0, 1}, nil},
		{"unknown fact", []string{"j", "d"}, []*activation{jdk, byDefault}, true, []int{1}, []int{0}},
	} {
		active, unevaluated := c.selectProfiles(tc.ids, tc.acts, tc.pom)
		var why []int
		for i := range tc.ids {
			if _, ok := unevaluated[i]; ok {
				why = append(why, i)
			}
		}
		if !slices.Equal(active, tc.active) || !slices.Equal(why, tc.why) {
			t.Errorf("%s: active %v unevaluated %v", tc.name, active, unevaluated)
		}
	}
}

// A relative file path is taken from the project's directory, also on
// Windows paths.
func TestFileActivationPaths(t *testing.T) {
	dir := t.TempDir()
	writePOMs(t, dir, map[string]string{"sub dir/marker": ""})
	c := activationContext{s: &session{system: properties{}}, dir: dir}
	if !c.file(filepath.Join("sub dir", "marker"), "") || !c.file(filepath.Join(dir, "sub dir", "marker"), "") || c.file("", "sub dir") {
		t.Error("relative or absolute path not found")
	}
}

// A -D without a value is an empty system property when the JVM's options
// give it (MAVEN_OPTS, JAVA_TOOL_OPTIONS), as the JVM sets it, and "true"
// on Maven's command line (.mvn/maven.config): a profile activated by the
// name is off with the first and on with the second, one activated by
// !name the other way round (observed with Maven 3.10.3 and 4.0.0-rc-7,
// also for .mvn/jvm.config and MAVEN_ARGS) (#139).
func TestValuelessDefineActivation(t *testing.T) {
	for _, tc := range []struct {
		name, opts, tool, config, jvm, args string
		named                               bool
	}{
		{"none", "", "", "", "", "", false},
		{"MAVEN_OPTS -Dx", "-Dx", "", "", "", "", false},
		{"MAVEN_OPTS -Dx=", "-Dx=", "", "", "", "", false},
		{"JAVA_TOOL_OPTIONS -Dx", "", "-Dx", "", "", "", false},
		{"jvm.config -Dx", "", "", "", "-Dx", "", false},
		{"maven.config -Dx", "", "", "-Dx\n", "", "", true},
		{"MAVEN_ARGS -Dx", "", "", "", "", "-Dx", true},
		{"MAVEN_OPTS -Dx=a", "-Dx=a", "", "", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MAVEN_OPTS", tc.opts)
			t.Setenv("JAVA_TOOL_OPTIONS", tc.tool)
			t.Setenv("JDK_JAVA_OPTIONS", "")
			t.Setenv("MAVEN_ARGS", tc.args)
			t.Setenv("MAVEN_SKIP_RC", "1")
			root := t.TempDir()
			writePOMs(t, root, map[string]string{".mvn/maven.config": tc.config, ".mvn/jvm.config": tc.jvm})
			s := newSession(root, "", sessionEnv{home: t.TempDir(), goos: "linux", goarch: "amd64", runtime: parseRuntime([]byte(mvnV))})
			c := activationContext{s: s, user: s.user, dir: root}
			if got, _ := c.property("x", ""); got != tc.named {
				t.Errorf("x: %v, want %v", got, tc.named)
			}
			if got, _ := c.property("!x", ""); got == tc.named {
				t.Errorf("!x: %v, want %v", got, !tc.named)
			}
		})
	}
}
