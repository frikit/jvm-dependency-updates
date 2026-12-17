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
// it answers the first header field whose first key is Basic, malformed or
// not, so a Basic challenge after another one in its field is not read.
// It answers in UTF-8 when the Basic challenge that starts that field is
// well formed and has charset=UTF-8. Observed with JDK 21.0.13 and 25
// through a logging repository and proxy.
func jdkBasic(values []string) (ok, utf8 bool) {
	for _, v := range values {
		// Http1HeaderParser turns a tab into a space (HTTP/1.1).
		v = strings.ReplaceAll(v, "\t", " ")
		if !jdkKeyBasic(v) {
			continue
		}
		cs := parseField(v)
		return true, len(cs) > 0 && cs[0].Scheme == "basic" && !cs[0].Malformed && strings.EqualFold(cs[0].Params["charset"], "UTF-8")
	}
	return false, false
}

// jdkKeyBasic reports whether the first key of a header field is Basic, as
// the JDK's HeaderParser.parse reads it: the field, trimmed (String.trim),
// up to its first space or comma, where each '=' before them starts the
// key anew from the text after the one before ("Basic=x=y" has the key
// x), and a quote ends it ("Basic=\"x\"" has Basic, "\"Basic\"" none).
// So ", Basic" and "(Basic" have no key Basic.
func jdkKeyBasic(v string) bool {
	s := strings.TrimFunc(v, func(r rune) bool { return r <= ' ' })
	key, set, beg := "", false, 0
	basic := func() bool {
		// Five bytes: Java lower-cases no other character to these letters.
		return set && len(key) == 5 && strings.EqualFold(key, "basic")
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '=':
			key, set, beg = s[beg:i], true, i+1
		case '"':
			return basic()
		case ' ', ',':
			if !set {
				key, set = s[beg:i], true
			}
			return basic()
		}
	}
	if !set {
		key, set = s, true
	}
	return basic()
}
