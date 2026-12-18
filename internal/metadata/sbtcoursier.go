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

// coursierBefore reports whether coursier version v, "" for the latest, is
// older than than.
func coursierBefore(v, than string) bool {
	return v != "" && version.Compare(v, than) < 0
}
