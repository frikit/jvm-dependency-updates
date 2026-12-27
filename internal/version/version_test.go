package version

import (
	"strings"
	"testing"
)

// Ordering fixtures include the qualifier and number vectors from Apache Maven
// 3.9.9's ComparableVersionTest (ASF, Apache License 2.0).
func TestMavenOrdering(t *testing.T) {
	for _, chain := range []string{
		"1-alpha2snapshot 1-alpha2 1-alpha-123 1-beta-2 1-beta123 1-m2 1-m11 1-rc 1-cr2 1-rc123 1-SNAPSHOT 1 1-sp 1-sp2 1-sp123 1-abc 1-def 1-pom-1 1-1-snapshot 1-1 1-2 1-123",
		"2.0 2.0.a 2-1 2.0.2 2.0.123 2.1.0 2.1-a 2.1b 2.1-c 2.1-1 2.1.0.1 2.2 2.123 11.a2 11.a11 11.b2 11.b11 11.m2 11.m11 11 11.a 11b 11c 11m",
		"1 1-1 1.1 1.2-alpha 1.2-beta 1.2 2.0.0-M1 2.0.0", "1-RC1 1-SNAPSHOT 1", "6.1.0rc3 6.1.0 6.1H.5-beta",
		"99999999999999999999 100000000000000000000",
	} {
		vs := strings.Fields(chain)
		for i, a := range vs {
			for _, b := range vs[i+1:] {
				if Compare(a, b) >= 0 || Compare(b, a) <= 0 {
					t.Errorf("expected %s < %s", a, b)
				}
			}
		}
	}
}

func TestMavenEquivalence(t *testing.T) {
	for _, chain := range []string{"1 1.0 1.0.0 1.0-0 1-GA 1-Final 1-release 00000000000000000000001", "1a 1-a 1.0.0-a", "1.rc1 1.0-cr1 1.0.0.RC1", "1a1 1-alpha-1", "1b2 1-beta2", "1m3 1-milestone3"} {
		vs := strings.Fields(chain)
		for _, v := range vs {
			if Compare(v, vs[0]) != 0 || Compare(vs[0], v) != 0 {
				t.Errorf("%s != %s", v, vs[0])
			}
		}
	}
}

func TestStability(t *testing.T) {
	for _, v := range strings.Fields("1alpha1 1-beta 1-milestone 2.0.0-M1 1.RC1 1-cr2 1-SNAPSHOT 1-preview.2 1-dev 1-ea 1-nightly 1-incubating 1b2 1-a3 1-jre-rc1") {
		if !IsPreRelease(v) {
			t.Error(v)
		}
	}
	for _, v := range strings.Fields("1 1.0-ga 1.release 2.0-jre 1-cream 1-device 1-m 1-sp1 1-betaine") {
		if IsPreRelease(v) {
			t.Error(v)
		}
	}
}

func TestFlavours(t *testing.T) {
	for v, w := range map[string]string{"32.0.0-jre": "jre", "3-ANDROID": "android", "1-jdk8": "jdk8", "1-java8": "java8", "1.0-redhat-00001": "redhat", "1-rc2-jre": "jre", "1-jre-RC2": "jre", "1.0.2": "", "1-RC1": "", "1b2": "", "1-final": "", "1-sp1": "", "1-20240101.120000-3": "", "1+build.12": "", "2.0.Alpha1": ""} {
		if got := Flavour(v); got != w {
			t.Errorf("%s: got %q want %q", v, got, w)
		}
	}
}

func TestClassification(t *testing.T) {
	for _, tc := range [][3]string{{"1", "2.0", "major"}, {"1", "1.1", "minor"}, {"1.2", "1.2.1", "patch"}, {"01.2.0", "1.2.3-jre", "patch"}, {"1.2.3", "1.2.3.1", "patch"}, {"1-rc1", "1", "patch"}, {"1.0.0-M10", "1.0.0", "patch"}, {"dev", "1", "other"}} {
		if got := Classify(tc[0], tc[1]); got != tc[2] {
			t.Error(tc, got)
		}
	}
}

func TestDynamicSelectors(t *testing.T) {
	for _, v := range strings.Fields("[1,2) (,1.0] [1] ]1.0,2.0[ ]1.0,2.0] 1.+ + latest.release latest.integration latest.milestone Latest.nightly LATEST RELEASE") {
		if !IsDynamic(v) {
			t.Error(v)
		}
	}
	for _, v := range strings.Fields("1.0 1-release 1+build.1 1.0-latest.1 latest-1") {
		if IsDynamic(v) {
			t.Error(v)
		}
	}
}

func TestQualifiersFollowVersionNumber(t *testing.T) {
	for _, v := range []string{"a1", "b2", "1.0+build.rc1"} {
		if IsPreRelease(v) {
			t.Errorf("%s marked pre-release", v)
		}
	}
	for v, w := range map[string]string{"v1.2.3": "", "v2-jre": "jre"} {
		if got := Flavour(v); got != w {
			t.Errorf("%s: got %q want %q", v, got, w)
		}
	}
}

func TestGitDescribeIsPreRelease(t *testing.T) {
	for _, v := range []string{"0.12.17-2-7c55e0", "1.0.0-3-g1a2b3c4", "3.3.0-SNAP4", "2.0.0-pre1", "2024.1-eap", "1.0.0-canary.3"} {
		if !IsPreRelease(v) {
			t.Errorf("%s should be a pre-release", v)
		}
	}
	for _, v := range []string{"32.0.0-jre", "1.2.3", "2.0.0-1"} {
		if IsPreRelease(v) {
			t.Errorf("%s should be stable", v)
		}
	}
}

func TestBuildStampIsNotFlavour(t *testing.T) {
	for v, want := range map[string]string{"9.4.53.v20231009": "", "32.0.0-jre": "jre", "31.1-android": "android", "4.1.90.Final": ""} {
		if got := Flavour(v); got != want {
			t.Errorf("Flavour(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestDateStamps(t *testing.T) {
	for v, want := range map[string]bool{
		"20040616": true, "20041228.180559": true, "200307011623": true, "19991231": true, "20231013-rc1": true,
		"3.2.2": false, "2023.0.1": false, "2023.12": false, "230521-nf-execution": false, "9.4.53.v20231009": false,
		"1.0-20040616": false, "30001231": false, "2004061": false,
	} {
		if got := IsDateStamp(v); got != want {
			t.Errorf("IsDateStamp(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestReviewCases(t *testing.T) {
	if !IsReleaseOf("0.11.10", "0.11.10-dev") || IsReleaseOf("0.11.10", "0.11.9") {
		t.Error("IsReleaseOf")
	}
	if got := Flavour("0.10.0-3-g1a2b3c4"); got != "" {
		t.Errorf("git describe flavour %q", got)
	}
	if got := Classify("v1.2.3", "v1.2.4"); got != "patch" {
		t.Errorf("v prefix classify %q", got)
	}
	if !IsDynamic("0.11+") || IsDynamic("1.0.0") {
		t.Error("prefix selector")
	}
}

// Maven's ComparableVersion is not transitive: it drops a leading zero
// before a nested qualifier, so "0a0" parses as [[alpha]] and sorts after
// the qualifier "a" while sorting before "0". Odd mixes of qualifiers that
// start with a number cycle too. jvmup follows Maven exactly (checked
// against maven-artifact 3.9.16 and 3.10.2 on 200,000 random pairs) and
// never sorts with Compare: the check keeps the newest version by one scan
// in repository order, so a cycle gives the same answer on every run.
func TestCompareMavenIntransitive(t *testing.T) {
	for _, cycle := range [][3]string{
		{"0a0", "0", "a"},
		{"1alpha00-a1-", "1", "1.a-RC"},
		{"1-alpha.2.Final-RC2-1", "1", "1.Final.1.2b"},
	} {
		a, b, c := cycle[0], cycle[1], cycle[2]
		if Compare(a, b) >= 0 || Compare(b, c) >= 0 || Compare(a, c) <= 0 {
			t.Errorf("%q/%q: %d, %q/%q: %d, %q/%q: %d", a, b, Compare(a, b), b, c, Compare(b, c), a, c, Compare(a, c))
		}
	}
}

func TestCompareEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"", "", 0},
		{"", "0", 0},
		{"", "1", -1},
		{"", "SNAPSHOT", 1}, // a qualifier below release
		{"1.0", "1.0.", 0},  // trailing separators add nothing
		{"1--1", "1-1", -1}, // each dash nests a list, as in Maven
		{"1..2", "1.0.2", 0},
		{"1.0-ALPHA", "1.0-alpha", 0},
		{"1-Final", "1-final", 0},
		{"1-é", "1-e", 1}, // unknown qualifiers compare by bytes
		{"1-sp", "1-zzz", -1},
		{"1-xyz", "1-sp", 1},   // unknown qualifiers sort after sp
		{"1.2.3", "v1.2.3", 1}, // "v" is a qualifier for Compare; only Classify trims it
		{"0001", "1", 0},
		{strings.Repeat("9", 400), strings.Repeat("9", 399), 1},
		{"1-" + strings.Repeat("a", 10000), "1-" + strings.Repeat("a", 10000), 0},
		{strings.Repeat("1.", 5000) + "1", strings.Repeat("1.", 5000), 1},
		{strings.Repeat("1-", 2000) + "rc", strings.Repeat("1-", 2000), -1},
	} {
		if got := Compare(tc.a, tc.b); got != tc.want {
			t.Errorf("Compare(%.40q, %.40q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestPolicyEdgeCases(t *testing.T) {
	for _, v := range []string{"", " ", "v", "V1", "-", "+", "日本語"} {
		IsPreRelease(v)
		Flavour(v)
	}
	if got := Classify("", "1"); got != "other" {
		t.Errorf("Classify empty current: %q", got)
	}
	if got := Classify("V1.2", "v1.3"); got != "minor" {
		t.Errorf("Classify V prefix: %q", got)
	}
	if got := Classify("1.0.0", "1"); got != "patch" {
		t.Errorf("Classify padding: %q", got)
	}
	if got := Classify("1.2.3.4", "1.2.3.5"); got != "patch" {
		t.Errorf("Classify fourth component: %q", got)
	}
	if !IsDynamic(" [1,2) ") || !IsDynamic("LATEST.Integration") || IsDynamic("") {
		t.Error("IsDynamic trims and folds case")
	}
	if IsReleaseOf("1.0", "1.0") || IsReleaseOf("1.1", "1.0-rc1") || IsReleaseOf("1.0-jre", "1.0-rc1") || !IsReleaseOf("v1.0", "1.0-RC1") {
		t.Error("IsReleaseOf")
	}
	if IsDateStamp("") || !IsDateStamp("v20040616") {
		t.Error("IsDateStamp")
	}
}

// Order has every pre-release below its release, as Gradle 9.9.4 and
// coursier 2.1.24 sort them (their comparators run on these versions): dev
// first, the other names before a release candidate. A build that git
// describe names after a tag stays above that release.
func TestOrder(t *testing.T) {
	for _, chain := range []string{
		"0.9 1.0-dev 1.0-dev2 1.0-dev10 1.0-eap1 1.0-rc1 1.0-SNAPSHOT 1.0 1.0-sp1 1.0-1 1.0-2-7c55e0 1.0.1-dev 1.0.1",
		"1.0.0-dev 1.0-preview1 1.0.0-preview2 1.0-cr1 1.0.0",
		"3.0.0-SNAP4 3.0.0-SNAP13 3.0.0-RC1 3.0.0", "24-ea+5 24-ea+12 24-ea+12.1 24", "1.0-canary1 1.0-rc1", "1.0-nightly1 1.0-rc1",
		"1.0-pre1 1.0-rc1", "1.0-incubating 1.0-SNAPSHOT", "1.0.dev 1.0", "1.0_preview2 1.0_rc1 1.0", "2.0.preview 2.0",
		"0.12.17-dev 0.12.17 0.12.17-2-7c55e0 0.12.18",
	} {
		vs := strings.Fields(chain)
		for i, a := range vs {
			if n := Order(a, a); n != 0 {
				t.Errorf("Order(%s, %[1]s) = %d", a, n)
			}
			for _, b := range vs[i+1:] {
				if Order(a, b) >= 0 || Order(b, a) <= 0 {
					t.Errorf("expected %s < %s", a, b)
				}
			}
		}
	}
	// Everything else is Maven's order, build metadata included.
	for _, p := range [][2]string{{"1.0-jre", "1.0"}, {"1.0", "1.0-sp"}, {"1.0+dev.3", "1.0"}, {"1.0-alpha1", "1.0-beta1"}, {"1.0a1", "1.0"}, {"1.0-device", "1.0"}} {
		if a, b := Order(p[0], p[1]), Compare(p[0], p[1]); a != b {
			t.Errorf("Order(%q, %q) = %d, Compare %d", p[0], p[1], a, b)
		}
	}
}

func TestNewer(t *testing.T) {
	for _, p := range [][2]string{{"1.0", "1.0-dev"}, {"1.0.0", "1.0-dev"}, {"3.0.0", "3.0.0-SNAP13"}, {"v1.0", "1.0-RC1"}, {"1.0", "v1.0-dev"}, {"1.1-dev", "1.0"}, {"1.0-RC2", "1.0-RC1"}} {
		if !Newer(p[0], p[1]) {
			t.Errorf("%s is not newer than %s", p[0], p[1])
		}
	}
	for _, p := range [][2]string{{"1.0-dev", "1.0"}, {"3.0.0-SNAP13", "3.0.0"}, {"0.12.17", "0.12.17-2-7c55e0"}, {"1.0.0-1", "1.0.0-2-dev"}, {"1.0", "1.0"}, {"1.0", "1.0.0"}, {"v1.0", "1.0"}, {"1.0", "v1.0"}, {"v1.2.3", "1.2.4"}, {"v1.3-rc1", "1.3"}} {
		if Newer(p[0], p[1]) {
			t.Errorf("%s is newer than %s", p[0], p[1])
		}
	}
}

// A revision stamp and a commit hash are neither a flavour nor the name of a
// pre-release; the versions but the made-up last two are published ones.
func TestRevisionStamps(t *testing.T) {
	for v, pre := range map[string]bool{
		"v3-rev20230822-2.0.0": false, "v1beta13-rev24-1.15.0-rc": true, "v1beta2-rev20191127-1.30.10": false, "beta-rev20261106-2.9.4": false,
		"alpha-rev20261106-2.9.4": false, "directory_v1-rev20261104-2.9.4": false, "v3.4-rev101-1.23.0": false, "v1-rev45-1.14.1-beta": true,
		"1182.v41475e53ea_43": false, "1106.v6a04bac22f47": false, "4.11.0-153.v66a_9580f1a_a_0": false, "758.v7a_ea_491852f3": false, "1382.veca_a_efe062fa_": false,
		"150.v9f8e7d6c5b4a": false, "150-beta1.v9f8e7d6c5b4a": true,
		"1.2-rc123.0a1b2c3d4e5f": true, "4.12-rc3045.ea_7b_3a_1c9d_0e": true, // Jenkins' incremental builds
	} {
		if got := IsPreRelease(v); got != pre {
			t.Errorf("IsPreRelease(%s) = %v", v, got)
		}
		if got := Flavour(v); got != "" {
			t.Errorf("Flavour(%s) = %q", v, got)
		}
	}
	for v, want := range map[string]string{"1.0.vabc": "vabc", "1.0-rev7": "", "1.0-rev7-jre": "jre", "1.0-revised": "revised"} {
		if got := Flavour(v); got != want {
			t.Errorf("Flavour(%s) = %q, want %q", v, got, want)
		}
	}
	for _, tc := range [][3]string{
		{"v3-rev20230822-2.0.0", "v3-rev20261011-2.0.0", "patch"}, {"v3-rev20230822-2.0.0", "v3-rev20261211-2.9.4", "minor"},
		{"v3-rev99-1.22.0", "v3-rev20261211-2.9.4", "major"}, {"1322.v857eeeea_9902", "1332.vc21122317a_8e", "major"},
	} {
		if got := Classify(tc[0], tc[1]); got != tc[2] {
			t.Error(tc, got)
		}
	}
	for _, p := range [][2]string{
		{"v3-rev20261211-2.9.4", "v2-rev20230822-2.0.0"}, {"v3-rev20261211-2.0.0", "v3-rev20261206-2.9.4"}, {"v3-rev20261206-2.9.4", "v3-rev20261211-2.9.3"},
		{"v3-rev20261206-2.9.4", "v3-rev20261206-2.9.4"}, {"v1-rev5-1.19.0", "v1-rev45-1.14.1-beta"},
	} {
		if Newer(p[0], p[1]) {
			t.Errorf("%s is newer than %s", p[0], p[1])
		}
	}
	if !Newer("v3-rev20261206-2.9.4", "v3-rev20261206-2.9.3") || !Newer("v3-rev20261211-2.9.3", "v3-rev99-1.23.0") {
		t.Error("a later client or revision is newer")
	}
}

// A leading v does not change the order, in either direction and whatever
// the order of the list, though Maven sorts such versions below every number.
func TestLeadingV(t *testing.T) {
	for _, p := range [][2]string{{"v1.2.4", "1.2.3"}, {"1.2.4", "v1.2.3"}, {"v1.10", "v1.9"}, {"v2.0", "1.9.9"}, {"v1.0", "1.0-rc1"}, {"1.2-rc124.0123456789ab", "1.2-rc123.fedcba987654"}} {
		if !Newer(p[0], p[1]) || Newer(p[1], p[0]) {
			t.Errorf("%s is not newer than %s", p[0], p[1])
		}
	}
	if Order("1.0", "v1.0") != -Order("v1.0", "1.0") || Order("1.0", "v1.0") == 0 {
		t.Error("1.0 and v1.0 have no fixed order")
	}
}
