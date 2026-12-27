package report

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The coordinates and versions of every format keep a user name known
// without a password; messages, names and URLs do not. The report given is
// left as it is (#213).
func TestMarkCoordinates(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	redact.Credentials("jenkins", "")
	const v1, v2 = "1.0-jenkins-1", "1.0-jenkins-2"
	row := func(d model.Dependency) check.Result {
		return check.Result{Module: "jenkins-app", Status: "outdated", Dependency: d, Patch: v2, Latest: v2,
			RepositoryID: "jenkins-repo", FailedRepositories: []string{"jenkins-other"},
			Relocation:     &metadata.Relocation{Group: "io.jenkins.moved", Artifact: "jenkins-moved", Version: v2},
			CrossArtifacts: []string{"io.jenkins:jenkins-x_3"},
			RequiresMaven:  map[string]string{v2: "3.9.0"}, RequiresScala: map[string][]string{v2: {"3.3.1"}}}
	}
	lib := model.Dependency{Group: "io.jenkins.plugins", Artifact: "jenkins-api", Version: v1, IvyModule: "jenkins-api/scala_2.12"}
	plugin := model.Dependency{Group: "io.jenkins.gradle", Artifact: "io.jenkins.gradle.gradle.plugin", Version: v1, Kind: model.KindPlugin}
	r := &check.Report{
		Project: &model.Project{SchemaVersion: model.SchemaVersion, Tool: "gradle", Warnings: []string{"no answer for jenkins"},
			Modules: []model.Module{{Name: "jenkins-app", Dependencies: []model.Dependency{lib, plugin},
				Repositories: []model.Repository{{ID: "jenkins-repo", URL: "https://repo.example/jenkins/"}}}}},
		Results: []check.Result{row(lib), row(plugin)}, Errors: []string{"401 as jenkins"},
	}
	before, _ := json.Marshal(r)
	for format, want := range map[string][]string{
		"text": {"***-app\n", "  io.jenkins.plugins:jenkins-api  " + v1 + "  -> " + v2 + " (moved to io.jenkins.moved:jenkins-moved) (needs Maven 3.9.0) (needs Scala 3.3.1)",
			"(***-other failed)", "  io.jenkins.gradle  " + v1, "Warning: no answer for ***\n", "Error: 401 as ***\n"},
		"markdown": {`## \*\*\*-app` + "\n", "| io.jenkins.plugins:jenkins-api | library | " + v1 + " |", "| io.jenkins.gradle | plugin |", `Error: 401 as \*\*\*` + "\n"},
		"json": {`"group": "io.jenkins.plugins"`, `"artifact": "jenkins-api"`, `"version": "` + v1 + `"`, `"ivyModule": "jenkins-api/scala_2.12"`,
			`"patch": "` + v2 + `"`, `"artifact": "jenkins-moved"`, `"io.jenkins:jenkins-x_3"`, `"` + v2 + `": "3.9.0"`,
			`"module": "***-app"`, `"repositoryId": "***-repo"`, `"url": "https://repo.example/***/"`, `"401 as ***"`},
	} {
		var b strings.Builder
		if err := Write(&b, MarkCoordinates(r), format, Options{}); err != nil {
			t.Fatal(err)
		}
		out := redact.Values(b.String())
		if format == "json" {
			out = string(redact.JSON([]byte(b.String())))
		}
		out = redact.Shown(out)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: no %q in\n%s", format, w, out)
			}
		}
	}
	if after, _ := json.Marshal(r); string(after) != string(before) {
		t.Errorf("changed: %s", after)
	}
	empty := &check.Report{Results: []check.Result{}}
	if got := MarkCoordinates(empty); !reflect.DeepEqual(got, empty) {
		t.Errorf("%+v", got)
	}
}

// An exported model keeps such a user name in the IDs, URLs and content
// filters of its repositories too (#223), and in its folder and the files of
// its declarations (#227), not in its messages, nor in a folder with an @; any
// other secret stays masked there. The model given is left as it is.
func TestMarkExport(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	redact.Credentials("jenkins", "")
	repo := func(id string) model.Repository {
		return model.Repository{ID: id, URL: "https://repo.example/jenkins/", Content: &model.RepositoryContent{
			Include:   []model.ContentRule{{Group: "io.jenkins", Artifact: "jenkins-api"}},
			Exclude:   []model.ContentRule{{Group: `io\.jenkins\..*`, Match: model.MatchRegex}},
			Versioned: []model.ContentRule{{Group: "org.jenkins"}}}}
	}
	source := []model.Dependency{{Group: "io.jenkins", Artifact: "jenkins-lib", Version: "1", Source: &model.Source{File: "/home/jenkins/app/build.gradle", Line: 3}}}
	p := &model.Project{SchemaVersion: model.SchemaVersion, Tool: "gradle", Root: "/home/jenkins/my app", Modules: []model.Module{{Name: "app",
		Dependencies: source, CrossBuilds: []model.CrossBuild{{ScalaVersion: "3.3.7", Dependencies: source}},
		Repositories: []model.Repository{repo("jenkins-libs"), {ID: "plain", URL: "https://repo.example/m2/"}}, PluginRepositories: []model.Repository{repo("jenkins-plugins")}}}}
	before, _ := json.Marshal(p)
	marked, err := json.Marshal(MarkExport(p))
	if err != nil {
		t.Fatal(err)
	}
	if got := redact.Shown(string(redact.JSON(marked))); got != string(before) {
		t.Errorf("%s\nwant %s", got, before)
	}
	if after, _ := json.Marshal(p); string(after) != string(before) {
		t.Errorf("changed: %s", after)
	}
	redact.Credentials("T0ken-227", "")
	redact.Secret("sesame")
	for root, want := range map[string]string{"/home/jenkins/T0ken-227/app": "/home/jenkins/***/app", "/home/jenkins/sesame": "/home/jenkins/***",
		"/home/jenkins@corp/app":           "/home/***@corp/app",
		"/var/lib/jenkins/workspace/app@2": "/var/lib/jenkins/workspace/app@2", "/home/jenkins/sesame@2/app": "/home/jenkins/***@2/app",
		"https://jenkins@repo.example/jenkins": "https://***@repo.example/***", `C:\Users\jenkins\app`: `C:\Users\jenkins\app`} {
		q := *p
		q.Root = root
		marked, _ := json.Marshal(MarkExport(&q))
		var got model.Project
		if err := json.Unmarshal([]byte(redact.Shown(string(redact.JSON(marked)))), &got); err != nil || got.Root != want {
			t.Errorf("%s: %q, want %q (%v)", root, got.Root, want, err)
		}
	}
	p.Warnings = []string{"no answer for jenkins"}
	marked, _ = json.Marshal(MarkExport(p))
	if got := redact.Shown(string(redact.JSON(marked))); !strings.Contains(got, `"no answer for ***"`) {
		t.Error(got)
	}
}
