package sbt

import "testing"

// Configuration strings as sbt 1.10 prints them in libraryDependencies.
func TestScope(t *testing.T) {
	for _, tc := range []struct{ configurations, want string }{
		{"", "compile"},
		{"compile", "compile"},
		{"test", "test"},
		{"provided", "provided"},
		{"optional", "optional"},
		{"runtime", "runtime"},
		{"it,test", "it"},
		{"test->test", "test"},
		{"compile->compile;test->test", "compile"},
		{"test->test;compile->compile", "test"},
		{"plugin->default(compile)", "compiler-plugin"},
		// Configuration names containing '-' stay whole.
		{"scala-tool", "scala-tool"},
		{"scala-tool->default,optional(default)", "scala-tool"},
		{"scala-doc-tool", "scala-doc-tool"},
		{"compile-internal", "compile-internal"},
		{"scala-js-test-plugin", "scala-js-test-plugin"},
		{"scala-js-test-plugin->default", "scala-js-test-plugin"},
	} {
		if got := scope(tc.configurations); got != tc.want {
			t.Errorf("scope(%q) = %q, want %q", tc.configurations, got, tc.want)
		}
	}
}
