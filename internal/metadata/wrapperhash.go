package metadata

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

// uriHash is the name of the folder the JAR-based Maven wrapper unpacks
// the distribution at s to: java.net.URI's hashCode of s, in hex
// (PathAssembler.getHash of maven-wrapper 3.3.2; checked against Java 21's
// URI and a real run, which unpacked 3.9.11 from Maven Central to
// 86516310). "" when s is not a hierarchical URL.
func uriHash(s string) string {
	// The raw components, as java.net.URI keeps them (Go's url would
	// escape a character Java takes as written, such as é, and refuses
	// some hosts Java takes).
	scheme, rest, ok := strings.Cut(s, ":")
	if !ok || scheme == "" || !uriAlpha(rune(scheme[0])) || strings.IndexFunc(scheme, func(c rune) bool {
		return !uriAlphanum(c) && !strings.ContainsRune("+-.", c)
	}) >= 0 || !strings.HasPrefix(rest, "/") || strings.IndexFunc(s, func(c rune) bool {
		return c <= ' ' || c >= 0x7f && c <= 0x9f
	}) >= 0 {
		return "" // not a hierarchical URL java.net.URI takes
	}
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
		a := []rune(authority)
		server, regChars := uriServerChars(a), uriAllIn(a, uriRegName)
		if regChars < 0 {
			return "" // a malformed escape: java.net.URI refuses the URL
		}
		if userInfo, host, port, ok := uriParseServer(a); server && ok {
			if userInfo != nil {
				h = javaURIComponentHash(h, *userInfo)
			}
			h = javaHashIgnoringCase(h, host)
			h += 1949 * port
		} else if regChars == 1 {
			// A registry-based authority: hashed whole, as written.
			h = javaURIComponentHash(h, authority)
		} else {
			return ""
		}
	}
	return strconv.FormatUint(uint64(uint32(h)), 16)
}

// mvnwRepoURL is url as the script-only mvnw (maven-wrapper 3.3.2 and
// 3.3.4) rewrites it with MVNW_REPOURL (repo) before it hashes it:
// "$MVNW_REPOURL$_MVNW_REPO_PATTERN${distributionUrl#*"$_MVNW_REPO_PATTERN"}",
// the pattern /maven/mvnd/ for a maven-mvnd-* file, else /org/apache/maven/;
// url without the pattern is kept whole after it (checked with 3.3.2). url
// itself when repo is "". The platform name the script gives a
// maven-mvnd-*bin.* file first is not put in.
func mvnwRepoURL(url, repo string) string {
	if repo == "" {
		return url
	}
	pattern := "/org/apache/maven/"
	if strings.HasPrefix(url[strings.LastIndex(url, "/")+1:], "maven-mvnd-") {
		pattern = "/maven/mvnd/"
	}
	if _, after, ok := strings.Cut(url, pattern); ok {
		url = after
	}
	return repo + pattern + url
}

// The character classes of java.net.URI's parser (RFC 2396).
func uriAlpha(c rune) bool    { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func uriDigit(c rune) bool    { return c >= '0' && c <= '9' }
func uriAlphanum(c rune) bool { return uriAlpha(c) || uriDigit(c) }
func uriUnreserved(c rune) bool {
	return uriAlphanum(c) || strings.ContainsRune("-_.!~*'()", c)
}
func uriUserInfo(c rune) bool { return uriUnreserved(c) || strings.ContainsRune(";:&=+$,", c) }
func uriRegName(c rune) bool  { return uriUnreserved(c) || strings.ContainsRune("$,;:@&=+", c) }
func uriServer(c rune) bool   { return uriUserInfo(c) || strings.ContainsRune("-.:@[]", c) }

// uriEscape is the length of the escape java.net.URI's parser takes at
// a[p], in a class that allows escapes: 3 for %XX, 1 for a visible
// character that is not US-ASCII; 0 for none, -1 for a malformed %.
func uriEscape(a []rune, p int) int {
	c := a[p]
	if c == '%' {
		if p+2 < len(a) && strings.ContainsRune("0123456789abcdefABCDEF", a[p+1]) && strings.ContainsRune("0123456789abcdefABCDEF", a[p+2]) {
			return 3
		}
		return -1
	}
	if c > 128 && !unicode.In(c, unicode.Zs, unicode.Zl, unicode.Zp) && !(c >= 0x7f && c <= 0x9f) {
		return 1
	}
	return 0
}

// uriAllIn is 1 when every character of a is in class, escapes allowed,
// 0 when one is not, -1 at a malformed escape.
func uriAllIn(a []rune, class func(rune) bool) int {
	for p := 0; p < len(a); {
		if class(a[p]) {
			p++
			continue
		}
		switch k := uriEscape(a, p); {
		case k < 0:
			return -1
		case k == 0:
			return 0
		default:
			p += k
		}
	}
	return 1
}

// uriServerChars reports whether a holds only the characters of a
// server-based authority. As in java.net.URI, an authority that does not
// start with ] takes % as a character of its own.
func uriServerChars(a []rune) bool {
	class := uriServer
	if len(a) > 0 && a[0] != ']' {
		class = func(c rune) bool { return uriServer(c) || c == '%' }
	}
	return uriAllIn(a, class) == 1
}

// uriParseServer parses a as java.net.URI's parseServer does:
// [userinfo@]host[:port]. ok is false when it is not a server-based
// authority, which java.net.URI then takes as a registry-based one.
func uriParseServer(a []rune) (userInfo *string, host string, port int32, ok bool) {
	p, n := 0, len(a)
	port = -1
	if q := slices.Index(a, '@'); q >= 0 {
		if uriAllIn(a[:q], uriUserInfo) != 1 {
			return nil, "", -1, false
		}
		u := string(a[:q])
		userInfo, p = &u, q+1
	}
	if p < n && a[p] == '[' {
		q := slices.Index(a[p:], ']')
		if q <= 1 {
			return nil, "", -1, false
		}
		host, p = string(a[p:p+q+1]), p+q+1
	} else {
		q := uriIPv4(a, p)
		if q <= p {
			if q, ok = uriHostname(a, p); !ok {
				return nil, "", -1, false
			}
		}
		host, p = string(a[p:q]), q
	}
	if p < n && a[p] == ':' {
		p++
		if p < n {
			v, err := strconv.ParseInt(string(a[p:]), 10, 32)
			if err != nil || !uriAllDigits(a[p:]) {
				return nil, "", -1, false
			}
			port, p = int32(v), n
		}
	}
	return userInfo, host, port, p == n
}

func uriAllDigits(a []rune) bool {
	for _, c := range a {
		if !uriDigit(c) {
			return false
		}
	}
	return true
}

// uriIPv4 is the end of the IPv4 address at a[p], as java.net.URI's
// parseIPv4Address reads it, or -1 when there is none.
func uriIPv4(a []rune, p int) int {
	m := p
	for m < len(a) && (uriDigit(a[m]) || a[m] == '.') {
		m++
	}
	if m <= p {
		return -1
	}
	octet := func(i int) int {
		j := i
		for j < m && uriDigit(a[j]) {
			j++
		}
		if j == i {
			return i
		}
		z := i
		for z < j && a[z] == '0' {
			z++
		}
		if j-z > 3 {
			return i
		}
		if v, _ := strconv.Atoi(string(a[i:j])); v > 255 {
			return i
		}
		return j
	}
	q := p
	for i := 0; i < 4; i++ {
		if i > 0 {
			if q >= m || a[q] != '.' {
				return -1
			}
			q++
		}
		r := octet(q)
		if r <= q {
			return -1
		}
		q = r
	}
	if q < m || q < len(a) && a[q] != ':' {
		return -1
	}
	return q
}

// uriHostname is the end of the host name at a[p], as java.net.URI's
// parseHostname reads it: labels of letters, digits and inner hyphens
// joined by dots, the last one starting with a letter when there are
// several, up to the end or a colon. ok is false when it is none.
func uriHostname(a []rune, start int) (int, bool) {
	p, n, l := start, len(a), -1
	for {
		q := p
		for q < n && uriAlphanum(a[q]) {
			q++
		}
		if q <= p {
			break
		}
		l, p = p, q
		for q < n && (uriAlphanum(a[q]) || a[q] == '-') {
			q++
		}
		if q > p {
			if a[q-1] == '-' {
				return 0, false
			}
			p = q
		}
		if p >= n || a[p] != '.' {
			break
		}
		p++
		if p >= n {
			break
		}
	}
	if p < n && a[p] != ':' || l < 0 || l > start && !uriAlpha(a[l]) {
		return 0, false
	}
	return p, true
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
