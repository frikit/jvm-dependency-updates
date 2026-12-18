package pants

import (
	"fmt"
	"slices"
	"strings"
	"testing"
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
		{"dotted and quoted keys", "[scala.version_for_resolve]\n\"jvm-default\" = \"3.3.4\"\n'a.b' . c = \"x\"\n", `scala.version_for_resolve.a.b.c="x" scala.version_for_resolve.jvm-default="3.3.4"`},
		{"spaces in table header", "[ a . b ]\nk = 1\n", `a.b.k="1"`},
		{"array of tables", "[[a]]\nk = 1\n[[a]]\nk = 2\n", `a.k="2"`},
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
		{"multi-line literal crlf", "a = '''\r\nx\r\n'''\r\nb = 1\r\n", `a="x\r\n" b="1"`},
		{"crlf", "[a]\r\nb = \"x\"\r\nc = [\r\n  \"y\",\r\n]\r\n", `a.b="x" a.c=["y"]`},
		{"unicode", "[a]\nnom = \"日本\"\n", `a.nom="日本"`},
		// \u and \U escapes, and a line-ending backslash in a multi-line
		// basic string, as in TOML 1.0 (Pants reads them so, #68).
		{"unicode escapes", `a = "\u00e9\U0001F600"` + "\n", `a="é😀"`},
		{"literal string keeps \\u", `a = '\u00e9'` + "\n", `a="\\u00e9"`},
		{"literal strings keep any backslash", `a = '\e\x41\q'` + "\nb = '''\\q'''\n", `a="\\e\\x41\\q" b="\\q"`},
		{"line-ending backslash", "a = \"\"\"x \\  \r\n\n   y\\\n\"\"\"\nb = 1\n", `a="x y" b="1"`},
		{"repeated key keeps the last", "a = 1\na = 2\n", `a="2"`},
		{"deep but allowed", "a = " + strings.Repeat("[", maxTOMLDepth) + strings.Repeat("]", maxTOMLDepth) + "\n", `a=[]`},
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
		{"too deep", "a = " + strings.Repeat("[", maxTOMLDepth+1), "nested deeper than 64"},
		{"too deep tables", "a = " + strings.Repeat("{b=", maxTOMLDepth+1), "nested deeper than 64"},
		// A byte order mark is not skipped; Python's TOML readers reject it too.
		{"byte order mark", "\ufeff[a]\n", "pants.toml:1: expected a key"},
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
