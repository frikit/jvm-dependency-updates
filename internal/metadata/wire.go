package metadata

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// charset is how a build tool turns the characters of credentials into the
// bytes it sends.
type charset int

const (
	// utf8Bytes sends the string as it is: UTF-8.
	utf8Bytes charset = iota
	// latin1Bytes sends ISO-8859-1: a character above U+00FF becomes '?'
	// (Java's String.getBytes and Charset.encode).
	latin1Bytes
	// asciiBytes sends US-ASCII: a character above U+007F becomes '?'.
	asciiBytes
	// httpcoreBytes is how Apache HttpCore 4.4.12 and later write a header
	// line without a charset (ByteArrayBuffer.append): U+0080 to U+009F and
	// characters above U+00FF become '?', the others their byte.
	httpcoreBytes
	// jdkBytes is how the JDK's java.net.http.HttpClient sends a header
	// value: over HTTP/1.1 a character above U+007F becomes '?' (US-ASCII),
	// over HTTP/2 it is the ISO-8859-1 byte (HPACK); a character above
	// U+00FF fails the request.
	jdkBytes
)

// wire says how a build tool encodes Basic authentication and header
// values, so that jvmup sends the bytes the build sends: a password the
// tool mangles fails in jvmup as it fails in the build. Each choice was
// observed on the wire or read in the tool's source; see
// docs/repositories-and-credentials.md.
type wire struct {
	tool          string // the tool's name, for messages
	basic, header charset
}

// wireFor returns the encoding of the tool at this version ("" if not
// known). Other tools send UTF-8: coursier (sbt, Mill, scala-cli, bleep,
// Pants), bld and Amper encode Basic authentication as UTF-8, and Bazel and
// Please send the bytes of the file as they are.
func wireFor(tool, toolVersion string) wire {
	w := wire{tool: toolName(tool)}
	switch tool {
	case "gradle":
		// Apache HttpClient 4's BasicScheme with no charset: US-ASCII
		// (observed with Gradle 8.5 and 9.9.4).
		w.basic, w.header = asciiBytes, httpcoreBytes
	case "maven":
		// Maven 3.9 and later: maven-resolver's credentialEncoding,
		// ISO-8859-1 (observed with 3.9.11 and 3.10.3). Maven 3.8 (Wagon)
		// sends UTF-8 (observed with 3.8.8).
		w.basic, w.header = latin1Bytes, httpcoreBytes
		if toolVersion != "" && version.Compare(toolVersion, "3.9.0") < 0 {
			w.basic = utf8Bytes
		}
	case "leiningen", "clojure", "scripts":
		// maven-resolver's Apache transport (Leiningen, tools.deps, JBang,
		// Kotlin scripts) and Ivy through the JDK (Groovy Grape): ISO-8859-1.
		w.basic, w.header = latin1Bytes, httpcoreBytes
	case "ant":
		// Ivy's BasicURLHandler (the JDK's Basic authentication) and the
		// Maven Resolver Ant Tasks: ISO-8859-1.
		w.basic, w.header = latin1Bytes, httpcoreBytes
	case "jeka":
		// JeKa encodes Basic authentication as UTF-8 itself (observed with
		// 0.11.79) and sends headers through the JDK's HttpClient.
		w.basic, w.header = utf8Bytes, jdkBytes
	}
	return w
}

// errUnsendable says that the tool cannot send a header value at all.
var errUnsendable = errors.New("unsendable header")

// encode returns s as the bytes cs sends, in a Go string, and whether a
// character was replaced with '?'. http2 says the JDK's HttpClient uses
// HTTP/2. For jdkBytes, err is errUnsendable when s has a character above
// U+00FF.
func encode(s string, cs charset, http2 bool) (out string, replaced bool, err error) {
	if cs == utf8Bytes {
		return s, false, nil
	}
	var b strings.Builder
	for _, r := range s {
		// A byte that is not UTF-8 reads as U+FFFD, as it did in Java.
		var keep bool
		switch cs {
		case latin1Bytes:
			keep = r <= 0xff
		case asciiBytes:
			keep = r <= 0x7f
		case httpcoreBytes:
			keep = r <= 0x7f || r >= 0xa0 && r <= 0xff
		case jdkBytes:
			if r > 0xff {
				return "", false, errUnsendable
			}
			keep = r <= 0x7f || http2
		}
		if !keep {
			b.WriteByte('?')
			replaced = true
			continue
		}
		b.WriteByte(byte(r))
	}
	return b.String(), replaced, nil
}

// basicAuth returns the Authorization value for the username and password.
func (w wire) basicAuth(user, pass string) string {
	raw, _, _ := encode(user+":"+pass, w.basic, false)
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))
}

// http2 reports whether the JDK's HttpClient would use HTTP/2 for u, which it
// asks for by default: over TLS, when the server agrees, as Go's client does
// (jvmup assumes it does); over plain HTTP the JDK stays on HTTP/1.1.
func http2(u *url.URL) bool { return strings.EqualFold(u.Scheme, "https") }

// authorize puts cred's Basic authentication and headers on req as the tool
// sends them. An Authorization header replaces Basic authentication; a
// second one (cred.extraAuthorization, JeKa's named repositories) follows
// it. The error never quotes a value.
func (w wire) authorize(req *http.Request, cred server) error {
	if cred.Username != "" {
		req.Header.Set("Authorization", w.basicAuth(cred.Username, cred.Password))
	}
	h2 := http2(req.URL)
	for _, name := range slices.Sorted(maps.Keys(cred.headers)) {
		v, _, err := encode(cred.headers[name], w.header, h2)
		if err != nil {
			return w.unsendable(name, cred)
		}
		req.Header.Set(name, v)
	}
	if cred.extraAuthorization != "" {
		v, _, err := encode(cred.extraAuthorization, w.header, h2)
		if err != nil {
			return w.unsendable("Authorization", cred)
		}
		req.Header.Add("Authorization", v)
	}
	return nil
}

func (w wire) unsendable(name string, cred server) error {
	return fmt.Errorf("header %s from %s has a character above U+00FF, which %s cannot send: the build fails on it too", name, cred.source, w.tool)
}

// replaced names what the tool sends to u with '?' in place of some
// characters ("the username", "the password", "header <name>"); nil when
// nothing is replaced.
func (w wire) replaced(cred server, u *url.URL) []string {
	var what []string
	if cred.Username != "" {
		if _, r, _ := encode(cred.Username, w.basic, false); r {
			what = append(what, "the username")
		}
		if _, r, _ := encode(cred.Password, w.basic, false); r {
			what = append(what, "the password")
		}
	}
	h2 := http2(u)
	for _, name := range slices.Sorted(maps.Keys(cred.headers)) {
		if _, r, _ := encode(cred.headers[name], w.header, h2); r {
			what = append(what, "header "+name)
		}
	}
	if _, r, _ := encode(cred.extraAuthorization, w.header, h2); r {
		what = append(what, "header Authorization")
	}
	return what
}
