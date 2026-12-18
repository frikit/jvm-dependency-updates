package metadata

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// A repository URL with a query: each tool puts it where it was observed
// to (a logging server, with access_token=SECRETTOK&x=1), and a credential
// parameter that extract.MoveUserinfo took out of the model's URL goes
// back, to that repository alone (#46).
func TestRepositoryURLQueryOnTheWire(t *testing.T) {
	const query = "access_token=SECRETTOK&x=1"
	wagon := map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n"}
	before := "/m2?" + query + "/g/a/maven-metadata.xml"
	dropped := "/m2/g/a/maven-metadata.xml"
	for _, tc := range []struct {
		name, tool, version string
		project             map[string]string
		want                string
	}{
		{"Gradle 9.9.4", "gradle", "9.9.4", nil, dropped},
		{"Maven 3.9.11", "maven", "3.9.11", nil, dropped},
		{"Maven 3.9.11 with Wagon", "maven", "3.9.11", wagon, before},
		{"Maven 3.8.8", "maven", "3.8.8", nil, before},
		{"Maven 3.10.3", "maven", "3.10.3", nil, before},
		// Its native transport refuses the URL, and Wagon reads it (#153).
		{"Maven 4.0.0-rc-7", "maven", "4.0.0-rc-7", nil, before},
		{"sbt 1.9.9", "sbt", "1.9.9", nil, before},
		{"Mill 1.4.1", "mill", "1.4.1", nil, before},
		{"a tool not measured", "bld", "", nil, dropped + "?" + query},
	} {
		for _, moved := range []bool{false, true} {
			name := tc.name
			if moved {
				name += ", moved"
			}
			t.Run(name, func(t *testing.T) {
				var mu sync.Mutex
				var seen []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					seen = append(seen, r.URL.RequestURI())
					mu.Unlock()
					http.NotFound(w, r)
				}))
				t.Cleanup(srv.Close)
				dir := t.TempDir()
				writeFiles(t, dir, tc.project)
				p := model.Project{Tool: tc.tool, ToolVersion: tc.version, Modules: []model.Module{{Name: "app", Repositories: []model.Repository{
					{ID: "corp", URL: srv.URL + "/m2?" + query}}}}}
				if moved {
					extract.MoveUserinfo(&p)
					if got, want := p.Modules[0].Repositories[0].URL, srv.URL+"/m2?x=1"; got != want {
						t.Fatalf("URL %q, want %q", got, want)
					}
				}
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: dir, Tool: tc.tool, ToolVersion: tc.version, Build: p.Build})
				c.Versions(t.Context(), p.Modules[0].Repositories[0], "g", "a")
				// Another repository on the same URL gets no credential.
				c.Versions(t.Context(), model.Repository{ID: "other", URL: p.Modules[0].Repositories[0].URL}, "g", "b")
				mu.Lock()
				defer mu.Unlock()
				if len(seen) == 0 || seen[0] != tc.want {
					t.Errorf("requests %q, want first %q", seen, tc.want)
				}
				if i := slices.IndexFunc(seen, func(s string) bool { return strings.Contains(s, "/b/") || strings.HasSuffix(s, "/b") }); i < 0 {
					t.Errorf("requests %q, none for the other repository", seen)
				} else if moved && slices.ContainsFunc(seen[i:], func(s string) bool { return strings.Contains(s, "SECRETTOK") }) {
					t.Errorf("requests %q: the other repository got the token", seen)
				}
			})
		}
	}
}

// A repository that redirects to another origin: net/http puts the URL it
// came from, query and all, in the Referer of the next request, and the
// token with it. No request carries a Referer: not after one hop, nor after
// two, nor for a query before the path (#46).
func TestRedirectSendsNoReferer(t *testing.T) {
	for _, tc := range []struct{ name, tool, version string }{
		{"query after the path", "bld", ""},
		{"query before the path", "maven", "3.10.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var referers []string
			note := func(r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if v := r.Header.Get("Referer"); v != "" {
					referers = append(referers, v)
				}
			}
			final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				note(r)
				http.NotFound(w, r)
			}))
			t.Cleanup(final.Close)
			hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				note(r)
				http.Redirect(w, r, final.URL+"/next?page=2", http.StatusFound)
			}))
			t.Cleanup(hop.Close)
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				note(r)
				http.Redirect(w, r, hop.URL+"/hop?access_token=SECRETTOK", http.StatusFound)
			}))
			t.Cleanup(first.Close)
			p := model.Project{Tool: tc.tool, ToolVersion: tc.version, Modules: []model.Module{{Name: "app", Repositories: []model.Repository{
				{ID: "corp", URL: first.URL + "/m2?access_token=SECRETTOK"}}}}}
			extract.MoveUserinfo(&p)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Build: p.Build})
			c.Versions(t.Context(), p.Modules[0].Repositories[0], "g", "a")
			mu.Lock()
			defer mu.Unlock()
			if len(referers) > 0 {
				t.Errorf("Referer sent: %q", referers)
			}
		})
	}
}

// Two declarations of one repository, one with a credential parameter in
// its URL and one without, do not share a lookup: in either order each gets
// what the server answers it, metadata and POM alike (#46).
func TestQueryCredentialDeclarationsDoNotShareLookups(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RequestURI(), "SECRETTOK") {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.RequestURI(), ".pom") {
			w.Write([]byte(`<project><modelVersion>4.0.0</modelVersion><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></project>`))
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	t.Cleanup(srv.Close)
	p := model.Project{Tool: "sbt", ToolVersion: "1.9.9", Modules: []model.Module{
		{Name: "with", Repositories: []model.Repository{{ID: "corp", URL: srv.URL + "/m2?token=SECRETTOK"}}},
		{Name: "without", Repositories: []model.Repository{{ID: "corp", URL: srv.URL + "/m2"}}}}}
	extract.MoveUserinfo(&p)
	with, without := p.Modules[0].Repositories[0], p.Modules[1].Repositories[0]
	if with.URL != without.URL || with.ID != without.ID {
		t.Fatalf("declarations %+v and %+v", with, without)
	}
	for _, order := range [][]model.Repository{{with, without}, {without, with}} {
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.9.9", Build: p.Build})
		for _, r := range order {
			versions, err := c.Versions(t.Context(), r, "g", "a")
			pom, pomErr := c.pom(t.Context(), r, "g", "a", "1.0")
			if r.QueryCredentials != "" {
				if err != nil || len(versions) != 1 || pom == nil || pomErr != nil {
					t.Errorf("with the token, first %q: %v, %v; POM %v, %v", order[0].QueryCredentials, versions, err, pom != nil, pomErr)
				}
			} else if versions != nil || pom != nil {
				t.Errorf("without the token, first %q: %v, %v; POM %v, %v", order[0].QueryCredentials, versions, err, pom != nil, pomErr)
			}
		}
	}
}

// SendsCredentials tells whether a lookup in a repository sends
// credentials from any source, so that a saved model's repository that
// lost its query credentials is not taken as lacking all of them (#52).
// An entry held back for a realm may go: whether it does depends on the
// challenge, and the lookup that sent none says so (TestQueryLostRealm,
// #53).
func TestSendsCredentials(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	writeFile(t, home+"/.m2/settings.xml", `<settings><servers><server><id>server-52</id><username>u</username><password>settings-pass</password></server></servers>
<mirrors><mirror><id>server-52</id><mirrorOf>mirrored-52</mirrorOf><url>https://mirror.example/m2</url></mirror></mirrors></settings>`)
	t.Setenv("COURSIER_CREDENTIALS", "realm.example(Corp Realm) u:realm-pass-52\nheld.example u:held-pass-52")
	t.Setenv("JVMUP_REPO_ENV_52_USERNAME", "u")
	t.Setenv("JVMUP_REPO_ENV_52_PASSWORD", "env-pass-52")
	build := &model.BuildConfig{Credentials: []model.Credential{
		{RepositoryID: "url-52", FromURL: "https://url.example/m2", Username: "u", Password: "url-pass-52", Source: "the repository URL"},
		{RepositoryID: "build-52", Username: "u", Password: "build-pass-52", Source: "the build"},
	}}
	c := NewClient(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.11", Build: build})
	for _, tc := range []struct {
		repo model.Repository
		want bool
	}{
		// Nor coursier's entry for held.example after a redirect there:
		// Maven reads none of them (#147).
		{model.Repository{ID: "none-52", URL: "https://none.example/m2", QueryCredentials: "token"}, false},
		{model.Repository{ID: "env-52", URL: "https://env.example/m2"}, true},
		{model.Repository{ID: "server-52", URL: "https://server.example/m2"}, true},
		{model.Repository{ID: "build-52", URL: "https://build.example/m2"}, true},
		{model.Repository{ID: "url-52", URL: "https://url.example/m2", URLUserinfo: true}, true},
		{model.Repository{ID: "mirrored-52", URL: "https://mirrored.example/m2"}, true},
		// Maven reads none of coursier's credentials (#147).
		{model.Repository{ID: "realm-52", URL: "https://realm.example/m2"}, false},
		{model.Repository{ID: "bad-52", URL: "::"}, false},
	} {
		if got := c.SendsCredentials(tc.repo); got != tc.want {
			t.Errorf("%s: %v", tc.repo.ID, got)
		}
	}
	// What each tool sends: sbt sends neither a URL's user information nor
	// coursier's entries; a tool that resolves with coursier holds back
	// every entry until the repository asks; Ivy's <credentials> go to the
	// repositories Ivy reads, after a challenge for their realm (#43, #44).
	ivyBuild := &model.BuildConfig{Credentials: append(slices.Clone(build.Credentials),
		model.Credential{Host: "ivy.example", Realm: "Corp", Ivy: true, Username: "u", Password: "ivy-pass-52", Source: "ivysettings.xml"})}
	for _, tc := range []struct {
		tool string
		repo model.Repository
		want bool
	}{
		{"sbt", model.Repository{ID: "url-52", URL: "https://url.example/m2", URLUserinfo: true}, false},
		{"sbt", model.Repository{ID: "inline-52", URL: "https://u:p@inline.example/m2"}, false},
		{"sbt", model.Repository{ID: "realm-52", URL: "https://realm.example/m2"}, false},
		{"sbt", model.Repository{ID: "build-52", URL: "https://build.example/m2"}, true},
		{"maven", model.Repository{ID: "inline-52", URL: "https://u:p@inline.example/m2"}, true},
		{"maven", model.Repository{ID: "held-52", URL: "https://held.example/m2"}, false},
		{"", model.Repository{ID: "held-52", URL: "https://held.example/m2"}, true},
		// coursier's entry for held.example goes after a redirect there
		// (CheckRedirect) (#80).
		{"", model.Repository{ID: "none-52", URL: "https://none.example/m2", QueryCredentials: "token"}, true},
		{"mill", model.Repository{ID: "held-52", URL: "https://held.example/m2"}, true},
		{"mill", model.Repository{ID: "realm-52", URL: "https://realm.example/m2"}, true},
		{"ant", model.Repository{ID: "ivy-52", URL: "https://ivy.example/m2", Client: model.ClientIvy}, true},
		{"ant", model.Repository{ID: "ivy-52", URL: "https://ivy.example/m2", Client: model.ClientIvyHTTPClient}, true},
		// The entry for ivy.example may go after a redirect there (#80).
		{"ant", model.Repository{ID: "held-52", URL: "https://held.example/m2", Client: model.ClientIvy}, true},
		{"ant", model.Repository{ID: "url-52", URL: "https://url.example/m2", URLUserinfo: true, Client: model.ClientIvy}, true},
		{"ant", model.Repository{ID: "held-52", URL: "https://held.example/m2", Client: model.ClientIvyHTTPClient}, false},
		// Ivy's entry never goes; coursier's for held.example may after a
		// redirect (#80), but not with Maven, which reads none (#147).
		{"maven", model.Repository{ID: "ivy-52", URL: "https://ivy.example/m2"}, false},
		{"", model.Repository{ID: "ivy-52", URL: "https://ivy.example/m2"}, true},
	} {
		c := NewClient(Options{HomeDir: home, ProjectDir: project, Tool: tc.tool, Build: ivyBuild})
		if got := c.SendsCredentials(tc.repo); got != tc.want {
			t.Errorf("%s %s %s: %v", tc.tool, tc.repo.ID, tc.repo.Client, got)
		}
	}
	// With coursier's realm entry alone, nothing goes to a repository
	// without credentials of its own: Ivy's entry never goes with Maven.
	t.Setenv("COURSIER_CREDENTIALS", "realm.example(Corp Realm) u:realm-pass-52")
	for _, id := range []string{"none-52", "ivy-52"} {
		c := NewClient(Options{HomeDir: home, ProjectDir: project, Tool: "maven", Build: ivyBuild})
		if c.SendsCredentials(model.Repository{ID: id, URL: "https://" + strings.TrimSuffix(id, "-52") + ".example/m2"}) {
			t.Errorf("maven %s with a realm entry alone: true", id)
		}
	}
}

// A Bazel repository whose installs read ~/.netrc gets its entry, held
// until the repository asks: rules_jvm_external's coursier and its maven
// and gradle resolvers (#45). One whose installs do not read it gets none.
func TestSendsCredentialsBazelNetrc(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{".netrc": "machine netrc.example login nu password netrc-pass-52\n"})
	for _, tc := range []struct {
		resolver, mode string
		want           bool
	}{
		{"coursier", "coursier", true},
		{"maven", "resolver", true},
		{"coursier", "", false},
		{"maven", "", false},
	} {
		build := &model.BuildConfig{}
		if tc.mode != "" {
			build.BazelNetrc = map[string]string{"corp": tc.mode}
		}
		c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), Build: build, BazelResolver: tc.resolver})
		if got := c.SendsCredentials(model.Repository{ID: "corp", URL: "https://netrc.example/m2"}); got != tc.want {
			t.Errorf("%s resolver, netrc %q: %v", tc.resolver, tc.mode, got)
		}
	}
}

// A saved model's repository that lost its query credentials and has
// other credentials only held back for what the repository asks: a lookup
// that found nothing without sending any fails, so that what the
// repository lacks is unchecked, not missing; one that sent them finds
// nothing as usual (#53).
func TestQueryLostRealm(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "qc")
	var mu sync.Mutex
	var auth []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	for _, tc := range []struct {
		name, entry string
		sent        bool
	}{
		{"an entry without a realm goes after the 404", s.URL + " u:p", true},
		{"an entry for a realm does not", s.URL + "(Corp) u:p", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			mu.Lock()
			auth = nil
			mu.Unlock()
			t.Setenv("COURSIER_CREDENTIALS", tc.entry)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1", Concurrency: 1})
			repo := model.Repository{ID: "qc", URL: s.URL + "/m2", QueryCredentials: "access_token"}
			if !c.SendsCredentials(repo) {
				t.Fatal("SendsCredentials: false")
			}
			vs, err := c.Versions(t.Context(), repo, "org.example", "absent")
			mu.Lock()
			sent := slices.ContainsFunc(auth, func(a string) bool { return a != "" })
			mu.Unlock()
			if sent != tc.sent {
				t.Errorf("credentials sent: %v", sent)
			}
			failed := err != nil && strings.Contains(err.Error(), "perhaps for want of credentials") && strings.Contains(err.Error(), "access_token")
			if failed == tc.sent || vs != nil {
				t.Errorf("got %v, %v", vs, err)
			}
			// With the parameters in the build (a live export), nothing changes.
			c = NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "qc", FromURL: s.URL + "/m2", Query: "access_token=t"}}}})
			if vs, err := c.Versions(t.Context(), repo, "org.example", "absent"); err != nil || vs != nil {
				t.Errorf("with the query: %v, %v", vs, err)
			}
		})
	}
}

// sbt's own credentials are picked by sbt's coursier or Ivy at each
// request, so an entry for the repository's host may go, whatever its
// realm (#53), and one for another host after a redirect (#80).
func TestSendsCredentialsSbt(t *testing.T) {
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	build := &model.BuildConfig{Credentials: []model.Credential{
		{Host: "sbt.example", Realm: "Corp", Username: "u", Password: "sbt-pass-53", Source: "sbt's credentials for host sbt.example", Optional: true}}}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Build: build})
	for _, tc := range []struct {
		repo model.Repository
		want bool
	}{
		{model.Repository{ID: "corp", URL: "https://sbt.example/m2"}, true},
		{model.Repository{ID: "corp", URL: "http://sbt.example/m2"}, true},
		{model.Repository{ID: "corp", URL: "https://sbt.example/m2", Client: model.ClientIvy}, true},
		{model.Repository{ID: "corp", URL: "https://other.example/m2"}, true},
		{model.Repository{ID: "corp", URL: "https://other.example/m2", Client: model.ClientIvy}, true},
	} {
		if got := c.SendsCredentials(tc.repo); got != tc.want {
			t.Errorf("%s %s: %v", tc.repo.URL, tc.repo.Client, got)
		}
	}
	// Without any entry, nothing may go.
	c = NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7"})
	for _, client := range []string{"", model.ClientIvy} {
		if c.SendsCredentials(model.Repository{ID: "corp", URL: "https://other.example/m2", Client: client}) {
			t.Errorf("no entries, client %q: true", client)
		}
	}
}

// The lookup counts the credentials of the request whose answer it took,
// not those of an earlier hop, and two declarations that share a mirror do
// not share a miss when only one of them lost its query credentials (#53).
func TestQueryLostLastHop(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_MIRRORS")
	unsetRepoEnv(t, "qc", "plain")
	notFound := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(notFound.Close)
	t.Run("credentials on the first hop only", func(t *testing.T) {
		fakeRetryClock(t)
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := r.BasicAuth(); !ok {
				w.Header().Set("WWW-Authenticate", "Basic")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, notFound.URL+r.URL.Path, http.StatusFound)
		}))
		t.Cleanup(origin.Close)
		t.Setenv("COURSIER_CREDENTIALS", origin.URL+" u:p")
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1", Concurrency: 1})
		vs, err := c.Versions(t.Context(), model.Repository{ID: "qc", URL: origin.URL + "/m2", QueryCredentials: "access_token"}, "org.example", "absent")
		if err == nil || !strings.Contains(err.Error(), "perhaps for want of credentials") {
			t.Errorf("got %v, %v", vs, err)
		}
	})
	t.Run("a mirror shared with a declaration that kept its query", func(t *testing.T) {
		fakeRetryClock(t)
		home := t.TempDir()
		writeFiles(t, home, map[string]string{
			"mirrors.properties": "m.from=https://a.example/m2;https://b.example/m2\nm.to=" + notFound.URL + "/m2\nm.type=maven\n"})
		t.Setenv("COURSIER_MIRRORS", filepath.Join(home, "mirrors.properties"))
		t.Setenv("COURSIER_CREDENTIALS", notFound.URL+"(Corp) u:p")
		c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "mill", ToolVersion: "1.4.1", Concurrency: 1})
		if vs, err := c.Versions(t.Context(), model.Repository{ID: "plain", URL: "https://a.example/m2"}, "org.example", "absent"); err != nil || vs != nil {
			t.Fatalf("plain: %v, %v", vs, err)
		}
		qc := model.Repository{ID: "qc", URL: "https://b.example/m2", QueryCredentials: "access_token"}
		if !c.SendsCredentials(qc) {
			t.Skip("the mirror's entry does not count for the declaration")
		}
		vs, err := c.Versions(t.Context(), qc, "org.example", "absent")
		if err == nil || !strings.Contains(err.Error(), "perhaps for want of credentials") {
			t.Errorf("qc: %v, %v", vs, err)
		}
	})
}

// Wagon appends the path to the repository's URL as text: after an empty
// query too, and after a fragment, which is not sent, so it asks the URL
// itself (Maven 3.10.3, whose native transport refuses both URLs: a
// fragment observed through a logging server) (#153).
func TestWagonEmptyQueryAndFragment(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	for _, tc := range []struct{ suffix, want string }{
		{"/m2?", "/m2?/g/a/maven-metadata.xml"},
		{"/m2#f", "/m2"},
		{"/m2?x=1#f", "/m2?x=1"},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.URL.RequestURI())
				mu.Unlock()
				http.NotFound(w, r)
			}))
			t.Cleanup(srv.Close)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + tc.suffix}, "g", "a")
			mu.Lock()
			defer mu.Unlock()
			if len(seen) == 0 || seen[0] != tc.want {
				t.Errorf("requests %q, want first %q", seen, tc.want)
			}
		})
	}
}
