package redact

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// ordinaryWord is a user name that reads as words (jenkins, corp-deployer):
// lower-case letters only, in parts. Tokens hold digits or upper-case
// letters, so a user name with one stays masked in coordinates too.
var ordinaryWord = regexp.MustCompile(`^[a-z]+(?:[._-][a-z]+)*$`)

// coordinatePart is a group, an artifact or a version as builds write them.
// A part of a URL that was read as one (//user@host/lib.jar) is not.
var coordinatePart = regexp.MustCompile(`^[A-Za-z0-9._+-]*$`)

// markBase is added to each character of a marked part: private-use
// characters that no build tool writes, each as wide as the one it stands
// for, so that a table keeps its columns.
const markBase = 0xF0000

// Coordinate marks parts, the group, artifact or version of a coordinate
// in a report, so that Values does not mask in them the user of a
// credential without a password when it is an ordinary word: the coordinate
// io.jenkins.plugins:workflow-api stays readable when ~/.netrc has the login
// jenkins alone (#213). Any other secret is masked in them as elsewhere.
// Nothing is marked when one of parts is not written as such a part, or
// when none holds such a user. Shown takes the marks off, after Values.
func Coordinate(parts ...*string) {
	users := knownUsers()
	holds := false
	for _, p := range parts {
		if !coordinatePart.MatchString(*p) {
			return
		}
		holds = holds || slices.ContainsFunc(users, func(u string) bool { return strings.Contains(*p, u) })
	}
	if !holds {
		return
	}
	for _, p := range parts {
		*p = mark(*p)
	}
}

// repositoryPart is a part of the ID, the URL or a content filter of a
// repository that a coordinate may hold too.
var repositoryPart = regexp.MustCompile(`[` + wordChars + `]+`)

// wordChars are the characters of a repositoryPart, "-" last.
const wordChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._+-"

// RepositoryText marks s, the ID or the URL of a repository, a group or an
// artifact its content filter names, as Coordinate does a coordinate, up to
// the query or fragment of a URL: a model whose repository lost a word of
// them finds nothing there (#223). Nothing is marked when s holds an @, as
// what is before it may be the user of the URL.
func RepositoryText(s *string) {
	if strings.Contains(*s, "@") || !slices.ContainsFunc(knownUsers(), func(u string) bool { return strings.Contains(*s, u) }) {
		return
	}
	end := len(*s)
	if i := strings.IndexAny(*s, "?#"); i >= 0 && strings.Contains(*s, "://") {
		end = i
	}
	*s = repositoryPart.ReplaceAllStringFunc((*s)[:end], mark) + (*s)[end:]
}

// Path marks s, a folder or a file (#227), as RepositoryText does, also when
// it holds an @, but for the word before it: Jenkins calls the folder of a
// parallel build app@2 (#229). A text with a scheme is no path.
func Path(s *string) {
	if strings.Contains(*s, "://") {
		RepositoryText(s)
		return
	}
	if slices.ContainsFunc(knownUsers(), func(u string) bool { return strings.Contains(*s, u) }) {
		parts := strings.SplitAfter(*s, "@")
		for i, p := range parts {
			end := len(p)
			if strings.HasSuffix(p, "@") {
				end = len(strings.TrimRight(p[:len(p)-1], wordChars))
			}
			parts[i] = repositoryPart.ReplaceAllStringFunc(p[:end], mark) + p[end:]
		}
		*s = strings.Join(parts, "")
	}
}

// mark is s with every character marked.
func mark(s string) string {
	return strings.Map(func(r rune) rune { return markBase + r }, s)
}

// Shown is s without the marks Coordinate made: the last step before a
// report is written.
func Shown(s string) string {
	plain, _ := unmark(s)
	return plain
}

// marked reports whether r stands for a character of a marked part.
func marked(r rune) bool {
	return r > markBase && r < markBase+utf8.RuneSelf && coordinatePart.MatchString(string(r-markBase))
}

// unmark returns s without marks, and the offset in s of each byte of that
// text and of its end; nil when s has no marks.
func unmark(s string) (plain string, at []int) {
	if !strings.ContainsFunc(s, marked) {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if marked(r) {
			b.WriteByte(byte(r - markBase))
			at = append(at, i)
		} else {
			b.WriteString(s[i : i+n])
			for k := range n {
				at = append(at, i+k)
			}
		}
		i += n
	}
	return b.String(), append(at, len(s))
}

// allMarked reports whether the bytes whose offsets are at, the last one
// the end, are all marked: a marked one takes four bytes.
func allMarked(at []int) bool {
	return at[len(at)-1]-at[0] == 4*(len(at)-1)
}

// knownUsers returns the users Coordinate marks.
func knownUsers() []string {
	known.RLock()
	defer known.RUnlock()
	return slices.Clone(known.users)
}
