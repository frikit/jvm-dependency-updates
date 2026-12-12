package extract

import (
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/javaprops"
)

// Property returns the last value of key in a Java .properties document, the
// 1-based line its key starts on, and whether the key occurs, with trailing
// white space removed: for versions, URLs and paths, where a stray space is
// a typo. Credentials use PropertyExact.
func Property(data []byte, key string) (value string, line int, found bool) {
	value, line, found = PropertyExact(data, key)
	return strings.TrimRight(value, " \t\f"), line, found
}

// PropertyExact is Property with the value exactly as java.util.Properties
// reads it, trailing white space included: a password may end in a space.
// A key alone on its line is present with an empty value.
func PropertyExact(data []byte, key string) (value string, line int, found bool) {
	for _, e := range javaprops.Parse(string(data)) {
		if e.Key == key {
			value, line, found = e.Value, e.Line, true
		}
	}
	return value, line, found
}
