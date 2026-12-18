package metadata

import (
	"encoding/xml"
	"regexp"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// pomProfile is a <profile> of a dependency's POM: how it is activated and
// the properties it sets.
type pomProfile struct {
	activation *pomActivation // nil without <activation>
	properties map[string]string
}

// pomActivation is a profile's <activation>; a nil field is absent.
type pomActivation struct {
	activeByDefault bool
	jdk             *string
	os              *pomOS // nil without <os>
	property        *struct{ name, value string }
	file            bool // <file>
	// other is set for any other element, such as Maven 4's <packaging>
	// and <condition>.
	other bool
}

type pomOS struct{ name, family, arch, version *string }

// xmlProfile is how decodePOM reads a <profile>.
type xmlProfile struct {
	Activation *struct {
		ActiveByDefault string  `xml:"activeByDefault"`
		JDK             *string `xml:"jdk"`
		OS              *struct {
			Name    *string `xml:"name"`
			Family  *string `xml:"family"`
			Arch    *string `xml:"arch"`
			Version *string `xml:"version"`
		} `xml:"os"`
		Property *struct {
			Name  string `xml:"name"`
			Value string `xml:"value"`
		} `xml:"property"`
		File  *struct{} `xml:"file"`
		Other []struct {
			XMLName xml.Name
		} `xml:",any"`
	} `xml:"activation"`
	Properties struct {
		Entries []struct {
			XMLName xml.Name
			Value   string `xml:",chardata"`
		} `xml:",any"`
	} `xml:"properties"`
}

func (x xmlProfile) profile() pomProfile {
	p := pomProfile{properties: map[string]string{}}
	for _, e := range x.Properties.Entries {
		p.properties[e.XMLName.Local] = strings.TrimSpace(e.Value)
	}
	if a := x.Activation; a != nil {
		p.activation = &pomActivation{activeByDefault: strings.TrimSpace(a.ActiveByDefault) == "true", jdk: a.JDK, file: a.File != nil, other: len(a.Other) > 0}
		if a.OS != nil {
			p.activation.os = &pomOS{a.OS.Name, a.OS.Family, a.OS.Arch, a.OS.Version}
		}
		if a.Property != nil {
			p.activation.property = &struct{ name, value string }{strings.TrimSpace(a.Property.Name), strings.TrimSpace(a.Property.Value)}
		}
	}
	return p
}

// tri is a condition that holds, does not, or that jvmup cannot decide.
type tri int8

const (
	no tri = iota
	yes
	maybe
)

func and(a, b tri) tri {
	switch {
	case a == no || b == no:
		return no
	case a == maybe || b == maybe:
		return maybe
	}
	return yes
}

func or(a, b tri) tri {
	switch {
	case a == yes || b == yes:
		return yes
	case a == maybe || b == maybe:
		return maybe
	}
	return no
}

func not(a tri) tri {
	switch a {
	case yes:
		return no
	case no:
		return yes
	}
	return maybe
}

func triOf(b bool) tri {
	if b {
		return yes
	}
	return no
}

// profileProperties returns the properties the active profiles of doc set
// as the build tool reads a dependency's POM (rules), a later profile
// winning, and the names that a profile jvmup cannot tell to be active or
// not may set: resolve leaves those unresolved. A POM's active profiles
// set its own properties over its <properties>, and a child's
// <properties> win over them (checked with Maven 3.8.8, 3.9.16, 3.10.3
// and 4.0.0-rc-7, coursier 2.1.24 and Gradle 9.9.4, #155).
//
// A profile is active when its activation holds (activation) or, for one
// active by default, when no other profile of the POM is, whatever its own
// conditions; coursier takes one active by default whatever the others
// (Resolution.profileIsActive of 2.1.24). id is the POM's coordinates,
// requested the POM whose parent chain led to doc (doc itself when it was
// requested); bazelMaven is set when Bazel's maven resolver reads it
// (bazelMavenProfiles).
func (c *Client) profileProperties(doc, requested *pomDoc, id [3]string, rules pomRules, bazelMaven bool) (values map[string]string, unknown map[string]bool) {
	if len(doc.profiles) == 0 || rules == ivyPOMRules {
		// sbt's Ivy applies no profile, not even one active by default
		// (checked with sbt 1.9.9).
		return nil, nil
	}
	conds := make([]tri, len(doc.profiles))
	anyActive := no
	for i, p := range doc.profiles {
		if rules == gradlePOMRules && p.activation != nil && p.activation.activeByDefault {
			// Gradle takes it as one active by default only, its
			// <property> unread (PomReader.parseActivePomProfiles).
			continue
		}
		conds[i] = c.activation(doc, requested, id, p.activation, rules, bazelMaven)
		anyActive = or(anyActive, conds[i])
	}
	values, unknown = map[string]string{}, map[string]bool{}
	for i, p := range doc.profiles {
		state := conds[i]
		if p.activation != nil && p.activation.activeByDefault {
			if rules == coursierPOMRules {
				state = yes
			} else {
				state = or(state, not(anyActive))
			}
		}
		if !c.profilesChecked(rules, bazelMaven) && p.activation != nil {
			// A tool whose profile rules jvmup has not checked.
			state = maybe
		}
		for k, v := range p.properties {
			switch state {
			case yes:
				values[k] = v
				delete(unknown, k)
			case maybe:
				unknown[k] = true
			}
		}
	}
	return values, unknown
}

// profilesChecked reports whether jvmup knows how the build tool activates
// profiles in a dependency's POM: Maven, coursier, Gradle (also Bazel's
// gradle resolver), sbt's Ivy and Bazel's maven resolver (bazelMaven). Ant's
// Ivy, a Bazel resolver jvmup does not know and tools jvmup does not know
// keep Maven's placeholder rules, but not its profile activation, which was
// not checked against them.
func (c *Client) profilesChecked(rules pomRules, bazelMaven bool) bool {
	return rules != mavenPOMRules || c.opts.Tool == "maven" || bazelMaven
}

// activation is whether a profile's activation conditions hold, all of
// them; no when it has none:
//
//   - Gradle activates a profile whose <property> names a property with !
//     in front, whatever the rest, and nothing else;
//   - coursier reads <jdk>, <os> and <property> and nothing else. The JDK
//     and the OS are those of the JVM that runs it, which jvmup does not
//     know; a property is one of the POM's, a parent's too;
//   - Maven compares <jdk> and <os> with its JVM's java.version, os.name,
//     os.arch, os.version and path.separator, and <property> with its user
//     and system properties (Maven 4 also the POM's and its parents'). It
//     ignores <file> from 3.10 (Maven 3.9 and older check the file), and
//     Maven 4 knows <packaging> and <condition>. Maven 3.9 and 4 make the
//     requested POM's packaging a user property, which its parents'
//     profiles see too; Maven 3.10 does not (checked with 3.9.16, 3.10.3
//     and 4.0.0-rc-7, #168);
//   - Bazel's maven resolver (bazelMaven) has Maven 3.9's rules with the
//     system properties of the pin's JVM, which jvmup does not know (its
//     -D options come from JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS,
//     _JAVA_OPTIONS, the java_binary launcher's JVM_FLAGS and the Java
//     configuration's default JVM options, among others), and no user
//     property but the requested POM's packaging: only that and the POM
//     itself decide.
func (c *Client) activation(doc, requested *pomDoc, id [3]string, a *pomActivation, rules pomRules, bazelMaven bool) tri {
	if a == nil {
		return no
	}
	switch rules {
	case gradlePOMRules:
		return triOf(a.property != nil && strings.HasPrefix(a.property.name, "!"))
	case coursierPOMRules:
		present, holds := false, yes
		if a.jdk != nil {
			present, holds = true, maybe
		}
		if a.os != nil && (a.os.name != nil || a.os.family != nil || a.os.arch != nil || a.os.version != nil) {
			present, holds = true, maybe
		}
		if a.property != nil {
			present = true
			holds = and(holds, propertyActivation(a.property.name, a.property.value, func(name string) (string, tri) {
				return coursierActivationProperty(doc, id, name)
			}))
		}
		if !present {
			return no
		}
		return holds
	}
	if bazelMaven {
		return c.mavenActivation(doc, requested, a, "3.9.10", true)
	}
	if c.opts.Tool != "maven" {
		return triOf(a.jdk != nil || a.os != nil || a.property != nil || a.file || a.other)
	}
	tool := c.opts.ToolVersion
	if tool != "" {
		return c.mavenActivation(doc, requested, a, tool, false)
	}
	// The Maven version is not known: the rules of 3.8, 3.9, 3.10 and 4
	// must agree.
	v := c.mavenActivation(doc, requested, a, "3.9.16", false)
	for _, other := range []string{"4.0.0", "3.8.8", "3.10.3"} {
		if c.mavenActivation(doc, requested, a, other, false) != v {
			return maybe
		}
	}
	return v
}

// mavenActivation is activation for a Maven build run by Maven tool, or
// for Bazel's maven resolver (bazel), whose JVM's system properties are
// not known.
func (c *Client) mavenActivation(doc, requested *pomDoc, a *pomActivation, tool string, bazel bool) tri {
	major, _, _ := strings.Cut(tool, ".")
	maven4 := version.Compare(major, "4") >= 0
	system := c.settings.pomProperties
	present, holds := false, yes
	add := func(t tri) {
		present = true
		holds = and(holds, t)
	}
	if a.jdk != nil {
		add(mavenJDKActivation(strings.TrimSpace(*a.jdk), system["java.version"]))
	}
	if a.os != nil {
		add(mavenOSActivation(a.os, system, maven4))
	}
	if a.property != nil {
		add(propertyActivation(a.property.name, a.property.value, func(name string) (string, tri) {
			if name == "packaging" && version.Compare(tool, "3.9.0") >= 0 && (maven4 || version.Compare(tool, "3.10.0") < 0) {
				// Maven 3.9 and 4 take the requested POM's packaging as
				// written, jar when it has none, also with -Dpackaging
				// (its DefaultArtifactDescriptorReader leaves a
				// dependency's POM no other user property: checked with
				// Maven 3.9.16 and 4.0.0-rc-7, #178).
				if requested.packaging == "" {
					return "jar", yes
				}
				return requested.packaging, yes
			}
			if bazel {
				return "", maybe
			}
			v, defined := c.systemProperty(name)
			if maven4 && defined == no {
				return c.modelProperty(doc, name)
			}
			if maven4 && defined == yes {
				// Which of the two Maven 4 takes was not checked.
				if _, inModel := c.modelProperty(doc, name); inModel != no {
					return "", maybe
				}
			}
			return v, defined
		}))
	}
	if a.file {
		if version.Compare(tool, "3.10.0") >= 0 {
			add(no)
		} else {
			add(maybe)
		}
	}
	if a.other && maven4 {
		add(maybe)
	}
	if !present {
		return no
	}
	return holds
}

// coursierActivationProperty is a property for coursier's profile
// activation: the POM's coordinates and packaging (also with project. and
// pom.) and, when it has a parent, the parent's (parent., project.parent.),
// over its own properties, whose placeholders coursier fills from each
// other (maybe here), over its parents' (maybe: not read here)
// (Resolution.projectProperties of 2.1.24).
func coursierActivationProperty(doc *pomDoc, id [3]string, name string) (string, tri) {
	packaging := doc.packaging
	if packaging == "" {
		packaging = "jar"
	}
	static := map[string]string{
		"pom.groupId": id[0], "pom.artifactId": id[1], "pom.version": id[2],
		"groupId": id[0], "artifactId": id[1], "version": id[2],
		"project.groupId": id[0], "project.artifactId": id[1], "project.version": id[2],
		"project.packaging": packaging,
	}
	if p := doc.parent; p.artifact != "" {
		for _, prefix := range []string{"project.parent.", "parent."} {
			static[prefix+"groupId"], static[prefix+"artifactId"], static[prefix+"version"] = p.group, p.artifact, p.version
		}
	}
	if v, ok := static[name]; ok {
		if strings.Contains(v, "${") {
			return "", maybe
		}
		return v, yes
	}
	if v, ok := doc.properties[name]; ok && strings.Contains(v, "${") {
		return "", maybe
	}
	return modelPropertyOf(doc, name)
}

// modelProperty is the POM's own property name for profile activation:
// yes with its value when the POM has it, no when neither it nor a parent
// can (it has no parent), maybe otherwise.
func (c *Client) modelProperty(doc *pomDoc, name string) (string, tri) {
	return modelPropertyOf(doc, name)
}

func modelPropertyOf(doc *pomDoc, name string) (string, tri) {
	if v, ok := doc.properties[name]; ok {
		return v, yes
	}
	if doc.parent.artifact != "" {
		return "", maybe
	}
	return "", no
}

// builtinProperties are prefixes of the system properties that a JVM or
// Maven sets on its own (java -XshowSettings:properties of JDK 21 and 25,
// and what the mvn script and Maven add), whose values jvmup mostly does
// not know; and whole names without a dot.
var (
	builtinPrefixes = []string{"java.", "javax.", "jdk.", "sun.", "os.", "user.", "file.", "line.", "path.", "native.", "stdin.", "stdout.",
		"stderr.", "maven.", "classworlds.", "library.", "guice.", "jansi.", "awt.", "ftp.", "http.", "https.", "socks", "apple.", "jna.", "env."}
	builtinNames = []string{"gopherProxySet"}
)

// systemProperty is a user or system property of a Maven build's JVM for
// profile activation: yes with its value when jvmup knows it, yes with
// "" when it is a -D option whose value jvmup does not take (maybe then),
// maybe for a name the JVM or Maven may set on its own, no otherwise.
// env.NAME is an environment variable (on Windows, where Maven keeps the
// names in upper case, maybe): one exported empty is set, with "" (with
// version=, <value>!</value> left a profile inactive in Maven 3.8.8 to
// 4.0.0-rc-7, unlike an unset version, #168).
func (c *Client) systemProperty(name string) (string, tri) {
	if v, ok := c.settings.pomProperties[name]; ok {
		return v, yes
	}
	if c.settings.pomDefines[name] {
		return "", maybe
	}
	if env, ok := strings.CutPrefix(name, "env."); ok && c.settings.pomLookupEnv != nil {
		switch v, set := c.settings.pomLookupEnv(env); {
		case set == no:
			return "", no
		case set == maybe || v != "":
			// Its value is never taken; an rc file may change it.
			return "", maybe
		}
		return "", yes
	}
	for _, p := range builtinPrefixes {
		if strings.HasPrefix(name, p) {
			return "", maybe
		}
	}
	for _, n := range builtinNames {
		if name == n {
			return "", maybe
		}
	}
	return "", no
}

// propertyActivation is Maven's PropertyProfileActivator, which coursier
// follows: a name alone needs a value that is not empty, !name none; a
// value must equal it, !value must not. lookup gives the property and
// whether it is set. A ${...} in either is not expanded: maybe.
func propertyActivation(name, value string, lookup func(string) (string, tri)) tri {
	if strings.Contains(name+value, "${") {
		return maybe
	}
	name, reverseName := strings.CutPrefix(name, "!")
	if name == "" {
		return no
	}
	actual, set := lookup(name)
	if set == maybe {
		return maybe
	}
	if value != "" {
		value, reverse := strings.CutPrefix(value, "!")
		return triOf((set == yes && value == actual) != reverse)
	}
	return triOf((set == yes && actual != "") != reverseName)
}

// mavenJDKActivation is Maven's JdkVersionProfileActivator: a prefix of
// java.version, !prefix, or a range such as [1.8,11); maybe when the Java
// version is not known.
func mavenJDKActivation(jdk, javaVersion string) tri {
	if javaVersion == "" || strings.Contains(jdk, "${") {
		return maybe
	}
	if rest, ok := strings.CutPrefix(jdk, "!"); ok {
		return triOf(!strings.HasPrefix(javaVersion, rest))
	}
	if strings.HasPrefix(jdk, "[") || strings.HasPrefix(jdk, "(") {
		in, err := MavenJDKInRange(javaVersion, jdk)
		if err != nil {
			return maybe
		}
		return triOf(in)
	}
	return triOf(strings.HasPrefix(javaVersion, jdk))
}

// mavenOSActivation is Maven's OperatingSystemProfileActivator: family,
// name, arch and version, each compared in lower case and negated with !,
// against the system properties jvmup knows; maybe when one it needs is
// not known. An <os> without any of them never holds, which leaves the
// whole activation false (checked with Maven 3.8.8, 3.9.16, 3.10.3 and
// 4.0.0-rc-7, #168). Maven 4's version ranges are not followed.
func mavenOSActivation(o *pomOS, system map[string]string, maven4 bool) tri {
	if o.name == nil && o.family == nil && o.arch == nil && o.version == nil {
		return no
	}
	holds := yes
	test := func(spec *string, property string, match func(test, actual string) bool) {
		if spec == nil {
			return
		}
		s := strings.ToLower(strings.TrimSpace(*spec))
		actual, known := system[property]
		if !known || strings.Contains(s, "${") || property == "os.version" && (maven4 || strings.HasPrefix(s, "regex:")) {
			holds = and(holds, maybe)
			return
		}
		s, reverse := strings.CutPrefix(s, "!")
		holds = and(holds, triOf(match(s, strings.ToLower(actual)) != reverse))
	}
	equal := func(test, actual string) bool { return test == actual }
	test(o.family, "os.name", func(family, name string) bool { return MavenOSFamily(family, name, system["path.separator"]) })
	test(o.name, "os.name", equal)
	test(o.arch, "os.arch", equal)
	test(o.version, "os.version", equal)
	return holds
}

type jdkRangeValue struct {
	value  string
	closed bool
}

var (
	jdkFilter1 = regexp.MustCompile(`[^\d._-]`)
	jdkFilter2 = regexp.MustCompile(`[._-]`)
)

// MavenJDKInRange is Maven's JdkVersionProfileActivator.isInRange: the
// first three numbers of the Java version v against the bounds of spec,
// such as [1.8,11); an error where Java's Integer.parseInt fails.
func MavenJDKInRange(v, spec string) (bool, error) {
	var ranges []jdkRangeValue
	tokens := strings.Split(spec, ",")
	// Java's String.split drops trailing empty strings.
	for len(tokens) > 0 && tokens[len(tokens)-1] == "" {
		tokens = tokens[:len(tokens)-1]
	}
	for _, t := range tokens {
		switch {
		case strings.HasPrefix(t, "["):
			ranges = append(ranges, jdkRangeValue{strings.TrimSpace(strings.ReplaceAll(t, "[", "")), true})
		case strings.HasPrefix(t, "("):
			ranges = append(ranges, jdkRangeValue{strings.TrimSpace(strings.ReplaceAll(t, "(", "")), false})
		case strings.HasSuffix(t, "]"):
			ranges = append(ranges, jdkRangeValue{strings.TrimSpace(strings.ReplaceAll(t, "]", "")), true})
		case strings.HasSuffix(t, ")"):
			ranges = append(ranges, jdkRangeValue{strings.TrimSpace(strings.ReplaceAll(t, ")", "")), false})
		case t == "":
			ranges = append(ranges, jdkRangeValue{"", false})
		}
	}
	if len(ranges) < 2 {
		ranges = append(ranges, jdkRangeValue{"99999999", false})
	}
	left, err := jdkRelation(v, ranges[0], true)
	switch {
	case err != nil:
		return false, err
	case left == 0:
		return true, nil
	case left < 0:
		return false, nil
	}
	right, err := jdkRelation(v, ranges[1], false)
	return right <= 0, err
}

func jdkRelation(v string, r jdkRangeValue, isLeft bool) (int, error) {
	if r.value == "" {
		if isLeft {
			return 1, nil
		}
		return -1, nil
	}
	vt := jdkFilter2.Split(jdkFilter1.ReplaceAllString(v, ""), -1)
	rt := strings.Split(r.value, ".")
	for len(vt) < 3 {
		vt = append(vt, "0")
	}
	for len(rt) < 3 {
		rt = append(rt, "0")
	}
	for i := range 3 {
		x, err := strconv.ParseInt(vt[i], 10, 32)
		if err != nil {
			return 0, err
		}
		y, err := strconv.ParseInt(rt[i], 10, 32)
		if err != nil {
			return 0, err
		}
		if x < y {
			return -1, nil
		} else if x > y {
			return 1, nil
		}
	}
	if !r.closed {
		if isLeft {
			return -1, nil
		}
		return 1, nil
	}
	return 0, nil
}

// MavenOSFamily is Maven's Os.isFamily (org.apache.maven.utils.Os in
// 3.10.3): whether the OS named name (in lower case), whose path separator
// is pathSep, is of the family.
func MavenOSFamily(family, name, pathSep string) bool {
	windows := strings.Contains(name, "windows")
	is9x := windows && (strings.Contains(name, "95") || strings.Contains(name, "98") || strings.Contains(name, "me") || strings.Contains(name, "ce"))
	switch family {
	case "windows":
		return windows
	case "win9x":
		return is9x
	case "winnt":
		return windows && !is9x
	case "os/2", "netware", "openvms", "os/400":
		return strings.Contains(name, family)
	case "dos":
		return pathSep == ";" && !strings.Contains(name, "netware") && !windows
	case "mac":
		return strings.Contains(name, "mac") || strings.Contains(name, "darwin")
	case "tandem":
		return strings.Contains(name, "nonstop_kernel")
	case "unix":
		return pathSep == ":" && !strings.Contains(name, "openvms") &&
			(!MavenOSFamily("mac", name, pathSep) || strings.HasSuffix(name, "x"))
	case "z/os":
		return strings.Contains(name, "z/os") || strings.Contains(name, "os/390")
	}
	return strings.Contains(name, family)
}
