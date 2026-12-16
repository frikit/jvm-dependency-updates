package leiningen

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

type row struct {
	Group, Artifact, Version, Kind, Scope, ManagedBy, UncheckedReason string
	Line                                                              int
}

func rows(ds []model.Dependency) []row {
	var out []row
	for _, d := range ds {
		out = append(out, row{d.Group, d.Artifact, d.Version, d.Kind, d.Scope, d.ManagedBy, d.UncheckedReason, d.Source.Line})
	}
	return out
}

const managed = "version managed by :managed-dependencies"

func TestDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []row
		warnings int
	}{
		{"basic", `(defproject com.example/app "0.1.0-SNAPSHOT"
  :description "An \"app\"" ; comment
  :dependencies [[org.clojure/clojure "1.11.1"]
                 [log4j "1.2.15" :exclusions [javax.mail/mail]]
                 ["org.example/string-name" "2.0" :classifier "jdk15"]
                 [ring/ring-mock "0.4.0" :scope "test"]
                 #_[ignored/dep "1"]])`, []row{
			{"org.clojure", "clojure", "1.11.1", "language", "", "", "", 3},
			{"log4j", "log4j", "1.2.15", "library", "", "", "", 4},
			{"org.example", "string-name", "2.0", "library", "", "", "", 5},
			{"ring", "ring-mock", "0.4.0", "library", "test", "", "", 6},
		}, 0},
		{"managed", "(defproject app \"1\"\r\n" +
			"  :managed-dependencies [[clj-time \"0.15.2\"] [me.raynes/fs \"1.4.6\"]]\r\n" +
			"  :dependencies [[clj-time] [me.raynes/fs :exclusions [foo]] [x/y nil :exclusions [foo]]])", []row{
			{"clj-time", "clj-time", "0.15.2", "library", "managed", "", "", 2},
			{"me.raynes", "fs", "1.4.6", "library", "managed", "", "", 2},
			{"clj-time", "clj-time", "", "library", "", "managed-dependencies", managed, 3},
			{"me.raynes", "fs", "", "library", "", "managed-dependencies", managed, 3},
			{"x", "y", "", "library", "", "managed-dependencies", managed, 3},
		}, 0},
		{"plugins and profiles", `(defproject app "1"
  :dependencies [[a/a "1"]]
  :plugins [[lein-ancient "1.0.0" :hooks false]]
  :profiles {:dev {:dependencies [[d/d "2"]] :plugins [[p/p "3"]]}
             :test [:base {:dependencies [[t/t "4"]] :managed-dependencies [[m/m "5"]]}]
             :uberjar {:aot :all}})`, []row{
			{"a", "a", "1", "library", "", "", "", 2},
			{"lein-ancient", "lein-ancient", "1.0.0", "plugin", "", "", "", 3},
			{"d", "d", "2", "library", "profile :dev", "", "", 4},
			{"p", "p", "3", "plugin", "profile :dev", "", "", 4},
			{"t", "t", "4", "library", "profile :test", "", "", 5},
			{"m", "m", "5", "library", "profile :test managed", "", "", 5},
		}, 0},
		{"versions from code", `(def clj-version "1.12.0")
(def computed (str "1." 2))
(defproject app "1"
  :dependencies [[org.clojure/clojure ~clj-version]
                 [a/b ~computed]
                 [a/c ~undefined]
                 [a/d ~(str "1." "2")]
                 [a/e some-symbol]
                 [a/f "[1.0,2.0)"]
                 [a/g "RELEASE"]
                 ~(when true '[x/y "1"])])`, []row{
			{"org.clojure", "clojure", "1.12.0", "language", "", "", "", 4},
			{"a", "b", "", "library", "", "", "version ~computed is not a literal string", 5},
			{"a", "c", "", "library", "", "", "version ~undefined is not a literal string", 6},
			{"a", "d", "", "library", "", "", `version is computed by code: ~(str "1." "2")`, 7},
			{"a", "e", "", "library", "", "", "version is computed by code: some-symbol", 8},
			{"a", "f", "[1.0,2.0)", "library", "", "", "", 9},
			{"a", "g", "RELEASE", "library", "", "", "", 10},
		}, 1},
		{"parent project", `(defproject app "1"
  :plugins [[lein-parent "0.3.9"]]
  :parent-project {:coords [org.example/parent "1.0.0"] :inherit [:managed-dependencies]})`, []row{
			{"lein-parent", "lein-parent", "0.3.9", "plugin", "", "", "", 2},
			{"org.example", "parent", "1.0.0", "library", "parent-project", "", "", 3},
		}, 0},
		{"parent path and computed section", `(defproject app "1"
  :plugins [[lein-parent "0.3.9"]]
  :dependencies ~deps
  :parent-project {:path "../project.clj" :inherit [:dependencies]})`, []row{
			{"lein-parent", "lein-parent", "0.3.9", "plugin", "", "", "", 2},
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractString(t, tc.in)
			if got := rows(p.Modules[0].Dependencies); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			if len(p.Warnings) != tc.warnings {
				t.Errorf("warnings %q", p.Warnings)
			}
		})
	}
}

// withUserinfo is r as MoveUserinfo leaves it when its URL had user
// information.
func withUserinfo(r model.Repository) model.Repository {
	r.URLUserinfo = true
	return r
}

func TestRepositories(t *testing.T) {
	corp := model.Repository{ID: "corp", URL: "https://repo.example.com/maven"}
	for _, tc := range []struct {
		name, repos      string
		want, wantPlugin []model.Repository
		warnings         int
	}{
		{"defaults", ``, []model.Repository{model.MavenCentral, model.Clojars}, nil, 0},
		{"vector forms, redacted", `:repositories [["corp" "https://u:secret@repo.example.com/maven"]
                 ["sonatype" {:url "https://oss.example.org/releases" :snapshots false}]]`,
			[]model.Repository{model.MavenCentral, model.Clojars, withUserinfo(corp), {ID: "sonatype", URL: "https://oss.example.org/releases"}}, nil, 0},
		{"map form", `:repositories {"corp" "https://repo.example.com/maven"}`, []model.Repository{model.MavenCentral, model.Clojars, corp}, nil, 0},
		{"override default by id", `:repositories [["central" {:url "https://mirror.example.com/m2/"}]]`,
			[]model.Repository{{ID: "central", URL: "https://mirror.example.com/m2/"}, model.Clojars}, nil, 0},
		{"replace drops defaults", `:repositories ^:replace [["corp" "https://repo.example.com/maven"]]`, []model.Repository{corp}, nil, 0},
		{"profile repositories", `:profiles {:dev {:repositories [["corp" "https://repo.example.com/maven"]]}}`,
			[]model.Repository{model.MavenCentral, model.Clojars, corp}, nil, 0},
		{"plugin repositories", `:plugin-repositories [["corp" "https://repo.example.com/maven"]]`,
			[]model.Repository{model.MavenCentral, model.Clojars}, []model.Repository{model.MavenCentral, model.Clojars, corp}, 0},
		{"computed and malformed", `:repositories [["env" ~(System/getenv "REPO")] ["one"] ["nil" nil] ["file" "file:///tmp/r"]]`,
			[]model.Repository{model.MavenCentral, model.Clojars}, nil, 3},
		{"malformed with credentials", `:repositories [["bad" "https://u:secret@x.example.com/" "extra"] "https://u:secret@y.example.com/"]`,
			[]model.Repository{model.MavenCentral, model.Clojars}, nil, 2},
		{"computed with credentials", `:repositories ~(conj [] ["c" "https://u:secret@x.example.com/"])`,
			[]model.Repository{model.MavenCentral, model.Clojars}, nil, 1},
		{"mirrors", `:mirrors {"central" {:url "https://mirror.example.com/"}}`,
			[]model.Repository{{ID: "central", URL: "https://mirror.example.com/"}, model.Clojars}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := extractString(t, "(defproject app \"1\" :dependencies [[a/a \"1\"]]\n "+tc.repos+")")
			// Leiningen sends a URL's userinfo (#43): the export keeps it,
			// and MoveUserinfo moves it to the build's credentials.
			extract.MoveUserinfo(p)
			if strings.Contains(tc.repos, `"corp" "https://u:secret@`) && (p.Build == nil || len(p.Build.Credentials) != 1 ||
				p.Build.Credentials[0].Username != "u" || p.Build.Credentials[0].Password != "secret" || p.Build.Credentials[0].RepositoryID != "corp") {
				t.Errorf("build %+v", p.Build)
			}
			m := p.Modules[0]
			if !reflect.DeepEqual(m.Repositories, tc.want) || !reflect.DeepEqual(m.PluginRepositories, tc.wantPlugin) {
				t.Errorf("got %+v / %+v", m.Repositories, m.PluginRepositories)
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
	dir := write(t, "(ns ignored)\n(defproject org.example/app \"1\" :dependencies [[a/a \"1\"]])")
	if !(Extractor{}).Detect(dir) || (Extractor{}).Detect(t.TempDir()) {
		t.Error("Detect")
	}
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.SchemaVersion != model.SchemaVersion || p.Tool != "leiningen" || p.Root != dir || len(p.Modules) != 1 || p.Modules[0].Name != "org.example/app" {
		t.Errorf("%+v", p)
	}
	if src := p.Modules[0].Dependencies[0].Source; src.File != filepath.Join(dir, file) || src.Line != 2 {
		t.Errorf("%+v", src)
	}
	if p := extractString(t, `(defproject app "1" :dependencies [[a/a "1"]])`); p.Modules[0].Name != "app" {
		t.Error(p.Modules[0].Name)
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"(defproject app \"1\"\n  :dependencies [[a/a \"1\"]", "project.clj: line 2: unterminated vector"},
		{`(ns foo)`, "no defproject form"},
		{`(defproject app)`, "needs a name and a version"},
		{`(defproject app "1" :dependencies)`, "key without a value"},
		{"(defproject app \"1\"\n :dependencies [[\"1.0\"] [:x]])", "line 2: dependency must start with a name"},
		{`(defproject app "1" "dependencies" [])`, "expected a keyword"},
		{`(defproject app "1" :description "nothing")`, "no dependencies"},
	} {
		_, err := Extractor{}.Extract(t.Context(), write(t, tc.in), extract.Options{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.in, err, tc.want)
		}
	}
}

type source func(context.Context, model.Repository, string, string) ([]string, error)

func (s source) Versions(ctx context.Context, r model.Repository, g, a string) ([]string, error) {
	return s(ctx, r, g, a)
}

func TestEndToEnd(t *testing.T) {
	dir := write(t, `(def ring-version "1.10.0")
(defproject org.example/app "0.1.0"
  :dependencies [[org.clojure/clojure "1.11.1"]
                 [ring/ring-core ~ring-version]
                 [compojure "[1.6,2.0)"]
                 [cheshire]]
  :managed-dependencies [[cheshire "5.12.0"]]
  :plugins [[lein-ancient "0.7.0"]]
  :repositories [["corp" "https://repo.example.com/maven"]])`)
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	available := map[string][]string{
		"central:org.clojure:clojure":       {"1.11.1", "1.12.0"},
		"clojars:ring:ring-core":            {"1.10.0", "1.13.0"},
		"clojars:cheshire:cheshire":         {"5.12.0"},
		"clojars:lein-ancient:lein-ancient": {"0.7.0", "1.0.0"},
	}
	r := check.Run(t.Context(), p, check.Options{MetadataClient: source(func(_ context.Context, repo model.Repository, g, a string) ([]string, error) {
		return available[repo.ID+":"+g+":"+a], nil
	})})
	if len(r.Errors) != 0 || len(r.Results) != 6 {
		t.Fatal(r.Errors, r.Results)
	}
	want := []struct{ status, reason, latest string }{
		{"outdated", "", "1.12.0"},
		{"outdated", "", "1.13.0"},
		{"unchecked", "dynamic version", ""},
		{"unchecked", managed, ""},
		{"current", "", ""},
		{"outdated", "", "1.0.0"},
	}
	for i, w := range want {
		if got := r.Results[i]; got.Status != w.status || got.Reason != w.reason || got.Latest != w.latest || got.Module != "org.example/app" {
			t.Errorf("%d: %+v", i, got)
		}
	}
}
