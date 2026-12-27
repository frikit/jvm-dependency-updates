package mill

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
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
	for name, data := range map[string][]byte{"MillRepositories.scala": src, "jvmup-mill.jar": pluginJar} {
		if want := fmt.Sprintf("%x  %s", sha256.Sum256(data), name); !slices.Contains(strings.Split(strings.ReplaceAll(string(recorded), "\r\n", "\n"), "\n"), want) {
			t.Errorf("assets/%s is not the one recorded when the jar was built; run scripts/build-mill-plugin.sh", name)
		}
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
	// ivy is an Ivy repository as the plugin reports it: its pattern and
	// the folder coursier lists for revisions.
	ivy := func(pattern, listing string) pluginRepo {
		return pluginRepo{Type: "ivy", Pattern: pattern, Listing: listing}
	}
	const sbtStyle = "[organisation]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)[revision]/[type]s/[artifact](-[classifier]).[ext]"
	for _, tc := range []struct {
		name  string
		repo  pluginRepo
		want  model.Repository
		label string
		warn  string
		ok    bool
	}{
		{"central", pluginRepo{Type: "maven", Root: "https://repo1.maven.org/maven2"}, model.MavenCentral, "", "", true},
		{"by host", pluginRepo{Type: "maven", Root: "https://Repo.Example.com:8443/m2"}, model.Repository{ID: "Repo.Example.com:8443", URL: "https://Repo.Example.com:8443/m2"}, "", "", true},
		{"userinfo dropped", pluginRepo{Type: "maven", Root: "https://u:pw@repo.example/m2"}, model.Repository{ID: "repo.example", URL: "https://repo.example/m2"}, "", "", true},
		{"local maven", pluginRepo{Type: "maven", Root: "file:///home/me/.m2/repository"}, model.Repository{ID: "file:///home/me/.m2/repository", URL: "file:///home/me/.m2/repository"}, "", "", true},
		{"local maven on Windows", pluginRepo{Type: "maven", Root: "file:/C:/Users/me/.m2/repository"}, model.Repository{ID: "file:/C:/Users/me/.m2/repository", URL: "file:/C:/Users/me/.m2/repository"}, "", "", true},
		{"refused", pluginRepo{Type: "maven", Root: "https://u:p/w@repo.example/m2"}, model.Repository{}, "https://repo.example/m2", "repository https://repo.example/m2 is not searched: a password", false},
		{"s3", pluginRepo{Type: "maven", Root: "s3://u:pw@bucket/m2"}, model.Repository{}, "s3://bucket/m2",
			"the Mill repository s3://bucket/m2 uses a URL scheme jvmup cannot fetch; it is not searched", false},
		{"sbt-style ivy", ivy("https://ivy.example/"+sbtStyle, "https://ivy.example/\x01o/\x01m/"), model.Repository{ID: "ivy.example", URL: "https://ivy.example/", Layout: "ivy"}, "", "", true},
		{"ivy with another file layout", ivy("https://ivy.example/r/[organisation]/[module]/[revision]/[artifact]-[revision].[ext]", "https://ivy.example/r/\x01o/\x01m/"),
			model.Repository{ID: "ivy.example", URL: "https://ivy.example/r/", Layout: "ivy"}, "", "", true},
		{"ivy orgPath", ivy("https://ivy.example/r/[orgPath]/[module]/[revision]/[artifact]-[revision].[ext]", "https://ivy.example/r/\x01p/\x01m/"),
			model.Repository{ID: "ivy.example", URL: "https://ivy.example/r/", Layout: model.LayoutIvyOrgPath}, "", "", true},
		{"ivy2Local", ivy("file:/home/me/.ivy2/local/"+sbtStyle, "file:/home/me/.ivy2/local/\x01o/\x01m/"), model.Repository{}, "", "", false},
		{"local ivy, other layout", ivy("file:///C:/ivy/[module]/[revision]/x.[ext]", ""), model.Repository{}, "", "", false},
		{"ivy, no listing", ivy("https://ivy.example/[organisation]/[module]/v[revision]/[artifact].[ext]", ""), model.Repository{},
			"https://ivy.example/[organisation]/[module]/v[revision]/[artifact].[ext]",
			"the Mill Ivy repository https://ivy.example/[organisation]/[module]/v[revision]/[artifact].[ext] has no folder of revisions coursier can list", false},
		{"ivy, module first", ivy("https://ivy.example/[module]/[organisation]/[revision]/[artifact].[ext]", "https://ivy.example/\x01m/\x01o/"), model.Repository{},
			"https://ivy.example/[module]/[organisation]/[revision]/[artifact].[ext]",
			"the Mill Ivy repository https://ivy.example/[module]/[organisation]/[revision]/[artifact].[ext] has a layout jvmup does not read", false},
		{"ivy, organisation in the root", ivy("https://ivy.example/[organisation]/x/[organisation]/[module]/[revision]/a.jar", "https://ivy.example/\x01o/x/\x01o/\x01m/"), model.Repository{},
			"https://ivy.example/[organisation]/x/[organisation]/[module]/[revision]/a.jar", "the Mill Ivy repository https://ivy.example/[organisation]/x/", false},
		{"ivy refused", ivy("https://u:p/w@ivy.example/"+sbtStyle, "https://u:p/w@ivy.example/\x01o/\x01m/"), model.Repository{}, "https://ivy.example/" + sbtStyle, "repository https://ivy.example/ is not searched", false},
		{"ivy other scheme", ivy("s3://bucket/"+sbtStyle, "s3://bucket/\x01o/\x01m/"), model.Repository{}, "s3://bucket/" + sbtStyle,
			"the Mill Ivy repository s3://bucket/" + sbtStyle + " uses a URL scheme jvmup cannot fetch", false},
		{"other", pluginRepo{Type: "other", Class: "coursier.LocalRepositories$Dangerous"}, model.Repository{}, "a repository of type coursier.LocalRepositories$Dangerous",
			"Mill resolves from a repository of type coursier.LocalRepositories$Dangerous, which jvmup does not search", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, label, w, ok := modelRepository(tc.repo)
			if got != tc.want || ok != tc.ok || label != tc.label || !strings.HasPrefix(w, tc.warn) || (tc.warn == "") != (w == "") {
				t.Errorf("got %+v %q %q %v, want %+v %q %q %v", got, label, w, ok, tc.want, tc.label, tc.warn, tc.ok)
			}
			if strings.Contains(w+label, "pw") || strings.Contains(w+label, "p/w") {
				t.Errorf("warning quotes a password: %s", w)
			}
		})
	}
}

func TestResolvedModules(t *testing.T) {
	out := &pluginOutput{Modules: []pluginModule{
		{Name: "", Exact: true, Repositories: []pluginRepo{
			{Type: "ivy", Pattern: "file:/home/me/.ivy2/local/[organisation]/[module]/[revision]/[type]s/[artifact].[ext]", Listing: "file:/home/me/.ivy2/local/\x01o/\x01m/"},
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
	wantCreds := []repoCredential{{id: "central"}, {id: "127.0.0.1:8081", cred: &model.Credential{RepositoryID: "127.0.0.1:8081", Host: "127.0.0.1:8081", Username: "u", Password: "pw-1", CoursierRedirects: true,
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
	  {"name":"lib","exact":false,"repositories":[{"type":"maven","root":"https://lib.example/m2","auth":{"user":"u","password":"lib-pw","headers":[],"realm":""}}]}],
	  "properties":{"https.proxyHost":"proxy.example","https.proxyPassword":"proxy-pw","java.home":"/jdk","jdk.http.auth.tunneling.disabledSchemes":"","file.encoding":"UTF-8"}}`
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
		"app":      {"central=https://repo1.maven.org/maven2/", "corp.example=https://corp.example/m2", "tok.example=https://tok.example/m2"},
		"app.test": {"central=https://repo1.maven.org/maven2/", "corp.example=https://corp.example/m2"},
		"lib":      {"central=https://repo1.maven.org/maven2/", "lib.example=https://lib.example/m2/"},
		"mill":     {"central=https://repo1.maven.org/maven2/"},
	}
	if !reflect.DeepEqual(repos, wantRepos) {
		t.Errorf("repositories\n got %v\nwant %v", repos, wantRepos)
	}
	// Coursier turns a URL's credentials into an Authentication: for app
	// the plugin's win over the repositories task's URL. lib keeps its
	// repositories task, but its credentials hold.
	wantCreds := []model.Credential{
		{RepositoryID: "corp.example", Host: "corp.example", Username: "reader", Password: "pw-7f3e", CoursierRedirects: true, Source: "the credentials of the repository in the repositoriesTask of Mill module app"},
		{RepositoryID: "tok.example", Host: "tok.example", Headers: map[string]string{"Private-Token": "tok-9c1d"}, CoursierRedirects: true, Source: "the credentials of the repository in the repositoriesTask of Mill module app"},
		{RepositoryID: "lib.example", Host: "lib.example", Username: "u", Password: "lib-pw", CoursierRedirects: true, Source: "the credentials of the repository in the repositoriesTask of Mill module lib"},
	}
	if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, wantCreds) {
		if p.Build != nil {
			for _, c := range p.Build.Credentials {
				t.Logf("%s %s %s %v %s", c.RepositoryID, c.Host, c.Username, c.Headers, c.Source)
			}
		}
		t.Errorf("credentials %v", p.Build)
	}
	// The proxy settings of Mill's JVM, java.home for its net.properties.
	if want := (model.JVMProperties{"https.proxyHost": "proxy.example", "https.proxyPassword": "proxy-pw", "java.home": "/jdk", "jdk.http.auth.tunneling.disabledSchemes": ""}); p.Build == nil || !reflect.DeepEqual(p.Build.ProxyProperties, want) {
		t.Errorf("proxy properties %#v", p.Build)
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
	for _, secret := range []string{"pw-7f3e", "tok-9c1d", "url-pw", "lib-pw", "proxy-pw"} {
		if strings.Contains(text, secret) {
			t.Errorf("%s is in the output", secret)
		}
	}
	env := readFile(t, filepath.Join(os.Getenv("JVMUP_FAKE_DIR"), "plugin-env"))
	if !strings.Contains(env, "COURSIER_REPOSITORIES=file:///") || !strings.Contains(env, "|ivy2Local|central\n") ||
		!strings.Contains(env, envOriginal+"=\n") || !strings.Contains(env, envCredentials+"=1") ||
		!strings.Contains(env, envProperties+"="+strings.Join(propertyKeys, ",")) {
		t.Errorf("plugin environment %s", env)
	}

	// jvmup export: the same repositories; the credentials are asked for,
	// to mask them in Mill's output, but not kept.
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
		!strings.Contains(env, envCredentials+"=1") || !strings.Contains(env, envProperties+"="+strings.Join(propertyKeys, ",")) {
		t.Errorf("plugin environment %s", env)
	}
}

// A build without dependencies, a pinned Mill version or a scalafmt
// version does not start the plugin.
func TestExtractWithoutModulesSkipsPlugin(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"build.mill": "package build\n"})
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
		_, err := resolvedRepositories(context.Background(), dir, bin, "1.4.1", nil, nil, false, nil)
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
	incomplete := map[string]string{rootModule: "", "app": "", "lib": reasonNotReported, "bad": reasonFailed}
	for _, m := range p.Modules {
		if m.Name == rootModule && m.Repositories[0].ID != "root.example" || m.Name == "lib" && m.Repositories[0] != model.MavenCentral {
			t.Errorf("%s: %v", m.Name, m.Repositories)
		}
		if want, ok := incomplete[m.Name]; ok && m.RepositoriesIncomplete != want {
			t.Errorf("%s: repositories incomplete %q, want %q", m.Name, m.RepositoriesIncomplete, want)
		}
	}
}

// Repositories jvmup does not search, inexact lists and the meta-build:
// what is searched, the reason left for rows the others lack, the
// warnings, and credentials held back as coursier holds them.
func TestExtractIncompleteRepositories(t *testing.T) {
	const other = `{"type":"other","class":"example.S3Repository"}`
	app := `{"name":"app","exact":true,"repositories":[{"type":"maven","root":"https://repo1.maven.org/maven2"},` + other + `,
	  {"type":"maven","root":"https://realm.example/m2","auth":{"user":"u","password":"realm-pw","headers":[],"realm":"Corp","optional":false}},
	  {"type":"maven","root":"https://opt.example/m2","auth":{"user":"u","password":"opt-pw","headers":[],"realm":"","optional":true}}]}`
	lib := `{"name":"lib","exact":false,"repositories":[` + other + `]}`
	for _, tc := range []struct {
		name, meta string
		files      map[string]string
		metaRepos  []model.Repository
		incomplete string
		warning    string
	}{
		{"meta exact", `{"name":"mill-build","exact":true,"repositories":[{"type":"maven","root":"https://plugins.example/m2"},{"type":"maven","root":"https://repo1.maven.org/maven2"}]}`, nil,
			[]model.Repository{{ID: "plugins.example", URL: "https://plugins.example/m2"}, model.MavenCentral}, "", ""},
		{"meta skips a repository", `{"name":"mill-build","exact":true,"repositories":[` + other + `,{"type":"maven","root":"https://repo1.maven.org/maven2"}]}`, nil,
			[]model.Repository{model.MavenCentral}, "the module also resolves from a repository of type example.S3Repository, which jvmup does not search", ""},
		{"meta inexact", `{"name":"mill-build","exact":false,"repositories":[{"type":"maven","root":"https://plugins.example/m2"}]}`, nil,
			[]model.Repository{model.MavenCentral, {ID: "header.example", URL: "https://header.example/m2"}}, reasonInexact,
			"could not read exactly the repositories of Mill modules lib, mill-build ("},
		{"meta failed", `{"name":"mill-build","error":"boom"}`, nil,
			[]model.Repository{model.MavenCentral, {ID: "header.example", URL: "https://header.example/m2"}}, reasonFailed,
			"could not evaluate repositoriesTask of Mill module mill-build, so its repositories task is used: boom"},
		{"meta-build overrides repositoriesTask", `{"name":"mill-build","exact":true,"repositories":[{"type":"maven","root":"https://plugins.example/m2"}]}`,
			map[string]string{"mill-build/build.mill": "package build\nobject `package` extends MillBuildRootModule {\n  def repositoriesTask = Task.Anon { Nil }\n}\n"},
			[]model.Repository{model.MavenCentral, {ID: "header.example", URL: "https://header.example/m2"}}, reasonInexact,
			"mill-build/build.mill overrides repositoriesTask of the Mill meta-build, so its repositories task is used"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
			writeFiles(t, dir, tc.files)
			bin, _ := scripted(t, map[string]string{
				"resolve": "app.mvnDeps\nlib.mvnDeps\n",
				"show":    `{"app.mvnDeps":["g:a:1"],"lib.mvnDeps":["g:l:1"]}`,
				"meta":    `{"mvnDeps":["com.example::plug::1.0"],"repositories":["https://header.example/m2"]}`,
				"plugin":  `{"modules":[` + app + `,` + lib + `],"meta":` + tc.meta + `}`,
			})
			var log strings.Builder
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin, Log: &log})
			if err != nil {
				t.Fatal(err)
			}
			byName := map[string]model.Module{}
			for _, m := range p.Modules {
				byName[m.Name] = m
			}
			if m := byName["app"]; !reflect.DeepEqual(m.Repositories, []model.Repository{model.MavenCentral, {ID: "realm.example", URL: "https://realm.example/m2"}, {ID: "opt.example", URL: "https://opt.example/m2"}}) ||
				m.RepositoriesIncomplete != "the module also resolves from a repository of type example.S3Repository, which jvmup does not search" {
				t.Errorf("app %+v", m)
			}
			if m := byName["lib"]; !reflect.DeepEqual(m.Repositories, []model.Repository{model.MavenCentral}) || m.RepositoriesIncomplete != reasonInexact {
				t.Errorf("lib %+v", m)
			}
			if m := byName["mill-build"]; !reflect.DeepEqual(m.Repositories, tc.metaRepos) || m.RepositoriesIncomplete != tc.incomplete {
				t.Errorf("mill-build %+v", m)
			}
			warnings := strings.Join(p.Warnings, "\n")
			skipped := "Mill resolves from a repository of type example.S3Repository, which jvmup does not search (Mill modules app, lib"
			if !strings.Contains(warnings, skipped) || !strings.Contains(warnings, tc.warning) {
				t.Errorf("warnings %q", p.Warnings)
			}
			wantCreds := []model.Credential{
				{RepositoryID: "realm.example", Host: "realm.example", Username: "u", Password: "realm-pw", Realm: "Corp", CoursierRedirects: true,
					Source: "the credentials of the repository in the repositoriesTask of Mill module app"},
				{RepositoryID: "opt.example", Host: "opt.example", Username: "u", Password: "opt-pw", Optional: true, CoursierRedirects: true,
					Source: "the credentials of the repository in the repositoriesTask of Mill module app"},
			}
			if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, wantCreds) {
				t.Errorf("credentials %v", p.Build)
			}
			exported, _ := json.Marshal(p)
			text := string(exported) + log.String() + fmt.Sprintf("%v %+v %#v", p, p, p.Build) + warnings
			for _, secret := range []string{"realm-pw", "opt-pw"} {
				if strings.Contains(text, secret) {
					t.Errorf("%s is in the output", secret)
				}
			}
		})
	}
}

// Mill 1.0.x cannot show the meta-build's tasks that the build header sets
// (--meta-level 1 showNamed fails reading out/mill-build/mvnDeps.json), so
// the header is read instead, as Mill reads it.
func TestBuildHeaderFallback(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.0.0\n", "build.mill": `//| mill-version: 1.0.0
//| repositories:
//| - https://u:hdr-pw@plugins.example/m2/
//| - $PWD_URI/local-repo
//| mvnDeps: ["com.example::plug_mill$MILL_BIN_PLATFORM:1.0", "com.example::other::2.0"] # a comment
package build
object app extends JavaModule
`})
	bin, _ := scripted(t, map[string]string{"resolve": "app.mvnDeps\n", "show": `{"app.mvnDeps":["g:a:1"]}`})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 0 {
		t.Errorf("warnings %q", p.Warnings)
	}
	meta := p.Modules[len(p.Modules)-2]
	want := []string{
		"mill-build: com.example:plug_mill1_3:1.0:build plugin",
		"mill-build: com.example:other_mill1_3:2.0:build plugin",
	}
	if got := summarize(&model.Project{Modules: []model.Module{meta}}); !reflect.DeepEqual(got, want) {
		t.Errorf("meta-build %q", got)
	}
	env := readFile(t, filepath.Join(os.Getenv("JVMUP_FAKE_DIR"), "plugin-env"))
	abs, _ := filepath.Abs(dir)
	pwdURI := fileURL(abs, runtime.GOOS) + "/"
	if !strings.Contains(env, envMeta+"=1\n") || !strings.Contains(env, envMetaRepos+"=https://u:hdr-pw@plugins.example/m2/\n"+pwdURI+"/local-repo\n") {
		t.Errorf("plugin environment %s", env)
	}
	if meta.Repositories[0].ID != "plugins.example" || p.Build == nil || len(p.Build.Credentials) != 1 || p.Build.Credentials[0].Password != "hdr-pw" {
		t.Errorf("meta-build repositories %v, build %v", meta.Repositories, p.Build)
	}
	exported, _ := json.Marshal(p)
	if strings.Contains(string(exported)+strings.Join(p.Warnings, "\n"), "hdr-pw") {
		t.Error("the header's password is in the model")
	}
}

func TestHeaderMetaBuild(t *testing.T) {
	t.Setenv("JVMUP_T_USER", "u")
	t.Setenv("JVMUP_T_PW", "p")
	t.Setenv("MILL_VERSION", "from-env")
	t.Setenv("JVMUP_T_ESC", `a\$b$2`)
	t.Setenv("JVMUP_T_BAD", "x$y")
	os.Unsetenv("JVMUP_T_UNSET")
	t.Setenv("WORKSPACE", "")
	os.Unsetenv("WORKSPACE")
	for _, tc := range []struct {
		name, header string
		files        map[string]string
		want         string // JSON of the values, "" for none
	}{
		{"none", "package build\n", nil, ""},
		{"mill-version only", "//| mill-version: 1.0.0\npackage build\n", nil, ""},
		{"flow lists", "//| mvnDeps: [\"a::b::1\"]\n//| repositories: [\"https://r.example/\"]\npackage build\n", nil,
			`{"mvnDeps":["a::b::1"],"repositories":["https://r.example/"]}`},
		{"CRLF and block list", "//| repositories:\r\n//|   - https://r.example/\r\npackage build\r\n", nil, `{"mvnDeps":null,"repositories":["https://r.example/"]}`},
		{"header ends at the first other line", "//| mill-version: 1.0.0\n\n//| mvnDeps: [\"a::b::1\"]\n", nil, ""},
		{"not a list", "//| mvnDeps: a::b::1\n", nil, ""},
		{"not YAML", "//| mvnDeps: [\n", nil, ""},
		{"mill-build folder", "//| mvnDeps: [\"a::b::1\"]\n", map[string]string{"mill-build/build.mill": "package build\n"}, ""},
		// Variables as Mill puts them in: the environment, its own over it,
		// $$ for $; one that is not set fails Mill, and the header is not used.
		{"variables", "//| repositories: [\"https://${JVMUP_T_USER}:$JVMUP_T_PW@r.example/$MILL_VERSION/$$x\"]\n", nil,
			`{"mvnDeps":null,"repositories":["https://u:p@r.example/1.0.0/$x"]}`},
		{"unset variable", "//| repositories: [\"https://${JVMUP_T_UNSET}@r.example/\"]\n", nil, ""},
		// A value goes in through Java's appendReplacement: \x is x, $1 a
		// group of the match; a $ that names no group fails Mill (#117).
		{"escaped value", "//| repositories: [\"https://r.example/$JVMUP_T_ESC\"]\n", nil,
			`{"mvnDeps":null,"repositories":["https://r.example/a$bJVMUP_T_ESC"]}`},
		{"value Java rejects", "//| repositories: [\"https://r.example/$JVMUP_T_BAD\"]\n", nil, ""},
		// Mill 1.0.x's header has no WORKSPACE of its own (#117).
		{"WORKSPACE", "//| repositories: [\"file://${WORKSPACE}/repo\"]\n", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"build.mill": tc.header})
			writeFiles(t, dir, tc.files)
			got, ok := headerMetaBuild(dir, filepath.Join(dir, "build.mill"), "1.0.0")
			text := ""
			if ok {
				b, _ := json.Marshal(got)
				text = string(b)
			}
			if text != tc.want {
				t.Errorf("got %s, want %s", text, tc.want)
			}
		})
	}
	if _, ok := headerMetaBuild(t.TempDir(), "", "1.0.0"); ok {
		t.Error("no build file")
	}
	// The version of the Mill that runs is unknown: a value that names it
	// is not read, with the environment's MILL_VERSION or with "" (#117).
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"build.mill": "//| repositories: [\"https://r.example/$MILL_VERSION/\"]\n"})
	if got, ok := headerMetaBuild(dir, filepath.Join(dir, "build.mill"), ""); ok {
		t.Errorf("unknown MILL_VERSION: %s", got)
	}
}

// The redirect options of a coursier Authentication travel with its
// credentials; coursier drops them on any redirect unless passOnRedirect.
func TestCredentialRedirectOptions(t *testing.T) {
	for _, a := range []pluginAuth{
		{User: "u", Password: "p"},
		{User: "u", Password: "p", PassOnRedirect: true, HTTPSOnly: true},
		{Headers: [][2]string{{"X-Token", "t"}}, PassOnRedirect: true},
	} {
		var out pluginAuth
		data, _ := json.Marshal(map[string]any{"user": a.User, "password": a.Password, "headers": a.Headers, "passOnRedirect": a.PassOnRedirect, "httpsOnly": a.HTTPSOnly})
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		c := credential(&out, "corp", "Corp.Example", "app")
		if c == nil || !c.CoursierRedirects || c.PassOnRedirect != a.PassOnRedirect || c.HTTPSOnly != a.HTTPSOnly || c.Host != "corp.example" {
			t.Errorf("%+v: got %+v", a, c)
		}
	}
}

// Mill itself (mill-dist) and scalafmt resolve from Mill's default
// repositories alone, never from the meta-build's: they get a module of
// their own with the defaults the plugin read.
func TestToolModuleRepositories(t *testing.T) {
	// The meta-build resolves from its own repositories and the defaults.
	meta := `{"name":"mill-build","exact":true,"repositories":[{"type":"maven","root":"https://plugins.example/m2"},{"type":"maven","root":"https://mirror.example/m2","auth":{"user":"u","password":"mirror-pw","headers":[]}}]}`
	for _, tc := range []struct {
		name, plugin string
		repos        []model.Repository
		incomplete   string
		creds        int
	}{
		{"defaults", `{"modules":[],"meta":` + meta + `,"defaults":{"name":"defaults","exact":true,"repositories":[{"type":"maven","root":"https://mirror.example/m2","auth":{"user":"u","password":"mirror-pw","headers":[]}}]}}`,
			[]model.Repository{{ID: "mirror.example", URL: "https://mirror.example/m2"}}, "", 1},
		{"defaults inexact", `{"modules":[],"meta":` + meta + `,"defaults":{"name":"defaults","exact":false,"repositories":[{"type":"maven","root":"https://mirror.example/m2","auth":{"user":"u","password":"mirror-pw","headers":[]}}]}}`,
			[]model.Repository{model.MavenCentral}, reasonInexact, 1},
		{"defaults failed", `{"modules":[],"meta":` + meta + `,"defaults":{"name":"defaults","error":"boom"}}`,
			[]model.Repository{model.MavenCentral}, reasonFailed, 1},
		{"no defaults reported", `{"modules":[],"meta":` + meta + `}`,
			[]model.Repository{model.MavenCentral}, reasonNotReported, 1},
		{"plugin failed", "ERROR", []model.Repository{model.MavenCentral}, reasonNotRead, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n", ".scalafmt.conf": "version = 3.8.3\n"})
			bin, calls := scripted(t, map[string]string{
				"resolve": "compile\n",
				"meta":    `{"mvnDeps":["com.example::plug::1.0"],"repositories":["https://plugins.example/m2"]}`,
				"plugin":  tc.plugin,
			})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(callsOf(t, calls), func(c string) bool { return strings.Contains(c, "--import") }) {
				t.Error("the plugin did not run")
			}
			byName := map[string]model.Module{}
			for _, m := range p.Modules {
				byName[m.Name] = m
			}
			tool := byName[toolModule]
			if got := summarize(&model.Project{Modules: []model.Module{tool}}); !reflect.DeepEqual(got, []string{
				"mill: com.lihaoyi:mill-dist:1.4.1: build", "mill: org.scalameta:scalafmt-core_2.13:3.8.3: build"}) {
				t.Errorf("mill module %q", got)
			}
			if !reflect.DeepEqual(tool.Repositories, tc.repos) || tool.RepositoriesIncomplete != tc.incomplete {
				t.Errorf("mill module repositories %v, incomplete %q", tool.Repositories, tool.RepositoriesIncomplete)
			}
			if got := summarize(&model.Project{Modules: []model.Module{byName[metaModule]}}); !reflect.DeepEqual(got, []string{"mill-build: com.example:plug_mill1_3:1.0:build plugin"}) {
				t.Errorf("meta-build %q", got)
			}
			if n := 0; p.Build != nil {
				n = len(p.Build.Credentials)
				if n != tc.creds {
					t.Errorf("credentials %d, want %d", n, tc.creds)
				}
			} else if tc.creds != 0 {
				t.Error("no credentials")
			}
		})
	}
}

// A build may have modules named mill and mill-build (with _root_ imports,
// as Mill 1.4.1 compiles): Mill's own module and the meta-build's then take
// other names, and neither is joined with the build's.
func TestModuleNameClash(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{
		"resolve": "mill.mvnDeps\nmill.repositories\nmill-build.mvnDeps\n",
		"show":    `{"mill.mvnDeps":["org.example:own:1.0"],"mill.repositories":["https://own.example/m2"],"mill-build.mvnDeps":["org.example:other:1.0"]}`,
		"meta":    `{"mvnDeps":["com.example::plug::1.0"],"repositories":["https://plugins.example/m2"]}`,
		"plugin": `{"modules":[
		  {"name":"mill","exact":true,"repositories":[{"type":"maven","root":"https://own.example/m2"}]},
		  {"name":"mill-build","exact":true,"repositories":[{"type":"maven","root":"https://other.example/m2"}]}],
		  "meta":{"name":"mill-build","exact":true,"repositories":[{"type":"maven","root":"https://plugins.example/m2"}]},
		  "defaults":{"name":"defaults","exact":true,"repositories":[{"type":"maven","root":"https://repo1.maven.org/maven2"}]}}`,
	})
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range p.Modules {
		var s []string
		for _, d := range m.Dependencies {
			s = append(s, d.Artifact)
		}
		for _, r := range m.Repositories {
			s = append(s, r.URL)
		}
		if _, dup := got[m.Name]; dup {
			t.Errorf("two modules named %s", m.Name)
		}
		got[m.Name] = strings.Join(s, " ")
	}
	want := map[string]string{
		"mill":         "own https://own.example/m2",
		"mill-build":   "other https://other.example/m2",
		"(mill-build)": "plug_mill1_3 https://plugins.example/m2",
		"(mill)":       "mill-dist https://repo1.maven.org/maven2/",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("modules\n got %q\nwant %q", got, want)
	}
	if freeName("mill", map[string]bool{"app": true}) != "mill" {
		t.Error("no clash")
	}
}

// The header fallback is for the Mill that runs: $MILL_VERSION is its
// version, as Mill puts it in, and a Mill after 1.0.x, which shows the
// header's values itself, gets no fallback when that fails (#44).
func TestBuildHeaderFallbackRunningVersion(t *testing.T) {
	header := "//| mill-version: 1.0.0\n//| repositories: [\"https://plugins.example/$MILL_VERSION/m2\"]\n//| mvnDeps: [\"com.example::plug::1.0\"]\npackage build\nobject app extends JavaModule\n"
	for _, tc := range []struct{ name, pin, version, repo string }{
		{"pinned 1.0.0, runs 1.0.6", "1.0.0", "1.0.6", "https://plugins.example/1.0.6/m2"},
		{"pinned 1.0.0, runs 1.1.0", "1.0.0", "1.1.0", ""},
		// The launcher takes -jvm and -native off the version (mill
		// script 1.4.1), and so does $MILL_VERSION (#44).
		{"pinned 1.0.6-jvm, not reported", "1.0.6-jvm", "", "https://plugins.example/1.0.6/m2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".mill-version": tc.pin + "\n", "build.mill": header})
			out := ""
			if tc.version != "" {
				out = "Mill Build Tool version " + tc.version + "\n"
			}
			bin, _ := scripted(t, map[string]string{"version": out, "resolve": "app.mvnDeps\n", "show": `{"app.mvnDeps":["g:a:1"]}`})
			p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{Command: bin})
			if err != nil {
				t.Fatal(err)
			}
			meta := p.Modules[len(p.Modules)-2]
			got := ""
			for _, r := range meta.Repositories {
				if strings.Contains(r.URL, "plugins.example") {
					got = r.URL
				}
			}
			if got != tc.repo {
				t.Errorf("meta-build repositories %v, want %q", meta.Repositories, tc.repo)
			}
		})
	}
}

// A build that prints the credentials Mill resolves for a repository, in
// an early run and in the plugin's: the -v log is held until the plugin
// has reported them, then passed on in order without them; with jvmup
// export too, which keeps none (#61). Before, the log was written as Mill
// ran, with only the secrets known before.
func TestVerboseLogHeldUntilPluginReports(t *testing.T) {
	const pass, token = "Late-Pw-5a1c", "Late-Tok-77e2"
	plugin := `{"modules":[{"name":"","exact":true,"repositories":[{"type":"maven","root":"https://repo1.maven.org/maven2"},
	    {"type":"maven","root":"https://corp.example/m2","auth":{"user":"reader","password":"` + pass + `","headers":[],"realm":""}},
	    {"type":"maven","root":"https://tok.example/m2","auth":{"user":"","password":"","headers":[["Authorization","Bearer ` + token + `"]],"realm":""}}]}]}`
	for _, skip := range []bool{false, true} {
		redact.ForgetSecrets()
		t.Cleanup(redact.ForgetSecrets)
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
		bin, _ := scripted(t, map[string]string{
			"resolve": "mvnDeps\n", "show": `{"mvnDeps":["g:a:1"]}`, "meta": `{}`, "plugin": plugin,
			"stderr-resolve": "resolve read " + pass + " and " + token + "\n",
			"stderr-plugin":  "plugin read " + pass + " (Bearer " + token + ")\n",
		})
		var log strings.Builder
		p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin, Log: &log, SkipBuildConfig: skip})
		if err != nil {
			t.Fatal(err)
		}
		l := log.String()
		if strings.Contains(l, pass) || strings.Contains(l, token) ||
			!strings.Contains(l, "resolve read *** and ***\n") || !strings.Contains(l, "plugin read *** (***)\n") ||
			strings.Index(l, "resolve read") > strings.Index(l, "plugin read") {
			t.Errorf("export %v: log %q", skip, l)
		}
		if got := p.Build != nil && len(p.Build.Credentials) > 0; got == skip {
			t.Errorf("export %v: credentials %v", skip, p.Build)
		}
	}
}

// A run that fails before the plugin runs still passes its output on, with
// jvmup's own line about a daemon that did not start (#61), and the note
// that the plugin reported no credentials (#76).
func TestVerboseLogOnFailure(t *testing.T) {
	// Mill 1.0.4 on Windows runs with its daemon (see taskArgs).
	saved := hostOS
	hostOS = "windows"
	t.Cleanup(func() { hostOS = saved })
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.0.4\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{"version": "Mill Build Tool version 1.0.4\n", "launchfail-resolve": "always", "stderr-fallback": "fallback ran\n"})
	var log strings.Builder
	if _, err := (Extractor{}).Extract(t.Context(), dir, extract.Options{Command: bin, Log: &log}); err == nil {
		t.Fatal("no error")
	}
	l := log.String()
	if !strings.Contains(l, "server launch failed") || !strings.Contains(l, "jvmup: the Mill daemon did not start; trying again\n") ||
		!strings.HasSuffix(l, "fallback ran\nlog line\nfailed: --no-daemon --ticker false showNamed __.mvnDeps\n"+extract.UnreportedNote("Mill", false)) {
		t.Errorf("log %q", l)
	}
}

// Mill fails after the plugin wrote the credentials it read: they are still
// masked in the -v log, and the repositories task is used (#61).
func TestVerboseLogMaskedWhenMillFailsAfterPlugin(t *testing.T) {
	const pass = "After-Pw-61f0"
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.4.1\n", "build.mill": "package build\n"})
	bin, _ := scripted(t, map[string]string{
		"resolve": "mvnDeps\n", "show": `{"mvnDeps":["g:a:1"]}`, "meta": `{}`, "plugin-fails-after": "",
		"plugin":         `{"modules":[{"name":"","exact":true,"repositories":[{"type":"maven","root":"https://corp.example/m2","auth":{"user":"reader","password":"` + pass + `","headers":[],"realm":""}}]}]}`,
		"stderr-resolve": "resolve read " + pass + "\n",
	})
	var log strings.Builder
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	// The plugin reported: no note says it did not (#76).
	if l := log.String(); strings.Contains(l, pass) || !strings.Contains(l, "resolve read ***\n") || strings.Contains(l, "jvmup: Mill") {
		t.Errorf("log %q", l)
	}
	if len(p.Warnings) == 0 || !strings.Contains(p.Warnings[0], "could not read the repositories Mill resolves with") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

// Once Mill refused -i next to the build's mill-opts --no-daemon, the
// plugin's run gets --no-daemon, and its error names that flag (#112).
func TestResolvedRepositoriesAfterRefusal(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-opts": "--no-daemon\n"})
	bin, calls := scripted(t, map[string]string{"plugin": "ERROR"})
	_, err := resolvedRepositories(context.Background(), dir, bin, "", nil, &session{mill1: true}, false, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "mill --no-daemon --ticker false --import mvn:jvmup:jvmup-mill:") {
		t.Errorf("error %v", err)
	}
	if got := callsOf(t, calls); len(got) != 1 || !strings.HasPrefix(got[0], "--no-daemon ") {
		t.Errorf("calls %q", got)
	}
}

// Repositories keep their scheme as written, from the repositories task
// and from the plugin (#120).
func TestRepositoryWrittenScheme(t *testing.T) {
	repos, _ := taskRepositories([]string{"HTTP://repo.example/m2/"}, nil)
	if len(repos) != 1 || repos[0].URL != "HTTP://repo.example/m2/" {
		t.Errorf("task: %+v", repos)
	}
	if r, _, _, ok := modelRepository(pluginRepo{Type: "maven", Root: "HTTP://repo.example/m2"}); !ok || r.URL != "HTTP://repo.example/m2" {
		t.Errorf("plugin: %+v", r)
	}
}

// A build whose Mill runs on a Java before 17 gets one project warning, by
// the release file of its java.home, with jvmup export too, which keeps no
// build config (#222).
func TestOldJavaWarning(t *testing.T) {
	dir, jdk := t.TempDir(), t.TempDir()
	writeFiles(t, dir, map[string]string{".mill-version": "1.0.6\n", "build.mill": "package build\n"})
	writeFiles(t, jdk, map[string]string{"release": "JAVA_VERSION=\"11.0.33.1\"\n"})
	for home, want := range map[string]int{jdk: 1, t.TempDir(): 0} {
		plugin, err := json.Marshal(map[string]any{"modules": []any{map[string]any{"name": "app", "exact": true, "repositories": []any{}}},
			"properties": map[string]string{"java.home": home}})
		if err != nil {
			t.Fatal(err)
		}
		bin, _ := scripted(t, map[string]string{"resolve": "app.mvnDeps\n", "show": `{"app.mvnDeps":["g:a:1"]}`, "meta": `{}`, "plugin": string(plugin)})
		for _, export := range []bool{false, true} {
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Command: bin, SkipBuildConfig: export})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, w := range p.Warnings {
				if strings.HasPrefix(w, "Mill runs on Java 11.0.33.1; ") {
					n++
				}
			}
			if n != want || (p.Build == nil) != export {
				t.Errorf("export %v: %d warnings, want %d; build config %v; %q", export, n, want, p.Build, p.Warnings)
			}
		}
	}
}
