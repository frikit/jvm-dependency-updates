package metadata

import "testing"

// What JDK 21's java.util.regex.Pattern.compile says of each pattern:
// javaRegexRejects must never reject one Java reads, and catches the
// errors it knows (#183).
func TestJavaRegexRejects(t *testing.T) {
	for _, tc := range []struct {
		expr   string
		reject bool
	}{
		// Java reads these.
		{`localhost`, false},
		{`.*\.example\.com`, false},
		{`10\..*`, false},
		{`[]a]`, false},
		{`[^]a]`, false},
		{`[a[b]c]`, false},
		{`[a&&[^b]]`, false},
		{`[\d-z]`, false},
		{`\Qa.b\E`, false},
		{`\Qlocalhost`, false},
		{`\Q(`, false},
		{`\Q[a`, false},
		{`\Qa\E`, false},
		{`(?=repo1)repo1\.maven\.org`, false},
		{`(?<=a)b`, false},
		{`(?>ab)`, false},
		{`(?<n>a)\k<n>`, false},
		{`r(e)p(o)\.cl\2jars\.org`, false},
		{`a{1,}`, false},
		{`a{2}+`, false},
		{`x{1001}`, false},
		{`\b{g}`, false},
		{`\x41`, false},
		{`\x{41}`, false},
		{`A`, false},
		{`\cA`, false},
		{`\01`, false},
		{`\pL`, false},
		{`\p{Lower}`, false},
		{`\h\R\X\Z\z\G\A`, false},
		{`(?x)a #{`, false},
		{`(?i)a`, false},
		{`a)(b`, true},
		// Java rejects these.
		{`(`, true},
		{`)`, true},
		{`(?=a`, true},
		{`[`, true},
		{`[]`, true},
		{`[^]`, true},
		{`[[a]`, true},
		{`[a[]`, true},
		{`\`, true},
		{`\i`, true},
		{`\E`, true},
		{`\Qa\E\E`, true},
		{`[\b]`, true},
		{`\x4`, true},
		{`\x{}`, true},
		{`\x{41`, true},
		{`\x{4g}`, true},
		{`\u004`, true},
		{`\c`, true},
		{`\0`, true},
		{`\08`, true},
		{`{x}`, true},
		{`a{`, true},
		{`a{1`, true},
		{`a{,2}`, true},
		{`a{ 1}`, true},
		{`a{1, 2}`, true},
		{`a{2,1}`, true},
		{`(?i)a{x}`, true},
		// Java rejects these too, but jvmup leaves them to Go.
		{`\p{Foo}`, false},
		{`(?q)a`, false},
		{`[z-a]`, false},
		{`+a`, false},
	} {
		if got := javaRegexRejects(tc.expr); got != tc.reject {
			t.Errorf("%q: rejects %v, want %v", tc.expr, got, tc.reject)
		}
	}
}
