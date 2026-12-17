package pants

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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
		"dicts.yaml":   "scala:\n  versions:\n    jvm-default: 2.13.14\n",
	})
	scalar := func(v string) string {
		s, found, err := expandScalar(root, v)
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
		"@anchor.yaml:repos":  "error: @anchor.yaml uses YAML that jvmup does not read (line 1: anchors are not supported)",
		"@twodocs.yaml:a":     "error: Pants stops: @twodocs.yaml is not valid YAML",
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
		"@d.json:s":                  "error: not understood",
		"not a dict":                 "error: not understood",
		"+ {'a': '1'}":               "error: not understood",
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
			if tc.name == "a DEFAULT value is the option's fallback" && (cfg.defaultResolve != "other" || cfg.scala["other"] != "2.12.20") {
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
			for k, v := range cfg.scala {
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
