package metadata

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf16"
)

// uriHash is the name of the folder the JAR-based Maven wrapper unpacks
// the distribution at s to: java.net.URI's hashCode of s, in hex
// (PathAssembler.getHash of maven-wrapper 3.3.2; checked against Java 21's
// URI and a real run, which unpacked 3.9.11 from Maven Central to
// 86516310). "" when s is not a URL with a path that Go reads.
func uriHash(s string) string {
	if u, err := url.Parse(s); err != nil || u.Opaque != "" || u.Scheme == "" {
		return ""
	}
	// The raw components, as java.net.URI keeps them (Go's url would
	// escape a character Java takes as written, such as é).
	scheme, rest, _ := strings.Cut(s, ":")
	rest, fragment, hasFragment := strings.Cut(rest, "#")
	rest, query, hasQuery := strings.Cut(rest, "?")
	authority, path := "", rest
	if a, ok := strings.CutPrefix(rest, "//"); ok {
		authority, path = a, ""
		if i := strings.Index(a, "/"); i >= 0 {
			authority, path = a[:i], a[i:]
		}
	}
	h := javaHashIgnoringCase(0, scheme)
	if hasFragment {
		h = javaURIComponentHash(h, fragment)
	}
	h = javaURIComponentHash(h, path)
	if hasQuery {
		h = javaURIComponentHash(h, query)
	}
	if authority != "" {
		host := authority
		if userInfo, after, ok := strings.Cut(authority, "@"); ok {
			h = javaURIComponentHash(h, userInfo)
			host = after
		}
		port := int32(-1)
		if i := strings.LastIndex(host, ":"); i >= 0 && !strings.HasSuffix(host, "]") {
			if host[i+1:] != "" {
				p, err := strconv.ParseInt(host[i+1:], 10, 32)
				if err != nil {
					return ""
				}
				port = int32(p)
			}
			host = host[:i]
		}
		h = javaHashIgnoringCase(h, host)
		h += 1949 * port
	}
	return strconv.FormatUint(uint64(uint32(h)), 16)
}

// javaURIComponentHash is java.net.URI's hash of one component s: Java's
// String.hashCode, with the two hex digits after each % in upper case.
func javaURIComponentHash(hash int32, s string) int32 {
	var h int32
	units := utf16.Encode([]rune(s))
	for i := 0; i < len(units); i++ {
		h = 31*h + int32(units[i])
		if units[i] == '%' {
			for j := i + 1; j < i+3 && j < len(units); j++ {
				c := units[j]
				if c >= 'a' && c <= 'z' {
					c -= 'a' - 'A'
				}
				h = 31*h + int32(c)
			}
			i += 2
		}
	}
	return hash*127 + h
}

// javaHashIgnoringCase is java.net.URI's hashIgnoringCase: s's ASCII
// letters in lower case, hashed on from hash.
func javaHashIgnoringCase(hash int32, s string) int32 {
	h := hash
	for _, c := range utf16.Encode([]rune(s)) {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h = 31*h + int32(c)
	}
	return h
}
