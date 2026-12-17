package metadata

import "strings"

// Challenge is one authentication challenge of a WWW-Authenticate or
// Proxy-Authenticate header field, as RFC 9110 (section 11.3) writes it:
// its scheme and either a token68 or parameters. It is the one parser of
// those headers in jvmup; read them with ParseChallenges. What a client
// reads differently is a rule on top of its result (firstBasic for the
// strict reading, httpClientChallenges for Apache HttpClient 4.5, jdkBasic
// for the JDK's HttpClient).
type Challenge struct {
	// Scheme is the auth-scheme in lower case.
	Scheme string
	// Token68 is the token68 after the scheme, as written; "" when the
	// challenge has parameters or nothing.
	Token68 string
	// Params are the auth-params: names in lower case, values unquoted
	// (quoted-pairs resolved). Never nil.
	Params map[string]string
	// Malformed is set when the challenge does not follow the grammar: a
	// parameter given twice (in any case), a parameter without its value,
	// a quoted string without its end, bytes after a value other than a
	// comma, or a comma followed by neither a parameter nor a challenge. A malformed challenge
	// must select no credentials. Except for a parameter given twice, the
	// rest of its header field is not read.
	Malformed bool
	// Lead is set for the challenge that starts its header field: the
	// only one some clients read (Apache HttpClient 4.5 indexes each field
	// by its first scheme).
	Lead bool
}

// ParseChallenges reads the challenges of the values of WWW-Authenticate
// or Proxy-Authenticate header fields (one value per field), strictly as
// RFC 9110 (section 11.3) writes them:
//
//	challenge  = auth-scheme [ 1*SP ( token68 / #auth-param ) ]
//	auth-param = token BWS "=" BWS ( token / quoted-string )
//
// A field may hold several challenges, separated by commas, and empty list
// elements; a parameter value is a token or a quoted string, so that the
// parameters of one challenge are never read as another's. At the first
// byte the grammar does not allow, the challenge being read is Malformed
// and the rest of the field is dropped. The challenges come in the order
// of the fields and, within a field, as written.
func ParseChallenges(values []string) []Challenge {
	var out []Challenge
	for _, v := range values {
		out = append(out, parseField(v)...)
	}
	return out
}

func parseField(v string) []Challenge {
	cs, _ := scanField(v)
	return cs
}

// scanField reads the challenges of one header field, and their schemes
// as written, for messages.
func scanField(v string) (out []Challenge, names []string) {
	p := challengeParser{s: v}
	for lead := true; ; lead = false {
		p.skip(", \t")
		if p.end() {
			return out, names
		}
		scheme := p.token()
		if scheme == "" {
			// Neither a challenge nor a parameter of the one before.
			if len(out) > 0 {
				out[len(out)-1].Malformed = true
			}
			return out, names
		}
		names = append(names, scheme)
		c := Challenge{Scheme: strings.ToLower(scheme), Params: map[string]string{}, Lead: lead}
		spaces := p.skip(" ")
		p.skip("\t")
		if p.end() || p.peek() == ',' {
			out = append(out, c)
			continue
		}
		if spaces == 0 {
			c.Malformed = true
			return append(out, c), names
		}
		if t, ok := p.token68(); ok {
			c.Token68 = t
			out = append(out, c)
			continue
		}
		// One or more parameters, each followed by the end, or by a comma
		// and then another parameter or the next challenge.
		for {
			name, value, ok := p.param()
			if !ok {
				c.Malformed = true
				return append(out, c), names
			}
			key := strings.ToLower(name)
			if _, twice := c.Params[key]; twice {
				c.Malformed = true
			}
			c.Params[key] = value
			p.skip(" \t")
			if p.end() {
				return append(out, c), names
			}
			if p.peek() != ',' {
				c.Malformed = true
				return append(out, c), names
			}
			p.skip(", \t")
			if p.end() || !p.paramNext() {
				break
			}
		}
		out = append(out, c)
	}
}

type challengeParser struct {
	s string
	i int
}

func (p *challengeParser) end() bool  { return p.i >= len(p.s) }
func (p *challengeParser) peek() byte { return p.s[p.i] }

// skip reads the bytes of chars and returns how many it read.
func (p *challengeParser) skip(chars string) int {
	start := p.i
	for p.i < len(p.s) && strings.IndexByte(chars, p.s[p.i]) >= 0 {
		p.i++
	}
	return p.i - start
}

// token reads an RFC 9110 token.
func (p *challengeParser) token() string {
	start := p.i
	for p.i < len(p.s) && isTokenChar(p.s[p.i]) {
		p.i++
	}
	return p.s[start:p.i]
}

// token68 reads a token68 that the end of the field or a comma follows,
// after optional white space; otherwise it reads nothing.
func (p *challengeParser) token68() (string, bool) {
	start := p.i
	for p.i < len(p.s) && (isAlnum(p.s[p.i]) || strings.IndexByte("-._~+/", p.s[p.i]) >= 0) {
		p.i++
	}
	if p.i == start {
		return "", false
	}
	p.skip("=")
	t := p.s[start:p.i]
	p.skip(" \t")
	if p.end() || p.peek() == ',' {
		return t, true
	}
	p.i = start
	return "", false
}

// paramNext reports whether an auth-param (token BWS "=") starts here, not
// the next challenge. It reads nothing.
func (p *challengeParser) paramNext() bool {
	start := p.i
	defer func() { p.i = start }()
	if p.token() == "" {
		return false
	}
	p.skip(" \t")
	return !p.end() && p.peek() == '='
}

// param reads token BWS "=" BWS ( token / quoted-string ).
func (p *challengeParser) param() (name, value string, ok bool) {
	name = p.token()
	p.skip(" \t")
	if name == "" || p.end() || p.peek() != '=' {
		return "", "", false
	}
	p.i++
	p.skip(" \t")
	if p.end() {
		return "", "", false
	}
	if p.peek() != '"' {
		value = p.token()
		return name, value, value != ""
	}
	p.i++
	var b strings.Builder
	for p.i < len(p.s) && p.s[p.i] != '"' {
		if p.s[p.i] == '\\' {
			p.i++
			if p.i >= len(p.s) {
				break
			}
		}
		b.WriteByte(p.s[p.i])
		p.i++
	}
	if p.end() {
		return name, b.String(), false
	}
	p.i++ // the closing quote
	return name, b.String(), true
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isTokenChar(c byte) bool {
	return isAlnum(c) || strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// firstBasic returns the first Basic challenge of the header values, whose
// realm and charset parameters are its own; a malformed one counts as
// none.
func firstBasic(values []string) (Challenge, bool) {
	return firstScheme(values, "basic")
}

// firstScheme returns the first well-formed challenge of scheme (lower
// case).
func firstScheme(values []string, scheme string) (Challenge, bool) {
	for _, c := range ParseChallenges(values) {
		if c.Scheme == scheme {
			if c.Malformed {
				return Challenge{}, false
			}
			return c, true
		}
	}
	return Challenge{}, false
}

// httpClientDigest reports whether Apache HttpClient 4.5 can answer the
// Digest challenge c for a GET: its qop, if any, lists auth, and Java has a
// digest for its algorithm (MD5 by default; MD5-sess as MD5). Otherwise it
// tries the next scheme (DigestScheme.createDigestHeader,
// HttpAuthenticator.generateAuthResponse).
func httpClientDigest(c Challenge) bool {
	// DigestScheme.authenticate: "missing realm/nonce in challenge".
	if _, ok := c.Params["realm"]; !ok {
		return false
	}
	if _, ok := c.Params["nonce"]; !ok {
		return false
	}
	if qop, ok := c.Params["qop"]; ok {
		auth := false
		for v := range strings.SplitSeq(qop, ",") {
			auth = auth || strings.EqualFold(strings.TrimSpace(v), "auth")
		}
		if !auth {
			return false
		}
	}
	alg, ok := c.Params["algorithm"]
	if !ok {
		return true
	}
	switch strings.ToUpper(alg) {
	case "MD5", "MD5-SESS", "MD2", "SHA", "SHA-1", "SHA-224", "SHA-256", "SHA-384", "SHA-512":
		return true
	}
	return false
}

// httpClientChallenges returns the challenges Apache HttpClient 4.5 reads,
// by lower-case scheme: for each header field only the challenge that
// starts it, keyed by the field's text up to the first white space, a
// later field replacing an earlier one of the same scheme
// (AuthenticationStrategyImpl.getChallenges). A field whose leading
// challenge is malformed counts with it.
func httpClientChallenges(values []string) map[string]Challenge {
	out := map[string]Challenge{}
	for _, v := range values {
		key := strings.ToLower(strings.TrimLeft(v, " \t"))
		if i := strings.IndexAny(key, " \t"); i >= 0 {
			key = key[:i]
		}
		cs := parseField(v)
		if len(cs) == 0 || cs[0].Scheme != key {
			// A key such as "basic," that names no scheme HttpClient knows.
			continue
		}
		out[key] = cs[0]
	}
	return out
}

// schemeNames returns the auth-schemes of the header values as written,
// each once (case ignored), for messages.
func schemeNames(values []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		_, names := scanField(v)
		for _, n := range names {
			if k := strings.ToLower(n); !seen[k] {
				seen[k] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// jdkBasic reads the challenges of a 401 or 407 as the JDK's HttpClient
// (java.net.http) does (AuthenticationFilter.response in JDK 21 and 25):
// it answers the first header field whose first key (HeaderParser) is
// Basic, so a Basic challenge after another one in its field is not read.
// It answers in UTF-8 when that field has a key charset, anywhere in it
// (a Digest challenge's too), whose value is UTF-8; a charset with spaces
// around its '=' is no charset. Over HTTP/1.1 its header parser
// (Http1HeaderParser) turns each tab into a space; over HTTP/2 (h2) a tab
// stays, so "Basic<tab>realm=r" has no key Basic. Observed with JDK
// 21.0.13 and 25 through a logging repository, over HTTP/1.1 and HTTP/2
// (#74).
func jdkBasic(values []string, h2 bool) (ok, utf8 bool) {
	for _, v := range values {
		if !h2 {
			v = strings.ReplaceAll(v, "\t", " ")
		}
		h := parseJDKHeader(v)
		if k, ok := h.key(0); !ok || !isBasicKey(k) {
			continue
		}
		cs, ok := h.value("charset")
		return true, ok && asciiEqualFold(cs, "UTF-8")
	}
	return false, false
}

// isBasicKey reports whether a key of the JDK's HeaderParser is Basic
// (equalsIgnoreCase). Five bytes: the JDK reads each byte of a header as
// one character (ISO-8859-1), and Java folds no other one of those to
// these letters.
func isBasicKey(k string) bool { return asciiEqualFold(k, "basic") }

// asciiEqualFold is Java's equalsIgnoreCase for a string of ISO-8859-1
// characters, one per byte, against an ASCII one: bytes above 0x7F never
// match an ASCII letter.
func asciiEqualFold(s, ascii string) bool {
	if len(s) != len(ascii) {
		return false
	}
	for i := 0; i < len(s); i++ {
		a, b := s[i], ascii[i]
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// jdkHeader is a header field as the JDK's sun.net.www.HeaderParser reads
// it (JDK 21 and 25, the same code): a table of keys and values, the keys
// in lower case. It is not RFC 9110's grammar: a key ends at a space, a
// comma or an '=', a value at a space or a comma, or at the quote that
// ends it; a quote without its end runs to the end of the field; a quoted
// string without a key before it is a value without a key. The JDK's
// HttpClient (jdkBasic) and HttpURLConnection (urlConnChallenges) read
// challenges with it.
type jdkHeader struct {
	// rows are the keys and values; one row past n may hold a key read
	// before an '=' at the end ("Basic="), which key(0) and value see.
	rows []jdkRow
	n    int
}

type jdkRow struct {
	key, value       string
	hasKey, hasValue bool
}

// parseJDKHeader is HeaderParser.parse, step for step.
func parseJDKHeader(raw string) jdkHeader {
	// String.trim.
	s := strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' })
	var tab []jdkRow
	row := func(i int) *jdkRow {
		for len(tab) <= i {
			tab = append(tab, jdkRow{})
		}
		return &tab[i]
	}
	setKey := func(i int, k string) { r := row(i); r.key, r.hasKey = latin1Lower(k), true }
	setValue := func(i int, v string) { r := row(i); r.value, r.hasValue = v, true }
	skip := func(end int) int {
		for end < len(s) && (s[end] == ' ' || s[end] == ',') {
			end++
		}
		return end
	}
	beg, end, i := 0, 0, 0
	inKey, inQuote := true, false
	for end < len(s) {
		c := s[end]
		switch {
		case c == '=' && !inQuote:
			setKey(i, s[beg:end])
			inKey = false
			end++
			beg = end
		case c == '"':
			if inQuote {
				setValue(i, s[beg:end])
				i++
				inQuote = false
				end = skip(end + 1)
				inKey = true
				beg = end
			} else {
				inQuote = true
				end++
				beg = end
			}
		case c == ' ' || c == ',':
			if inQuote {
				end++
				continue
			}
			if inKey {
				setKey(i, s[beg:end])
			} else {
				setValue(i, s[beg:end])
			}
			i++
			end = skip(end)
			inKey = true
			beg = end
		default:
			end++
		}
	}
	// The last key or value, if any.
	end--
	switch {
	case end > beg:
		switch {
		case inKey:
			setKey(i, s[beg:end+1])
		case s[end] == '"':
			setValue(i, s[beg:end])
		default:
			setValue(i, s[beg:end+1])
		}
		i++
	case end == beg:
		switch {
		case inKey:
			setKey(i, s[end:end+1])
		case s[end] == '"' && end > 0:
			setValue(i, s[end-1:end])
		default:
			setValue(i, s[end:end+1])
		}
		i++
	}
	return jdkHeader{rows: tab, n: i}
}

// latin1Lower is Java's toLowerCase(Locale.ROOT) for a string of
// ISO-8859-1 characters, one per byte.
func latin1Lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' || 0xC0 <= c && c <= 0xDE && c != 0xD7 {
			b[i] = c + 0x20
		}
	}
	return string(b)
}

// key is findKey(i).
func (h jdkHeader) key(i int) (string, bool) {
	if i < 0 || i >= len(h.rows) || !h.rows[i].hasKey {
		return "", false
	}
	return h.rows[i].key, true
}

// value is findValue(name): the value of the first row with that key,
// looking no further than a row without a key.
func (h jdkHeader) value(name string) (string, bool) {
	name = latin1Lower(name)
	for _, r := range h.rows {
		if !r.hasKey {
			return "", false
		}
		if r.key == name {
			return r.value, r.hasValue
		}
	}
	return "", false
}

// sub is subsequence(start, end); ok is false where it throws
// IllegalArgumentException.
func (h jdkHeader) sub(start, end int) (jdkHeader, bool) {
	if start == 0 && end == h.n {
		return h, true
	}
	if start < 0 || start >= end || end > h.n {
		return jdkHeader{}, false
	}
	return jdkHeader{rows: h.rows[start:end:end], n: end - start}, true
}

// urlConnChallenge is the challenge of a 401 or 407 that the JDK's
// HttpURLConnection answers, as its AuthenticationHeader picks it.
type urlConnChallenge struct {
	// scheme is the scheme it answers, in lower case: "digest", "ntlm" or
	// "basic"; "" for none.
	scheme string
	// params are that challenge's keys and values.
	params jdkHeader
	// basic is the Basic challenge it read, answered or not; hasBasic
	// says there is one.
	basic    jdkHeader
	hasBasic bool
}

// urlConnChallenges reads the challenges of a 401 or 407 (the values of
// its WWW-Authenticate or Proxy-Authenticate fields) as the JDK's
// HttpURLConnection does (JDK 21 and 25), over which Ivy (in Ant, Groovy
// Grape and sbt) and coursier's proxy Authenticator read: its header
// parser (MessageHeader) turns each tab into a space; AuthenticationHeader
// reads each field with HeaderParser, starts a challenge at each key
// without a value, and keeps the last challenge of each scheme, across
// fields and within one; then it answers Digest, else NTLM, else Basic
// (Negotiate and Kerberos only with a Kerberos login, which jvmup does not
// model). A field with no key without a value (empty, or realm="x") makes
// it throw, and the request fails: nothing is answered. The realm and
// charset are those of the challenge it answers. Observed with JDK
// 21.0.13 and 25 through a logging repository, and with Groovy 6.0.1
// (Ivy) (#74).
func urlConnChallenges(values []string) urlConnChallenge {
	schemes := map[string]jdkHeader{}
	put := func(h jdkHeader) {
		k, _ := h.key(0)
		schemes[k] = h
	}
	for _, v := range values {
		h := parseJDKHeader(strings.ReplaceAll(v, "\t", " "))
		last, i := -1, 0
		for ; i < h.n; i++ {
			if h.rows[i].hasValue {
				continue
			}
			if last != -1 {
				sub, _ := h.sub(last, i)
				put(sub)
			}
			last = i
		}
		sub, ok := h.sub(last, i)
		if !ok {
			return urlConnChallenge{}
		}
		put(sub)
	}
	out := urlConnChallenge{}
	out.basic, out.hasBasic = schemes["basic"]
	for _, s := range []string{"digest", "ntlm", "basic"} {
		if h, ok := schemes[s]; ok {
			out.scheme, out.params = s, h
			break
		}
	}
	return out
}

// isBasic reports whether HttpURLConnection answers with Basic.
func (c urlConnChallenge) isBasic() bool { return c.scheme == "basic" }

// realm is the realm of the Basic challenge, "" for none.
func (c urlConnChallenge) realm() string {
	r, _ := c.basic.value("realm")
	return r
}

// utf8 reports whether HttpURLConnection answers with Basic in UTF-8: its
// charset is UTF-8.
func (c urlConnChallenge) utf8() bool {
	cs, ok := c.params.value("charset")
	return c.isBasic() && ok && asciiEqualFold(cs, "UTF-8")
}

// coursierRealm returns the realm coursier reads from the
// WWW-Authenticate fields of a 4xx (CacheUrl.realm and BasicRealm in
// coursier 2.1.24 to 2.1.27): only the last field (HttpURLConnection's
// getHeaderField, whose header parser turns a tab into a space), when it
// is Basic (any case) and one or more spaces, and of its parameters only
// those with a quoted value (\s*(\S+?)="([^"]*)"\s*(?:,|$), anywhere after
// the scheme), the first named realm (any case). So Basic realm=Corp (not
// quoted) names no realm, and neither does a Basic challenge in an earlier
// field or after another one in its field. named is false when it reads
// none; realm="" names the empty realm. Observed with scala-cli 1.20.0
// against a logging repository and the BasicRealm of coursier-cache 2.1.24,
// 2.1.26 and 2.1.27 (#74).
func coursierRealm(values []string) (realm string, named bool) {
	if len(values) == 0 {
		return "", false
	}
	v := strings.ReplaceAll(values[len(values)-1], "\t", " ")
	// (?i)^Basic +(.*)$, whole: '.' matches no line terminator, and of
	// those only U+0085 is one ISO-8859-1 character.
	if len(v) < 6 || !asciiEqualFold(v[:5], "basic") || v[5] != ' ' ||
		strings.IndexByte(v, '\n') >= 0 || strings.IndexByte(v, '\r') >= 0 || strings.IndexByte(v, 0x85) >= 0 {
		return "", false
	}
	rest := strings.TrimLeft(v[5:], " ")
	m := newCoursierParams(rest)
	for p := 0; p < len(rest); {
		name, value, end, ok := m.find(p)
		if !ok {
			return "", false
		}
		if asciiEqualFold(name, "realm") {
			return value, true
		}
		p = end
	}
	return "", false
}

// coursierParams finds the matches of coursier's parameter pattern
// \s*(\S+?)="([^"]*)"\s*(?:,|$) in s as java.util.regex's find does (the
// first start that matches, the shortest name that does), in time linear
// in s: whether a name may end at j depends on what follows j only.
type coursierParams struct {
	s string
	// nonSpace[k] and space[k] are the first index from k of a byte that
	// is not white space (\s) and of one that is, len(s) for none.
	nonSpace, space []int
	// nextEnd[k] is the first j from k where a name may end: s[j:] is
	// ="…" then white space and a comma or the end; len(s)+1 for none.
	nextEnd []int
	// quote and end are, for such a j, the closing quote and the end of
	// the match.
	quote, end []int
}

func newCoursierParams(s string) coursierParams {
	n := len(s)
	isSpace := func(c byte) bool { return strings.IndexByte(" \t\n\x0b\f\r", c) >= 0 }
	m := coursierParams{s: s, nonSpace: make([]int, n+1), space: make([]int, n+1), nextEnd: make([]int, n+2),
		quote: make([]int, n+1), end: make([]int, n+1)}
	nextQuote := make([]int, n+1)
	m.nonSpace[n], m.space[n], nextQuote[n], m.nextEnd[n+1] = n, n, n, n+1
	for k := n - 1; k >= 0; k-- {
		m.nonSpace[k], m.space[k], nextQuote[k] = k, k, k
		if isSpace(s[k]) {
			m.nonSpace[k] = m.nonSpace[k+1]
		} else {
			m.space[k] = m.space[k+1]
		}
		if s[k] != '"' {
			nextQuote[k] = nextQuote[k+1]
		}
	}
	for j := n; j >= 0; j-- {
		m.nextEnd[j] = m.nextEnd[j+1]
		if j+2 > n || s[j] != '=' || s[j+1] != '"' {
			continue
		}
		q := nextQuote[j+2]
		if q == n {
			continue
		}
		t := m.nonSpace[q+1]
		switch {
		case t == n:
			m.quote[j], m.end[j], m.nextEnd[j] = q, t, j
		case s[t] == ',':
			m.quote[j], m.end[j], m.nextEnd[j] = q, t+1, j
		}
	}
	return m
}

// find returns the first match from p.
func (m coursierParams) find(p int) (name, value string, end int, ok bool) {
	for start := p; start < len(m.s); start++ {
		i := m.nonSpace[start]
		if i == len(m.s) {
			break
		}
		// The shortest name: the first end after i, if no white space
		// comes before it.
		if j := m.nextEnd[i+1]; j <= m.space[i] && j <= len(m.s) {
			return m.s[i:j], m.s[j+2 : m.quote[j]], m.end[j], true
		}
	}
	return "", "", 0, false
}
