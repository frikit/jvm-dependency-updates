package redact

import (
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
//   - the userinfo of a URL (userinfo);
//   - the value of a credential parameter in a URL's query
//     (?access_token=***, see QueryCredential);
//   - the value of a -D option whose name looks like it holds a password
//     (-Dhttps.proxyPassword=***, see secretName).
//
// All of them are found in s as it is before any is replaced, so that
// removing one cannot change where another ends.
func Text(s string) string {
	return render(s, secrets(s, false))
}

// Partial is Text for the end of output that was cut short, such as the
// last line of a build that was stopped: a URL at its very end that has no
// @ yet may be userinfo whose @ never came (https://user:tok), so all that
// follows its "://" is masked too.
func Partial(s string) string {
	return render(s, secrets(s, true))
}

// pendingQuote is the quote that s ends inside, when that is in the value
// of a password-like -D option of a JVM startup line ("Picked up
// JAVA_TOOL_OPTIONS: ..."), or 0: the JVM reads a quoted value across
// lines, so the lines that follow may still hold it.
func pendingQuote(s string) byte {
	_, q := properties(s)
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
	for _, m := range queryCredential.FindAllStringSubmatchIndex(s, -1) {
		if m[3] > m[2] {
			spans = append(spans, span{start: m[2], end: m[3], mask: true})
		}
	}
	props, _ := properties(s)
	spans = append(spans, props...)
	if partial {
		if i := trailingURL(s); i >= 0 {
			spans = append(spans, span{start: i, end: len(s), mask: true})
		}
	}
	return spans
}

// render replaces the spans of s, merging those that overlap: a merged
// span that holds a mask becomes one Mask.
func render(s string, spans []span) string {
	if len(spans) == 0 {
		return s
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var b strings.Builder
	last := 0
	for i := 0; i < len(spans); {
		cur := spans[i]
		for i++; i < len(spans) && spans[i].start < cur.end; i++ {
			if spans[i].end >= cur.end {
				cur.end, cur.suffix = spans[i].end, spans[i].suffix
			}
			cur.mask = cur.mask || spans[i].mask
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
// of s without an @ starts, or -1.
func trailingURL(s string) int {
	if m := trailingScheme.FindStringSubmatchIndex(s); m != nil && m[3] > m[2] {
		return m[2]
	}
	return -1
}

var trailingScheme = regexp.MustCompile("[A-Za-z][A-Za-z0-9+.-]*://([^\\s\"`<>@]*)$")

// credentialParams are the query parameters whose value is a credential.
var credentialParams = []string{
	"access_token", "token", "private_token", "auth", "password", "passwd", "secret", "client_secret",
	"apikey", "api_key", "api-key", "key", "sig", "signature",
	"x-amz-signature", "x-amz-security-token", "x-amz-credential", "x-goog-signature", "x-goog-credential",
}

// queryCredential matches a credential parameter of a query and its value,
// which ends at &, #, whitespace, a double quote, a backquote or an angle
// bracket.
var queryCredential = regexp.MustCompile("(?i)[?&](?:" + strings.Join(quoteAll(credentialParams), "|") + ")=([^&#\\s\"`<>]*)")

func quoteAll(words []string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = regexp.QuoteMeta(w)
	}
	return out
}

// QueryCredential reports whether a query parameter of this name, in any
// case, holds a credential (access_token, token, private_token, password,
// key, sig, signature, X-Amz-Signature and the like).
func QueryCredential(name string) bool {
	return slices.ContainsFunc(credentialParams, func(p string) bool { return strings.EqualFold(p, name) })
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
func properties(s string) ([]span, byte) {
	var spans []span
	var pending byte
	for i := 0; i < len(s); i++ {
		if c := s[i]; c != '-' && c != '"' && c != '\'' || i > 0 && wordByte(s[i-1]) {
			continue
		}
		sp, next, open, ok := property(s, i)
		if !ok {
			continue
		}
		if sp.end > sp.start {
			spans = append(spans, sp)
		}
		if open != 0 {
			pending = open
		}
		i = max(next, i+1) - 1
	}
	return spans, pending
}

// jvmLine reports whether the line of s that holds position i is a JVM
// startup line, up to i.
func jvmLine(s string, i int) bool {
	line := s[strings.LastIndexByte(s[:i], '\n')+1 : i]
	for _, v := range []string{"Picked up JAVA_TOOL_OPTIONS:", "Picked up JDK_JAVA_OPTIONS:", "Picked up _JAVA_OPTIONS:"} {
		if strings.Contains(line, v) {
			return true
		}
	}
	return false
}

// property reads the option that may start at st. ok is false when it is
// not a password-like -D option; else sp is its value (or more, see
// properties), next where the scan goes on, and open the quote s ends
// inside, if it ends inside the value of a startup line.
func property(s string, st int) (sp span, next int, open byte, ok bool) {
	jvm := jvmLine(s, st)
	var quote byte
	// ends reports whether the option ends at s[k]: whitespace outside
	// quotes, or a line end, unless a startup line's quote goes on.
	ends := func(k int) bool {
		c := s[k]
		if c == '\n' || c == '\r' {
			return quote == 0 || !jvm
		}
		return quote == 0 && space(c)
	}
	// The prefix, -D or -J-D, without its quotes.
	var prefix []byte
	k := st
	for ; k < len(s) && k-st < 16 && string(prefix) != "-D" && string(prefix) != "-J-D"; k++ {
		if ends(k) {
			return span{}, 0, 0, false
		}
		switch c := s[k]; {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		default:
			prefix = append(prefix, c)
			if !strings.HasPrefix("-D", string(prefix)) && !strings.HasPrefix("-J-D", string(prefix)) {
				return span{}, 0, 0, false
			}
		}
	}
	if string(prefix) != "-D" && string(prefix) != "-J-D" {
		return span{}, 0, 0, false
	}
	// The name, up to the first = outside or inside quotes.
	var name []byte
	for ; ; k++ {
		if k == len(s) || ends(k) || len(name) > 1024 {
			return span{}, 0, 0, false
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
		return span{}, 0, 0, false
	}
	// A name with whitespace in quotes ("-D -Dp.password=v") may hold an
	// option that the quotes did not join in the JVM's reading: the scan
	// reads the options inside it too.
	again := strings.ContainsAny(string(name), " \t\n\r\f\v")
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
			if !jvm && k+1 < len(s) && strings.IndexByte(",;)]}", s[k+1]) >= 0 {
				listEnd = true
				break
			}
		}
	}
	end := k
	if quote != 0 {
		// The line, or the startup line's record, ends inside a quote.
		return span{start: start, end: end, mask: true}, resume(again, st, end), openAt(jvm && end == len(s), quote), true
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
		return span{start: start, end: rest, mask: true}, resume(again, st, rest), openAt(jvm && rest == len(s), quote), true
	}
	return span{start: start, end: end, mask: true, suffix: suffix}, resume(again, st, k), 0, true
}

// resume is where the scan goes on after an option from st to end: at its
// end, or just after its start when again.
func resume(again bool, st, end int) int {
	if again {
		return st + 1
	}
	return end
}

// openAt is quote when s ends inside it, else 0.
func openAt(ends bool, quote byte) byte {
	if ends {
		return quote
	}
	return 0
}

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
