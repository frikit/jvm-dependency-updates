package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// MinSecret is the length of the shortest value that Secret takes: a
// shorter one (a password like "abc") would mask ordinary text wherever it
// appears.
const MinSecret = 6

// cutPrefix is the shortest start of a known value that Partial masks at
// the end of output cut short.
const cutPrefix = 4

// known holds the secrets jvmup knows the values of, in each form they may
// be written in (see Secret), longest first, and those it knows all but a
// version of (see SecretAround).
var known struct {
	sync.RWMutex
	forms  []string
	around []aroundForm
	// users are the forms known only as the user of a credential without a
	// password, and written as an ordinary word (Coordinate).
	users []string
}

// Secret makes Text, Partial, Writer, Values and JSON mask every
// occurrence of each value, as written and as a build tool or jvmup may
// write it: percent-encoded (in a query, a path or userinfo, or strictly,
// with upper- or lower-case hex), percent-decoded, escaped in JSON or XML,
// and in base64. A
// value that goes on across lines is also known by each of its lines.
// Values shorter than MinSecret are left out, and so are forms shorter
// than that.
func Secret(values ...string) {
	var forms []string
	for _, v := range values {
		forms = append(forms, secretForms(v)...)
		if strings.ContainsAny(v, "\r\n") {
			for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
				forms = append(forms, secretForms(line)...)
			}
		}
	}
	add(forms, "")
}

// Credentials is Secret for a password, or for a user without one (a
// token written as userinfo), and the Basic authentication of both, in
// each charset a build tool may send it in (basicCharsets). A user without a
// password that is an ordinary word is shown in the report's coordinates
// (Coordinate).
func Credentials(user, pass string) {
	if user == "" && pass == "" {
		return
	}
	// The secret: the password, or the user (a token) without one.
	if pass == "" && ordinaryWord.MatchString(user) {
		add(secretForms(user), user)
	} else if pass == "" {
		Secret(user)
	} else {
		Secret(pass)
	}
	passes := decodings(pass)
	if pass == "" {
		// Apache HttpClient sends a user without a password, as the
		// userinfo of a redirect's Location, as user:null (observed with
		// Maven 3.10.3 and Gradle 9.9.4).
		passes = append(passes, "null")
	}
	var forms []string
	for _, u := range decodings(user) {
		for _, p := range passes {
			// Both together are no ordinary word, also with a short password.
			if len(u+":"+p) < MinSecret {
				continue
			}
			for _, encode := range basicCharsets {
				forms = append(forms, base64.StdEncoding.EncodeToString(encode(u+":"+p)))
			}
		}
	}
	add(forms, "")
}

// basicCharsets encode the user and password of Basic authentication as
// the build tools do: UTF-8 (coursier, Mill, scala-cli), ISO-8859-1 with ?
// for a character above U+00FF (Maven 3.9 and later, Ivy, the JDK),
// ISO-8859-1 with ? for U+0080 to U+009F too (Gradle, Apache HttpCore), and
// US-ASCII with ? for every other character (Gradle's userinfo, the JDK's
// HttpClient over HTTP/1.1).
var basicCharsets = []func(string) []byte{
	func(s string) []byte { return []byte(s) },
	func(s string) []byte { return singleByte(s, 0xFF, false) },
	func(s string) []byte { return singleByte(s, 0xFF, true) },
	func(s string) []byte { return singleByte(s, 0x7F, false) },
}

// singleByte encodes s one byte a character, up to limit, and ? for any
// other (and for U+0080 to U+009F when c1 is set), as Java's encoders
// replace what a charset cannot hold.
func singleByte(s string, limit rune, c1 bool) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > limit || r == utf8.RuneError || c1 && r >= 0x80 && r <= 0x9F {
			r = '?'
		}
		b = append(b, byte(r))
	}
	return b
}

// ForgetSecrets forgets the values Secret and Credentials took: a run of
// jvmup starts with none.
func ForgetSecrets() {
	known.Lock()
	defer known.Unlock()
	known.forms, known.users = nil, nil
	known.around = nil
}

// A version SecretAround takes between two parts is one as Mill's launcher
// puts $MILL_VERSION in (1.0.6, 1.1.0-RC2, 0.13.0-M1-28-c9e4f1): up to
// maxLead digits, a dot and a digit, then letters, digits, dots, hyphens
// and underscores, up to maxVersion bytes in all (versionPattern); every
// version of com.lihaoyi:mill-dist and mill-main_2.13 on Maven Central is
// one. An ordinary word, which starts with a letter, is not.
const (
	maxLead    = 16
	maxVersion = 64
)

// versionPattern is the regular expression of a version: one alternative
// for each number of leading digits, so that the whole is maxVersion bytes
// at most.
var versionPattern = func() string {
	alts := make([]string, maxLead)
	for n := 1; n <= maxLead; n++ {
		alts[n-1] = fmt.Sprintf(`[0-9]{%d}\.[0-9][0-9A-Za-z._-]{0,%d}`, n, maxVersion-n-2)
	}
	return "(?:" + strings.Join(alts, "|") + ")"
}()

// IsVersion reports whether v is a version as SecretAround takes one.
func IsVersion(v string) bool {
	ends, _ := versionEnds(v, 0)
	return len(ends) > 0 && ends[len(ends)-1] == len(v)
}

// versionByte reports whether c may follow the first digit after the dot
// of a version.
func versionByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '.' || c == '-' || c == '_'
}

// versionEnds returns the ends of the versions that start at s[p:] (each
// end is an index of s), and whether s ends inside one, or right after
// one: the start of a version that output cut short broke off.
func versionEnds(s string, p int) (ends []int, cut bool) {
	i := p
	for i < len(s) && i-p < maxLead && '0' <= s[i] && s[i] <= '9' {
		i++
	}
	switch {
	case i == p:
		return nil, false
	case i == len(s):
		return nil, true
	case s[i] != '.':
		return nil, false
	}
	i++
	if i == len(s) {
		return nil, true
	}
	if s[i] < '0' || s[i] > '9' {
		return nil, false
	}
	for ; i < len(s) && i-p < maxVersion && versionByte(s[i]); i++ {
		ends = append(ends, i+1)
	}
	return ends, i == len(s)
}

// aroundForm is a form of a value SecretAround took: its parts, written in
// one form, with a version between each two.
type aroundForm struct {
	parts []string
	re    *regexp.Regexp
}

// maxLen is the length of the longest text the form matches.
func (f aroundForm) maxLen() int {
	n := (len(f.parts) - 1) * maxVersion
	for _, p := range f.parts {
		n += len(p)
	}
	return n
}

// cutAt reports whether s, the end of output cut short, is the start of
// the value: a part, a version or the next part breaks off at its end, and
// s holds cutPrefix bytes or more of the parts (a version alone is not
// the value). It follows every place a version may end at once, so that
// many versions in a row take no longer than one.
func (f aroundForm) cutAt(s string) bool {
	at := make([]bool, len(s)+1) // where the next part may start
	at[0] = true
	seen := 0 // the bytes of the parts before that part
	for k, part := range f.parts {
		after := make([]bool, len(s)+1)
		for p, ok := range at {
			if !ok {
				continue
			}
			switch rest := s[p:]; {
			case len(rest) <= len(part):
				if strings.HasPrefix(part, rest) && seen+len(rest) >= cutPrefix {
					return true
				}
			case strings.HasPrefix(rest, part):
				after[p+len(part)] = true
			}
		}
		seen += len(part)
		if k == len(f.parts)-1 {
			return false
		}
		at = make([]bool, len(s)+1)
		for p, ok := range after {
			if !ok {
				continue
			}
			ends, cut := versionEnds(s, p)
			if cut && seen >= cutPrefix {
				return true
			}
			for _, e := range ends {
				if e < len(s) {
					at[e] = true
				}
			}
		}
	}
	return false
}

// partPattern is the regular expression of part as written: a byte that
// is not UTF-8, which a pattern cannot name, is matched by any such byte.
func partPattern(part string) string {
	var b strings.Builder
	for i := 0; i < len(part); {
		r, n := utf8.DecodeRuneInString(part[i:])
		if r == utf8.RuneError && n == 1 {
			b.WriteString(`\x{FFFD}`)
		} else {
			b.WriteString(regexp.QuoteMeta(part[i : i+n]))
		}
		i += n
	}
	return b.String()
}

// SecretAround is Secret for a value of which all is known but a version:
// parts, with a version (versionPattern, up to maxVersion bytes) between each
// two, such as a -D option of mill-jvm-opts that holds $MILL_VERSION when
// the version of the Mill that runs is not known. It is masked in the
// forms Secret masks, but for base64, which hides where the version is.
// The parts together must be MinSecret long or more; each part is not
// masked on its own here.
func SecretAround(parts ...string) {
	if len(parts) < 2 {
		Secret(parts...)
		return
	}
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if n < MinSecret || placeholder.MatchString(strings.Join(parts, "0")) {
		return
	}
	var forms [][]string
	for _, w := range partDecodings(parts) {
		if known := len(strings.Join(w, "")); known < MinSecret {
			// Decoded, the parts may be shorter.
			continue
		}
		user := func(s string) string { return url.UserPassword("u", s).String()[len("u:"):] }
		for _, enc := range []func(string) string{
			func(s string) string { return s },
			url.QueryEscape, url.PathEscape, user,
			func(s string) string { return lowerHex(url.QueryEscape(s)) },
			func(s string) string { return lowerHex(url.PathEscape(s)) },
			func(s string) string { return lowerHex(user(s)) },
			func(s string) string { return jsonEscaped(s, false) },
			func(s string) string { return jsonEscaped(s, true) },
		} {
			form := make([]string, len(w))
			for i, p := range w {
				form[i] = enc(p)
			}
			forms = append(forms, form)
		}
	}
	known.Lock()
	defer known.Unlock()
	for _, form := range forms {
		if slices.ContainsFunc(known.around, func(f aroundForm) bool { return slices.Equal(f.parts, form) }) {
			continue
		}
		quoted := make([]string, len(form))
		for i, p := range form {
			quoted[i] = partPattern(p)
		}
		re, err := regexp.Compile(strings.Join(quoted, versionPattern))
		if err != nil {
			// Not expected; the error, which would quote the value, is not shown.
			continue
		}
		known.around = append(known.around, aroundForm{parts: form, re: re})
	}
}

// partDecodings are the parts as written, and each percent-decoded as a
// path and as a query (see decodings), all of them alike.
func partDecodings(parts []string) [][]string {
	out := [][]string{parts}
	for _, decode := range []func(string) (string, error){url.PathUnescape, url.QueryUnescape} {
		d := make([]string, len(parts))
		for i, p := range parts {
			v, err := decode(p)
			if err != nil {
				v = p
			}
			d[i] = v
		}
		if !slices.ContainsFunc(out, func(o []string) bool { return slices.Equal(o, d) }) {
			out = append(out, d)
		}
	}
	return out
}

// knownAround returns the forms SecretAround took.
func knownAround() []aroundForm {
	known.RLock()
	defer known.RUnlock()
	return known.around
}

// longestKnown is the length of the longest text a known value matches.
func longestKnown() int {
	n := 0
	if forms := knownForms(); len(forms) > 0 {
		n = len(forms[0])
	}
	for _, f := range knownAround() {
		n = max(n, f.maxLen())
	}
	return n
}

// add takes forms as known values; user is the one of them that is only the
// user of a credential without a password, "" for none. A form taken as a
// secret of another kind, before or after, is not in known.users.
func add(forms []string, user string) {
	known.Lock()
	defer known.Unlock()
	n := len(known.forms)
	for _, f := range forms {
		if f != user {
			known.users = slices.DeleteFunc(known.users, func(u string) bool { return u == f })
		}
		if len(f) >= MinSecret && !slices.Contains(known.forms, f) {
			known.forms = append(known.forms, f)
			if f == user {
				known.users = append(known.users, f)
			}
		}
	}
	// Each lookup registers its pair again: only a new form sorts.
	if len(known.forms) > n {
		slices.SortStableFunc(known.forms, func(a, b string) int { return len(b) - len(a) })
	}
}

// secretForms are the forms value v may be written in.
func secretForms(v string) []string {
	// A placeholder (${env.TOKEN}) is not the secret it stands for.
	if len(v) < MinSecret || placeholder.MatchString(v) {
		return nil
	}
	forms := []string{v}
	for _, w := range decodings(v) {
		if len(w) < MinSecret {
			continue
		}
		forms = append(forms, w)
		user := url.UserPassword("u", w).String()
		for _, e := range []string{url.QueryEscape(w), url.PathEscape(w), user[len("u:"):]} {
			forms = append(forms, e, lowerHex(e))
		}
		for _, keep := range percentKeeps {
			for _, space := range []string{"%20", "+"} {
				e := percentEncoded(w, keep, space)
				forms = append(forms, e, lowerHex(e))
			}
		}
		for _, r := range xmlEscapes {
			forms = append(forms, r.Replace(w))
		}
		forms = append(forms, jsonEscaped(w, false), jsonEscaped(w, true), base64.StdEncoding.EncodeToString([]byte(w)))
	}
	return forms
}

// percentKeeps are the characters besides letters and digits that the
// strict percent-encodings leave as they are: every other one escaped, the
// unreserved ones of RFC 3986, Java's URLEncoder and JavaScript's
// encodeURIComponent.
var percentKeeps = []string{"-_.", "-_.~", "-_.*", "-_.~!*'()"}

// percentEncoded is v with each byte escaped but letters, digits, those of
// keep, and the space, which is written as space.
func percentEncoded(v, keep, space string) string {
	var b strings.Builder
	for i := range len(v) {
		switch c := v[i]; {
		case c == ' ':
			b.WriteString(space)
		case c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || strings.IndexByte(keep, c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// xmlEscapes write a value in XML: as text, and as text or an attribute
// with the quotes escaped, by name or by number.
var xmlEscapes = []*strings.Replacer{
	strings.NewReplacer("&", "&amp;", "<", "&lt;"),
	strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;"),
	strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;"),
	strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;"),
	strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;"),
	strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;"),
}

var placeholder = regexp.MustCompile(`^\$\{[^{}]*\}$`)

// decodings are v, and v percent-decoded as a path and as a query, where +
// is a space.
func decodings(v string) []string {
	out := []string{v}
	if d, err := url.PathUnescape(v); err == nil && d != v {
		out = append(out, d)
	}
	if d, err := url.QueryUnescape(v); err == nil && !slices.Contains(out, d) {
		out = append(out, d)
	}
	return out
}

// lowerHex is s with the hex digits of its percent escapes in lower case.
func lowerHex(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			for j := i + 1; j <= i+2; j++ {
				if b[j] >= 'A' && b[j] <= 'F' {
					b[j] += 'a' - 'A'
				}
			}
		}
	}
	return string(b)
}

// jsonEscaped is v as encoding/json writes it in a string, without the
// quotes; html escapes <, > and & too, as json.Encoder does by default.
func jsonEscaped(v string, html bool) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(html)
	enc.Encode(v)
	s := strings.TrimSuffix(b.String(), "\n")
	return s[1 : len(s)-1]
}

// knownForms returns the known forms, longest first.
func knownForms() []string {
	known.RLock()
	defer known.RUnlock()
	return known.forms
}

// values finds the known values in s; partial also masks the start of
// one at its very end.
func values(s string, partial bool) []span {
	forms := knownForms()
	var spans []span
	for _, f := range forms {
		for i := 0; ; {
			j := strings.Index(s[i:], f)
			if j < 0 {
				break
			}
			spans = append(spans, span{start: i + j, end: i + j + len(f), mask: true})
			i += j + len(f)
		}
	}
	around := knownAround()
	for _, f := range around {
		for _, m := range f.re.FindAllStringIndex(s, -1) {
			spans = append(spans, span{start: m[0], end: m[1], mask: true})
		}
	}
	if partial {
		for _, f := range forms {
			for n := len(f) - 1; n >= cutPrefix; n-- {
				if strings.HasSuffix(s, f[:n]) {
					spans = append(spans, span{start: len(s) - n, end: len(s), mask: true})
					break
				}
			}
		}
		for _, f := range around {
			for i := max(0, len(s)-f.maxLen()); i <= len(s)-cutPrefix; i++ {
				if f.cutAt(s[i:]) {
					spans = append(spans, span{start: i, end: len(s), mask: true})
					break
				}
			}
		}
	}
	return spans
}

// Values masks the known values in s (see Secret), and nothing else: for
// text that holds no URL or option of its own, such as a report. A user
// within a part of s that Coordinate marked stays, and so do the marks
// (Shown).
func Values(s string) string {
	plain, at := unmark(s)
	if at == nil {
		return render(s, values(s, false))
	}
	users := knownUsers()
	spans := slices.DeleteFunc(values(plain, false), func(sp span) bool {
		return slices.Contains(users, plain[sp.start:sp.end]) && allMarked(at[sp.start:sp.end+1])
	})
	for i := range spans {
		spans[i].start, spans[i].end = at[spans[i].start], at[spans[i].end]
	}
	return render(s, spans)
}

// JSON masks the known values in the strings of the JSON document data,
// as encoding/json escapes them; object keys and everything outside
// strings stay as they are.
func JSON(data []byte) []byte {
	if len(knownForms()) == 0 && len(knownAround()) == 0 {
		return data
	}
	var out []byte
	last := 0
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		end := i + 1
		for end < len(data) && data[end] != '"' {
			if data[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(data) {
			break
		}
		next := end + 1
		for next < len(data) && (data[next] == ' ' || data[next] == '\t' || data[next] == '\n' || data[next] == '\r') {
			next++
		}
		if next == len(data) || data[next] != ':' {
			body := string(data[i+1 : end])
			if masked := Values(body); masked != body {
				// A value that took part of an escape takes the string.
				if !utf8.ValidString(masked) || !json.Valid([]byte(`"`+masked+`"`)) {
					masked = Mask
				}
				out = append(out, data[last:i+1]...)
				out = append(out, masked...)
				last = end
			}
		}
		i = end
	}
	return append(out, data[last:]...)
}

// JVMOptions takes the values of the password-like -D options in s, JVM
// options as JAVA_TOOL_OPTIONS or .mvn/jvm.config holds them, as Secret
// values: the JVM splits s at whitespace outside quotes and drops the
// quotes, wherever they are; -J-D is a launcher's -D.
func JVMOptions(s string) {
	var values []string
	for _, arg := range jvmWords(s) {
		arg = strings.TrimPrefix(arg, "-J")
		kv, ok := strings.CutPrefix(arg, "-D")
		if !ok {
			continue
		}
		if name, v, ok := strings.Cut(kv, "="); ok && secretName(name) {
			values = append(values, v)
		}
	}
	Secret(values...)
}

// Property takes the value of a property as a Secret value when its name
// looks like that of a password or a token (a Gradle property such as
// corpPassword, systemProp.https.proxyPassword).
func Property(name, value string) {
	if secretName(name) {
		Secret(value)
	}
}

// jvmWords splits s as the JVM splits JAVA_TOOL_OPTIONS.
func jvmWords(s string) []string {
	var words []string
	var b strings.Builder
	in := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			b.WriteByte(c)
		case c == '"' || c == '\'':
			quote, in = c, true
		case space(c):
			if in {
				words = append(words, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteByte(c)
			in = true
		}
	}
	if in {
		words = append(words, b.String())
	}
	return words
}

// Credential takes the secrets of c as Secret values: its password (its
// user, for one without a password: a token, wherever it was written),
// the values of its headers and of the credential parameters of its
// query, and the Basic authentication of the user and password.
func Credential(c model.Credential) {
	Credentials(c.Username, c.Password)
	for _, v := range c.Headers {
		Secret(authValue(v)...)
	}
	Secret(authValue(c.ExtraAuthorization)...)
	querySecrets(c.Query, 0)
}

// querySecrets takes the values of the credential parameters of query q
// as secrets; for a value that is a URL with credentials (NestedCredentials),
// the value and the secrets of that URL.
func querySecrets(q string, depth int) {
	for _, p := range strings.Split(q, "&") {
		name, v, ok := strings.Cut(p, "=")
		switch {
		case !ok:
		case CredentialParam(name):
			Secret(v)
		case depth < 4 && NestedCredentials(v):
			Secret(v)
			nestedSecrets(v, depth+1)
		}
	}
}

// nestedSecrets takes the secrets of the URL in query value v, written or
// percent-decoded: its user information and its query's credentials.
func nestedSecrets(v string, depth int) {
	for range 4 {
		if i := strings.Index(v, "://"); i >= 0 {
			if u, err := url.Parse(v[strings.LastIndexAny(v[:i], "=&?/ ")+1:]); err == nil {
				if u.User != nil {
					p, _ := u.User.Password()
					Credentials(u.User.Username(), p)
					if p == "" {
						Secret(u.User.Username())
					}
				}
				querySecrets(u.RawQuery, depth)
			}
		}
		d, err := url.QueryUnescape(v)
		if err != nil || d == v {
			return
		}
		v = d
	}
}

// authValue is a header value, and its credentials alone when it names a
// scheme (Bearer t0ken).
func authValue(v string) []string {
	out := []string{v}
	if scheme, cred, ok := strings.Cut(strings.TrimSpace(v), " "); ok && scheme != "" && !strings.Contains(scheme, "=") {
		out = append(out, strings.TrimSpace(cred))
	}
	return out
}

// ValueWriter passes output on to w a line at a time through Values: for
// jvmup's own messages, which hold the secrets of no URL or option.
type ValueWriter struct {
	mu   sync.Mutex
	w    io.Writer
	line []byte
}

// NewValueWriter returns a ValueWriter to w.
func NewValueWriter(w io.Writer) *ValueWriter { return &ValueWriter{w: w} }

// Write takes the output p; it never fails.
func (v *ValueWriter) Write(p []byte) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.line = append(v.line, p...)
	if i := bytes.LastIndexByte(v.line, '\n'); i >= 0 {
		io.WriteString(v.w, Values(string(v.line[:i+1])))
		v.line = v.line[i+1:]
	}
	if len(v.line) > lineLimit {
		// A line that goes on: what no value can reach into goes.
		keep := max(0, longestKnown()-1)
		cut := len(v.line) - keep
		// A value held whole that the cut would split goes on with the rest.
		spans := values(string(v.line), false)
		for moved := true; moved; {
			moved = false
			for _, sp := range spans {
				if sp.start < cut && cut < sp.end {
					cut, moved = sp.start, true
				}
			}
		}
		io.WriteString(v.w, Values(string(v.line[:cut])))
		v.line = v.line[cut:]
	}
	if len(v.line) == 0 {
		v.line = nil
	}
	return len(p), nil
}

// Close writes a line not ended.
func (v *ValueWriter) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	io.WriteString(v.w, Values(string(v.line)))
	v.line = nil
}
