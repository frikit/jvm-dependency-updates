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
		{"percent-decoded, deduped", module(`"https://us%40er:` + bazelSecret + `%2F@Nexus.Example.com/m2", "https://us%40er:` + bazelSecret + `%2F@Nexus.Example.com/m2/"`),
			[]model.Credential{cred("https://Nexus.Example.com/m2", "nexus.example.com", "us@er", bazelSecret+"/", "MODULE.bazel")}},
		{"token only, Maven Central, repository call", module(`maven.repository("https://tok@repo1.maven.org/maven2"), {"repo_url": "https://u:` + bazelSecret + `@b.example.com:8443/r"}`),
			[]model.Credential{
				cred("central", "repo1.maven.org", "tok", "", "MODULE.bazel"),
				cred("https://b.example.com:8443/r", "b.example.com:8443", "u", bazelSecret, "MODULE.bazel"),
			}},
		{"refused or without user", module(`"https://u:12/` + bazelSecret + `@nexus.example.com/m2", "https://:` + bazelSecret + `@a.example.com/m2"`), nil},
		{"WORKSPACE", map[string]string{"WORKSPACE": `load("@rules_jvm_external//:defs.bzl", "maven_install")
maven_install(artifacts = ["a:b:1"], repositories = ["https://u:` + bazelSecret + `@nexus.example.com/m2"])
`}, []model.Credential{cred(nexus, "nexus.example.com", "u", bazelSecret, "WORKSPACE")}},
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
