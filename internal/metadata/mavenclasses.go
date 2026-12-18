package metadata

import (
	"archive/zip"
	"bufio"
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
	classes map[string]bool // the .class entries of the jars and folders
}

// newMavenClassPath reads bin/m2.conf of the Maven installation home: the
// load and optionally lines of its [plexus.core] realm, with ${maven.home},
// ${user.home} (userHome, the user.home of Maven's JVM) and the values of
// its set lines (or the system property of that name in props, the
// system properties of Maven's JVM, which wins over a default). nil when
// home is "" or has no bin/m2.conf.
func newMavenClassPath(home, userHome string, props map[string]string) *mavenClassPath {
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
	cp := &mavenClassPath{}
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
	cp.once.Do(func() {
		cp.classes = map[string]bool{}
		for _, e := range cp.entries {
			st, err := os.Stat(e)
			switch {
			case err != nil:
			case st.IsDir():
				_ = filepath.WalkDir(e, func(p string, d os.DirEntry, err error) error {
					if err == nil && !d.IsDir() && strings.HasSuffix(p, ".class") {
						if rel, err := filepath.Rel(e, p); err == nil {
							cp.classes[filepath.ToSlash(rel)] = true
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
						cp.classes[zf.Name] = true
					}
				}
				z.Close()
			}
		}
	})
	return cp.classes[strings.ReplaceAll(name, ".", "/")+".class"], true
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
// classes Maven's realm loads but jvmup cannot list (observed with Maven
// 3.9.16: java.io.IOException, java.net.http.HttpTimeoutException and
// java.sql.SQLException load).
func jdkPackage(name string) bool {
	for _, p := range []string{"java.", "javax.", "jdk.", "sun.", "com.sun.", "org.w3c.", "org.xml.", "org.ietf."} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
