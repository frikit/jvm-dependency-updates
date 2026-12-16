package pants

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Pants expands only the scalar value that wins (options/src/lib.rs
// parse_scalar, config.rs get_value): a [DEFAULT] value its section hides,
// or a config value the environment hides, is never read, so an @file
// there that does not exist stops nothing.
func TestScalarOptionShadowed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tc := range []struct {
		name, toml string
		env        string // PANTS_JVM_DEFAULT_RESOLVE, unset when ""
		want, stop string
	}{
		{name: "[DEFAULT] hidden by the section", toml: "[DEFAULT]\ndefault_resolve = \"@missing.txt\"\n[jvm]\ndefault_resolve = \"own\"\n", want: "own"},
		{name: "the config hidden by the environment", toml: "[jvm]\ndefault_resolve = \"@missing.txt\"\n", env: "env", want: "env"},
		{name: "a missing optional file: the source before it", toml: "[jvm]\ndefault_resolve = \"cfg\"\n", env: "@?missing.txt", want: "cfg"},
		{name: "a missing optional file in the section: not its [DEFAULT]",
			toml: "[DEFAULT]\ndefault_resolve = \"dflt\"\n[jvm]\ndefault_resolve = \"@?missing.txt\"\n", want: "jvm-default"},
		{name: "the winner's missing file stops Pants", toml: "[DEFAULT]\ndefault_resolve = \"dflt\"\n[jvm]\ndefault_resolve = \"@missing.txt\"\n",
			want: "jvm-default", stop: "Pants stops: pants.toml: [jvm].default_resolve: @missing.txt cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"PANTS_CONFIG_FILES", "PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_JVM_DEFAULT_RESOLVE"} {
				t.Setenv(k, "")
				os.Unsetenv(k)
			}
			if tc.env != "" {
				t.Setenv("PANTS_JVM_DEFAULT_RESOLVE", tc.env)
			}
			dir := t.TempDir()
			write(t, dir, map[string]string{"pants.toml": tc.toml})
			cfg, err := readConfig(filepath.Join(dir, "pants.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.defaultResolve != tc.want || cfg.stop != tc.stop {
				t.Errorf("resolve %q, stop %q; want %q, %q (warnings %q)", cfg.defaultResolve, cfg.stop, tc.want, tc.stop, cfg.warnings)
			}
			if len(cfg.warnings) > 0 {
				t.Errorf("warnings %q", cfg.warnings)
			}
		})
	}
}

// The string list cases of Pants' own tests (options/src/parse_tests.rs,
// 2.33.2), as edits: the action, then the items.
func TestPantsListGrammar(t *testing.T) {
	render := func(edits []listEdit) string {
		var out []string
		for _, e := range edits {
			out = append(out, fmt.Sprintf("%c%q", e.action, e.items))
		}
		return strings.Join(out, " ")
	}
	for in, want := range map[string]string{
		"":                                `+[""]`,
		"[]":                              `=[]`,
		"['foo']":                         `=["foo"]`,
		"['foo','bar']":                   `=["foo" "bar"]`,
		"+[]":                             `+[]`,
		"-[]":                             `-[]`,
		"-['foo', 'bar'],+['baz'],-[]":    `-["foo" "bar"] +["baz"] -[]`,
		" - [ 'foo' , ] ,\n + [ 'bar' ] ": `-["foo"] +["bar"]`,
		"foo":                             `+["foo"]`,
		"foo bar":                         `+["foo bar"]`,
		"--bar":                           `+["--bar"]`,
		`\\`:                              `+["\\"]`,
		`['\'foo', '\\']`:                 `=["'foo" "\\"]`,
		`["foo"]`:                         `=["foo"]`,
		`["foo", 'bar']`:                  `=["foo" "bar"]`,
		"['foo',]":                        `=["foo"]`,
		"['foo','bar',]":                  `=["foo" "bar"]`,
		" [ 'foo' ] ":                     `=["foo"]`,
		" [ 'foo' , 'bar' , ] ":           `=["foo" "bar"]`,
		"()":                              `=[]`,
		`("foo")`:                         `=["foo"]`,
		` ('foo', "bar",)`:                `=["foo" "bar"]`,
		// test_parse_quoted_string, inside a list.
		`['', ""]`:                                      `=["" ""]`,
		`['hanakapi\'ai', "hanakapi'ai"]`:               `=["hanakapi'ai" "hanakapi'ai"]`,
		`["bs\"d"]`:                                     `=["bs\"d"]`,
		`['some\tembedded\nescapes\\']`:                 `=["some\tembedded\nescapes\\"]`,
		`['non-escaping \w backslash']`:                 `=["non-escaping \\w backslash"]`,
		`['some \0 octal \77 values \123 \777']`:        `=["some \x00 octal ? values S ǿ"]`,
		`['almost octal \8 \468']`:                      `=["almost octal \\8 &8"]`,
		`['some \xab hex \x00 values \xCD0']`:           `=["some « hex \x00 values Í0"]`,
		`['Escaped backslash-x \\x00']`:                 `=["Escaped backslash-x \\x00"]`,
		`['\x']`:                                        "error",
		`['\xZ']`:                                       "error",
		`['\x0Z']`:                                      "error",
		"-['/etc/hosts'],\n         ?(\"/dev/null\")\n": "error",
	} {
		edits, ok := parseListEdits(in)
		got := "error"
		if ok {
			got = render(edits)
		}
		if got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}
