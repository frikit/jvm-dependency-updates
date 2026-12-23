package bazel

import (
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// rules_jvm_external's coursier resolver reads ~/.netrc only with
// use_credentials_from_home_netrc_file = True (from 4.5; the extension ORs
// the tags of one name), and its maven and gradle resolvers always do
// (checked with 6.7 and 7.2 through a logging repository).
func TestHomeNetrc(t *testing.T) {
	workspaceBazel(t)
	for _, tc := range []struct {
		name    string
		files   map[string]string
		want    map[string]string
		warning string
	}{
		{"default: none", map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"])
`}, nil, ""},
		{"per install, by resolver", map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"])
maven.install(artifacts = ["a:c:1"], use_credentials_from_home_netrc_file = True)
maven.install(name = "off", artifacts = ["a:d:1"], repositories = ["https://off.example/m2"], use_credentials_from_home_netrc_file = False)
maven.install(name = "pin", artifacts = ["a:e:1"], repositories = ["https://pin.example/m2"], resolver = "maven")
maven.install(name = "gradle", artifacts = ["a:f:1"], repositories = ["https://g.example/m2"], resolver = "gradle")
`}, map[string]string{"central": "coursier", "https://pin.example/m2": "resolver", "https://g.example/m2": "resolver"},
			""},
		// Each install reads ~/.netrc or not; jvmup's one lookup of a
		// repository they share sends none of it.
		{"installs that disagree", map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(name = "private", artifacts = ["a:b:1"], repositories = ["https://shared.example/m2", "https://p.example/m2"], use_credentials_from_home_netrc_file = True)
maven.install(name = "public", artifacts = ["a:c:1"], repositories = ["https://shared.example/m2"])
`}, map[string]string{"https://p.example/m2": "coursier"},
			"repository https://shared.example/m2 is listed by installs that read ~/.netrc and installs that do not (use_credentials_from_home_netrc_file); jvmup looks it up once and sends no ~/.netrc credentials to it"},
		{"WORKSPACE", map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"], repositories = ["https://w.example/m2"], use_credentials_from_home_netrc_file = True)
`}, map[string]string{"https://w.example/m2": "coursier"}, ""},
		{"not a literal", map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"], use_credentials_from_home_netrc_file = FLAG)
`}, nil, "use_credentials_from_home_netrc_file could not be evaluated; False is assumed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := run(t, tc.files)
			if !reflect.DeepEqual(p.Build.BazelNetrc, tc.want) {
				t.Errorf("BazelNetrc %v, want %v", p.Build.BazelNetrc, tc.want)
			}
			if got := strings.Join(p.Warnings, "\n"); !strings.Contains(got, tc.warning) || tc.warning == "" && got != "" {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// Two installs that write different user information into the URL of one
// repository each send their own to it; jvmup's lookups, shared by
// repository, cannot, so they send neither, as extract.MoveUserinfo does.
func TestCredentialConflict(t *testing.T) {
	p, dir := run(t, map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], repositories = ["https://u1:` + bazelSecret + `1@nexus.example.com/m2", "https://same:p@same.example.com/m2"])
maven.install(name = "other", artifacts = ["a:c:1"], repositories = ["https://u2:` + bazelSecret + `2@nexus.example.com/m2", "https://same:p@same.example.com/m2"])
`})
	want := []model.Credential{{RepositoryID: "https://same.example.com/m2", Host: "same.example.com", Username: "same", Password: "p", Source: "the repository URL in MODULE.bazel"}}
	if !reflect.DeepEqual(p.Build.Credentials, want) {
		t.Errorf("credentials %+v, want %+v", p.Build.Credentials, want)
	}
	checkWarnings(t, p.Warnings, []string{"repository https://nexus.example.com/m2 is declared with different credentials in different places; jvmup sends none of them"})
	if strings.Contains(strings.Join(p.Warnings, "\n"), bazelSecret) {
		t.Error("the password is in a warning")
	}
	// The model goes through MoveUserinfo too: nothing for that one either.
	extract.MoveUserinfo(p)
	for _, c := range p.Build.Credentials {
		if c.RepositoryID == "https://nexus.example.com/m2" {
			t.Errorf("credential %+v", c)
		}
	}
	_ = dir
}

// The maven and gradle resolvers' pin stops at a repository with
// credentials: they take credentials from ~/.netrc only (6.1 and later).
func TestPinStopsOnCredentials(t *testing.T) {
	workspaceBazel(t)
	p, _ := run(t, map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
load("@rules_jvm_external//:specs.bzl", "maven")
maven_install(artifacts = ["a:b:1"], resolver = "maven", repositories = [
    {"repo_url": "https://nexus.example.com/m2", "credentials": {"user": "u", "password": "` + bazelSecret + `"}},
])
maven_install(name = "plain", artifacts = ["a:c:1"], repositories = [
    {"repo_url": "https://nexus.example.com/m2", "credentials": {"user": "u", "password": "` + bazelSecret + `"}},
])
`})
	for _, m := range p.Modules {
		got := m.Dependencies[0].UncheckedReason
		want := ""
		if m.Name == "maven" {
			want = "rules_jvm_external's pin stops: repository https://nexus.example.com/m2 has credentials, and the maven and gradle resolvers take them from ~/.netrc only"
		}
		if got != want {
			t.Errorf("%s: reason %q, want %q", m.Name, got, want)
		}
	}
}

// Each repository is looked up with the resolver of the installs that list
// it; where they differ, with the coursier resolver and no ~/.netrc.
func TestResolverPerRepository(t *testing.T) {
	p, _ := run(t, map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(name = "m", artifacts = ["a:b:1"], repositories = ["https://m.example/m2", "https://shared.example/m2"], resolver = "maven")
maven.install(name = "g", artifacts = ["a:c:1"], repositories = ["https://g.example/m2", "https://shared.example/m2"], resolver = "gradle")
`})
	want := map[string]string{"https://m.example/m2": "maven", "https://g.example/m2": "gradle", "https://shared.example/m2": model.BazelMixedResolvers}
	if !reflect.DeepEqual(p.Build.BazelResolvers, want) || p.BazelResolver != "coursier" {
		t.Errorf("resolvers %v (%s), want %v", p.Build.BazelResolvers, p.BazelResolver, want)
	}
	if p.Build.BazelNetrc["https://shared.example/m2"] != "" {
		t.Errorf("netrc %v", p.Build.BazelNetrc)
	}
	checkWarnings(t, p.Warnings, []string{"repository https://shared.example/m2 is resolved by installs with different resolvers (gradle, maven)"})
}

// What each install sends after rules_jvm_external's precedence (the URL's
// credentials before the spec's) decides, whatever their kind; an install
// that sends nothing differs too.
func TestCredentialConflictAcrossKinds(t *testing.T) {
	workspaceBazel(t)
	for _, tc := range []struct {
		name, second string
		want         []string // users sent to shared.example
		warning      string
	}{
		{"URL and a different spec", `{"repo_url": "https://shared.example/m2", "credentials": {"user": "u2", "password": "p"}}`, nil, "declared with different credentials"},
		{"URL and none", `"https://shared.example/m2"`, nil, "declared with different credentials"},
		{"URL and the same in a spec", `{"repo_url": "https://shared.example/m2", "credentials": {"user": "u1", "password": "p"}}`, []string{"u1"}, ""},
		{"URL and a URL with a spec that loses", `{"repo_url": "https://u1:p@shared.example/m2", "credentials": {"user": "x", "password": "y"}}`, []string{"u1"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := run(t, map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"], repositories = ["https://u1:p@shared.example/m2"])
maven_install(name = "other", artifacts = ["a:c:1"], repositories = [` + tc.second + `])
`})
			var users []string
			for _, c := range p.Build.Credentials {
				users = append(users, c.Username)
			}
			if !reflect.DeepEqual(users, tc.want) {
				t.Errorf("users %q, want %q", users, tc.want)
			}
			if got := strings.Join(p.Warnings, "\n"); !strings.Contains(got, tc.warning) || tc.warning == "" && got != "" {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}

// The root module's tags of one name merge as rules_jvm_external 7.2's
// maven.bzl merges them: the last tag sets the resolver, and the last that
// names repositories (or leaves them out: Maven Central) replaces the
// repositories (observed with a pin on Bazel 8.9.0: a coursier tag then a
// maven tag pins with the maven resolver from the second tag's repository
// only; a last tag without repositories asks Maven Central).
func TestInstallTagsMerge(t *testing.T) {
	const ext = `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
`
	for _, tc := range []struct {
		name, module string
		resolver     string
		repos        string
		netrc        []string
		reason       string
	}{
		{"the last tag's resolver and repositories", ext + `maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"], use_credentials_from_home_netrc_file = True)
maven.install(resolver = "maven", repositories = ["https://b.example/m2"])
`, "maven", "https://b.example/m2", nil, ""},
		{"a last tag without repositories: Maven Central", ext + `maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"])
maven.install(artifacts = ["a:c:1"])
`, "coursier", "central", nil, ""},
		{"an empty list keeps the earlier one", ext + `maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"], use_credentials_from_home_netrc_file = True)
maven.install(artifacts = ["a:c:1"], repositories = [])
`, "coursier", "https://a.example/m2", []string{"maven"}, ""},
		{"credentials of a replaced tag do not stop the pin", ext + `maven.install(artifacts = ["a:b:1"], repositories = [{"repo_url": "https://a.example/m2", "credentials": {"user": "u", "password": "p"}}])
maven.install(resolver = "maven", repositories = ["https://b.example/m2"])
`, "maven", "https://b.example/m2", nil, ""},
		{"credentials of the last tag stop the maven resolver's pin", ext + `maven.install(artifacts = ["a:b:1"], repositories = [{"repo_url": "https://a.example/m2", "credentials": {"user": "u", "password": "p"}}])
maven.install(resolver = "maven", repositories = [])
maven.install(resolver = "gradle", repositories = [])
`, "gradle", "https://a.example/m2", nil, "rules_jvm_external's pin stops: repository https://a.example/m2 has credentials"},
		// The last tag's m2Local replaces the private repository: Bazel
		// asks only the local cache, which jvmup does not check.
		{"the last tag names only m2Local", ext + `maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"])
maven.install(artifacts = ["a:c:1"], repositories = ["m2Local"])
`, "coursier", "", nil, ""},
		// maven.artifact tags add artifacts only.
		{"maven.artifact after the install", ext + `maven.install(resolver = "maven", repositories = ["https://b.example/m2"])
maven.artifact(group = "a", artifact = "b", version = "1")
`, "maven", "https://b.example/m2", nil, ""},
		{"maven.artifact alone", ext + `maven.artifact(group = "a", artifact = "b", version = "1")
`, "coursier", "central", nil, ""},
		// Before 6.1 the tags add up, an omitted attribute adding Maven
		// Central (maven.bzl in 6.0).
		{"before 6.1: the tags add up", `bazel_dep(name = "rules_jvm_external", version = "6.0")
` + ext + `maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"])
maven.install(artifacts = ["a:c:1"], repositories = ["https://b.example/m2"])
maven.install(artifacts = ["a:d:1"])
`, "coursier", "https://a.example/m2,https://b.example/m2,central", nil, ""},
		{"6.1: the last tag's", `bazel_dep(name = "rules_jvm_external", version = "6.1")
` + ext + `maven.install(artifacts = ["a:b:1"], repositories = ["https://a.example/m2"])
maven.install(artifacts = ["a:c:1"], repositories = ["https://b.example/m2"])
`, "coursier", "https://b.example/m2", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := run(t, map[string]string{"MODULE.bazel": tc.module})
			if p.BazelResolver != tc.resolver || len(p.Modules) != 1 || repoIDs(p.Modules[0]) != tc.repos {
				t.Errorf("resolver %s, modules %+v; want %s, %s", p.BazelResolver, p.Modules, tc.resolver, tc.repos)
			}
			if !reflect.DeepEqual(p.Build.BazelNetrcModules, tc.netrc) {
				t.Errorf("netrc modules %v, want %v", p.Build.BazelNetrcModules, tc.netrc)
			}
			if got := p.Modules[0].Dependencies[0].UncheckedReason; !strings.HasPrefix(got, tc.reason) || tc.reason == "" && got != "" {
				t.Errorf("reason %q, want %q", got, tc.reason)
			}
		})
	}
}
