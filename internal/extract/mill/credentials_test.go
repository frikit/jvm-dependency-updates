package mill

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// Credentials written into a repository URL are the ones coursier sends:
// as written, not percent-decoded, keyed by the host ID the model uses.
func TestRepositoryCredentials(t *testing.T) {
	cred := func(id, host, user, pass, module string) model.Credential {
		return model.Credential{RepositoryID: id, Host: host, Username: user, Password: pass, CoursierRedirects: true,
			Source: "the repository URL in the repositories of Mill module " + module}
	}
	for _, tc := range []struct {
		name     string
		values   string
		want     []model.Credential
		warnings []string
	}{
		{
			name:   "root and module",
			values: `{"repositories":["https://reader:s3cret@Repo.Example.com/m2/"],"core.repositories":["http://u:p@127.0.0.1:8081/r/","https://central.example/m2/"]}`,
			// The ID is the model's; the host is compared without case.
			want: []model.Credential{
				cred("127.0.0.1:8081", "127.0.0.1:8081", "u", "p", "core"),
				cred("Repo.Example.com", "repo.example.com", "reader", "s3cret", rootModule),
			},
		},
		{
			name:   "kept percent-encoded, as coursier sends it",
			values: `{"repositories":["https://reader:se%40cret@repo.example.com:8443/m2/"]}`,
			want:   []model.Credential{cred("repo.example.com:8443", "repo.example.com:8443", "reader", "se%40cret", rootModule)},
		},
		{
			name:   "split at the first colon; a user without a password",
			values: `{"a.repositories":["https://reader:se:cret@a.example/m2/"],"b.repositories":["https://token@b.example/m2/"]}`,
			want: []model.Credential{
				cred("a.example", "a.example", "reader", "se:cret", "a"),
				cred("b.example", "b.example", "token", "", "b"),
			},
		},
		{
			name:   "the same credentials on one host once",
			values: `{"a.repositories":["https://u:p@repo.example/a/"],"b.repositories":["https://u:p@repo.example/b/","http://u:p@repo.example/c/"]}`,
			want:   []model.Credential{cred("repo.example", "repo.example", "u", "p", "a")},
		},
		{
			name:     "different credentials on one host: none",
			values:   `{"a.repositories":["https://u:p1@repo.example/a/"],"b.repositories":["https://u:p2@repo.example/b/"],"c.repositories":["https://v:q@other.example/"]}`,
			want:     []model.Credential{cred("other.example", "other.example", "v", "q", "c")},
			warnings: []string{"the Mill repositories on repo.example do not all carry the same credentials, so none are used; set JVMUP_REPO_REPO_EXAMPLE_USERNAME and _PASSWORD"},
		},
		{
			// Coursier sends them only to the repository whose URL has them:
			// not to another one on the host, nor over plain HTTP.
			name:     "a repository on the host without credentials: none",
			values:   `{"a.repositories":["https://u:p1@repo.example/a/"],"b.repositories":["http://repo.example/b/"],"c.repositories":["https://v:q@other.example/","https://other.example:8443/"]}`,
			want:     []model.Credential{cred("other.example", "other.example", "v", "q", "c")},
			warnings: []string{"the Mill repositories on repo.example do not all carry the same credentials, so none are used; set JVMUP_REPO_REPO_EXAMPLE_USERNAME and _PASSWORD"},
		},
		{
			name: "none: refused, no user, not http, unparsed",
			values: `{"repositories":["https://reader:12/s3cret@repo.example/m2/","https://:s3cret@repo.example/m2/",
			"ivy:https://u:s3cret@ivy.example/[organisation]/[module]","file:///home/me/.m2/repository","ivy2Local",
			"https://u:s3c@ret@repo.example/m2/"],"other.repositories":"not a list"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var values map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.values), &values); err != nil {
				t.Fatal(err)
			}
			got, warnings := agreeingCredentials(repositoryCredentials(values, nil))
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("credentials\n got %#v\nwant %#v", fmt.Sprint(got), fmt.Sprint(tc.want))
				for i := range got {
					t.Logf("%d: %s/%s", i, got[i].Username, got[i].Password)
				}
			}
			if !reflect.DeepEqual(warnings, tc.warnings) {
				t.Errorf("warnings %q, want %q", warnings, tc.warnings)
			}
			for _, w := range warnings {
				if strings.Contains(w, "p1") || strings.Contains(w, "p2") {
					t.Errorf("warning quotes a password: %s", w)
				}
			}
		})
	}
}

// A build whose credentials are in its repository URLs, and jvmup's plugin
// cannot run: the check gets them from the repositories task, jvmup export
// does not, and neither the model nor %v shows them.
func TestExtractRepositoryCredentials(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{
		"resolve": "core.mvnDeps\ncore.repositories\n",
		"show":    `{"core.mvnDeps":["g:a:1"],"core.repositories":["https://reader:pw-7f3e@repo.example/m2/"]}`,
		"meta":    `{}`,
		"plugin":  "ERROR",
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.Credential{{RepositoryID: "repo.example", Host: "repo.example", Username: "reader", Password: "pw-7f3e", CoursierRedirects: true,
		Source: "the repository URL in the repositories of Mill module core"}}
	if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, want) {
		t.Errorf("build %v", p.Build)
	}
	exported, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(exported) + fmt.Sprintf("%v %+v %#v", p, p, p.Build); strings.Contains(text, "pw-7f3e") {
		t.Errorf("the password is in the output: %s", text)
	}
	skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := json.Marshal(skipped); skipped.Build != nil || string(again) != string(exported) {
		t.Errorf("SkipBuildConfig: build %v, model %s, want %s", skipped.Build, again, exported)
	}
}

func TestRepositoriesTaskOverrides(t *testing.T) {
	dir := t.TempDir()
	override := "  override def repositoriesTask = Task.Anon { super.repositoriesTask() }\n"
	writeFiles(t, dir, map[string]string{
		"build.mill":                       "package build\n" + override,
		"core/package.mill":                "package build.core\n// repositoriesTask is not overridden here\n",
		"lib/package.mill":                 "package build.lib\n" + override,
		"mill-build/src/Common.scala":      override,
		"src/Main.scala":                   override,
		"out/mill-build/generated.mill":    override,
		".git/x.mill":                      override,
		"node_modules/pkg/package.mill":    override,
		"mill-build/build.mill":            "package build\n",
		"docs/notes.md":                    override,
		"core/src/RepositoriesTask.scala":  override,
		"core/target/generated/stub.mill":  override,
		"mill-build/src/nested/Repos.java": override,
	})
	got := repositoriesTaskOverrides(dir)
	want := []string{"build.mill", "lib/package.mill", "mill-build/src/Common.scala"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := repositoriesTaskOverrides(filepath.Join(dir, "no-such-dir")); got != nil {
		t.Errorf("missing dir: %q", got)
	}
}

// When jvmup's plugin cannot run, the repositories task is used, and the
// files that override repositoriesTask are named in a warning.
func TestExtractWarnsAboutRepositoriesTask(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n",
		"build.mill": "package build\nobject app extends JavaModule {\n  def repositoriesTask = Task.Anon { super.repositoriesTask() }\n}\n"})
	bin, _ := scripted(t, map[string]string{"version": "Mill Build Tool version 1.4.1\n", "resolve": "app.mvnDeps\n", "show": `{"app.mvnDeps":["g:a:1"]}`, "meta": `{}`, "plugin": "ERROR"})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 2 ||
		!strings.HasPrefix(p.Warnings[0], "could not read the repositories Mill resolves with, so each module's repositories task is used: mill --no-daemon --ticker false --import mvn:jvmup:jvmup-mill:") ||
		!strings.HasPrefix(p.Warnings[1], "build.mill overrides repositoriesTask; repositories added there are not searched") {
		t.Errorf("warnings %q", p.Warnings)
	}
	if !reflect.DeepEqual(p.Modules[0].Repositories, []model.Repository{model.MavenCentral}) {
		t.Errorf("repositories %v", p.Modules[0].Repositories)
	}
	// A dependency Maven Central lacks may be in a repository of
	// repositoriesTask: unchecked, not missing (the meta-build too).
	for _, m := range p.Modules {
		if m.RepositoriesIncomplete != reasonNotRead {
			t.Errorf("%s: repositories incomplete %q", m.Name, m.RepositoriesIncomplete)
		}
	}
	// The plugin succeeds: no warning about the override.
	bin, _ = scripted(t, map[string]string{"resolve": "app.mvnDeps\n", "show": `{"app.mvnDeps":["g:a:1"]}`, "meta": `{}`})
	if p, err = (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: bin, SkipBuildConfig: true}); err != nil || len(p.Warnings) != 0 {
		t.Errorf("warnings %q, error %v", p.Warnings, err)
	}
}

const (
	itUser = "mill-reader-5b21"
	itPass = "mill-secret-9e4a"
)

// A real Mill build with credentials in a repository URL: Mill's resolution
// and jvmup's lookups both authenticate, and the password is in neither the
// model nor the log.
func TestIntegrationRepositoryCredentials(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, k := range []string{"COURSIER_CREDENTIALS", "JVMUP_REPO_127_0_0_1_USERNAME", "JVMUP_REPO_127_0_0_1_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	body := `<metadata><groupId>com.example.private</groupId><artifactId>lib</artifactId>` +
		`<versioning><latest>1.1</latest><release>1.1</release><versions><version>1.0</version><version>1.1</version></versions></versioning></metadata>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if user, pass, ok := req.BasicAuth(); !ok || user != itUser || pass != itPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if req.URL.Path != "/com/example/private/lib/maven-metadata.xml" {
			http.NotFound(w, req)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	authURL := strings.Replace(server.URL, "://", "://"+itUser+":"+itPass+"@", 1) + "/"
	dir := t.TempDir()
	realMill(t, dir)
	writeFiles(t, dir, map[string]string{
		".mill-version": "1.4.1\n",
		"build.mill": `package build
import mill.*, javalib.*

object app extends JavaModule {
  def mvnDeps = Seq(mvn"com.example.private:lib:1.0")
  def repositories = Seq("` + authURL + `")
}
`,
	})
	var log bytes.Buffer
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: &log})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	exported, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"model": string(exported), "log": log.String(),
		"%v": fmt.Sprintf("%v %+v %#v", p, p, p.Build)} {
		if strings.Contains(text, itPass) {
			t.Errorf("the password is in the %s", what)
		}
	}
	status := func(build *model.BuildConfig) string {
		client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir(), Tool: p.Tool, ProjectDir: p.Root, Build: build})
		report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
		for _, r := range report.Results {
			if r.Dependency.Group == "com.example.private" {
				return r.Status + " " + r.Latest
			}
		}
		t.Fatalf("com.example.private:lib not checked: %+v", report)
		return ""
	}
	if got := status(p.Build); got != "outdated 1.1" {
		t.Errorf("with the URL's credentials: %s", got)
	}
	if got := status(nil); got == "outdated 1.1" {
		t.Errorf("found without the URL's credentials")
	}
}

// A real Mill build that adds repositories in repositoriesTask, one with a
// user and password, one with a header, one with a realm: the model lists
// them, jvmup's lookups send what Mill sends (the realm's credentials only
// after the challenge), and no secret is in the model or the log.
// jvmup's temporary repository is in a path with a space, and the user's
// COURSIER_REPOSITORIES (separated by whitespace) is kept.
func TestIntegrationRepositoriesTaskCredentials(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, k := range []string{"COURSIER_CREDENTIALS", "COURSIER_REPOSITORIES"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	const token = "mill-token-3d8a"
	body := `<metadata><groupId>com.example.private</groupId><artifactId>lib</artifactId>` +
		`<versioning><latest>1.1</latest><release>1.1</release><versions><version>1.0</version><version>1.1</version></versions></versioning></metadata>`
	serve := func(ok func(*http.Request) bool) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if !ok(req) {
				w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if req.URL.Path != "/com/example/private/lib/maven-metadata.xml" {
				http.NotFound(w, req)
				return
			}
			fmt.Fprint(w, body)
		}))
		t.Cleanup(s.Close)
		return s
	}
	basic := serve(func(req *http.Request) bool { u, p, ok := req.BasicAuth(); return ok && u == itUser && p == itPass })
	header := serve(func(req *http.Request) bool { return req.Header.Get("Private-Token") == token })
	var mu sync.Mutex
	var realmAuth []bool // per request to the realm's server: were credentials sent?
	realm := serve(func(req *http.Request) bool {
		u, p, ok := req.BasicAuth()
		mu.Lock()
		realmAuth = append(realmAuth, ok)
		mu.Unlock()
		return ok && u == itUser && p == itPass
	})
	if runtime.GOOS != "windows" {
		tmp := filepath.Join(t.TempDir(), "tmp with space")
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", tmp)
	}
	dir := t.TempDir()
	realMill(t, dir)
	writeFiles(t, dir, map[string]string{
		".mill-version": "1.4.1\n",
		"build.mill": `package build
import mill.*, javalib.*
import coursier.core.Authentication
import coursier.maven.MavenRepository

object app extends JavaModule {
  def mvnDeps = Seq(mvn"com.example.private:lib:1.0")
  def repositoriesTask = Task.Anon {
    super.repositoriesTask() :+ MavenRepository("` + basic.URL + `", authentication = Some(Authentication("` + itUser + `", "` + itPass + `")))
  }
}

object tok extends JavaModule {
  def mvnDeps = Seq(mvn"com.example.private:lib:1.0")
  def repositoriesTask = Task.Anon {
    super.repositoriesTask() :+ MavenRepository("` + header.URL + `",
      authentication = Some(Authentication(Some(""), None, Seq("Private-Token" -> "` + token + `"), false, None, false, false)))
  }
}

object corp extends JavaModule {
  def mvnDeps = Seq(mvn"com.example.private:lib:1.0")
  def repositoriesTask = Task.Anon {
    super.repositoriesTask() :+ MavenRepository("` + realm.URL + `", authentication = Some(Authentication("` + itUser + `", "` + itPass + `").withRealm("corp")))
  }
}
`,
	})
	var log bytes.Buffer
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: &log})
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if len(p.Warnings) != 0 {
		t.Errorf("warnings %q", p.Warnings)
	}
	exported, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{"model": string(exported), "log": log.String(),
		"%v": fmt.Sprintf("%v %+v %#v", p, p, p.Build)} {
		if strings.Contains(text, itPass) || strings.Contains(text, token) {
			t.Errorf("a secret is in the %s", what)
		}
	}
	urls := map[string]string{}
	for _, m := range p.Modules {
		for _, r := range m.Repositories {
			urls[m.Name] += r.ID + "=" + r.URL + " "
		}
	}
	for module, server := range map[string]*httptest.Server{"app": basic, "tok": header, "corp": realm} {
		u, _ := url.Parse(server.URL)
		if want := "central=" + model.MavenCentral.URL + " " + u.Host + "=" + server.URL + " "; urls[module] != want {
			t.Errorf("%s: repositories %q, want %q", module, urls[module], want)
		}
	}
	status := func(build *model.BuildConfig) map[string]string {
		client := metadata.NewClient(metadata.Options{HomeDir: t.TempDir(), Tool: p.Tool, ProjectDir: p.Root, Build: build})
		report := check.Run(t.Context(), p, check.Options{MetadataClient: client})
		out := map[string]string{}
		for _, r := range report.Results {
			if r.Dependency.Group == "com.example.private" {
				out[r.Module] = r.Status + " " + r.Latest
			}
		}
		return out
	}
	if got := status(p.Build); !reflect.DeepEqual(got, map[string]string{"app": "outdated 1.1", "tok": "outdated 1.1", "corp": "outdated 1.1"}) {
		t.Errorf("with Mill's credentials: %v", got)
	}
	mu.Lock()
	if len(realmAuth) < 2 || realmAuth[0] || !realmAuth[1] {
		t.Errorf("requests to the realm's repository carried credentials %v, want first none, then the challenge answered", realmAuth)
	}
	mu.Unlock()
	if got := status(nil); got["app"] == "outdated 1.1" || got["tok"] == "outdated 1.1" || got["corp"] == "outdated 1.1" {
		t.Errorf("found without Mill's credentials: %v", got)
	}

	// The user's own COURSIER_REPOSITORIES, separated by whitespace, gives
	// the same repositories.
	t.Setenv("COURSIER_REPOSITORIES", "ivy2Local central")
	again, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Modules, p.Modules) || len(again.Warnings) != 0 || again.Build != nil {
		t.Errorf("with COURSIER_REPOSITORIES: modules %+v, warnings %q", again.Modules, again.Warnings)
	}
}

// A real Mill build that reads a repository password and a header token
// from variables whose names do not look like secrets, sets them in
// repositoriesTask and prints them while Mill loads the build: the -v log
// is held until jvmup's plugin has reported them, and holds neither, with
// jvmup export too (#61). Before, it was written as Mill ran.
func TestIntegrationVerboseLogHeld(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	const pass, token = "mill-held-pw-5c2b", "mill-held-tok-8d4e"
	t.Setenv("JVMUP_IT_CORP_PW", pass)
	t.Setenv("JVMUP_IT_CORP_HDR", token)
	dir := t.TempDir()
	realMill(t, dir)
	writeFiles(t, dir, map[string]string{
		".mill-version": "1.4.1\n",
		"build.mill": `package build
import mill.*, javalib.*
import coursier.core.Authentication
import coursier.maven.MavenRepository

object app extends JavaModule {
  System.err.println("module read " + sys.env("JVMUP_IT_CORP_PW") + " and " + sys.env("JVMUP_IT_CORP_HDR"))
  def mvnDeps = Seq(mvn"com.example.private:lib:1.0")
  def repositoriesTask = Task.Anon {
    super.repositoriesTask() :+ MavenRepository("https://corp.example.invalid/m2", authentication = Some(Authentication("u", sys.env("JVMUP_IT_CORP_PW")))) :+
      MavenRepository("https://tok.example.invalid/m2", authentication = Some(Authentication(Some(""), None, Seq("Private-Token" -> sys.env("JVMUP_IT_CORP_HDR")), false, None, false, false)))
  }
}
`,
	})
	for _, skip := range []bool{false, true} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		var log bytes.Buffer
		p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: &log, SkipBuildConfig: skip})
		if err != nil {
			t.Fatalf("%v\n%s", err, log.String())
		}
		exported, _ := json.Marshal(p)
		if l := log.String(); strings.Contains(l+string(exported), pass) || strings.Contains(l+string(exported), token) || !strings.Contains(l, "module read *** and ***") {
			t.Errorf("export %v: log %q", skip, l)
		}
		if skip != (p.Build == nil || len(p.Build.Credentials) == 0) {
			t.Errorf("export %v: build %v", skip, p.Build)
		}
	}
}
