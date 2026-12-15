package pants

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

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
		"v.txt":      "jvm-default\n",
		"d.json":     `{"a": {"b": "deep", "list": ["x", "y"], "edits": "+['z']", "n": 1}, "s": "top"}`,
		"d.yaml":     "a:\n  b: deep\n  list:\n    - x\n    - y\n",
		"d.toml":     "[a]\nb = \"deep\"\nlist = [\"x\", \"y\"]\n[a.res]\n\"scala-2.13\" = \"2.13.14\"\n",
		"d.txt":      "anything: here",
		"list.json":  `["https://a.example/m2", "https://b.example/m2"]`,
		"list.yml":   "- https://a.example/m2\n",
		"list.toml":  "x = 1\n",
		"edits.txt":  "+['https://c.example/m2']",
		"plain.txt":  "https://d.example/m2",
		"num.json":   `[1]`,
		"obj.json":   `{"a": 1}`,
		"bad.json":   `{`,
		"dict.json":  `{"jvm-default": "3.3.4"}`,
		"dict.txt":   "+{'other': '2.12.20'}",
		"dicts.yaml": "scala:\n  versions:\n    jvm-default: 2.13.14\n",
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
		"x":                   "+x",
		"['a'],+['b']":        "=a +b",
		"@list.json":          "=https://a.example/m2,https://b.example/m2",
		"@list.yml":           "=https://a.example/m2",
		"@edits.txt":          "+https://c.example/m2",
		"@plain.txt":          "+https://d.example/m2",
		"@d.json:a.list":      "=x,y",
		"@d.json:a.edits":     "+z",
		"@d.toml:a.list":      "=x,y",
		"@?missing.json":      "",
		"@list.toml":          "error: Pants stops: @list.toml does not hold a list of strings",
		"@obj.json":           "error: Pants stops: @obj.json does not hold a list of strings",
		"@num.json":           "error: Pants stops: @num.json does not hold a list of strings",
		"@d.json:a.n":         "error: Pants stops: @d.json does not hold a list",
		"@bad.json":           "error: Pants stops: @bad.json is not valid JSON",
		"+[":                  "error: not understood",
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
		{name: "an unknown placeholder drops the value",
			toml:  "[coursier]\nrepos = ['%(nope)s']\n",
			repos: "https://maven-central.storage-download.googleapis.com/maven2,central",
			warn:  "pants.toml: [coursier].repos: no value for the placeholder %(nope)s, so Pants stops; the value was skipped"},
		{name: "a value that refers to itself",
			toml: "[coursier]\na = '%(a)s'\njvm_options = ['-Da=%(a)s']\n",
			warn: "pants.toml: [coursier].a: the placeholders refer to each other, so Pants stops; the value was skipped\n" +
				"pants.toml: [coursier].jvm_options: the placeholders refer to each other, so Pants stops; the value was skipped"},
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
			warn:  "PANTS_COURSIER_REPOS: the value of [coursier].repos was skipped: Pants stops: @missing.json cannot be read"},
		{name: "PANTS_CONFIG_FILES from a file",
			toml:  "[coursier]\nrepos = ['https://toml.example/m2']\n",
			env:   map[string]string{"PANTS_CONFIG_FILES": "@configs.txt"},
			repos: "https://ci.example/m2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"pants.toml": tc.toml, "repos.json": `["https://file.example/m2"]`,
				"configs.txt": "+['ci.toml']", "ci.toml": "[coursier]\nrepos = ['https://ci.example/m2']\n"})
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
		"+[":            `PANTS_CONFIG_FILES value "+[" is not a Pants list`,
		"@missing.json": "PANTS_CONFIG_FILES: Pants stops: @missing.json cannot be read",
	} {
		t.Setenv("PANTS_CONFIG_FILES", v)
		if _, err := readConfig(filepath.Join(dir, "pants.toml")); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", v, err, want)
		}
	}
}
