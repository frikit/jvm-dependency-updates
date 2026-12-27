package starlark

import (
	"strings"
	"testing"
	"time"
)

// arg parses src, finds the first call to fn and returns its argument.
func arg(t *testing.T, src, fn, name string) Value {
	t.Helper()
	f, err := Parse("BUILD", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Calls {
		if c.Func == fn {
			v, ok := c.Arg(name, 0)
			if !ok {
				t.Fatalf("%s has no argument %s", fn, name)
			}
			return v
		}
	}
	t.Fatalf("no call to %s in %q", fn, src)
	return Value{}
}

func TestStrings(t *testing.T) {
	cases := []struct{ src, want string }{
		{`f(x = "a\tb")`, "a\tb"},
		{`f(x = 'it\'s')`, "it's"},
		{`f(x = r"a\nb\"")`, `a\nb\"`},
		{`f(x = """multi
line""")`, "multi\nline"},
		{`f(x = '''a'b''')`, "a'b"},
		{`f(x = "\x41\101\u00e9\N")`, "AAé\\N"},
		{`f(x = "a" "b")`, "ab"},
		{"f(x = \"a\\\nb\")", "ab"},
		{`f(x = b"bytes")`, "bytes"},
		{"f(x = \"crlf\")\r\n", "crlf"},
	}
	for _, c := range cases {
		v := arg(t, c.src, "f", "x")
		if v.Kind != String || v.Str != c.want || v.Unknown != "" {
			t.Errorf("%s: got %+v, want %q", c.src, v, c.want)
		}
	}
}

func TestEvaluation(t *testing.T) {
	cases := []struct {
		name, src, want, unknown string
	}{
		{"name", "V = '1.0'\nf(x = V)", "1.0", ""},
		{"concat", "V = '1.0'\nf(x = 'g:a:' + V)", "g:a:1.0", ""},
		{"percent", "V = '1.0'\nf(x = 'g:a:%s' % V)", "g:a:1.0", ""},
		{"percent tuple", "f(x = '%s:%s:%d' % ('g', 'a', 3))", "g:a:3", ""},
		{"percent literal", "f(x = '100%% %s' % 'done')", "100% done", ""},
		{"format", "V = '2'\nf(x = 'g:{}:{v}'.format('a', v = V))", "g:a:2", ""},
		{"format index", "f(x = '{1}{0}{{}}'.format('a', 'b'))", "ba{}", ""},
		{"join", "f(x = ':'.join(['g', 'a', '1']))", "g:a:1", ""},
		{"dict index", "VERSIONS = {'guava': '33.0'}\nf(x = 'g:a:' + VERSIONS['guava'])", "g:a:33.0", ""},
		{"augmented", "V = 'a'\nV += 'b'\nf(x = V)", "ab", ""},
		{"unresolved", "f(x = 'g:a:' + MISSING)", "g:a:${MISSING}", "unresolved name MISSING"},
		{"unresolved percent", "f(x = 'g:a:%s' % MISSING)", "g:a:${MISSING}", "unresolved name MISSING"},
		{"unresolved format", "f(x = 'g:a:{}'.format(MISSING))", "g:a:${MISSING}", "unresolved name MISSING"},
		{"block assignment", "V = '1'\nif X:\n    V = '2'\nf(x = 'g:a:' + V)", "g:a:${V}", "assigned in a block that was not evaluated"},
	}
	for _, c := range cases {
		v := arg(t, c.src, "f", "x")
		if v.Kind != String || v.Str != c.want || v.Unknown != c.unknown {
			t.Errorf("%s: got %q (%v, %q), want %q (%q)", c.name, v.Str, v.Kind, v.Unknown, c.want, c.unknown)
		}
	}
}

func TestUnknownValues(t *testing.T) {
	for _, src := range []string{
		"f(x = [a for a in b])",
		"f(x = A if B else C)",
		"f(x = len(y))",
		"f(x = lambda a: a)",
		"f(x = f'{y}')",
		"f(x = {1, 2})",
		"f(x = y.z)",
		"f(x = l[1:2])",
		"f(x = 1 + 2)",
		"f(x = not y)",
	} {
		v := arg(t, src, "f", "x")
		if v.Kind != Unknown && v.Kind != CallKind || v.Kind == Unknown && v.Unknown == "" {
			t.Errorf("%s: got %+v, want unknown", src, v)
		}
	}
}

func TestCallsAndContainers(t *testing.T) {
	src := `load("@rules_jvm_external//:defs.bzl", "maven_install")
# comment
BASE = ["a:b:1"]
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(
    name = "deps",  # trailing comment
    artifacts = BASE + [
        "c:d:2",
        maven.artifact(group = "e", artifact = "f", version = "3"),
        UNKNOWN,
    ],
    repositories = ("https://r1",),
    extra = {"k": "v", **OTHER},
)
`
	f, err := Parse("MODULE.bazel", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var funcs []string
	for _, c := range f.Calls {
		funcs = append(funcs, c.Func+"@"+c.Target)
	}
	if got := strings.Join(funcs, " "); got != "load@ use_extension@maven maven.install@" {
		t.Fatalf("calls: %s", got)
	}
	c := f.Calls[2]
	if c.Line != 5 {
		t.Errorf("call line %d", c.Line)
	}
	arts, _ := c.Arg("artifacts", -1)
	if arts.Kind != List || len(arts.Items) != 4 || arts.Unknown != "" {
		t.Fatalf("artifacts: %+v", arts)
	}
	lines := []int{3, 8, 9, 10} // BASE's item keeps the line it was written on
	for i, it := range arts.Items {
		if it.Line != lines[i] {
			t.Errorf("item %d on line %d, want %d", i, it.Line, lines[i])
		}
	}
	if it := arts.Items[2]; it.Kind != CallKind || it.Call.Func != "maven.artifact" {
		t.Errorf("nested call: %+v", it)
	} else if g, _ := it.Call.Arg("group", -1); g.Str != "e" {
		t.Errorf("nested call group: %+v", g)
	}
	if it := arts.Items[3]; it.Kind != Unknown || it.Unknown != "unresolved name UNKNOWN" {
		t.Errorf("unknown item: %+v", it)
	}
	if repos, _ := c.Arg("repositories", -1); repos.Kind != Tuple || repos.Items[0].Str != "https://r1" {
		t.Errorf("tuple: %+v", repos)
	}
	extra, _ := c.Arg("extra", -1)
	if v, ok := extra.Get("k"); !ok || v.Str != "v" || extra.Unknown == "" {
		t.Errorf("dict: %+v", extra)
	}
	if name, _ := c.Arg("name", -1); name.Str != "deps" {
		t.Errorf("name: %+v", name)
	}
}

func TestPartialList(t *testing.T) {
	v := arg(t, "f(x = ['a'] + MORE)", "f", "x")
	if v.Kind != List || len(v.Items) != 1 || !strings.Contains(v.Unknown, "MORE") {
		t.Errorf("got %+v", v)
	}
}

func TestSkipped(t *testing.T) {
	src := `def macro():
    maven_install(artifacts = ["a:b:1"])

    x = 1
for v in VERSIONS:
    jvm_artifact(version = v)
x, y = 1, 2
@decorator
def other(): pass
f(1)
`
	f, err := Parse("BUILD", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Calls) != 1 || f.Calls[0].Func != "f" || f.Calls[0].Line != 10 {
		t.Errorf("calls: %+v", f.Calls)
	}
	var got []string
	for _, s := range f.Skipped {
		got = append(got, s.Reason+":"+strings.Join(s.Calls, ","))
	}
	want := "def block:maven_install|for block:jvm_artifact|unsupported syntax: assignment to a tuple, attribute or index:|@ statement:|def block:"
	if strings.Join(got, "|") != want {
		t.Errorf("skipped:\n%s\nwant\n%s", strings.Join(got, "|"), want)
	}
	if f.Skipped[1].Line != 5 {
		t.Errorf("line %d", f.Skipped[1].Line)
	}
}

func TestSplat(t *testing.T) {
	v := arg(t, "f(*args, **kwargs)", "f", "version")
	if v.Kind != Unknown || v.Unknown == "" {
		t.Errorf("got %+v", v)
	}
}

func TestLexicalErrors(t *testing.T) {
	cases := []struct{ src, want string }{
		{"f(x = \"abc)\n", "BUILD:1: unterminated string"},
		{"f(\n  x = [1, 2\n)\n", `BUILD:3: unexpected ")"`},
		{"f(\n\n", `BUILD:1: '(' is never closed`},
		{"x = '''abc\n", "BUILD:1: unterminated string"},
		{"x = 1 $ 2\n", `BUILD:1: unexpected character '$'`},
	}
	for _, c := range cases {
		_, err := Parse("BUILD", []byte(c.src))
		if err == nil || err.Error() != c.want {
			t.Errorf("%q: got %v, want %s", c.src, err, c.want)
		}
	}
}

func TestLineNumbersAfterMultilineTokens(t *testing.T) {
	src := "x = '''a\nb\nc'''\ny = 'a' \\\n  'b'\nf(\n  1)\n"
	f, err := Parse("BUILD", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Calls) != 1 || f.Calls[0].Line != 6 || f.Calls[0].Args[0].Line != 7 {
		t.Errorf("calls: %+v", f.Calls)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"maven.install(artifacts = ['a:b:%s' % V], repositories = [] + X)",
		"x = {'a': [1, (2,), {3}]}\nif y:\n  z = 1\n",
		"f(**{}, *[], a = lambda: 1 if 2 else 3)",
		"'{}{0}{x}'.format(1, x = 2)[0:1]",
		"x = '%",
		"\ufeffjvm_artifact(group = 'g')\r\nf(1) g(2)\n",
		"x = r'''a\\\nb''' \\\n  + U\"\\x41\"\nD = {**E, K: [*L]}\nT = ('%r' % 'a')[-1]\n",
	} {
		f.Add(s)
	}
	// Parse never panics; errors name the file; every call and skipped
	// statement is at a line inside the input.
	f.Fuzz(func(t *testing.T, src string) {
		file, err := Parse("BUILD", []byte(src))
		if err != nil {
			if !strings.HasPrefix(err.Error(), "BUILD:") {
				t.Fatalf("error without the file name: %v", err)
			}
			return
		}
		lines := strings.Count(src, "\n") + 1
		for _, c := range file.Calls {
			if c.Line < 1 || c.Line > lines {
				t.Fatalf("call %+v outside %d lines", c, lines)
			}
		}
		for _, s := range file.Skipped {
			if s.Line < 1 || s.Line > lines || s.Reason == "" {
				t.Fatalf("skipped %+v outside %d lines", s, lines)
			}
		}
	})
}

func TestDeepNesting(t *testing.T) {
	src := "x = " + strings.Repeat("(", 100000) + strings.Repeat(")", 100000) + "\n" + strings.Repeat("-", 100000) + "1\nf(1)\n"
	f, err := Parse("BUILD", []byte(src))
	if err != nil || len(f.Calls) != 1 {
		t.Fatalf("got %v, %v", f, err)
	}
}

// A rule called where a statement cannot be evaluated is recorded, and the
// calls of a plain list are read (#273).
func TestCallsInExpressions(t *testing.T) {
	for _, tc := range []struct{ src, calls, skipped string }{
		{`[r(name = n) for n in ["x", "y"]]`, "", "comprehension: r"},
		{`x = [r(name = n) for n in NAMES]`, "", "comprehension: r"},
		{`r(name = "a") if COND else None`, "", "conditional expression: r"},
		{`COND and r(name = "a")`, "", "unsupported operator and: r"},
		{`[r(name = "a"), m.r(name = "b")]`, "r m.r", ""},
		{`(r(name = "a"), [r(name = n) for n in NAMES])`, "r", "comprehension: r r"},
		{`x = [r(name = "a")]`, "r", ""},
		{"x = [r(name = 'a')]\ny = x + [s(name = 'b')]\ny += x\n[x[0]]", "r s", ""},
		{`"text"`, "", ""},
	} {
		f, err := Parse("BUILD", []byte(tc.src+"\nlast()\n"))
		if err != nil {
			t.Fatal(err)
		}
		var calls, skipped []string
		for _, c := range f.Calls {
			calls = append(calls, c.Func)
		}
		for _, s := range f.Skipped {
			skipped = append(skipped, s.Reason+": "+strings.Join(s.Calls, " "))
		}
		if got, want := strings.Join(calls, " "), strings.TrimSpace(tc.calls+" last"); got != want {
			t.Errorf("%s: calls %q, want %q", tc.src, got, want)
		}
		if got := strings.Join(skipped, "|"); got != tc.skipped {
			t.Errorf("%s: skipped %q, want %q", tc.src, got, tc.skipped)
		}
	}
}

// A list extended with a call keeps its known items, as with a name (#273).
func TestAddCall(t *testing.T) {
	f, err := Parse("BUILD", []byte("f(a = [\"x\"] + select({\"//c\": [\"y\"]}), b = \"x\" + g())\n"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.Calls[0].Arg("a", -1)
	b, _ := f.Calls[0].Arg("b", -1)
	if a.Kind != List || len(a.Items) != 1 || a.Unknown != "call of select: select(...)" || b.Kind != String || b.Str != "x${g(...)}" || b.Unknown != "call of g" {
		t.Errorf("got %+v, %+v", a, b)
	}
}

// Values that double with each line stop growing, and the rest of the file
// is read (#284).
func TestGrowth(t *testing.T) {
	for _, line := range []string{
		"a = a + a", "a += a", "a = [a, a]", "a = (a, a)", "a = {'x': a, 'y': a}", "a = f(a, x = a)",
		"a = '%s%s' % (a, a)", "a = '{}{}'.format(a, a)", "a = a.join([a, a, a])",
		"d = d | {len(d): 1}", "d = {**d, **d}", "l = l + l", "l = [l, l]", "l = '%s' % l + '%s' % l",
	} {
		src := "a = 'xxxxxxxxxxxxxxxx'\nd = {'k': 1, 'l': 2}\nl = ['x', 'y']\nok = 'fine'\n" + strings.Repeat(line+"\n", 200) + "last(v = 'read')\n"
		start := time.Now()
		f, err := Parse("BUILD", []byte(src))
		if err != nil {
			t.Fatal(line, err)
		}
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%s took %v", line, took)
		}
		c := f.Calls[len(f.Calls)-1]
		if v, _ := c.Arg("v", -1); c.Func != "last" || v.Str != "read" {
			t.Errorf("%s: last call %+v", line, c)
		}
	}
	// An element of a large value takes nothing of the rest along.
	table := "v = {" + strings.Repeat("'other': '1', ", 5000) + "'lib': '2.0'}\n" + strings.Repeat("f(version = v['lib'])\n", 5000)
	if f, err := Parse("BUILD", []byte(table)); err != nil {
		t.Error(err)
	} else if v, _ := f.Calls[4999].Arg("version", -1); v.Str != "2.0" {
		t.Errorf("version %+v", v)
	}
	// Elements that are lists themselves count: without that, the last line
	// walks a value of 10^10 entries.
	nested := "a = [['s']]\n" + strings.Repeat("a = [["+strings.Repeat("a[0], ", 10)+"]]\n", 10)
	start := time.Now()
	f, err := Parse("BUILD", []byte(nested+"f(x = a)\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Calls[0].Arg("x", -1); v.Unknown != tooLarge {
		t.Error("a list of lists has no limit")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("took %v", d)
	}
	// Values of the size builds have are not affected.
	src := "l = [" + strings.Repeat("'com.example:lib:1.0',", 3000) + "]\n" + strings.Repeat("f(deps = l + ['x'])\n", 100)
	if f, err = Parse("BUILD", []byte(src)); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Calls[99].Arg("deps", -1); len(v.Items) != 3001 || v.Unknown != "" {
		t.Errorf("%d items, unknown %q", len(v.Items), v.Unknown)
	}
}
