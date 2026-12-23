package metadata

import (
	"archive/zip"
	"bufio"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// mavenClassPath is the class path of the plexus.core realm of a Maven
// installation, which loads Wagon and the classes Wagon's options name
// (AbstractHttpClientWagon's class loader in Wagon 3.5.3): the entries
// its bin/m2.conf loads, such as lib/*.jar, lib/ext/*.jar and, in Maven 4,
// ~/.m2/ext/*.jar. A nil *mavenClassPath is one jvmup does not know.
type mavenClassPath struct {
	entries []string // jar files and folders
	once    sync.Once
	// classes are the .class entries of the jars and folders, with the
	// first jar or folder that has each.
	classes map[string]string
	// javaHome is the JDK Maven runs on, "" when not known; jdk lists its
	// classes (jdkClasses), jdkKnown whether it could.
	javaHome string
	jdkOnce  sync.Once
	jdk      map[string]bool
	jdkKnown bool
}

// newMavenClassPath reads bin/m2.conf of the Maven installation home: the
// load and optionally lines of its [plexus.core] realm, with ${maven.home},
// ${user.home} (userHome, the user.home of Maven's JVM) and the values of
// its set lines (or the system property of that name in props, the
// system properties of Maven's JVM, which wins over a default); javaHome
// is the JDK Maven runs on ("" when not known). nil when home is "" or
// has no bin/m2.conf.
func newMavenClassPath(home, userHome, javaHome string, props map[string]string) *mavenClassPath {
	if home == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(home, "bin", "m2.conf"))
	if err != nil {
		return nil
	}
	defer f.Close()
	vars := map[string]string{"maven.home": home, "user.home": userHome}
	// expand replaces each ${name} once, not again inside the value put
	// in (plexus-classworlds' ConfigurationParser.filter), so a value
	// that names itself cannot loop.
	expand := func(s string) string {
		var b strings.Builder
		for {
			i := strings.Index(s, "${")
			if i < 0 {
				return b.String() + s
			}
			j := strings.Index(s[i:], "}")
			if j < 0 {
				return b.String() + s
			}
			b.WriteString(s[:i])
			b.WriteString(vars[s[i+2:i+j]])
			s = s[i+j+1:]
		}
	}
	cp := &mavenClassPath{javaHome: javaHome}
	realm := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			realm = line[1 : len(line)-1]
		case strings.HasPrefix(line, "set "):
			// set NAME default VALUE, or set NAME using FILE
			fields := strings.Fields(line)
			if len(fields) >= 4 && fields[2] == "default" {
				name := fields[1]
				if v, ok := props[name]; ok {
					vars[name] = v
				} else {
					vars[name] = expand(strings.Join(fields[3:], " "))
				}
			}
		case realm == "plexus.core" && (strings.HasPrefix(line, "load ") || strings.HasPrefix(line, "optionally ")):
			_, p, _ := strings.Cut(line, " ")
			p = filepath.FromSlash(expand(strings.TrimSpace(p)))
			if strings.Contains(p, "*") {
				matches, _ := filepath.Glob(p)
				cp.entries = append(cp.entries, matches...)
			} else {
				cp.entries = append(cp.entries, p)
			}
		}
	}
	return cp
}

// has reports whether the class of that binary name is on the class path;
// known is false when the class path is not known.
func (cp *mavenClassPath) has(name string) (found, known bool) {
	if cp == nil {
		return false, false
	}
	return cp.where(classEntry(name)) != "", true
}

// classEntry is the entry of a class file of that binary name.
func classEntry(name string) string { return strings.ReplaceAll(name, ".", "/") + ".class" }

// where is the jar or folder of the class path the entry is first found in,
// "" when none has it.
func (cp *mavenClassPath) where(entry string) string {
	cp.once.Do(func() {
		cp.classes = map[string]string{}
		add := func(name, from string) {
			if _, ok := cp.classes[name]; !ok {
				cp.classes[name] = from
			}
		}
		for _, e := range cp.entries {
			st, err := os.Stat(e)
			switch {
			case err != nil:
			case st.IsDir():
				_ = filepath.WalkDir(e, func(p string, d os.DirEntry, err error) error {
					if err == nil && !d.IsDir() && strings.HasSuffix(p, ".class") {
						if rel, err := filepath.Rel(e, p); err == nil {
							add(filepath.ToSlash(rel), e)
						}
					}
					return nil
				})
			default:
				z, err := zip.OpenReader(e)
				if err != nil {
					continue
				}
				for _, zf := range z.File {
					if strings.HasSuffix(zf.Name, ".class") {
						add(zf.Name, e)
					}
				}
				z.Close()
			}
		}
	})
	return cp.classes[entry]
}

// read returns the class file of the entry, as the class path loads it.
func (cp *mavenClassPath) read(entry string) ([]byte, bool) {
	from := cp.where(entry)
	if from == "" {
		return nil, false
	}
	if st, err := os.Stat(from); err == nil && st.IsDir() {
		data, err := os.ReadFile(filepath.Join(from, filepath.FromSlash(entry)))
		return data, err == nil
	}
	z, err := zip.OpenReader(from)
	if err != nil {
		return nil, false
	}
	defer z.Close()
	f, err := z.Open(entry)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 16<<20))
	return data, err == nil
}

// defines reports whether the class file of that entry on the class path
// is one the JVM defines: not when it is not a class file (no magic
// number, or cut short), which fails with a ClassFormatError (observed
// with Maven 3.9.16 and 3.10.3: such a file as the retry handler or among
// nonRetryableClasses makes Maven read with the native transport) (#153).
// A file jvmup cannot open, or a constant pool entry it does not know, is
// taken as one the JVM defines.
func (cp *mavenClassPath) defines(name string) bool {
	data, found := cp.read(classEntry(name))
	if !found {
		return true
	}
	_, err := readJavaClass(data)
	return err != errClassFile
}

// inJDK reports whether the class of that binary name is one of the JDK
// Maven runs on; known is false when that JDK's classes are not known.
func (cp *mavenClassPath) inJDK(name string) (found, known bool) {
	if cp == nil {
		return false, false
	}
	cp.jdkOnce.Do(func() { cp.jdk, cp.jdkKnown = jdkClasses(cp.javaHome) })
	return cp.jdk[strings.ReplaceAll(name, ".", "/")], cp.jdkKnown
}

// creates reports whether Wagon can create the class of that binary name
// as the interface iface (a binary name): loadClass, getConstructor() and
// newInstance, then Class.cast (AbstractHttpClientWagon in Wagon 3.5.3).
// The class must be on the class path, public, neither abstract nor an
// interface, with a public constructor without arguments, and implement
// iface through its superclasses and interfaces. known is false when a
// class it extends or implements is neither on the class path nor the
// JDK's, or cannot be read. Observed with Maven 3.10.3: a class of
// Maven's jars that is not a handler (ClassCastException), an abstract one
// without such a constructor (NoSuchMethodException), and a strategy as
// the handler, make it read with the native transport.
func (cp *mavenClassPath) creates(name, iface string) (ok, known bool) {
	if cp == nil {
		return false, false
	}
	data, found := cp.read(classEntry(name))
	if !found {
		return false, true
	}
	c, err := readJavaClass(data)
	if err != nil {
		// A file that is not a class file does not load (#153).
		return false, err == errClassFile
	}
	if !c.public || c.abstract || c.iface || !c.publicNoArgs {
		return false, true
	}
	return cp.implements(c, strings.ReplaceAll(iface, ".", "/"), map[string]bool{})
}

// implements reports whether c extends or implements target (a binary
// name with slashes).
func (cp *mavenClassPath) implements(c javaClassFile, target string, seen map[string]bool) (ok, known bool) {
	known = true
	for _, t := range append([]string{c.super}, c.interfaces...) {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		if t == target {
			return true, true
		}
		data, found := cp.read(t + ".class")
		if !found {
			// A class of the JDK implements none of HttpClient's
			// interfaces; one that is nowhere is not known.
			if !jdkPackage(strings.ReplaceAll(t, "/", ".")) {
				known = false
			}
			continue
		}
		super, err := readJavaClass(data)
		if err == errClassFile {
			// The class does not load when what it extends does not.
			return false, true
		}
		if err != nil {
			known = false
			continue
		}
		if ok, k := cp.implements(super, target, seen); ok {
			return true, true
		} else if !k {
			known = false
		}
	}
	return false, known
}

// javaBinaryName reports whether name may be a binary class name a class
// loader finds: not empty, without white space (Wagon does not trim the
// names it loads), slashes, array brackets or empty parts (a name with a
// slash fails to load: observed with Maven 3.9.16). Whether the class is
// there is the class path's to say (mavenClassPath.has).
func javaBinaryName(name string) bool {
	if name == "" || strings.ContainsFunc(name, unicode.IsSpace) || strings.ContainsAny(name, "/[;") {
		return false
	}
	return !slices.Contains(strings.Split(name, "."), "")
}

// jdkPackage reports whether name is in a package of the JDK, whose
// classes Maven's realm loads (observed with Maven 3.9.16:
// java.io.IOException, java.net.http.HttpTimeoutException and
// java.sql.SQLException load): what jvmup assumes when it cannot list the
// JDK's classes (mavenClassPath.inJDK).
func jdkPackage(name string) bool {
	for _, p := range []string{"java.", "javax.", "jdk.", "sun.", "com.sun.", "org.w3c.", "org.xml.", "org.ietf."} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
