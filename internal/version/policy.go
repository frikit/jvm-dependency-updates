package version

import (
	"regexp"
	"strings"
)

var words = regexp.MustCompile(`[a-z]+[0-9]*`)

var buildStamp = regexp.MustCompile(`^[a-z][0-9]{4,}$`)

var numericPrefix = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)*`)

func preReleaseWord(s string, afterNumber bool) bool {
	word := strings.TrimRight(s, "0123456789")
	switch word {
	case "alpha", "beta", "milestone", "rc", "cr", "snapshot", "snap", "preview", "pre", "eap", "canary", "dev", "ea", "nightly", "incubating":
		return true
	case "a", "b":
		return afterNumber && len(word) < len(s)
	case "m":
		return len(word) < len(s)
	}
	return false
}

// gitDescribe matches unstable builds named by git describe, such as
// 0.12.17-2-7c55e0 or 1.0.0-3-g1a2b3c4.
var gitDescribe = regexp.MustCompile(`-[0-9]+-g?[0-9a-f]{6,40}$`)

// IsPreRelease recognizes qualifier tokens, including compact forms like 1b2.
func IsPreRelease(v string) bool {
	v, _, _ = strings.Cut(strings.ToLower(v), "+")
	if gitDescribe.MatchString(v) {
		return true
	}
	firstNumber := strings.IndexAny(v, "0123456789")
	for _, loc := range words.FindAllStringIndex(v, -1) {
		if preReleaseWord(v[loc[0]:loc[1]], firstNumber >= 0 && firstNumber < loc[0]) {
			return true
		}
	}
	return false
}

// Flavour returns the last distribution qualifier, ignoring release markers,
// numeric build suffixes and build metadata.
func Flavour(v string) string {
	v, _, _ = strings.Cut(strings.ToLower(v), "+")
	v = gitDescribe.ReplaceAllString(v, "")
	firstNumber := strings.IndexAny(v, "0123456789")
	if firstNumber < 0 {
		return ""
	}
	v = v[firstNumber:]
	flavour := ""
	for _, s := range words.FindAllString(v, -1) {
		if preReleaseWord(s, true) {
			continue
		}
		switch strings.TrimRight(s, "0123456789") {
		case "ga", "final", "release", "sp", "build":
			continue
		}
		// Build stamps such as Jetty's v20231009 or r1234 are not flavours.
		if buildStamp.MatchString(s) {
			continue
		}
		flavour = s
	}
	return flavour
}

// Classify uses the first three dotted numeric components, padding with zero.
func Classify(current, candidate string) string {
	a, b := numericPrefix.FindString(trimV(current)), numericPrefix.FindString(trimV(candidate))
	if a == "" || b == "" {
		return "other"
	}
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i, kind := range []string{"major", "minor", "patch"} {
		var x, y string
		if i < len(left) {
			x = strings.TrimLeft(left[i], "0")
		}
		if i < len(right) {
			y = strings.TrimLeft(right[i], "0")
		}
		if x != y {
			return kind
		}
	}
	// Same major.minor.patch: a pre-release to its release, a fourth
	// component, or a qualifier change. Treat it as the smallest step.
	return "patch"
}

// IsDynamic reports whether v is a range or a floating Maven/Gradle selector.
func IsDynamic(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "+", "latest", "release", "latest.release", "latest.integration":
		return true
	}
	return strings.HasSuffix(v, "+") || strings.HasPrefix(v, "[") || strings.HasPrefix(v, "(")
}

func trimV(v string) string {
	if len(v) > 1 && (v[0] == 'v' || v[0] == 'V') && v[1] >= '0' && v[1] <= '9' {
		return v[1:]
	}
	return v
}

// IsReleaseOf reports whether candidate is the plain release that the
// pre-release current leads up to: same numeric base and flavour, and not
// itself a pre-release (1.0-dev -> 1.0, 2.1.0-RC1 -> 2.1.0). A build after a
// release (0.12.17-2-7c55e0) does not lead up to it.
func IsReleaseOf(candidate, current string) bool {
	if IsPreRelease(candidate) || !IsPreRelease(current) {
		return false
	}
	base := numericPrefix.FindString(trimV(current))
	return base != "" && numericPrefix.FindString(trimV(candidate)) == base && Flavour(candidate) == Flavour(current) &&
		Order(trimV(candidate), trimV(current)) > 0
}

// Newer reports whether candidate comes after current in Order. The release
// of a pre-release does too when only one of them is written with a v
// (1.0-RC1 -> v1.0).
func Newer(candidate, current string) bool {
	return Order(candidate, current) > 0 || IsReleaseOf(candidate, current)
}

// dateStamp matches a leading date in place of a version number: 20040616,
// 20041228.180559 or 200307011623. Calendar versions such as 2023.0.1 have a
// short first component and do not match.
var dateStamp = regexp.MustCompile(`^(?:19|20)[0-9]{6,}(?:[^0-9]|$)`)

// IsDateStamp reports whether v is numbered by a date rather than a version,
// as old Maven Central uploads like commons-collections 20040616 are.
func IsDateStamp(v string) bool {
	return dateStamp.MatchString(trimV(v))
}
