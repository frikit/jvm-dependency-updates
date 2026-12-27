package report

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// Visible is s, a value from a build, a folder name or a repository, for one
// line of text on a terminal or in a log: line ends, control characters,
// marks that change the direction of text and bytes that are not UTF-8 are
// written as \n, \x1b or \u202e, so that no value ends its line, moves the
// cursor or shows in another order than it is written. Any other text stays
// as it is.
//
// The secrets jvmup knows are masked first (redact.Values): with a character
// written another way they would no longer match.
func Visible(s string) string { return visible(s, "") }

// Message is Visible for a message that may quote the last lines of a build
// tool's output: it keeps line ends and tabs, and drops the tool's colours.
func Message(s string) string {
	return visible(colours.ReplaceAllString(strings.ReplaceAll(s, "\r\n", "\n"), ""), "\n\t")
}

var colours = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// command finds what a CI runner takes for a command to it: GitHub Actions
// a line that starts with ::, white space before it skipped, and Azure
// Pipelines ##vso[ and ##[ anywhere in a line, which GitHub also reads.
var command = regexp.MustCompile(`(?m)^[\s\p{Z}\x{85}]*(:):|(#)#(?:[A-Za-z]+)?\[`)

func visible(s, keep string) string {
	hidden := func(r rune) bool { return r == utf8.RuneError || control(r) && !strings.ContainsRune(keep, r) }
	if !command.MatchString(s) && !strings.ContainsFunc(s, hidden) {
		return s
	}
	s = redact.Values(s)
	commands := map[int]bool{}
	for _, m := range command.FindAllStringSubmatchIndex(s, -1) {
		// Where line ends are not kept, only the first line starts one.
		if m[2] < 0 || m[0] == 0 || strings.Contains(keep, "\n") {
			commands[max(m[2], m[4])] = true
		}
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case commands[i]:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case !control(r) || strings.ContainsRune(keep, r):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x80:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
		i += n
	}
	return b.String()
}

// control reports whether r is a control character, a line or paragraph
// separator, or a mark that changes the direction of the text around it.
func control(r rune) bool {
	switch {
	case r < 0x20, 0x7f <= r && r < 0xa0,
		r == 0x061c, r == 0x200e, r == 0x200f, 0x2028 <= r && r <= 0x202e, 0x2066 <= r && r <= 0x2069:
		return true
	}
	return false
}

// escape is Visible for a value in Markdown, where it is text and nothing
// else: no link, image, code, emphasis, HTML or mention.
func escape(s string) string { return escapeMarkdown(Visible(redact.Values(s))) }

func escapeMarkdown(s string) string {
	var b strings.Builder
	runes := []rune(s)
	// at is the character at i without its mark (redact.Coordinate), a space
	// outside s.
	at := func(i int) rune {
		if i < 0 || i >= len(runes) {
			return ' '
		}
		r, _ := utf8.DecodeRuneInString(redact.Shown(string(runes[i])))
		return r
	}
	word := func(i int) bool { return unicode.IsLetter(at(i)) || unicode.IsDigit(at(i)) }
	for i, r := range runes {
		switch redact.Shown(string(r)) {
		case "\\", "|", "[", "]", "`", "*", "~":
			b.WriteByte('\\')
			b.WriteRune(r)
		case "_":
			// Within a word it is no emphasis (cats-core_2.13).
			if !word(i-1) || !word(i+1) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		case "<":
			b.WriteString("&lt;")
		case ">":
			b.WriteString("&gt;")
		case "&":
			b.WriteString("&amp;")
		case "@":
			// GitHub reads a mention from the rendered text, so neither \@
			// nor &#64; prevents one; an element of its own does. Only an
			// ASCII letter or digit before it makes it no mention.
			if word(i+1) && (at(i-1) >= utf8.RuneSelf || !word(i-1)) {
				b.WriteString("<span>@</span>")
			} else {
				b.WriteRune(r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// markdownMessage is Message in one line of Markdown.
func markdownMessage(s string) string {
	return escapeMarkdown(strings.ReplaceAll(Message(redact.Values(s)), "\n", " "))
}
