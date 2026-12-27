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

// googleAPI is a version of a Google API client library
// (google-api-services-*): the API's own version, the revision of its
// description and the version of the client, v3-rev20230822-2.0.0. The API
// may also be named beta, v1beta1, v3.5 or directory_v1.
var googleAPI = regexp.MustCompile(`^([a-z][a-z0-9_.]*)-rev([0-9]+)-([0-9].*)$`)

// commitHash is the end of a Jenkins plugin's version: v and the first
// twelve digits of the commit, with an underscore after each a and b
// (1429.v7a_1b_efb_a_f7c5), or of an incremental build, without the v
// (1.2-rc123.0a1b2c3d4e5f).
var commitHash = regexp.MustCompile(`(?:([0-9])\.v|(-rc[0-9]+)\.)[0-9a-f](?:_?[0-9a-f]){11,}_?$`)

// core is what the qualifiers of v are read from: v in lower case, of a
// Google API client library the version of the client alone, without the
// build metadata and a commit hash, whose digits may read as a word (b4, ea).
func core(v string) string {
	v, _, _ = strings.Cut(strings.ToLower(v), "+")
	if m := googleAPI.FindStringSubmatch(v); m != nil {
		v = m[3]
	}
	return commitHash.ReplaceAllString(v, "$1$2")
}

// IsPreRelease recognizes qualifier tokens, including compact forms like 1b2.
func IsPreRelease(v string) bool {
	v = core(v)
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
// numeric build and revision suffixes, build metadata and a commit hash.
func Flavour(v string) string {
	v = gitDescribe.ReplaceAllString(core(v), "")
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
		case "ga", "final", "release", "sp", "build", "rev":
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

// Classify uses the first three dotted numeric components, padding with
// zero; for two versions of a Google API client library, those of the client.
func Classify(current, candidate string) string {
	if a, b := googleAPI.FindStringSubmatch(strings.ToLower(current)), googleAPI.FindStringSubmatch(strings.ToLower(candidate)); a != nil && b != nil {
		current, candidate = a[3], b[3]
	}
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

// IsDynamic reports whether v is a range, in either bracket style, or a
// floating Maven, Gradle or Ivy selector: latest.<status> takes any status.
func IsDynamic(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "latest", "release":
		return true
	}
	return strings.HasSuffix(v, "+") || strings.HasPrefix(v, "latest.") || v != "" && strings.ContainsAny(v[:1], "[(]")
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
// (1.0-RC1 -> v1.0). A version of a Google API client library is newer only
// for the same API, as v2 and v3 are different ones, and when neither its
// revision nor its client is older.
func Newer(candidate, current string) bool {
	if a, b := googleAPI.FindStringSubmatch(strings.ToLower(candidate)), googleAPI.FindStringSubmatch(strings.ToLower(current)); a != nil && b != nil {
		revision, client := Order(a[2], b[2]), Order(a[3], b[3])
		return a[1] == b[1] && revision >= 0 && client >= 0 && revision+client > 0
	}
	if compare(parse(trimV(candidate), true), parse(trimV(current), true)) == 0 {
		return false // 1.0 is v1.0
	}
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
