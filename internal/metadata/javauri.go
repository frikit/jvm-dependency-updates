package metadata

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// errJavaURI says that java.net.URI does not parse a string.
var errJavaURI = errors.New("not a java.net.URI")

// javaURIParses reports whether java.net.URI parses s, a URL as written in
// an HTTP header, each byte a character (ISO-8859-1): a port of
// java.net.URI.Parser (JDK 21) that only checks. coursier resolves a
// redirect's Location with it and fails the download on one it rejects
// (CacheUrl.redirect, v2.1.27): a space, |, ", <, >, \, ^, `, {, } or [ in
// a path, a malformed percent escape, or a byte from 0x80 to 0xA0, which
// net/url takes (observed with scala-cli 1.20.0 and JDK 21) (#151).
func javaURIParses(s string) bool {
	return (&javaURIParser{s: s}).parse() == nil
}

type javaURIParser struct{ s string }

// Character classes of java.net.URI (RFC 2396 with RFC 2732's brackets).
const (
	jMark     = "-_.!~*'()"
	jReserved = ";/?:@&=+$,[]"
)

func jAlpha(c byte) bool    { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }
func jDigit(c byte) bool    { return '0' <= c && c <= '9' }
func jAlphanum(c byte) bool { return jAlpha(c) || jDigit(c) }
func jUnreserved(c byte) bool {
	return jAlphanum(c) || strings.IndexByte(jMark, c) >= 0
}
func jUric(c byte) bool     { return jUnreserved(c) || strings.IndexByte(jReserved, c) >= 0 }
func jPath(c byte) bool     { return jUnreserved(c) || strings.IndexByte(":@&=+$,;/", c) >= 0 }
func jUserinfo(c byte) bool { return jUnreserved(c) || strings.IndexByte(";:&=+$,", c) >= 0 }
func jRegName(c byte) bool  { return jUnreserved(c) || strings.IndexByte("$,;:@&=+", c) >= 0 }
func jServer(c byte) bool {
	return jUserinfo(c) || strings.IndexByte(".:@[]%", c) >= 0
}
func jScheme(c byte) bool  { return jAlphanum(c) || c == '+' || c == '-' || c == '.' }
func jScopeID(c byte) bool { return jAlphanum(c) || c == '_' || c == '.' }

// other is a character URI takes unescaped beyond US-ASCII: above U+0080,
// neither a space (U+00A0) nor a control (U+0080 to U+009F).
func jOther(c byte) bool { return c > 0xA0 }

// scan returns the end of the run from start of characters in class, and
// of escapes and other characters when escaped says the class has them;
// a % that does not start an escape there is an error (scanEscape).
func (p *javaURIParser) scan(start, end int, class func(byte) bool, escaped bool) (int, error) {
	i := start
	for i < end {
		c := p.s[i]
		switch {
		case c != 0 && class(c):
			i++
		case escaped && c == '%':
			if i+3 > end || !isHex(p.s[i+1]) || !isHex(p.s[i+2]) {
				return 0, fmt.Errorf("%w: malformed escape pair", errJavaURI)
			}
			i += 3
		case escaped && jOther(c):
			i++
		default:
			return i, nil
		}
	}
	return i, nil
}

// check requires the characters from start to end to be in class.
func (p *javaURIParser) check(start, end int, class func(byte) bool, escaped bool) error {
	i, err := p.scan(start, end, class, escaped)
	if err == nil && i < end {
		err = fmt.Errorf("%w: illegal character", errJavaURI)
	}
	return err
}

// stop returns the index of the first character from start in stops, or
// end.
func (p *javaURIParser) stop(start, end int, stops string) int {
	if i := strings.IndexAny(p.s[start:end], stops); i >= 0 {
		return start + i
	}
	return end
}

func (p *javaURIParser) parse() error {
	n := len(p.s)
	i := 0
	for i < n && strings.IndexByte("/?#:", p.s[i]) < 0 {
		i++
	}
	if i < n && p.s[i] == ':' {
		if i == 0 || !jAlpha(p.s[0]) {
			return fmt.Errorf("%w: scheme", errJavaURI)
		}
		if err := p.check(1, i, jScheme, false); err != nil {
			return err
		}
		i++
		if i < n && p.s[i] == '/' {
			var err error
			if i, err = p.hierarchical(i, n); err != nil {
				return err
			}
		} else {
			q := p.stop(i, n, "#")
			if q <= i {
				return fmt.Errorf("%w: expected scheme-specific part", errJavaURI)
			}
			if err := p.check(i, q, jUric, true); err != nil {
				return err
			}
			i = q
		}
	} else {
		var err error
		if i, err = p.hierarchical(0, n); err != nil {
			return err
		}
	}
	if i < n && p.s[i] == '#' {
		if err := p.check(i+1, n, jUric, true); err != nil {
			return err
		}
		i = n
	}
	if i < n {
		return fmt.Errorf("%w: expected end of URI", errJavaURI)
	}
	return nil
}

func (p *javaURIParser) hierarchical(start, n int) (int, error) {
	i := start
	if i+1 < n && p.s[i] == '/' && p.s[i+1] == '/' {
		i += 2
		q := p.stop(i, n, "/?#")
		switch {
		case q > i:
			if err := p.authority(i, q); err != nil {
				return 0, err
			}
			i = q
		case q < n:
			// An empty authority before a path, query or fragment.
		default:
			return 0, fmt.Errorf("%w: expected authority", errJavaURI)
		}
	}
	q := p.stop(i, n, "?#")
	if err := p.check(i, q, jPath, true); err != nil {
		return 0, err
	}
	i = q
	if i < n && p.s[i] == '?' {
		i++
		q = p.stop(i, n, "#")
		if err := p.check(i, q, jUric, true); err != nil {
			return 0, err
		}
		i = q
	}
	return i, nil
}

// authority parses an authority as a server (userinfo, host and port) or
// else as a registry name, which URI also takes.
func (p *javaURIParser) authority(start, n int) error {
	serverEnd, err := p.scan(start, n, jServer, true)
	if err != nil {
		return err
	}
	serverChars := serverEnd == n
	regEnd, err := p.scan(start, n, jRegName, true)
	if err != nil {
		return err
	}
	regChars := regEnd == n
	if regChars {
		return nil
	}
	if !serverChars {
		return fmt.Errorf("%w: illegal character in authority", errJavaURI)
	}
	return p.server(start, n)
}

func (p *javaURIParser) server(start, n int) error {
	i := start
	if at := strings.IndexByte(p.s[i:n], '@'); at >= 0 {
		if err := p.check(i, i+at, jUserinfo, true); err != nil {
			return err
		}
		i += at + 1
	}
	if i < n && p.s[i] == '[' {
		i++
		q := strings.IndexByte(p.s[i:n], ']')
		if q <= 0 {
			return fmt.Errorf("%w: expected closing bracket", errJavaURI)
		}
		addr, scope, scoped := strings.Cut(p.s[i:i+q], "%")
		if a, err := netip.ParseAddr(addr); err != nil || !a.Is6() {
			return fmt.Errorf("%w: malformed IPv6 address", errJavaURI)
		}
		if scoped {
			if scope == "" {
				return fmt.Errorf("%w: scope id expected", errJavaURI)
			}
			for j := 0; j < len(scope); j++ {
				if !jScopeID(scope[j]) {
					return fmt.Errorf("%w: illegal character in scope id", errJavaURI)
				}
			}
		}
		i += q + 1
	} else {
		var err error
		if i, err = p.host(i, n); err != nil {
			return err
		}
	}
	if i < n && p.s[i] == ':' {
		i++
		for i < n && jDigit(p.s[i]) {
			i++
		}
	}
	if i < n {
		return fmt.Errorf("%w: expected port number", errJavaURI)
	}
	return nil
}

// host parses an IPv4 address, or a host name whose labels are letters,
// digits and inner dashes and whose last label starts with a letter.
func (p *javaURIParser) host(start, n int) (int, error) {
	end := start
	for end < n && p.s[end] != ':' {
		end++
	}
	if a, err := netip.ParseAddr(p.s[start:end]); err == nil && a.Is4() {
		return end, nil
	}
	i, last := start, -1
	for i < end {
		q := i
		for q < end && jAlphanum(p.s[q]) {
			q++
		}
		if q == i {
			break
		}
		last = i
		for q < end && (jAlphanum(p.s[q]) || p.s[q] == '-') {
			q++
		}
		if p.s[q-1] == '-' {
			return 0, fmt.Errorf("%w: illegal character in hostname", errJavaURI)
		}
		i = q
		if i < end && p.s[i] == '.' {
			i++
			continue
		}
		break
	}
	if i < end || last < 0 || last > start && !jAlpha(p.s[last]) {
		return 0, fmt.Errorf("%w: illegal character in hostname", errJavaURI)
	}
	return i, nil
}
