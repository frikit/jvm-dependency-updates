package metadata

import (
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// shellVars looks a variable up as the mvn script's shell holds it when
// its eval runs: its value, whether it is set, and whether jvmup knows it.
type shellVars func(name string) (value string, set, known bool)

// envVars is shellVars for getenv: a variable is set when it is not empty,
// and always known.
func envVars(getenv func(string) string) shellVars {
	return func(name string) (string, bool, bool) {
		v := getenv(name)
		return v, v != "", true
	}
}

// evalState is what the words of one eval share: the variables, and those
// that ${NAME:=word} and ${NAME=word} assigned, which later words see.
type evalState struct {
	vars     shellVars
	assigned map[string]string
	// unknown are the variables an assignment jvmup could not evaluate
	// set.
	unknown map[string]bool
	// assignments counts the assignments made.
	assignments int
	// doubtful tells the variables whose value jvmup may not know although
	// it reads one: an rc file may have set them in a way jvmup does not
	// read (mavenEnv.rcDoubtful); nil when there are none. doubts counts the
	// reads of such a variable, also of one an assignment set from it
	// (doubtfulSet).
	doubtful    func(name string) bool
	doubtfulSet map[string]bool
	doubts      int
	// strict leaves an operator's word that sh and dash read differently
	// unread (evalOperand).
	strict bool
}

func (st *evalState) lookup(name string) (string, bool, bool) {
	if st.unknown[name] {
		return "", false, false
	}
	if v, ok := st.assigned[name]; ok {
		if st.doubtfulSet[name] {
			st.doubts++
		}
		return v, true, true
	}
	if st.doubtful != nil && st.doubtful(name) {
		st.doubts++
	}
	return st.vars(name)
}

// evalStop is the first ${...} of MAVEN_ARGS on which the shell stops, the
// script then exiting before Maven starts: text is the ${...} alone (the
// word around it may hold a password), reason what the shell reports.
// doubtful is set when it stops on a variable that an rc file may have set
// in a way jvmup does not read (evalState.doubtful), so that it may not.
type evalStop struct {
	text, reason string
	doubtful     bool
	// hidden is set when the ${...} may be a part of a password itself
	// (stopHidden).
	hidden bool
}

// plainStop is a ${...} that holds a name alone, a shell variable's or a
// Maven property's, with ? or :? and the message the shell would print.
var plainStop = regexp.MustCompile(`^\$\{([A-Za-z0-9_.-]*)(?:(:?\?)(.*))?\}$`)

// shown is the ${...} as a warning names it: with no word of an operator,
// and not at all when it may be a part of a password (#132).
func (s evalStop) shown() string {
	m := plainStop.FindStringSubmatch(s.text)
	switch {
	case s.hidden || m == nil:
		return "a ${...} (not shown, as it may be a part of a password)"
	case m[3] != "":
		return "${" + m[1] + m[2] + "...}"
	}
	return s.text
}

// stopHidden reports whether text, a ${...} of word, may be a part of a
// password: what stands before it names one (-Drepo.password=ab${c.d}), or
// an @ follows it, as in user:ab${c.d}@host.
func stopHidden(word, text string) bool {
	before, after, _ := strings.Cut(word, text)
	return redact.SecretName(before) || strings.Contains(after, "@")
}

// evalArgs splits s as the shell parses a command line (evalWord): at
// unquoted white space, quotes and backslashes removed, a leading ~
// replaced by HOME, parameter expansions replaced (evalExpand), the
// unquoted expansions split again at the white space they hold, and each
// field's file name patterns, which only unquoted *, ? and [ make,
// expanded against dir (shellField.names). A word jvmup cannot evaluate
// (command substitution, an unbalanced quote, positional parameters) is
// kept as written, up to where the shell ends it (wordEnd); stop is the
// first expansion on which the shell stops. The raw text of an argument
// jvmup evaluated is its value in single quotes, which the script's eval
// gives back when the argument goes into MAVEN_ARGS again. That eval no
// longer makes the assignments of such an argument (${NAME:=word}), so
// whole is set when a word kept as written follows one that assigned
// (also one that is not an argument any more, as an -s jvmup took out): the
// word, a $(...) in it, may read the variable, so MAVEN_ARGS must stay as
// written (#154).
func evalArgs(s string, vars shellVars, dir string) (args []argToken, stop evalStop, whole bool) {
	r := newEvalState(vars).eval(s, dir)
	return r.args, r.stop, r.whole
}

// newEvalState is the state of an eval that has assigned nothing yet.
func newEvalState(vars shellVars) *evalState {
	return &evalState{vars: vars, assigned: map[string]string{}, unknown: map[string]bool{}, doubtfulSet: map[string]bool{}}
}

// evalResult is what evalArgs makes of the words of one variable: kept
// tells, for each of args, whether jvmup kept it as written, so that the
// shell gives it a value jvmup does not know; doubtful whether jvmup
// evaluated it with a variable whose value it may not know
// (evalState.doubtful).
type evalResult struct {
	args     []argToken
	kept     []bool
	doubtful []bool
	stop     evalStop
	whole    bool
}

// eval is evalArgs for words that follow those st has read in the same
// eval: the variables those assigned hold for them (#164).
func (st *evalState) eval(s, dir string) (r evalResult) {
	assigned := false
	for {
		s = strings.TrimLeft(s, " \t\n;")
		if s == "" {
			return r
		}
		before, doubts := st.assignments, st.doubts
		fields, n, status, refused := evalWord(s, st)
		if status != evalOK {
			r.whole = r.whole || assigned
			n = wordEnd(s)
			if status == evalBad && r.stop.text == "" {
				r.stop = refused
				r.stop.hidden = stopHidden(s[:n], refused.text)
			}
			// What the word assigns is not known either; a later word kept
			// as written may read it too, also when jvmup takes this one out
			// (a second -s).
			for _, m := range assignment.FindAllStringSubmatch(s[:n], -1) {
				st.unknown[m[1]] = true
				assigned = true
			}
			r.args = append(r.args, argToken{s[:n], s[:n]})
			r.kept = append(r.kept, true)
			r.doubtful = append(r.doubtful, false)
			s = s[n:]
			continue
		}
		s = s[n:]
		assigned = assigned || st.assignments > before
		for _, f := range fields {
			for _, name := range f.names(dir) {
				r.args = append(r.args, argToken{name, shellQuote(name)})
				r.kept = append(r.kept, false)
				r.doubtful = append(r.doubtful, st.doubts > doubts)
			}
		}
	}
}

// assignment finds the ${NAME:=word} and ${NAME=word} of a word, also of an
// element of an array, ${NAME[0]:=word} (bash; #223).
var assignment = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?:?=`)

// What evalWord made of a word.
const (
	evalOK = iota
	// evalUnknown: jvmup does not evaluate it.
	evalUnknown
	// evalBad: the shell stops on it (evalStop).
	evalBad
)

// shellField is a field of a word the shell expanded: its value, and the
// file name pattern it stands for, its quoted *, ? and [ taken literally
// (as [*], [?] and [[], which filepath.Match reads alike on every system);
// glob is set when an unquoted one makes it a pattern.
type shellField struct {
	value, pattern string
	glob           bool
}

// piece is part of a word's value: quoted text is neither split nor a file
// name pattern.
type piece struct {
	text   string
	quoted bool
}

// evalWord reads one shell word from s, up to unquoted white space or ;,
// and returns its fields and the bytes read, as sh expands a word of a
// command line: single quotes, double quotes and backslashes quote what
// they hold and are removed; a leading ~ or ~/ is HOME; $ expansions are
// replaced (evalExpand, also in double quotes), and an unquoted
// expansion's value is split at white space; empty quotes make a field, an
// unquoted expansion that is empty does not. The status is evalUnknown for
// what jvmup does not evaluate (command substitution, an unbalanced quote,
// redirections, ~user), evalBad for an expansion the shell stops on, which
// refused is.
func evalWord(s string, st *evalState) (fields []shellField, n, status int, refused evalStop) {
	var out []shellField
	var value, pattern strings.Builder
	// openClass is whether the pattern's last character is an unquoted [.
	glob, started, openClass := false, false, false
	end := func() {
		if started {
			out = append(out, shellField{value.String(), pattern.String(), glob})
		}
		value.Reset()
		pattern.Reset()
		glob, started, openClass = false, false, false
	}
	add := func(text string, quoted bool) {
		started = true
		value.WriteString(text)
		for i := 0; i < len(text); i++ {
			c := text[i]
			switch {
			case strings.IndexByte("*?[", c) >= 0 && quoted:
				pattern.WriteString("[" + string(c) + "]")
			case c == '\\' && runtime.GOOS != "windows":
				pattern.WriteString(`\\`)
			case c == '!' && !quoted && openClass:
				// sh negates a class with [!...], filepath.Match with [^...].
				pattern.WriteByte('^')
			default:
				glob = glob || strings.IndexByte("*?[", c) >= 0
				pattern.WriteByte(c)
			}
			openClass = c == '[' && !quoted
		}
	}
	// split adds the value of an unquoted expansion: its white space ends
	// the field.
	split := func(v string) {
		for v != "" {
			i := strings.IndexAny(v, " \t\n")
			if i < 0 {
				add(v, false)
				return
			}
			if i > 0 {
				add(v[:i], false)
			}
			end()
			v = strings.TrimLeft(v[i:], " \t\n")
		}
	}
	addPieces := func(pieces []piece) {
		for _, p := range pieces {
			if p.quoted {
				add(p.text, true)
			} else {
				split(p.text)
			}
		}
	}
	i := 0
	if strings.HasPrefix(s, "~") {
		home, m, status := tilde(s, st)
		if status != evalOK {
			return nil, 0, status, evalStop{}
		}
		if m > 0 {
			add(home, true)
			i = m
		}
	}
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == ';':
			end()
			return out, i, evalOK, evalStop{}
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, 0, evalUnknown, evalStop{}
			}
			add(s[i+1:i+1+j], true)
			i += j + 2
		case c == '"':
			started = true
			pieces, m, status, refused := doubleQuoted(s[i:], st)
			if status != evalOK {
				return nil, 0, status, refused
			}
			addPieces(pieces)
			i += m
		case c == '\\' && i+1 < len(s):
			if s[i+1] != '\n' {
				add(s[i+1:i+2], true)
			}
			i += 2
		case strings.IndexByte("`()|&<>", c) >= 0:
			return nil, 0, evalUnknown, evalStop{}
		case c == '$':
			pieces, m, status, refused := evalExpand(s[i:], st, false)
			if status != evalOK {
				return nil, 0, status, refused
			}
			if m == 1 {
				add("$", false)
			} else {
				addPieces(pieces)
			}
			i += m
		default:
			add(s[i:i+1], false)
			i++
		}
	}
	end()
	return out, i, evalOK, evalStop{}
}

// tilde reads the ~ at the start of the word s, as sh expands it: ~ and
// ~/ are HOME, so the bytes read are 1; a ~ followed by a user name is
// evalUnknown; another ~ stays (0 bytes read).
func tilde(s string, st *evalState) (string, int, int) {
	j := 1
	for j < len(s) && strings.IndexByte("/ \t\n;", s[j]) < 0 {
		j++
	}
	switch prefix := s[1:j]; {
	case prefix == "":
		home, _, known := st.lookup("HOME")
		if !known {
			return "", 0, evalUnknown
		}
		return home, 1, evalOK
	case strings.Trim(prefix, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == "":
		return "", 0, evalUnknown
	}
	return "", 0, evalOK
}

// doubleQuoted reads the double-quoted part at the start of s: its value
// and the bytes read, its quotes included. A backslash quotes $, `, ", \
// and a newline, which it removes; $ expansions are replaced, unsplit.
func doubleQuoted(s string, st *evalState) ([]piece, int, int, evalStop) {
	var out []piece
	for i := 1; ; {
		if i >= len(s) {
			return nil, 0, evalUnknown, evalStop{}
		}
		switch d := s[i]; {
		case d == '"':
			return out, i + 1, evalOK, evalStop{}
		case d == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
			if s[i+1] != '\n' {
				out = append(out, piece{s[i+1 : i+2], true})
			}
			i += 2
		case d == '`':
			return nil, 0, evalUnknown, evalStop{}
		case d == '$':
			pieces, m, status, refused := evalExpand(s[i:], st, true)
			if status != evalOK {
				return nil, 0, status, refused
			}
			out = append(out, pieces...)
			i += m
		default:
			out = append(out, piece{s[i : i+1], true})
			i++
		}
	}
}

// evalExpand expands the $ at the start of s as sh does, quoted when in
// double quotes, and returns its value and the bytes read: $NAME and
// ${NAME} from the variables (a variable jvmup does not know is
// evalUnknown); $? is 0 and $! empty, as nothing ran in the background;
// ${...} with an operator (evalParameter); a $ that starts no expansion
// ($/, a $ at the end) stays, 1 byte read. The status is evalUnknown for
// positional parameters ($1, $@, $#), $$, $- and command substitution,
// evalBad for an expansion the shell stops on.
func evalExpand(s string, st *evalState, quoted bool) ([]piece, int, int, evalStop) {
	if len(s) < 2 {
		return []piece{{"$", quoted}}, 1, evalOK, evalStop{}
	}
	switch c := s[1]; {
	case c == '{':
		end := braceEnd(s, 2)
		if end < 0 {
			return nil, 0, evalUnknown, evalStop{}
		}
		pieces, status, refused := evalParameter(s[2:end], s[:end+1], st, quoted)
		return pieces, end + 1, status, refused
	case c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
		n := 2
		for n < len(s) && (s[n] == '_' || 'a' <= s[n] && s[n] <= 'z' || 'A' <= s[n] && s[n] <= 'Z' || '0' <= s[n] && s[n] <= '9') {
			n++
		}
		v, _, known := st.lookup(s[1:n])
		if !known {
			return nil, 0, evalUnknown, evalStop{}
		}
		return []piece{{v, quoted}}, n, evalOK, evalStop{}
	case c == '?':
		return []piece{{"0", quoted}}, 2, evalOK, evalStop{}
	case c == '!':
		return []piece{{"", quoted}}, 2, evalOK, evalStop{}
	case '0' <= c && c <= '9' || strings.IndexByte("@*#$-(", c) >= 0 || !quoted && (c == '\'' || c == '"'):
		return nil, 0, evalUnknown, evalStop{}
	}
	return []piece{{"$", quoted}}, 1, evalOK, evalStop{}
}

// evalParameter expands ${inner} (text, as written) as sh does: ${NAME},
// ${#NAME}, and ${NAME} with an operator: :- and - (a default), := and =
// (which also assigns it), :+ and + (an alternative), :? and ? (on which
// the shell stops), # and ## (a prefix removed), % and %% (a suffix
// removed); the colon forms take an empty value for an unset one. The
// operator's word is expanded only when used (evalOperand). Positional and
// special parameters other than ? and ! are evalUnknown, and so are forms
// that only some shells read (${NAME:1:2}, ${NAME/a/b}); other text is a
// bad substitution (badSubstitution). Observed with the scripts of Maven
// 4.0.0-rc-4 and rc-5 under macOS's sh and dash, running a java that
// printed its arguments (#144).
func evalParameter(inner, text string, st *evalState, quoted bool) ([]piece, int, evalStop) {
	doubts := st.doubts
	value := func(v string) ([]piece, int, evalStop) { return []piece{{v, quoted}}, evalOK, evalStop{} }
	unknown := func() ([]piece, int, evalStop) { return nil, evalUnknown, evalStop{} }
	if len(inner) > 1 && inner[0] == '#' && shellName(inner[1:]) {
		v, _, known := st.lookup(inner[1:])
		if !known {
			return unknown()
		}
		return value(strconv.Itoa(utf8.RuneCountInString(v)))
	}
	n := 0
	for n < len(inner) && (inner[n] == '_' || 'a' <= inner[n] && inner[n] <= 'z' || 'A' <= inner[n] && inner[n] <= 'Z' || n > 0 && '0' <= inner[n] && inner[n] <= '9') {
		n++
	}
	name, rest := inner[:n], inner[n:]
	switch {
	case name == "" && inner == "?":
		return value("0")
	case name == "" && inner == "!":
		return value("")
	case name == "" && badSubstitution(inner):
		return nil, evalBad, evalStop{text: text, reason: "bad substitution"}
	case name == "":
		return unknown()
	}
	colon := strings.HasPrefix(rest, ":")
	op := rest
	switch {
	case rest == "":
	case colon && len(rest) > 1 && strings.IndexByte("-=+?", rest[1]) >= 0:
		op = rest[:2]
	case strings.IndexByte("-=+?", rest[0]) >= 0:
		op = rest[:1]
	case strings.HasPrefix(rest, "##") || strings.HasPrefix(rest, "%%"):
		op = rest[:2]
	case rest[0] == '#' || rest[0] == '%':
		op = rest[:1]
	case badSubstitution(inner):
		return nil, evalBad, evalStop{text: text, reason: "bad substitution"}
	default:
		return unknown()
	}
	word := rest[len(op):]
	v, set, known := st.lookup(name)
	if !known {
		return unknown()
	}
	null := !set || colon && v == ""
	switch strings.TrimPrefix(op, ":") {
	case "":
		return value(v)
	case "-":
		if null {
			return evalOperand(word, st, quoted)
		}
	case "=":
		if null {
			pieces, status, refused := evalOperand(word, st, quoted)
			if status != evalOK {
				st.unknown[name] = true
				return nil, status, refused
			}
			var b strings.Builder
			for _, p := range pieces {
				b.WriteString(p.text)
			}
			st.assigned[name] = b.String()
			st.doubtfulSet[name] = st.doubts > doubts
			st.assignments++
			return value(b.String())
		}
	case "+":
		if null {
			return value("")
		}
		return evalOperand(word, st, quoted)
	case "?":
		if null {
			reason := "parameter not set"
			if colon {
				reason = "parameter null or not set"
			}
			return nil, evalBad, evalStop{text: text, reason: reason, doubtful: st.doubts > doubts}
		}
	default:
		// The pattern's own quotes count, also in double quotes.
		pieces, status, refused := evalOperand(word, st, false)
		if status != evalOK {
			return nil, status, refused
		}
		return value(trimPattern(v, op, shellPattern(pieces)))
	}
	return value(v)
}

// evalOperand expands the word of a ${NAME op word}, quoted when the
// expansion is in double quotes: a leading ~ is HOME, out of double quotes
// quotes and backslashes quote what they hold, in them a single quote
// stays, and $ expansions are replaced. With st.strict, a word with \}
// in it, one in double quotes with a quote in it, and one that starts with a
// ~ but not with ~/ are evalUnknown: macOS's sh keeps the backslash of
// "${V:=a\}b}" and reads past the } of "${V:='}'}", dash does neither
// (#216).
func evalOperand(word string, st *evalState, quoted bool) ([]piece, int, evalStop) {
	if st.strict && (quoted && strings.ContainsAny(word, `'"`) || strings.Contains(word, `\}`) || strings.HasPrefix(word, "~") && !strings.HasPrefix(word, "~/")) {
		return nil, evalUnknown, evalStop{}
	}
	var out []piece
	i := 0
	if !quoted && strings.HasPrefix(word, "~") {
		home, m, status := tilde(word, st)
		if status != evalOK {
			return nil, status, evalStop{}
		}
		if m > 0 {
			out = append(out, piece{home, true})
			i = m
		}
	}
	for i < len(word) {
		switch c := word[i]; {
		case c == '\\' && i+1 < len(word):
			if quoted && strings.IndexByte("$`\"\\\n}", word[i+1]) < 0 {
				out = append(out, piece{`\`, true})
				i++
				continue
			}
			if word[i+1] != '\n' {
				out = append(out, piece{word[i+1 : i+2], true})
			}
			i += 2
		case c == '\'' && !quoted:
			j := strings.IndexByte(word[i+1:], '\'')
			if j < 0 {
				return nil, evalUnknown, evalStop{}
			}
			out = append(out, piece{word[i+1 : i+1+j], true})
			i += j + 2
		case c == '"':
			pieces, m, status, refused := doubleQuoted(word[i:], st)
			if status != evalOK {
				return nil, status, refused
			}
			out = append(out, pieces...)
			i += m
		case c == '`':
			return nil, evalUnknown, evalStop{}
		case c == '$':
			pieces, m, status, refused := evalExpand(word[i:], st, quoted)
			if status != evalOK {
				return nil, status, refused
			}
			out = append(out, pieces...)
			i += m
		default:
			// A whole character: a pattern reads it as one.
			_, size := utf8.DecodeRuneInString(word[i:])
			out = append(out, piece{word[i : i+size], quoted})
			i += size
		}
	}
	return out, evalOK, evalStop{}
}

// patternToken is one part of a sh pattern: a literal character, * (any
// text), ? (any character) or a bracket class.
type patternToken struct {
	kind  byte // 'c', '*', '?' or '['
	r     rune
	class []rune
	neg   bool
}

// shellPattern is the pattern the pieces make: their quoted characters are
// literal, the unquoted *, ? and [...] match.
func shellPattern(pieces []piece) []patternToken {
	type char struct {
		r      rune
		quoted bool
	}
	var text []char
	for _, p := range pieces {
		for _, r := range p.text {
			text = append(text, char{r, p.quoted})
		}
	}
	var out []patternToken
	for i := 0; i < len(text); i++ {
		r := text[i].r
		switch {
		case text[i].quoted:
			out = append(out, patternToken{kind: 'c', r: r})
		case r == '*' || r == '?':
			out = append(out, patternToken{kind: byte(r)})
		case r == '[':
			j := i + 1
			neg := j < len(text) && (text[j].r == '!' || text[j].r == '^')
			if neg {
				j++
			}
			k := j
			if k < len(text) && text[k].r == ']' {
				k++ // a ] first is a member
			}
			for k < len(text) && text[k].r != ']' {
				k++
			}
			if k >= len(text) {
				out = append(out, patternToken{kind: 'c', r: r})
				continue
			}
			var class []rune
			for _, c := range text[j:k] {
				class = append(class, c.r)
			}
			out = append(out, patternToken{kind: '[', class: class, neg: neg})
			i = k
		default:
			out = append(out, patternToken{kind: 'c', r: r})
		}
	}
	return out
}

// patternMatch reports whether the pattern matches all of s: after a
// mismatch it retries from the last *, one character further, so each
// match takes time proportional to len(p)*len(s).
func patternMatch(p []patternToken, s []rune) bool {
	pi, si, star, mark := 0, 0, -1, 0
	for si < len(s) {
		if pi < len(p) && p[pi].kind == '*' {
			star, mark = pi, si
			pi++
			continue
		}
		if pi < len(p) && tokenMatches(p[pi], s[si]) {
			pi++
			si++
			continue
		}
		if star < 0 {
			return false
		}
		mark++
		pi, si = star+1, mark
	}
	for pi < len(p) && p[pi].kind == '*' {
		pi++
	}
	return pi == len(p)
}

// tokenMatches reports whether t, which is no *, matches r.
func tokenMatches(t patternToken, r rune) bool {
	switch t.kind {
	case 'c':
		return t.r == r
	case '[':
		return classHas(t.class, r) != t.neg
	}
	return true
}

// classHas reports whether the members of a bracket class, ranges a-z
// included, hold r.
func classHas(class []rune, r rune) bool {
	for i := 0; i < len(class); i++ {
		if i+2 < len(class) && class[i+1] == '-' {
			if class[i] <= r && r <= class[i+2] {
				return true
			}
			i += 2
			continue
		}
		if class[i] == r {
			return true
		}
	}
	return false
}

// trimPattern removes from v what op (#, ##, % or %%) removes: the
// shortest or longest prefix, or suffix, that the pattern matches.
func trimPattern(v, op string, p []patternToken) string {
	r := []rune(v)
	switch op {
	case "#":
		for i := 0; i <= len(r); i++ {
			if patternMatch(p, r[:i]) {
				return string(r[i:])
			}
		}
	case "##":
		for i := len(r); i >= 0; i-- {
			if patternMatch(p, r[:i]) {
				return string(r[i:])
			}
		}
	case "%":
		for i := len(r); i >= 0; i-- {
			if patternMatch(p, r[i:]) {
				return string(r[:i])
			}
		}
	case "%%":
		for i := 0; i <= len(r); i++ {
			if patternMatch(p, r[i:]) {
				return string(r[:i])
			}
		}
	}
	return v
}

// wordEnd is where the shell ends the word at the start of s: at unquoted
// white space or ;, past quotes, backslashes, ${...}, $(...) and `...`.
func wordEnd(s string) int {
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == ';':
			return i
		case c == '\\':
			i += 2
		default:
			j := skipQuoted(s, i)
			if j < 0 {
				return len(s)
			}
			i = j
		}
	}
	return len(s)
}

// skipQuoted returns the index after what starts at s[i]: a quoted part, a
// ${...}, a $(...) or `...` as a whole, else the one byte; -1 when it does
// not end.
func skipQuoted(s string, i int) int {
	switch c := s[i]; {
	case c == '\'':
		j := strings.IndexByte(s[i+1:], c)
		if j < 0 {
			return -1
		}
		return i + j + 2
	case c == '`':
		// A backslash quotes the next character, an inner ` too.
		for j := i + 1; j < len(s); j++ {
			switch s[j] {
			case '\\':
				j++
			case '`':
				return j + 1
			}
		}
		return -1
	case c == '"':
		for j := i + 1; j < len(s); {
			switch s[j] {
			case '"':
				return j + 1
			case '\\':
				j += 2
			case '$', '`':
				if j = skipQuoted(s, j); j < 0 {
					return -1
				}
			default:
				j++
			}
		}
		return -1
	case c == '$' && i+1 < len(s) && s[i+1] == '{':
		if j := braceEnd(s, i+2); j >= 0 {
			return j + 1
		}
		return -1
	case c == '$' && i+1 < len(s) && s[i+1] == '(':
		depth := 1
		for j := i + 2; j < len(s); {
			switch s[j] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					return j + 1
				}
			case '\\':
				j += 2
				continue
			case '\'', '"', '`', '$':
				if s[j] != '$' || j+1 < len(s) && (s[j+1] == '{' || s[j+1] == '(') {
					if j = skipQuoted(s, j); j < 0 {
						return -1
					}
					continue
				}
			}
			j++
		}
		return -1
	}
	return i + 1
}

// braceEnd is the index of the } that ends the ${ whose text starts at
// s[i], past quotes, backslashes and nested expansions; -1 when none does.
func braceEnd(s string, i int) int {
	for i < len(s) {
		switch c := s[i]; {
		case c == '}':
			return i
		case c == '\\':
			i += 2
		case c == '\'' || c == '"' || c == '`' || c == '$' && i+1 < len(s) && (s[i+1] == '{' || s[i+1] == '('):
			if i = skipQuoted(s, i); i < 0 {
				return -1
			}
		default:
			i++
		}
	}
	return -1
}
