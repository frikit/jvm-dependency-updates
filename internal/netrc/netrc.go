// Package netrc reads a .netrc file the two ways Bazel's Maven rules read
// one: rules_jvm_external's coursier resolver through Bazel's Starlark
// parse_netrc (ParseStarlark), and its maven and gradle resolvers through
// their Java NetrcParser, a copy of Bazel's own (ParseJava).
package netrc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// Path is the .netrc file Bazel's Maven rules read: .netrc in the home
// directory, also on Windows (%USERPROFILE%\.netrc). rules_jvm_external
// reads neither $NETRC nor _netrc.
func Path(home string) string { return filepath.Join(home, ".netrc") }

// Entry is a machine entry of a .netrc file, or its default entry
// (Machine "").
type Entry struct {
	Machine, Login, Password, Account string
	// HasLogin and HasPassword say that the entry names them.
	HasLogin, HasPassword bool
}

// Read returns the text of the file at path; a missing file is empty.
func Read(path string) (string, error) {
	data, err := readfile.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// splitLines splits text as Python's str.splitlines and Java's
// BufferedReader.readLine do for the line ends a .netrc has: \n, \r\n and
// \r.
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(strings.ReplaceAll(text, "\r", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// ParseStarlark reads text as parse_netrc of
// @bazel_tools//tools/build_defs/repo:utils.bzl (Bazel 7, 8 and 9), which
// rules_jvm_external's coursier resolver calls for
// use_credentials_from_home_netrc_file: a line starting with # is a
// comment (a # later in a line is a token), a macdef runs to the next empty
// line, a later entry for the same machine replaces an earlier one, and any
// other token stops the rule (err, in Bazel's words). The entries come in
// the order their machines first appear; the default entry has Machine "".
// An error names the line, never the token: it may be part of a password.
func ParseStarlark(text string) ([]Entry, error) {
	var order []string
	byName := map[string]Entry{}
	var cur *Entry
	save := func() {
		if cur == nil {
			return
		}
		if _, ok := byName[cur.Machine]; !ok {
			order = append(order, cur.Machine)
		}
		byName[cur.Machine] = *cur
	}
	cmd := ""
	inMacro := false
	for n, line := range splitLines(text) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		if inMacro {
			if line == "" {
				inMacro = false
			}
			continue
		}
		for _, tok := range strings.Split(strings.ReplaceAll(line, "\t", " "), " ") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			switch {
			case cmd == "machine":
				save()
				cur = &Entry{Machine: tok}
			case cmd == "macdef":
				// The macro's body begins with the next line.
				inMacro = true
			case cmd == "login" && cur != nil:
				cur.Login, cur.HasLogin = tok, true
			case cmd == "password" && cur != nil:
				cur.Password, cur.HasPassword = tok, true
			case cmd == "account" && cur != nil:
				cur.Account = tok
			case cmd != "":
				// A value before any machine: read and dropped.
			case tok == "machine" || tok == "login" || tok == "password" || tok == "account" || tok == "macdef":
				cmd = tok
				continue
			case tok == "default":
				save()
				cur = &Entry{}
			default:
				return nil, fmt.Errorf("an unexpected token on line %d", n+1)
			}
			cmd = ""
		}
	}
	save()
	out := make([]Entry, 0, len(order))
	for _, m := range order {
		out = append(out, byName[m])
	}
	return out, nil
}

// javaWhitespace is \s of java.util.regex: space, \t, \n, \x0B, \f and \r.
var javaWhitespace = regexp.MustCompile(`[ \t\n\x0B\f\r]+`)

// ParseJava reads text as rules_jvm_external's NetrcParser (resolver/netrc,
// rules_jvm_external 6.1 and later, a copy of Bazel's) does for its maven
// and gradle resolvers: tokens split at white space, a line starting with #
// is a comment, a macdef runs to the next empty line, a later entry for the
// same machine replaces an earlier one, and parsing ends at the default
// entry. Any other token makes err non-nil: the resolver then reads no
// credentials from the file at all. A missing login, password or account
// is "". An error names the line, never the token: it may be part of a
// password.
func ParseJava(text string) (machines map[string]Entry, def *Entry, err error) {
	type token struct {
		item             string
		newline, comment bool
		line             int
	}
	var toks []token
	for n, line := range splitLines(text) {
		if strings.HasPrefix(line, "#") {
			// A comment token: it is no item, and in a macro it is no
			// empty line either.
			toks = append(toks, token{comment: true, line: n + 1})
		} else {
			for _, it := range javaWhitespace.Split(line, -1) {
				if it != "" {
					toks = append(toks, token{item: it, line: n + 1})
				}
			}
		}
		toks = append(toks, token{newline: true, line: n + 1})
	}
	i := 0
	nextItem := func() (string, error) {
		for i < len(toks) {
			t := toks[i]
			i++
			if !t.newline && !t.comment {
				return t.item, nil
			}
		}
		return "", errors.New("an unexpected end of the file")
	}
	entry := func(machine string) (Entry, error) {
		e := Entry{Machine: machine}
		for i < len(toks) {
			t := toks[i]
			if t.newline || t.comment {
				i++
				continue
			}
			var dst *string
			switch t.item {
			case "login":
				dst, e.HasLogin = &e.Login, true
			case "password":
				dst, e.HasPassword = &e.Password, true
			case "account":
				dst = &e.Account
			case "machine", "macdef", "default":
				return e, nil
			default:
				return e, fmt.Errorf("an unexpected item on line %d", t.line)
			}
			i++
			v, err := nextItem()
			if err != nil {
				return e, err
			}
			*dst = v
		}
		return e, nil
	}
	machines = map[string]Entry{}
	for i < len(toks) {
		t := toks[i]
		i++
		if t.newline || t.comment {
			continue
		}
		switch t.item {
		case "machine":
			name, err := nextItem()
			if err != nil {
				return nil, nil, err
			}
			e, err := entry(name)
			if err != nil {
				return nil, nil, err
			}
			machines[name] = e
		case "macdef":
			// Its name and body, up to two line ends in a row.
			for n := 0; i < len(toks) && n < 2; i++ {
				if toks[i].newline {
					n++
				} else {
					n = 0
				}
			}
		case "default":
			e, err := entry("")
			if err != nil {
				return nil, nil, err
			}
			return machines, &e, nil
		default:
			return nil, nil, fmt.Errorf("an unexpected token on line %d", t.line)
		}
	}
	return machines, nil, nil
}
