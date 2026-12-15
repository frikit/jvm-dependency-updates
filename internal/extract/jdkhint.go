package extract

import (
	"fmt"
	"regexp"
	"strconv"
)

var (
	classFileVersion = regexp.MustCompile(`Unsupported class file major version (\d+)`)
	securityManager  = regexp.MustCompile(`The Security Manager is deprecated and will be removed|getSecurityManager is deprecated|Security Manager is not supported`)
)

// JDKHint explains a failed run of tool (Gradle, sbt, Maven) whose output
// shows that the JDK it ran on is newer than the tool supports, or returns
// "". The tool's own message names whatever it was compiling when it hit
// the newer class files, often jvmup's init script, which reads as a jvmup
// bug.
func JDKHint(tool, output string) string {
	if m := classFileVersion.FindStringSubmatch(output); m != nil {
		major, _ := strconv.Atoi(m[1])
		java := ""
		if major > 44 {
			java = fmt.Sprintf(" (Java %d)", major-44)
		}
		return fmt.Sprintf("Hint: %s cannot read class files of major version %d%s. This usually means the JDK it runs on is newer than this %s version supports, "+
			"and the file named above is only where it noticed. Set JAVA_HOME to an older JDK, or update %s, and run jvmup again.",
			tool, major, java, tool, tool)
	}
	if securityManager.MatchString(output) {
		return fmt.Sprintf("Hint: this %s version uses the Java Security Manager, which Java 18 and later refuse by default and Java 24 removed. "+
			"Set JAVA_HOME to JDK 17 or older, or update %s, and run jvmup again.", tool, tool)
	}
	return ""
}
