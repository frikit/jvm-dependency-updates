package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The user and password in a repository's URL go as the build tool sends
// them, or not at all, for a build read from its files as for a model of it
// (#279).
func TestURLLoginOfFileBuilds(t *testing.T) {
	const (
		asWritten = "Basic dXMlNDBlcjpwJTJCdw==" // us%40er:p%2Bw
		decoded   = "Basic dXNAZXI6cCt3"         // us@er:p+w
	)
	for _, tc := range []struct {
		tool  string
		files map[string]string // {url} is the repository
		want  []string
		says  string // the name in the message of a tool that sends none
	}{
		{"pants", map[string]string{
			"pants.toml": "[GLOBAL]\npants_version = \"2.33.2\"\n[coursier]\nrepos = [\"{url}\"]\n",
			"BUILD":      `jvm_artifact(name = "a", group = "org.ex", artifact = "a", version = "1.0")`}, []string{asWritten}, ""},
		{"please", map[string]string{
			".plzconfig": "",
			"BUILD":      `maven_jar(name = "a", id = "org.ex:a:1.0", repository = "{url}")`}, []string{decoded}, ""},
		{"buck2", map[string]string{
			".buckconfig": "",
			"BUCK":        `remote_file(name = "a", url = "mvn:{url}:org.ex:a:jar:1.0", sha1 = "x")`}, []string{""}, "Buck2"},
		{"amper", map[string]string{
			"module.yaml": "product: jvm/app\nrepositories:\n  - id: corp\n    url: {url}\ndependencies:\n  - org.ex:a:1.0\n"}, []string{""}, "Amper"},
		{"bleep", map[string]string{
			"bleep.yaml": "$version: 1.0.0-RC2\nresolvers:\n  - name: corp\n    type: maven\n    uri: {url}\nprojects:\n  a:\n    dependencies: org.ex:a:1.0\n"}, []string{""}, "bleep"},
		{"bld", map[string]string{
			"bld":                               "",
			"src/bld/java/com/ex/AppBuild.java": `class AppBuild { AppBuild() { repositories = List.of(repository("{url}")); scope(compile).include(dependency("org.ex", "a", "1.0")); } }`}, []string{""}, "bld"},
		{"jeka", map[string]string{
			"jeka.properties": "jeka.repos.download={url}\njeka.inject.classpath=org.ex:a:1.0\n"}, []string{""}, "JeKa"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				auth := r.Header.Get("Authorization")
				mu.Lock()
				seen = append(seen, auth)
				mu.Unlock()
				if auth == "" {
					w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Write([]byte("<metadata><versioning><versions><version>1.1</version></versions></versioning></metadata>"))
			}))
			t.Cleanup(s.Close)
			raw := strings.Replace(s.URL, "http://", "http://us%40er:p%2Bw@", 1) + "/m2"
			home, dir := e2eHome(t, nil), t.TempDir()
			for name, text := range tc.files {
				writeHomeFiles(t, dir, map[string]string{name: strings.ReplaceAll(text, "{url}", raw)})
			}
			i := slices.IndexFunc(extractors, func(e extract.Extractor) bool { return e.Name() == tc.tool })
			build, err := extractors[i].Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			saved := &model.Project{Tool: tc.tool, ToolVersion: build.ToolVersion, Root: dir, Modules: []model.Module{{Repositories: []model.Repository{{ID: "corp", URL: raw}}}}}
			for name, p := range map[string]*model.Project{"build": build, "model": saved} {
				extract.MoveUserinfo(p)
				var repo model.Repository
				for _, m := range p.Modules {
					for _, r := range m.Repositories {
						if strings.HasPrefix(r.URL, s.URL) {
							repo = r
						}
					}
				}
				if !repo.URLUserinfo || strings.Contains(repo.ID+repo.URL, "us%40er") {
					t.Fatalf("%s: repository %+v", name, repo)
				}
				seen = nil
				o := lookupOptions(p, 1, 0)
				o.HomeDir = home
				_, err := metadata.NewClient(o).Versions(t.Context(), repo, "org.ex", "a")
				if !slices.Equal(seen, tc.want) {
					t.Errorf("%s: sent %q, want %q (%v)", name, seen, tc.want, err)
				}
				if tc.says == "" {
					if err != nil {
						t.Errorf("%s: %v", name, err)
					}
					continue
				}
				if want := tc.says + " does not send the user and password in the repository's URL, and neither does jvmup"; err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "_USERNAME and JVMUP_REPO_") {
					t.Errorf("%s: %v, want %q", name, err, want)
				}
			}
		})
	}
}
