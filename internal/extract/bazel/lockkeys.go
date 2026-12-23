package bazel

import (
	"regexp"
	"strconv"
	"strings"
)

// This file reads the keys of a lock file's maps as Bazel's Gson adapters
// do (GsonTypeAdapterUtil, LabelParser, LabelValidator, RepositoryName,
// ModuleKey, Version and ModuleExtensionEvalFactors, read at 7.2.1, 7.3.1,
// 7.4.1, 7.5.0, 7.6.0, 7.7.3, 8.0.0, 8.1.0, 8.2.0, 8.4.0, 8.7.0, 8.9.0, 9.0.0
// and 9.3.3; checked with Bazel 7.2.1, 7.7.3, 8.0.0, 8.4.2, 8.7.0, 8.9.0,
// 9.1.0 and 9.3.3; #171). Each returns the key as Bazel compares it, for
// the duplicate keys Gson's map adapter refuses, and why Bazel fails at
// it: crash names the exception Bazel does not catch, broken the problem
// at which it stops with "Failed to read and parse".

// repoNames are the repository names Label.parseCanonical takes:
// RepositoryName.VALID_REPO_NAME, with . and .. refused.
type repoNames int

const (
	// repoNamesTilde: 7.2, ~ but not first.
	repoNamesTilde repoNames = iota
	// repoNamesTildePlus: 7.3 to 7.7, + too.
	repoNamesTildePlus
	// repoNamesPlus: 8.0 and later, + but no ~.
	repoNamesPlus
)

var validRepoName = map[repoNames]*regexp.Regexp{
	repoNamesTilde:     regexp.MustCompile(`^(|[\w\-.][\w\-.~]*)$`),
	repoNamesTildePlus: regexp.MustCompile(`^(|[\w\-.+][\w\-.~+]*)$`),
	repoNamesPlus:      regexp.MustCompile(`^[\w\-.+]*$`),
}

// canonicalLabel reads s as Label.parseCanonical does (LabelParser.Parts):
// ok is false when it throws LabelSyntaxException. key is the label as
// Bazel compares it: the repository, package and target name.
func canonicalLabel(s string, names repoNames) (key string, ok bool) {
	var repo string
	hasRepo := false
	start := 0
	slashes := strings.Index(s, "//")
	absolute := false
	if strings.HasPrefix(s, "@") {
		hasRepo = true
		from := 1
		if strings.HasPrefix(s, "@@") {
			from = 2
		}
		if slashes < 0 {
			// "@foo" is "@foo//:foo".
			repo = s[from:]
			if !repoNameOK(repo, names) || targetNameProblem(repo) {
				return "", false
			}
			return repo + "//:" + repo, true
		}
		repo = s[from:slashes]
		start, absolute = slashes+2, true
	} else {
		absolute = slashes == 0
		if absolute {
			start = 2
		}
	}
	colon := strings.IndexByte(s[start:], ':')
	if colon >= 0 {
		colon += start
	}
	rawPkg := s[start:]
	if colon >= 0 {
		rawPkg = s[start:colon]
	}
	tripleDots := strings.HasSuffix(rawPkg, "/...") || rawPkg == "..."
	var pkg, target string
	switch {
	case colon < 0 && tripleDots:
		return "", false
	case colon < 0 && !absolute:
		// "foo/bar" is ":foo/bar", which parseCanonical refuses.
		return "", false
	default:
		pkg = strings.TrimSuffix(rawPkg, "/...")
		if pkg == "..." {
			pkg = ""
		}
		if colon >= 0 {
			target = s[colon+1:]
		} else {
			target = pkg[strings.LastIndexByte(pkg, '/')+1:]
		}
	}
	if hasRepo && !repoNameOK(repo, names) || packageNameProblem(pkg) || targetNameProblem(target) || tripleDots || !absolute {
		return "", false
	}
	// A target ending in /. is the one without it.
	target = strings.TrimSuffix(target, "/.")
	return repo + "//" + pkg + ":" + target, true
}

func repoNameOK(repo string, names repoNames) bool {
	return repo != "." && repo != ".." && validRepoName[names].MatchString(repo)
}

// packageNameProblem says whether LabelValidator.validatePackageName
// refuses pkg.
func packageNameProblem(pkg string) bool {
	if pkg == "" {
		return false
	}
	if pkg[0] == '/' || pkg[len(pkg)-1] == '/' {
		return true
	}
	for _, c := range []byte(pkg) {
		ok := c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			strings.IndexByte(" !\"#$%&'()*+,-./;<=>?@[]^_`{|}~", c) >= 0
		if !ok {
			return true
		}
	}
	for _, seg := range strings.Split(pkg, "/") {
		if strings.Trim(seg, ".") == "" {
			// An empty segment (//) or one of dots only.
			return true
		}
	}
	return false
}

// targetNameProblem says whether LabelValidator.validateTargetName
// refuses target. Characters beyond ASCII pass: 9.0 and later take any,
// and older releases letters and digits (Character.isLetterOrDigit) and
// U+0080 to U+00FF, which jvmup does not tell apart.
func targetNameProblem(target string) bool {
	switch {
	case target == "":
		return true
	case target[0] == '/':
		return true
	case target == ".":
		return false
	case target == ".." || strings.HasPrefix(target, "../") || strings.HasPrefix(target, "./"):
		return true
	}
	for i := 0; i < len(target); i++ {
		c := target[i]
		switch {
		case c >= 0x80, c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.':
		case strings.IndexByte(" \"#$&'()*+,;<=>?[]{|}~!%-@^_`", c) >= 0:
		case c == '/':
			rest := target[i:]
			if strings.HasPrefix(rest, "/../") || strings.HasPrefix(rest, "/./") || strings.HasPrefix(rest, "//") {
				return true
			}
		default:
			// Control characters, :, \ and DEL.
			return true
		}
	}
	return strings.HasSuffix(target, "/..") || strings.HasSuffix(target, "/")
}

// versionSyntax is Version's PATTERN.
var versionSyntax = regexp.MustCompile(`^[a-zA-Z0-9.]+(?:-([a-zA-Z0-9.-]+))?(?:\+[a-zA-Z0-9.-]+)?$`)

// parseVersion reads v as Version.parse does: crash is set at a version
// it refuses (ParseException), broken at a number segment beyond Java's
// int, at which Integer.parseInt fails when longSegments is false (Bazel
// before 7.6, and 8.0 and 8.1); later releases read up to an unsigned
// long, and refuse a larger one. key is the version as Bazel compares it:
// as written when keepBuild (7.2), else without its build metadata.
func parseVersion(v string, longSegments, keepBuild bool) (key string, crash, broken bool) {
	if v == "" {
		return "", false, false
	}
	m := versionSyntax.FindStringSubmatchIndex(v)
	if m == nil {
		return "", true, false
	}
	release, pre := v, ""
	if m[2] >= 0 {
		release, pre = v[:m[2]-1], v[m[2]:m[3]]
	} else if plus := strings.IndexByte(v, '+'); plus >= 0 {
		release = v[:plus]
	}
	segments := strings.Split(release, ".")
	if pre != "" {
		segments = append(segments, strings.Split(pre, ".")...)
	}
	for _, s := range segments {
		if s == "" {
			return "", true, false
		}
		if strings.Trim(s, "0123456789") != "" {
			continue
		}
		if !longSegments {
			if _, err := strconv.ParseInt(s, 10, 32); err != nil {
				return "", false, true
			}
		} else if _, err := strconv.ParseUint(s, 10, 64); err != nil {
			return "", true, false
		}
	}
	if keepBuild {
		return v, false, false
	}
	if pre != "" {
		return release + "-" + pre, false, false
	}
	return release, false, false
}

// moduleKey reads s as ModuleKey.fromString does: <root>, or name@version
// (the text up to the next @ is the version; _ is none). Without an @ it
// fails with IndexOutOfBoundsException (crash "IndexOutOfBoundsException"),
// at a version Version.parse refuses with JsonParseException.
func moduleKey(s string, longSegments, keepBuild bool) (key, crash string, broken bool) {
	if s == "<root>" {
		return s, "", false
	}
	parts := strings.Split(s, "@")
	if len(parts) < 2 {
		return "", "IndexOutOfBoundsException", false
	}
	v := parts[1]
	if v == "_" {
		v = ""
	}
	k, c, b := parseVersion(v, longSegments, keepBuild)
	switch {
	case c:
		return "", "JsonParseException: Unable to parse ModuleKey", false
	case b:
		return "", "", true
	}
	return parts[0] + "@" + k, "", false
}

// extensionID reads s as MODULE_EXTENSION_ID_TYPE_ADAPTER does:
// label%name[%isolation key], where the isolation key is
// module key<sep>usage (sep ~ in 7.x, + from 8.0). It reads the isolation
// key first, then the label (Label.parseCanonical); a missing part fails
// with IndexOutOfBoundsException.
func extensionID(s string, sh lockShape) (key, crash string, broken bool) {
	parts := strings.Split(s, "%")
	if len(parts) < 2 {
		return "", "IndexOutOfBoundsException", false
	}
	iso := ""
	if len(parts) > 2 {
		mod, usage, ok := strings.Cut(parts[2], sh.isolationSep)
		if !ok {
			return "", "IndexOutOfBoundsException", false
		}
		// The usage is the text up to the next separator.
		usage, _, _ = strings.Cut(usage, sh.isolationSep)
		k, c, b := moduleKey(mod, sh.longSegments, sh.keepBuild)
		switch {
		case c == "IndexOutOfBoundsException":
			return "", c, false
		case c != "":
			return "", "JsonParseException: Unable to parse ModuleExtensionID isolation key", false
		case b:
			return "", "", true
		}
		iso = "%" + k + sh.isolationSep + usage
	}
	label, ok := canonicalLabel(parts[0], sh.repoNames)
	if !ok {
		return "", "JsonParseException: Unable to parse ModuleExtensionID bzl file label", false
	}
	return label + "%" + parts[1] + iso, "", false
}

// evalFactors is the key ModuleExtensionEvalFactors.parse makes of s:
// general, or the os: and arch: parts of a comma-separated list (any
// other text counts as general).
func evalFactors(s string) string {
	if s == "general" {
		return ""
	}
	os, arch := "", ""
	for _, part := range strings.Split(s, ",") {
		if v, ok := strings.CutPrefix(part, "os:"); ok {
			os = v
		} else if v, ok := strings.CutPrefix(part, "arch:"); ok {
			arch = v
		}
	}
	if os == "" && arch == "" {
		return ""
	}
	return os + "," + arch
}
