package redact

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Mask replaces a secret that Text hides in place: the value of a
// password-like -D option or of a credential in a URL's query.
const Mask = "***"

// Text removes user information from every URL in s and masks the other
// secrets it finds, for messages that quote build file text or a build
// tool's output:
//
//   - every value jvmup knows to be a secret (see Secret), in the forms it
//     may be written in;
//   - the userinfo of a URL (userinfo);
//   - the value of a credential parameter in a URL's query
//     (?access_token=***, see QueryCredential), and of a session or
//     credential parameter in its path (;jsessionid=***);
//   - the value of a -D option whose name looks like it holds a password
//     (-Dhttps.proxyPassword=***, see secretName).
//
// All of them are found in s as it is before any is replaced, so that
// removing one cannot change where another ends.
func Text(s string) string {
	return again(render(s, secrets(s, false)))
}

// again reads s, which Text or Partial returned, until it reads the same:
// removing userinfo may join a known value, and masking a value with a
// space in it may join userinfo and its @.
func again(s string) string {
	for range 4 {
		next := render(s, secrets(s, false))
		if next == s {
			break
		}
		s = next
	}
	return s
}

// Partial is Text for the end of output that was cut short, such as the
// last line of a build that was stopped: a URL at its very end may be
// userinfo whose last @ never came (https://user:tok, or
// https://user:first@second), so all that follows its "://" is masked
// too.
func Partial(s string) string {
	return again(render(s, secrets(s, true)))
}

// pendingQuote is the quote that s ends inside, when that is in the value
// of a password-like -D option of a JVM startup line ("Picked up
// JAVA_TOOL_OPTIONS: ..."), or 0: the JVM reads a quoted value across
// lines, so the lines that follow may still hold it.
func pendingQuote(s string) byte {
	_, q := properties(s, nil)
	return q
}

// span is a part of the text to replace: with Mask, or with nothing.
type span struct {
	start, end int
	mask       bool
	// suffix follows the mask: a quote the span closed.
	suffix string
}

// secrets finds the spans to replace in s.
func secrets(s string, partial bool) []span {
	var spans []span
	for _, m := range userinfo.FindAllStringSubmatchIndex(s, -1) {
		spans = append(spans, span{start: m[3], end: m[1]})
	}
	spans = append(spans, queryCredentials(s)...)
	spans = append(spans, pathCredentials(s)...)
	props, _ := properties(s, spans)
	spans = append(spans, props...)
	spans = append(spans, values(s, partial)...)
	if partial {
		if i := trailingURL(s); i >= 0 {
			spans = append(spans, span{start: i, end: len(s), mask: true})
		}
	}
	return spans
}

// render replaces the spans of s, merging those that overlap: a merged
// span that holds a mask becomes one Mask, unless the mask lies within
// what the merged span removes anyway.
func render(s string, spans []span) string {
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b span) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	var b strings.Builder
	last := 0
	for i := 0; i < len(spans); {
		cur := spans[i]
		for i++; i < len(spans) && spans[i].start < cur.end; i++ {
			if spans[i].mask && spans[i].end > cur.end {
				cur.mask = true
			}
			if spans[i].end >= cur.end {
				cur.end, cur.suffix = spans[i].end, spans[i].suffix
			}
		}
		b.WriteString(s[last:cur.start])
		if cur.mask {
			b.WriteString(Mask + cur.suffix)
		}
		last = cur.end
	}
	b.WriteString(s[last:])
	return b.String()
}

// trailingURL is where the part after "://" of a URL that runs to the end
// of s starts, or -1.
func trailingURL(s string) int {
	if m := trailingScheme.FindStringSubmatchIndex(s); m != nil && m[3] > m[2] {
		return m[2]
	}
	return -1
}

var trailingScheme = regexp.MustCompile("[A-Za-z][A-Za-z0-9+.-]*://([^\\s\"`<>]*)$")

// credentialParams are the query parameters whose value is a credential.
var credentialParams = []string{
	"access_token", "token", "private_token", "auth", "password", "passwd", "secret", "client_secret",
	"apikey", "api_key", "api-key", "key", "sig", "signature",
	"x-amz-signature", "x-amz-security-token", "x-amz-credential", "x-goog-signature", "x-goog-credential",
}

// queryParam matches a parameter of a query and its value, which ends at
// &, #, whitespace (also a vertical tab), a double quote, a backquote or an
// angle bracket.
var queryParam = regexp.MustCompile("[?&]([^=&#?\\s\"'`<>]+)=([^&#\\s\\v\"`<>]*)")

// queryCredentials finds the values of credential parameters (see
// CredentialParam) in the queries of s. An apostrophe is part of a value,
// unless one opened the URL (build output quotes URLs in '...'): then the
// last one before whitespace closes it. One at the end of a value closes
// a quote too.
func queryCredentials(s string) []span { return nestedQueryCredentials(s, 0) }

// nestedQueryCredentials is queryCredentials for a query depth URLs deep in
// the values of another's parameters; deeper than 4, values are masked whole.
func nestedQueryCredentials(s string, depth int) []span {
	var spans []span
	for _, m := range queryParam.FindAllStringSubmatchIndex(s, -1) {
		if !CredentialParam(s[m[2]:m[3]]) {
			// A URL as the value: its own credential parameters, which
			// this value took in, and one percent-encoded whole.
			v := s[m[4]:m[5]]
			if strings.Contains(v, "://") && depth < 4 {
				for _, sp := range nestedQueryCredentials(v, depth+1) {
					spans = append(spans, span{start: m[4] + sp.start, end: m[4] + sp.end, mask: true})
				}
			} else if NestedCredentials(v) {
				spans = append(spans, span{start: m[4], end: m[5], mask: true})
			}
			continue
		}
		if start, end := m[4], valueEnd(s, m[0], m[4], m[5]); end > start {
			spans = append(spans, span{start: start, end: end, mask: true})
		}
	}
	return spans
}

// valueEnd is where the value s[start:end] of the parameter at i ends: an
// apostrophe is part of it, unless one opened the URL.
func valueEnd(s string, i, start, end int) int {
	switch {
	case strings.IndexByte(s[start:end], '\'') < 0:
	case quotedURL(s, i):
		return start + strings.LastIndexByte(s[start:end], '\'')
	default:
		// One that ends the value closes a quote opened before.
		for end > start && s[end-1] == '\'' {
			end--
		}
	}
	return end
}

// sessionParams are the path parameters whose value is a session, besides
// the credentialParams.
var sessionParams = []string{"jsessionid", "phpsessid", "sessionid", "session_id"}

// urlPath matches a URL up to its query or fragment, and pathParam a
// parameter of its path (RFC 3986, 3.3: ;name=value in a segment).
var (
	urlPath   = regexp.MustCompile("[A-Za-z][A-Za-z0-9+.-]*://[^?#\\s\\v\"`<>]*")
	pathParam = regexp.MustCompile(";([^;=/]+)=([^;/]*)")
)

// WithoutPathCredentials is s without the values pathCredentials finds.
func WithoutPathCredentials(s string) string {
	var b strings.Builder
	at := 0
	for _, sp := range pathCredentials(s) {
		b.WriteString(s[at:sp.start])
		at = sp.end
	}
	return b.String() + s[at:]
}

// pathCredentials finds the values of session and credential parameters in
// the paths of the URLs of s.
func pathCredentials(s string) []span {
	var spans []span
	for _, u := range urlPath.FindAllStringIndex(s, -1) {
		for _, m := range pathParam.FindAllStringSubmatchIndex(s[u[0]:u[1]], -1) {
			name := s[u[0]+m[2] : u[0]+m[3]]
			if n, err := url.PathUnescape(name); err == nil {
				name = n
			}
			if !QueryCredential(name) && !slices.ContainsFunc(sessionParams, func(p string) bool { return strings.EqualFold(p, name) }) {
				continue
			}
			if start, end := u[0]+m[4], valueEnd(s, u[0]+m[0], u[0]+m[4], u[0]+m[5]); end > start {
				spans = append(spans, span{start: start, end: end, mask: true})
			}
		}
	}
	return spans
}

// NestedCredentials reports whether query value v is a URL with
// credentials, as written or percent-decoded (up to three times): user
// information, or a credential parameter anywhere in it, in the query of
// a URL it holds too. It takes time linear in v.
func NestedCredentials(v string) bool {
	for range 4 {
		if strings.Contains(v, "://") && (HasUserinfo(v) || slices.ContainsFunc(paramName.FindAllStringSubmatch(v, -1), func(m []string) bool {
			return CredentialParam(m[1])
		})) {
			return true
		}
		d, err := url.QueryUnescape(v)
		if err != nil || d == v {
			return false
		}
		v = d
	}
	return false
}

// paramName matches the name of each parameter of each query in a text,
// a query in the value of another's parameter too.
var paramName = regexp.MustCompile("[?&]([^=&#?\\s\"'`<>]+)=")

// quotedURL reports whether an apostrophe that no other closes opens the
// word of s that i is in.
func quotedURL(s string, i int) bool {
	start := strings.LastIndexAny(s[:i], " \t\n\r\f\v\"`<>") + 1
	return strings.Count(s[start:i], "'")%2 == 1
}

// QueryCredential reports whether a query parameter of this name, in any
// case, holds a credential (access_token, token, private_token, password,
// key, sig, signature, X-Amz-Signature and the like).
func QueryCredential(name string) bool {
	return slices.ContainsFunc(credentialParams, func(p string) bool { return strings.EqualFold(p, name) })
}

// CredentialParam reports whether the name of a query parameter, as
// written, is that of a credential (QueryCredential) as written or
// percent-decoded (%74oken is token).
func CredentialParam(raw string) bool {
	if QueryCredential(raw) {
		return true
	}
	n, err := url.QueryUnescape(raw)
	return err == nil && QueryCredential(n)
}

// properties finds the values of password-like -D options in s.
//
// An option may start at the beginning of s or after a character that is
// not part of a word, and may be written as -J-D (a launcher's form). The
// JVM reads quotes anywhere in an option of JAVA_TOOL_OPTIONS,
// JDK_JAVA_OPTIONS or _JAVA_OPTIONS (-"D"p.password=v and -Dp.pass"word"=v
// set p.password), so quotes are left out of the prefix and the name, and
// the value runs to whitespace outside quotes. In a JVM startup line
// ("Picked up JAVA_TOOL_OPTIONS: ..."), a quoted value goes on across
// lines, as the JVM reads it; elsewhere a value ends with its line, and a
// quote that was open at the = and closes before , ; ) ] or } ends it (an
// element of a list such as ["-Dp.password=v","-Dq=w"]). Where the reading
// is unsure, more is masked: a quote after a backslash closes nothing, and
// when the rest of the line (of the startup line: of its record) leaves a
// quote open, which the JVM refuses, all of it is masked.
func properties(s string, urls []span) ([]span, byte) {
	recs := startupRecords(s)
	var spans []span
	var pending byte
	// quote is the quote open at i, as a line reads from its start: a
	// quote that closes one does not start an option.
	// Quotes in the userinfo of URLs (urls, which Text removes) do not
	// count, so that the text Text returns reads the same.
	var quote byte
	skip := 0
	// failed holds where the options that failed went on after their
	// leading quotes: one that starts in the same run of quotes and gets
	// there in the same state fails too, so a long run is read once.
	failed := map[prefixKey]bool{}
	for i := 0; i < len(s); i++ {
		c := s[i]
		before := quote
		closes := quote != 0 && c == quote
		switch {
		case slices.ContainsFunc(urls, func(u span) bool { return u.start <= i && i < u.end }):
			continue
		case (c == '\n' || c == '\r') && !inRecord(recs, i):
			quote = 0
		case closes:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		}
		// A quote may open an option after a word too (x"-Dp.password=v").
		if i < skip || closes || c != '-' && c != '"' && c != '\'' || c == '-' && i > 0 && wordByte(s[i-1]) {
			continue
		}
		sp, next, open, ok := property(s, i, before, inRecord(recs, i), failed)
		if !ok {
			continue
		}
		if sp.end > sp.start {
			spans = append(spans, sp)
		}
		if open != 0 {
			pending = open
		}
		skip = next
	}
	return spans, pending
}

// startupMarkers start the line the JVM prints with the options it picked
// up from these variables.
var startupMarkers = []string{"Picked up JAVA_TOOL_OPTIONS:", "Picked up JDK_JAVA_OPTIONS:", "Picked up _JAVA_OPTIONS:"}

// startupRecords are the parts of s that the JVM printed as the options it
// picked up: from a marker to the end of its line, and on over the lines
// that follow while a quote is open or while they hold an option (see
// optionLine): the JVM splits the variable at any whitespace, line breaks
// too, and prints it as it is. The last record runs to the end of s when
// its last line ends; what follows may still be part of it.
func startupRecords(s string) [][2]int {
	recs, _ := scanRecords(s)
	return recs
}

// scanRecords is startupRecords, and the quote open at the end of s in the
// last record, when it runs to the end.
func scanRecords(s string) (recs [][2]int, open byte) {
	for i := 0; i < len(s); {
		m := -1
		for _, v := range startupMarkers {
			if j := strings.Index(s[i:], v); j >= 0 && (m < 0 || i+j < m) {
				m = i + j
			}
		}
		if m < 0 {
			break
		}
		var quote byte
		k := m
		for ; k < len(s); k++ {
			c := s[k]
			if c == '\n' || c == '\r' {
				if quote != 0 {
					continue
				}
				// Lines of whitespace alone go on with the record: the JVM
				// skips them.
				next := k + 1
				for next < len(s) && space(s[next]) {
					next++
				}
				if next < len(s) && !optionLine(s[next:]) {
					break
				}
				k = next - 1
				continue
			}
			switch {
			case quote != 0 && c == quote:
				quote = 0
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
			}
		}
		recs = append(recs, [2]int{m, k})
		i = max(k, m+1)
		open = 0
		if k == len(s) {
			open = quote
		}
	}
	return recs, open
}

// optionLine reports whether line, up to its end, holds an option: it
// starts with - or a quote and -, after leading whitespace, or a later word
// is an option (optionWord). The JVM reads every word of the variable, and
// one that is no option does not stop it with -XX:+IgnoreUnrecognizedVMOptions
// (foo -Dp.password=v on a line of its own, checked with JDK 21 and 25).
// A message the JVM or the build tool prints next is no such line, though
// it may name an option (WARNING: Use --enable-native-access=... , [info]
// ...): one that starts with [ or has a level such as warning: or Error:
// before the option (messageLevel) is not read as part of the record, so
// an apostrophe in it holds back no output.
func optionLine(line string) bool {
	line = strings.TrimLeft(line, " \t\f\v")
	if strings.HasPrefix(line, "-") || len(line) > 1 && (line[0] == '"' || line[0] == '\'') && line[1] == '-' {
		return true
	}
	if strings.HasPrefix(line, "[") {
		return false
	}
	// start says that the word has had nothing but quotes so far.
	start := true
	var quote byte
	for i := 0; i < len(line) && line[i] != '\n' && line[i] != '\r'; i++ {
		c := line[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote == 0 && space(c):
			start = true
		case start && c == '-' && optionWord(line[i+1:]):
			return !messageLevel(line[:i])
		default:
			start = false
		}
	}
	return false
}

// messageLevel reports whether s holds a word that names the level of a
// message, then ": " (OpenJDK 64-Bit Server VM warning: , WARNING: ,
// Error: ): any other word before a colon may be a word of the variable.
func messageLevel(s string) bool {
	for {
		i := strings.Index(s, ": ")
		if i < 0 {
			return false
		}
		word := strings.ToLower(s[strings.LastIndexAny(s[:i], " \t\f\v")+1 : i])
		if slices.Contains([]string{"warning", "warn", "error", "note", "info", "severe", "fatal", "debug", "trace", "caution"}, word) {
			return true
		}
		s = s[i+2:]
	}
}

// optionWord reports whether rest, which follows the - that starts a word,
// makes it an option, as the JVM drops quotes: a letter (-D, -X, -ea), or -
// and a letter (--add-opens); not a word such as --- or -1.
func optionWord(rest string) bool {
	var b []byte
	for i := 0; i < len(rest) && len(b) < 2; i++ {
		if c := rest[i]; c != '"' && c != '\'' {
			b = append(b, c)
		}
	}
	letter := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
	return len(b) > 0 && letter(b[0]) || len(b) > 1 && b[0] == '-' && letter(b[1])
}

// inRecord reports whether position i of s is in one of recs.
func inRecord(recs [][2]int, i int) bool {
	return slices.ContainsFunc(recs, func(r [2]int) bool { return r[0] <= i && i < r[1] })
}

// openRecord reports whether the last startup record of s runs to its end,
// so that the lines that follow may still belong to it.
func openRecord(s string) bool {
	recs := startupRecords(s)
	return len(recs) > 0 && recs[len(recs)-1][1] == len(s)
}

// prefixKey is where an option goes on after its leading quotes, in which
// quote, and whether it is in a startup record.
type prefixKey struct {
	at    int
	quote byte
	jvm   bool
}

// property reads the option that may start at st, inside quote (0 for
// none); jvm tells that st is in a startup record (startupRecords). ok is
// false when it is not a password-like -D option; else sp is its value (or more, see
// properties), next where the scan goes on, and open the quote s ends
// inside, if it ends inside the value of a startup line. failed holds the
// prefixKeys of options that were not.
func property(s string, st int, quote byte, jvm bool, failed map[prefixKey]bool) (sp span, next int, open byte, ok bool) {
	// ends reports whether the option ends at s[k]: whitespace outside
	// quotes, or a line end, unless a startup line's quote goes on.
	ends := func(k int) bool {
		c := s[k]
		if c == '\n' || c == '\r' {
			return quote == 0 || !jvm
		}
		return quote == 0 && space(c)
	}
	// The prefix, -D or -J-D, without its quotes, however many.
	var prefix []byte
	var key prefixKey
	fail := func() (span, int, byte, bool) {
		if key != (prefixKey{}) {
			failed[key] = true
		}
		return span{}, 0, 0, false
	}
	k := st
	for ; k < len(s) && string(prefix) != "-D" && string(prefix) != "-J-D"; k++ {
		if ends(k) {
			return fail()
		}
		switch c := s[k]; {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		default:
			if len(prefix) == 0 {
				key = prefixKey{k + 1, quote, jvm}
				if failed[key] {
					return span{}, 0, 0, false
				}
			}
			prefix = append(prefix, c)
			if !strings.HasPrefix("-D", string(prefix)) && !strings.HasPrefix("-J-D", string(prefix)) {
				return fail()
			}
		}
	}
	if string(prefix) != "-D" && string(prefix) != "-J-D" {
		return fail()
	}
	// The name, up to the first = outside or inside quotes.
	var name []byte
	for ; ; k++ {
		if k == len(s) || ends(k) {
			return fail()
		}
		c := s[k]
		if c == '=' {
			break
		}
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		default:
			name = append(name, c)
		}
	}
	if !secretName(string(name)) {
		return fail()
	}

	start := k + 1
	// opened is the quote open at the =, which closed tells has closed.
	opened, closed := quote, false
	listEnd := false
	for k = start; k < len(s) && !ends(k); k++ {
		c := s[k]
		if quote == 0 {
			if c == '"' || c == '\'' {
				quote = c
			}
			continue
		}
		if c != quote || s[k-1] == '\\' {
			continue
		}
		quote = 0
		if opened != 0 && !closed {
			closed = true
			// An element of a list ends at its closing quote.
			if !jvm && !strings.ContainsAny(s[start:k], "\"'") && listNext(s, k+1, opened) {
				listEnd = true
				break
			}
		}
	}
	end := k
	if quote != 0 {
		// The line, or the startup line's record, ends inside a quote.
		return span{start: start, end: end, mask: true}, end, openAt(jvm && end == len(s), quote), true
	}
	// The quote that opened the option and closes it stays after the mask.
	suffix := ""
	if !listEnd && closed {
		if s[end-1] == opened {
			end--
		} else {
			suffix = string(opened)
		}
	}
	// The rest of the line, or of the record, leaves a quote open: the
	// option string is not one the JVM reads, so where the value ends is
	// unsure.
	if listEnd {
		k++
	}
	rest := k
	for ; rest < len(s); rest++ {
		c := s[rest]
		if (c == '\n' || c == '\r') && (quote == 0 || !jvm) {
			break
		}
		switch {
		case quote != 0 && c == quote && s[rest-1] != '\\':
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		}
	}
	if quote != 0 {
		return span{start: start, end: rest, mask: true}, rest, openAt(jvm && rest == len(s), quote), true
	}
	if closed && !listEnd && rest > k && !optionNext(s, k) {
		// "-Dp.password="a b or "-Dp.password=a" "b": a quote opened the
		// option and what follows it is no option, which the JVM refuses;
		// the writer may have meant it as part of the value, so the rest
		// of the line is masked, and the quote closed after the mask.
		return span{start: start, end: rest, mask: true, suffix: string(opened)}, rest, 0, true
	}
	return span{start: start, end: end, mask: true, suffix: suffix}, k, 0, true
}

// listNext reports whether position j of s, after the closing quote of
// an option, ends an element of a list: , or ; before another element in
// the same quote, or another option, or closing brackets before the end of
// the line, , or ;.
func listNext(s string, j int, quote byte) bool {
	closers := j
	for j < len(s) && strings.IndexByte(")]}", s[j]) >= 0 {
		j++
	}
	if j < len(s) && (s[j] == ',' || s[j] == ';') {
		next := j + 1
		for next < len(s) && (s[next] == ' ' || s[next] == '\t') {
			next++
		}
		return next < len(s) && s[next] == quote || optionNext(s, j+1)
	}
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	return j > closers && (j == len(s) || s[j] == '\n' || s[j] == '\r')
}

// optionNext reports whether what follows position k of s, after
// whitespace, is the end of the line or another JVM option, quoted or not
// (jvmOptions).
func optionNext(s string, k int) bool {
	for k < len(s) && (s[k] == ' ' || s[k] == '\t' || s[k] == '\f' || s[k] == '\v') {
		k++
	}
	if k == len(s) || s[k] == '\n' || s[k] == '\r' {
		return true
	}
	if s[k] == '"' || s[k] == '\'' {
		k++
	}
	return strings.HasPrefix(s[k:], "-") && slices.ContainsFunc(jvmOptions, func(o string) bool { return strings.HasPrefix(s[k+1:], o) })
}

// jvmOptions start the options that JAVA_TOOL_OPTIONS and the like may hold,
// after their -: system properties, -X and -XX, agents, assertions, the
// launcher's -J, and the long options (--add-opens and the like). Anything
// else after a quoted -D option is not read as an option.
var jvmOptions = []string{"D", "X", "J", "-", "javaagent:", "agentlib:", "agentpath:", "ea", "da", "esa", "dsa",
	"enableassertions", "disableassertions", "enablesystemassertions", "disablesystemassertions",
	"verbose", "server", "client", "cp", "classpath", "showversion", "splash:"}

// openAt is quote when s ends inside it, else 0.
func openAt(ends bool, quote byte) byte {
	if ends {
		return quote
	}
	return 0
}

// SecretName reports whether the system property name looks like it holds
// a password or a token, so that jvmup masks the value of a -D option of
// that name (secretName).
func SecretName(name string) bool { return secretName(name) }

// secretName reports whether the system property name looks like it holds
// a password or a token: it holds password, passwd, passphrase, secret,
// token or apikey, in any case and with any - _ . between the words.
func secretName(name string) bool {
	n := strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(name))
	for _, w := range []string{"password", "passwd", "passphrase", "secret", "token", "apikey"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// wordByte reports whether c can be part of a word or option name, so
// that a -D after it does not start an option.
func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c >= 0x80
}

// space reports whether c is ASCII whitespace.
func space(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
