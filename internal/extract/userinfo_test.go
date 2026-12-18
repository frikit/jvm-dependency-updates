package extract

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The user information of repository URLs moves to the build's
// credentials, as written, for that repository (ID and URL) alone; the
// model keeps no trace of it (#33).
func TestMoveUserinfo(t *testing.T) {
	p := &model.Project{
		Tool: "gradle",
		Modules: []model.Module{{
			Name: "app",
			Repositories: []model.Repository{
				{ID: "maven", URL: "https://user:s3cret@repo.example.com/maven"},
				{ID: "esc", URL: " https://u%40x:p%2Fs3cret@repo.example.com:8443/m2/ "},
				{ID: "token", URL: "https://t0ken-s3cret@repo.example.com/t"},
				{ID: "at", URL: "https://repo.example.com/path@v2"},
				{ID: "plain", URL: "https://repo.example.com/plain"},
				{ID: "empty", URL: "https://@repo.example.com/empty"},
				{ID: "s3", URL: "s3://key:s3cret@bucket/m2"},
			},
			PluginRepositories: []model.Repository{{ID: "plugins", URL: "http://p:s3cret@plugins.example.com/m2"}},
			Dependencies:       []model.Dependency{{Group: "g", Artifact: "a", Version: "1", UncheckedReason: "from https://u:s3cret@host.example/x"}},
			CrossBuilds:        []model.CrossBuild{{ScalaVersion: "3.3.0", Dependencies: []model.Dependency{{UncheckedReason: "see https://u:s3cret@host.example/y"}}}},
		}, {
			Name: "lib",
			// The same repository, declared without its userinfo: another
			// lookup, which gets no credential (#46).
			Repositories: []model.Repository{{ID: "maven", URL: "https://repo.example.com/maven/"}},
		}},
		Warnings: []string{"cannot read https://u:s3cret@w.example/x"},
		Errors:   []string{"failed at https://u:s3cret@e.example/x"},
	}
	MoveUserinfo(p)
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "s3cret") || strings.Contains(string(data), "%40x") {
		t.Errorf("the model holds user information: %s", data)
	}
	var urls []string
	for _, r := range append(p.Modules[0].Repositories, p.Modules[0].PluginRepositories...) {
		urls = append(urls, r.URL)
	}
	want := []string{
		"https://repo.example.com/maven",
		"https://repo.example.com:8443/m2/",
		"https://repo.example.com/t",
		"https://repo.example.com/path@v2",
		"https://repo.example.com/plain",
		"https://repo.example.com/empty",
		"s3://bucket/m2",
		"http://plugins.example.com/m2",
	}
	if !slices.Equal(urls, want) {
		t.Errorf("URLs\n%q, want\n%q", urls, want)
	}
	wantCreds := []model.Credential{
		{RepositoryID: "maven", Username: "user", Password: "s3cret", FromURL: "https://repo.example.com/maven", Source: "the repository URL"},
		{RepositoryID: "esc", Username: "u%40x", Password: "p%2Fs3cret", FromURL: "https://repo.example.com:8443/m2", Source: "the repository URL"},
		{RepositoryID: "token", Username: "t0ken-s3cret", FromURL: "https://repo.example.com/t", Source: "the repository URL"},
		{RepositoryID: "s3", Username: "key", Password: "s3cret", FromURL: "s3://bucket/m2", Source: "the repository URL"},
		{RepositoryID: "plugins", Username: "p", Password: "s3cret", FromURL: "http://plugins.example.com/m2", Source: "the repository URL"},
	}
	if p.Build == nil || !slices.EqualFunc(p.Build.Credentials, wantCreds, model.Credential.Equal) {
		t.Errorf("credentials %#v", p.Build)
		if p.Build != nil {
			for _, c := range p.Build.Credentials {
				t.Logf("%s %q %q %s", c.RepositoryID, c.Username, c.Password, c.FromURL)
			}
		}
	}
	if len(p.Warnings) != 1 || len(p.Errors) != 1 || p.Modules[1].RepositoriesIncomplete != "" || p.Modules[0].RepositoriesIncomplete != "" {
		t.Errorf("warnings %q errors %q", p.Warnings, p.Errors)
	}
}

// A URL whose host a password may have given is left out with a warning
// that does not quote the password, and the module's dependencies that no
// other repository has are unchecked rather than missing.
func TestMoveUserinfoRefused(t *testing.T) {
	p := &model.Project{Modules: []model.Module{
		{Name: "a", Repositories: []model.Repository{{ID: "bad", URL: "https://user:12/s3cret@repo.example.com/m2"}, {ID: "ok", URL: "https://ok.example.com/"}}},
		{Name: "b", Repositories: []model.Repository{{ID: "bad", URL: "https://user:12/s3cret@repo.example.com/m2"}}, RepositoriesIncomplete: "kept"},
	}}
	MoveUserinfo(p)
	if got := p.Modules[0].Repositories; len(got) != 1 || got[0].ID != "ok" || len(p.Modules[1].Repositories) != 0 {
		t.Errorf("repositories %v %v", got, p.Modules[1].Repositories)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "https://repo.example.com/m2 is not searched") {
		t.Errorf("warnings %q", p.Warnings)
	}
	if got := p.Modules[0].RepositoriesIncomplete; got != "jvmup did not search repository https://repo.example.com/m2: a password in its URL may have changed its host" {
		t.Errorf("incomplete %q", got)
	}
	if p.Modules[1].RepositoriesIncomplete != "kept" || p.Build != nil {
		t.Errorf("module b %q, build %v", p.Modules[1].RepositoriesIncomplete, p.Build)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "s3cret") {
		t.Errorf("the model holds the password: %s", data)
	}
}

// A refused plugin repository makes the module's plugin repositories
// incomplete, not its library repositories; when it was the only one, the
// field still says that plugin repositories were declared (#46).
func TestMoveUserinfoRefusedPluginRepository(t *testing.T) {
	bad := model.Repository{ID: "bad", URL: "https://user:12/s3cret@plugins.example.com/m2"}
	p := &model.Project{Modules: []model.Module{
		{Name: "only", Repositories: repos("lib"), PluginRepositories: []model.Repository{bad}},
		{Name: "one of two", Repositories: repos("lib"), PluginRepositories: []model.Repository{bad, {ID: "ok", URL: "https://ok.example.com/"}}},
		{Name: "two", Repositories: repos("lib"), PluginRepositories: []model.Repository{bad, {ID: "bad2", URL: "https://u:Zq9?x@other.example.com/m2"}}},
		{Name: "kept", Repositories: repos("lib"), PluginRepositories: []model.Repository{bad}, PluginRepositoriesIncomplete: "https://u:s3cret@x.example/ kept"},
	}}
	MoveUserinfo(p)
	for i, want := range []string{
		"jvmup did not search plugin repository https://plugins.example.com/m2: a password in its URL may have changed its host",
		"jvmup did not search plugin repository https://plugins.example.com/m2: a password in its URL may have changed its host",
		"jvmup did not search plugin repositories https://plugins.example.com/m2, https://other.example.com/m2: a password in their URLs may have changed their hosts",
		"https://x.example/ kept",
	} {
		m := p.Modules[i]
		if m.PluginRepositoriesIncomplete != want || m.RepositoriesIncomplete != "" || len(m.Repositories) != 1 {
			t.Errorf("%s: plugin repositories incomplete %q, repositories incomplete %q", m.Name, m.PluginRepositoriesIncomplete, m.RepositoriesIncomplete)
		}
	}
	if len(p.Modules[0].PluginRepositories) != 0 || len(p.Modules[1].PluginRepositories) != 1 {
		t.Errorf("plugin repositories %v %v", p.Modules[0].PluginRepositories, p.Modules[1].PluginRepositories)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "s3cret") || strings.Contains(string(data), "Zq9") {
		t.Errorf("the model holds the password: %s", data)
	}
}

func repos(ids ...string) []model.Repository {
	var rs []model.Repository
	for _, id := range ids {
		rs = append(rs, model.Repository{ID: id, URL: "https://" + id + ".example.com/m2"})
	}
	return rs
}

// Two repositories with the same ID and URL but different user information
// are one repository once it is gone: neither gets it, and a warning says
// why. Repository IDs lose user information too.
func TestMoveUserinfoConflict(t *testing.T) {
	p := &model.Project{Modules: []model.Module{
		{Name: "a", Repositories: []model.Repository{{ID: "maven", URL: "https://a:s3cret1@repo.example.com/m2"}}},
		{Name: "b", Repositories: []model.Repository{{ID: "maven", URL: "https://b:s3cret2@repo.example.com/m2"}}},
		{Name: "c", Repositories: []model.Repository{{ID: "https://c:s3cret3@repo.example.com/x", URL: "https://repo.example.com/x"}}},
	}}
	MoveUserinfo(p)
	if p.Build != nil {
		t.Errorf("credentials %v", p.Build.Credentials)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "repository maven (https://repo.example.com/m2) is declared with different user information") {
		t.Errorf("warnings %q", p.Warnings)
	}
	if got := p.Modules[2].Repositories[0].ID; got != "https://repo.example.com/x" {
		t.Errorf("ID %q", got)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "s3cret") {
		t.Errorf("the model holds a password: %s", data)
	}
}

// Credential parameters of a URL's query leave the model too: the query as
// written goes to the build's credentials, for that repository alone, with
// the user information of the same URL (#46).
func TestMoveUserinfoQueryCredentials(t *testing.T) {
	p := &model.Project{Modules: []model.Module{{
		Name: "app",
		Repositories: []model.Repository{
			{ID: "corp", URL: "https://repo.example.com/m2?access_token=s3cret&x=1"},
			{ID: "both", URL: " https://u:p4ss@repo.example.com/b?X=2&Private_Token=s3cret#f "},
			{ID: "plain", URL: "https://repo.example.com/p?x=1&monkey=2"},
			{ID: "https://repo.example.com/id?sig=s3cret", URL: "https://repo.example.com/id"},
		},
		PluginRepositories: []model.Repository{{ID: "plugins", URL: "https://plugins.example.com/m2?token=s3cret"}},
	}}}
	MoveUserinfo(p)
	m := p.Modules[0]
	if got := []string{m.Repositories[0].URL, m.Repositories[1].URL, m.Repositories[2].URL, m.Repositories[3].ID, m.PluginRepositories[0].URL}; !slices.Equal(got, []string{
		"https://repo.example.com/m2?x=1", "https://repo.example.com/b?X=2#f", "https://repo.example.com/p?x=1&monkey=2",
		"https://repo.example.com/id?sig=***", "https://plugins.example.com/m2"}) {
		t.Errorf("URLs %q", got)
	}
	want := []model.Credential{
		{RepositoryID: "corp", FromURL: "https://repo.example.com/m2?x=1", Query: "access_token=s3cret&x=1", Source: "the repository URL"},
		{RepositoryID: "both", Username: "u", Password: "p4ss", FromURL: "https://repo.example.com/b?X=2#f", Query: "X=2&Private_Token=s3cret", Source: "the repository URL"},
		{RepositoryID: "plugins", FromURL: "https://plugins.example.com/m2", Query: "token=s3cret", Source: "the repository URL"},
	}
	if p.Build == nil || !slices.EqualFunc(p.Build.Credentials, want, model.Credential.Equal) {
		t.Errorf("credentials %#v", p.Build)
	}
	if data, _ := json.Marshal(p); strings.Contains(string(data), "s3cret") {
		t.Errorf("the model holds a token: %s", data)
	}
}

// Every URL MoveUserinfo writes is free of user information, whatever the
// input.
func FuzzMoveUserinfo(f *testing.F) {
	for _, s := range []string{"https://u:p@h/m2", "https://h/p@v", "https://u:1/p@h", "file://u@/x", "//u@h", "https://u:p@ss@h/x?q=a@b#f@g", "s3://k:s@b/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		p := &model.Project{Modules: []model.Module{{Name: "m", Repositories: []model.Repository{{ID: "r", URL: raw}}}}}
		MoveUserinfo(p)
		for _, r := range p.Modules[0].Repositories {
			if u, err := url.Parse(strings.TrimSpace(r.URL)); err == nil && u.User != nil {
				t.Errorf("%q gave %q", raw, r.URL)
			}
		}
	})
}

// A plugin repository and a library repository with the same ID and URL,
// only one with a token: each declaration keeps whether it had
// credentials, so they are two lookups and the token goes to its own
// alone (#46).
func TestMoveUserinfoCredentialFreeTwin(t *testing.T) {
	for _, tc := range []struct{ name, with string }{
		{"query", "https://repo.example.com/m2?token=s3cret"},
		{"userinfo", "https://u:s3cret@repo.example.com/m2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &model.Project{Modules: []model.Module{{Name: "app",
				Repositories:       []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2"}},
				PluginRepositories: []model.Repository{{ID: "corp", URL: tc.with}},
			}}}
			MoveUserinfo(p)
			if p.Build == nil || len(p.Build.Credentials) != 1 {
				t.Fatalf("credentials %v", p.Build)
			}
			m := p.Modules[0]
			if lib, plugin := m.Repositories[0], m.PluginRepositories[0]; lib.URL != plugin.URL || lib == plugin {
				t.Errorf("declarations %+v and %+v are one lookup", lib, plugin)
			}
		})
	}
}

// The model keeps which credential parameters a URL's query had, names
// only; a saved model read back without them leaves a dependency its
// repository lacks unchecked, not missing (#46).
func TestMoveUserinfoQueryCredentialMarker(t *testing.T) {
	p := &model.Project{Modules: []model.Module{{Name: "app",
		Repositories:       []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2?access_token=s3cret&x=1"}},
		PluginRepositories: []model.Repository{{ID: "plugins", URL: "https://plugins.example.com/m2?Token=s3cret"}},
	}}}
	MoveUserinfo(p)
	m := p.Modules[0]
	if got := []string{m.Repositories[0].QueryCredentials, m.PluginRepositories[0].QueryCredentials}; !slices.Equal(got, []string{"access_token", "Token"}) {
		t.Errorf("markers %q", got)
	}
	if m.RepositoriesIncomplete != "" || m.PluginRepositoriesIncomplete != "" {
		t.Errorf("the export itself has the token: %q, %q", m.RepositoriesIncomplete, m.PluginRepositoriesIncomplete)
	}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "s3cret") {
		t.Fatalf("%v: %s", err, data)
	}
	var saved model.Project
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	MoveUserinfo(&saved)
	m = saved.Modules[0]
	if !strings.Contains(m.RepositoriesIncomplete, "repository corp") || !strings.Contains(m.RepositoriesIncomplete, "access_token") ||
		!strings.Contains(m.PluginRepositoriesIncomplete, "repository plugins") {
		t.Errorf("reasons %q, %q", m.RepositoriesIncomplete, m.PluginRepositoriesIncomplete)
	}
	if !m.RepositoriesIncompleteLibrariesOnly {
		t.Error("the library reason is not marked as the library list's alone")
	}
	// With other credentials for a repository, such as JVMUP_REPO_<ID>_*,
	// the lookup may succeed: it gives no reason, the other one does (#52).
	var again model.Project
	if err := json.Unmarshal(data, &again); err != nil {
		t.Fatal(err)
	}
	var asked []string
	MoveUserinfo(&again)
	QueryReasons(&again, func(r model.Repository) bool {
		asked = append(asked, r.ID)
		return r.ID == "corp"
	})
	m = again.Modules[0]
	if m.RepositoriesIncomplete != "" || !strings.Contains(m.PluginRepositoriesIncomplete, "repository plugins") || !slices.Contains(asked, "corp") || !slices.Contains(asked, "plugins") {
		t.Errorf("with credentials for corp: reasons %q, %q; asked %q", m.RepositoriesIncomplete, m.PluginRepositoriesIncomplete, asked)
	}
	// A model saved with the reason (an export that could not keep the
	// token) loses it too; another reason stays (#52).
	withReasons := model.Project{Modules: []model.Module{
		{Name: "a", Repositories: []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2?x=1", QueryCredentials: "access_token"}},
			PluginRepositories: []model.Repository{{ID: "plugins", URL: "https://plugins.example.com/m2", QueryCredentials: "Token"}}},
		{Name: "b", Repositories: []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2?x=1", QueryCredentials: "access_token"}},
			RepositoriesIncomplete: "the build could not list them all"},
	}}
	withReasons.Modules[0].RepositoriesIncomplete, withReasons.Modules[0].RepositoriesIncompleteLibrariesOnly = queryReason(withReasons.Modules[0].Repositories[0]), true
	withReasons.Modules[0].PluginRepositoriesIncomplete = queryReason(withReasons.Modules[0].PluginRepositories[0])
	MoveUserinfo(&withReasons)
	QueryReasons(&withReasons, func(model.Repository) bool { return true })
	if a, b := withReasons.Modules[0], withReasons.Modules[1]; a.RepositoriesIncomplete != "" || a.RepositoriesIncompleteLibrariesOnly || a.PluginRepositoriesIncomplete != "" ||
		b.RepositoriesIncomplete != "the build could not list them all" {
		t.Errorf("saved reasons: %+v, %+v", a, b)
	}
}

// A query parameter whose value is a URL with credentials of its own
// leaves the model with them, as a credential parameter does, and goes
// back on the wire (#46).
func TestMoveUserinfoNestedURLInQuery(t *testing.T) {
	for _, raw := range []string{
		"https://repo.example.com/m2?next=https://cdn.example.com/m2?token=S3CR3T1",
		"https://repo.example.com/m2?x=1&next=https%3A%2F%2Fcdn.example.com%2Fm2%3Ftoken%3DS3CR3T1",
		"https://repo.example.com/m2?next=https%3A%2F%2Fu%3AS3CR3T1%40cdn.example.com%2Fm2",
	} {
		p := &model.Project{Modules: []model.Module{{Name: "app", Repositories: []model.Repository{{ID: "corp", URL: raw}}}}}
		MoveUserinfo(p)
		r := p.Modules[0].Repositories[0]
		data, err := json.Marshal(p)
		if err != nil || strings.Contains(string(data), "S3CR3T1") || strings.Contains(string(data), "cdn.example") {
			t.Errorf("%s: %v: %s", raw, err, data)
		}
		if !strings.Contains(r.QueryCredentials, "next") || p.Build == nil || len(p.Build.Credentials) != 1 || !strings.Contains(p.Build.Credentials[0].Query, "S3CR3T1") {
			t.Errorf("%s: repository %+v, build %+v", raw, r, p.Build)
		}
	}
	// Raw user information in the nested URL: the repository is left out,
	// as for any URL whose @ may have moved its host, and no output has
	// the password. (The values above, known now, would mask it whole.)
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	p := &model.Project{Modules: []model.Module{{Name: "app", Repositories: []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2?next=https://u:S3CR3T1@cdn.example.com/m2"}}}}}
	MoveUserinfo(p)
	if data, _ := json.Marshal(p); strings.Contains(string(data), "S3CR3T1") || len(p.Modules[0].Repositories) != 0 {
		t.Errorf("raw nested user information: %s", data)
	}
	// The warning and the reason name the repository as declared, not the
	// URL in its query (#52).
	if got := p.Modules[0].RepositoriesIncomplete; got != "jvmup did not search repository https://repo.example.com/m2?next=https://cdn.example.com/m2: a URL in its path or query has user information" {
		t.Errorf("reason %q", got)
	}
	if len(p.Warnings) != 1 || !strings.HasPrefix(p.Warnings[0], "repository https://repo.example.com/m2?next=https://cdn.example.com/m2 is not searched") {
		t.Errorf("warnings %q", p.Warnings)
	}
	p = &model.Project{Modules: []model.Module{{Name: "app", PluginRepositories: []model.Repository{
		{ID: "a", URL: "https://a.example.com/m2?next=https://u:S3CR3T1@cdn.example.com/m2"},
		{ID: "b", URL: "https://b.example.com/m2?next=https://u:S3CR3T1@cdn.example.com/m2"}}}}}
	MoveUserinfo(p)
	if got := p.Modules[0].PluginRepositoriesIncomplete; got != "jvmup did not search plugin repositories https://a.example.com/m2?next=https://cdn.example.com/m2, "+
		"https://b.example.com/m2?next=https://cdn.example.com/m2: URLs in their paths or queries have user information" {
		t.Errorf("plugin reason %q", got)
	}
	// Refused for different reasons: each URL with its own.
	p = &model.Project{Modules: []model.Module{{Name: "app", PluginRepositories: []model.Repository{
		{ID: "a", URL: "https://a.example.com/m2?next=https://u:S3CR3T1@cdn.example.com/m2"},
		{ID: "b", URL: "https://u:12/S3CR3T1@b.example.com/m2"}}}}}
	MoveUserinfo(p)
	if got := p.Modules[0].PluginRepositoriesIncomplete; got != "jvmup did not search plugin repositories https://a.example.com/m2?next=https://cdn.example.com/m2 "+
		"(a URL in its path or query has user information), https://b.example.com/m2 (a password in its URL may have changed its host)" {
		t.Errorf("mixed plugin reason %q", got)
	}
	p = &model.Project{Modules: []model.Module{{Name: "app", Repositories: []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2?next=https://cdn.example.com/m2?x=1"}}}}}
	MoveUserinfo(p)
	if r := p.Modules[0].Repositories[0]; r.QueryCredentials != "" || !strings.Contains(r.URL, "cdn.example.com") {
		t.Errorf("a nested URL without credentials: %+v", r)
	}
}

// A build credential bound to a repository's URL (an exporter's, written
// with the URL as the build declares it) follows the model's URL, which
// loses its user information and credential parameters (#134).
func TestMoveUserinfoRepositoryURL(t *testing.T) {
	p := &model.Project{
		Modules: []model.Module{{Repositories: []model.Repository{
			{ID: "maven", URL: "https://u:p@repo.example.com/m2/"},
			{ID: "maven", URL: "https://repo.example.com/m3?access_token=s3cret&x=1"},
		}}},
		Build: &model.BuildConfig{Credentials: []model.Credential{
			{RepositoryID: "maven", RepositoryURL: "https://u:p@repo.example.com/m2", Headers: map[string]string{"X-Token": "t0ken-value"}},
			{RepositoryID: "maven", RepositoryURL: "https://repo.example.com/m3?access_token=s3cret&x=1", Username: "a", Password: "b"},
		}},
	}
	MoveUserinfo(p)
	var got []string
	for _, c := range p.Build.Credentials {
		if c.RepositoryURL != "" {
			got = append(got, c.RepositoryURL)
			if !c.RepositoryURLCredentials {
				t.Errorf("%s: RepositoryURLCredentials not set", c.RepositoryURL)
			}
		}
	}
	want := []string{"https://repo.example.com/m2", "https://repo.example.com/m3?x=1"}
	if !slices.Equal(got, want) {
		t.Errorf("RepositoryURL %q, want %q", got, want)
	}
	for _, r := range p.Modules[0].Repositories {
		if !slices.Contains(want, strings.TrimRight(r.URL, "/")) {
			t.Errorf("model URL %q matches no RepositoryURL", r.URL)
		}
	}
}
