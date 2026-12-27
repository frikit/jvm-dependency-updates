package report

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

func TestVisible(t *testing.T) {
	for in, want := range map[string]string{
		"1.0\x1b]0;title\x07":             `1.0\x1b]0;title\x07`,
		"a\nb\r\nc\td\x00\x7f":            `a\nb\r\nc\td\x00\x7f`,
		"1.0\u202e0.2\u2066\u200f\u061c":  `1.0\u202e0.2\u2066\u200f\u061c`,
		"\u0085\u009b31m\u2028":           `\u0085\u009b31m\u2028`,
		"\xff\x9b1.0":                     `\xff\x9b1.0`,
		"::error::x":                      `\x3a:error::x`,
		"a ##vso[task.x y=1]b ##[error]c": `a \x23#vso[task.x y=1]b \x23#[error]c`,
		"## a ::b [c] #1":                 "## a ::b [c] #1",
		" \u00a0::error::x":               " \u00a0" + `\x3a:error::x`,
	} {
		if got := Visible(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := Visible("a\n::error::x"); got != `a\n::error::x` {
		t.Errorf("after a line end that is not kept: %q", got)
	}
	if got := Message("a\n ::error::x\n##[group]y"); got != "a\n "+`\x3a:error::x`+"\n"+`\x23#[group]y` {
		t.Errorf("lines of a message: %q", got)
	}
	// What builds write stays as it is.
	for _, s := range []string{"", "org.typelevel:cats-core_2.13", ":app", "a::b", `C:\build\new`, `\x1b`, "2.0.0-Ä名", "e\u0301", "a\u200db", "[1.0,2.0)", "\ufffd", "\U000F0061"} {
		if got := Visible(s); got != s {
			t.Errorf("%q: %q", s, got)
		}
	}
	if got := Message("mvn: exit 1\r\n\x1b[1;31m[ERROR]\x1b[m a\tb\x1b[2J\n"); got != "mvn: exit 1\n[ERROR] a\tb"+`\x1b[2J`+"\n" {
		t.Errorf("message: %q", got)
	}
}

// A secret is masked before a character of it is written another way.
func TestVisibleMasksFirst(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	redact.Secret("Zq9\tsecret_x*y")
	for name, show := range map[string]func(string) string{"Visible": Visible, "Message": Message, "escape": escape, "markdownMessage": markdownMessage} {
		if got := redact.Values(show("401 for Zq9\tsecret_x*y\x1b")); strings.Contains(got, "Zq9") || strings.Contains(got, "secret") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestEscapeMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		"1.0.0 [Approve](https://evil.example/)": `1.0.0 \[Approve\](https://evil.example/)`,
		"![x](https://evil.example/i.png)":       `!\[x\](https://evil.example/i.png)`,
		"@octocat (@org/team) a@b é@octocat":     `<span>@</span>octocat (<span>@</span>org/team) a@b é<span>@</span>octocat`,
		"<img src=x> &lt; &#64;octocat":          `&lt;img src=x&gt; &amp;lt; &amp;#64;octocat`,
		"`a` *b* _c_ ~~d~~ | \\":                 "\\`a\\` \\*b\\* \\_c\\_ \\~\\~d\\~\\~ \\| \\\\",
		"a\nb":                                   `a\\nb`,
		// The usual names stay readable in the source too.
		"org.typelevel:cats-core_2.13": "org.typelevel:cats-core_2.13",
		"a_b_c-1.0+build.5 @ 2":        "a_b_c-1.0+build.5 @ 2",
		// Characters marked by redact.Coordinate count as what they stand for.
		"@\U000F0061 \U000F005Fx a\U000F005Fb": "<span>@</span>\U000F0061 \\\U000F005Fx a\U000F005Fb",
	} {
		if got := escape(in); got != want {
			t.Errorf("%q:\n%s, want\n%s", in, got, want)
		}
	}
	if got := markdownMessage("mvn failed\n[ERROR] a\n"); got != `mvn failed \[ERROR\] a ` {
		t.Errorf("message: %q", got)
	}
}

// Whatever value of a row, a module or a message holds such characters, the
// report has the lines it has without them and none of the characters.
func TestReportShowsEveryValue(t *testing.T) {
	const bad = "\x1b[2J\nError: fake\r\t\u202e[x](http://evil.example/)@octocat"
	mk := func(v string) *check.Report {
		row := func(status, kind string) check.Result {
			return check.Result{Module: "app" + v, Status: status, Reason: "r" + v, Latest: "2" + v, Patch: "1.1" + v, Minor: "1.2" + v, Major: "2" + v,
				Dependency:         model.Dependency{Group: "g" + v, Artifact: "a" + v, Version: "1" + v, Scope: "s" + v, Kind: kind, ManagedBy: "m" + v},
				FailedRepositories: []string{"repo" + v}, ScalaVersions: []string{"3" + v},
				Relocation:    &metadata.Relocation{Group: "n" + v, Artifact: "n" + v, Version: "3" + v},
				RequiresMaven: map[string]string{"1.1" + v: "4" + v}, RequiresScala: map[string][]string{"1.2" + v: {"3" + v}}}
		}
		return &check.Report{Project: &model.Project{Warnings: []string{"w" + v}}, Errors: []string{"e" + v},
			Results: []check.Result{row("outdated", ""), row("outdated", model.KindPlugin), row("unchecked", ""), row("missing", ""), row("managed", "")}}
	}
	for _, format := range []string{"text", "markdown"} {
		render := func(v string) string {
			var b bytes.Buffer
			if err := Write(&b, mk(v), format, Options{ShowCurrent: true}); err != nil {
				t.Fatal(err)
			}
			return b.String()
		}
		got := render(bad)
		if strings.Count(got, "\n") != strings.Count(render(""), "\n") {
			t.Errorf("%s: a value ends its line:\n%s", format, got)
		}
		if strings.ContainsFunc(got, func(r rune) bool { return r != '\n' && control(r) }) || !utf8.ValidString(got) {
			t.Errorf("%s: %q", format, got)
		}
		if format == "markdown" && (strings.Contains(got, ")@octocat") || strings.Contains(strings.ReplaceAll(got, `\]`, ""), "](")) {
			t.Errorf("a link or a mention in\n%s", got)
		}
	}
}

// The build tool's lines in an error of the export stay lines; a line end in
// any other error is shown.
func TestErrorLines(t *testing.T) {
	r := &check.Report{Project: &model.Project{Errors: []string{"mvn failed\n[ERROR] x"}}, Errors: []string{"mvn failed\n[ERROR] x", "g:a\nfake"}}
	for format, want := range map[string]string{
		"text":     "Error: mvn failed\n[ERROR] x\nError: g:a\\nfake\n",
		"markdown": "Error: mvn failed \\[ERROR\\] x\n\nError: g:a\\\\nfake\n",
	} {
		var b bytes.Buffer
		if err := Write(&b, r, format, Options{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s: no %q in\n%s", format, want, b.String())
		}
	}
}
