package clojure

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func write(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func extractString(t *testing.T, content string) *model.Project {
	t.Helper()
	p, err := Extractor{}.Extract(t.Context(), write(t, content), extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// row is a compact view of a dependency for table assertions.
type row struct {
	Group, Artifact, Version, Kind, Scope, UncheckedReason string
	Line                                                   int
}

func rows(ds []model.Dependency) []row {
	var out []row
	for _, d := range ds {
		out = append(out, row{d.Group, d.Artifact, d.Version, d.Kind, d.Scope, d.UncheckedReason, d.Source.Line})
	}
	return out
}

func TestDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []row
	}{
		{"mvn and kinds", `{:deps {org.clojure/clojure {:mvn/version "1.12.0"}
  clj-time/clj-time {:mvn/version "0.15.2"}}}`, []row{
			{"org.clojure", "clojure", "1.12.0", "language", "", "", 1},
			{"clj-time", "clj-time", "0.15.2", "library", "", "", 2},
		}},
		{"bare name and classifier", "{:deps {ring {:mvn/version \"1.9.0\"}\r\n org.lwjgl/lwjgl$natives-linux {:mvn/version \"3.3.3\" :exclusions [x/y]}}}", []row{
			{"ring", "ring", "1.9.0", "library", "", "", 1},
			{"org.lwjgl", "lwjgl", "3.3.3", "library", "", "", 2},
		}},
		{"comments, commas, discard and namespaced map", `
;; the project
{:paths ["src"]
 :deps {a/b {:mvn/version "1"}, #_ c/d #_ {:mvn/version "2"}
        e/f #:mvn{:version "3"}} ; trailing
}`, []row{
			{"a", "b", "1", "library", "", "", 4},
			{"e", "f", "3", "library", "", "", 5},
		}},
		{"git, local and odd coordinates", `{:deps {
  io.github.foo/bar {:git/tag "v1.0" :git/sha "abc1234"}
  foo/git {:git/url "https://github.com/foo/git" :git/sha "abc"}
  foo/old {:sha "abc"}
  foo/local {:local/root "../local"}
  foo/what {:deps/manifest :deps}
  foo/computed {:mvn/version 1.0}
  foo/nil nil}}`, []row{
			{"io.github.foo", "bar", "v1.0", "library", "", "git dependency at tag v1.0", 2},
			{"foo", "git", "", "library", "", "git dependency", 3},
			{"foo", "old", "", "library", "", "git dependency", 4},
			{"foo", "local", "", "library", "", `local dependency "../local" (not followed)`, 5},
			{"foo", "what", "", "library", "", "unknown coordinate type {:deps/manifest :deps}", 6},
			{"foo", "computed", "", "library", "", ":mvn/version is not a string: 1.0", 7},
			{"foo", "nil", "", "library", "", "coordinate is not a map: nil", 8},
		}},
		{"aliases", `{:deps {a/a {:mvn/version "1"}}
 :aliases {:test {:extra-paths ["test"]
                  :extra-deps {t/t {:mvn/version "2"}}}
           :dev {:override-deps {o/o {:mvn/version "3"}}
                 :replace-deps {r/r {:mvn/version "4"}}
                 :deps {d/d {:mvn/version "5"}}
                 :default-deps {x/x {:mvn/version "9"}}}
           :paths-only ["extra"]}}`, []row{
			{"a", "a", "1", "library", "", "", 1},
			{"t", "t", "2", "library", "alias :test", "", 3},
			{"o", "o", "3", "library", "alias :dev", "", 4},
			{"r", "r", "4", "library", "alias :dev", "", 5},
			{"d", "d", "5", "library", "alias :dev", "", 6},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractString(t, tc.in)
			if got := rows(p.Modules[0].Dependencies); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// tools.deps refuses an http: repository unless CLOJURE_CLI_ALLOW_HTTP_REPO
// is set (remote-repo in tools.deps' maven.clj), and the Clojure CLI then
// fails before it asks any repository: jvmup asks none either, with or
// without the user information, and says why (#43).
func TestHTTPRepository(t *testing.T) {
	const repos = `:mvn/repos {"corp" {:url "http://u:s3cret@repo.example.com/m2"}}`
	t.Run("refused", func(t *testing.T) {
		t.Setenv("CLOJURE_CLI_ALLOW_HTTP_REPO", "")
		os.Unsetenv("CLOJURE_CLI_ALLOW_HTTP_REPO")
		p := extractString(t, `{:deps {a/a {:mvn/version "1"}} `+repos+`}`)
		extract.MoveUserinfo(p)
		m := p.Modules[0]
		if len(m.Repositories) != 0 || p.Build != nil {
			t.Errorf("repositories %+v, build %+v", m.Repositories, p.Build)
		}
		if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], `repository "corp" (http://repo.example.com/m2): the Clojure CLI refuses http repositories unless CLOJURE_CLI_ALLOW_HTTP_REPO is set`) ||
			strings.Contains(p.Warnings[0], "s3cret") {
			t.Errorf("warnings %q", p.Warnings)
		}
		if !strings.Contains(m.RepositoriesIncomplete, "CLOJURE_CLI_ALLOW_HTTP_REPO") {
			t.Errorf("incomplete %q", m.RepositoriesIncomplete)
		}
		// The same model read again (check --model) is left as it is.
		again := *p
		RefuseHTTP(&again)
		if len(again.Warnings) != 1 {
			t.Errorf("warnings again %q", again.Warnings)
		}
	})
	t.Run("allowed", func(t *testing.T) {
		t.Setenv("CLOJURE_CLI_ALLOW_HTTP_REPO", "")
		p := extractString(t, `{:deps {a/a {:mvn/version "1"}} `+repos+`}`)
		extract.MoveUserinfo(p)
		if got := p.Modules[0].Repositories; len(got) != 3 || got[2].URL != "http://repo.example.com/m2" || p.Build == nil {
			t.Errorf("repositories %+v, build %+v", got, p.Build)
		}
	})
	// tools.deps checks the URL as written, before it parses it: http:/m2
	// is refused too, and jvmup asks none of the module's repositories.
	t.Run("not a URL jvmup reads", func(t *testing.T) {
		t.Setenv("CLOJURE_CLI_ALLOW_HTTP_REPO", "")
		os.Unsetenv("CLOJURE_CLI_ALLOW_HTTP_REPO")
		p := extractString(t, `{:deps {a/a {:mvn/version "1"}} :mvn/repos {"corp" {:url "http:/repo/m2"}}}`)
		m := p.Modules[0]
		if len(m.Repositories) != 0 || !strings.Contains(m.RepositoriesIncomplete, "CLOJURE_CLI_ALLOW_HTTP_REPO") {
			t.Errorf("repositories %+v, incomplete %q", m.Repositories, m.RepositoriesIncomplete)
		}
	})
	// Plugin repositories count too: a model may carry them.
	t.Run("plugin repositories", func(t *testing.T) {
		t.Setenv("CLOJURE_CLI_ALLOW_HTTP_REPO", "")
		os.Unsetenv("CLOJURE_CLI_ALLOW_HTTP_REPO")
		p := &model.Project{Tool: "clojure", Modules: []model.Module{{Name: "m", Repositories: []model.Repository{model.MavenCentral},
			PluginRepositories: []model.Repository{{ID: "corp", URL: "http://repo.example.com/m2"}}}}}
		RefuseHTTP(p)
		if m := p.Modules[0]; len(m.Repositories)+len(m.PluginRepositories) != 0 || len(p.Warnings) != 1 {
			t.Errorf("module %+v, warnings %q", m, p.Warnings)
		}
	})
	// Only Clojure CLI models.
	p := &model.Project{Tool: "leiningen", Modules: []model.Module{{Name: "m", Repositories: []model.Repository{{ID: "corp", URL: "http://repo.example.com/m2"}}}}}
	t.Setenv("CLOJURE_CLI_ALLOW_HTTP_REPO", "")
	os.Unsetenv("CLOJURE_CLI_ALLOW_HTTP_REPO")
	RefuseHTTP(p)
	if len(p.Modules[0].Repositories) != 1 {
		t.Errorf("leiningen repositories %+v", p.Modules[0].Repositories)
	}
}

func TestRepositories(t *testing.T) {
	for _, tc := range []struct {
		name, repos string
		want        []model.Repository
		warnings    int
	}{
		{"defaults", ``, []model.Repository{model.MavenCentral, model.Clojars}, 0},
		{"added and redacted", `:mvn/repos {"corp" {:url "https://user:secret@repo.example.com/maven"}}`,
			[]model.Repository{model.MavenCentral, model.Clojars, {ID: "corp", URL: "https://repo.example.com/maven", URLUserinfo: true}}, 0},
		{"override by name", `:mvn/repos {"central" {:url "https://mirror.example.com/central/"}}`,
			[]model.Repository{{ID: "central", URL: "https://mirror.example.com/central/"}, model.Clojars}, 0},
		{"removed with nil", `:mvn/repos {"clojars" nil}`, []model.Repository{model.MavenCentral}, 0},
		{"no url", `:mvn/repos {"bad" {:snapshots false} "file" {:url "file:///tmp/repo"}}`, []model.Repository{model.MavenCentral, model.Clojars}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractString(t, `{:deps {a/a {:mvn/version "1"}} `+tc.repos+`}`)
			// The Clojure CLI sends a URL's userinfo (#43): the export keeps
			// it, and the rule every model goes through moves it to the
			// build's credentials.
			extract.MoveUserinfo(p)
			if strings.Contains(tc.repos, "user:secret@") && (p.Build == nil || len(p.Build.Credentials) != 1 ||
				!p.Build.Credentials[0].Equal(model.Credential{RepositoryID: "corp", Username: "user", Password: "secret", FromURL: "https://repo.example.com/maven", Source: "the repository URL"})) {
				t.Errorf("build %+v", p.Build)
			}
			if got := p.Modules[0].Repositories; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v", got)
			}
			if len(p.Warnings) != tc.warnings {
				t.Errorf("warnings %q", p.Warnings)
			}
			for _, w := range p.Warnings {
				if strings.Contains(w, "secret") {
					t.Error(w)
				}
			}
		})
	}
}

func TestDetectAndProject(t *testing.T) {
	dir := write(t, `{:deps {a/a {:mvn/version "1"}}}`)
	if !(Extractor{}).Detect(dir) || (Extractor{}).Detect(t.TempDir()) {
		t.Error("Detect")
	}
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(filepath.Join(sub, file), 0o755); err != nil {
		t.Fatal(err)
	}
	if (Extractor{}).Detect(sub) {
		t.Error("a directory named deps.edn is not a marker")
	}
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.SchemaVersion != model.SchemaVersion || p.Tool != "clojure" || p.Root != dir || len(p.Modules) != 1 || p.Modules[0].Name != filepath.Base(dir) {
		t.Errorf("%+v", p)
	}
	if src := p.Modules[0].Dependencies[0].Source; src.File != filepath.Join(dir, file) || src.Line != 1 {
		t.Errorf("%+v", src)
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"{:deps {a/a\n {:mvn/version \"1\"}", "deps.edn: line 1: unterminated map"},
		{"[1 2]", "deps.edn must be a map"},
		{`{:deps [a/a]}`, "line 1: dependencies must be a map"},
		{"{:deps {\n\"a/a\" {:mvn/version \"1\"}}}", "line 2: dependency name must be a symbol"},
		{`{:paths ["src"]}`, "no dependencies declared"},
		{`{:deps {a/a {:mvn/version "1"}} :mvn/repos {central {:url "x"}}}`, "repository name must be a string"},
	} {
		_, err := Extractor{}.Extract(t.Context(), write(t, tc.in), extract.Options{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.in, err, tc.want)
		}
	}
	if _, err := (Extractor{}).Extract(t.Context(), t.TempDir(), extract.Options{}); err == nil {
		t.Error("missing deps.edn")
	}
}

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	dir := write(t, `{:deps {org.clojure/clojure {:mvn/version "1.11.1"}
        cheshire/cheshire {:mvn/version "5.12.0"}
        my/local {:local/root "../lib"}}
 :aliases {:test {:extra-deps {lambdaisland/kaocha {:mvn/version "1.91.1392"}}}}}`)
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	available := map[string][]string{
		"central:org.clojure:clojure": {"1.11.1", "1.12.0"},
		"clojars:cheshire:cheshire":   {"5.12.0", "6.0.0"},
		"clojars:lambdaisland:kaocha": {"1.91.1392"},
	}
	r := check.Run(t.Context(), p, check.Options{MetadataClient: source(func(_ context.Context, repo model.Repository, g, a string) ([]string, error) {
		return available[repo.ID+":"+g+":"+a], nil
	})})
	if len(r.Errors) != 0 || len(r.Results) != 4 {
		t.Fatal(r.Errors, r.Results)
	}
	want := []struct{ status, latest, repo string }{
		{"outdated", "1.12.0", "central"},
		{"outdated", "6.0.0", "clojars"},
		{"unchecked", "", ""},
		{"current", "", "clojars"},
	}
	for i, w := range want {
		got := r.Results[i]
		if got.Status != w.status || got.Latest != w.latest || got.RepositoryID != w.repo {
			t.Errorf("%d: %+v", i, got)
		}
	}
	if r.Results[3].Module != filepath.Base(dir) || r.Results[3].Dependency.Scope != "alias :test" {
		t.Errorf("%+v", r.Results[3])
	}
}
