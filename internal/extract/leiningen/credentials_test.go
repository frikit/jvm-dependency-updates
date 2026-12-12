package leiningen

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestMirrors(t *testing.T) {
	nexus := model.Repository{ID: "corp-mirror", URL: "https://nexus.example/repo"}
	corp := `:repositories [["corp" "https://repo.example.com/maven"]]`
	for _, tc := range []struct {
		name, in         string
		want, wantPlugin []model.Repository
		warnings         []string
	}{
		{"by ID, named", `:mirrors {"central" {:name "corp-mirror" :url "https://nexus.example/repo"}}`,
			[]model.Repository{nexus, model.Clojars}, nil, nil},
		{"regex, deduped, plugins too", `:plugin-repositories [["plug" "https://plugins.example.com/"]]
 :mirrors {#"central|clojars" {:name "corp-mirror" :url "https://u:secret@nexus.example/repo"}}`,
			[]model.Repository{nexus}, []model.Repository{nexus, {ID: "plug", URL: "https://plugins.example.com/"}}, nil},
		{"regex finds unanchored, no name", `:mirrors {#"jar" {:url "https://nexus.example/repo"}}`,
			[]model.Repository{model.MavenCentral, {ID: "jar", URL: "https://nexus.example/repo"}}, nil, nil},
		{"first match wins", `:mirrors {#"c.*" {:name "a" :url "https://a.example/"} "central" {:name "b" :url "https://b.example/"}}`,
			[]model.Repository{{ID: "a", URL: "https://a.example/"}}, nil, nil},
		{"declared repository, in a profile", corp + `
 :profiles {:dev {:mirrors {"corp" {:name "corp-mirror" :url "https://nexus.example/repo"}}}}`,
			[]model.Repository{model.MavenCentral, model.Clojars, nexus}, nil, nil},
		{"pattern Go cannot read", `:mirrors {#"(?<=x)central" {:url "https://nexus.example/repo"}}`,
			[]model.Repository{model.MavenCentral, model.Clojars}, nil, []string{`mirror pattern #"(?<=x)central" uses Java regex syntax`}},
		{"unusable URL leaves the repository out", `:mirrors {"central" {:url "file:///srv/m2"}}`,
			[]model.Repository{model.Clojars}, nil, []string{`mirror "central": repository "central": unsupported URL; the repositories it mirrors are not searched`}},
		{"malformed", `:mirrors {:central {:url "https://a.example/"} "central" {:name "x"} "clojars" "https://b.example/"}`,
			[]model.Repository{model.MavenCentral, model.Clojars}, nil, []string{"mirror key is not", `mirror "central" has no literal :url`, `mirror "clojars" has no literal :url`}},
		{"computed", `:mirrors ~(mirrors)`, []model.Repository{model.MavenCentral, model.Clojars}, nil, []string{":mirrors is not a literal map"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractString(t, "(defproject app \"1\" :dependencies [[a/a \"1\"]]\n "+tc.in+")")
			m := p.Modules[0]
			if !reflect.DeepEqual(m.Repositories, tc.want) || !reflect.DeepEqual(m.PluginRepositories, tc.wantPlugin) {
				t.Errorf("got %+v / %+v", m.Repositories, m.PluginRepositories)
			}
			checkWarnings(t, p.Warnings, tc.warnings)
		})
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

const secret = "s3cret-lein-7f21"

func TestCredentials(t *testing.T) {
	t.Setenv("LEIN_USERNAME", "env-user")
	t.Setenv("LEIN_PASSWORD", secret)
	t.Setenv("CORP-USER", "dash-user")
	t.Setenv("CORP_PASS", secret)
	t.Setenv("EMPTY", "")
	const host = "repo.example.com"
	cred := func(id, h, user, source string) model.Credential {
		pass := secret
		if user == "nopass" {
			pass = ""
		}
		return model.Credential{RepositoryID: id, Host: h, Username: user, Password: pass, Source: source}
	}
	for _, tc := range []struct {
		name, repos string
		want        []model.Credential
		warnings    []string
	}{
		{"literal", `:repositories [["corp" {:url "https://Repo.Example.com:8443/maven" :username "lit" :password "` + secret + `"}]]`,
			[]model.Credential{cred("corp", "repo.example.com:8443", "lit", "project.clj repository corp")}, nil},
		{":env", `:repositories {"corp" {:url "https://repo.example.com/maven" :username :env :password :env}}`,
			[]model.Credential{cred("corp", host, "env-user", "project.clj repository corp (:username :env, :password :env)")}, nil},
		{":env/name keeps dashes", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :env/corp-user :password :env/corp_pass}]]`,
			[]model.Credential{cred("corp", host, "dash-user", "project.clj repository corp (:username :env/corp-user, :password :env/corp_pass)")}, nil},
		{"vector falls through :gpg", `:repositories [["corp" {:url "https://repo.example.com/maven" :username [:gpg :env/missing :env] :password [:gpg :env/corp_pass]}]]`,
			[]model.Credential{cred("corp", host, "env-user", "project.clj repository corp (:username :env, :password :env/corp_pass)")}, nil},
		{"username only", `:repositories [["corp" {:url "https://repo.example.com/maven" :username "nopass"}]]`,
			[]model.Credential{cred("corp", host, "nopass", "project.clj repository corp")}, nil},
		{"set but empty", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :env/empty}]]`,
			nil, nil},
		{":creds :gpg under literals", `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg :username "lit" :password :env/corp_pass}]]`,
			[]model.Credential{cred("corp", host, "lit", "project.clj repository corp (:password :env/corp_pass)")}, nil},
		{"mirror", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :env/missing}]]
 :mirrors {#"corp|central" {:name "nexus" :url "https://nexus.example/repo" :username :env :password :env}}`,
			[]model.Credential{cred("nexus", "nexus.example", "env-user", "project.clj mirror nexus (:username :env, :password :env)")}, nil},
		{"plugin repository, profile override", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :env/missing}]]
 :profiles {:dev {:repositories [["corp" "https://repo.example.com/maven"]]}}
 :plugin-repositories [["plug" {:url "https://plugins.example.com/" :username :env :password :env}]]`,
			[]model.Credential{cred("plug", "plugins.example.com", "env-user", "project.clj repository plug (:username :env, :password :env)")}, nil},
		{"password only", `:repositories [["corp" {:url "https://repo.example.com/maven" :username nil :password :env/missing}]]`, nil, nil},
		{"missing variable", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :env/corp_user :password :env}]]`, nil,
			[]string{`:2: repository corp: no credentials sent: :username not resolved: environment variable CORP_USER is not set`}},
		{"missing password", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :env :password [:env/missing]}]]`, nil,
			[]string{`repository corp: no credentials sent: :password not resolved: environment variable MISSING is not set`}},
		{":gpg only", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :gpg :password :gpg}]]`, nil,
			[]string{`repository corp: no credentials sent: :username not resolved: :gpg (~/.lein/credentials.clj.gpg is not read)`}},
		{":creds :gpg", `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]]`, nil,
			[]string{`repository corp: no credentials sent: :username not resolved: :creds :gpg (~/.lein/credentials.clj.gpg is not read)`}},
		{"computed or empty", `:repositories [["corp" {:url "https://repo.example.com/maven" :username ~(str "` + secret + `")}]
                ["other" {:url "https://other.example.com/" :username []}]]`, nil,
			[]string{`repository corp: no credentials sent: :username not resolved: not a string, :env or :gpg`, `repository other: no credentials sent: :username not resolved: the vector is empty`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, "(defproject app \"1\" :dependencies [[a/a \"1\"]]\n "+tc.repos+")")
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var got []model.Credential
			if p.Build != nil {
				got = p.Build.Credentials
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			checkWarnings(t, p.Warnings, tc.warnings)
			exported, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for what, text := range map[string]string{"model": string(exported), "warnings": strings.Join(p.Warnings, "\n"),
				"%v": fmt.Sprintf("%v %+v %#v", p, p, p.Build)} {
				if strings.Contains(text, secret) || strings.Contains(text, "env-user") {
					t.Errorf("a credential is in the %s: %s", what, text)
				}
			}
			// jvmup export reads no credentials and warns about none.
			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil {
				t.Fatal(err)
			}
			if skipped.Build != nil || len(skipped.Warnings) != 0 {
				t.Errorf("SkipBuildConfig: build %v, warnings %q", skipped.Build, skipped.Warnings)
			}
			skipped.Warnings = p.Warnings
			if again, _ := json.Marshal(skipped); string(again) != string(exported) {
				t.Errorf("SkipBuildConfig: model %s, want %s", again, exported)
			}
		})
	}
}
