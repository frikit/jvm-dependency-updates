package extract

import "strings"

// JVMOptions splits JAVA_TOOL_OPTIONS or JDK_JAVA_OPTIONS as the JVM does:
// at white space, with single or double quotes holding text together.
func JVMOptions(s string) []string {
	var out []string
	var cur strings.Builder
	in, quote := false, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote, in = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

// SystemProperties adds the -Dname=value options to props; a later option
// wins, as on a java command line. -Dname alone sets an empty value.
func SystemProperties(props map[string]string, opts []string) {
	for _, o := range opts {
		kv, ok := strings.CutPrefix(o, "-D")
		if !ok || kv == "" || kv[0] == '=' {
			continue
		}
		name, value, _ := strings.Cut(kv, "=")
		props[name] = value
	}
}

// LauncherProperties returns the Java system properties that the
// environment gives every JVM the java launcher starts before its command
// line: JAVA_TOOL_OPTIONS, then JDK_JAVA_OPTIONS, which wins. Options on
// the command line win over both, and _JAVA_OPTIONS over all of them
// (AddJavaOptions). Each value names the variable it came from in sources.
func LauncherProperties(lookupEnv func(string) (string, bool)) (props, sources map[string]string) {
	props, sources = map[string]string{}, map[string]string{}
	if lookupEnv == nil {
		return props, sources
	}
	for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
		v, _ := lookupEnv(name)
		these := map[string]string{}
		SystemProperties(these, JVMOptions(v))
		for k, value := range these {
			props[k], sources[k] = value, name
		}
	}
	return props, sources
}

// AddJavaOptions adds the -D options of _JAVA_OPTIONS to props: the JVM
// reads that variable after its command line, so they win over the
// command line's options, JAVA_TOOL_OPTIONS and JDK_JAVA_OPTIONS (checked
// with JDK 21 and 25). Callers add the command line's options they know
// first; what the program sets once it runs (System.setProperty) wins
// over it.
func AddJavaOptions(props map[string]string, lookupEnv func(string) (string, bool)) {
	if lookupEnv == nil {
		return
	}
	v, _ := lookupEnv("_JAVA_OPTIONS")
	SystemProperties(props, JVMOptions(v))
}
