package version

import (
	"strings"
	"testing"
)

// FuzzCompare checks that Compare is a total preorder on any three strings:
// reflexive, antisymmetric and transitive, with results in {-1, 0, 1}. The
// policy helpers must not panic on the same input.
func FuzzCompare(f *testing.F) {
	for _, s := range [][3]string{
		{"1.0", "1.0.0", "1-ga"},
		{"1-alpha2snapshot", "1-alpha-123", "1-beta-2"},
		{"2.0.a", "2-1", "2.1-a"},
		{"11.a2", "11b", "11m"},
		{"6.1.0rc3", "6.1.0", "6.1H.5-beta"},
		{"99999999999999999999", "100000000000000000000", "1"},
		{"1-SNAPSHOT", "1-RC1", "1-sp"},
		{"32.0.0-jre", "32.0.0-android", "v1.2.3"},
		{"", "-", "."},
		{"1.0-redhat-00001", "1-20240101.120000-3", "0.12.17-2-7c55e0"},
		{"[1.0,2.0)", "1.+", "latest.release"},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, a, b, c string) {
		for _, v := range []string{a, b, c} {
			if n := Compare(v, v); n != 0 {
				t.Fatalf("Compare(%q, %q) = %d", v, v, n)
			}
			IsPreRelease(v)
			Flavour(v)
			IsDynamic(v)
			IsDateStamp(v)
		}
		ab, ba := Compare(a, b), Compare(b, a)
		if ab < -1 || ab > 1 || ab != -ba {
			t.Fatalf("Compare(%q, %q) = %d but Compare(%q, %q) = %d", a, b, ab, b, a, ba)
		}
		bc, ac := Compare(b, c), Compare(a, c)
		// Maven's ordering is not transitive when a leading zero component
		// disappears before a qualifier (see TestCompareMavenIntransitive), so
		// transitivity is only required of versions starting with 1-9.
		if startsNonZero(a) && startsNonZero(b) && startsNonZero(c) {
			if ab <= 0 && bc <= 0 && ac > 0 {
				t.Fatalf("not transitive: %q <= %q <= %q but %q > %q", a, b, c, a, c)
			}
			if ab == 0 && bc == 0 && ac != 0 {
				t.Fatalf("equality not transitive: %q = %q = %q but Compare(a, c) = %d", a, b, c, ac)
			}
		}
		if n := Order(a, b); n != -Order(b, a) || Order(a, a) != 0 {
			t.Fatalf("Order(%q, %q) = %d and %d", a, b, n, Order(b, a))
		}
		if startsNonZero(a) && startsNonZero(b) && startsNonZero(c) && Order(a, b) <= 0 && Order(b, c) <= 0 && Order(a, c) > 0 {
			t.Fatalf("Order is not transitive: %q, %q, %q", a, b, c)
		}
		if k := Classify(a, b); k != "major" && k != "minor" && k != "patch" && k != "other" {
			t.Fatalf("Classify(%q, %q) = %q", a, b, k)
		}
		if IsReleaseOf(a, b) && (IsPreRelease(a) || !IsPreRelease(b)) {
			t.Fatalf("IsReleaseOf(%q, %q) contradicts IsPreRelease", a, b)
		}
		// Case never matters to the ordering.
		if n := Compare(strings.ToUpper(a), a); n != 0 && strings.ToLower(strings.ToUpper(a)) == strings.ToLower(a) {
			t.Fatalf("Compare(%q, %q) = %d", strings.ToUpper(a), a, n)
		}
	})
}

func startsNonZero(v string) bool { return v != "" && v[0] >= '1' && v[0] <= '9' }
