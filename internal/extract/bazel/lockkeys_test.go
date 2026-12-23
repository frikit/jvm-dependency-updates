package bazel

import "testing"

// Label.parseCanonical, as Bazel 7.2.1, 7.7.3 and 8.0.0 to 9.3.3 read the
// .bzl file of an extension ID (#171).
func TestCanonicalLabel(t *testing.T) {
	for _, tc := range []struct {
		label string
		names repoNames
		key   string
	}{
		{"//:ext.bzl", repoNamesPlus, "//:ext.bzl"},
		{"@@//:ext.bzl", repoNamesPlus, "//:ext.bzl"},
		{"@//:ext.bzl", repoNamesPlus, "//:ext.bzl"},
		{"@@rules_x+//a/b:c.bzl", repoNamesPlus, "rules_x+//a/b:c.bzl"},
		{"@@rules_x~//a/b:c.bzl", repoNamesTildePlus, "rules_x~//a/b:c.bzl"},
		{"@@a+b//:x.bzl", repoNamesTildePlus, "a+b//:x.bzl"},
		{"//a/b", repoNamesPlus, "//a/b:b"},
		{"@foo", repoNamesPlus, "foo//:foo"},
		{"//a:b/.", repoNamesPlus, "//a:b"},
		{"//:.", repoNamesPlus, "//:."},
		{"//a:b/c", repoNamesPlus, "//a:b/c"},
		{"//:é.bzl", repoNamesPlus, "//:é.bzl"},
		// Refused: LabelSyntaxException.
		{"foo", repoNamesPlus, ""},
		{":foo", repoNamesPlus, ""},
		{"a/b:c", repoNamesPlus, ""},
		{"//a/...", repoNamesPlus, ""},
		{"//...", repoNamesPlus, ""},
		{"//a/...:b", repoNamesPlus, ""},
		{"@@a~b//:x.bzl", repoNamesPlus, ""},
		{"@@a+b//:x.bzl", repoNamesTilde, ""},
		{"@@~a//:x.bzl", repoNamesTildePlus, ""},
		{"@@..//:x.bzl", repoNamesPlus, ""},
		{"@@.//:x.bzl", repoNamesPlus, ""},
		{"@@a b//:x.bzl", repoNamesPlus, ""},
		{"@..", repoNamesPlus, ""},
		{"//a//b:x.bzl", repoNamesPlus, ""},
		{"//a/./b:x.bzl", repoNamesPlus, ""},
		{"//a/:x.bzl", repoNamesPlus, ""},
		{"///a:x.bzl", repoNamesPlus, ""},
		{"//a\\b:x.bzl", repoNamesPlus, ""},
		{"//:", repoNamesPlus, ""},
		{"//:a/../b", repoNamesPlus, ""},
		{"//:a/./b", repoNamesPlus, ""},
		{"//:a//b", repoNamesPlus, ""},
		{"//:a/", repoNamesPlus, ""},
		{"//:a/..", repoNamesPlus, ""},
		{"//:..", repoNamesPlus, ""},
		{"//:../a", repoNamesPlus, ""},
		{"//:./a", repoNamesPlus, ""},
		{"//:/a", repoNamesPlus, ""},
		{"//a:b:c", repoNamesPlus, ""},
		{"//:a\tb", repoNamesPlus, ""},
	} {
		key, ok := canonicalLabel(tc.label, tc.names)
		if key != tc.key || ok != (tc.key != "") {
			t.Errorf("canonicalLabel(%q, %d) = %q, %v, want %q", tc.label, tc.names, key, ok, tc.key)
		}
	}
}

// Version.parse, as Bazel reads a module key: Integer.parseInt before 7.6
// and in 8.0 and 8.1, Long.parseUnsignedLong later (#171).
func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		v                       string
		longSegments, keepBuild bool
		key                     string
		crash, broken           bool
	}{
		{v: "", key: ""},
		{v: "1.0", key: "1.0"},
		{v: "1.0-rc.1+build", key: "1.0-rc.1"},
		{v: "1.0-rc.1+build", keepBuild: true, key: "1.0-rc.1+build"},
		{v: "1.0+build", key: "1.0"},
		{v: "1.0.bcr.2", key: "1.0.bcr.2"},
		{v: "1..0", crash: true},
		{v: "1.0-", crash: true},
		{v: "1.0-rc..1", crash: true},
		{v: "1.0!", crash: true},
		{v: ".1", crash: true},
		{v: "99999999999", broken: true},
		{v: "1.0-99999999999", broken: true},
		{v: "99999999999", longSegments: true, key: "99999999999"},
		{v: "999999999999999999999", broken: true},
		{v: "999999999999999999999", longSegments: true, crash: true},
	} {
		key, crash, broken := parseVersion(tc.v, tc.longSegments, tc.keepBuild)
		if key != tc.key || crash != tc.crash || broken != tc.broken {
			t.Errorf("parseVersion(%q, %v, %v) = %q, %v, %v, want %q, %v, %v", tc.v, tc.longSegments, tc.keepBuild, key, crash, broken, tc.key, tc.crash, tc.broken)
		}
	}
}

// ModuleKey.fromString and the extension IDs of moduleExtensions, facts
// and factsVersions (#171).
func TestModuleKeyAndExtensionID(t *testing.T) {
	for _, tc := range []struct {
		s, key, crash string
		broken        bool
	}{
		{s: "<root>", key: "<root>"},
		{s: "a@_", key: "a@"},
		{s: "a@", key: "a@"},
		{s: "a@1.0@2", key: "a@1.0"},
		{s: "a@1.0+b", key: "a@1.0"},
		{s: "a", crash: "IndexOutOfBoundsException"},
		{s: "", crash: "IndexOutOfBoundsException"},
		{s: "a@1..0", crash: "JsonParseException: Unable to parse ModuleKey"},
		{s: "a@99999999999", broken: true},
	} {
		key, crash, broken := moduleKey(tc.s, false, false)
		if key != tc.key || crash != tc.crash || broken != tc.broken {
			t.Errorf("moduleKey(%q) = %q, %q, %v, want %q, %q, %v", tc.s, key, crash, broken, tc.key, tc.crash, tc.broken)
		}
	}
	seven, _ := shapeOf("7.7")
	sevenTwo, _ := shapeOf("7.2")
	nine, _ := shapeOf("9.3")
	for _, tc := range []struct {
		s          string
		sh         lockShape
		key, crash string
		broken     bool
	}{
		{s: "//:ext.bzl%ext", sh: nine, key: "//:ext.bzl%ext"},
		{s: "@@//:ext.bzl%", sh: nine, key: "//:ext.bzl%"},
		{s: "//:ext.bzl%ext%<root>+x", sh: nine, key: "//:ext.bzl%ext%<root>+x"},
		{s: "//:ext.bzl%ext%<root>~x", sh: seven, key: "//:ext.bzl%ext%<root>~x"},
		{s: "//:ext.bzl%ext%a@1.0+b+x+y", sh: nine, key: "//:ext.bzl%ext%a@1.0+b"},
		{s: "//:ext.bzl%ext%<root>+x%junk", sh: nine, key: "//:ext.bzl%ext%<root>+x"},
		{s: "//:ext.bzl", sh: nine, crash: "IndexOutOfBoundsException"},
		{s: "//:ext.bzl%ext%abc", sh: nine, crash: "IndexOutOfBoundsException"},
		{s: "//:ext.bzl%ext%<root>+x", sh: seven, crash: "IndexOutOfBoundsException"},
		{s: "//:ext.bzl%ext%a+x", sh: nine, crash: "IndexOutOfBoundsException"},
		{s: "//:ext.bzl%ext%a@1..0+x", sh: nine, crash: "JsonParseException: Unable to parse ModuleExtensionID isolation key"},
		{s: "foo%ext", sh: nine, crash: "JsonParseException: Unable to parse ModuleExtensionID bzl file label"},
		{s: "@@a~b//:ext.bzl%ext", sh: nine, crash: "JsonParseException: Unable to parse ModuleExtensionID bzl file label"},
		{s: "@@a~b//:ext.bzl%ext", sh: seven, key: "a~b//:ext.bzl%ext"},
		{s: "//:ext.bzl%ext%a@99999999999~x", sh: sevenTwo, broken: true},
		{s: "//:ext.bzl%ext%a@99999999999~x", sh: seven, key: "//:ext.bzl%ext%a@99999999999~x"},
		{s: "//:ext.bzl%ext%a@99999999999+x", sh: nine, key: "//:ext.bzl%ext%a@99999999999+x"},
	} {
		key, crash, broken := extensionID(tc.s, tc.sh)
		if key != tc.key || crash != tc.crash || broken != tc.broken {
			t.Errorf("extensionID(%q, %s) = %q, %q, %v, want %q, %q, %v", tc.s, tc.sh.isolationSep, key, crash, broken, tc.key, tc.crash, tc.broken)
		}
	}
}

// ModuleExtensionEvalFactors.parse: general, and an os: and arch: list in
// any order, with other parts left out (#171).
func TestEvalFactors(t *testing.T) {
	for s, want := range map[string]string{
		"general":         "",
		"x":               "",
		"os:linux":        "linux,",
		"os:linux,arch:":  "linux,",
		"arch:x86,os:mac": "mac,x86",
		"arch:arm64":      ",arm64",
	} {
		if got := evalFactors(s); got != want {
			t.Errorf("evalFactors(%q) = %q, want %q", s, got, want)
		}
	}
}
