package extract

import "strings"

// ScalaBinary returns the binary version used in artifact suffixes: 3 for any
// Scala 3 version, 2.13 for 2.13.x, and the input unchanged otherwise.
func ScalaBinary(v string) string {
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "3.") || v == "3" {
		return "3"
	}
	parts := strings.SplitN(v, ".", 3)
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return v
}

// ScalaArtifact returns the physical artifact name of a Scala dependency, as
// Coursier-style coordinates describe it:
//
//	org::name:v    -> name_<binary>                (cross "binary")
//	org:::name:v   -> name_<full scala version>    (cross "full")
//	org::name::v   -> name_<platform>_<binary>     (platform, e.g. sjs1, native0.5)
//
// cross is "binary", "full" or "" (plain Java artifact). platform is empty
// for the JVM.
func ScalaArtifact(name, scalaVersion, cross, platform string) string {
	artifact := name
	if platform != "" {
		artifact += "_" + platform
	}
	switch cross {
	case "binary":
		artifact += "_" + ScalaBinary(scalaVersion)
	case "full":
		artifact += "_" + scalaVersion
	}
	return artifact
}
