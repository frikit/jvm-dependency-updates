package maven

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// effectiveSettings asks Maven for its effective settings, with passwords,
// so that jvmup's lookups use the servers and mirrors Maven itself uses,
// however they were given (-s, ~/.mavenrc, a wrapper). The run
// is a second, cheap Maven start: -N (the root POM only) and -o (the first
// run fetched everything it needs). Its output, which can hold passwords,
// never reaches the log; the file is created 0600 in jvmup's temporary
// directory, which the caller removes. nil when it fails: jvmup then reads
// the settings files, as before.
func effectiveSettings(ctx context.Context, root, command, plugin string, settings metadata.MavenSettings, tmp string, log io.Writer) []byte {
	output := filepath.Join(tmp, "settings.xml")
	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil
	}
	f.Close()
	cmd := mavenCmd(ctx, root, command, settings, "-N", "-o", plugin+":effective-settings", "-DshowPasswords=true", "-Doutput="+output)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	note := func(why string) []byte {
		if log != nil {
			fmt.Fprintf(log, "jvmup: Maven's effective settings are not available (%s); reading the settings files instead\n", why)
		}
		return nil
	}
	if err := run(ctx, cmd); err != nil {
		return note(err.Error())
	}
	data, err := os.ReadFile(output)
	if err != nil {
		return note(err.Error())
	}
	if !isSettings(data) {
		return note("not a settings document")
	}
	return data
}

// isSettings reports whether data is an XML document with a <settings> root.
func isSettings(data []byte) bool {
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		if start, ok := tok.(xml.StartElement); ok {
			return start.Name.Local == "settings"
		}
	}
}

// tailLines is how many lines of Maven's output a failure shows.
const tailLines = 20

// boilerplate are the lines Maven ends every failure with.
var boilerplate = regexp.MustCompile(`^(?:To see the full stack trace|Re-run Maven|For more information about the errors|\[Help \d+\] http)`)

// lastLines returns the last n lines of the output, redacted, without
// Maven's closing boilerplate.
func lastLines(output string, n int) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(output, "\r\n"), "\n") {
		text := strings.TrimSpace(levels.ReplaceAllString(strings.TrimRight(line, "\r"), ""))
		if levels.MatchString(line) && (text == "" || boilerplate.MatchString(text)) {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return redact.Text(strings.TrimSpace(strings.Join(lines, "\n")))
}

// keyLine keeps the line of Maven's output that says why the build could not
// be read: the first [FATAL] line, else the first [ERROR] line that is not
// one of Maven's generic ones. A line is redacted whole and only then cut
// to keyLineLimit bytes, so a token that crosses the cut loses its userinfo
// with the rest of its URL; a line longer than lineLimit, which is not
// captured whole, is never the key line.
type keyLine struct {
	partial []byte
	// long is set when the line in partial was longer than lineLimit.
	long         bool
	fatal, error string
}

const (
	// lineLimit is how many bytes of a line keyLine captures.
	lineLimit = 8192
	// keyLineLimit is how many bytes of the key line an error shows.
	keyLineLimit = 1000
)

func (k *keyLine) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		end := i
		if i < 0 {
			end = len(p)
		}
		if room := lineLimit - len(k.partial); end > room {
			k.long = true
			end = room
		}
		k.partial = append(k.partial, p[:end]...)
		if i < 0 {
			break
		}
		k.add(string(k.partial), k.long)
		k.partial, k.long = k.partial[:0], false
		p = p[i+1:]
	}
	return n, nil
}

var (
	levels = regexp.MustCompile(`^(?:\[(?:ERROR|FATAL)\]\s*)+`)
	help   = regexp.MustCompile(`\s*-> \[Help \d+\]$`)
	// generic are Maven's [ERROR] lines that say nothing about the cause.
	generic = regexp.MustCompile(`^(?:Some problems were encountered|Error executing Maven|The build could not read|The project .* has \d+ errors?$|To see the full stack trace|Re-run Maven|For more information about the errors|\[Help \d+\])`)
)

// add considers one line of output; long says that it was cut at
// lineLimit.
func (k *keyLine) add(line string, long bool) {
	line = strings.TrimRight(line, "\r")
	fatal := strings.HasPrefix(line, "[FATAL]")
	if long || !fatal && !strings.HasPrefix(line, "[ERROR]") {
		return
	}
	text := redact.Text(strings.TrimSpace(help.ReplaceAllString(levels.ReplaceAllString(line, ""), "")))
	if text == "" || generic.MatchString(text) {
		return
	}
	if len(text) > keyLineLimit {
		cut := keyLineLimit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	if fatal && k.fatal == "" {
		k.fatal = text
	} else if !fatal && k.error == "" {
		k.error = text
	}
}

func (k *keyLine) line() string {
	if k.partial != nil {
		k.add(string(k.partial), k.long)
		k.partial, k.long = nil, false
	}
	if k.fatal != "" {
		return k.fatal
	}
	return k.error
}

// unresolvable matches a key line about something Maven could not
// download: a parent POM, an imported BOM, an extension or a plugin.
var unresolvable = regexp.MustCompile(`(?i)resolv|could not transfer|could not find artifact|unauthorized|forbidden|status code: 40[13]`)

// buildError explains a failed effective-pom run: Maven's key line first,
// then which settings Maven was given and, when Maven could not download
// something, how to name another settings file, then the last lines of
// Maven's output.
func buildError(root, command string, err error, key, tail string, settings metadata.MavenSettings) error {
	if key == "" {
		return fmt.Errorf("Maven effective-pom in %s (%s): %w\n%s%s", root, command, err, tail, jdkHint(tail))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Maven effective-pom in %s failed: %s\n", root, key)
	if unresolvable.MatchString(key) {
		fmt.Fprintf(&b, "Maven settings: %s.\n", describeSettings(settings))
		if settings.UserFrom == "" {
			fmt.Fprintf(&b, `If this build's repositories, mirrors or credentials are in another settings file, name it: run jvmup with %s="-s <file>", or add the lines "-s" and "<file>" to .mvn/maven.config.`+"\n", envArgs(settings))
		} else {
			fmt.Fprintf(&b, "Check that %s declares the repository or a mirror of it, and its credentials.\n", settings.User)
		}
	}
	return fmt.Errorf("%sCommand %s: %w. Last lines of Maven's output:\n%s%s", b.String(), command, err, tail, jdkHint(tail))
}

// jdkHint is a line explaining that the JDK is too new for Maven, or "".
func jdkHint(output string) string {
	if h := extract.JDKHint("Maven", output); h != "" {
		return "\n" + h
	}
	return ""
}

// describeSettings says which settings files Maven was given.
func describeSettings(s metadata.MavenSettings) string {
	if s.Unreadable != "" {
		return "none: Maven stops on " + s.Unreadable + ", which cannot be read, before it reads any settings file"
	}
	var d string
	switch s.UserFrom {
	case "":
		d = "no -s option in " + envArgs(s) + " or .mvn/maven.config, so Maven read " + s.User
		if !isFile(s.User) {
			d = "no -s option in " + envArgs(s) + " or .mvn/maven.config, and " + s.User + " does not exist, so Maven read no user settings"
		}
	case "MAVEN_ARGS":
		d = "jvmup passed -s " + s.User + " from MAVEN_ARGS"
	default:
		d = "Maven read -s " + s.User + " from " + s.UserFrom
	}
	if s.UserFrom != "" && !isFile(s.User) {
		d += ", which does not exist"
	}
	if s.GlobalFrom != "" {
		d += "; -gs " + s.Global + " from " + s.GlobalFrom
		if !isFile(s.Global) {
			d += ", which does not exist"
		}
	}
	return d
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// envArgs is the variable whose arguments reach Maven's command line:
// MAVEN_CONFIG for a JAR-based Maven wrapper, else MAVEN_ARGS (#54).
func envArgs(s metadata.MavenSettings) string {
	if s.EnvArgs != "" {
		return s.EnvArgs
	}
	return "MAVEN_ARGS"
}
