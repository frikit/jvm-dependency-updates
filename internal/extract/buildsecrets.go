package extract

import (
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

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
// path, or a URL without user information, query or fragment, is left out
// (secretParts): it holds no secret, and masking it would hide every path
// or address in the output; of such a URL, only the segments of its path
// that may be a token are taken. So is a value shorter than
// redact.MinSecret.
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
// and those shorter than redact.MinSecret (see MaskReadValues and
// secretParts).
func MaskValues(values ...string) {
	for _, v := range values {
		if len(v) >= redact.MinSecret {
			redact.Secret(secretParts(v)...)
		}
	}
}

// MaskAroundVersion is MaskValues for a value build code read of which all
// is known but a version: parts, with the version between each two (a
// value that holds $MILL_VERSION when the version of the Mill that runs is
// not known). Each part is taken on its own, as MaskValues takes a value,
// and the whole value with any version in place (redact.SecretAround), so
// that parts shorter than redact.MinSecret are masked where they stand
// around a version. A value that secretParts leaves out, or takes only
// the tokens of, with 1.0.0 in place (a URL without user information,
// query or fragment) is not taken whole; an absolute path that exists
// with a version in place (versionPath) is not taken at all, neither
// whole nor by its parts, as secretParts leaves out an existing path.
func MaskAroundVersion(parts ...string) {
	if len(parts) >= 2 && versionPath(parts) {
		return
	}
	MaskValues(parts...)
	if len(parts) < 2 {
		return
	}
	sample := strings.Join(parts, "1.0.0")
	if got := secretParts(sample); len(got) == 1 && got[0] == sample {
		redact.SecretAround(parts...)
	}
}

// versionPath reports whether parts, with the same version
// (redact.IsVersion) in place between each two, are an absolute path that
// exists. The version is looked for in the names of the folder that holds
// the first one, compared without case, as a file system that ignores
// case finds them (#159); a folder that cannot be listed gives false, and
// the value is masked.
func versionPath(parts []string) bool {
	const mark = "\x00"
	joined := strings.Join(parts, mark)
	if strings.ContainsAny(strings.Join(parts, ""), "\x00\n") || !filepath.IsAbs(strings.Join(parts, "1.0.0")) {
		return false
	}
	first := strings.Index(joined, mark)
	start := first
	for start > 0 && !os.IsPathSeparator(joined[start-1]) {
		start--
	}
	end := first
	for end < len(joined) && !os.IsPathSeparator(joined[end]) {
		end++
	}
	if start == 0 {
		return false
	}
	// The name that holds the first version, with each version marked.
	pieces := strings.Split(joined[start:end], mark)
	entries, _ := os.ReadDir(joined[:start])
	for _, e := range entries {
		// Names are compared without case: on a file system that ignores
		// case (macOS, Windows), mill-$MILL_VERSION is Mill-1.4.1. Stat
		// decides whether the path exists as the value writes it.
		name := e.Name()
		at, ok := foldPrefix(name, pieces[0])
		if !ok {
			continue
		}
		for k := at + 1; k <= len(name); k++ {
			v := name[at:k]
			if redact.IsVersion(v) && strings.EqualFold(strings.Join(pieces, v), name) {
				if _, err := os.Stat(strings.Join(parts, v)); err == nil {
					return true
				}
			}
		}
	}
	return false
}

// foldPrefix returns where prefix ends in s when s starts with it, case
// ignored rune by rune: a rune and its case equivalent may differ in
// length (ſ and s, K and the Kelvin sign).
func foldPrefix(s, prefix string) (int, bool) {
	at := 0
	for _, r := range prefix {
		c, n := utf8.DecodeRuneInString(s[at:])
		if n == 0 || !strings.EqualFold(string(r), string(c)) {
			return 0, false
		}
		at += n
	}
	return at, true
}

// secretParts returns what to mask of v, a value build code read: nothing
// when v is an existing absolute path; for a URL without user information,
// query or fragment, the segments of its path that may be a token
// (tokenSegment), as written and percent-decoded, so that the rest of the
// URL still shows, and the base64 of the URL with them; else v. A bare
// name is not a path even when a file of that name exists where jvmup
// runs: a secret may equal one.
func secretParts(v string) []string {
	if strings.ContainsAny(v, "\x00\n") {
		return []string{v}
	}
	if filepath.IsAbs(v) {
		if _, err := os.Stat(v); err == nil {
			return nil
		}
		return []string{v}
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return []string{v}
	}
	var tokens []string
	for _, seg := range strings.Split(u.EscapedPath(), "/") {
		// A token with a percent-encoded character is still one.
		decoded, err := url.PathUnescape(seg)
		if err != nil {
			decoded = seg
		}
		if tokenSegment(decoded) {
			tokens = append(tokens, seg, decoded)
		}
	}
	if len(tokens) > 0 {
		// The token alone is not found in the base64 of the whole URL.
		tokens = append(tokens, base64.StdEncoding.EncodeToString([]byte(v)))
		if d, err := url.PathUnescape(v); err == nil && d != v {
			tokens = append(tokens, base64.StdEncoding.EncodeToString([]byte(d)))
		}
	}
	return tokens
}

// tokenSegment reports whether a segment of a URL path may be a token, as
// some repository hosts put one in the path
// (https://dl.example/<token>/org/repo/maven/): letters, digits, - and _
// that mix letters and digits as a random string does. Either one part
// between - and _ changes between letters and digits at least twice in 10
// or more characters (a8F3k2Lq9Z) or at least once in 24 or more, or the
// parts together change at least four times in 16 or more characters (a
// UUID). The parts of ordinary repository paths are words or numbers
// (maven-releases-2024, libs-release-local, content/groups/public) or
// change once in a few characters (maven2, log4j, x86_64). A token of
// letters only, or one shorter than 10 characters, is not found.
func tokenSegment(s string) bool {
	if !tokenChars.MatchString(s) {
		return false
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' })
	for _, part := range parts {
		if n, changes := len(part), digitChanges(part); n >= 10 && changes >= 2 || n >= 24 && changes >= 1 {
			return true
		}
	}
	joined := strings.Join(parts, "")
	return len(joined) >= 16 && digitChanges(joined) >= 4
}

// digitChanges counts the places where s changes between a digit and
// another character.
func digitChanges(s string) int {
	changes := 0
	for i := 1; i < len(s); i++ {
		if isDigit(s[i]) != isDigit(s[i-1]) {
			changes++
		}
	}
	return changes
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

var tokenChars = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// UnreportedNote is the line jvmup adds to the output of tool when it
// failed, or was stopped, before it reported the repository credentials it
// resolved: jvmup masked what it knows, which may not be every secret the
// build printed.
func UnreportedNote(tool string, stopped bool) string {
	return UnreportedBuildsNote(tool, stopped, "")
}

// UnreportedBuildsNote is UnreportedNote for a run in which only builds,
// such as "included build lib", had not reported their credentials ("":
// none had).
func UnreportedBuildsNote(tool string, stopped bool, builds string) string {
	how := "failed"
	if stopped {
		how = "was stopped"
	}
	who := "it"
	if builds != "" {
		who = builds
	}
	return "jvmup: " + tool + " " + how + " before " + who + " reported the repository credentials it resolved; " + maskedWith
}

// UnreadNote is UnreportedNote for a run whose report of the repository
// credentials jvmup could not read whole: the folder it was written to
// could not be listed, or a file of it read.
func UnreadNote(tool string) string {
	return "jvmup: " + tool + " reported the repository credentials it resolved, but jvmup could not read all of them; " + maskedWith
}

const maskedWith = "its output is masked with the secrets jvmup reads itself and the values of the environment variables " +
	"and properties that the build files read by name, and may still show another secret\n"
