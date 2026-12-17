package testcache

import "testing"

// A quoted value keeps its spaces, also several in a row, and a quoted
// property with a space is dropped whole (#72).
func TestWithoutProperties(t *testing.T) {
	for _, tc := range []struct{ opts, want string }{
		{`-Dfoo="a   b" -Dgradle.user.home=/x`, `-Dfoo="a   b"`},
		{`-Dfoo="a   b" "-Dgradle.user.home=/x y" -Xmx1g`, `-Dfoo="a   b" -Xmx1g`},
		{`'-Dorg.gradle.daemon.registry.base=/r s'  -Dbar='c  d'`, `-Dbar='c  d'`},
		{`-Dfoo="a   b"  -Xmx1g`, `-Dfoo="a   b"  -Xmx1g`},
		{"", ""},
	} {
		if got := WithoutProperties(tc.opts, "-Dgradle.user.home=", "-Dorg.gradle.daemon.registry.base="); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.opts, got, tc.want)
		}
	}
}
