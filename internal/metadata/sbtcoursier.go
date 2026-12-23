package metadata

import (
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// sbtCoursierVersion is the coursier inside sbt version v, as far as its
// credentials go, "" for an unknown version (the latest): 2.1.23 or older
// before sbt 1.13.2 (lm-coursier-shaded 2.1.13 and older), whose
// credentials compare the host alone; as 2.1.27 in sbt 1.13.2
// (lm-coursier-shaded 2.1.16); in sbt 2, 2.1.25-M25 and M26 before 2.0.10,
// 2.1.26 up to 2.1.0 and as 2.1.27 from 2.1.1 (from the bytecode of their
// DirectCredentials; observed with sbt 1.13.1, 1.13.2, 2.1.0 and 2.1.1
// against a logging repository) (#80).
func sbtCoursierVersion(v string) string {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return ""
	case !strings.HasPrefix(v, "2.") && version.Compare(v, "1.13.2") < 0:
		return "2.1.23"
	case !strings.HasPrefix(v, "2."):
		return "2.1.27"
	case version.Compare(v, "2.0.10") < 0:
		return "2.1.25-M26"
	case version.Compare(v, "2.1.1") < 0:
		return "2.1.26"
	}
	return "2.1.27"
}

// scalafmtCoursier is the coursier of sbt-scalafmt's scalafmt-dynamic
// before sbt-scalafmt 2.6 (coursier-interface 1.0.28) (#80).
const scalafmtCoursier = "2.1.24"

// toolCoursier is the coursier version the tool resolves with, as far as
// its credentials go, "" for the latest (2.1.27); ok is false for a tool
// that does not resolve with coursier. The arguments are coursierFor's,
// whose retry behaviour (coursierClass) matches the version returned:
// Mill 1.0.x runs 2.1.25-M13 to M18, 1.1.0 to 1.1.6 M23 and M24, 1.1.7 to
// 1.1.10 M26, 1.3.x 2.1.26; scala-cli 2.1.24 or older up to 1.10, M21 to
// M26 up to 1.17, 2.1.26 in 1.18 and 1.19; bleep 1.0.0-RC2 2.1.26;
// Pants and Bazel the coursier they run. Every coursier before 2.1.26
// holds an entry it picks at a 4xx back for one more request and sends it
// after a 408 or 429 too, and every one before 2.1.27 compares an entry's
// host, as written, with the URL's, defaults to HTTP too and reads no
// scheme or port in an inline entry (CacheUrl, DirectCredentials and
// CredentialsParser, the same from 2.0.16 to 2.1.24 and up to 2.1.26;
// observed with Mill 1.1.10 and 1.4.1, and sbt 1.13.1 and 1.13.2, against a
// logging repository) (#104).
func toolCoursier(tool, toolVersion, bazelRJE string, bazelCoursier bool, coursier string) (string, bool) {
	v := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(toolVersion), "-native"), "-jvm")
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	switch tool {
	case "mill":
		switch {
		case before("1.1.0"):
			return "2.1.25-M18", true
		case before("1.1.7"):
			return "2.1.25-M24", true
		case before("1.3.0"):
			return "2.1.25-M26", true
		case before("1.4.0"):
			return "2.1.26", true
		}
		return "", true
	case "sbt":
		switch {
		case before("1.10.5"):
			return "2.1.9", true
		case before("1.13.2"):
			return "2.1.23", true
		}
		return sbtCoursierVersion(v), true
	case "scala-cli":
		switch {
		case before("1.5.1"):
			return "2.1.10", true
		case before("1.11.0"):
			return "2.1.24", true
		case before("1.14.0"):
			return "2.1.25-M24", true
		case before("1.15.0"):
			return "2.1.25-M25", true
		case before("1.18.0"):
			return "2.1.25-M26", true
		case before("1.20.0"):
			return "2.1.26", true
		}
		return "", true
	case "bleep":
		return "2.1.26", true
	case "pants":
		// The default_version of the Pants version's CoursierSubsystem, as
		// the Pants export records it (coursierVersion in
		// internal/extract/pants), for a model written without it (#120).
		switch {
		case coursier != "":
			return coursier, true
		case before("2.9.0"):
			return "2.0.13", true
		case before("2.12.0"):
			return "2.0.16-169-g194ebc55c", true
		case before("2.18.0"):
			return "2.1.0-M5-18-gfebf9838c", true
		case before("2.31.0"):
			return "2.1.6", true
		}
		return "2.1.24", true
	case "bazel":
		switch {
		case !bazelCoursier:
			return "", false
		case v != "":
			return v, true
		case bazelRJE != "" && version.Compare(bazelRJE, "6.7") < 0:
			return "2.1.8", true
		}
		return "2.1.24", true
	}
	return "", false
}

// coursierBefore reports whether coursier version v, "" for the latest, is
// older than than.
func coursierBefore(v, than string) bool {
	return v != "" && version.Compare(v, than) < 0
}
