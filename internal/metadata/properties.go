package metadata

import "github.com/frikit/jvm-dependency-updates/internal/javaprops"

// parseProperties reads the java.util.Properties text format, which coursier
// credentials files and gradle.properties use. Values keep their trailing
// white space, as in Java. A key that occurs twice keeps its last value.
func parseProperties(text string) map[string]string { return javaprops.Map(text) }
