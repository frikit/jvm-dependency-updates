package bazel

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const bazelSecret = "s3cret-bazel-2e6b"

func TestURLCredentials(t *testing.T) {
	workspaceBazel(t)
	module := func(repos string) map[string]string {
		return map[string]string{"MODULE.bazel": `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], repositories = [` + repos + `])
use_repo(maven, "maven")
`}
	}
	const nexus = "https://nexus.example.com/m2"
	cred := func(id, host, user, pass, file string) model.Credential {
		return model.Credential{RepositoryID: id, Host: host, Username: user, Password: pass, Source: "the repository URL in " + file}
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []model.Credential
	}{
		{"none", module(`"` + nexus + `"`), nil},
		// coursier sends them as written, percent escapes kept (observed
		// with rules_jvm_external 6.7).
		{"as written, deduped", module(`"https://us%40er:` + bazelSecret + `%2F@Nexus.Example.com/m2", "https://us%40er:` + bazelSecret + `%2F@Nexus.Example.com/m2/"`),
			[]model.Credential{cred("https://Nexus.Example.com/m2", "nexus.example.com", "us%40er", bazelSecret+"%2F", "MODULE.bazel")}},
		{"token only, Maven Central, repository call", module(`maven.repository("https://tok@repo1.maven.org/maven2"), {"repo_url": "https://u:` + bazelSecret + `@b.example.com:8443/r"}`),
			[]model.Credential{
				cred("central", "repo1.maven.org", "tok", "", "MODULE.bazel"),
				cred("https://b.example.com:8443/r", "b.example.com:8443", "u", bazelSecret, "MODULE.bazel"),
			}},
		{"refused or without user", module(`"https://u:12/` + bazelSecret + `@nexus.example.com/m2", "https://:` + bazelSecret + `@a.example.com/m2"`), nil},
		{"WORKSPACE", map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"], repositories = ["https://u:` + bazelSecret + `@nexus.example.com/m2"])
`}, []model.Credential{cred(nexus, "nexus.example.com", "u", bazelSecret, "WORKSPACE")}},
		{"WORKSPACE credentials dict and specs.bzl helper", map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
load("@rules_jvm_external//:specs.bzl", "maven")
maven_install(artifacts = ["a:b:1"], repositories = [
    {"repo_url": "https://nexus.example.com/m2", "credentials": {"user": "u", "password": "` + bazelSecret + `"}},
    maven.repository("https://b.example.com:8443/r", user = "v", password = "` + bazelSecret + `"),
    maven.repository("https://c.example.com/r", "w", "` + bazelSecret + `"),
    {"repo_url": "https://x:` + bazelSecret + `@d.example.com/r", "credentials": {"user": "y", "password": "` + bazelSecret + `"}},
    maven.repository("https://open.example.com/r"),
    {"repo_url": "https://e.example.com/r"},
])
`}, []model.Credential{
			{RepositoryID: nexus, Host: "nexus.example.com", Username: "u", Password: bazelSecret, Source: "the repository credentials in WORKSPACE"},
			{RepositoryID: "https://b.example.com:8443/r", Host: "b.example.com:8443", Username: "v", Password: bazelSecret, Source: "the repository credentials in WORKSPACE"},
			{RepositoryID: "https://c.example.com/r", Host: "c.example.com", Username: "w", Password: bazelSecret, Source: "the repository credentials in WORKSPACE"},
			// The URL's own come first and win, as in rules_jvm_external.
			cred("https://d.example.com/r", "d.example.com", "x", bazelSecret, "WORKSPACE"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, dir := run(t, tc.files)
			var got []model.Credential
			if p.Build != nil {
				got = p.Build.Credentials
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			exported, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for what, text := range map[string]string{"model": string(exported), "warnings": strings.Join(p.Warnings, "\n"),
				"%v": fmt.Sprintf("%v %+v %#v", p, p, p.Build)} {
				if strings.Contains(text, bazelSecret) {
					t.Errorf("the password is in the %s: %s", what, text)
				}
			}
			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := json.Marshal(skipped); skipped.Build != nil || string(again) != string(exported) {
				t.Errorf("SkipBuildConfig: build %v, model %s, want %s", skipped.Build, again, exported)
			}
		})
	}
}

func TestSpecCredentialWarnings(t *testing.T) {
	workspaceBazel(t)
	p, _ := run(t, map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
load("@rules_jvm_external//:specs.bzl", "maven")
maven_install(artifacts = ["a:b:1"], repositories = [
    maven.repository("https://a.example.com/r", user = "u"),
    {"repo_url": "https://b.example.com/r", "credentials": CREDS},
    {"repo_url": "https://c.example.com/r", "credentials": {"user": "u", "password": SECRET + "` + bazelSecret + `"}},
    maven.repository("https://d.example.com/r", user = None, password = None),
])
`})
	if len(p.Build.Credentials) > 0 {
		t.Errorf("credentials %v", p.Build.Credentials)
	}
	checkWarnings(t, p.Warnings, []string{
		"WORKSPACE:4: repository https://a.example.com/r has a user without a password",
		"WORKSPACE:5: credentials of repository https://b.example.com/r are not a literal dict",
		"WORKSPACE:6: credentials of repository https://c.example.com/r could not be evaluated",
	})
	if strings.Contains(strings.Join(p.Warnings, "\n"), bazelSecret) {
		t.Error("the password is in a warning")
	}
}

func checkWarnings(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("warnings %q, want %q", got, want)
		return
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("warning %q, want %q", got[i], want[i])
		}
	}
}

func TestRulesVersionAndResolver(t *testing.T) {
	workspaceBazel(t)
	const install = `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"])
`
	const workspace = `load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"], repositories = ["https://repo.example/m2"])
`
	for _, tc := range []struct {
		name, file, content string
		version, resolver   string
		warning             string
	}{
		{"bazel_dep", "MODULE.bazel", `bazel_dep(name = "rules_jvm_external", version = "6.7")
` + install, "6.7", "coursier", ""},
		{"single_version_override wins", "MODULE.bazel", `single_version_override(module_name = "rules_jvm_external", version = "6.9")
bazel_dep(name = "rules_jvm_external", version = "6.7")
` + install, "6.9", "coursier", ""},
		{"archive_override", "MODULE.bazel", `bazel_dep(name = "rules_jvm_external", version = "6.7")
archive_override(module_name = "rules_jvm_external", urls = ["https://example.com/rje.zip"])
` + install, "", "coursier", ""},
		{"resolver", "MODULE.bazel", `bazel_dep(name = "rules_jvm_external", version = "7.2")
maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], resolver = "maven", lock_file = "//:maven_install.json")
`, "7.2", "maven", ""},
		{"mixed resolvers", "MODULE.bazel", `maven = use_extension("@rules_jvm_external//:extensions.bzl", "maven")
maven.install(artifacts = ["a:b:1"], resolver = "gradle")
maven.install(name = "other", artifacts = ["a:c:1"])
`, "", "coursier", "repository central is resolved by installs with different resolvers (coursier, gradle); jvmup looks it up once, with the proxies and mirrors of the coursier resolver, and sends it neither coursier's credentials nor ~/.netrc ones"},
		{"strip_prefix", "WORKSPACE", `load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
RULES_JVM_EXTERNAL_TAG = "4.5"
http_archive(
    name = "rules_jvm_external",
    strip_prefix = "rules_jvm_external-%s" % RULES_JVM_EXTERNAL_TAG,
    url = "https://github.com/bazelbuild/rules_jvm_external/archive/%s.zip" % RULES_JVM_EXTERNAL_TAG,
)
` + workspace, "4.5", "coursier", ""},
		{"release URL", "WORKSPACE", `http_archive(name = "rules_jvm_external", urls = ["https://github.com/bazel-contrib/rules_jvm_external/releases/download/5.3/rules_jvm_external-5.3.tar.gz"])
` + workspace, "5.3", "coursier", ""},
		// A token in the query is never read as the version (#50).
		{"release URL with a query", "WORKSPACE", `http_archive(name = "rules_jvm_external", urls = ["https://example.com/releases/download/5.3/rje.tar.gz?sig=releases/download/9tok/"])
` + workspace, "5.3", "coursier", ""},
		{"no version in the query", "WORKSPACE", `http_archive(name = "rules_jvm_external", urls = ["https://example.com/rje.tar.gz?x=/releases/download/9secret/"])
` + workspace, "", "coursier", ""},
		{"git tag that is no version", "WORKSPACE", `git_repository(name = "rules_jvm_external", remote = "https://example.com/rje", tag = "main branch")
` + workspace, "main branch", "coursier", ""},
		{"archive URL", "WORKSPACE", `http_archive(name = "rules_jvm_external", url = "https://github.com/bazelbuild/rules_jvm_external/archive/refs/tags/4.2.tar.gz")
` + workspace, "4.2", "coursier", ""},
		{"git tag", "WORKSPACE", `git_repository(name = "rules_jvm_external", remote = "https://github.com/bazelbuild/rules_jvm_external", tag = "3.3")
` + workspace, "3.3", "coursier", ""},
		{"unknown", "WORKSPACE", `local_repository(name = "rules_jvm_external", path = "third_party/rje")
` + workspace, "", "coursier", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, dir := run(t, map[string]string{tc.file: tc.content})
			if p.Build.RulesJVMExternal != tc.version || p.BazelResolver != tc.resolver {
				t.Errorf("version %q resolver %q, want %q %q", p.Build.RulesJVMExternal, p.BazelResolver, tc.version, tc.resolver)
			}
			// The model carries the version too, also from jvmup export,
			// which writes no build configuration (#50).
			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			exported := tc.version
			if strings.Contains(exported, " ") {
				exported = ""
			}
			if err != nil || p.RulesJVMExternal != exported || skipped.Build != nil || skipped.RulesJVMExternal != exported {
				t.Errorf("model version %q, exported %q (%v)", p.RulesJVMExternal, skipped.RulesJVMExternal, err)
			}
			got := strings.Join(p.Warnings, "\n")
			if tc.warning == "" && got != "" || !strings.Contains(got, tc.warning) {
				t.Errorf("warnings %q, want %q", got, tc.warning)
			}
		})
	}
}
