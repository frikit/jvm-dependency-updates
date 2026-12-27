package model

import (
	"strconv"
	"testing"
)

func TestContentRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rule          ContentRule
		group, module string
		want          bool
		err           bool
	}{
		{"group", ContentRule{Group: "com.android"}, "com.android", "a", true, false},
		{"group is not a prefix", ContentRule{Group: "com.android"}, "com.android.tools", "a", false, false},
		{"other group", ContentRule{Group: "com.android"}, "com.androidx", "a", false, false},
		{"subgroups", ContentRule{Group: "com.android", Match: MatchSubgroups}, "com.android.tools", "a", true, false},
		{"subgroups itself", ContentRule{Group: "com.android", Match: MatchSubgroups}, "com.android", "a", true, false},
		{"subgroups needs a dot", ContentRule{Group: "com.android", Match: MatchSubgroups}, "com.androidx", "a", false, false},
		{"module", ContentRule{Group: "g", Artifact: "m"}, "g", "m", true, false},
		{"other module", ContentRule{Group: "g", Artifact: "m"}, "g", "n", false, false},
		{"regex group", ContentRule{Group: `org\.jetbrains\..*`, Match: MatchRegex}, "org.jetbrains.kotlin", "x", true, false},
		{"regex is anchored", ContentRule{Group: `jetbrains`, Match: MatchRegex}, "org.jetbrains", "x", false, false},
		{"regex alternation is anchored", ContentRule{Group: `a|b`, Match: MatchRegex}, "ab", "x", false, false},
		{"regex module", ContentRule{Group: "org.jetbrains.kotlin", Artifact: ".*-for-ide", Match: MatchRegex}, "org.jetbrains.kotlin", "kotlin-compiler-for-ide", true, false},
		{"regex module mismatch", ContentRule{Group: "org.jetbrains.kotlin", Artifact: ".*-for-ide", Match: MatchRegex}, "org.jetbrains.kotlin", "kotlin-stdlib", false, false},
		// includeModule("com.example", "m") is stored as a regex, so the dot matches any character.
		{"includeModule dot", ContentRule{Group: "com.example", Artifact: "m", Match: MatchRegex}, "comXexample", "m", true, false},
		{"lookahead", ContentRule{Group: `(?!x).*`, Match: MatchRegex}, "g", "m", false, true},
		{"intersection", ContentRule{Group: `[a-z&&[^b]]+`, Match: MatchRegex}, "g", "m", false, true},
		{"unknown kind", ContentRule{Group: "g", Match: "glob"}, "g", "m", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.rule.Matches(tc.group, tc.module)
			if got != tc.want || (err != nil) != tc.err {
				t.Fatal(got, err)
			}
		})
	}
}

// Java 21 answers as want says; "error" where Go's regexp would answer
// differently, which leaves the module undecided (#289).
func TestFullMatchAsJava(t *testing.T) {
	for _, tc := range []struct{ pattern, value, want string }{
		{`com\.[a-c[x-z]]`, "com.x", "error"},
		{`[[:alpha:]]`, "b", "error"},
		{`[^a[b]]`, "c", "error"},
		{`[]a[b]]`, "a", "error"},
		{`com\.\0141`, "com.a", "error"},
		{`(a)\1`, "aa", "error"},
		{`(a)\12`, "aa2", "error"},
		{`[a-z&&[^b]]`, "a", "error"},
		{`[]a]+`, "]a", "true"},
		{`[^]a]`, "b", "true"},
		{`[^]a]`, "]", "false"},
		{`[a\[]`, "[", "true"},
		{`[a\]b]c[d]`, "]cd", "true"},
		{`\Qa[b[\0\E[c]`, `a[b[\0c`, "true"},
		{`\\0`, `\0`, "true"},
		{`com\.example(\..*)?`, "com.example.lib", "true"},
	} {
		got := "error"
		if ok, err := fullMatch(tc.pattern, tc.value); err == nil {
			got = strconv.FormatBool(ok)
		}
		if got != tc.want {
			t.Errorf("%s with %q: %s, want %s", tc.pattern, tc.value, got, tc.want)
		}
	}
}

func TestAdmits(t *testing.T) {
	include := []ContentRule{{Group: "com.android", Match: MatchSubgroups}}
	for _, tc := range []struct {
		name    string
		content *RepositoryContent
		group   string
		want    bool
	}{
		{"no filter", nil, "x", true},
		{"included", &RepositoryContent{Include: include}, "com.android.tools", true},
		{"not included", &RepositoryContent{Include: include}, "x", false},
		{"excluded", &RepositoryContent{Exclude: include}, "com.android", false},
		{"not excluded", &RepositoryContent{Exclude: include}, "x", true},
		{"included and excluded", &RepositoryContent{Include: include, Exclude: []ContentRule{{Group: "com.android.tools"}}}, "com.android.tools", false},
		{"versions only", &RepositoryContent{SnapshotsOnly: true}, "x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.content.Admits(tc.group, "m"); got != tc.want || err != nil {
				t.Fatal(got, err)
			}
		})
	}
}

func TestServesVersion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content *RepositoryContent
		version string
		want    bool
	}{
		{"no filter", nil, "1.0-SNAPSHOT", true},
		{"releases: a release", &RepositoryContent{ReleasesOnly: true}, "1.0", true},
		{"releases: a snapshot", &RepositoryContent{ReleasesOnly: true}, "1.0-SNAPSHOT", false},
		{"snapshots: a release", &RepositoryContent{SnapshotsOnly: true}, "1.0", false},
		{"snapshots: a snapshot", &RepositoryContent{SnapshotsOnly: true}, "1.0-SNAPSHOT", true},
		{"both", &RepositoryContent{ReleasesOnly: true, SnapshotsOnly: true}, "1.0", true},
		{"groups only", &RepositoryContent{Include: []ContentRule{{Group: "g"}}}, "1.0-SNAPSHOT", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.content.ServesVersion(tc.version); got != tc.want {
				t.Fatal(got)
			}
		})
	}
}

// A version rule of the module, or a filter on what the lookup is for,
// leaves it undecided; a regular expression that cannot be evaluated is an
// error.
func TestUndecided(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content *RepositoryContent
		want    bool
		err     bool
	}{
		{"no filter", nil, false, false},
		{"groups only", &RepositoryContent{Include: []ContentRule{{Group: "g"}}}, false, false},
		{"a version rule of the module", &RepositoryContent{Versioned: []ContentRule{{Group: "g", Artifact: "m"}}}, true, false},
		{"a version rule of another module", &RepositoryContent{Versioned: []ContentRule{{Group: "g", Artifact: "other"}}}, false, false},
		{"limits", &RepositoryContent{Limits: []string{"attributes"}}, true, false},
		{"a bad regular expression", &RepositoryContent{Versioned: []ContentRule{{Group: "(?<=x)g", Match: MatchRegex}}}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.content.Undecided("g", "m")
			if got != tc.want || (err != nil) != tc.err {
				t.Fatal(got, err)
			}
		})
	}
}
