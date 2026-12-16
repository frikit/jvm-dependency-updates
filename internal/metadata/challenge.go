package metadata

import "strings"

// challenge is one authentication challenge of a WWW-Authenticate or
// Proxy-Authenticate header: its scheme (lower case) and either a token68
// or parameters (names in lower case, values unquoted).
type challenge struct {
	scheme  string
	token68 string
	params  map[string]string
	// malformed is set for a parameter given twice or a quoted string
	// without its end: such a challenge selects no credentials.
	malformed bool
}

// parseChallenges reads the challenges of header values as RFC 9110
// (section 11.3) writes them: a header may hold several, separated by
// commas, and a parameter value is a token or a quoted string, so that the
// parameters of one challenge are never read as another's.
func parseChallenges(values []string) []challenge {
	var out []challenge
	for _, v := range values {
		p := challengeParser{s: v}
		for {
			p.skip(", \t")
			if p.i >= len(p.s) {
				break
			}
			scheme := p.token()
			if scheme == "" {
				// Not a challenge: skip to the next comma.
				p.i++
				p.until(',')
				continue
			}
			c := challenge{scheme: strings.ToLower(scheme), params: map[string]string{}}
			p.skip(" \t")
			if p.i < len(p.s) && p.s[p.i] != ',' {
				if name, value, ok := p.param(); ok {
					c.set(name, value, p.unterminated)
					for {
						save := p.i
						p.skip(" \t")
						if p.i >= len(p.s) || p.s[p.i] != ',' {
							p.i = save
							break
						}
						p.skip(", \t")
						name, value, ok := p.param()
						if !ok {
							if p.missingValue() {
								// name= without a value: a parameter, not
								// another challenge, whose scheme would be
								// followed by a space, a comma or the end.
								c.malformed = true
								p.until(',')
								continue
							}
							p.i = save
							break
						}
						c.set(name, value, p.unterminated)
					}
				} else {
					c.token68 = strings.TrimSpace(p.until(','))
				}
			}
			out = append(out, c)
		}
	}
	return out
}

// set adds a parameter; a name given twice, in any case, or a value
// without its closing quote makes the challenge malformed.
func (c *challenge) set(name, value string, unterminated bool) {
	name = strings.ToLower(name)
	if _, twice := c.params[name]; twice || unterminated {
		c.malformed = true
	}
	c.params[name] = value
}

type challengeParser struct {
	s string
	i int
	// unterminated is set when the last quoted string had no end.
	unterminated bool
}

func (p *challengeParser) skip(chars string) {
	for p.i < len(p.s) && strings.IndexByte(chars, p.s[p.i]) >= 0 {
		p.i++
	}
}

// until returns the text up to the next c, which it leaves unread.
func (p *challengeParser) until(c byte) string {
	start := p.i
	for p.i < len(p.s) && p.s[p.i] != c {
		p.i++
	}
	return p.s[start:p.i]
}

// token reads an RFC 9110 token.
func (p *challengeParser) token() string {
	start := p.i
	for p.i < len(p.s) && isTokenChar(p.s[p.i]) {
		p.i++
	}
	return p.s[start:p.i]
}

// param reads name BWS "=" BWS (token / quoted-string); on failure it reads
// nothing.
func (p *challengeParser) param() (name, value string, ok bool) {
	start := p.i
	name = p.token()
	p.skip(" \t")
	if name == "" || p.i >= len(p.s) || p.s[p.i] != '=' {
		p.i = start
		return "", "", false
	}
	p.i++
	p.skip(" \t")
	if p.i >= len(p.s) || p.s[p.i] == ',' || p.s[p.i] == '=' {
		// token68 padding (abc==), not a parameter.
		p.i = start
		return "", "", false
	}
	p.unterminated = false
	if p.s[p.i] != '"' {
		return name, p.token(), true
	}
	p.i++
	var b strings.Builder
	for p.i < len(p.s) && p.s[p.i] != '"' {
		if p.s[p.i] == '\\' && p.i+1 < len(p.s) {
			p.i++
		}
		b.WriteByte(p.s[p.i])
		p.i++
	}
	p.unterminated = p.i >= len(p.s)
	p.i++ // the closing quote, if any
	return name, b.String(), true
}

// missingValue reports whether the input reads token BWS "=" and then
// nothing, a comma or another "=": a parameter without its value. It
// reads nothing.
func (p *challengeParser) missingValue() bool {
	start := p.i
	defer func() { p.i = start }()
	if p.token() == "" {
		return false
	}
	p.skip(" \t")
	return p.i < len(p.s) && p.s[p.i] == '='
}

func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// firstBasic returns the first Basic challenge of the header values, whose
// realm and charset parameters are its own; a malformed one counts as
// none.
func firstBasic(values []string) (challenge, bool) {
	return firstScheme(values, "basic")
}

// firstScheme returns the first well-formed challenge of scheme (lower
// case).
func firstScheme(values []string, scheme string) (challenge, bool) {
	for _, c := range parseChallenges(values) {
		if c.scheme == scheme {
			if c.malformed {
				return challenge{}, false
			}
			return c, true
		}
	}
	return challenge{}, false
}

// httpClientDigest reports whether Apache HttpClient 4.5 can answer the
// Digest challenge c for a GET: its qop, if any, lists auth, and Java has a
// digest for its algorithm (MD5 by default; MD5-sess as MD5). Otherwise it
// tries the next scheme (DigestScheme.createDigestHeader,
// HttpAuthenticator.generateAuthResponse).
func httpClientDigest(c challenge) bool {
	if qop, ok := c.params["qop"]; ok {
		auth := false
		for v := range strings.SplitSeq(qop, ",") {
			auth = auth || strings.EqualFold(strings.TrimSpace(v), "auth")
		}
		if !auth {
			return false
		}
	}
	alg, ok := c.params["algorithm"]
	if !ok {
		return true
	}
	switch strings.ToUpper(alg) {
	case "MD5", "MD5-SESS", "MD2", "SHA", "SHA-1", "SHA-224", "SHA-256", "SHA-384", "SHA-512":
		return true
	}
	return false
}

// offers reports whether the header values hold a challenge of scheme
// (lower case).
func offers(values []string, scheme string) bool {
	for _, c := range parseChallenges(values) {
		if c.scheme == scheme {
			return true
		}
	}
	return false
}
