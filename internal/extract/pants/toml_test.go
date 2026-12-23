package pants

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func dumpTOML(m map[string]tomlValue) string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []string
	for _, k := range keys {
		v := m[k]
		if v.isTable {
			// Tables show only when empty.
			if !slices.ContainsFunc(keys, func(o string) bool { return strings.HasPrefix(o, k+".") }) {
				out = append(out, k+"={}")
			}
			continue
		}
		if v.isList {
			out = append(out, fmt.Sprintf("%s=%q", k, v.list))
		} else {
			out = append(out, fmt.Sprintf("%s=%q", k, v.str))
		}
	}
	return strings.Join(out, " ")
}

func TestReadTOML(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"comments and blank lines", "# x\n\n  # y\n", ""},
		{"top-level keys", "a = \"x\"\nb = 'y'\n", `a="x" b="y"`},
		{"tables", "[GLOBAL]\npants_version = \"2.33.2\"\n[jvm]\ndefault_resolve = \"r\"\n", `GLOBAL.pants_version="2.33.2" jvm.default_resolve="r"`},
		{"dotted and quoted keys", "[scala.version_for_resolve]\n\"jvm-default\" = \"3.3.4\"\n'a.b' . c = \"x\"\n", `scala.version_for_resolve.a\.b.c="x" scala.version_for_resolve.jvm-default="3.3.4"`},
		// A quoted key's dots stay in its part (Pants 2.33.2 reads
		// @f.toml:a.b as the dotted key's value, #122).
		{"dotted and quoted keys stay apart", "a.b = ['x']\n\"a.b\" = ['y']\n", `a.b=["x"] a\.b=["y"]`},
		{"quoted keys with backslashes", "\"a\\\\\".b = '1'\n\"a\\\\.b\" = '2'\n", `a\\.b="1" a\\\.b="2"`},
		{"spaces in table header", "[ a . b ]\nk = 1\n", `a.b.k="1"`},
		// An array of tables is an array of items that are not strings
		// (#122).
		{"array of tables", "[[a]]\nk = 1\n[[a]]\nk = 2\n", `a=[]`},
		{"bare values keep their text", "a = 1\nb = true\nc = 1979-05-27T07:32:00Z\nd = 3.5 # c\n", `a="1" b="true" c="1979-05-27T07:32:00Z" d="3.5"`},
		{"arrays", "a = [\n  \"x\", # c\n  'y',\n]\nb = []\n", `a=["x" "y"] b=[]`},
		// Tables inside arrays leave a key under "[]" that nothing looks up.
		{"nested arrays and numbers are skipped", "a = [[\"x\"], 1, \"y\", {k = \"v\"}]\n", `a=["y"]`},
		// A bare value runs to the next , ] } or #, so a missing comma
		// between bare values in an inline table goes unnoticed.
		{"lenient bare values", "a = { b = 1 c = 2 }\n", `a.b="1 c = 2"`},
		{"inline tables", "a = { b = \"x\", c = { d = ['y'] } }\n", `a.b="x" a.c.d=["y"]`},
		{"empty inline table", "a = {}\n[b]\n", `a={} b={}`},
		{"escapes", `a = "q\"b\\t\t\n\r\b\f"` + "\n", "a=\"q\\\"b\\\\t\\t\\n\\r\\b\\f\""},
		{"literal string keeps backslashes", `a = 'C:\Users\x'` + "\n", `a="C:\\Users\\x"`},
		{"multi-line basic", "a = \"\"\"\nx\ny\"\"\"\nb = 1\n", `a="x\ny" b="1"`},
		// One or two quotes may come just before the closing three (#95).
		{"quotes before the closing ones", `a = """x""""` + "\n" + `b = """y"""""` + "\n" + "c = '''z''''\nd = '''w'''''\ne = \"\"\"\"\"\"\n", `a="x\"" b="y\"\"" c="z'" d="w''" e=""`},
		// A CRLF line break in a multi-line string is a line feed, as in
		// Pants 2.33.2 (#122).
		{"multi-line literal crlf", "a = '''\r\nx\r\n'''\r\nb = 1\r\n", `a="x\n" b="1"`},
		{"multi-line basic crlf", "a = \"\"\"\r\nx\r\ny\r\n\"\"\"\r\nb = '''x\r\ny'''\n", `a="x\ny\n" b="x\ny"`},
		{"crlf", "[a]\r\nb = \"x\"\r\nc = [\r\n  \"y\",\r\n]\r\n", `a.b="x" a.c=["y"]`},
		{"unicode", "[a]\nnom = \"日本\"\n", `a.nom="日本"`},
		// \u and \U escapes, and a line-ending backslash in a multi-line
		// basic string, as in TOML 1.0 (Pants reads them so, #68).
		{"unicode escapes", `a = "\u00e9\U0001F600"` + "\n", `a="é😀"`},
		{"literal string keeps \\u", `a = '\u00e9'` + "\n", `a="\\u00e9"`},
		{"literal strings keep any backslash", `a = '\e\x41\q'` + "\nb = '''\\q'''\n", `a="\\e\\x41\\q" b="\\q"`},
		{"line-ending backslash", "a = \"\"\"x \\  \r\n\n   y\\\n\"\"\"\nb = 1\n", `a="x y" b="1"`},
		// Pants 2.33.2 reads arrays and inline tables nested 79 deep, and
		// keys and table names of 79 parts (#108).
		{"deep but allowed", "a = " + strings.Repeat("[", maxTOMLDepth) + strings.Repeat("]", maxTOMLDepth) + "\n", `a=[]`},
		{"deep tables but allowed", "a = " + strings.Repeat("{b=", maxTOMLDepth) + "'x'" + strings.Repeat("}", maxTOMLDepth) + "\n", "a" + strings.Repeat(".b", maxTOMLDepth) + `="x"`},
		{"long key but allowed", strings.Repeat("a.", maxTOMLKey-1) + "a = 'x'\n", strings.Repeat("a.", maxTOMLKey-1) + `a="x"`},
		{"long table name but allowed", "[" + strings.Repeat("a.", maxTOMLKey-1) + "a]\n", strings.Repeat("a.", maxTOMLKey-1) + `a={}`},
		// Tab, and line breaks in multi-line strings, are not control
		// characters that TOML 1.0 refuses; C1 controls are not either.
		// Pants 2.33.2 skips a byte order mark at the start (#108).
		{"byte order mark", "\ufeff[a]\nb = 1\n", `a.b="1"`},
		{"tabs and line breaks", "a = \"x\ty\" # c\td\r\nb = '''\nx\ty\n'''\nc = \"\u0085\"\nd = \"\"\"x\\\r\n  y\"\"\"\n", "a=\"x\\ty\" b=\"x\\ty\\n\" c=\"\\u0085\" d=\"xy\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := readTOML("pants.toml", tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := dumpTOML(m); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestReadTOMLErrors(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"missing equals", "a\n", "pants.toml:1: expected = after a key"},
		// The text of a key is never quoted: it may hold a password.
		{"a URL as a key", "\"https://user:secret@repo.example/m2\"\n", "pants.toml:1: expected = after a key"},
		{"six quotes", `a = """x""""""` + "\n", "pants.toml:1: unexpected '\"'"},
		{"missing key", "= 1\n", "pants.toml:1: expected a key"},
		{"empty table name", "[]\n", "pants.toml:1: expected a key"},
		{"array table not closed", "[[a]\n", "pants.toml:1: expected ] after table name"},
		{"text after table", "[a] b\n", "pants.toml:1: unexpected 'b'"},
		{"two values", "a = 'x' 'y'\n", "pants.toml:1: unexpected '\\''"},
		{"missing value", "a =\n", "pants.toml:1: expected a value"},
		{"unterminated string", "\n\na = \"x\n", "pants.toml:3: unterminated string"},
		{"unterminated multi-line string", "a = '''\nx\n", "pants.toml:1: unterminated string"},
		{"unterminated quoted key", "\"a = 1\n", "pants.toml:1: unterminated string"},
		{"unterminated array", "a = [\"x\",\n", "pants.toml:2: unterminated array"},
		{"unterminated array at end", "a = [", "pants.toml:1: unterminated array"},
		{"missing comma", "a = [\"x\" \"y\"]\n", "pants.toml:1: expected , or ] in array"},
		{"bad nested array", "a = [[\"x\"\n", "pants.toml:2: unterminated array"},
		{"inline table missing equals", "a = { b }\n", "pants.toml:1: expected = in inline table"},
		{"inline table missing comma", "a = { b = '1' c = '2' }\n", "pants.toml:1: expected , or } in inline table"},
		{"inline table bad key", "a = { = 1 }\n", "pants.toml:1: expected a key"},
		{"inline table bad value", "a = { b = }\n", "pants.toml:1: expected a value"},
		// Pants 2.33.2 fails at 80 levels, and at keys or table names of
		// 80 parts (#108).
		{"too deep", "a = " + strings.Repeat("[", maxTOMLDepth+1), "pants.toml:1: arrays and inline tables nested deeper than 79"},
		{"too deep tables", "a = " + strings.Repeat("{b=", maxTOMLDepth+1), "nested deeper than 79"},
		{"too deep mixed", "a = " + strings.Repeat("[{b=", (maxTOMLDepth+1)/2), "nested deeper than 79"},
		{"too long key", strings.Repeat("a.", maxTOMLKey) + "a = 1\n", "pants.toml:1: a key or table name of more than 79 parts"},
		{"too long table name", "[" + strings.Repeat("a.", maxTOMLKey) + "a]\n", "more than 79 parts"},
		{"too long key in an inline table", "x = {" + strings.Repeat("a.", maxTOMLKey) + "a = 1}\n", "more than 79 parts"},
		// A control character other than tab fails a string or comment
		// in Pants 2.33.2, and so does text that is not UTF-8 (#108).
		{"control in a basic string", "\na = \"x\x01y\"\n", "pants.toml:2: control character in a string"},
		{"nul in a basic string", "a = \"x\x00y\"\n", "control character in a string"},
		{"escape character in a basic string", "a = \"x\x1by\"\n", "control character in a string"},
		{"delete in a basic string", "a = \"x\x7fy\"\n", "control character in a string"},
		{"carriage return in a basic string", "a = \"x\ry\"\n", "control character in a string"},
		{"control in a literal string", "a = 'x\x01y'\n", "control character in a string"},
		{"carriage return in a literal string", "a = 'x\ry'\n", "control character in a string"},
		{"control in a multi-line string", "a = \"\"\"\nx\x0by\"\"\"\n", "pants.toml:2: control character in a string"},
		{"bare carriage return in a multi-line string", "a = \"\"\"x\ry\"\"\"\n", "control character in a string"},
		{"control in a multi-line literal string", "a = '''x\x7fy'''\n", "control character in a string"},
		{"bare carriage return in a multi-line literal string", "a = '''x\ry'''\n", "control character in a string"},
		{"control in a quoted key", "\"a\x01\" = 1\n", "control character in a string"},
		{"control in a string in an array", "a = [\n  'x',\n  'y\x02',\n]\n", "pants.toml:3: control character in a string"},
		{"control in a comment", "a = 1\n# x\x01y\n", "pants.toml:2: control character in a comment"},
		{"delete in a comment", "a = 1 # x\x7f\n", "pants.toml:1: control character in a comment"},
		{"control in a comment in an array", "a = [ # x\x01\n  'y',\n]\n", "pants.toml:1: control character in a comment"},
		{"control in a comment before another error", "# \x01\na = \n", "pants.toml:1: control character in a comment"},
		{"bare carriage return", "a = 1\rb = 2\n", "pants.toml:1: a carriage return without a line feed"},
		{"bare carriage return after a line-ending backslash", "a = \"\"\"x\\\n\ry\"\"\"\n", "pants.toml:2: control character in a string"},
		{"control after a bare value", "a = 1\x0b\n", "pants.toml:1: control character in a value"},
		{"control in a bare value", "a = tr\x01ue\n", "control character in a value"},
		{"control in a bare value in an array", "a = [1\x7f]\n", "control character in a value"},
		{"not UTF-8", "a = 'x'\nb = 'y\xffz'\n", "pants.toml:2: not valid UTF-8"},
		{"not UTF-8 in a comment", "# \xc3\n", "pants.toml:1: not valid UTF-8"},
		// A byte order mark is skipped only at the start, as in Pants 2.33.2.
		{"byte order mark after the start", "[a]\n\ufeffb = 1\n", "pants.toml:2: expected a key"},
		// Pants 2.33.2 reads TOML 1.0 (the toml crate 0.8): any other
		// escape fails the file, TOML 1.1's \e and \xHH too (#95).
		{"escape e", `a = "x\e"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"escape x", `a = "x\x41"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"escape q", `a = "x\q"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"escape a", `a = "x\a"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"escaped slash", `a = "x\/"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"surrogate", `a = "x\uD800"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"past U+10FFFF", `a = "x\U00110000"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"short u", `a = "x\u00e"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"signed u", `a = "x\u+041"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"not hex", `a = "x\uzzzz"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"backslash and space in a one-line string", `a = "x\ y"` + "\n", "pants.toml:1: invalid escape sequence"},
		{"backslash and text in a multi-line string", `a = """x\ y"""` + "\n", "pants.toml:1: invalid escape sequence"},
		{"escape in an array", "a = [\n  \"x\\e\",\n]\n", "pants.toml:2: invalid escape sequence"},
		{"escape in a key", `"a\e" = 1` + "\n", "pants.toml:1: invalid escape sequence"},
		{"backslash at the end", `a = "x\`, "pants.toml:1: unterminated string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readTOML("pants.toml", tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// A key or table that a TOML file defines twice fails it in Pants 2.33.2,
// whose toml_edit 0.22 follows TOML 1.0 (#108). Each case was run with
// Pants 2.33.2; ok is whether Pants reads the file.
func TestReadTOMLDefinedOnce(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		ok       bool
	}{
		{"repeated key", "[x]\na = 1\na = 2\n", false},
		{"repeated key at the top", "a = 1\na = 2\n", false},
		{"bare and quoted key", "a = 1\n\"a\" = 2\n", false},
		{"literal and basic key", "'k' = 1\n\"k\" = 2\n", false},
		{"escaped key", "\"\\u0061\" = 1\na = 2\n", false},
		{"empty key twice", "\"\" = 1\n'' = 2\n", false},
		{"quoted dot and dotted key", "\"a.b\" = 1\na.b = 2\n", true},
		{"repeated table", "[x]\na = 1\n[x]\nb = 2\n", false},
		{"repeated table, spaced", "[x . a]\n[ x.a ]\n", false},
		{"table again after a sub-table", "[x]\n[x.a]\n[x]\n", false},
		{"sub-table, then its parent", "[x.a]\nb = 1\n[x]\nc = 2\n", true},
		{"parents after sub-tables", "[x.a.b]\n[x.a]\n[x.a.c]\n[x]\n", true},
		{"key, then a table of that name", "z = 1\n[z]\n", false},
		{"key, then a table under it", "[x]\na = 1\n[x.a.b]\n", false},
		{"dotted keys, then a table of that name", "[x]\na.b = 1\n[x.a]\n", false},
		{"dotted keys, then a deeper table of that name", "[x]\na.b.c = 1\n[x.a.b]\n", false},
		{"dotted keys, then a table under them", "[x]\na.b = 1\n[x.a.c]\nd = 1\n[x.a.e]\n", true},
		{"dotted keys at the top, then a table under them", "a.b = 1\n[a.c]\n", true},
		{"dotted siblings", "[x]\na.b = 1\na.c = 2\n", true},
		{"dotted key under a value", "[x]\na.b = 1\na.b.c = 2\n", false},
		{"dotted key into a table", "[x.a]\nb = 1\n[x]\na.c = 2\n", false},
		{"dotted key into a named table", "[x.a.b]\nc = 1\n[x]\na.d = 2\n", false},
		{"dotted key through a named table", "[x.a.b]\n[x]\na.e.f = 1\n", true},
		{"dotted key beside a named table", "[x.a.b]\n[x]\nc.d = 1\n", true},
		{"dotted key into an inline table", "[x]\na = {b = 1}\na.c = 2\n", false},
		{"table of an inline table", "[x]\na = {b = 1}\n[x.a]\n", false},
		{"table of an empty inline table", "[x]\na = {}\n[x.a]\n", false},
		{"table under an inline table", "[x]\na = {b = 1}\n[x.a.c]\n", false},
		{"repeated key in an inline table", "a = {b = 1, b = 2}\n", false},
		{"repeated key in a nested inline table", "a = {b = {c = 1, c = 2}}\n", false},
		{"repeated key in an inline table in an array", "a = [{b = 1}, {b = 2, b = 3}]\n", false},
		{"inline tables in an array", "a = [{b = 1}, {b = 2}]\n", true},
		{"dotted keys in an inline table", "a = {b.c = 1, b.d.e = 2}\n", true},
		{"dotted key, then the key, in an inline table", "a = {b.c = 1, b = 2}\n", false},
		{"key, then a dotted key, in an inline table", "a = {b = 1, b.c = 2}\n", false},
		{"dotted key into an inline value", "a = {b = {c = 1}, b.d = 2}\n", false},
		{"arrays of tables", "[[x]]\na = 1\n[[x]]\na = 2\n", true},
		{"sub-tables of arrays of tables", "[[x]]\n[x.y]\na = 1\n[[x]]\n[x.y]\na = 2\n[[x.y.z]]\n[[x.y.z]]\n", true},
		{"repeated sub-table of an array table", "[[x]]\n[x.y]\n[x.y]\n", false},
		{"array of tables, then a table", "[[x]]\na = 1\n[x]\n", false},
		{"table, then an array of tables", "[x.a]\n[[x.a]]\n", false},
		{"named table, then an array of tables", "[x.a.b]\n[[x.a]]\n", false},
		{"value, then an array of tables", "[x]\na = 1\n[[x.a]]\n", false},
		{"array, then an array of tables", "[x]\na = []\n[[x.a]]\n", false},
		{"dotted keys, then an array of tables", "[x]\na.b = 1\n[[x.a]]\n", false},
		{"dotted keys, then an array of tables under them", "[x]\na.b = 1\n[[x.a.c]]\n", true},
		{"dotted key into an array table", "[[x.a]]\nb = 1\n[x]\na.c = 2\n", false},
		{"dotted key through an array table", "[[x.a]]\nb = 1\n[x]\na.c.d = 2\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readTOML("pants.toml", tc.in)
			if tc.ok && err != nil {
				t.Fatal(err)
			}
			if !tc.ok && (err == nil || !strings.Contains(err.Error(), "defined twice") && !strings.Contains(err.Error(), "holds a value")) {
				t.Fatalf("got %v", err)
			}
		})
	}
	// The error is at the line of the second key, and never quotes it.
	_, err := readTOML("pants.toml", "[coursier]\n\"https://user:secret@repo.example/m2\" = 1\n\n\"https://user:secret@repo.example/m2\" = 2\n")
	if err == nil || err.Error() != "pants.toml:4: a key is defined twice" {
		t.Errorf("got %v", err)
	}
	if _, err := readTOML("pants.toml", "[a]\n\n[a]\n"); err == nil || err.Error() != "pants.toml:3: a table is defined twice" {
		t.Errorf("got %v", err)
	}
}

// Deep nesting used to recurse once per bracket and build a key one ".[]"
// longer per level, so a few megabytes of [ exhausted memory.
func TestReadTOMLHostileNesting(t *testing.T) {
	_, err := readTOML("pants.toml", "a = "+strings.Repeat("[", 5_000_000))
	if err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Fatalf("got %v", err)
	}
}

// FuzzReadTOML checks that readTOML never panics or runs away, reports
// errors at a line inside the input, and keeps lists and strings apart.
func FuzzReadTOML(f *testing.F) {
	for _, s := range []string{
		"[GLOBAL]\npants_version = \"2.33.2\"\nbackend_packages = [\n  \"x\",  # c\n]\n",
		"[coursier]\nrepos = [\n  'https://u:p@nexus.example.com/repo/',\n]\n[scala]\nversion_for_resolve = { jvm-default = \"3.3.4\" }\n",
		"[coursier]\nrepos.add = [\"https://jitpack.io\"]\n\"a.b\".'c' = \"\"\"\nx\"\"\"\n",
		"a = [[\"x\"], 1, {k = \"v\"}]\r\nb = '''\r\ny'''\r\n",
		"[[a]]\nk = 1979-05-27T07:32:00Z\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		m, err := readTOML("p", src)
		if err != nil {
			var line int
			if _, e := fmt.Sscanf(err.Error(), "p:%d:", &line); e != nil || line < 1 || line > strings.Count(src, "\n")+1 {
				t.Fatalf("error %q outside the input", err)
			}
			return
		}
		for k, v := range m {
			if v.isList && v.str != "" || !v.isList && v.list != nil {
				t.Fatalf("bad value %q = %+v", k, v)
			}
		}
	})
}

// An array of tables is an array whose items are not strings, as an
// inline array of tables is: the strings of every table, also in the
// tables and arrays inside them and in sub-tables, are its nested ones,
// which Pants interpolates (#122).
func TestReadTOMLArrayOfTables(t *testing.T) {
	m, err := readTOML("f.toml", "[[x.a]]\nm = 'one'\nl = ['two']\n[x.a.sub]\nn = 'three'\n[[x.a.in]]\no = 'four'\n[[x.a]]\nm = 'five'\nv = [{p = 'six'}]\n[x]\na.q.r = 'seven'\nb = 'eight'\n")
	if err != nil {
		t.Fatal(err)
	}
	a := m["x.a"]
	slices.Sort(a.nested)
	if !a.isList || !a.nonString || a.list != nil || !slices.Equal(a.path, []string{"x", "a"}) ||
		!slices.Equal(a.nested, []string{"five", "four", "one", "seven", "six", "three", "two"}) {
		t.Errorf("x.a = %+v", a)
	}
	if got := dumpTOML(m); got != `x.a=[] x.b="eight"` {
		t.Errorf("got %s", got)
	}
	// As @f.toml:x.a, it is a list with an item that is not a string.
	if v := tomlTree(m).dict["x"].dict["a"]; v.kind != 'l' || len(v.list) != 1 || v.list[0].kind != 'o' {
		t.Errorf("tree %+v", v)
	}
}

// Pants 2.33.2 fails on a config file whose top level holds a value that
// is not a table: "Expected the config file pants.toml to contain tables
// per section, but section x contained a integer: 1" (#122). Tables made
// by dotted keys, inline tables and arrays of tables inside a table pass.
func TestReadConfigTOML(t *testing.T) {
	for in, want := range map[string]string{
		"x = 1\n[a]\n":                             "pants.toml:1: Expected the config file to contain tables per section, but a top-level key holds a number",
		"[a]\nb = 1\n[[x]]\ny = 'z'\n":             "pants.toml:3: Expected the config file to contain tables per section, but a top-level key holds an array",
		"\n\nx = 'secret'\n":                       "pants.toml:3: Expected the config file to contain tables per section, but a top-level key holds a string",
		"'https://user:secret@repo.example' = 1\n": "pants.toml:1: Expected the config file to contain tables per section, but a top-level key holds a number",
		"x = ['a']\n":                              "pants.toml:1: Expected the config file to contain tables per section, but a top-level key holds an array",
		"a.b = 1\nx = {}\n[c]\n[[c.d]]\n":          "",
		"x = \"a\n":                                "pants.toml:1: unterminated string",
	} {
		_, _, err := readConfigTOML("pants.toml", in)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		var te *tomlError
		if err != nil && (!errors.As(err, &te) || (te.why != "") != strings.Contains(want, "tables per section")) {
			t.Errorf("%q: error %#v", in, err)
		}
	}
	// A TOML @file may have values at the top.
	if _, err := readTOML("f.toml", "x = 1\n[[y]]\n"); err != nil {
		t.Error(err)
	}
}

// An inline array with items that are not strings, in each of many tables
// of an array of tables, takes linear time: each item used to scan the
// whole output (#122).
func TestReadTOMLManyArrayItems(t *testing.T) {
	src := strings.Repeat("[[other.items]]\nvalues = [1, {a = 'x'}]\n", 50_000)
	start := time.Now()
	m, err := readTOML("pants.toml", src)
	if err != nil {
		t.Fatal(err)
	}
	if v := m["other.items"]; len(m) != 2 || len(v.nested) != 50_000 {
		t.Errorf("got %d keys, %d nested", len(m), len(v.nested))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}
