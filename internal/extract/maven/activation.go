package maven

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// activation is a profile's <activation>. A nil field is absent; Maven
// tells absent from empty.
type activation struct {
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
	File *struct {
		Exists  string `xml:"exists"`
		Missing string `xml:"missing"`
	} `xml:"file"`
}

// activationContext is what profile activation reads, as Maven 3.10.3's
// DefaultModelBuilder sets it up for one POM: the session, the user
// properties of the project being built (with the properties of the active
// settings profiles), the directory of that project (also for its
// parents' profiles), and the POM's own <properties>, which only expand
// activation values and never activate a profile.
type activationContext struct {
	s       *session
	user    properties
	dir     string
	project properties
	// external is a POM from the local repository (an imported BOM or its
	// parent): Maven ignores the user properties and file activation there.
	external bool
}

// selectProfiles returns the indexes of the active profiles among ids and
// activations, as Maven's DefaultProfileSelector picks them: a profile
// named with -P, or whose every activation condition holds, is active; a
// profile deactivated with -P is not; profiles active by default are
// active only when no other profile of the same POM is. pom is false for
// settings.xml profiles, which stay active by default anyway. unevaluated
// says, per profile, why its activation could not be evaluated: it is then
// taken as inactive.
func (c activationContext) selectProfiles(ids []string, activations []*activation, pom bool) (active []int, unevaluated map[int]string) {
	var byDefault []int
	activated := false
	for i, id := range ids {
		a := activations[i]
		if c.s.inactive[id] {
			continue
		}
		on, why := false, ""
		if c.s.active[id] {
			on = true
		} else if a != nil {
			on, why = c.conditions(a)
		}
		if why != "" {
			if unevaluated == nil {
				unevaluated = map[int]string{}
			}
			unevaluated[i] = why
		}
		switch {
		case on:
			active = append(active, i)
			if pom {
				activated = true
			}
		case a != nil && strings.TrimSpace(a.ActiveByDefault) == "true":
			if pom {
				byDefault = append(byDefault, i)
			} else {
				active = append(active, i)
			}
		}
	}
	if !activated {
		active = append(active, byDefault...)
	}
	return active, unevaluated
}

// conditions reports whether every activation condition present holds;
// false when none is. why is not empty when a condition needs a fact about
// Maven's JVM that jvmup does not know.
func (c activationContext) conditions(a *activation) (bool, string) {
	present, active := false, true
	var why string
	check := func(on bool, unknown string) {
		present = true
		if unknown != "" {
			why, active = unknown, false
		}
		active = active && on
	}
	if a.JDK != nil {
		check(c.jdk(c.expand(*a.JDK)))
	}
	if a.OS != nil {
		check(c.os(a))
	}
	if a.Property != nil {
		check(c.property(c.expand(a.Property.Name), c.expand(a.Property.Value)), "")
	}
	if a.File != nil {
		check(c.file(a.File.Exists, a.File.Missing), "")
	}
	return present && active, why
}

// expand interpolates an activation value with the POM's own properties,
// then the user and the system properties.
func (c activationContext) expand(s string) string {
	return layer(c.s.system, c.userProperties(), c.project).expandAll(strings.TrimSpace(s))
}

func (c activationContext) userProperties() properties {
	if c.external {
		return nil
	}
	return c.user
}

// jdk is JdkVersionProfileActivator: a prefix of java.version, !prefix, or
// a range such as [1.8,11).
func (c activationContext) jdk(jdk string) (bool, string) {
	v, ok := c.s.system["java.version"]
	if !ok || c.s.unknown["java.version"] {
		return false, "its <jdk> activation needs the Java version Maven runs on, which jvmup could not learn"
	}
	if rest, ok := strings.CutPrefix(jdk, "!"); ok {
		return !strings.HasPrefix(v, rest), ""
	}
	if strings.HasPrefix(jdk, "[") || strings.HasPrefix(jdk, "(") {
		in, _ := inJDKRange(v, jdk)
		return in, ""
	}
	return strings.HasPrefix(v, jdk), ""
}

type rangeValue struct {
	value  string
	closed bool
}

var (
	jdkFilter1 = regexp.MustCompile(`[^\d._-]`)
	jdkFilter2 = regexp.MustCompile(`[._-]`)
)

// inJDKRange is JdkVersionProfileActivator.isInRange: the first three
// numbers of the version against the bounds; an error where Java's
// Integer.parseInt fails.
func inJDKRange(v, spec string) (bool, error) {
	var ranges []rangeValue
	tokens := strings.Split(spec, ",")
	// Java's String.split drops trailing empty strings.
	for len(tokens) > 0 && tokens[len(tokens)-1] == "" {
		tokens = tokens[:len(tokens)-1]
	}
	for _, t := range tokens {
		switch {
		case strings.HasPrefix(t, "["):
			ranges = append(ranges, rangeValue{strings.TrimSpace(strings.ReplaceAll(t, "[", "")), true})
		case strings.HasPrefix(t, "("):
			ranges = append(ranges, rangeValue{strings.TrimSpace(strings.ReplaceAll(t, "(", "")), false})
		case strings.HasSuffix(t, "]"):
			ranges = append(ranges, rangeValue{strings.TrimSpace(strings.ReplaceAll(t, "]", "")), true})
		case strings.HasSuffix(t, ")"):
			ranges = append(ranges, rangeValue{strings.TrimSpace(strings.ReplaceAll(t, ")", "")), false})
		case t == "":
			ranges = append(ranges, rangeValue{"", false})
		}
	}
	if len(ranges) < 2 {
		ranges = append(ranges, rangeValue{"99999999", false})
	}
	left, err := relation(v, ranges[0], true)
	switch {
	case err != nil:
		return false, err
	case left == 0:
		return true, nil
	case left < 0:
		return false, nil
	}
	right, err := relation(v, ranges[1], false)
	return right <= 0, err
}

func relation(v string, r rangeValue, isLeft bool) (int, error) {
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

// os is OperatingSystemProfileActivator: family, name, arch and version,
// each compared in lower case and negated with !; the version may be
// regex:<Java regular expression>.
func (c activationContext) os(a *activation) (bool, string) {
	o := a.OS
	if o.Family == nil && o.Name == nil && o.Arch == nil && o.Version == nil {
		return false, ""
	}
	fact := func(name string) (string, string) {
		if c.s.unknown[name] {
			return "", "its <os> activation needs " + name + " of the JVM Maven runs on, which jvmup could not learn"
		}
		return c.s.os[name], ""
	}
	negated := func(test string) (string, bool) {
		test = strings.ToLower(test)
		rest, ok := strings.CutPrefix(test, "!")
		return rest, ok
	}
	if o.Family != nil {
		name, why := fact("os.name")
		if why != "" && c.s.pathSep == ";" {
			// Every Windows name Java reports has "windows" in it.
			name, why = "windows", ""
		}
		if why != "" {
			return false, why
		}
		family, reverse := negated(c.expand(*o.Family))
		if isFamily(family, name, c.s.pathSep) == reverse {
			return false, ""
		}
	}
	if o.Name != nil {
		name, why := fact("os.name")
		if why != "" {
			return false, why
		}
		test, reverse := negated(c.expand(*o.Name))
		if (name == test) == reverse {
			return false, ""
		}
	}
	if o.Arch != nil {
		arch, why := fact("os.arch")
		if why != "" {
			return false, why
		}
		test, reverse := negated(c.expand(*o.Arch))
		if (arch == test) == reverse {
			return false, ""
		}
	}
	if o.Version != nil {
		version, why := fact("os.version")
		if why != "" {
			return false, why
		}
		test := c.expand(*o.Version)
		var match bool
		reverse := false
		if expr, ok := strings.CutPrefix(test, "regex:"); ok {
			re, err := regexp.Compile(`^(?:` + expr + `)$`)
			if err != nil {
				return false, "its <os> version is a regular expression jvmup cannot read"
			}
			match = re.MatchString(version)
		} else {
			test, reverse = strings.CutPrefix(test, "!")
			match = strings.EqualFold(version, test)
		}
		if match == reverse {
			return false, ""
		}
	}
	return true, ""
}

// isFamily is Maven's Os.isFamily (org.apache.maven.utils.Os in 3.10.3).
func isFamily(family, name, pathSep string) bool {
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
			(!isFamily("mac", name, pathSep) || strings.HasSuffix(name, "x"))
	case "z/os":
		return strings.Contains(name, "z/os") || strings.Contains(name, "os/390")
	}
	return strings.Contains(name, family)
}

// property is PropertyProfileActivator: the user properties, then the
// system properties; a name alone needs a non-empty value, !name an empty
// or missing one; a value must equal it, !value must not.
func (c activationContext) property(name, value string) bool {
	name, reverseName := strings.CutPrefix(name, "!")
	if name == "" {
		return false
	}
	actual, ok := c.userProperties()[name]
	if !ok {
		actual, ok = c.s.system[name]
	}
	if value != "" {
		value, reverse := strings.CutPrefix(value, "!")
		return (ok && value == actual) != reverse
	}
	return (actual != "") != reverseName
}

// file is FileProfileActivator: <exists> (which wins) or <missing>, with
// ${basedir} and ${project.basedir} the project's directory and the
// POM's, the user and the system properties expanded, and a relative path
// taken from the project's directory.
func (c activationContext) file(exists, missing string) bool {
	path, wantMissing := strings.TrimSpace(exists), false
	if path == "" {
		path, wantMissing = strings.TrimSpace(missing), true
	}
	if path == "" {
		return false
	}
	values := layer(c.s.system, c.userProperties(), c.project)
	if c.dir != "" {
		values["basedir"], values["project.basedir"] = c.dir, c.dir
	} else if strings.Contains(path, "${basedir}") {
		return false
	}
	path = values.expandAll(path)
	if !filepath.IsAbs(path) {
		if c.dir == "" {
			return false
		}
		path = filepath.Join(c.dir, path)
	}
	_, err := os.Stat(path)
	return (err == nil) != wantMissing
}
