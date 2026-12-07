package starlark

import (
	"strings"
	"testing"
)

// A byte order mark used to join the first identifier, so a call on the
// first line of a file saved by some Windows editors was not seen.
func TestByteOrderMark(t *testing.T) {
	f, err := Parse("BUILD", []byte("\ufeffjvm_artifact(group = 'g')\r\nf()\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Calls) != 2 || f.Calls[0].Func != "jvm_artifact" || f.Calls[0].Line != 1 || f.Calls[1].Line != 2 {
		t.Fatalf("calls %+v", f.Calls)
	}
}

func TestEvaluationEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, src, want, unknown string
	}{
		{"percent repr", "f(x = '%r' % 'a')", `"a"`, ""},
		{"percent number and bool", "f(x = '%s-%s-%s' % (1, True, None))", "1-True-None", ""},
		{"percent too few", "f(x = '%s %s' % ('a',))", "${'%s %s' % ('a',)}", "not enough arguments for format string"},
		{"percent too many", "f(x = '%s' % ('a', 'b'))", "${'%s' % ('a', 'b')}", "too many arguments for format string"},
		{"percent incomplete", "f(x = 'a%' % ())", "${'a%' % ()}", "incomplete format"},
		{"percent directive", "f(x = '%5s' % 'a')", "${'%5s' % 'a'}", "unsupported format directive"},
		{"percent unknown tuple", "f(x = '%s' % (A + B,))", "${A + B}", "cannot add these values"},
		{"percent list arg", "f(x = '%s' % ['a'])", "${...}", "not a string"},
		{"format kwargs and escapes", "f(x = '{a}}}{{{b}'.format(a = 1, b = 'z'))", "1}{z", ""},
		{"format unterminated", "f(x = '{'.format())", "${'{'.format()}", "unterminated format field"},
		{"format spec", "f(x = '{:>3}'.format('a'))", "${'{:>3}'.format('a')}", "unsupported format field"},
		{"format bad index", "f(x = '{0x}'.format('a'))", "${'{0x}'.format('a')}", "unsupported format field"},
		{"format missing", "f(x = '{} {}'.format('a'))", "${'{} {}'.format('a')}", "missing format argument"},
		{"format splat", "f(x = '{}'.format(*a))", "${'{}'.format(*a)}", "argument unpacking"},
		{"join tuple", "f(x = '.'.join(('a', V)))", "a.${V}", "unresolved name V"},
		{"join bad", "f(x = '.'.join('ab'))", "${'.'.join('ab')}", "unsupported join"},
		{"negative index", "L = ['a', 'b']\nf(x = L[-1])", "b", ""},
		{"index out of range", "L = ['a']\nf(x = L[3])", "${L[3]}", "index"},
		{"slice", "L = ['a']\nf(x = L[0:1])", "${L[0:1]}", "slice"},
		{"slice from start", "L = ['a']\nf(x = L[:1])", "${L[:1]}", "slice"},
		{"missing dict key", "D = {'a': 'b'}\nf(x = D['c'])", "${D['c']}", "index"},
		{"dict union", "D = {'a': '1'} | {'b': '2'}\nf(x = D['b'])", "2", ""},
		{"unknown plus string", "f(x = V + 'a')", "${V}a", "unresolved name V"},
		{"augmented other op", "V = 'a'\nV *= 2\nf(x = V)", "${V *= 2}", "unsupported operator *="},
		{"conditional", "f(x = 'a' if C else 'b')", "${'a' if C else 'b'}", "conditional expression"},
		{"tuple assignment", "A, B = 'a', 'b'\nf(x = A)", "${A}", "assigned by unpacking"},
		{"crlf continuation", "V = 'a' \\\r\n  'b'\r\nf(x = V)", "ab", ""},
		{"negative number", "f(x = '%s' % -1)", "-1", ""},
		{"string prefixes", "f(x = Rb'\\n' + U'\\x41')", "\\nA", ""},
		{"octal and short escapes", "f(x = '\\101\\x4\\u12')", "A\\x4\\u12", ""},
		{"escaped line break", "f(x = 'a\\\r\nb')", "ab", ""},
		{"unicode", "f(x = '日本' + \"\\u00e9\")", "日本é", ""},
	} {
		v := arg(t, tc.src, "f", "x")
		got := v.Str
		if v.Kind == Unknown {
			got = "${" + v.Expr + "}"
		}
		if got != tc.want || v.Unknown != tc.unknown {
			t.Errorf("%s: got %q (%v, %q), want %q (%q)", tc.name, got, v.Kind, v.Unknown, tc.want, tc.unknown)
		}
	}
}

func TestContainersEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		kind      Kind
		items     int
		unknown   string
	}{
		{"empty tuple", "f(x = ())", Tuple, 0, ""},
		{"paren expr", "f(x = ('a'))", String, 0, ""},
		{"tuple", "f(x = ('a', 'b',))", Tuple, 2, ""},
		{"generator", "f(x = (a for a in b))", Unknown, 0, "comprehension"},
		{"starred in list", "f(x = [*a])", List, 1, ""},
		{"list plus unknown", "f(x = ['a'] + B)", List, 1, "unresolved name B: B"},
		{"unknown plus list", "f(x = B + ['a'])", List, 1, "unresolved name B: B"},
		{"tuple plus tuple", "f(x = ('a',) + ('b',))", Tuple, 2, ""},
		{"list plus tuple", "f(x = ['a'] + ('b',))", Unknown, 0, "cannot add these values"},
		{"dict unpacking", "D = {'a': 1}\nf(x = {**D, 'b': 2})", Dict, 0, ""},
		{"dict unknown unpacking", "f(x = {**D})", Dict, 0, "unpacking: D"},
		{"dict unknown key", "f(x = {K: 1})", Dict, 0, "unresolved name K: K"},
		{"dict comprehension", "f(x = {k: v for k, v in x})", Unknown, 0, "comprehension"},
		{"set", "f(x = {1})", Unknown, 0, "set"},
		{"unary", "f(x = ~1)", Unknown, 0, "unary operator"},
		{"power", "f(x = 2 ** 3)", Unknown, 0, "unsupported operator **"},
		{"comparison", "f(x = a not in b)", Unknown, 0, "unsupported operator not in"},
		{"identity", "f(x = a is not b)", Unknown, 0, "unsupported operator is not"},
		{"attribute call", "f(x = a.b(1))", CallKind, 0, ""},
		{"call of call", "f(x = a()(1))", CallKind, 0, ""},
		{"comprehension argument", "f(x = g(a for a in b))", CallKind, 0, ""},
	} {
		v := arg(t, tc.src, "f", "x")
		if v.Kind != tc.kind || len(v.Items) != tc.items && tc.kind != Dict || !strings.Contains(v.Unknown, tc.unknown) || tc.unknown == "" && v.Unknown != "" {
			t.Errorf("%s: got %+v", tc.name, v)
		}
	}
}

func TestStatementsEdgeCases(t *testing.T) {
	src := "a = 1; f(1); g(2)\n" +
		"  h(3)\n" +
		"import x\n" +
		"x.y = 1\n" +
		"f(1) g(2)\n" +
		"T = h(4)\n" +
		"class C:\n    f(5)\n" +
		"del a\n" +
		"f(*[1], **{}, 7)\n" +
		"m.n.o(8)\n"
	f, err := Parse("BUILD", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, c := range f.Calls {
		calls = append(calls, c.Func+":"+c.Target)
	}
	if got := strings.Join(calls, " "); got != "f: g: h:T f: m.n.o:" {
		t.Errorf("calls %s", got)
	}
	var skipped []string
	for _, s := range f.Skipped {
		skipped = append(skipped, s.Reason)
	}
	want := "unexpected indentation|import statement|unsupported syntax: assignment to a tuple, attribute or index|unsupported syntax: unexpected \"g\"|class block|del statement"
	if got := strings.Join(skipped, "|"); got != want {
		t.Errorf("skipped:\n%s\nwant\n%s", got, want)
	}
	if c := f.Calls[3]; !c.Splat || len(c.Args) != 1 || c.Args[0].Str != "7" {
		t.Errorf("splat call %+v", c)
	}
}

func TestLexicalErrorsEdgeCases(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"x = 1 \\ 2\n", "BUILD:1: unexpected backslash"},
		{"x = 1 \\", "BUILD:1: unexpected backslash"},
		{"x = 'a\\", "BUILD:1: unterminated string"},
		{"f(]\n", `BUILD:1: unexpected "]"`},
		{"\n\nx = (\n[\n", `BUILD:4: '[' is never closed`},
		{"x = 1 ! 2", `BUILD:1: unexpected character '!'`},
		{"x = `a`", "BUILD:1: unexpected character '`'"},
	} {
		_, err := Parse("BUILD", []byte(tc.src))
		if err == nil || err.Error() != tc.want {
			t.Errorf("%q: got %v, want %s", tc.src, err, tc.want)
		}
	}
}

func TestNumbers(t *testing.T) {
	for _, src := range []string{"1", "0x1F", "1.5e-3", ".5", "1_000", "1E+5"} {
		v := arg(t, "f(x = "+src+")", "f", "x")
		if v.Kind != Number || v.Str != src {
			t.Errorf("%s: got %+v", src, v)
		}
	}
}

func TestValueHelpers(t *testing.T) {
	v := arg(t, "f(x = {'a': 'b', K: 'c', 1: 'd'})", "f", "x")
	if got, ok := v.Get("a"); !ok || got.Str != "b" {
		t.Errorf("Get a: %+v %v", got, ok)
	}
	if _, ok := v.Get("K"); ok {
		t.Error("an unknown key matched")
	}
	if _, ok := (Value{}).Get("a"); ok {
		t.Error("Get on a non-dict")
	}
	s := arg(t, "f(x = 'a:' + V + ':c')", "f", "x")
	if !s.Resolved("a") || s.Resolved("${V}") || !(Value{Kind: String, Str: "x"}).Resolved("x") {
		t.Errorf("Resolved: %+v", s)
	}
	c := &Call{Args: []Value{{Kind: String, Str: "p"}}}
	if _, ok := c.Arg("x", 1); ok {
		t.Error("missing positional found")
	}
	if v, ok := c.Arg("x", 0); !ok || v.Str != "p" {
		t.Error("positional not found")
	}
}

func TestDepthLimitRecovers(t *testing.T) {
	src := "x = " + strings.Repeat("[", 300) + strings.Repeat("]", 300) + "\nf(1)\n"
	f, err := Parse("BUILD", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Skipped) != 1 || f.Skipped[0].Reason != "unsupported syntax: expression nested too deeply" || len(f.Calls) != 1 {
		t.Errorf("skipped %+v calls %+v", f.Skipped, f.Calls)
	}
}
