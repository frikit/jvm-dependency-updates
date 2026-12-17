package extract

import (
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// envRead matches build code that reads an environment variable by a
// literal name: sys.env("X"), sys.env.get("X"), sys.env.getOrElse("X", …)
// and Properties.envOrElse("X", …) in Scala; System.getenv("X"),
// System.getenv().get("X") and System.getenv()["X"] in Java, Groovy and
// Kotlin; providers.environmentVariable("X") in Gradle.
var envRead = regexp.MustCompile(`(?:\bsys\s*\.\s*env(?:\s*\.\s*(?:get|getOrElse|apply))?|\bSystem\s*\.\s*getenv(?:\s*\(\s*\)\s*(?:\.\s*get)?)?|\benvironmentVariable|\benvOr(?:Else|None|Some))\s*[(\[]\s*["']([A-Za-z_][A-Za-z0-9_.-]*)["']`)

// propRead matches build code that reads a Java system property by a
// literal name: sys.props("x"), sys.props.get("x"),
// sys.props.getOrElse("x", …), Properties.propOrElse("x", …),
// System.getProperty("x"), providers.systemProperty("x").
var propRead = regexp.MustCompile(`(?:\bsys\s*\.\s*props(?:\s*\.\s*(?:get|getOrElse|apply))?|\bSystem\s*\.\s*getProperty|\bsystemProperty|\bprop(?:OrElse|OrNone|OrEmpty|OrNull))\s*\(\s*["']([A-Za-z_][A-Za-z0-9_.-]*)["']`)

// ReadNames returns the names of the environment variables and Java system
// properties that build code src reads by a literal name (envRead,
// propRead), each once. A name the code builds at run time is not found.
func ReadNames(src []byte) (env, props []string) {
	for _, m := range envRead.FindAllSubmatch(src, -1) {
		if n := string(m[1]); !slices.Contains(env, n) {
			env = append(env, n)
		}
	}
	for _, m := range propRead.FindAllSubmatch(src, -1) {
		if n := string(m[1]); !slices.Contains(props, n) {
			props = append(props, n)
		}
	}
	return env, props
}

// MaskReadValues takes, as redact.Secret values, the values of the
// environment variables env and of the system properties props (their
// values in sysProps): what build code read and may have printed when the
// build tool failed or was stopped before it told jvmup which credentials
// it resolved. A value that is an existing file or directory, or a URL
// without user information, is left out: it holds no secret, and masking
// it would hide every path or address in the output. So is a value shorter
// than redact.MinSecret.
func MaskReadValues(env, props []string, sysProps map[string]string) {
	var values []string
	for _, n := range env {
		if v, ok := os.LookupEnv(n); ok {
			values = append(values, v)
		}
	}
	for _, n := range props {
		if v, ok := sysProps[n]; ok {
			values = append(values, v)
		}
	}
	MaskValues(values...)
}

// MaskValues takes values as redact.Secret values, but for those that are
// an existing file or directory, or a URL without user information, and
// those shorter than redact.MinSecret (see MaskReadValues).
func MaskValues(values ...string) {
	for _, v := range values {
		if len(v) >= redact.MinSecret && !plainValue(v) {
			redact.Secret(v)
		}
	}
}

// plainValue reports whether v is an existing path or a URL without user
// information.
func plainValue(v string) bool {
	if strings.ContainsAny(v, "\x00\n") {
		return false
	}
	if _, err := os.Stat(v); err == nil {
		return true
	}
	u, err := url.Parse(v)
	return err == nil && u.Scheme != "" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// UnreportedNote is the line jvmup adds to the output of tool when it
// failed, or was stopped, before it reported the credentials it resolved:
// jvmup masked what it knows, which may not be every secret the build
// printed.
func UnreportedNote(tool string, stopped bool) string {
	how := "failed"
	if stopped {
		how = "was stopped"
	}
	return "jvmup: " + tool + " " + how + " before it reported the repository credentials it resolved; " +
		"its output is masked with the secrets jvmup reads itself and the values of the environment variables " +
		"and properties that the build files read by name, and may still show another secret\n"
}
