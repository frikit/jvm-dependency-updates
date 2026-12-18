package pants

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The cases follow Pants 2.34's fromfile_tests.rs and config_tests.rs.

func TestParseFromfile(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain", "value plain"},
		{"@@x", "value @x"},
		{"@f.json", "file f.json"},
		{"@?f.json", "file f.json optional"},
		{"@f.json:a.b", "file f.json trail [a b]"},
		{"@?dir:x/f.yaml:a", "file dir:x/f.yaml trail [a] optional"},
		// Pants splits at the last ":" (rsplit_once in fromfile.rs) and
		// has no Windows build, so a drive letter is a path and a trail,
		// as there; with a trail after it the path is whole.
		{`@C:\config\repos.json`, `file C trail [\config\repos json]`},
		{`@C:\config\repos.json:a`, `file C:\config\repos.json trail [a]`},
	} {
		r, v := parseFromfile(tc.in)
		got := "value " + v
		if r != nil {
			got = "file " + r.path
			if r.hasTrail {
				got += fmt.Sprintf(" trail %v", r.trail)
			}
			if r.optional {
				got += " optional"
			}
		}
		if got != tc.want {
			t.Errorf("%s: %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestExpandValues(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"v.txt":        "jvm-default\n",
		"d.json":       `{"a": {"b": "deep", "list": ["x", "y"], "edits": "+['z']", "n": 1}, "s": "top"}`,
		"d.yaml":       "a:\n  b: deep\n  list:\n    - x\n    - y\n",
		"d.toml":       "[a]\nb = \"deep\"\nlist = [\"x\", \"y\"]\n[a.res]\n\"scala-2.13\" = \"2.13.14\"\n",
		"d.txt":        "anything: here",
		"list.json":    `["https://a.example/m2", "https://b.example/m2"]`,
		"list.yml":     "- https://a.example/m2\n",
		"list.toml":    "x = 1\n",
		"edits.txt":    "+['https://c.example/m2']",
		"plain.txt":    "https://d.example/m2",
		"num.json":     `[1]`,
		"obj.json":     `{"a": 1}`,
		"bad.json":     `{`,
		"open.txt":     "[\"https://a.example/m2\",\n",
		"anchor.yaml":  "base: &b https://a.example/m2\nrepos:\n  - *b\n",
		"twodocs.yaml": "a: 1\n---\nb: 2\n",
		"dict.json":    `{"jvm-default": "3.3.4"}`,
		"dict.txt":     "+{'other': '2.12.20'}",
		"big.txt":      "{'a': 99999999999999999999}",
		"dicts.yaml":   "scala:\n  versions:\n    jvm-default: 2.13.14\n",
		// Lists with an item that is not a string (#51).
		"repos.toml":  "repos = [\"https://repo.example/m2\", 7]\nnested = [\"https://repo.example/m2\", [\"x\"]]\n",
		"repos.yaml":  "repos:\n  - https://repo.example/m2\n  - 7\nflags: [https://repo.example/m2, true]\nfloats: [https://repo.example/m2, 1.5e3]\nhex: [https://repo.example/m2, 0x1f]\nstrings: [https://repo.example/m2, '7', \"true\", 007, 1.2.3, 0X1f]\nscalar: 7\n",
		"items.yaml":  "- https://repo.example/m2\n- 7\n- ~\n- true\n",
		"nulls.json":  `{"repos": ["https://repo.example/m2"], "other": null}`,
		"mixed.json":  `{"a": {"repos": ["https://repo.example/m2", 7]}}`,
		"nulls.yaml":  "repos:\n  - https://repo.example/m2\nother:\n",
		"nulls2.yaml": "repos:\n  - https://repo.example/m2\nother: [~]\n",
		"nulls.txt":   "null",
		// Tabs, as Pants 2.33.2 reads them (#166).
		"tabline.yaml": "- https://a.example/m2\n\t\n- https://b.example/m2\n",
		"tabdash.yaml": "-\thttps://a.example/m2\n",
		"tabflow.yaml": "repos: [https://a.example/m2\n \t/x]\n",
		// Document markers, block scalars at their key's or dash's
		// column, a ':' that ends a scalar's first line and a flow
		// collection as a key, as Pants 2.33.2 reads them (#180).
		"docend.yaml":   "...\n- https://a.example/m2\n",
		"dotsend.yaml":  "- https://a.example/m2\n... x\n",
		"blockkey.yaml": "url:\n|-\n  https://a.example/m2\nrepos:\n- https://a.example/m2\n-\n|-\n  https://b.example/m2\n",
		"colon.yaml":    "url: https://a.example/m2:\n\n  x\n",
		"flowkey.yaml":  "- [https://a.example/m2]: x\n",
		"alias.yaml":    "url: https://a.example/m2\n*b\n",
		"inline.yaml":   "url: a: https://a.example/m2\n",
	})
	scalar := func(v string) string {
		s, found, err := expandScalar(root, v, false)
		switch {
		case err != nil:
			return "error: " + err.Error()
		case !found:
			return "none"
		}
		return s
	}
	for in, want := range map[string]string{
		"x":                 "x",
		"@@x":               "@x",
		"@v.txt":            "jvm-default\n",
		"@d.json:a.b":       "deep",
		"@d.json:s":         "top",
		"@d.yaml:a.b":       "deep",
		"@d.toml:a.b":       "deep",
		"@d.txt:a":          "anything: here",
		"@?missing.txt":     "none",
		"@missing.txt":      "error: Pants stops: @missing.txt cannot be read",
		"@d.json:a.list":    "error: Pants stops: @d.json does not hold a string",
		"@d.json:a.missing": "error: Pants stops: @d.json has no value for missing",
		"@d.json:s.x":       "error: Pants stops: @d.json has no dict at s.x",
		"@bad.json:a":       "error: Pants stops: @bad.json is not valid JSON",
		"@list.json:a":      "error: Pants stops: @list.json does not hold a dict",
		// With a trail Pants reads a plain YAML scalar by its type.
		"@repos.yaml:scalar":  "error: Pants stops: @repos.yaml does not hold a string",
		"@repos.yaml:strings": "error: Pants stops: @repos.yaml does not hold a string",
		"@nulls.json:repos":   "error: Pants stops: @nulls.json holds a null, which Pants does not read",
		"@nulls.txt:a":        "null",
		"@blockkey.yaml:url":  "https://a.example/m2",
		"@colon.yaml:url":     "error: Pants stops: @colon.yaml is not valid YAML",
		"@alias.yaml:url":     "error: Pants stops: @alias.yaml is not valid YAML",
		"@inline.yaml:url":    "error: Pants stops: @inline.yaml is not valid YAML",
	} {
		if got := scalar(in); got != want {
			t.Errorf("scalar %s: %q, want %q", in, got, want)
		}
	}
	list := func(v string) string {
		edits, err := expandList(root, v)
		if err != nil {
			return "error: " + err.Error()
		}
		var out []string
		for _, e := range edits {
			out = append(out, string(e.action)+strings.Join(e.items, ","))
		}
		return strings.Join(out, " ")
	}
	for in, want := range map[string]string{
		"x":               "+x",
		"-['a'],+['b']":   "-a +b",
		"['a'],+['b']":    "error: Pants stops: not a valid string list",
		"@list.json":      "=https://a.example/m2,https://b.example/m2",
		"@list.yml":       "=https://a.example/m2",
		"@edits.txt":      "+https://c.example/m2",
		"@plain.txt":      "+https://d.example/m2",
		"@d.json:a.list":  "=x,y",
		"@d.json:a.edits": "+z",
		"@d.toml:a.list":  "=x,y",
		"@?missing.json":  "",
		"@list.toml":      "error: Pants stops: @list.toml does not hold a list of strings",
		"@obj.json":       "error: Pants stops: @obj.json does not hold a list of strings",
		"@num.json":       "error: Pants stops: @num.json does not hold a list of strings",
		"@d.json:a.n":     "error: Pants stops: @d.json does not hold a list",
		"@bad.json":       "error: Pants stops: @bad.json is not valid JSON",
		"+[":              "error: Pants stops: not a valid string list",
		// Pants' grammar fails on an unclosed list in a file too.
		"@open.txt": "error: Pants stops: @open.txt is not a valid string list",
		// serde_yaml reads anchors and aliases, which jvmup does not: not a
		// reason Pants stops for.
		"@anchor.yaml:repos": "error: @anchor.yaml uses YAML that jvmup does not read (line 1: anchors are not supported)",
		"@twodocs.yaml:a":    "error: Pants stops: @twodocs.yaml is not valid YAML",
		// A tab line between block nodes, or right after a '-', fails in
		// Pants; a tab before a line of a plain scalar deeper than its
		// block is a blank.
		"@tabline.yaml":        "error: Pants stops: @tabline.yaml is not valid YAML",
		"@tabdash.yaml":        "error: Pants stops: @tabdash.yaml is not valid YAML",
		"@tabflow.yaml:repos":  "=https://a.example/m2 /x",
		"@docend.yaml":         "error: Pants stops: @docend.yaml is not valid YAML",
		"@dotsend.yaml":        "error: Pants stops: @dotsend.yaml is not valid YAML",
		"@blockkey.yaml:repos": "=https://a.example/m2,https://b.example/m2",
		"@flowkey.yaml":        "error: Pants stops: @flowkey.yaml has a map key that is not a string at line 1, which Pants does not read",
		// Pants stops at a list from a file with an item that is not a
		// string (#51): fromfile.rs maps each item with FromVal.
		"@repos.toml:repos":   "error: Pants stops: @repos.toml does not hold a list of strings",
		"@mixed.json:a.repos": "error: Pants stops: @mixed.json does not hold a list of strings",
		"@repos.toml:nested":  "error: Pants stops: @repos.toml does not hold a list of strings",
		"@repos.yaml:repos":   "error: Pants stops: @repos.yaml does not hold a list of strings",
		"@repos.yaml:flags":   "error: Pants stops: @repos.yaml does not hold a list of strings",
		"@repos.yaml:floats":  "error: Pants stops: @repos.yaml does not hold a list of strings",
		"@repos.yaml:hex":     "error: Pants stops: @repos.yaml does not hold a list of strings",
		// Quoted, leading zeros, not a number: strings to serde_yaml.
		"@repos.yaml:strings": "=https://repo.example/m2,7,true,007,1.2.3,0X1f",
		// Without a trail Pants reads a list of strings, and serde_yaml
		// takes any scalar as a string.
		"@items.yaml": "=https://repo.example/m2,7,~,true",
		// A null anywhere fails the file for a trail: Pants' Val has no
		// null.
		"@nulls.json:repos":   "error: Pants stops: @nulls.json holds a null, which Pants does not read",
		"@nulls.yaml:repos":   "error: Pants stops: @nulls.yaml holds a null, which Pants does not read",
		"@nulls2.yaml:repos":  "error: Pants stops: @nulls2.yaml holds a null, which Pants does not read",
		"%(env.HOME)s":        "+%(env.HOME)s",
		"@@['not', 'a file']": "+@['not', 'a file']",
	} {
		if got := list(in); got != want {
			t.Errorf("list %s: %q, want %q", in, got, want)
		}
	}
	dict := func(v string) string {
		edits, err := expandDict(root, v)
		if err != nil {
			return "error: " + err.Error()
		}
		var out []string
		for _, e := range edits {
			var items []string
			for k, v := range e.items {
				items = append(items, k+"="+v.str)
			}
			slices.Sort(items)
			out = append(out, string(e.action)+strings.Join(items, ","))
		}
		return strings.Join(out, " ")
	}
	for in, want := range map[string]string{
		"{'a': '1', 'b': '2'}":       "=a=1,b=2",
		" +{'a': '1'}":               "+a=1",
		"@dict.json":                 "=jvm-default=3.3.4",
		"@dict.txt":                  "+other=2.12.20",
		"@dicts.yaml:scala.versions": "=jvm-default=2.13.14",
		"@d.toml:a.res":              "=scala-2.13=2.13.14",
		"@?missing.json":             "",
		"@list.json":                 "error: Pants stops: @list.json does not hold a dict",
		"@nulls.json":                "error: Pants stops: @nulls.json holds a null, which Pants does not read",
		"@d.json:s":                  "error: Pants stops: @d.json is not a valid dict",
		"@big.txt":                   "error: Pants stops: @big.txt is a dict with an integer past 64 bits, on which Pants fails",
		"not a dict":                 "error: Pants stops: not a valid dict",
		"+ {'a': '1'}":               "error: Pants stops: not a valid dict",
		"{'a': None}":                "error: Pants stops: not a valid dict",
	} {
		if got := dict(in); got != want {
			t.Errorf("dict %s: %q, want %q", in, got, want)
		}
	}
}

func TestInterpolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("JVMUP_TEST_REPO", "https://env.example/m2")
	for _, k := range []string{"PANTS_CONFIG_FILES", "PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_COURSIER_REPOS", "PANTS_COURSIER_JVM_OPTIONS",
		"PANTS_JVM_DEFAULT_RESOLVE", "PANTS_SCALA_VERSION_FOR_RESOLVE", "PANTS_PANTS_WORKDIR", "PANTS_GLOBAL_PANTS_WORKDIR", "PANTS_PANTS_DISTDIR", "PANTS_GLOBAL_PANTS_DISTDIR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	for _, tc := range []struct {
		name  string
		toml  string
		env   map[string]string
		repos string
		props string
		warn  string
		stop  string
	}{
		{name: "env, buildroot and homedir",
			toml:  "[coursier]\nrepos = ['%(env.JVMUP_TEST_REPO)s']\njvm_options = ['-Dhome=%(homedir)s', '-Droot=%(buildroot)s']\n",
			repos: "https://env.example/m2", props: "home=HOME root=ROOT"},
		{name: "DEFAULT and the section's own values, recursively",
			toml:  "[DEFAULT]\nhost = 'default.example'\nbase = 'https://%(host)s'\n[coursier]\nhost = 'own.example'\nrepos = ['%(base)s/m2']\n",
			repos: "https://own.example/m2"},
		{name: "pants_workdir and pants_distdir",
			toml:  "[coursier]\njvm_options = ['-Dw=%(pants_workdir)s', '-Dd=%(pants_distdir)s']\n",
			props: "d=DIST w=WORK"},
		{name: "PANTS_PANTS_WORKDIR",
			toml:  "[coursier]\njvm_options = ['-Dw=%(pants_workdir)s']\n",
			env:   map[string]string{"PANTS_PANTS_WORKDIR": "/work"},
			props: "w=/work"},
		// Pants 2.33.2 stops with a ParseError of this text, also for a
		// section that names no option.
		{name: "an unknown placeholder stops Pants",
			toml:  "[coursier]\nrepos = ['%(nope)s']\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: Unknown value for placeholder `nope` in config file pants.toml, section coursier, key repos"},
		{name: "in any section",
			toml: "[unrelated_section]\nx = '%(nope)s'\n",
			stop: "Pants stops: Unknown value for placeholder `nope` in config file pants.toml, section unrelated_section, key x"},
		// Pants interpolates every string, also inside nested arrays and
		// the tables of an array (config.rs, recursively).
		{name: "an unknown placeholder in an array of tables",
			toml: "[other]\nvalues = [{message = '%(missing)s'}]\n",
			stop: "Pants stops: Unknown value for placeholder `missing` in config file pants.toml, section other, key values"},
		// Also in each table of an [[array]] of tables, not only the last
		// (Pants 2.33.2, #122).
		{name: "an unknown placeholder in an earlier table of an array of tables",
			toml: "[coursier]\nrepos = ['https://a.example/m2']\n[[other.values]]\nmessage = '%(missing)s'\n[[other.values]]\nmessage = 'ok'\n",
			stop: "Pants stops: Unknown value for placeholder `missing` in config file pants.toml, section other, key values"},
		{name: "an unknown placeholder in a nested array",
			toml: "[other]\nvalues = [['a', ['%(missing)s']], 1]\n",
			stop: "Pants stops: Unknown value for placeholder `missing` in config file pants.toml, section other, key values"},
		{name: "known placeholders in nested arrays",
			toml:  "[coursier]\nhost = 'n.example'\nother = [{u = 'https://%(host)s'}]\nrepos = ['https://%(host)s/m2']\n",
			repos: "https://n.example/m2"},
		{name: "a value that refers to itself",
			toml: "[coursier]\na = '%(a)s'\njvm_options = ['-Da=%(a)s']\n",
			stop: "Pants stops: placeholders that refer to each other in config file pants.toml, section coursier, key a"},
		{name: "two values that refer to each other, growing",
			toml: "[coursier]\na = '%(b)s'\nb = 'x%(a)s'\n",
			stop: "Pants stops: placeholders that refer to each other in config file pants.toml, section coursier, key a"},
		// Pants would expand these; jvmup's limits are not a reason it
		// stops.
		{name: "a long chain of placeholders",
			toml:  "[DEFAULT]\nc0 = '%(c1)s'\nc1 = '%(c2)s'\nc2 = '%(c3)s'\nc3 = '%(c4)s'\nc4 = '%(c5)s'\nc5 = '%(c6)s'\nc6 = '%(c7)s'\nc7 = '%(c8)s'\nc8 = '%(c9)s'\nc9 = '%(c10)s'\nc10 = '%(c11)s'\nc11 = '%(c12)s'\nc12 = '%(c13)s'\nc13 = '%(c14)s'\nc14 = '%(c15)s'\nc15 = '%(c16)s'\nc16 = '%(c17)s'\nc17 = '%(c18)s'\nc18 = '%(c19)s'\nc19 = '%(c20)s'\nc20 = '%(c21)s'\nc21 = '%(c22)s'\nc22 = '%(c23)s'\nc23 = '%(c24)s'\nc24 = '%(c25)s'\nc25 = '%(c26)s'\nc26 = '%(c27)s'\nc27 = '%(c28)s'\nc28 = '%(c29)s'\nc29 = '%(c30)s'\nc30 = '%(c31)s'\nc31 = '%(c32)s'\nc32 = '%(c33)s'\nc33 = '%(c34)s'\nc34 = '%(c35)s'\nc35 = '%(c36)s'\nc36 = '%(c37)s'\nc37 = '%(c38)s'\nc38 = '%(c39)s'\nc39 = '%(c40)s'\nc40 = 'https://chain.example/m2'\n[coursier]\nrepos = ['%(c0)s']\n",
			repos: "https://chain.example/m2"},
		{name: "a large value named many times",
			toml: "[DEFAULT]\nbig = '" + strings.Repeat("x", 1000) + "'\n[coursier]\njvm_options = ['-Da=" + strings.Repeat("%(big)s", 2000) + "']\n",
			warn: "jvmup skips a value: placeholders that expand past what jvmup reads in config file pants.toml, section coursier, key jvm_options",
			stop: "jvmup stops: placeholders that expand past what jvmup reads in config file pants.toml, section coursier, key jvm_options; jvmup does not know the option's value"},
		// Each item stays below the limit of a value; together they pass
		// that of the file (8 MiB written).
		{name: "many large items",
			toml: "[DEFAULT]\nbig = '" + strings.Repeat("x", 1000) + "'\n[coursier]\nrepos = [" + strings.Repeat("'"+strings.Repeat("%(big)s", 1000)+"',", 10) + "]\n",
			warn: "jvmup skips a value: placeholders that expand past what jvmup reads in config file pants.toml, section coursier, key repos",
			stop: "jvmup stops: placeholders that expand past what jvmup reads in config file pants.toml, section coursier, key repos; jvmup does not know the option's value"},
		// Another option past the limits leaves those jvmup needs alone.
		{name: "a large value elsewhere",
			toml:  "[DEFAULT]\nbig = '" + strings.Repeat("x", 1000) + "'\n[other]\nx = '" + strings.Repeat("%(big)s", 2000) + "'\n[coursier]\nrepos = ['https://a.example/m2']\n",
			repos: "https://a.example/m2",
			warn:  "jvmup skips a value: placeholders that expand past what jvmup reads in config file pants.toml, section other, key x"},
		// Pants stops at a string option of another TOML type (config.rs
		// FromValue), and does not fall back to [DEFAULT] or another file.
		{name: "an integer default_resolve",
			toml: "[DEFAULT]\ndefault_resolve = 'other'\n[jvm]\ndefault_resolve = 7\n",
			stop: "Pants stops: pants.toml: Expected [jvm] default_resolve to be a string but given a number"},
		{name: "a date default_resolve",
			toml: "[jvm]\ndefault_resolve = 1979-05-27\n",
			stop: "Pants stops: pants.toml: Expected [jvm] default_resolve to be a string but given a date or time"},
		{name: "a boolean default_resolve",
			toml: "[jvm]\ndefault_resolve = true\n",
			stop: "Pants stops: pants.toml: Expected [jvm] default_resolve to be a string but given a boolean"},
		{name: "an array default_resolve",
			toml: "[jvm]\ndefault_resolve = ['a']\n",
			stop: "Pants stops: pants.toml: Expected [jvm] default_resolve to be a string but given an array"},
		// A quoted key keeps its dot: "repos.add" is not an edit of repos
		// (#122; Pants then fails on the unknown option, which jvmup does
		// not check).
		{name: "a quoted key with a dot",
			toml:  "[coursier]\nrepos = ['https://a.example/m2']\n\"repos.add\" = ['https://b.example/m2']\n",
			repos: "https://a.example/m2"},
		// An [[array]] of tables is an array of tables, not a table (Pants
		// 2.33.2: "Expected repos to be an array of strings but given
		// [{ add = [...] }] containing non-string item", #122).
		{name: "an array of tables as a list option",
			toml:  "[[coursier.repos]]\nadd = ['https://b.example/m2']\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: pants.toml: Expected repos to be an array of strings but given an array containing a non-string item"},
		{name: "environment values are not interpolated",
			toml:  "",
			env:   map[string]string{"PANTS_COURSIER_JVM_OPTIONS": "-Dx=%(buildroot)s"},
			props: "x=%(buildroot)s"},
		{name: "a DEFAULT value is the option's fallback",
			toml:  "[DEFAULT]\ndefault_resolve = 'other'\nrepos = ['https://default.example/m2']\n[scala]\nversion_for_resolve = { other = '2.12.20' }\n",
			repos: "https://default.example/m2"},
		{name: "DEFAULT edits before the section's",
			toml:  "[DEFAULT]\nrepos = ['https://default.example/m2']\n[coursier]\nrepos.add = ['https://own.example/m2']\n",
			repos: "https://default.example/m2,https://own.example/m2"},
		{name: "@file in pants.toml after interpolation",
			toml:  "[coursier]\nrepos = '@%(buildroot)s/repos.json'\n",
			repos: "https://file.example/m2"},
		{name: "@file in the environment",
			toml:  "",
			env:   map[string]string{"PANTS_COURSIER_REPOS": "@repos.json"},
			repos: "https://file.example/m2"},
		{name: "a missing @file",
			toml:  "",
			env:   map[string]string{"PANTS_COURSIER_REPOS": "@missing.json"},
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: PANTS_COURSIER_REPOS: [coursier].repos: @missing.json cannot be read"},
		// Pants stops at a list option of another shape (config.rs
		// get_list_from_section and extract_list).
		{name: "repos.add as a string",
			toml:  "[coursier]\nrepos.add = 'https://repo.example/m2'\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: pants.toml: Expected repos.add to be a toml array or Python sequence, but given a string."},
		// The type error names types only: a value may hold a secret.
		{name: "jvm_options.add as a string with a password",
			toml:  "[coursier]\njvm_options.add = '-Dhttps.proxyPassword=pw-sentinel'\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: pants.toml: Expected jvm_options.add to be a toml array or Python sequence, but given a string."},
		{name: "repos with a number",
			toml:  "[coursier]\nrepos = ['https://repo.example/m2', 7]\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: pants.toml: Expected repos to be an array of strings but given an array containing a non-string item"},
		{name: "repos as a number",
			toml:  "[coursier]\nrepos = 7\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: pants.toml: Expected repos to be a toml array or Python sequence, but given a number."},
		{name: "repos as a table with another key",
			toml:  "[coursier.repos]\nadd = ['https://a.example/m2']\nreplace = ['https://b.example/m2']\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "Pants stops: pants.toml: Expected repos to contain an 'add' element, a 'remove' element or both but found: add, replace"},
		{name: "repos.add in an inline table",
			toml:  "[coursier]\nrepos = { add = ['https://a.example/m2'], remove = ['https://repo1.maven.org/maven2'] }\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,https://a.example/m2"},
		{name: "pantsrc_files from YAML with an alias",
			toml:  "[GLOBAL]\npantsrc_files = '@anchor.yaml'\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "jvmup stops: pants.toml: the value of [GLOBAL].pantsrc_files was skipped: @anchor.yaml uses YAML that jvmup does not read (line 1: anchors are not supported); jvmup does not know the option's value"},
		// serde_yaml reads anchors, jvmup does not: the repositories are
		// not known, so jvmup does not fall back to Maven Central.
		{name: "repositories from YAML with anchors",
			toml:  "[coursier]\nrepos = '@anchor.yaml'\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			stop:  "jvmup stops: pants.toml: the value of [coursier].repos was skipped: @anchor.yaml uses YAML that jvmup does not read (line 1: anchors are not supported); jvmup does not know the option's value"},
		{name: "an IPv6 repository in the environment",
			env:   map[string]string{"PANTS_COURSIER_REPOS": `["https://[::1]:8443/m2"]`},
			repos: "https://[::1]:8443/m2"},
		{name: "PANTS_CONFIG_FILES from a file",
			toml:  "[coursier]\nrepos = ['https://toml.example/m2']\n",
			env:   map[string]string{"PANTS_CONFIG_FILES": "@configs.txt"},
			repos: "https://ci.example/m2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"pants.toml": tc.toml, "repos.json": `["https://file.example/m2"]`,
				"configs.txt": "+['ci.toml']", "anchor.yaml": "- &b https://a.example/m2\n- *b\n", "ci.toml": "[coursier]\nrepos = ['https://ci.example/m2']\n"})
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := readConfig(filepath.Join(dir, "pants.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == "windows" && strings.Contains(tc.toml, "@%(buildroot)s") {
				// The drive letter's ":" would start a trail, in Pants too.
				t.Skip("an absolute @file path on Windows")
			}
			fix := strings.NewReplacer("ROOT", dir, "HOME", home, "DIST", filepath.Join(dir, "dist"), "WORK", filepath.Join(dir, ".pants.d")).Replace
			if tc.repos != "" {
				if got := repoIDs(model.Module{Repositories: cfg.repos}); got != fix(tc.repos) {
					t.Errorf("repos %s, want %s (warnings %q)", got, fix(tc.repos), cfg.warnings)
				}
			}
			var props []string
			for k, v := range cfg.jvmProperties {
				props = append(props, k+"="+v)
			}
			slices.Sort(props)
			if got := strings.Join(props, " "); got != fix(tc.props) {
				t.Errorf("properties %q, want %q", got, fix(tc.props))
			}
			if got := strings.Join(cfg.warnings, "\n"); got != tc.warn {
				t.Errorf("warnings %q, want %q", got, tc.warn)
			}
			if cfg.stop != tc.stop {
				t.Errorf("stop %q, want %q", cfg.stop, tc.stop)
			}
			if strings.Contains(cfg.stop+strings.Join(cfg.warnings, "\n"), "pw-sentinel") {
				t.Errorf("a configured value in a message: %q %q", cfg.stop, cfg.warnings)
			}
			if tc.name == "a DEFAULT value is the option's fallback" && (cfg.defaultResolve != "other" || cfg.scala.known["other"] != "2.12.20") {
				t.Errorf("resolve %q scala %v", cfg.defaultResolve, cfg.scala)
			}
		})
	}
}

// [scala].version_for_resolve is a dict option: a TOML table or "{...}"
// replaces it, {add = {...}} and "+{...}" add to it, source after source.
func TestScalaVersionForResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{"PANTS_CONFIG_FILES", "PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_SCALA_VERSION_FOR_RESOLVE"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	for _, tc := range []struct {
		name, toml, rc, env, want string
	}{
		{name: "a table", toml: "[scala.version_for_resolve]\n\"scala-2.13\" = '2.13.14'\na = '3.3.4'\n", want: "a=3.3.4 scala-2.13=2.13.14"},
		{name: "a later table replaces", toml: "[scala]\nversion_for_resolve = { a = '1', b = '2' }\n", rc: "[scala]\nversion_for_resolve = { c = '3' }\n", want: "c=3"},
		{name: "add adds", toml: "[scala]\nversion_for_resolve = { a = '1', b = '2' }\n", rc: "[scala]\nversion_for_resolve.add = { b = '3', c = '4' }\n", want: "a=1 b=3 c=4"},
		{name: "add with another key replaces", toml: "[scala]\nversion_for_resolve = { a = '1' }\n", rc: "[scala]\nversion_for_resolve = { add = { b = '2' }, c = '3' }\n", want: "c=3"},
		{name: "an empty table clears", toml: "[scala]\nversion_for_resolve = { a = '1' }\n", rc: "[scala]\nversion_for_resolve = {}\n", want: ""},
		{name: "a string replaces", toml: "[scala]\nversion_for_resolve = { a = '1' }\n", env: "{'b': '2'}", want: "b=2"},
		{name: "a +string adds", toml: "[scala]\nversion_for_resolve = { a = '1' }\n", env: "+{'b': '2'}", want: "a=1 b=2"},
		{name: "a +string in pants.toml", toml: "[scala]\nversion_for_resolve = \"+{'b': '2'}\"\n", want: "b=2"},
		{name: "a file", toml: "[scala]\nversion_for_resolve = { a = '1' }\n", env: "@versions.json", want: "x=2.13.14"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"pants.toml": tc.toml, "versions.json": `{"x": "2.13.14"}`}
			if tc.rc != "" {
				files[".pants.rc"] = tc.rc
			}
			write(t, dir, files)
			if tc.env != "" {
				t.Setenv("PANTS_SCALA_VERSION_FOR_RESOLVE", tc.env)
			}
			cfg, err := readConfig(filepath.Join(dir, "pants.toml"))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for k, v := range cfg.scala.known {
				got = append(got, k+"="+v)
			}
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want || len(cfg.warnings) > 0 {
				t.Errorf("got %q, want %q (warnings %q)", got, tc.want, cfg.warnings)
			}
		})
	}
}

// A PANTS_CONFIG_FILES value Pants cannot use stops it, and jvmup.
func TestConfigFilesErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"pants.toml": ""})
	for v, want := range map[string]string{
		"+[":            "PANTS_CONFIG_FILES: Pants stops: not a valid string list",
		"@missing.json": "PANTS_CONFIG_FILES: Pants stops: @missing.json cannot be read",
	} {
		t.Setenv("PANTS_CONFIG_FILES", v)
		if _, err := readConfig(filepath.Join(dir, "pants.toml")); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", v, err, want)
		}
	}
}

// A long chain of placeholders past jvmup's rounds fails each of its
// values; jvmup follows each name once per section to tell a cycle (Pants
// stops) from its own limit, not once per value (quadratic: 20,000 values
// took over 20 s; now well under one).
func TestInterpolationChainLinear(t *testing.T) {
	const n = 20000
	var b strings.Builder
	b.WriteString("[DEFAULT]\n")
	for i := range n {
		fmt.Fprintf(&b, "c%d = '%%(c%d)s'\n", i, i+1)
	}
	fmt.Fprintf(&b, "c%d = 'end'\n", n)
	values, err := readTOML("pants.toml", b.String())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []string, 1)
	go func() {
		w, _ := interpolate("pants.toml", values, nil)
		done <- w
	}()
	select {
	case w := <-done:
		if len(w) != n-maxInterpolation+1 || !strings.HasPrefix(w[0], "jvmup skips a value: ") {
			t.Errorf("%d warnings, first %q", len(w), w[0])
		}
	case <-time.After(20 * time.Second):
		t.Fatal("interpolation took over 20 s")
	}
}

// A plain YAML scalar is a boolean, an integer or a float where serde_yaml
// 0.9 reads it as one (visit_untagged_scalar), else a string.
func TestYAMLTyped(t *testing.T) {
	for v, want := range map[string]bool{
		"true": true, "False": true, "TRUE": true, "yes": false, "tRUE": false,
		"7": true, "-7": true, "+7": true, "0": true, "-0": true, "007": false, "-007": false, "+-7": false, "++7": false,
		"0x1f": true, "0x1F": true, "-0x1f": true, "+0x1f": true, "0X1f": false, "0x": false, "0x+1": false, "0xg": false,
		"0o17": true, "0o8": false, "0b101": true, "0b2": false,
		"340282366920938463463374607431768211455": true, // u128 max
		"0x" + strings.Repeat("f", 32):            true,
		"0x1" + strings.Repeat("0", 32):           false, // past u128, not a float
		"-0x8" + strings.Repeat("0", 31):          true,  // i128 min
		"-0x8" + strings.Repeat("0", 30) + "1":    false,
		"1.5":                                     true, "-1.5": true, "+1.5": true, "1.": true, ".5": true, "1e5": true, "1.5E-3": true, "0123.5": true,
		".inf": true, "-.Inf": true, "+.INF": true, ".nan": true, "-.nan": false, "inf": false, "nan": false, "infinity": false,
		"1e999": false, "1_000": false, "1.2.3": false, "2.13.14": false, ".": false, "e5": false, "1e": false, "": false,
		"https://repo.example/m2": false, "jvm-default": false,
	} {
		if got := yamlTyped(v); got != want {
			t.Errorf("yamlTyped(%q) = %v, want %v", v, got, want)
		}
	}
}

// A [scala].version_for_resolve value jvmup cannot read leaves the Scala
// version of the resolves it may set unknown: their scala_artifacts are
// unchecked, not looked up with the default suffix (#51).
func TestScalaVersionUnknown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, k := range []string{"PANTS_CONFIG_FILES", "PANTS_PANTSRC", "PANTS_PANTSRC_FILES", "PANTS_SCALA_VERSION_FOR_RESOLVE", "PANTS_JVM_DEFAULT_RESOLVE"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	// A chain of placeholders past jvmup's 64 rounds.
	var chain strings.Builder
	chain.WriteString("[DEFAULT]\n")
	for i := range 70 {
		fmt.Fprintf(&chain, "c%d = '%%(c%d)s'\n", i, i+1)
	}
	chain.WriteString("c70 = '3.3.4'\n")
	const past = "jvmup skips a value: placeholders that expand past what jvmup reads in config file pants.toml, section scala, key "
	const deep = "pants.toml: the value of [scala].version_for_resolve was skipped: jvmup skips a value: @deep.txt is a dict nested deeper than 1000 levels, past what jvmup reads"
	build := `scala_artifact(group = "g", artifact = "a", version = "1")
scala_artifact(group = "g", artifact = "b", version = "1", resolve = "other")
`
	for _, tc := range []struct {
		name, toml, rc, env, want, stop string
	}{
		{name: "an entry left unread",
			toml: chain.String() + "[scala.version_for_resolve]\njvm-default = '%(c0)s'\nother = '3.3.4'\n",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: " + past + "version_for_resolve.jvm-default) @1\ng:b_3:1 name=b @2"},
		{name: "an inline entry left unread",
			toml: chain.String() + "[scala]\nversion_for_resolve = { other = '%(c0)s', jvm-default = '2.12.20' }\n",
			want: "g:a_2.12:1 name=a @1\ng:b:1 (the Scala version of resolve other is not known: " + past + "version_for_resolve.other) @2"},
		{name: "an added entry left unread",
			toml: chain.String() + "[scala]\nversion_for_resolve = { jvm-default = '2.12.20', other = '2.12.20' }\n",
			rc:   chain.String() + "[scala]\nversion_for_resolve.add = { other = '%(c0)s' }\n",
			want: "g:a_2.12:1 name=a @1\ng:b:1 (the Scala version of resolve other is not known: jvmup skips a value: placeholders that expand past what jvmup reads in config file .pants.rc, section scala, key version_for_resolve.add.other) @2"},
		{name: "a later table replaces an unread entry",
			toml: chain.String() + "[scala.version_for_resolve]\njvm-default = '%(c0)s'\n",
			rc:   "[scala]\nversion_for_resolve = { jvm-default = '3.3.4' }\n",
			want: "g:a_3:1 name=a @1\ng:b_2.13:1 name=b @2"},
		{name: "a later add sets an unread entry",
			toml: chain.String() + "[scala.version_for_resolve]\njvm-default = '%(c0)s'\n",
			env:  "+{'jvm-default': '3.3.4'}",
			want: "g:a_3:1 name=a @1\ng:b_2.13:1 name=b @2"},
		{name: "a string value left unread",
			toml: chain.String() + "[scala]\nversion_for_resolve = '%(c0)s'\n",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: " + past + "version_for_resolve) @1\ng:b:1 (the Scala version of resolve other is not known: " + past + "version_for_resolve) @2"},
		{name: "an add after an unread string value",
			toml: chain.String() + "[scala]\nversion_for_resolve = '%(c0)s'\n",
			env:  "+{'other': '3.3.4'}",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: " + past + "version_for_resolve) @1\ng:b_3:1 name=b @2"},
		// Pants stops at a dict string its grammar does not accept
		// (Problem parsing ... dict value), and panics at an integer past
		// 64 bits; checked with Pants 2.33.2 (#68).
		{name: "a dict string Pants does not parse",
			toml: "",
			env:  "+{'other': '2.12.20'} trailing",
			stop: "Pants stops: PANTS_SCALA_VERSION_FOR_RESOLVE: [scala].version_for_resolve: not a valid dict"},
		{name: "None, which Pants' grammar does not have",
			toml: "[scala]\nversion_for_resolve = \"{'jvm-default': '3.3.4', 'other': None}\"\n",
			stop: "Pants stops: pants.toml: [scala].version_for_resolve: not a valid dict"},
		{name: "an integer past 64 bits",
			toml: "[scala]\nversion_for_resolve = \"{'jvm-default': '3.3.4', 'other': [99999999999999999999]}\"\n",
			stop: "Pants stops: pants.toml: [scala].version_for_resolve: a dict with an integer past 64 bits, on which Pants fails"},
		// TOML escapes and a line-ending backslash are decoded before the
		// dict is parsed (checked with Pants 2.33.2).
		{name: "TOML escapes in a dict string",
			toml: "[scala]\nversion_for_resolve = \"\"\"{'jvm\\u002ddefault': \\\n  '3.3.4', 'other': '2.12.20'}\"\"\"\n",
			want: "g:a_3:1 name=a @1\ng:b_2.12:1 name=b @2"},
		// Nesting past jvmup's limit is skipped, not a reason Pants stops.
		{name: "a dict nested past jvmup's limit",
			toml: "[scala]\nversion_for_resolve = '@deep.txt'\n",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: " + deep + ") @1\ng:b:1 (the Scala version of resolve other is not known: " + deep + ") @2"},
		{name: "a dict in DEFAULT Pants does not parse",
			toml: "[DEFAULT]\nversion_for_resolve = \"{'a': 1e5}\"\n",
			stop: "Pants stops: pants.toml: [scala].version_for_resolve: not a valid dict"},
		// Pants returns dict values as parsed; ScalaVersion.parse fails on
		// one that is not a string.
		{name: "a value that is not a string",
			toml: "[scala]\nversion_for_resolve = { other = 3, jvm-default = '2.12.20' }\n",
			want: "g:a_2.12:1 name=a @1\ng:b:1 (the Scala version of resolve other is not known: pants.toml: [scala].version_for_resolve gives other a value that is not a string) @2"},
		// A value Python takes as false is none: the default version.
		{name: "values Python takes as false",
			toml: "[scala]\nversion_for_resolve = { other = '3.3.4', jvm-default = '3.3.4' }\n",
			rc:   "[scala]\nversion_for_resolve.add = { other = false, jvm-default = 0.0 }\n",
			want: "g:a_2.13:1 name=a @1\ng:b_2.13:1 name=b @2"},
		{name: "empty values",
			toml: "[scala]\nversion_for_resolve = { other = [], jvm-default = {} }\n",
			want: "g:a_2.13:1 name=a @1\ng:b_2.13:1 name=b @2"},
		{name: "Python values taken as false",
			toml: "[scala]\nversion_for_resolve = { other = '3.3.4', jvm-default = '3.3.4' }\n",
			env:  "+{'other': fAlSe, 'jvm-default': -0.0e+5}",
			want: "g:a_2.13:1 name=a @1\ng:b_2.13:1 name=b @2"},
		{name: "Python values taken as true",
			toml: "[scala]\nversion_for_resolve = { other = '3.3.4', jvm-default = '3.3.4' }\n",
			env:  "+{'other': True, 'jvm-default': [0]}",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: PANTS_SCALA_VERSION_FOR_RESOLVE: [scala].version_for_resolve gives jvm-default a value that is not a string) @1\ng:b:1 (the Scala version of resolve other is not known: PANTS_SCALA_VERSION_FOR_RESOLVE: [scala].version_for_resolve gives other a value that is not a string) @2"},
		{name: "values that are not strings after an unread string",
			toml: chain.String() + "[scala]\nversion_for_resolve = '%(c0)s'\n",
			env:  "+{'other': False}",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: " + past + "version_for_resolve) @1\ng:b_2.13:1 name=b @2"},
		// A key beside add, even one left unread, makes the table replace
		// the dict (config.rs get_dict_from_section).
		{name: "an unread entry beside add",
			toml: chain.String() + "[scala]\nversion_for_resolve = { other = '3.3.4' }\n",
			rc:   chain.String() + "[scala]\nversion_for_resolve = { add = { x = '3.3.4' }, jvm-default = '%(c0)s' }\n",
			want: "g:a:1 (the Scala version of resolve jvm-default is not known: jvmup skips a value: placeholders that expand past what jvmup reads in config file .pants.rc, section scala, key version_for_resolve.jvm-default) @1\ng:b_2.13:1 name=b @2"},
		{name: "a YAML number from a file",
			toml: "[scala]\nversion_for_resolve = '@versions.yaml:scala'\n",
			want: "g:a_2.13:1 name=a @1\ng:b:1 (the Scala version of resolve other is not known: pants.toml: [scala].version_for_resolve gives other a value that is not a string) @2"},
		// Pants stops at a dict option of another TOML type (config.rs
		// get_dict_from_section).
		{name: "an array",
			toml: "[scala]\nversion_for_resolve = ['3.3.4']\n",
			stop: "Pants stops: pants.toml: Expected version_for_resolve to be a toml table or Python dict, but given an array."},
		{name: "a number in DEFAULT",
			toml: "[DEFAULT]\nversion_for_resolve = 3\n",
			stop: "Pants stops: pants.toml: Expected version_for_resolve to be a toml table or Python dict, but given a number."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"pants.toml": tc.toml, "BUILD": build, "versions.yaml": "scala:\n  jvm-default: '2.13.16'\n  other: 3.3\n",
				"deep.txt": "{'a': " + strings.Repeat("[", maxDictDepth) + strings.Repeat("]", maxDictDepth) + "}"}
			if tc.rc != "" {
				files[".pants.rc"] = tc.rc
			}
			write(t, dir, files)
			if tc.env != "" {
				t.Setenv("PANTS_SCALA_VERSION_FOR_RESOLVE", tc.env)
			}
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if tc.stop != "" {
				want = "g:a_2.13:1 name=a (" + tc.stop + ") @1\ng:b_2.13:1 name=b (" + tc.stop + ") @2"
			}
			if got := summary(p.Modules[0]); got != want {
				t.Errorf("deps:\n%s\nwant\n%s\nwarnings %q", got, want, p.Warnings)
			}
		})
	}
}

// Pants reads a typed YAML file as a map of its untagged Val: it stops at
// a key below the top-level map that is not a string, and at an integer
// past 64 bits that fits in 128 (#68). Each case was run through Pants
// 2.33.2 (help-advanced coursier with repos = "@case.yaml:repos").
func TestYAMLValuesPantsRefuses(t *testing.T) {
	const repos = "repos:\n  - https://repo.example/m2\n"
	for _, tc := range []struct {
		name, yaml, stop string
	}{
		{"an integer key in a flow map", repos + "extra: {7: x}\n", "has a map key that is not a string at line 3"},
		{"a quoted key in a flow map", repos + "extra: {\"7\": x}\n", ""},
		{"an integer key", repos + "extra:\n  7: x\n", "has a map key that is not a string at line 4"},
		{"a boolean key", repos + "extra:\n  true: x\n", "has a map key that is not a string at line 4"},
		{"a float key", repos + "extra:\n  1.5: x\n", "has a map key that is not a string at line 4"},
		{"a hex key", repos + "extra:\n  0x10: x\n", "has a map key that is not a string at line 4"},
		{"an infinite key", repos + "extra:\n  .inf: x\n", "has a map key that is not a string at line 4"},
		{"a null key", repos + "extra:\n  ~: x\n", "has a map key that is not a string at line 4"},
		{"a null word key", repos + "extra:\n  null: x\n", "has a map key that is not a string at line 4"},
		{"a key past 128 bits", repos + "extra:\n  340282366920938463463374607431768211456: x\n", "has a map key that is not a string at line 4"},
		{"a key in a map in a list", repos + "extra:\n  - 7: x\n", "has a map key that is not a string at line 4"},
		{"a single-quoted key", repos + "extra:\n  '7': x\n", ""},
		{"leading zeros: a string key", repos + "extra:\n  007: x\n", ""},
		{"top-level keys are strings", repos + "7: x\ntrue: y\n~: z\n", ""},
		{"u64 max", repos + "big: 18446744073709551615\n", ""},
		{"i64 min", repos + "big: -9223372036854775808\n", ""},
		{"2^64", repos + "big: 18446744073709551616\n", "has an integer past 64 bits at line 3"},
		{"+2^64", repos + "big: +18446744073709551616\n", "has an integer past 64 bits at line 3"},
		{"2^64 in hex", repos + "big: 0x10000000000000000\n", "has an integer past 64 bits at line 3"},
		{"below i64 min", repos + "big: -9223372036854775809\n", "has an integer past 64 bits at line 3"},
		{"below i64 min in hex", repos + "big: -0x8000000000000001\n", "has an integer past 64 bits at line 3"},
		{"u128 max", repos + "big: 340282366920938463463374607431768211455\n", "has an integer past 64 bits at line 3"},
		{"i128 min", repos + "big: -170141183460469231731687303715884105728\n", "has an integer past 64 bits at line 3"},
		{"2^128: a float", repos + "big: 340282366920938463463374607431768211456\n", ""},
		{"below i128 min: a float", repos + "big: -170141183460469231731687303715884105729\n", ""},
		{"quoted", repos + "big: \"18446744073709551616\"\n", ""},
		{"leading zero: a string", repos + "big: 018446744073709551616\n", ""},
		{"nested in a list", repos + "big:\n  - a: [18446744073709551616]\n", "has an integer past 64 bits at line 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, map[string]string{"case.yaml": tc.yaml})
			edits, err := expandList(root, "@case.yaml:repos")
			want := "=https://repo.example/m2"
			if tc.stop != "" {
				want = "error: Pants stops: @case.yaml " + tc.stop + ", which Pants does not read"
			}
			got := ""
			if err != nil {
				got = "error: " + err.Error()
			} else if len(edits) == 1 {
				got = string(edits[0].action) + strings.Join(edits[0].items, ",")
			}
			if got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
	// Without a trail Pants reads a list of strings: any scalar is one.
	root := t.TempDir()
	write(t, root, map[string]string{"list.yaml": "- https://repo.example/m2\n- 18446744073709551616\n"})
	if edits, err := expandList(root, "@list.yaml"); err != nil || len(edits) != 1 || strings.Join(edits[0].items, ",") != "https://repo.example/m2,18446744073709551616" {
		t.Errorf("list without a trail: %v, %v", edits, err)
	}
	// A dict option reads the whole file as typed.
	write(t, root, map[string]string{"dict.yaml": "jvm-default: '3.3.4'\nother: {1: x}\n"})
	if _, err := expandDict(root, "@dict.yaml"); err == nil || err.Error() != "Pants stops: @dict.yaml has a map key that is not a string at line 2, which Pants does not read" {
		t.Errorf("dict: %v", err)
	}
}

// Pants' dict_edit grammar (parse.rs). Each case was run through Pants
// 2.33.2 as [scala].version_for_resolve (#68): "syntax" for its "Problem
// parsing ... dict value", "int" for its panic on an integer past 64 bits.
func TestParseDictEdit(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"+{'jvm-default': '2.13'} trailing", "syntax"},
		{"{'a': '2.13',}", "=a=s:2.13"},
		{"{,}", "="},
		{"{ , }", "="},
		{"{}", "="},
		{"  {'a':'1'}  ", "=a=s:1"},
		{" +{'a': '1'}", "+a=s:1"},
		{"+ {'a': '1'}", "syntax"},
		{"+\n{'a': '1'}", "syntax"},
		{"", "syntax"},
		{"   ", "syntax"},
		{"{\"a\": '1'}", "=a=s:1"},
		{"{ 'a' :\n'1' , }", "=a=s:1"},
		{"{'a\nb': '1'}", "=a\nb=s:1"},
		{"{'a':'1','a':'2'}", "=a=s:2"},
		{"{a: '1'}", "syntax"},
		{"{1: '2'}", "syntax"},
		{"{'a': 1,, }", "syntax"},
		{"{'a': 'x' 'y'}", "syntax"},
		{"{'a': '1' 'b': 99999999999999999999}", "syntax"},
		// Values.
		{"{'a': tRuE, 'b': FALSE}", "=a=o b=o:false"},
		{"{'a': true }", "=a=o"},
		{"{'a': truex}", "syntax"},
		{"{'a': None}", "syntax"},
		{"{'a': 1.0e+5}", "=a=o"},
		{"{'a': 1.e+5}", "=a=o"},
		{"{'a': 1.}", "=a=o"},
		{"{'a': 1.0e5}", "syntax"},
		{"{'a': 1e5}", "syntax"},
		{"{'a': .5}", "syntax"},
		{"{'a': 1.0e+999}", "=a=o"},
		{"{'a': -0.0e+5}", "=a=o:false"},
		{"{'a': 1_000}", "=a=o"},
		{"{'a': 1_}", "syntax"},
		{"{'a': 1_0.5_5e-1_0}", "=a=o"},
		{"{'a': -1, 'b': +1, 'c': 0}", "=a=o b=o c=o:false"},
		{"{'a': 9223372036854775807}", "=a=o"},
		{"{'a': -9223372036854775808}", "=a=o"},
		{"{'a': 9223372036854775808}", "int"},
		{"{'a': 99999999999999999999}", "int"},
		{"{'a': [99999999999999999999]}", "int"},
		{"{'a': 99999999999999999999.5}", "=a=o"},
		{"{'a': -99999999999999999999.}", "=a=o"},
		{"{'a': [1, 'x',], 'b': (1,), 'c': [,]}", "=a=l:2 b=l:1 c=l:0"},
		{"{'a': [, ]}", "=a=l:0"},
		{"{'a': [ , ]}", "syntax"},
		{"{'a': ( , )}", "syntax"},
		{"{'a': ( 1 , [ 'x' ] ) }", "=a=l:2"},
		{"{'a': {'b': 1}, 'c': {}}", "=a=d:1 c=d:0"},
		{"{'a':\t{'b': '1'}}", "=a=d:1"},
		// Python escapes.
		{"{'a': '\\xzz'}", "syntax"},
		{"{'a': '\\d'}", "=a=s:\\d"},
		{"{'a': '\\101'}", "=a=s:A"},
		{"{'a': '\\x+f'}", "=a=s:\x0f"},
	} {
		e, err := parseDictEdit(tc.in)
		got := ""
		switch {
		case errors.Is(err, errDictSyntax):
			got = "syntax"
		case errors.Is(err, errDictInt):
			got = "int"
		case err != nil:
			got = err.Error()
		default:
			var items []string
			for k, v := range e.items {
				item := k + "=" + string(v.kind)
				switch v.kind {
				case 's':
					item += ":" + v.str
				case 'l':
					item += fmt.Sprintf(":%d", len(v.list))
				case 'd':
					item += fmt.Sprintf(":%d", len(v.dict))
				}
				if v.kind == 'o' && v.isFalsy() {
					item += ":false"
				}
				items = append(items, item)
			}
			slices.Sort(items)
			got = string(e.action) + strings.Join(items, " ")
		}
		if got != tc.want {
			t.Errorf("parseDictEdit(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Deep nesting stops at jvmup's limit, not at the stack (#68).
func TestParseDictEditDepth(t *testing.T) {
	ok := "{'a': " + strings.Repeat("[", maxDictDepth-1) + strings.Repeat("]", maxDictDepth-1) + "}"
	if _, err := parseDictEdit(ok); err != nil {
		t.Errorf("%d levels: %v", maxDictDepth, err)
	}
	for _, s := range []string{
		"{'a': " + strings.Repeat("[", maxDictDepth) + strings.Repeat("]", maxDictDepth) + "}",
		"{'a': " + strings.Repeat("(", 1<<20),
		strings.Repeat("{'a': ", 1<<20),
	} {
		if _, err := parseDictEdit(s); !errors.Is(err, errDictDepth) {
			t.Errorf("%.20s...: %v", s, err)
		}
	}
}

// Compact maps in flow lists ([key: value]) and keys that repeat (#95).
// Each case was run through Pants 2.33.2 (help-advanced coursier with
// repos set to the value): a repeated key takes the last value, but a
// null or a value Pants refuses under a replaced key still stops it.
func TestFileCompactMapsAndRepeatedKeys(t *testing.T) {
	const repos = "repos:\n  - https://repo.example/m2\n"
	const ok = "=https://repo.example/m2"
	stop := func(file, why string) string {
		return "error: Pants stops: @" + file + " " + why + ", which Pants does not read"
	}
	for _, tc := range []struct {
		name, file, content, value, want string
	}{
		{"a compact map", "c.yaml", repos + "extra: [a: x]\n", "@c.yaml:repos", ok},
		{"compact maps of every kind", "c.yaml", repos + "extra: [a: x, b, c: [1, 2], d: {e: f}, \"g\":h, i:j, 'k': l]\n", "@c.yaml:repos", ok},
		{"a compact map over two lines", "c.yaml", repos + "extra: [a: x,\n  b: y]\n", "@c.yaml:repos", ok},
		{"an explicit key", "c.yaml", repos + "extra: [? a : x]\n", "@c.yaml:repos", ok},
		{"a quoted number key", "c.yaml", repos + "extra: [\"7\": x]\n", "@c.yaml:repos", ok},
		{"a number key", "c.yaml", repos + "extra: [7: x]\n", "@c.yaml:repos", stop("c.yaml", "has a map key that is not a string at line 3")},
		{"a boolean key", "c.yaml", repos + "extra: [true: x]\n", "@c.yaml:repos", stop("c.yaml", "has a map key that is not a string at line 3")},
		{"no value", "c.yaml", repos + "extra: [a: ]\n", "@c.yaml:repos", stop("c.yaml", "holds a null")},
		{"an integer past 64 bits", "c.yaml", repos + "extra: [a: 18446744073709551616]\n", "@c.yaml:repos", stop("c.yaml", "has an integer past 64 bits at line 3")},
		{"no key", "c.yaml", repos + "extra: [: x]\n", "@c.yaml:repos", "error: Pants stops: @c.yaml is not valid YAML"},
		{"two colons", "c.yaml", repos + "extra: [a: x: y]\n", "@c.yaml:repos", "error: Pants stops: @c.yaml is not valid YAML"},
		{"an at sign value", "c.yaml", repos + "extra: [key: @bad]\n", "@c.yaml:repos", "error: Pants stops: @c.yaml is not valid YAML"},
		{"a list item value", "c.yaml", repos + "extra: [key: - value]\n", "@c.yaml:repos", "error: Pants stops: @c.yaml is not valid YAML"},
		{"a quoted value right after a quoted key", "c.yaml", repos + "extra: [\"key\":\"x # y\"]\n", "@c.yaml:repos", ok},
		{"a map in the list", "c.yaml", "repos: [https://repo.example/m2, \"a\":x]\n", "@c.yaml:repos", "error: Pants stops: @c.yaml does not hold a list of strings"},
		{"a colon inside a scalar", "c.yaml", "repos: [https://repo.example/m2, a:x]\n", "@c.yaml:repos", ok + ",a:x"},
		{"a map in a list without a trail", "c.yaml", "[a: x]\n", "@c.yaml", "error: Pants stops: @c.yaml does not hold a list of strings"},
		// serde_yaml reads a key that is a list or a map, and Pants then
		// stops (#152); an explicit key that is a scalar it reads.
		{"a list key", "c.yaml", repos + "extra: [[a]: x]\n", "@c.yaml:repos", "error: Pants stops: @c.yaml has a map key that is not a string at line 3, which Pants does not read"},
		{"an explicit list key in a flow map", "c.yaml", repos + "extra: {?[a]: x}\n", "@c.yaml:repos", "error: Pants stops: @c.yaml has a map key that is not a string at line 3, which Pants does not read"},
		{"an explicit block list key", "c.yaml", repos + "? [a]\n: x\n", "@c.yaml:repos", "error: Pants stops: @c.yaml has a map key that is not a string at line 3, which Pants does not read"},
		{"a map key in a list without a trail", "c.yaml", "- https://repo.example/m2\n- {?[a]: x}\n", "@c.yaml", "error: Pants stops: @c.yaml has a map key that is not a string at line 2, which Pants does not read"},
		{"an explicit block key", "c.yaml", repos + "? a\n: x\n", "@c.yaml:repos", ok},
		// libyaml takes a '#' right after a token as a comment, and a
		// comment ends a plain scalar (checked with Pants 2.33.2, #152).
		{"a comment after a comma", "c.yaml", "[https://repo.example/m2,#c\n https://b.example/m2]\n", "@c.yaml", ok + ",https://b.example/m2"},
		{"a comment after a quoted scalar", "c.yaml", "- \"https://repo.example/m2\"#c\n", "@c.yaml", ok},
		{"a comment that ends a flow scalar", "c.yaml", "[https://repo.example/m2 # c\nhttps://b.example/m2]\n", "@c.yaml", "error: Pants stops: @c.yaml is not valid YAML"},
		{"a comment line in a plain scalar", "c.yaml", "x: a\n  # c\n  b\n" + repos, "@c.yaml:repos", "error: Pants stops: @c.yaml is not valid YAML"},
		{"a '%' in a quoted scalar over lines", "c.yaml", "[\"https://repo.example/\\\n%20m2\"]\n", "@c.yaml", "=https://repo.example/%20m2"},
		// Pants reads these; jvmup does not.
		{"an anchor", "c.yaml", repos + "extra: [key: &v text]\n", "@c.yaml:repos", "error: @c.yaml uses YAML that jvmup does not read (line 3: anchors are not supported)"},

		{"a repeated nested key", "d.yaml", repos + "extra:\n  a: 1\n  a: 2\n", "@d.yaml:repos", ok},
		{"a repeated quoted key", "d.yaml", repos + "extra:\n  a: 1\n  \"a\": 2\n", "@d.yaml:repos", ok},
		{"a repeated flow key", "d.yaml", repos + "extra: {a: 1, a: 2}\n", "@d.yaml:repos", ok},
		{"the last top-level value", "d.yaml", "repos: [https://one.example/m2]\nrepos: [https://two.example/m2]\n", "@d.yaml:repos", "=https://two.example/m2"},
		{"the last nested value", "d.yaml", "cfg:\n  repos: [https://one.example/m2]\n  repos: [https://two.example/m2]\n", "@d.yaml:cfg.repos", "=https://two.example/m2"},
		{"the last flow value", "d.yaml", "cfg: {repos: [https://one.example/m2], repos: [https://two.example/m2]}\n", "@d.yaml:cfg.repos", "=https://two.example/m2"},
		{"a repeated number key", "d.yaml", repos + "extra:\n  7: 1\n  7: 2\n", "@d.yaml:repos", stop("d.yaml", "has a map key that is not a string at line 4")},
		{"a replaced integer past 64 bits", "d.yaml", repos + "extra:\n  a: 18446744073709551616\n  a: x\n", "@d.yaml:repos", stop("d.yaml", "has an integer past 64 bits at line 4")},
		{"a replaced null", "d.yaml", repos + "extra:\n  a: ~\n  a: x\n", "@d.yaml:repos", stop("d.yaml", "holds a null")},
		{"a replaced top-level null", "d.yaml", "repos: ~\nrepos: [https://repo.example/m2]\n", "@d.yaml:repos", stop("d.yaml", "holds a null")},
		{"a null in a list that is replaced", "d.yaml", repos + "extra:\n  a: [~]\n  a: x\n", "@d.yaml:repos", stop("d.yaml", "holds a null")},
		{"a null in a replacing list", "d.yaml", repos + "extra:\n  a: x\n  a: [~]\n", "@d.yaml:repos", stop("d.yaml", "holds a null")},
		{"the last JSON value", "d.json", `{"cfg": {"repos": ["https://one.example/m2"], "repos": ["https://two.example/m2"]}}`, "@d.json:cfg.repos", "=https://two.example/m2"},
		{"a replaced JSON null", "d.json", `{"repos": ["https://repo.example/m2"], "extra": {"a": null, "a": "x"}}`, "@d.json:repos", "error: Pants stops: @d.json holds a null, which Pants does not read"},
		{"a replaced top-level JSON null", "d.json", `{"repos": null, "repos": ["https://repo.example/m2"]}`, "@d.json:repos", "error: Pants stops: @d.json holds a null, which Pants does not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, map[string]string{tc.file: tc.content})
			edits, err := expandList(root, tc.value)
			got := ""
			if err != nil {
				got = "error: " + err.Error()
			} else if len(edits) == 1 {
				got = string(edits[0].action) + strings.Join(edits[0].items, ",")
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	// A dict option takes the last value of a repeated key too.
	root := t.TempDir()
	write(t, root, map[string]string{"dict.yaml": "jvm-default: '2.13.14'\njvm-default: '3.3.4'\n"})
	if edits, err := expandDict(root, "@dict.yaml"); err != nil || len(edits) != 1 || edits[0].items["jvm-default"].str != "3.3.4" {
		t.Errorf("dict: %v, %v", edits, err)
	}
}

// Empty YAML keys, and TOML that Pants fails on or reads deeper than
// jvmup did (#108); keys, line breaks, flow scalars and text that Pants
// reads otherwise (#122). Each case was run through Pants 2.33.2
// (help-advanced coursier with repos set to the value).
func TestFileEmptyKeysAndTOMLRules(t *testing.T) {
	const repos = "repos:\n  - https://repo.example/m2\n"
	const ok = "=https://repo.example/m2"
	const tomlRepos = "repos = ['https://repo.example/m2']\n"
	invalid := func(file, kind string) string { return "error: Pants stops: @" + file + " is not valid " + kind }
	for _, tc := range []struct {
		name, file, content, value, want string
	}{
		{"an empty flow key", "e.yaml", repos + "extra: {: x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty flow key and value", "e.yaml", repos + "extra: {:}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty flow key after another", "e.yaml", repos + "extra: {a: 1, : x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty flow key in a list", "e.yaml", repos + "extra: [{: x}]\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty flow key over lines", "e.yaml", repos + "extra: {\n  : x\n  }\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a colon scalar in a flow map", "e.yaml", repos + "extra: {:x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a colon scalar in a flow list", "e.yaml", repos + "extra: [:x]\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a colon value in a flow map", "e.yaml", repos + "extra: {a: :x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty block key", "e.yaml", repos + ": x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty block key first", "e.yaml", ": x\n" + repos, "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty nested block key", "e.yaml", repos + "extra:\n  : x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty key in a list item", "e.yaml", repos + "extra:\n  - : x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty key as a value", "e.yaml", repos + "extra: : x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"an empty key after a scalar", "e.yaml", repos + "extra: foo\n  : x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		// Pants reads this one as a map, which is not a list of strings.
		{"an empty key as the document", "e.yaml", ": x\n", "@e.yaml", invalid("e.yaml", "YAML")},
		{"a quoted empty flow key", "e.yaml", repos + "extra: {'': x, b: {\"\": y}}\n", "@e.yaml:repos", ok},
		{"a colon scalar in block", "e.yaml", repos + "extra: :x\n", "@e.yaml:repos", ok},

		{"arrays 79 deep", "d.toml", tomlRepos + "x = " + strings.Repeat("[", 79) + strings.Repeat("]", 79) + "\n", "@d.toml:repos", ok},
		{"inline tables 79 deep", "d.toml", tomlRepos + "x = " + strings.Repeat("{a=", 79) + "1" + strings.Repeat("}", 79) + "\n", "@d.toml:repos", ok},
		{"arrays 80 deep", "d.toml", tomlRepos + "x = " + strings.Repeat("[", 80) + strings.Repeat("]", 80) + "\n", "@d.toml:repos", invalid("d.toml", "TOML")},
		{"a key of 80 parts", "d.toml", tomlRepos + strings.Repeat("a.", 79) + "a = 1\n", "@d.toml:repos", invalid("d.toml", "TOML")},
		{"a repeated key", "d.toml", tomlRepos + "repos = ['https://other.example/m2']\n", "@d.toml:repos", invalid("d.toml", "TOML")},
		{"a repeated table", "d.toml", tomlRepos + "[x]\n[x]\n", "@d.toml:repos", invalid("d.toml", "TOML")},
		{"a control character", "d.toml", tomlRepos + "x = 'a\x01b'\n", "@d.toml:repos", invalid("d.toml", "TOML")},
		{"a control character in a comment", "d.toml", tomlRepos + "x = 1 # a\x7fb\n", "@d.toml:repos", invalid("d.toml", "TOML")},
		// Pants reads every @file as UTF-8 text first ("stream did not
		// contain valid UTF-8").
		{"text that is not UTF-8", "d.toml", tomlRepos + "x = 'a\xffb'\n", "@d.toml:repos", invalid("d.toml", "UTF-8")},
		{"JSON that is not UTF-8", "d.json", `{"repos": ["https://repo.example/m2"], "x": "a` + "\xff" + `b"}`, "@d.json:repos", invalid("d.json", "UTF-8")},
		{"a JSON list that is not UTF-8", "d.json", `["https://repo.example/m2` + "\xff" + `"]`, "@d.json", invalid("d.json", "UTF-8")},
		{"a text file that is not UTF-8", "d.txt", "https://repo.example/m2\xff", "@d.txt", invalid("d.txt", "UTF-8")},

		{"a dotted and a quoted key", "d.toml", "a.repos = ['https://repo.example/m2']\n\"a.repos\" = ['https://other.example/m2']\n", "@d.toml:a.repos", ok},
		{"a quoted and a dotted key", "d.toml", "\"a.repos\" = ['https://other.example/m2']\na.repos = ['https://repo.example/m2']\n", "@d.toml:a.repos", ok},
		{"a quoted key alone", "d.toml", "\"a.repos\" = ['https://other.example/m2']\n", "@d.toml:a.repos", "error: Pants stops: @d.toml has no value for a"},
		{"a CRLF in a multi-line string", "d.toml", "repos = ['''https://repo.example/m2\r\nx''', \"\"\"y\r\nz\"\"\"]\n", "@d.toml:repos", ok + "\nx,y\nz"},
		{"an array of tables", "d.toml", "[[repos]]\nurl = 'https://repo.example/m2'\n", "@d.toml:repos", "error: Pants stops: @d.toml does not hold a list of strings"},

		// libyaml's rules, which serde_yaml follows and SnakeYAML does not.
		{"a colon before a question mark", "e.yaml", "[https://repo.example/m2, a:?x]\n", "@e.yaml", invalid("e.yaml", "YAML")},
		{"a colon before a comma", "e.yaml", repos + "extra: [a:, b]\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a colon before a closing brace", "e.yaml", repos + "extra: {a:}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a blank and a colon before a bracket", "e.yaml", repos + "extra: [a :]\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a flow key split over lines", "e.yaml", repos + "extra: {a\n  : x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a block key past 1024 bytes", "e.yaml", repos + strings.Repeat("a", 1025) + ": x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a flow key past 1024 bytes", "e.yaml", repos + "extra: {" + strings.Repeat("a", 1025) + ": x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a block key of 1024 bytes", "e.yaml", repos + strings.Repeat("a", 1024) + ": x\n", "@e.yaml:repos", ok},
		{"colons inside flow scalars", "e.yaml", "[https://repo.example/m2, a:b, a::b, a :b]\n", "@e.yaml", ok + ",a:b,a::b,a :b"},
		{"a carriage return in a flow key", "e.yaml", repos + "extra: {a\r  : x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a NEL in a block key", "e.yaml", repos + "a\u0085b: x\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		// libyaml's other line breaks and explicit flow keys (#136).
		{"an explicit flow key", "e.yaml", repos + "extra: {?a\n  : x}\n", "@e.yaml:repos", ok},
		{"an explicit top-level key", "e.yaml", "{?repos: [https://repo.example/m2]}\n", "@e.yaml:repos", ok},
		{"an empty explicit top-level key", "e.yaml", "{?: x, repos: [https://repo.example/m2]}\n", "@e.yaml:repos", ok},
		{"an empty explicit nested key", "e.yaml", repos + "extra: {?: x}\n", "@e.yaml:repos", "error: Pants stops: @e.yaml has a map key that is not a string at line 3, which Pants does not read"},
		{"an explicit key without a value", "e.yaml", repos + "extra: {? a}\n", "@e.yaml:repos", "error: Pants stops: @e.yaml holds a null, which Pants does not read"},
		{"an empty explicit key in a flow list", "e.yaml", repos + "extra: [\n?\n,]\n", "@e.yaml:repos", "error: Pants stops: @e.yaml has a map key that is not a string at line 3, which Pants does not read"},
		{"an explicit key in a list of strings", "e.yaml", "[?a]\n", "@e.yaml", "error: Pants stops: @e.yaml does not hold a list of strings"},
		{"a question mark as a value", "e.yaml", repos + "extra: {a: ?b}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"line breaks in flow scalars", "e.yaml", "[https://repo.example/m2, \"x\u0085y\", z\u2028w, a\u0085b, c\n\nd]\n", "@e.yaml", ok + ",x y,z\u2028w,a b,c\nd"},
		{"quoted scalars over lines", "e.yaml", "- https://repo.example/m2\n- \"x\n  y\"\n- 'p\n\n  q'\n- \"r # s \\\n   t\"\n", "@e.yaml", ok + ",x y,p\nq,r # s t"},
		{"quoted flow scalars over lines", "e.yaml", "[https://repo.example/m2, \"x\\\n\n y\", \"p\n # q r\", 's\n\n\n  t', \"u\\ \n v\"]\n", "@e.yaml", ok + ",x\ny,p # q r,s\n\nt,u  v"},
		{"a quoted explicit key with a '#'", "e.yaml", repos + "extra: {?\"a # b\": x}\n", "@e.yaml:repos", ok},
		{"a quoted flow key over lines", "e.yaml", repos + "extra: {\"a\n b\": x}\n", "@e.yaml:repos", invalid("e.yaml", "YAML")},
		{"a flow list at the left margin", "e.yaml", "[https://repo.example/m2,\nb]\n", "@e.yaml", ok + ",b"},
		{"other line breaks between items", "e.yaml", "- https://repo.example/m2\u0085- b\r- c\u2028  d\n", "@e.yaml", ok + ",b,c\u2028d"},
		{"other line breaks in block scalars", "e.yaml", "- https://repo.example/m2\n- |\n  x\u2028  y\n- >\n  p\u0085  q\n", "@e.yaml", ok + ",x\u2028y\n,p q\n"},
		{"a key with two colons", "e.yaml", repos + "extra: {a::b: s}\n", "@e.yaml:repos", ok},
		{"a key with two colons and no value", "e.yaml", repos + "extra: {a::b}\n", "@e.yaml:repos", "error: Pants stops: @e.yaml holds a null, which Pants does not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, map[string]string{tc.file: tc.content})
			edits, err := expandList(root, tc.value)
			got := ""
			if err != nil {
				got = "error: " + err.Error()
			} else if len(edits) == 1 {
				got = string(edits[0].action) + strings.Join(edits[0].items, ",")
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
