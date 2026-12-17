package extract

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// envRead matches build code that reads an environment variable by a
// literal name: sys.env("X"), sys.env.get("X"), sys.env.getOrElse("X", …)
// and Properties.envOrElse("X", …) in Scala; Task.env("X") and
// Task.env.get("X") (T.env in older builds) in Mill; System.getenv("X"),
// System.getenv().get("X") and System.getenv()["X"] in Java, Groovy and
// Kotlin; providers.environmentVariable("X") in Gradle.
var envRead = regexp.MustCompile(`(?:\b(?:sys|Task|T)\s*\.\s*env(?:\s*\.\s*(?:get|getOrElse|apply))?|\bSystem\s*\.\s*getenv(?:\s*\(\s*\)\s*(?:\.\s*get)?)?|\benvironmentVariable|\benvOr(?:Else|None|Some))\s*[(\[]\s*["']([A-Za-z_][A-Za-z0-9_.-]*)["']`)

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
// it resolved. A value that is an existing file or directory by absolute
// path, or a URL without user information, query, fragment or a token in
// its path, is left out (plainValue): it holds no secret, and masking it
// would hide every path or address in the output. So is a value shorter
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

// MaskValues takes values as redact.Secret values, but for the plain ones
// (plainValue) and those shorter than redact.MinSecret (see MaskReadValues).
func MaskValues(values ...string) {
	for _, v := range values {
		if len(v) >= redact.MinSecret && !plainValue(v) {
			redact.Secret(v)
		}
	}
}

// plainValue reports whether v is an existing absolute path, or a URL
// without user information, query or fragment whose path holds no segment
// that may be a token (tokenSegment). A bare name is not a path even when
// a file of that name exists where jvmup runs: a secret may equal one.
func plainValue(v string) bool {
	if strings.ContainsAny(v, "\x00\n") {
		return false
	}
	if filepath.IsAbs(v) {
		_, err := os.Stat(v)
		return err == nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return false
	}
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		// A token with a percent-encoded character is still one.
		if decoded, err := url.PathUnescape(seg); err == nil {
			seg = decoded
		}
		if tokenSegment(seg) {
			return false
		}
	}
	return true
}

// tokenSegment reports whether a segment of a URL path may be a token, as
// some repository hosts put one in the path
// (https://dl.example/<token>/org/repo/maven/): 16 or more letters, digits,
// - and _, at least one of them a digit. The segments of ordinary
// repository paths (maven2, libs-release-local, content/groups/public) are
// shorter or hold no digit.
func tokenSegment(s string) bool {
	return len(s) >= 16 && tokenChars.MatchString(s) && strings.ContainsAny(s, "0123456789")
}

var tokenChars = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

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
