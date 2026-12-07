// Package redact removes user information (credentials) from URLs before
// they reach a report, a message or the model.
//
// A password written into a URL without percent-encoding may contain /, ?,
// # or @. net/url, like Maven and Gradle, then ends the authority early and
// reads the rest of the password as host or path, so removing the parsed
// userinfo is not enough: https://user:pa/ss@host keeps "pa/ss". Here
// everything between "://" and the last @ of the URL is user information.
// An @ in a path or query is therefore read as the end of userinfo too;
// percent-encode it (%40) where it belongs to the path.
package redact

import (
	"net/url"
	"regexp"
)

// userinfo matches a scheme (or none, for a scheme-relative //host URL) and
// everything up to the last @ before the URL ends at whitespace, a quote or
// an angle bracket.
var userinfo = regexp.MustCompile("((?:[A-Za-z][A-Za-z0-9+.-]*:)?//)[^\\s\"'`<>]*@")

// Text removes user information from every URL in s, for messages that
// quote build file text.
func Text(s string) string { return userinfo.ReplaceAllString(s, "$1") }

// HasUserinfo reports whether s still holds a URL with user information.
func HasUserinfo(s string) bool { return userinfo.MatchString(s) }

// URL returns the URL raw without user information. It is redacted as text
// first; a URL in which net/url still finds userinfo is then written back
// as net/url writes it, without.
func URL(raw string) string {
	raw = Text(raw)
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		u.User = nil
		raw = Text(u.String())
	}
	return raw
}
