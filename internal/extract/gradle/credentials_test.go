package gradle

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

func TestReadCredentials(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []repoCredential
		ok    bool
	}{
		{"none", nil, nil, true},
		{"main and nested", map[string]string{
			"credentials.json":     `[{"id":"corp","url":"https://repo.example.com/m2","username":"u","password":"p"}]`,
			"credentials-abc.json": `[{"id":"maven","url":"https://other.example.com/","username":"v","password":""}]`,
		}, []repoCredential{
			{ID: "maven", URL: "https://other.example.com/", Username: "v"},
			{ID: "corp", URL: "https://repo.example.com/m2", Username: "u", Password: "p"},
		}, true},
		{"malformed file skipped", map[string]string{
			"credentials.json":     `[{"id":"corp","url":"https://repo.example.com/m2","username":"u","password":"p"}]`,
			"credentials-abc.json": `[{"id":"corp","password":"secret-value"`,
		}, []repoCredential{{ID: "corp", URL: "https://repo.example.com/m2", Username: "u", Password: "p"}}, false},
		{"header", map[string]string{
			"credentials.json": `[{"id":"corp","url":"https://repo.example.com/m2","headerName":"X-Token","headerValue":"t"}]`,
		}, []repoCredential{{ID: "corp", URL: "https://repo.example.com/m2", HeaderName: "X-Token", HeaderValue: "t"}}, true},
		{"not a list", map[string]string{"credentials.json": `{"id":"corp"}`}, nil, false},
		{"empty file", map[string]string{"credentials.json": ``}, nil, false},
		{"unrelated files ignored", map[string]string{"model.json": `{}`, "nested-abc.json": `{}`}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A folder name that filepath.Glob would read as a pattern, as
			// TMPDIR may hold (#117).
			dir := filepath.Join(t.TempDir(), "tmp[1]")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for name, content := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, ok := readCredentials(dir)
			if !reflect.DeepEqual(got, tc.want) || ok != tc.ok {
				t.Fatalf("got %+v %v, want %+v %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestBuildCredentials(t *testing.T) {
	repo := func(id, url string) model.Repository { return model.Repository{ID: id, URL: url} }
	// A BasicAuthentication: sent with the first request.
	cred := func(id, url, user, pass string) repoCredential {
		return repoCredential{ID: id, URL: url, Username: user, Password: pass, Schemes: []string{"basic"}}
	}
	header := func(id, url, name, value string) repoCredential {
		return repoCredential{ID: id, URL: url, HeaderName: name, HeaderValue: value}
	}
	const (
		corp  = "https://corp.example.com/releases/"
		corp2 = "https://corp.example.com/snapshots"
		other = "https://other.example.org/m2"
	)
	for _, tc := range []struct {
		name     string
		modules  []model.Module
		entries  []repoCredential
		want     []model.Credential
		warnings int
	}{
		{
			name:    "by repository ID",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp), repo("MavenRepo", other)}}},
			entries: []repoCredential{cred("corp", "https://corp.example.com/releases", "u", "p")},
			want: []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Username: "u", Password: "p",
				Source: "Gradle's credentials for repository corp"}},
		},
		{
			name: "same name, same credentials in every build",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", corp)}},
				{Repositories: []model.Repository{repo("maven", other)}, PluginRepositories: []model.Repository{repo("maven", corp)}},
			},
			entries: []repoCredential{cred("maven", corp, "u", "p"), cred("maven", other, "u", "p")},
			want: []model.Credential{{RepositoryID: "maven", Username: "u", Password: "p",
				Source: "Gradle's credentials for repository maven"}},
		},
		{
			// The unnamed repository of another project must not get them.
			name: "same name, other repository without credentials",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", corp)}},
				{Repositories: []model.Repository{repo("maven", other)}},
			},
			entries: []repoCredential{cred("maven", corp, "u", "p")},
			want: []model.Credential{{RepositoryID: "maven", RepositoryURL: "https://corp.example.com/releases", Host: "corp.example.com",
				Username: "u", Password: "p", Source: "Gradle's credentials for repository maven"}},
		},
		{
			// By ID and URL: the other repository on that host gets none.
			name: "same name, other repository on the same host without credentials",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", corp)}},
				{Repositories: []model.Repository{repo("maven", corp2)}},
			},
			entries: []repoCredential{cred("maven", corp, "u", "p")},
			want: []model.Credential{{RepositoryID: "maven", RepositoryURL: "https://corp.example.com/releases", Host: "corp.example.com",
				Username: "u", Password: "p", Source: "Gradle's credentials for repository maven"}},
		},
		{
			// Never by host alone: the repository on the default port must
			// not lend its credentials to the one on port 8443 (#134).
			name: "same name, same host, other ports and credentials",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", "https://repo.example/m2/")}},
				{Repositories: []model.Repository{repo("maven", "https://repo.example:8443/m2/")}},
			},
			entries: []repoCredential{cred("maven", "https://repo.example/m2/", "u", "p"), cred("maven", "https://repo.example:8443/m2", "v", "q")},
			want: []model.Credential{
				{RepositoryID: "maven", RepositoryURL: "https://repo.example/m2", Host: "repo.example", Username: "u", Password: "p",
					Source: "Gradle's credentials for repository maven"},
				{RepositoryID: "maven", RepositoryURL: "https://repo.example:8443/m2", Host: "repo.example:8443", Username: "v", Password: "q",
					Source: "Gradle's credentials for repository maven"},
			},
		},
		{
			name: "same URL, different credentials",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("corp", corp)}},
			},
			entries:  []repoCredential{cred("corp", corp, "u", "p"), cred("corp", corp, "u", "q")},
			warnings: 1,
		},
		{
			// Matched by name and URL: another repository at that URL
			// gets none, and the names tell their credentials apart (#134).
			name:    "other names at the same URL",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp), repo("other", corp), repo("third", corp)}}},
			entries: []repoCredential{cred("corp", corp, "u", "p"), cred("third", corp, "v", "q")},
			want: []model.Credential{
				{RepositoryID: "corp", Host: "corp.example.com", Username: "u", Password: "p", Source: "Gradle's credentials for repository corp"},
				{RepositoryID: "third", Host: "corp.example.com", Username: "v", Password: "q", Source: "Gradle's credentials for repository third"},
			},
		},
		{
			// A buildscript classpath with the plugin repositories' URLs
			// is looked up in the plugin repositories, under their names.
			name:    "buildscript repository matched by URL",
			modules: []model.Module{{PluginRepositories: []model.Repository{repo("plugins", corp)}}},
			entries: []repoCredential{cred("buildscriptCorp", corp, "u", "p")},
			want: []model.Credential{{RepositoryID: "plugins", Host: "corp.example.com", Username: "u", Password: "p",
				Source: "Gradle's credentials for repository plugins"}},
		},
		{
			// Else its own repositories are in the model (#267).
			name:    "buildscript repository by name",
			modules: []model.Module{{PluginRepositories: []model.Repository{repo("plugins", corp)}}, {PluginRepositories: []model.Repository{repo("buildscriptCorp", corp)}}},
			entries: []repoCredential{cred("buildscriptCorp", corp, "u", "p")},
			want: []model.Credential{{RepositoryID: "buildscriptCorp", Host: "corp.example.com", Username: "u", Password: "p",
				Source: "Gradle's credentials for repository buildscriptCorp"}},
		},
		{
			name:    "repositories outside the model and empty usernames are ignored",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp)}}},
			entries: []repoCredential{cred("x", other, "u", "p"), cred("corp", corp, "", "p")},
		},
		{
			// Gradle sends the HTTP header of a repository with an
			// HttpHeaderAuthentication with every request to it (#119).
			name:    "header by repository ID",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp), repo("MavenRepo", other)}}},
			entries: []repoCredential{header("corp", corp, "X-Token", "t")},
			want: []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Headers: map[string]string{"X-Token": "t"},
				Source: "Gradle's credentials for repository corp"}},
		},
		{
			// Not by host: another repository there may be on another port.
			name: "header by repository ID and URL",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", "https://repo.example/m2/")}},
				{Repositories: []model.Repository{repo("maven", "https://repo.example:8443/m2/")}},
			},
			entries: []repoCredential{header("maven", "https://repo.example/m2/", "Authorization", "Bearer t")},
			want: []model.Credential{{RepositoryID: "maven", RepositoryURL: "https://repo.example/m2", Host: "repo.example",
				Headers: map[string]string{"Authorization": "Bearer t"}, Source: "Gradle's credentials for repository maven"}},
		},
		{
			name: "same name, a header and a password",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", corp)}},
				{Repositories: []model.Repository{repo("maven", corp2)}},
			},
			entries: []repoCredential{header("maven", corp, "X-Token", "t"), cred("maven", corp2, "u", "p")},
			want: []model.Credential{
				{RepositoryID: "maven", RepositoryURL: "https://corp.example.com/releases", Host: "corp.example.com",
					Headers: map[string]string{"X-Token": "t"}, Source: "Gradle's credentials for repository maven"},
				{RepositoryID: "maven", RepositoryURL: "https://corp.example.com/snapshots", Host: "corp.example.com",
					Username: "u", Password: "p", Source: "Gradle's credentials for repository maven"},
			},
		},
		{
			name: "same name, same URL, different credentials",
			modules: []model.Module{
				{Repositories: []model.Repository{repo("maven", corp)}},
				{Repositories: []model.Repository{repo("maven", corp2)}},
			},
			entries: []repoCredential{cred("maven", corp, "u", "p"), cred("maven", corp, "u", "q"), cred("maven", corp2, "v", "r")},
			want: []model.Credential{{RepositoryID: "maven", RepositoryURL: "https://corp.example.com/snapshots", Host: "corp.example.com",
				Username: "v", Password: "r", Source: "Gradle's credentials for repository maven"}},
			warnings: 1,
		},
		{
			// Gradle fails every request to the repository (#134).
			name:    "fails",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp), repo("other", other)}}},
			entries: []repoCredential{{ID: "corp", URL: corp, Fails: "userinfoWithHeader", HeaderName: "X-Token", HeaderValue: "t"},
				{ID: "other", URL: other, Fails: "headerWithoutName"}},
			want: []model.Credential{
				{RepositoryID: "corp", Host: "corp.example.com", Fails: failReasons["userinfoWithHeader"], Source: "Gradle's credentials for repository corp"},
				{RepositoryID: "other", Host: "other.example.org", Fails: failReasons["headerWithoutName"], Source: "Gradle's credentials for repository other"},
			},
		},
		{
			// A newer init script's reason: the entry says nothing else.
			name:    "unknown failure ignored",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp)}}},
			entries: []repoCredential{{ID: "corp", URL: corp, Fails: "other", Username: "u", Password: "p"}},
		},
		{
			// Gradle sends the header with an empty value (#134).
			name:    "header with an empty value",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp)}}},
			entries: []repoCredential{header("corp", corp, "X-Token", "")},
			want: []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Headers: map[string]string{"X-Token": ""},
				Source: "Gradle's credentials for repository corp"}},
		},
		{
			// Gradle holds them, without an HttpHeaderAuthentication, but
			// does not send them.
			name:    "unsent header",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp)}}},
			entries: []repoCredential{{ID: "corp", URL: corp, Unsent: true}},
			want: []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Unsent: true,
				Source: "Gradle's credentials for repository corp"}},
		},
		{
			name:    "header without a name ignored",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp)}}},
			entries: []repoCredential{header("corp", corp, "", "t")},
		},
		{
			// Without a BasicAuthentication, Gradle sends a username and
			// password after a 401 that asks for Basic authentication; with a
			// DigestAuthentication alone, only as Digest authentication
			// (#147).
			name:    "when the username and password go",
			modules: []model.Module{{Repositories: []model.Repository{repo("plain", corp), repo("digest", corp2), repo("both", other)}}},
			entries: []repoCredential{{ID: "plain", URL: corp, Username: "u", Password: "p"},
				{ID: "digest", URL: corp2, Username: "u", Password: "p", Schemes: []string{"digest"}},
				{ID: "both", URL: other, Username: "u", Password: "p", Schemes: []string{"digest", "basic"}}},
			want: []model.Credential{
				{RepositoryID: "plain", Host: "corp.example.com", Username: "u", Password: "p", AfterBasic: true, Source: "Gradle's credentials for repository plain"},
				{RepositoryID: "digest", Host: "corp.example.com", Username: "u", Password: "p", Unsent: true, DigestOnly: true, Source: "Gradle's credentials for repository digest"},
				{RepositoryID: "both", Host: "other.example.org", Username: "u", Password: "p", Source: "Gradle's credentials for repository both"},
			},
		},
		{
			// An authentication { } Gradle refuses gives no credentials: it
			// leaves the dependencies of the projects that resolve through
			// the repository unchecked (markUnresolvable), and another
			// project may declare the same repository without it (#162). A
			// header with an empty name fails every request (#147).
			name: "refused authentication and an empty header name",
			modules: []model.Module{{Repositories: []model.Repository{repo("none", corp), repo("kind", corp2), repo("twice", other),
				repo("info", "https://u:p@info.example/m2"), repo("empty", "https://empty.example/m2")}}},
			entries: []repoCredential{{ID: "none", URL: corp, Fails: "authenticationWithoutCredentials", Schemes: []string{"header"}},
				{ID: "kind", URL: corp2, Fails: "credentialsNotSupported", Schemes: []string{"header"}, Username: "u", Password: "p"},
				{ID: "twice", URL: other, Fails: "authenticationTwice", Schemes: []string{"basic", "basic"}},
				{ID: "info", URL: "https://u:p@info.example/m2", Fails: "authenticationWithoutCredentials", Schemes: []string{"header"}},
				{ID: "empty", URL: "https://empty.example/m2", Fails: "headerWithEmptyName"}},
			want: []model.Credential{
				{RepositoryID: "empty", Host: "empty.example", Fails: failReasons["headerWithEmptyName"], Source: "Gradle's credentials for repository empty"},
			},
		},
		{
			// Two projects declare repository corp at the same URL, one with
			// an authentication { } Gradle refuses: the other's credentials
			// are used, without a warning (#162).
			name:    "refused in one project only",
			modules: []model.Module{{Repositories: []model.Repository{repo("corp", corp)}}, {Repositories: []model.Repository{repo("corp", corp)}}},
			entries: []repoCredential{{ID: "corp", URL: corp, Fails: "credentialsNotSupported", Schemes: []string{"header"}},
				{ID: "corp", URL: corp, Username: "u", Password: "p"}},
			want: []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Username: "u", Password: "p", AfterBasic: true,
				Source: "Gradle's credentials for repository corp"}},
		},
		{
			name:    "local repository",
			modules: []model.Module{{Repositories: []model.Repository{repo("maven", "file:/home/u/repo"), repo("maven", corp)}}},
			entries: []repoCredential{cred("maven", corp, "u", "p")},
			want: []model.Credential{{RepositoryID: "maven", RepositoryURL: "https://corp.example.com/releases", Host: "corp.example.com",
				Username: "u", Password: "p", Source: "Gradle's credentials for repository maven"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, warnings := buildCredentials(&model.Project{Modules: tc.modules}, tc.entries)
			if !reflect.DeepEqual(got, tc.want) || len(warnings) != tc.warnings {
				t.Fatalf("got %#v %q, want %#v and %d warnings", got, warnings, tc.want, tc.warnings)
			}
			for _, w := range warnings {
				if strings.Contains(w, "example") {
					t.Errorf("warning names more than the repository: %s", w)
				}
			}
		})
	}
}

// Gradle fails every resolution through a repository whose authentication
// { } it refuses, the repositories before it too, Maven or Ivy (observed
// with Gradle 8.5 and 9.9.4): the library dependencies of a module that
// resolves through it are unchecked, its plugins are not (#147). Only the
// modules whose own list has the refused repository: another project's
// repository of the same name and URL is not refused (#162).
func TestMarkUnresolvable(t *testing.T) {
	const bad, good = "https://bad.example/m2", "https://good.example/m2/"
	deps := func() []model.Dependency {
		return []model.Dependency{{Group: "g", Artifact: "lib", Version: "1", Kind: model.KindLibrary},
			{Group: "g", Artifact: "bom", Version: "1", Kind: model.KindBOM},
			{Group: "g", Artifact: "plugin", Version: "1", Kind: model.KindPlugin}}
	}
	p := &model.Project{Modules: []model.Module{
		{Name: ":a", Dependencies: deps(), Repositories: []model.Repository{{ID: "good", URL: good}, {ID: "bad", URL: bad + "/"}},
			PluginRepositories: []model.Repository{{ID: "gradlePluginPortal", URL: "https://plugins.gradle.org/m2/"}}},
		{Name: ":b", Dependencies: deps(), Repositories: []model.Repository{{ID: "good", URL: good}}},
		// The same repository, declared without the refused authentication { }.
		{Name: ":c", Dependencies: deps(), Repositories: []model.Repository{{ID: "bad", URL: bad}}},
		// Without plugin repositories its plugins resolve through the same list.
		{Name: ":d", Dependencies: deps(), Repositories: []model.Repository{{ID: "bad", URL: bad}}},
		// An Ivy repository, which is not in the model.
		{Name: ":e", Dependencies: deps(), Repositories: []model.Repository{{ID: "good", URL: good}},
			PluginRepositories: []model.Repository{{ID: "gradlePluginPortal", URL: "https://plugins.gradle.org/m2/"}}},
		// User information next to an HttpHeaderAuthentication.
		{Name: ":f", Dependencies: deps()[:1]},
		// A reason this jvmup does not know.
		{Name: ":g", Dependencies: deps()[:1]},
		// User information next to two HttpHeaderAuthentications: a
		// reason without text of its own for it.
		{Name: ":i", Dependencies: deps()[:1]},
		// No extras for it.
		{Name: ":h", Dependencies: deps()[:1]},
	}}
	none := &refusedRepository{Repository: "bad", Fails: "authenticationWithoutCredentials", Schemes: []string{"header"}}
	var extras exportExtras
	extras.Modules = make([]exportModule, 8)
	extras.Modules[0].RefusedRepository = none
	extras.Modules[3].RefusedRepository = none
	extras.Modules[4].RefusedRepository = &refusedRepository{Repository: "ivy", Fails: "authenticationWithoutCredentials", Schemes: []string{"basic"}}
	extras.Modules[5].RefusedRepository = &refusedRepository{Repository: "info", Fails: "authenticationWithoutCredentials", Schemes: []string{"header"}, Userinfo: true}
	extras.Modules[6].RefusedRepository = &refusedRepository{Repository: "x", Fails: "unknown"}
	extras.Modules[7].RefusedRepository = &refusedRepository{Repository: "twice", Fails: "authenticationTwice", Schemes: []string{"header", "header"}, Userinfo: true}
	markUnresolvable(p, &extras)
	const why = "Gradle cannot resolve the dependencies of this project through repository bad: its authentication { } needs credentials and it has none; give it the credentials its authentication { } takes, or remove the authentication { }"
	const ivy = "Gradle cannot resolve the dependencies of this project through repository ivy: its authentication { } needs credentials and it has none; give it the credentials its authentication { } takes, or remove the authentication { }"
	const info = "Gradle cannot resolve the dependencies of this project through repository info: its authentication { } has an HttpHeaderAuthentication and it has no credentials; give it HttpHeaderCredentials and remove the user information from its URL, or remove the HttpHeaderAuthentication"
	for _, tc := range []struct {
		module int
		want   []string
	}{
		{0, []string{why, why, ""}},
		{1, []string{"", "", ""}},
		{2, []string{"", "", ""}},
		{3, []string{why, why, why}},
		{4, []string{ivy, ivy, ""}},
		{5, []string{info}},
		{6, []string{""}},
		{7, []string{"Gradle cannot resolve the dependencies of this project through repository twice: its authentication { } has two schemes of the same kind"}},
		{8, []string{""}},
	} {
		var got []string
		for _, d := range p.Modules[tc.module].Dependencies {
			got = append(got, d.UncheckedReason)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", p.Modules[tc.module].Name, got, tc.want)
		}
	}
}

// A library repository Gradle fails every request to fails the lookups of
// the projects whose own list holds it, and no other: another project's
// repository of the same name and URL keeps its own credentials, or none,
// without a warning about two declarations; a plugin or buildscript
// repository's failure still counts by name and URL (#175).
func TestScopeFailingRepositories(t *testing.T) {
	const corp, other = "https://corp.example/m2/", "https://other.example/m2"
	p := &model.Project{Modules: []model.Module{
		{Name: ":a", Repositories: []model.Repository{{ID: "corp", URL: corp}, {ID: "other", URL: other}}},
		{Name: ":b", Repositories: []model.Repository{{ID: "corp", URL: corp}}},
		{Name: ":c", Repositories: []model.Repository{{ID: "corp", URL: corp}}},
		{Name: ":d", Repositories: []model.Repository{{ID: "other", URL: other}}},
		// The plugin repositories are not the project's list.
		{Name: ":e", Repositories: []model.Repository{{ID: "plugins", URL: other}}, PluginRepositories: []model.Repository{{ID: "plugins", URL: other}}},
	}}
	var extras exportExtras
	extras.Modules = make([]exportModule, 5)
	extras.Modules[0].FailingRepositories = []failingRepository{{Repository: "corp", URL: "https://corp.example/m2", Fails: "headerWithoutName"},
		{Repository: "other", URL: other, Fails: "unknown"}}
	extras.Modules[2].FailingRepositories = []failingRepository{{Repository: "corp", URL: corp, Fails: "headerWithEmptyName"}}
	scopeFailingRepositories(p, &extras)
	for i, want := range []string{"gradle-fails:headerWithoutName", "", "gradle-fails:headerWithEmptyName", "", ""} {
		if got := p.Modules[i].Repositories[0].Scope; got != want {
			t.Errorf("%s: scope %q, want %q", p.Modules[i].Name, got, want)
		}
	}
	if got := p.Modules[0].Repositories[1].Scope; got != "" {
		t.Errorf("a reason this jvmup does not know: scope %q", got)
	}
	entries := []repoCredential{
		{ID: "corp", URL: corp, Fails: "headerWithoutName", Library: true},
		{ID: "corp", URL: corp, Fails: "headerWithEmptyName", Library: true},
		{ID: "corp", URL: corp, Username: "u", Password: "p"},
		{ID: "plugins", URL: other, Fails: "headerWithoutName"},
	}
	creds, warnings := buildCredentials(p, entries)
	if len(warnings) != 0 {
		t.Errorf("warnings %q", warnings)
	}
	const source = "Gradle's credentials for repository "
	want := []model.Credential{
		{RepositoryID: "corp", Host: "corp.example", Username: "u", Password: "p", AfterBasic: true, Source: source + "corp"},
		{RepositoryID: "plugins", Host: "other.example", Fails: failReasons["headerWithoutName"], Source: source + "plugins"},
		{RepositoryID: "corp", RepositoryScope: "gradle-fails:headerWithoutName", RepositoryURL: "https://corp.example/m2", Host: "corp.example",
			Fails: failReasons["headerWithoutName"], Source: source + "corp"},
		{RepositoryID: "corp", RepositoryScope: "gradle-fails:headerWithEmptyName", RepositoryURL: "https://corp.example/m2", Host: "corp.example",
			Fails: failReasons["headerWithEmptyName"], Source: source + "corp"},
	}
	if !slices.EqualFunc(creds, want, model.Credential.Equal) {
		t.Errorf("credentials\n%#v\nwant\n%#v", creds, want)
	}
}

// The init script reports a refused repository with each module of each
// build's export, the nested builds' too; jvmup marks the modules of that
// build before it merges the builds, and the report never reaches the
// model (#162).
func TestExtractRefusedRepository(t *testing.T) {
	dir := t.TempDir()
	dep := []map[string]any{{"group": "com.example", "artifact": "lib", "version": "1.0", "scope": "implementation", "sourceSetScope": true}}
	refused := func(repository, fails string, schemes ...string) map[string]any {
		return map[string]any{"repository": repository, "fails": fails, "schemes": schemes, "userinfo": false}
	}
	export := func(root string, included []map[string]string, modules ...map[string]any) string {
		data, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "toolVersion": "9.9.4", "root": root,
			"modules": modules, "includedBuilds": included})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	inc, buildSrc := filepath.Join(dir, "inc"), filepath.Join(dir, "buildSrc")
	main := export(dir, []map[string]string{{"name": "inc", "dir": inc}},
		map[string]any{"name": ":", "dependencies": dep, "coordinates": "g:root"},
		map[string]any{"name": ":a", "dependencies": dep, "coordinates": "g:a", "refusedRepository": refused("corp", "credentialsNotSupported", "header")})
	nested, err := json.Marshal(map[string]string{
		"nested-inc.json": export(inc, nil,
			map[string]any{"name": ":", "dependencies": dep, "coordinates": "g:inc", "refusedRepository": refused("ivy", "authenticationWithoutCredentials", "basic")},
			map[string]any{"name": ":x", "dependencies": dep, "coordinates": "g:x"}),
		"nested-buildsrc.json": export(buildSrc, nil,
			map[string]any{"name": ":", "dependencies": dep, "coordinates": "g:buildSrc", "refusedRepository": refused("corp", "authenticationTwice", "basic", "basic")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "write", "-Djvmup.out=", main)
	t.Setenv("JVMUP_FAKE_NESTED", string(nested))
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "refusedRepository") || strings.Contains(string(data), "credentialsNotSupported") {
		t.Errorf("the export's report is in the model: %s", data)
	}
	const prefix = "Gradle cannot resolve the dependencies of this project through repository "
	want := map[string]string{
		":":         "",
		":a":        prefix + "corp: " + resolutionFails["credentialsNotSupported"],
		":inc":      prefix + "ivy: " + resolutionFails["authenticationWithoutCredentials"],
		":inc:x":    "",
		":buildSrc": prefix + "corp: " + resolutionFails["authenticationTwice"],
	}
	got := map[string]string{}
	for _, m := range p.Modules {
		if len(m.Dependencies) == 1 && m.Dependencies[0].Artifact == "lib" {
			got[m.Name] = m.Dependencies[0].UncheckedReason
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("unchecked reasons %q, want %q", got, want)
	}
}

// The init script reports the failing repositories of each project with
// each module of each build's export, the nested builds' too; jvmup scopes
// them per export, before it merges the builds, and the report never
// reaches the model (#175).
func TestExtractFailingRepositories(t *testing.T) {
	dir := t.TempDir()
	const corp = "https://corp.example/m2/"
	dep := []map[string]any{{"group": "com.example", "artifact": "lib", "version": "1.0", "scope": "implementation", "sourceSetScope": true}}
	repos := []map[string]string{{"id": "corp", "url": corp}}
	failing := func(fails string) []map[string]string {
		return []map[string]string{{"repository": "corp", "url": corp, "fails": fails}}
	}
	export := func(root string, included []map[string]string, modules ...map[string]any) string {
		data, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "toolVersion": "9.9.4", "root": root,
			"modules": modules, "includedBuilds": included})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	inc := filepath.Join(dir, "inc")
	main := export(dir, []map[string]string{{"name": "inc", "dir": inc}},
		map[string]any{"name": ":", "dependencies": dep, "repositories": repos, "coordinates": "g:root"},
		map[string]any{"name": ":a", "dependencies": dep, "repositories": repos, "coordinates": "g:a", "failingRepositories": failing("headerWithoutName")})
	nested, err := json.Marshal(map[string]string{
		"nested-inc.json": export(inc, nil,
			map[string]any{"name": ":", "dependencies": dep, "repositories": repos, "coordinates": "g:inc", "failingRepositories": failing("headerWithEmptyName")},
			map[string]any{"name": ":x", "dependencies": dep, "repositories": repos, "coordinates": "g:x"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	command := fakeTool(t, "write", "-Djvmup.out=", main)
	t.Setenv("JVMUP_FAKE_NESTED", string(nested))
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: command, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "failingRepositories") || strings.Contains(string(data), "headerWithoutName") {
		t.Errorf("the export's report is in the model: %s", data)
	}
	want := map[string]string{":": "", ":a": failScope + "headerWithoutName", ":inc": failScope + "headerWithEmptyName", ":inc:x": ""}
	got := map[string]string{}
	for _, m := range p.Modules {
		if len(m.Repositories) == 1 {
			got[m.Name] = m.Repositories[0].Scope
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("scopes %q, want %q", got, want)
	}
}

func TestAddBuildCredentials(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`[{"id":"corp","url":"https://corp.example.com/","username":"u","password":"pw-1"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	p := &model.Project{Modules: []model.Module{{Repositories: []model.Repository{{ID: "corp", URL: "https://corp.example.com/"}}}}}
	addBuildCredentials(p, dir)
	if p.Build == nil || len(p.Build.Credentials) != 1 || len(p.Warnings) != 0 {
		t.Fatalf("unexpected build config %+v, warnings %q", p.Build, p.Warnings)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`[{"password":"pw-1"`), 0600); err != nil {
		t.Fatal(err)
	}
	p = &model.Project{Modules: p.Modules}
	addBuildCredentials(p, dir)
	if p.Build != nil || len(p.Warnings) != 1 || strings.Contains(p.Warnings[0], "pw-1") {
		t.Fatalf("unexpected build config %+v, warnings %q", p.Build, p.Warnings)
	}
}

// On a Gradle version whose internals differ, the init script warns instead
// of reading no credentials in silence. A changed copy of the script stands
// in for such a version.
func TestIntegrationCredentialProblems(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	saved := initScript
	t.Cleanup(func() { initScript = saved })
	for _, tc := range []struct{ name, old, new, want string }{
		{"renamed property", "repo.configuredCredentials", "repo.configuredCredentialsRenamed",
			"reading the credentials of repository corp failed on Gradle %s (groovy.lang.MissingPropertyException)"},
		{"other provider", "'$FixedValueProvider'", "'$RenamedProvider'",
			"Gradle %s keeps the credentials of repository corp in a way jvmup does not know (org.gradle.api.internal.provider.Providers$FixedValueProvider)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !bytes.Contains(saved, []byte(tc.old)) {
				t.Fatalf("the init script has no %s", tc.old)
			}
			initScript = bytes.ReplaceAll(saved, []byte(tc.old), []byte(tc.new))
			dir := t.TempDir()
			userHome := extracttest.GradleHome(t)
			for name, content := range map[string]string{
				filepath.Join(dir, "settings.gradle"): "rootProject.name = 'creds'\n",
				filepath.Join(dir, "build.gradle"): "repositories { maven { name = 'corp'; url = uri('https://corp.example.invalid/m2')\n" +
					"    credentials { username = 'u'; password = '" + itPass + "' } } }\n",
				filepath.Join(userHome, "gradle.properties"): "org.gradle.daemon=false\n",
			} {
				if err := os.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GRADLE_USER_HOME", userHome)
			var log bytes.Buffer
			p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
			if err != nil {
				t.Fatalf("%v\n%s", err, log.String())
			}
			want := fmt.Sprintf(tc.want, p.ToolVersion)
			if p.Build != nil && len(p.Build.Credentials) > 0 || !slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.HasPrefix(w, want) }) {
				t.Errorf("credentials %v, warnings %q, want %q", p.Build, p.Warnings, want)
			}
			if strings.Contains(strings.Join(p.Warnings, "\n")+log.String(), itPass) {
				t.Error("the password is in a warning or the log")
			}
		})
	}
}

// The init script reports, by class name, credentials it could not read on
// this Gradle version; they become warnings without any value.
func TestProblemWarnings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   map[string]string
		version string
		want    []string
	}{
		{"none", nil, "9.9.4", nil},
		{"unknown provider", map[string]string{"problems.json": `[{"repository":"corp","provider":"org.gradle.api.internal.provider.OtherProvider"}]`}, "9.10",
			[]string{"Gradle 9.10 keeps the credentials of repository corp in a way jvmup does not know (org.gradle.api.internal.provider.OtherProvider), so they were not read; jvmup uses the credential files it reads itself"}},
		{"exceptions, in a nested build too, once each", map[string]string{
			"problems.json":     `[{"repository":"corp","error":"groovy.lang.MissingPropertyException"},{"error":"java.lang.IllegalStateException"}]`,
			"problems-abc.json": `[{"repository":"corp","error":"groovy.lang.MissingPropertyException"}]`,
			"credentials.json":  `[]`,
			"nested-abc.json":   `{}`,
			"problems-bad.txt":  `x`,
		}, "8.5", []string{
			"reading the credentials of repository corp failed on Gradle 8.5 (groovy.lang.MissingPropertyException); jvmup uses the credential files it reads itself",
			"reading the credentials of the repositories failed on Gradle 8.5 (java.lang.IllegalStateException); jvmup uses the credential files it reads itself",
		}},
		{"unreadable file, no version", map[string]string{"problems.json": `[{"repository":"corp","error":`}, "",
			[]string{"the problems Gradle had reading repository credentials could not be read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A folder name that filepath.Glob would read as a pattern, as
			// TMPDIR may hold (#117).
			dir := filepath.Join(t.TempDir(), "tmp[1]")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for name, content := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got := problemWarnings(dir, tc.version); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("warnings\n%q\nwant\n%q", got, tc.want)
			}
			// They reach the project, and the credentials file is still read.
			p := &model.Project{ToolVersion: tc.version}
			addBuildCredentials(p, dir)
			if len(p.Warnings) != len(tc.want) {
				t.Errorf("project warnings %q", p.Warnings)
			}
		})
	}
}

const (
	itUser = "gradle-reader-31c7"
	itPass = "gradle-secret-9e02"
)

// newAuthRepo serves com.example.private:lib 1.0 and 1.1 (metadata only) to
// requests that authenticate as itUser, or carry itPass in the header
// X-It-Token.
func newAuthRepo(t *testing.T) *httptest.Server {
	t.Helper()
	metadata := `<metadata><groupId>com.example.private</groupId><artifactId>lib</artifactId>` +
		`<versioning><latest>1.1</latest><release>1.1</release><versions><version>1.0</version><version>1.1</version></versions></versioning></metadata>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if user, pass, ok := req.BasicAuth(); (!ok || user != itUser || pass != itPass) && req.Header.Get("X-It-Token") != itPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if req.URL.Path != "/com/example/private/lib/maven-metadata.xml" {
			http.NotFound(w, req)
			return
		}
		fmt.Fprint(w, metadata)
	}))
	t.Cleanup(server.Close)
	return server
}

// privateLatest checks the exported build's com.example.private:lib with
// the build's credentials (or none) and a home without any credential file.
func privateLatest(t *testing.T, p *model.Project, build *model.BuildConfig) (status string, errors []string) {
	t.Helper()
	client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir(), Tool: p.Tool, ProjectDir: p.Root, Build: build})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	for _, r := range report.Results {
		if r.Dependency.Group == "com.example.private" {
			return r.Status + " " + r.Latest, report.Errors
		}
	}
	t.Fatalf("com.example.private:lib not checked: %+v", report)
	return "", nil
}

// Credentials that only Gradle knows (an init.d script in the Gradle user
// home, an environment lookup in the build script, credentials(PasswordCredentials)
// with a -D property) reach jvmup's lookups, but never the model or the log.
func TestIntegrationBuildCredentials(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "JVMUP_REPO_MAVEN_USERNAME", "JVMUP_REPO_MAVEN_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	repo := newAuthRepo(t)
	for _, tc := range []struct {
		name     string
		build    string
		files    map[string]string // more files of the build, or other ones
		userHome map[string]string
		env      map[string]string
		none     bool // Gradle resolves no credentials
		unsent   bool // Gradle holds credentials it does not send
		// fails: Gradle fails every request to the repository; empty: it
		// sends the header with an empty value.
		fails, empty bool
		// why is in the lookup's error when it fails, "Gradle fails every
		// request to this repository" when empty.
		why string
		// refused is in the reason the dependency is unchecked for: Gradle
		// refuses the repository's authentication { } (#147).
		refused string
		// basic: a username and password go with the first request, not
		// after a 401; digest: only as Digest authentication (#147).
		basic, digest bool
	}{
		{
			name: "init.d script",
			// An unnamed repository: its credentials are set by the init script.
			build: `repositories { maven { url = uri('@URL@'); allowInsecureProtocol = true } }`,
			userHome: map[string]string{"init.d/corp.gradle": `
allprojects {
    repositories.withType(MavenArtifactRepository).configureEach { r ->
        if (r.url.toString().startsWith('@URL@')) r.credentials { username = '` + itUser + `'; password = '` + itPass + `' }
    }
}
`},
		},
		{
			name: "environment lookup in the build script",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials { username = System.getenv('JVMUP_IT_CORP_USER'); password = System.getenv('JVMUP_IT_CORP_PASS') } } }`,
			env: map[string]string{"JVMUP_IT_CORP_USER": itUser, "JVMUP_IT_CORP_PASS": itPass},
		},
		{
			// Gradle reads org.gradle.project.* system properties from
			// GRADLE_OPTS; jvmup does not.
			name: "credentials(PasswordCredentials) from GRADLE_OPTS",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(PasswordCredentials) } }`,
			env: map[string]string{"GRADLE_OPTS": "-Dorg.gradle.project.corpUsername=" + itUser + " -Dorg.gradle.project.corpPassword=" + itPass},
		},
		{
			// Gradle fails a build that asked such a provider for missing
			// properties, so the export must not ask it.
			name: "credentials(PasswordCredentials) without properties",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(PasswordCredentials) } }`,
			none: true,
		},
		{
			// Gradle sends a repository's HTTP header credentials only with
			// an HttpHeaderAuthentication (#119).
			name: "header credentials set in the build",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = 'X-It-Token'; value = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { header(HttpHeaderAuthentication) } } }`,
			env: map[string]string{"JVMUP_IT_CORP_PASS": itPass},
		},
		{
			name: "credentials(HttpHeaderCredentials) from Gradle properties",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials); authentication { header(HttpHeaderAuthentication) } } }`,
			env: map[string]string{"GRADLE_OPTS": "-Dorg.gradle.project.corpAuthHeaderName=X-It-Token -Dorg.gradle.project.corpAuthHeaderValue=" + itPass},
		},
		{
			// Gradle sends no header without an HttpHeaderAuthentication,
			// but keeps a proxy's answer as for a repository with
			// credentials it sends.
			name: "header credentials without HttpHeaderAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = 'X-It-Token'; value = System.getenv('JVMUP_IT_CORP_PASS') } } }`,
			env:    map[string]string{"JVMUP_IT_CORP_PASS": itPass},
			unsent: true,
		},
		{
			name: "credentials(HttpHeaderCredentials) from Gradle properties without HttpHeaderAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) } }`,
			env:    map[string]string{"GRADLE_OPTS": "-Dorg.gradle.project.corpAuthHeaderName=X-It-Token -Dorg.gradle.project.corpAuthHeaderValue=" + itPass},
			unsent: true,
		},
		{
			name: "credentials(HttpHeaderCredentials) without properties",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials); authentication { header(HttpHeaderAuthentication) } } }`,
			none: true,
		},
		{
			// Apache HttpClient takes the URL's user information as the
			// host's credentials, which the HttpHeaderAuthentication refuses:
			// Gradle fails each request before sending it (#134).
			name: "user information with HttpHeaderAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'.replace('://', '://u:p@')); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = 'X-It-Token'; value = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { header(HttpHeaderAuthentication) } } }`,
			env:   map[string]string{"JVMUP_IT_CORP_PASS": itPass},
			fails: true,
		},
		{
			// Whatever the credentials: here the Gradle properties are
			// missing (#134).
			name: "user information with HttpHeaderAuthentication, no properties",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'.replace('://', '://u:p@')); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials); authentication { header(HttpHeaderAuthentication) } } }`,
			fails: true,
		},
		{
			// "Name may not be null", with or without an
			// HttpHeaderAuthentication (#134).
			name: "header credentials without a name",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { value = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { header(HttpHeaderAuthentication) } } }`,
			env:   map[string]string{"JVMUP_IT_CORP_PASS": itPass},
			fails: true,
		},
		{
			name: "header credentials without a name or HttpHeaderAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { } } }`,
			fails: true,
		},
		{
			// Held, not sent, as one with a value (#134).
			name: "header credentials without a value or HttpHeaderAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = 'X-It-Token' } } }`,
			unsent: true,
		},
		{
			// Sent with an empty value (#134).
			name: "header credentials without a value",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = 'X-It-Token' }
    authentication { header(HttpHeaderAuthentication) } } }`,
			empty: true,
		},
		{
			// Gradle sends the header line ": value" (#147).
			name: "header credentials with an empty name",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = ''; value = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { header(HttpHeaderAuthentication) } } }`,
			env:   map[string]string{"JVMUP_IT_CORP_PASS": itPass},
			fails: true, why: "whose name is empty",
		},
		{
			name: "credentials(HttpHeaderCredentials) with an empty name property",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials); authentication { header(HttpHeaderAuthentication) } } }`,
			env:   map[string]string{"GRADLE_OPTS": "-Dorg.gradle.project.corpAuthHeaderName= -Dorg.gradle.project.corpAuthHeaderValue=" + itPass},
			fails: true, why: "whose name is empty",
		},
		{
			// Not sent without an HttpHeaderAuthentication (#147).
			name: "header credentials with an empty name, no HttpHeaderAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(HttpHeaderCredentials) { name = ''; value = System.getenv('JVMUP_IT_CORP_PASS') } } }`,
			env:    map[string]string{"JVMUP_IT_CORP_PASS": itPass},
			unsent: true,
		},
		{
			// Gradle fails the resolution before any request (#147).
			name: "HttpHeaderAuthentication without credentials",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    authentication { header(HttpHeaderAuthentication) } } }`,
			refused: "needs credentials and it has none",
		},
		{
			name: "HttpHeaderAuthentication with a username and password",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials { username = System.getenv('JVMUP_IT_CORP_USER'); password = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { header(HttpHeaderAuthentication) } } }`,
			env:     map[string]string{"JVMUP_IT_CORP_USER": itUser, "JVMUP_IT_CORP_PASS": itPass},
			refused: "not of the kind its authentication { } takes",
		},
		{
			// The provider's kind, read without asking it.
			name: "HttpHeaderAuthentication with credentials(PasswordCredentials)",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials(PasswordCredentials); authentication { header(HttpHeaderAuthentication) } } }`,
			env:     map[string]string{"GRADLE_OPTS": "-Dorg.gradle.project.corpUsername=" + itUser + " -Dorg.gradle.project.corpPassword=" + itPass},
			refused: "not of the kind its authentication { } takes",
		},
		{
			name: "HttpHeaderAuthentication without credentials, user information",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'.replace('://', '://u:p@')); allowInsecureProtocol = true
    authentication { header(HttpHeaderAuthentication) } } }`,
			refused: "give it HttpHeaderCredentials and remove the user information from its URL",
		},
		{
			name: "two BasicAuthentications",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials { username = System.getenv('JVMUP_IT_CORP_USER'); password = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { basic(BasicAuthentication); basic2(BasicAuthentication) } } }`,
			env:     map[string]string{"JVMUP_IT_CORP_USER": itUser, "JVMUP_IT_CORP_PASS": itPass},
			refused: "two schemes of the same kind",
		},
		{
			// Sent with the first request (#147).
			name: "BasicAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials { username = System.getenv('JVMUP_IT_CORP_USER'); password = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { basic(BasicAuthentication) } } }`,
			env:   map[string]string{"JVMUP_IT_CORP_USER": itUser, "JVMUP_IT_CORP_PASS": itPass},
			basic: true,
		},
		{
			// Only as Digest authentication (#147).
			name: "DigestAuthentication",
			build: `repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials { username = System.getenv('JVMUP_IT_CORP_USER'); password = System.getenv('JVMUP_IT_CORP_PASS') }
    authentication { digest(DigestAuthentication) } } }`,
			env:    map[string]string{"JVMUP_IT_CORP_USER": itUser, "JVMUP_IT_CORP_PASS": itPass},
			unsent: true, digest: true,
		},
		{
			name: "included build",
			files: map[string]string{
				"build.gradle":        "plugins { id 'java' }\n",
				"settings.gradle":     "rootProject.name = 'creds'\nincludeBuild 'lib'\n",
				"lib/settings.gradle": "rootProject.name = 'lib'\n",
				"lib/build.gradle": `plugins { id 'java' }
repositories { maven { name = 'corp'; url = uri('@URL@'); allowInsecureProtocol = true
    credentials { username = System.getenv('JVMUP_IT_CORP_USER'); password = System.getenv('JVMUP_IT_CORP_PASS') } } }
dependencies { implementation 'com.example.private:lib:1.0' }
`,
			},
			env: map[string]string{"JVMUP_IT_CORP_USER": itUser, "JVMUP_IT_CORP_PASS": itPass},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			userHome := filepath.Join(extracttest.TempDir(t, "jvmup-gradle-home-"), "gradle home")
			extracttest.StopGradle(t, userHome)
			url := repo.URL + "/"
			files := map[string]string{
				filepath.Join(dir, "settings.gradle"): "rootProject.name = 'creds'\n",
				filepath.Join(dir, "build.gradle"): "plugins { id 'java' }\n" + strings.ReplaceAll(tc.build, "@URL@", url) +
					"\ndependencies { implementation 'com.example.private:lib:1.0' }\n",
				// No daemon is left holding the temporary user home.
				filepath.Join(userHome, "gradle.properties"): "org.gradle.daemon=false\n",
			}
			for name, content := range tc.files {
				files[filepath.Join(dir, filepath.FromSlash(name))] = strings.ReplaceAll(content, "@URL@", url)
			}
			for name, content := range tc.userHome {
				files[filepath.Join(userHome, filepath.FromSlash(name))] = strings.ReplaceAll(content, "@URL@", url)
			}
			for name, content := range files {
				if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GRADLE_USER_HOME", userHome)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var log bytes.Buffer
			p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
			if err != nil {
				t.Fatalf("%v\n%s", err, log.String())
			}
			exported, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for what, text := range map[string]string{"model": string(exported), "log": log.String(), "warnings": strings.Join(p.Warnings, "\n"),
				"%v": fmt.Sprintf("%v %+v %#v", p, p, p.Build)} {
				if strings.Contains(text, itPass) {
					t.Errorf("the password is in the %s", what)
				}
			}
			if tc.name == "init.d script" {
				// jvmup export asks for no credentials, and its model is the same.
				skipped, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
				if err != nil {
					t.Fatal(err)
				}
				if again, _ := json.Marshal(skipped); skipped.Build != nil || string(again) != string(exported) {
					t.Errorf("SkipBuildConfig: build %v, model %s, want %s", skipped.Build, again, exported)
				}
			}
			// The test runs the gradle on PATH, which is warned about; a
			// warning about credentials means this Gradle version is not read.
			if len(p.Warnings) != 1 || !strings.HasPrefix(p.Warnings[0], "no Gradle wrapper") {
				t.Fatalf("Gradle %s: unexpected warnings %q", p.ToolVersion, p.Warnings)
			}
			// Gradle's JVM reports its proxy properties: no proxy here (the
			// JDK on macOS sets http.nonProxyHosts from the system settings).
			if p.Build == nil || p.Build.ProxyProperties == nil {
				t.Errorf("proxy properties not reported: %v", p.Build)
			} else if host := p.Build.ProxyProperties["https.proxyHost"]; host != "" {
				t.Errorf("unexpected proxy %s", host)
			}
			if tc.none {
				if len(p.Build.Credentials) != 0 {
					t.Fatalf("unexpected credentials %v", p.Build)
				}
				return
			}
			if tc.refused != "" {
				// A refused authentication { } gives no credentials (#162).
				if len(p.Build.Credentials) != 0 {
					t.Errorf("credentials of a refused repository: %v", p.Build.Credentials)
				}
				for _, d := range p.Modules[0].Dependencies {
					if d.Group == "com.example.private" && !strings.Contains(d.UncheckedReason, tc.refused) {
						t.Errorf("unchecked for %q, want %q", d.UncheckedReason, tc.refused)
					}
				}
				if status, _ := privateLatest(t, p, p.Build); status != "unchecked " {
					t.Errorf("status %q", status)
				}
				return
			}
			if p.Build == nil || len(p.Build.Credentials) != 1 || p.Build.Credentials[0].Unsent != tc.unsent {
				t.Fatalf("Gradle's credentials missing: %v", p.Build)
			}
			if c := p.Build.Credentials[0]; tc.fails != (c.Fails != "") || tc.empty != (len(c.Headers) == 1 && c.Headers["X-It-Token"] == "") {
				t.Fatalf("Gradle's credentials: fails %q, headers %d", c.Fails, len(c.Headers))
			}
			if c := p.Build.Credentials[0]; c.Username != "" && !c.DigestOnly && c.AfterBasic == tc.basic || c.DigestOnly != tc.digest {
				t.Fatalf("Gradle's credentials: after a 401 %v, only as Digest %v", c.AfterBasic, c.DigestOnly)
			}
			if tc.fails || tc.empty {
				status, errs := privateLatest(t, p, p.Build)
				if status == "outdated 1.1" {
					t.Errorf("found with credentials Gradle does not send")
				}
				if tc.fails && !strings.Contains(strings.Join(errs, "\n"), cmp.Or(tc.why, "Gradle fails every request to this repository")) {
					t.Errorf("errors %q", errs)
				}
				return
			}
			if tc.unsent {
				// Those for Digest alone keep theirs for JVMUP_REPO_<ID>_*
				// alone to complete, and are not sent either.
				if c := p.Build.Credentials[0]; !c.Empty() && !c.DigestOnly {
					t.Errorf("unsent credentials carry values: %v", c)
				}
				if status, _ := privateLatest(t, p, p.Build); status == "outdated 1.1" {
					t.Errorf("found with credentials Gradle does not send")
				}
				return
			}
			if status, errs := privateLatest(t, p, p.Build); status != "outdated 1.1" {
				t.Errorf("with Gradle's credentials: %s %q", status, errs)
			}
			// Nothing else in the test environment has them.
			if status, _ := privateLatest(t, p, nil); status == "outdated 1.1" {
				t.Errorf("found without Gradle's credentials")
			}
		})
	}
}

// A refused authentication { } fails only the resolutions of the projects
// whose own repository list has it, Maven or Ivy: another project that
// declares a repository of the same name and URL without it resolves
// through it with its credentials (observed with Gradle 8.5 and 9.9.4
// through a logging server) (#162).
func TestIntegrationRefusedPerProject(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "JVMUP_REPO_IVY_USERNAME", "JVMUP_REPO_IVY_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	repo := newAuthRepo(t)
	url := repo.URL + "/"
	corp := func(authentication string) string {
		return `maven { name = 'corp'; url = uri('` + url + `'); allowInsecureProtocol = true
    credentials { username = '` + itUser + `'; password = '` + itPass + `' }` + authentication + ` }`
	}
	ivy := `ivy { name = 'ivy'; url = uri('` + url + `ivy/'); allowInsecureProtocol = true
    patternLayout { ivy '[organisation]/[module]/[revision]/ivy.xml'; artifact '[organisation]/[module]/[revision]/[artifact].[ext]' }
    authentication { basic(BasicAuthentication) } }`
	project := func(repos ...string) string {
		return "plugins { id 'java' }\nrepositories {\n" + strings.Join(repos, "\n") +
			"\n}\ndependencies { implementation 'com.example.private:lib:1.0' }\n"
	}
	dir := t.TempDir()
	userHome := filepath.Join(extracttest.TempDir(t, "jvmup-gradle-home-"), "gradle home")
	extracttest.StopGradle(t, userHome)
	files := map[string]string{
		"settings.gradle": "rootProject.name = 'refused'\ninclude 'a', 'b', 'ivyfirst', 'ivylast'\n",
		// Refused: password credentials for an HttpHeaderAuthentication.
		"a/build.gradle": project(corp("\n    authentication { header(HttpHeaderAuthentication) }")),
		"b/build.gradle": project(corp("")),
		// Refused: an Ivy repository's BasicAuthentication without
		// credentials, before or after the Maven repository.
		"ivyfirst/build.gradle": project(ivy, corp("")),
		"ivylast/build.gradle":  project(corp(""), ivy),
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(userHome, 0700); err != nil {
		t.Fatal(err)
	}
	// No daemon is left holding the temporary user home.
	if err := os.WriteFile(filepath.Join(userHome, "gradle.properties"), []byte("org.gradle.daemon=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRADLE_USER_HOME", userHome)
	var log bytes.Buffer
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if exported, _ := json.Marshal(p); strings.Contains(string(exported)+log.String(), itPass) || strings.Contains(string(exported), "refusedRepository") {
		t.Errorf("the model or log has the password or the export's extras:\n%s", exported)
	}
	// b's credentials are used, without a warning about two declarations.
	if len(p.Warnings) != 1 || !strings.HasPrefix(p.Warnings[0], "no Gradle wrapper") {
		t.Errorf("Gradle %s: unexpected warnings %q", p.ToolVersion, p.Warnings)
	}
	client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir(), Tool: p.Tool, ProjectDir: p.Root, Build: p.Build})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	got := map[string]string{}
	for _, r := range report.Results {
		if r.Dependency.Group == "com.example.private" {
			got[r.Module] = r.Status + " " + r.Latest + " " + r.Reason
		}
	}
	const kind = "Gradle cannot resolve the dependencies of this project through repository corp: its credentials are not of the kind"
	const none = "Gradle cannot resolve the dependencies of this project through repository ivy: its authentication { } needs credentials and it has none"
	for module, want := range map[string]string{":a": "unchecked  " + kind, ":b": "outdated 1.1 ", ":ivyfirst": "unchecked  " + none, ":ivylast": "unchecked  " + none} {
		if !strings.HasPrefix(got[module], want) {
			t.Errorf("%s: %q, want %q", module, got[module], want)
		}
	}
	if len(report.Errors) != 0 {
		t.Errorf("errors %q", report.Errors)
	}
}

// HTTP header credentials without a name, or with an empty name next to an
// HttpHeaderAuthentication, fail every request of the projects whose own
// list has them: another project that declares a repository of the same
// name and URL with its own credentials resolves through it as Gradle
// resolves it alone (observed with Gradle 8.5 and 9.9.4 through a logging
// server) (#175).
func TestIntegrationRequestFailurePerProject(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	repo := newAuthRepo(t)
	url := repo.URL + "/"
	corp := func(credentials string) string {
		return `maven { name = 'corp'; url = uri('` + url + `'); allowInsecureProtocol = true
    ` + credentials + ` }`
	}
	project := func(repos ...string) string {
		return "plugins { id 'java' }\nrepositories {\n" + strings.Join(repos, "\n") +
			"\n}\ndependencies { implementation 'com.example.private:lib:1.0' }\n"
	}
	dir := t.TempDir()
	userHome := filepath.Join(extracttest.TempDir(t, "jvmup-gradle-home-"), "gradle home")
	extracttest.StopGradle(t, userHome)
	files := map[string]string{
		"settings.gradle": "rootProject.name = 'failing'\ninclude 'a', 'b', 'e'\n",
		"a/build.gradle":  project(corp("credentials(HttpHeaderCredentials) { value = 'x' }\n    authentication { header(HttpHeaderAuthentication) }")),
		"b/build.gradle":  project(corp("credentials { username = '" + itUser + "'; password = '" + itPass + "' }")),
		"e/build.gradle":  project(corp("credentials(HttpHeaderCredentials) { name = ''; value = 'x' }\n    authentication { header(HttpHeaderAuthentication) }")),
	}
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(userHome, 0700); err != nil {
		t.Fatal(err)
	}
	// No daemon is left holding the temporary user home.
	if err := os.WriteFile(filepath.Join(userHome, "gradle.properties"), []byte("org.gradle.daemon=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRADLE_USER_HOME", userHome)
	var log bytes.Buffer
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if exported, _ := json.Marshal(p); strings.Contains(string(exported)+log.String(), itPass) || strings.Contains(string(exported), "failingRepositories") {
		t.Errorf("the model or log has the password or the export's extras:\n%s", exported)
	}
	if len(p.Warnings) != 1 || !strings.HasPrefix(p.Warnings[0], "no Gradle wrapper") {
		t.Errorf("Gradle %s: unexpected warnings %q", p.ToolVersion, p.Warnings)
	}
	client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir(), Tool: p.Tool, ProjectDir: p.Root, Build: p.Build})
	report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
	got := map[string]string{}
	for _, r := range report.Results {
		if r.Dependency.Group == "com.example.private" {
			got[r.Module] = r.Status + " " + r.Latest
		}
	}
	for module, want := range map[string]string{":a": "unchecked ", ":b": "outdated 1.1", ":e": "unchecked "} {
		if got[module] != want {
			t.Errorf("%s: %q, want %q", module, got[module], want)
		}
	}
	errors := strings.Join(report.Errors, "\n")
	for _, want := range []string{failReasons["headerWithoutName"], failReasons["headerWithEmptyName"]} {
		if !strings.Contains(errors, want) {
			t.Errorf("errors %q, want %q", report.Errors, want)
		}
	}
}

// Gradle reports the proxy properties of the JVM the build ran in, here
// from org.gradle.jvmargs, which jvmup 0.10 did not read, without the
// password reaching the model or the log. nonProxyHosts * keeps Gradle's
// own downloads direct.
func TestIntegrationProxyProperties(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	const password = "proxy-secret-77b4"
	dir, userHome := t.TempDir(), extracttest.GradleHome(t)
	for name, content := range map[string]string{
		filepath.Join(dir, "settings.gradle"): "rootProject.name = 'proxy'\n",
		filepath.Join(dir, "gradle.properties"): "org.gradle.jvmargs=-Dhttps.proxyHost=jvmargs.example -Dhttps.proxyPort=3128 " +
			"-Dhttps.proxyPassword=" + password + " -Dhttp.nonProxyHosts=* -DsocksNonProxyHosts=* -Duser.name=socks-user\n" +
			"systemProp.socksProxyHost=socks.example\nsystemProp.socksProxyVersion=4\nsystemProp.org.gradle.internal.repository.max.tentatives=5\n",
		filepath.Join(userHome, "gradle.properties"): "org.gradle.daemon=false\n",
	} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GRADLE_USER_HOME", userHome)
	var log bytes.Buffer
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if p.Build == nil || p.Build.ProxyProperties["https.proxyHost"] != "jvmargs.example" || p.Build.ProxyProperties["https.proxyPort"] != "3128" ||
		p.Build.ProxyProperties["https.proxyPassword"] != password || p.Build.ProxyProperties["socksProxyHost"] != "socks.example" ||
		p.Build.ProxyProperties["socksProxyVersion"] != "4" || p.Build.ProxyProperties["org.gradle.internal.repository.max.tentatives"] != "5" {
		t.Fatalf("proxy properties %v", p.Build)
	}
	// -Duser.name in org.gradle.jvmargs does not change the user the JDK
	// sends a SOCKS proxy (checked through a SOCKS4 proxy), nor the one
	// Gradle reports.
	if u, err := user.Current(); err == nil && runtime.GOOS != "windows" && p.Build.ProxyProperties["user.name"] != u.Username {
		t.Errorf("user.name %q, want %q", p.Build.ProxyProperties["user.name"], u.Username)
	}
	exported, _ := json.Marshal(p)
	if strings.Contains(string(exported)+log.String()+strings.Join(p.Warnings, "\n")+fmt.Sprintf("%v %+v %#v", p, p, p.Build), password) {
		t.Error("the proxy password was printed")
	}
}

// A build that prints a password it resolved for a repository and then
// fails while Gradle configures it, in its settings script or in a
// project's build script: the init script still writes the credentials
// configured by then, so neither the -v log nor the error has the password
// (#52).
func TestIntegrationConfigurationFailureMasked(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	const password = "configure-secret-41c7"
	for _, tc := range []struct{ name, settings, build string }{
		{"settings script",
			"pluginManagement { repositories { maven { name = 'corp'; url = uri('https://corp.example.invalid/m2')\n" +
				"    credentials { username = 'u'; password = System.getenv('JVMUP_IT_CORP_PW') } } } }\n" +
				"rootProject.name = 'failing'\nprintln \"resolved ${System.getenv('JVMUP_IT_CORP_PW')}\"\n" +
				"throw new GradleException(\"settings failed with ${System.getenv('JVMUP_IT_CORP_PW')}\")\n",
			""},
		{"build script", "rootProject.name = 'failing'\n",
			"repositories { maven { name = 'corp'; url = uri('https://corp.example.invalid/m2')\n" +
				"    credentials { username = 'u'; password = System.getenv('JVMUP_IT_CORP_PW') } } }\n" +
				"println \"resolved ${System.getenv('JVMUP_IT_CORP_PW')}\"\n" +
				"throw new GradleException(\"build failed with ${System.getenv('JVMUP_IT_CORP_PW')}\")\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			dir, userHome := t.TempDir(), extracttest.GradleHome(t)
			for name, content := range map[string]string{
				filepath.Join(dir, "settings.gradle"):        tc.settings,
				filepath.Join(dir, "build.gradle"):           tc.build,
				filepath.Join(userHome, "gradle.properties"): "org.gradle.daemon=false\n",
			} {
				if err := os.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GRADLE_USER_HOME", userHome)
			t.Setenv("JVMUP_IT_CORP_PW", password)
			var log bytes.Buffer
			_, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
			if err == nil || strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), "failed with ***") {
				t.Errorf("error %v", err)
			}
			if l := log.String(); strings.Contains(l, password) || !strings.Contains(l, "resolved ***") {
				t.Errorf("log %q", l)
			}
		})
	}
}

// A build that prints the values of the HTTP header and AWS credentials of
// its repositories, set in the build or by credentials(HttpHeaderCredentials)
// and credentials(AwsCredentials) from Gradle properties, and the password
// of an Ivy repository and of a Maven repository with an
// HttpHeaderAuthentication (#119), of one whose authentication { } Gradle
// refuses and of one with a DigestAuthentication alone (#147): none is in
// the -v log, the error or the model,
// whether the build succeeds or fails while Gradle configures it (#61).
func TestIntegrationOtherCredentialsMasked(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	secrets := []string{"fixed-header-61a", "fixed-aws-61b", "fixed-session-61c", "prop-header-61d", "ivy-password-61e", "prop-aws-61f", "prop-session-61g", "pw-with-header-119", "pw-twice-147", "pw-digest-147", "pw-nouser-147"}
	build := `repositories {
  maven { name = 'fixHdr'; url = 'https://repo.example/h'; credentials(HttpHeaderCredentials) { name = 'Authorization'; value = 'Bearer fixed-header-61a' }; authentication { header(HttpHeaderAuthentication) } }
  maven { name = 'fixAws'; url = 's3://bucket.example/m'; credentials(AwsCredentials) { accessKey = 'AKIAEXAMPLE'; secretKey = 'fixed-aws-61b'; sessionToken = 'fixed-session-61c' } }
  maven { name = 'propHdr'; url = 'https://repo.example/p'; credentials(HttpHeaderCredentials); authentication { header(HttpHeaderAuthentication) } }
  ivy { name = 'ivyPw'; url = 'https://repo.example/ivy'; credentials { username = 'ivyuser'; password = 'ivy-password-61e' } }
  maven { name = 'pwHdr'; url = 'https://repo.example/ph'; credentials { username = 'phuser'; password = 'pw-with-header-119' }; authentication { header(HttpHeaderAuthentication) } }
  maven { name = 'propAws'; url = 's3://bucket.example/p'; credentials(AwsCredentials) }
  maven { name = 'twice'; url = 'https://repo.example/t'; credentials { username = 'twuser'; password = 'pw-twice-147' }; authentication { basic(BasicAuthentication); basic2(BasicAuthentication) } }
  maven { name = 'digest'; url = 'https://repo.example/d'; credentials { username = 'dguser'; password = 'pw-digest-147' }; authentication { digest(DigestAuthentication) } }
  maven { name = 'nouser'; url = 'https://repo.example/n'; credentials { password = 'pw-nouser-147' }; authentication { basic(BasicAuthentication); basic2(BasicAuthentication) } }
}
println "printed ` + strings.Join(secrets, " ") + `"
if (System.getenv('JVMUP_IT_FAIL')) throw new GradleException("failed with ` + strings.Join(secrets, " ") + `")
`
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail %v", fail), func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			dir, userHome := t.TempDir(), extracttest.GradleHome(t)
			for name, content := range map[string]string{
				filepath.Join(dir, "settings.gradle"): "rootProject.name = 'other'\n",
				filepath.Join(dir, "build.gradle"):    build,
				filepath.Join(dir, "gradle.properties"): "propHdrAuthHeaderName=X-Token\npropHdrAuthHeaderValue=prop-header-61d\n" +
					"propAwsAccessKey=AKIAEXAMPLE\npropAwsSecretKey=prop-aws-61f\npropAwsSessionToken=prop-session-61g\n",
				filepath.Join(userHome, "gradle.properties"): "org.gradle.daemon=false\n",
			} {
				if err := os.WriteFile(name, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GRADLE_USER_HOME", userHome)
			if fail {
				t.Setenv("JVMUP_IT_FAIL", "1")
			}
			var log bytes.Buffer
			p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
			if fail != (err != nil) {
				t.Fatalf("error %v\n%s", err, log.String())
			}
			text := log.String() + fmt.Sprint(err)
			if p != nil {
				exported, _ := json.Marshal(p)
				text += string(exported)
			}
			for _, s := range secrets {
				if strings.Contains(text, s) {
					t.Errorf("%s is in the output:\n%s", s, text)
				}
			}
			if !strings.Contains(log.String(), "printed *** *** *** *** *** *** *** *** *** *** ***") {
				t.Errorf("log %q", log.String())
			}
		})
	}
}

// An Ivy repository with credentials(PasswordCredentials) from Gradle
// properties: the Basic authentication of its user and password is masked,
// not only the password. A header repository whose name also has
// <name>Username and <name>Password, but no header properties, is not asked
// for password credentials, which failed the build (#76).
func TestIntegrationPropertyCredentialKinds(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	const password = "ivy-prop-76a"
	basic := base64.StdEncoding.EncodeToString([]byte("ivyuser:" + password))
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir, userHome := t.TempDir(), extracttest.GradleHome(t)
	writeFile(t, filepath.Join(dir, "settings.gradle"), "rootProject.name = 'kinds'\n")
	writeFile(t, filepath.Join(dir, "build.gradle"), `repositories {
  ivy { name = 'ivyProp'; url = 'https://repo.example/ivy'; credentials(PasswordCredentials) }
  maven { name = 'hdr'; url = 'https://repo.example/h'; credentials(HttpHeaderCredentials); authentication { header(HttpHeaderAuthentication) } }
}
println "printed `+password+` `+basic+`"
`)
	writeFile(t, filepath.Join(dir, "gradle.properties"), "ivyPropUsername=ivyuser\nivyPropPassword="+password+"\nhdrUsername=hdruser\nhdrPassword=hdr-pass-76b\n")
	writeFile(t, filepath.Join(userHome, "gradle.properties"), "org.gradle.daemon=false\n")
	t.Setenv("GRADLE_USER_HOME", userHome)
	var log bytes.Buffer
	p, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Log: &log})
	if err != nil {
		t.Fatalf("error %v\n%s", err, log.String())
	}
	// Gradle ends its lines with CRLF on Windows.
	if !strings.Contains(strings.ReplaceAll(log.String(), "\r\n", "\n"), "printed *** ***\n") {
		t.Errorf("log %q", log.String())
	}
	if p.Build != nil {
		for _, c := range p.Build.Credentials {
			if c.Password == "hdr-pass-76b" {
				t.Errorf("the header repository's password properties were read as its credentials: %+v", c)
			}
		}
	}
}

// An included build failed before it reported: in its settings script,
// which Gradle runs with the main build's settings, so that the export
// fails; or, after the main build reported, in its build script, which only
// jvmup's :help configures, so that the export is kept with a warning. It
// printed, and threw with, a value of its own gradle.properties and one it
// reads by a bare Groovy name: those are masked in the log and the error,
// which say that the included build had not reported, but not a version it
// reads by a bare name (#101).
func TestIntegrationIncludedBuildFailureMasked(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	const secret, bare = "Lib-Valu3-101", "Bare-Valu3-101"
	const failing = "println \"lib read ${libOther} with ${kotlin_version}\"\n" +
		"throw new GradleException(\"lib failed with \" + providers.gradleProperty('libPw').get())\n"
	const note = "jvmup: Gradle failed before included build lib reported the repository credentials it resolved"
	for _, tc := range []struct {
		name, settings, build string
		exported              bool
	}{
		{"settings script", "rootProject.name = 'lib'\n" + failing, "group = 'com.example'\n", false},
		{"build script", "rootProject.name = 'lib'\n", "group = 'com.example'\n" + failing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			base, userHome := t.TempDir(), extracttest.GradleHome(t)
			writeFile(t, filepath.Join(base, "app", "settings.gradle"), "rootProject.name = 'app'\n"+
				"includeBuild('../lib') { dependencySubstitution { substitute module('com.example:lib') using project(':') } }\n")
			writeFile(t, filepath.Join(base, "app", "build.gradle"), "plugins { id 'java' }\ndependencies { implementation 'com.example:lib:1.0' }\n")
			writeFile(t, filepath.Join(base, "lib", "settings.gradle"), tc.settings)
			writeFile(t, filepath.Join(base, "lib", "gradle.properties"), "libPw="+secret+"\nlibOther="+bare+"\nkotlin_version=2.0.21\n")
			writeFile(t, filepath.Join(base, "lib", "build.gradle"), tc.build)
			writeFile(t, filepath.Join(userHome, "gradle.properties"), "org.gradle.daemon=false\n")
			t.Setenv("GRADLE_USER_HOME", userHome)
			var log bytes.Buffer
			p, err := (Extractor{}).Extract(t.Context(), filepath.Join(base, "app"), extract.Options{Log: &log})
			if tc.exported {
				if err != nil {
					t.Fatalf("error %v\n%s", err, log.String())
				}
				if !strings.Contains(strings.Join(p.Warnings, "\n"), "while configuring included builds lib") {
					t.Errorf("warnings %q", p.Warnings)
				}
			} else if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "lib failed with ***") || !strings.Contains(err.Error(), note) {
				t.Errorf("error %v", err)
			}
			l := log.String()
			if strings.Contains(l, secret) || strings.Contains(l, bare) || !strings.Contains(l, "lib failed with ***") ||
				!strings.Contains(l, "lib read *** with 2.0.21") || !strings.Contains(l, note) {
				t.Errorf("log %q", l)
			}
		})
	}
}

// The main build fails in its own build script after Gradle ran the
// settings of an included build that only a dependency substitution
// would configure: that build did not fail, and the note does not name it
// (Gradle 9.9.4: its buildFinished runs without a failure) (#117).
func TestIntegrationMainBuildFailureDoesNotNameIncludedBuild(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run Gradle")
	}
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	base, userHome := t.TempDir(), extracttest.GradleHome(t)
	writeFile(t, filepath.Join(base, "app", "settings.gradle"), "rootProject.name = 'app'\n"+
		"includeBuild('../lib') { dependencySubstitution { substitute module('com.example:lib') using project(':') } }\n")
	writeFile(t, filepath.Join(base, "app", "build.gradle"), "throw new GradleException('app failed')\n")
	writeFile(t, filepath.Join(base, "lib", "settings.gradle"), "rootProject.name = 'lib'\n")
	writeFile(t, filepath.Join(base, "lib", "build.gradle"), "group = 'com.example'\n")
	writeFile(t, filepath.Join(userHome, "gradle.properties"), "org.gradle.daemon=false\n")
	t.Setenv("GRADLE_USER_HOME", userHome)
	var log bytes.Buffer
	_, err := (Extractor{}).Extract(t.Context(), filepath.Join(base, "app"), extract.Options{Log: &log})
	if err == nil || !strings.Contains(err.Error(), "app failed") {
		t.Fatalf("error %v", err)
	}
	if l := log.String(); strings.Contains(l, "included build lib") || !strings.Contains(l, "jvmup: Gradle failed before it reported") {
		t.Errorf("log %q", l)
	}
}
