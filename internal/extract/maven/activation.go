package maven

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/metadata"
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
	// undecidedPackaging is the project's packaging when the Maven
	// version is not known and -D sets no packaging: each Maven version
	// adds it to user in its own way (packagingProperty).
	undecidedPackaging string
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
		check(c.property(c.expand(a.Property.Name), c.expand(a.Property.Value)))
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
		in, _ := metadata.MavenJDKInRange(v, jdk)
		return in, ""
	}
	return strings.HasPrefix(v, jdk), ""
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
		if metadata.MavenOSFamily(family, name, c.s.pathSep) == reverse {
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

// property is PropertyProfileActivator: the user properties, then the
// system properties; a name alone needs a non-empty value, !name an empty
// or missing one; a value must equal it, !value must not. why is not empty
// when the answer depends on how the Maven version, which jvmup does not
// know, adds the packaging (undecidedPackaging): every way it models must
// agree.
func (c activationContext) property(name, value string) (on bool, why string) {
	on = c.propertyIn(c.userProperties(), name, value)
	if c.undecidedPackaging == "" || c.external || strings.TrimPrefix(name, "!") != "packaging" {
		return on, ""
	}
	for _, use := range []packagingUse{packagingOverSettings, packagingUnderSettings} {
		if c.propertyIn(packagingUser(c.userProperties(), c.undecidedPackaging, use, false), name, value) != on {
			return false, "its <property> activation on packaging depends on the Maven version (3.9 and later set it, 3.8 does not; an active settings.xml profile's packaging wins with Maven 4, not 3.9 or 3.10), which jvmup could not learn"
		}
	}
	return on, ""
}

// propertyIn is property with the user properties user.
func (c activationContext) propertyIn(user properties, name, value string) bool {
	name, reverseName := strings.CutPrefix(name, "!")
	if name == "" {
		return false
	}
	actual, ok := user[name]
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
