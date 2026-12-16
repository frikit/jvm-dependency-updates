package metadata

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// mavenrcSystemFiles are the system-wide files the mvn script sources
// before ~/.mavenrc: Maven's own script reads /usr/local/etc/mavenrc and
// /etc/mavenrc; Homebrew's reads $HOMEBREW_PREFIX/etc/mavenrc in place of
// the first (checked with Maven 3.8.8, 3.9.11 and 3.10.3, and Homebrew's
// 3.10.3). Tests replace it.
var mavenrcSystemFiles = []string{"/usr/local/etc/mavenrc", "/opt/homebrew/etc/mavenrc", "/etc/mavenrc"}

// mavenrc is what the rc files of the mvn script set: variables that hold
// what jvmup reads (MAVEN_OPTS, MAVEN_ARGS, JAVA_HOME) are taken from vars
// over the environment, and warnings name what could not be read.
type mavenrc struct {
	vars     map[string]string
	warnings []string
}

// readMavenrc reads the rc files the mvn script runs before Maven starts,
// unless MAVEN_SKIP_RC is set: on Unix it sources mavenrcSystemFiles and
// $HOME/.mavenrc (shell files), on Windows mvn.cmd calls
// %USERPROFILE%\mavenrc_pre.bat and then mavenrc_pre.cmd (batch files;
// checked with the scripts of Maven 3.8.8, 3.9.11 and 3.10.3). jvmup does
// not run them: it reads the lines that only assign variables, in the
// order the shell would (NAME=value, export NAME=value, several on a
// line; '...', "..." and bare words with $NAME and ${NAME} replaced; in a
// batch file set NAME=value and set "NAME=value" with %NAME% replaced).
// Anything else (conditions, commands, command substitution, functions)
// is skipped, and a skipped line that names MAVEN_OPTS or MAVEN_ARGS gets
// a warning, as does an assignment inside a block.
func readMavenrc(getenv func(string) string, goos string) mavenrc {
	rc := mavenrc{vars: map[string]string{}}
	if getenv("MAVEN_SKIP_RC") != "" {
		return rc
	}
	lookup := func(name string) string {
		if v, ok := rc.vars[name]; ok {
			return v
		}
		return getenv(name)
	}
	if goos == "windows" {
		profile := getenv("USERPROFILE")
		if profile == "" {
			return rc
		}
		for _, name := range []string{"mavenrc_pre.bat", "mavenrc_pre.cmd"} {
			file := filepath.Join(profile, name)
			if data, err := os.ReadFile(file); err == nil {
				readBatchRC(&rc, "%USERPROFILE%\\"+name, string(data), lookup)
			}
		}
		return rc
	}
	files := slices.Clone(mavenrcSystemFiles)
	if home := getenv("HOME"); home != "" {
		files = append(files, filepath.Join(home, ".mavenrc"))
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		name := file
		if home := getenv("HOME"); home != "" && file == filepath.Join(home, ".mavenrc") {
			name = "~/.mavenrc"
		}
		readShellRC(&rc, name, string(data), lookup)
	}
	return rc
}

// mavenrcNames are the variables whose skipped lines get a warning.
var mavenrcNames = []string{"MAVEN_OPTS", "MAVEN_ARGS"}

func mentionsMavenrcName(line string) bool {
	for _, n := range mavenrcNames {
		if strings.Contains(line, n) {
			return true
		}
	}
	return false
}

// shellBlockWords open and close the blocks whose assignments may not run.
var shellBlockWords = map[string]int{"if": 1, "case": 1, "for": 1, "while": 1, "until": 1, "{": 1, "fi": -1, "esac": -1, "done": -1, "}": -1}

// readShellRC reads the assignments of a shell rc file into rc.
func readShellRC(rc *mavenrc, name, text string, lookup func(string) string) {
	depth := 0
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		first, _, _ := strings.Cut(line, " ")
		first = strings.TrimSuffix(first, ";")
		if d, ok := shellBlockWords[first]; ok || strings.HasSuffix(first, "()") {
			if strings.HasSuffix(first, "()") {
				d = 1
				if strings.HasSuffix(line, "}") {
					d = 0
				}
			}
			depth = max(depth+d, 0)
			if mentionsMavenrcName(line) {
				rc.warn(name, i+1)
			}
			continue
		}
		assigns, ok := shellAssignments(line, lookup)
		if !ok || depth > 0 {
			if mentionsMavenrcName(line) {
				rc.warn(name, i+1)
			}
			continue
		}
		for _, a := range assigns {
			rc.vars[a[0]] = a[1]
		}
	}
}

func (rc *mavenrc) warn(file string, line int) {
	rc.warnings = append(rc.warnings, fmt.Sprintf("%s line %d sets MAVEN_OPTS or MAVEN_ARGS in a way jvmup does not read (only plain assignments outside conditions are read); jvmup's lookups may differ from Maven's", file, line))
}

// shellAssignments parses a line of only assignments ([export] NAME=value
// ...), expanding $NAME and ${NAME} with lookup and the line's earlier
// assignments. ok is false for any other line.
func shellAssignments(line string, lookup func(string) string) (out [][2]string, ok bool) {
	rest := line
	local := map[string]string{}
	get := func(n string) string {
		if v, ok := local[n]; ok {
			return v
		}
		return lookup(n)
	}
	exported := false
	for rest != "" {
		if r, found := strings.CutPrefix(rest, "export "); found {
			rest, exported = strings.TrimLeft(r, " \t"), true
		}
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || !shellName(rest[:eq]) {
			// export NAME [NAME...]: no assignment.
			word, after, _ := strings.Cut(rest, ";")
			names := strings.Fields(word)
			if !exported || len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return !shellName(n) }) {
				return nil, false
			}
			rest, exported = strings.TrimLeft(after, " \t"), false
			continue
		}
		name := rest[:eq]
		value, n, ok := shellWord(rest[eq+1:], get)
		if !ok {
			return nil, false
		}
		out = append(out, [2]string{name, value})
		local[name] = value
		rest = strings.TrimLeft(rest[eq+1+n:], " \t")
		if strings.HasPrefix(rest, ";") {
			rest, exported = strings.TrimLeft(rest[1:], " \t"), false
		}
		if strings.HasPrefix(rest, "#") {
			break
		}
	}
	return out, true
}

func shellName(s string) bool {
	if s == "" || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for _, c := range s {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// shellWord reads one shell word from s up to unquoted white space or ;,
// returning its value and the bytes read; ok is false for what jvmup does
// not evaluate (command substitution, unbalanced quotes, other
// expansions).
func shellWord(s string, get func(string) string) (string, int, bool) {
	var b strings.Builder
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == ';':
			return b.String(), i, true
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return "", 0, false
			}
			b.WriteString(s[i+1 : i+1+end])
			i += end + 2
		case c == '"':
			i++
			for {
				if i >= len(s) {
					return "", 0, false
				}
				d := s[i]
				if d == '"' {
					i++
					break
				}
				if d == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\", s[i+1]) >= 0 {
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				if d == '`' {
					return "", 0, false
				}
				if d == '$' {
					v, n, ok := shellExpand(s[i:], get)
					if !ok {
						return "", 0, false
					}
					b.WriteString(v)
					i += n
					continue
				}
				b.WriteByte(d)
				i++
			}
		case c == '\\' && i+1 < len(s):
			b.WriteByte(s[i+1])
			i += 2
		case c == '`' || c == '(' || c == ')' || c == '|' || c == '&' || c == '<' || c == '>':
			return "", 0, false
		case c == '$':
			v, n, ok := shellExpand(s[i:], get)
			if !ok {
				return "", 0, false
			}
			b.WriteString(v)
			i += n
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), i, true
}

// shellExpand expands $NAME or ${NAME} at the start of s.
func shellExpand(s string, get func(string) string) (string, int, bool) {
	if strings.HasPrefix(s, "${") {
		end := strings.IndexByte(s, '}')
		if end < 0 || !shellName(s[2:end]) {
			return "", 0, false
		}
		return get(s[2:end]), end + 1, true
	}
	n := 1
	for n < len(s) && (s[n] == '_' || s[n] >= 'a' && s[n] <= 'z' || s[n] >= 'A' && s[n] <= 'Z' || s[n] >= '0' && s[n] <= '9') {
		n++
	}
	if n == 1 || s[1] >= '0' && s[1] <= '9' {
		return "", 0, false
	}
	return get(s[1:n]), n, true
}

// readBatchRC reads the set commands of a batch rc file into rc.
func readBatchRC(rc *mavenrc, name, text string, lookup func(string) string) {
	get := func(n string) string {
		for k, v := range rc.vars {
			if strings.EqualFold(k, n) {
				return v
			}
		}
		return lookup(strings.ToUpper(n))
	}
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		lower := strings.ToLower(line)
		if line == "" || strings.HasPrefix(line, "::") || lower == "rem" || strings.HasPrefix(lower, "rem ") || strings.HasPrefix(lower, "echo ") || lower == "setlocal" {
			continue
		}
		rest, ok := cutFold(line, "set ")
		if !ok || strings.HasPrefix(strings.TrimSpace(rest), "/") {
			if mentionsMavenrcName(strings.ToUpper(line)) {
				rc.warn(name, i+1)
			}
			continue
		}
		rest = strings.TrimSpace(rest)
		if strings.HasPrefix(rest, `"`) {
			end := strings.LastIndexByte(rest, '"')
			if end <= 0 {
				continue
			}
			rest = rest[1:end]
		}
		k, v, found := strings.Cut(rest, "=")
		if !found || k == "" || strings.ContainsAny(k, " %") {
			continue
		}
		rc.vars[strings.ToUpper(k)] = batchExpand(v, get)
	}
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// batchExpand replaces %NAME% with get(NAME); %% stays as it is.
func batchExpand(s string, get func(string) string) string {
	var b strings.Builder
	for {
		start := strings.IndexByte(s, '%')
		if start < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := strings.IndexByte(s[start+1:], '%')
		if end < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:start])
		if end == 0 {
			b.WriteString("%")
		} else {
			b.WriteString(get(s[start+1 : start+1+end]))
		}
		s = s[start+2+end:]
	}
}

// mavenrcGetenv is getenv with the variables the rc files set, as the
// mvn script sees them.
func mavenrcGetenv(getenv func(string) string, goos string) func(string) string {
	return func(name string) string {
		rc := readMavenrc(getenv, goos)
		if v, ok := rc.vars[name]; ok && (name == "MAVEN_OPTS" || name == "MAVEN_ARGS" || name == "JAVA_HOME") {
			return v
		}
		return getenv(name)
	}
}

// MavenGetenv is the value of the environment variable name as the mvn
// script runs Maven with it: MAVEN_OPTS, MAVEN_ARGS and JAVA_HOME as its
// rc files leave them (readMavenrc), others from the environment.
func MavenGetenv(name string) string { return defaultMavenEnv.getenv(name) }
