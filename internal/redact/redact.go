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

import "regexp"

// userinfo matches a scheme and everything up to the last @ before the URL
// ends at whitespace, a quote or an angle bracket.
var userinfo = regexp.MustCompile("([A-Za-z][A-Za-z0-9+.-]*://)[^\\s\"'`<>]*@")

// whole matches the userinfo of a string that is one URL: its schemes (none
// for a scheme-relative //user@host, several for mvn:https://), and
// everything up to its last @, whatever the characters between. It is not
// applied to text: there // also starts Bazel labels such as
// //app:lib,@maven//:guava.
var whole = regexp.MustCompile(`(?s)^((?:[A-Za-z][A-Za-z0-9+.-]*:)*//).*@`)

// Text removes user information from every URL in s, for messages that
// quote build file text.
func Text(s string) string { return userinfo.ReplaceAllString(s, "$1") }

// HasUserinfo reports whether text s holds a URL with user information, as
// Text reads it.
func HasUserinfo(s string) bool { return userinfo.MatchString(s) }

// URLHasUserinfo reports whether the URL s has user information, as URL
// reads it.
func URLHasUserinfo(s string) bool { return userinfo.MatchString(s) || whole.MatchString(s) }

// URL returns the URL raw without user information: everything between
// its leading "//" and its last @ goes, and so does the userinfo of any URL
// it quotes. net/url then finds no userinfo in it: it reads one only after
// a leading "//".
func URL(raw string) string { return Text(whole.ReplaceAllString(raw, "$1")) }
