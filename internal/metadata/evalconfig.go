package metadata

import (
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// evalsJVMOptions reports whether the Unix mvn script of the Maven version
// builds java's command line as a string and runs it with eval, so that
// the shell parses MAVEN_OPTS, the lines of .mvn/jvm.config and
// MAVEN_DEBUG_OPTS as it parses a command line: 4.0.0-rc-4 to rc-7. rc-6
// and rc-7 keep MAVEN_ARGS out of it (eval exec "$cmd" '$MAVEN_ARGS'), so
// only rc-4 and rc-5 eval that too (evalsMavenArgs). Observed with the
// scripts of rc-3 to rc-7 under macOS's sh and dash, running a java that
// printed its arguments: MAVEN_OPTS='-Dx.password=$(printf v)' gave
// -Dx.password=v from rc-4 on, and rc-3 the text as written (#177).
func evalsJVMOptions(mavenVersion string) bool {
	switch mavenVersion {
	case "4.0.0-rc-4", "4.0.0-rc-5", "4.0.0-rc-6", "4.0.0-rc-7":
		return true
	}
	return false
}

// evalsOpts reports whether the launcher puts MAVEN_OPTS, .mvn/jvm.config
// and MAVEN_DEBUG_OPTS through the mvn script's eval (evalsJVMOptions).
func (e mavenEnv) evalsOpts() bool {
	return e.goos != "windows" && !e.config && evalsJVMOptions(e.version)
}

// evalConfig returns the text the mvn script of rc-4 to rc-7 adds to
// MAVEN_OPTS from .mvn/jvm.config of the build in dir, which its eval then
// reads as shell words, as concat_lines writes it; known is false when
// jvmup cannot tell that text (configText), found when the file exists.
// The file is the one in MAVEN_PROJECTBASEDIR, which these scripts find
// without MAVEN_BASEDIR (evalVars).
func (e mavenEnv) evalConfig(dir string) (text string, known, found bool) {
	if dir == "" {
		return "", true, false
	}
	base := projectBaseDir(dir)
	data, err := readfile.Read(filepath.Join(base, ".mvn", "jvm.config"))
	if err != nil {
		return "", true, false
	}
	text, known = configText(e.version, string(data), base)
	return text, known, true
}

// configText is the text the mvn script of version adds to MAVEN_OPTS for
// a .mvn/jvm.config of data in the folder base, and whether jvmup knows
// it. Each script cuts every line at its first # and replaces
// ${MAVEN_PROJECTBASEDIR} and $MAVEN_PROJECTBASEDIR with base:
//
//   - rc-4 turns CR into LF, drops empty lines, cuts at #, and splits the
//     rest with xargs -n 1, which reads '...', "..." and a backslash outside
//     them itself and stops at an unterminated quote; each item, its white
//     space at both ends taken off by read, goes in double quotes when it
//     holds a space and is not already in them, and the items are joined
//     with a space after each;
//   - rc-5 does the same with xargs -0, which takes each line whole: the
//     line, its white space at both ends taken off, followed by a space;
//   - rc-6 and rc-7 run bin/JvmConfigParser.java: each line (LF, CR or
//     CRLF) cut at #, trimmed, split at spaces outside '...' and "..."
//     (whose quotes it removes, keeping tabs), each argument in double
//     quotes, all joined with spaces.
//
// Each passes the text through echo, which reads backslash escapes
// (echoSafe), and /bin/echo, which takes an argument -n, -e or -E as an
// option, so jvmup does not know a text with such an escape or such an
// item, or one after an
// unterminated quote (rc-4) or malformed UTF-8 (rc-6 and rc-7, whose parser
// stops then). Observed with the scripts of rc-4, rc-5 and rc-7 under
// macOS's sh and dash running a java that printed its arguments (#177).
func configText(version, data, base string) (string, bool) {
	replace := strings.NewReplacer("${MAVEN_PROJECTBASEDIR}", base, "$MAVEN_PROJECTBASEDIR", base).Replace
	if version == "4.0.0-rc-6" || version == "4.0.0-rc-7" {
		if !utf8.ValidString(data) {
			return "", false
		}
		var args []string
		data = strings.ReplaceAll(data, "\r\n", "\n")
		for _, line := range strings.FieldsFunc(data, func(r rune) bool { return r == '\n' || r == '\r' }) {
			line, _, _ = strings.Cut(line, "#")
			line = strings.TrimFunc(line, func(r rune) bool { return r <= ' ' })
			for _, a := range parserArguments(replace(line)) {
				args = append(args, `"`+a+`"`)
			}
		}
		text := strings.Join(args, " ")
		return text, echoSafe(text)
	}
	// sed's replacement reads @ (its delimiter), & and \ itself.
	sedSafe := !strings.ContainsAny(base, "@&\\\n")
	var items []string
	var b strings.Builder
	for _, line := range strings.FieldsFunc(data, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line, _, _ = strings.Cut(line, "#")
		if version == "4.0.0-rc-5" {
			items = append(items, line)
			continue
		}
		words, ok := xargsWords(line)
		if !ok {
			return "", false
		}
		items = append(items, words...)
	}
	for _, item := range items {
		if echoOption(item) {
			return "", false
		}
		item = strings.Trim(item, " \t")
		if echoOption(item) || !echoSafe(item) || !sedSafe && strings.Contains(item, "$MAVEN_PROJECTBASEDIR") || !sedSafe && strings.Contains(item, "${MAVEN_PROJECTBASEDIR}") {
			return "", false
		}
		item = replace(item)
		if version == "4.0.0-rc-4" && strings.Contains(item, " ") && !(len(item) >= 2 && item[0] == '"' && item[len(item)-1] == '"') {
			item = `"` + item + `"`
		}
		b.WriteString(item)
		b.WriteString(" ")
	}
	return b.String(), true
}

// echoSafe reports whether echo leaves s as it is: no backslash that the
// echo of macOS's sh (\a \b \c \e \E \f \n \r \t \v \\ \0nnn \xHH \uHHHH
// \UHHHHHHHH) or dash (the same but \e, \E, \x, \u and \U) reads, nor one at
// the end; another backslash reaches the eval, which reads it (the scripts
// of rc-5 and rc-7 gave -Dx=${a.b} for -Dx=\${a.b} under both shells).
func echoSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			continue
		}
		if i+1 >= len(s) || strings.IndexByte(`abceEfnrtv\0xuU`, s[i+1]) >= 0 {
			return false
		}
		i++
	}
	return true
}

// echoOption reports whether echo takes s as an option: -n for every
// echo, -e and -E for some.
func echoOption(s string) bool {
	return len(s) > 1 && s[0] == '-' && strings.Trim(s[1:], "neE") == ""
}

// xargsWords splits a line as xargs does: at blanks, '...' and "..."
// quoting what they hold (a backslash too), a backslash outside them the
// next character; ok is false at an unterminated quote, where xargs stops.
func xargsWords(line string) (words []string, ok bool) {
	var b strings.Builder
	in := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == ' ' || c == '\t':
			if in {
				words = append(words, b.String())
				b.Reset()
				in = false
			}
		case c == '\'' || c == '"':
			end := strings.IndexByte(line[i+1:], c)
			if end < 0 {
				return nil, false
			}
			b.WriteString(line[i+1 : i+1+end])
			i += end + 1
			in = true
		case c == '\\' && i+1 < len(line):
			b.WriteByte(line[i+1])
			i++
			in = true
		default:
			b.WriteByte(c)
			in = true
		}
	}
	if in {
		words = append(words, b.String())
	}
	return words, true
}

// parserArguments splits a line as JvmConfigParser.parseArguments does: at
// spaces outside '...' and "...", whose quotes it removes.
func parserArguments(line string) []string {
	var out []string
	var b strings.Builder
	double, single := false, false
	for _, r := range line {
		switch {
		case r == '"' && !single:
			double = !double
		case r == '\'' && !double:
			single = !single
		case r == ' ' && !double && !single:
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}
