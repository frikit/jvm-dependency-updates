package mill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The embedded jar is built from the source next to it: a changed source
// needs scripts/build-mill-plugin.sh.
func TestPluginJarMatchesSource(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("assets", "MillRepositories.scala"))
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := os.ReadFile(filepath.Join("assets", "jvmup-mill.jar.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(src)
	if got := hex.EncodeToString(sum[:]); got != strings.TrimSpace(string(recorded)) {
		t.Errorf("assets/MillRepositories.scala changed since the jar was built; run scripts/build-mill-plugin.sh")
	}
	if len(pluginJar) < 4 || string(pluginJar[:2]) != "PK" {
		t.Errorf("the plugin jar is not a jar")
	}
	if v := pluginVersion(); !strings.HasPrefix(v, "0.0.0-") || len(v) != len("0.0.0-")+12 {
		t.Errorf("version %q", v)
	}
}

func TestCoursierRepositories(t *testing.T) {
	for _, tc := range []struct{ original, want string }{
		{"", "file:///r|ivy2Local|central"},
		{"  ", "file:///r|ivy2Local|central"},
		{"central|https://repo.example/m2", "file:///r|central|https://repo.example/m2"},
		// Coursier splits at whitespace when there is any.
		{"central https://repo.example/m2", "file:///r central https://repo.example/m2"},
		{"central\thttps://a|b", "file:///r central\thttps://a|b"},
	} {
		if got := coursierRepositories("file:///r", tc.original); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.original, got, tc.want)
		}
	}
}

func TestFileURL(t *testing.T) {
	for _, tc := range []struct{ path, goos, want string }{
		{"/tmp/jvmup-mill-1/repo", "linux", "file:///tmp/jvmup-mill-1/repo"},
		{"/Users/a b/repo", "darwin", "file:///Users/a%20b/repo"},
		{`C:\Users\John Doe\AppData\Local\Temp\jvmup-mill-1\repo`, "windows", "file:///C:/Users/John%20Doe/AppData/Local/Temp/jvmup-mill-1/repo"},
		{"/tmp/100%/repo", "linux", "file:///tmp/100%25/repo"},
	} {
		got := fileURL(tc.path, tc.goos)
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.path, got, tc.want)
		}
		if whitespace.MatchString(got) {
			t.Errorf("%s: whitespace in %q", tc.path, got)
		}
	}
}

func TestWithEnv(t *testing.T) {
	got := withEnv([]string{"A=1", "COURSIER_REPOSITORIES=x", "B=2", "JVMUP_MILL_CREDENTIALS=1"},
		[]string{"COURSIER_REPOSITORIES=y", "JVMUP_MILL_CREDENTIALS=0"})
	want := []string{"A=1", "B=2", "COURSIER_REPOSITORIES=y", "JVMUP_MILL_CREDENTIALS=0"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestWritePluginRepository(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	if err := writePluginRepository(root); err != nil {
		t.Fatal(err)
	}
	v := pluginVersion()
	base := filepath.Join(root, "jvmup", "jvmup-mill", v, "jvmup-mill-"+v)
	pom, err := os.ReadFile(base + ".pom")
	if err != nil || !strings.Contains(string(pom), "<version>"+v+"</version>") || strings.Contains(string(pom), "<dependencies>") {
		t.Errorf("pom %s, %v", pom, err)
	}
	if jar, err := os.ReadFile(base + ".jar"); err != nil || len(jar) != len(pluginJar) {
		t.Errorf("jar: %v", err)
	}
	// A file in the way fails.
	if err := writePluginRepository(filepath.Join(base+".pom", "x")); err == nil {
		t.Error("no error")
	}
}

func TestModelRepository(t *testing.T) {
	ivy := func(root string) pluginRepo { return pluginRepo{Type: "ivy", Pattern: root + ivyDefaultPattern} }
	for _, tc := range []struct {
		name string
		repo pluginRepo
		want model.Repository
		warn string
		ok   bool
	}{
		{"central", pluginRepo{Type: "maven", Root: "https://repo1.maven.org/maven2"}, model.MavenCentral, "", true},
		{"by host", pluginRepo{Type: "maven", Root: "https://Repo.Example.com:8443/m2"}, model.Repository{ID: "Repo.Example.com:8443", URL: "https://Repo.Example.com:8443/m2"}, "", true},
		{"userinfo dropped", pluginRepo{Type: "maven", Root: "https://u:pw@repo.example/m2"}, model.Repository{ID: "repo.example", URL: "https://repo.example/m2"}, "", true},
		{"local maven", pluginRepo{Type: "maven", Root: "file:///home/me/.m2/repository"}, model.Repository{ID: "file:///home/me/.m2/repository", URL: "file:///home/me/.m2/repository"}, "", true},
		{"refused", pluginRepo{Type: "maven", Root: "https://u:p/w@repo.example/m2"}, model.Repository{}, "repository https://repo.example/m2 is not searched: a password", false},
		{"remote ivy", ivy("https://ivy.example/"), model.Repository{ID: "ivy.example", URL: "https://ivy.example/", Layout: "ivy"}, "", true},
		{"ivy2Local", ivy("file:/home/me/.ivy2/local/"), model.Repository{}, "", false},
		{"ivy layout", pluginRepo{Type: "ivy", Pattern: "https://ivy.example/[organisation]/[module]/[revision]/[artifact].[ext]"}, model.Repository{},
			"the Mill Ivy repository https://ivy.example/[organisation]/[module]/[revision]/[artifact].[ext] has a layout jvmup does not read; it is not searched", false},
		{"ivy metadata pattern", pluginRepo{Type: "ivy", Pattern: "https://ivy.example/" + ivyDefaultPattern, MetadataPattern: "https://ivy.example/[module]/ivy.xml"}, model.Repository{},
			"the Mill Ivy repository https://ivy.example/" + ivyDefaultPattern + " has a layout jvmup does not read; it is not searched", false},
		{"ivy refused", ivy("https://u:p/w@ivy.example/"), model.Repository{}, "repository https://ivy.example/ is not searched", false},
		{"ivy other scheme", ivy("s3://bucket/"), model.Repository{}, "the Mill Ivy repository s3://bucket/ is not searched", false},
		{"other", pluginRepo{Type: "other", Class: "coursier.LocalRepositories$Dangerous"}, model.Repository{},
			"a Mill module resolves from a repository of type coursier.LocalRepositories$Dangerous, which jvmup does not search", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, w, ok := modelRepository(tc.repo)
			if got != tc.want || ok != tc.ok || !strings.HasPrefix(w, tc.warn) || (tc.warn == "") != (w == "") {
				t.Errorf("got %+v %q %v, want %+v %q %v", got, w, ok, tc.want, tc.warn, tc.ok)
			}
			if strings.Contains(w, "pw") || strings.Contains(w, "p/w") {
				t.Errorf("warning quotes a password: %s", w)
			}
		})
	}
}

func TestResolvedModules(t *testing.T) {
	out := &pluginOutput{Modules: []pluginModule{
		{Name: "", Exact: true, Repositories: []pluginRepo{
			{Type: "ivy", Pattern: "file:/home/me/.ivy2/local/" + ivyDefaultPattern},
			{Type: "maven", Root: "https://repo1.maven.org/maven2"},
			{Type: "maven", Root: "http://127.0.0.1:8081", Auth: &pluginAuth{User: "u", Password: "pw-1"}},
			{Type: "maven", Root: "https://repo1.maven.org/maven2/"},
		}},
		{Name: "tok", Exact: true, Repositories: []pluginRepo{
			{Type: "maven", Root: "https://tok.example/m2", Auth: &pluginAuth{Headers: [][2]string{{"Private-Token", "tok-1"}}}},
			{Type: "maven", Root: "file:///m2", Auth: &pluginAuth{User: "u", Password: "pw-2"}},
			{Type: "maven", Root: "https://plain.example/m2", Auth: &pluginAuth{}},
		}},
		{Name: "old", Exact: false, Repositories: []pluginRepo{{Type: "maven", Root: "https://repo1.maven.org/maven2"}}},
		{Name: "bad", Error: "java.lang.Exception: https://u:err-pw@repo.example/ is down"},
	}}
	got, warnings := resolvedModules(out)
	root := got[rootModule]
	if !root.exact || !reflect.DeepEqual(root.repos, []model.Repository{model.MavenCentral, {ID: "127.0.0.1:8081", URL: "http://127.0.0.1:8081"}}) {
		t.Errorf("root %+v", root)
	}
	wantCreds := []repoCredential{{id: "central"}, {id: "127.0.0.1:8081", cred: &model.Credential{RepositoryID: "127.0.0.1:8081", Host: "127.0.0.1:8081", Username: "u", Password: "pw-1",
		Source: "the credentials of the repository in the repositoriesTask of Mill module (root)"}}, {id: "central"}}
	if !reflect.DeepEqual(root.creds, wantCreds) {
		t.Errorf("root credentials %v", root.creds)
	}
	tok := got["tok"]
	if len(tok.creds) != 2 || tok.creds[0].cred == nil || !reflect.DeepEqual(tok.creds[0].cred.Headers, map[string]string{"Private-Token": "tok-1"}) ||
		tok.creds[0].cred.Username != "" || tok.creds[1].cred != nil {
		t.Errorf("tok credentials %v", tok.creds)
	}
	if old := got["old"]; old.exact || len(old.repos) != 1 {
		t.Errorf("old %+v", old)
	}
	if _, ok := got["bad"]; ok {
		t.Error("a failed module is in the result")
	}
	wantWarnings := []string{
		"could not evaluate repositoriesTask of Mill module bad, so its repositories task is used: java.lang.Exception: https://repo.example/ is down",
		"could not read exactly the repositories of Mill modules old (their repositoriesTask changes coursier's default repositories), so their repositories task is used: repositories added in repositoriesTask are not searched",
	}
	if !reflect.DeepEqual(warnings, wantWarnings) {
		t.Errorf("warnings\n got %q\nwant %q", warnings, wantWarnings)
	}
	_, warnings = resolvedModules(&pluginOutput{DefaultsError: "NoClassDefFoundError", Modules: []pluginModule{{Name: "a"}, {Name: "b"}}})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "Mill modules a, b (this Mill's coursier cannot tell its default repositories apart from jvmup's; setting COURSIER_REPOSITORIES avoids this)") {
		t.Errorf("warnings %q", warnings)
	}
}

// The export against a fake Mill whose plugin reports repositories added in
// repositoriesTask, with an Authentication: the model lists them, the
// credentials go to the check only, and nothing secret is printed.
func TestExtractWithPlugin(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n// def repositoriesTask = ...\n"})
	plugin := `{"defaultsError":"","modules":[
	  {"name":"app","exact":true,"repositories":[{"type":"maven","root":"https://repo1.maven.org/maven2"},
	    {"type":"maven","root":"https://corp.example/m2","auth":{"user":"reader","password":"pw-7f3e","headers":[],"realm":""}},
	    {"type":"maven","root":"https://tok.example/m2","auth":{"user":"","password":"","headers":[["Private-Token","tok-9c1d"]],"realm":""}}]},
	  {"name":"app.test","exact":true,"repositories":[{"type":"maven","root":"https://repo1.maven.org/maven2"},
	    {"type":"maven","root":"https://corp.example/m2","auth":{"user":"reader","password":"pw-7f3e","headers":[],"realm":""}}]},
	  {"name":"lib","exact":false,"repositories":[{"type":"maven","root":"https://lib.example/m2","auth":{"user":"u","password":"lib-pw","headers":[],"realm":""}}]}]}`
	answers := map[string]string{
		"resolve": "app.mvnDeps\napp.repositories\napp.test.mvnDeps\nlib.mvnDeps\nlib.repositories\n",
		"show":    `{"app.mvnDeps":["g:a:1"],"app.repositories":["https://u:url-pw@corp.example/m2/"],"app.test.mvnDeps":["g:t:1"],"lib.mvnDeps":["g:l:1"],"lib.repositories":["https://u:lib-pw@lib.example/m2/"]}`,
		"meta":    `{}`,
		"plugin":  plugin,
	}
	bin, _ := scripted(t, answers)
	t.Setenv("COURSIER_REPOSITORIES", "")
	t.Setenv(envCredentials, "1")
	var log strings.Builder
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	repos := map[string][]string{}
	for _, m := range p.Modules {
		for _, r := range m.Repositories {
			repos[m.Name] = append(repos[m.Name], r.ID+"="+r.URL)
		}
	}
	wantRepos := map[string][]string{
		"app":        {"central=https://repo1.maven.org/maven2/", "corp.example=https://corp.example/m2", "tok.example=https://tok.example/m2"},
		"app.test":   {"central=https://repo1.maven.org/maven2/", "corp.example=https://corp.example/m2"},
		"lib":        {"central=https://repo1.maven.org/maven2/", "lib.example=https://lib.example/m2/"},
		"mill-build": {"central=https://repo1.maven.org/maven2/"},
	}
	if !reflect.DeepEqual(repos, wantRepos) {
		t.Errorf("repositories\n got %v\nwant %v", repos, wantRepos)
	}
	// Coursier turns a URL's credentials into an Authentication: for app
	// the plugin's win over the repositories task's URL. lib keeps its
	// repositories task, but its credentials hold.
	wantCreds := []model.Credential{
		{RepositoryID: "corp.example", Host: "corp.example", Username: "reader", Password: "pw-7f3e", Source: "the credentials of the repository in the repositoriesTask of Mill module app"},
		{RepositoryID: "tok.example", Host: "tok.example", Headers: map[string]string{"Private-Token": "tok-9c1d"}, Source: "the credentials of the repository in the repositoriesTask of Mill module app"},
		{RepositoryID: "lib.example", Host: "lib.example", Username: "u", Password: "lib-pw", Source: "the credentials of the repository in the repositoriesTask of Mill module lib"},
	}
	if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, wantCreds) {
		if p.Build != nil {
			for _, c := range p.Build.Credentials {
				t.Logf("%s %s %s %v %s", c.RepositoryID, c.Host, c.Username, c.Headers, c.Source)
			}
		}
		t.Errorf("credentials %v", p.Build)
	}
	wantWarnings := []string{"could not read exactly the repositories of Mill modules lib (their repositoriesTask changes coursier's default repositories), so their repositories task is used: repositories added in repositoriesTask are not searched"}
	if !reflect.DeepEqual(p.Warnings, wantWarnings) {
		t.Errorf("warnings %q", p.Warnings)
	}
	exported, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	text := string(exported) + log.String() + fmt.Sprintf("%v %+v %#v", p, p, p.Build) + strings.Join(p.Warnings, "\n")
	for _, secret := range []string{"pw-7f3e", "tok-9c1d", "url-pw", "lib-pw"} {
		if strings.Contains(text, secret) {
			t.Errorf("%s is in the output", secret)
		}
	}
	env := readFile(t, filepath.Join(os.Getenv("JVMUP_FAKE_DIR"), "plugin-env"))
	if !strings.Contains(env, "COURSIER_REPOSITORIES=file:///") || !strings.Contains(env, "|ivy2Local|central\n") ||
		!strings.Contains(env, envOriginal+"=\n") || !strings.Contains(env, envCredentials+"=1") {
		t.Errorf("plugin environment %s", env)
	}

	// jvmup export: the same repositories, no credentials asked for or kept.
	t.Setenv("COURSIER_REPOSITORIES", "central https://env.example/m2")
	skipped, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	if skipped.Build != nil || !reflect.DeepEqual(skipped.Modules, p.Modules) {
		t.Errorf("SkipBuildConfig: build %v, modules %+v", skipped.Build, skipped.Modules)
	}
	env = readFile(t, filepath.Join(os.Getenv("JVMUP_FAKE_DIR"), "plugin-env"))
	if !strings.Contains(env, " central https://env.example/m2\n") || !strings.Contains(env, envOriginal+"=central https://env.example/m2\n") ||
		!strings.Contains(env, envCredentials+"=0") {
		t.Errorf("plugin environment %s", env)
	}
}

// A build without dependencies does not start the plugin.
func TestExtractWithoutModulesSkipsPlugin(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, calls := scripted(t, map[string]string{"resolve": "compile\n", "meta": `{}`})
	if _, err := (Extractor{}).Extract(context.Background(), dir, extract.Options{Command: bin}); err != nil {
		t.Fatal(err)
	}
	for _, c := range callsOf(t, calls) {
		if strings.Contains(c, "--import") {
			t.Errorf("plugin run: %s", c)
		}
	}
}

// The plugin's failure is reported with its output, but without the
// credentials that quoted; output that is not the plugin's JSON is an error.
func TestResolvedRepositoriesErrors(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ plugin, prefix, contains string }{
		{"ERROR", "mill --no-daemon --ticker false --import mvn:jvmup:jvmup-mill:", "Cannot resolve external module jvmup.MillRepositories https://repo.example/"},
		{"not json", "jvmup's Mill plugin wrote no repositories: ", ""},
	} {
		bin, _ := scripted(t, map[string]string{"plugin": tc.plugin})
		_, err := resolvedRepositories(context.Background(), dir, bin, nil, true)
		if err == nil || !strings.HasPrefix(err.Error(), tc.prefix) || !strings.Contains(err.Error(), tc.contains) || strings.Contains(err.Error(), "hidden-pw") {
			t.Errorf("%s: error %v", tc.plugin, err)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

// A module the plugin does not report keeps its repositories task, with a
// warning; one whose repositoriesTask failed has its own warning only.
func TestExtractModuleMissingFromPlugin(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{
		"resolve": "app.mvnDeps\nlib.mvnDeps\nbad.mvnDeps\nmvnDeps\n",
		"show":    `{"app.mvnDeps":["g:a:1"],"lib.mvnDeps":["g:l:1"],"bad.mvnDeps":["g:b:1"],"mvnDeps":["g:r:1"]}`,
		"meta":    `{}`,
		"plugin": `{"modules":[{"name":"","exact":true,"repositories":[{"type":"maven","root":"https://root.example/m2"}]},
		  {"name":"app","exact":true,"repositories":[{"type":"maven","root":"https://app.example/m2"}]},{"name":"bad","error":"boom"}]}`,
	})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, SkipBuildConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"could not evaluate repositoriesTask of Mill module bad, so its repositories task is used: boom",
		"jvmup's Mill plugin did not report the repositories of modules lib, so their repositories task is used: repositories added in repositoriesTask are not searched",
	}
	if !reflect.DeepEqual(p.Warnings, want) {
		t.Errorf("warnings %q", p.Warnings)
	}
	for _, m := range p.Modules {
		if m.Name == rootModule && m.Repositories[0].ID != "root.example" || m.Name == "lib" && m.Repositories[0] != model.MavenCentral {
			t.Errorf("%s: %v", m.Name, m.Repositories)
		}
	}
}
