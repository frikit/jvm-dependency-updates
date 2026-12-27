package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract/extracttest"
	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// Credentials and mirrors through real builds: each test writes a small sbt,
// Maven, Gradle or Mill build that depends on com.example.private:lib:1.0
// from a local repository that requires Basic auth, exports it with the real
// tool and checks the model with the credentials that tool's users keep.
//
// Each build is exported with a temporary home, for jvmup and, as
// -Duser.home, for the build tool's JVMs (exportEnv), with the credential
// sources the tool reads itself pointed at temporary files
// (GRADLE_USER_HOME, a Maven -s settings file in .mvn/maven.config), and
// the model is then checked with a temporary home as the only source of
// settings, as in credentials_test.go. sbt also runs with all its folders
// in a temporary one (exportSbt).

const (
	privUser = "corp-reader-5d1e"
	privPass = "corp-secret-8b47"
)

// privateRepo serves com.example.private:lib 1.0 and 1.1 (metadata and
// POMs, no jars) to requests that authenticate as privUser.
type privateRepo struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string // "User-Agent path"
}

func newPrivateRepo(t *testing.T) *privateRepo {
	t.Helper()
	const base = "/com/example/private/lib/"
	pom := func(v string) string {
		return `<project><modelVersion>4.0.0</modelVersion><groupId>com.example.private</groupId>` +
			`<artifactId>lib</artifactId><version>` + v + `</version></project>`
	}
	files := map[string]string{
		base + "maven-metadata.xml": `<metadata><groupId>com.example.private</groupId><artifactId>lib</artifactId>` +
			`<versioning><latest>1.1</latest><release>1.1</release><versions><version>1.0</version><version>1.1</version></versions></versioning></metadata>`,
		base + "1.0/lib-1.0.pom": pom("1.0"),
		base + "1.1/lib-1.1.pom": pom("1.1"),
	}
	r := &privateRepo{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.asked = append(r.asked, req.UserAgent()+" "+req.URL.Path)
		r.mu.Unlock()
		if user, pass, ok := req.BasicAuth(); !ok || user != privUser || pass != privPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, ok := files[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(r.Close)
	return r
}

// onlyJvmupAsked fails if anything other than jvmup (a build tool resolving
// the dependency) requested a file from the repository.
func (r *privateRepo) onlyJvmupAsked(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.asked) == 0 {
		t.Error("the repository was never asked")
	}
	for _, a := range r.asked {
		if !strings.HasPrefix(a, "jvmup ") {
			t.Errorf("not asked by jvmup: %q", a)
		}
	}
}

// privResult is the part of the JSON report these tests read.
type privResult struct {
	Results []struct {
		Dependency struct {
			Group    string `json:"group"`
			Artifact string `json:"artifact"`
			Version  string `json:"version"`
		} `json:"dependency"`
		Status string `json:"status"`
		Reason string `json:"reason"`
		Latest string `json:"latest"`
	} `json:"results"`
	Errors []string `json:"errors"`
}

// credCase is one way of providing (or not) the credentials. Files are
// relative to the temporary home; files and env may use {home}, {url}
// (http://127.0.0.1:port), {port} and {coursier} (coursier's config folder,
// relative to home).
type credCase struct {
	name  string
	files map[string]string
	env   map[string]string
	want  func(*testing.T, privResult)
	// fix: the error names JVMUP_REPO_* variables; set them and check again.
	fix bool
}

func integrationOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1 to run sbt, Maven, Gradle and Mill")
	}
	// Neither the export nor the check may see the developer's credentials.
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == "COURSIER_CREDENTIALS", k == "COURSIER_CONFIG_DIR", k == "GRADLE_USER_HOME", k == "SCALA_CLI_CONFIG",
			k == "COURSIER_MIRRORS", k == "COURSIER_EXTRA_MIRRORS", k == "SBT_CREDENTIALS",
			strings.HasPrefix(k, "ORG_GRADLE_PROJECT_"), strings.HasPrefix(k, "JVMUP_REPO_"):
			unsetenv(t, k)
		}
	}
}

// writeBuild writes files (forward-slash names) into a new temporary folder.
func writeBuild(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeHomeFiles(t, dir, files)
	return dir
}

// exportModel runs jvmup export on dir and writes the model to a file.
func exportModel(t *testing.T, tool, dir string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"export", "--tool", tool, dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("export: exit %d\n%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), privPass) {
		t.Fatalf("model contains the password:\n%s", stdout.String())
	}
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, stdout.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// checkPrivate checks the model in every format with home as the only
// source of settings and returns the JSON report. Only the private library
// is looked up.
func checkPrivate(t *testing.T, model string) privResult {
	t.Helper()
	var report privResult
	for _, format := range []string{"text", "json"} {
		var stdout, stderr bytes.Buffer
		args := []string{"check", "--model", model, "--format", format, "--include", "com.example.private:*",
			"--show-current", "--no-color", "--timeout", "10s"}
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("%s: exit %d\n%s%s", format, code, stdout.String(), stderr.String())
		}
		out := stdout.String() + stderr.String()
		for _, secret := range []string{privPass, "wrong-corp-pass"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s output contains %q:\n%s", format, secret, out)
			}
		}
		if format == "json" {
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatalf("%v\n%s", err, stdout.String())
			}
		}
	}
	return report
}

// useHome makes home the only home folder jvmup reads settings from.
func useHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	// scala-cli's configuration, which the coursier tools read (#135).
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
}

// privateLib returns the result of com.example.private:lib.
func privateLib(t *testing.T, r privResult) (status, reason, latest string) {
	t.Helper()
	found := 0
	for _, res := range r.Results {
		if res.Dependency.Group == "com.example.private" && res.Dependency.Artifact == "lib" {
			if res.Dependency.Version != "1.0" {
				t.Errorf("declared version %q, want 1.0", res.Dependency.Version)
			}
			status, reason, latest = res.Status, res.Reason, res.Latest
			found++
		}
	}
	if found != 1 {
		t.Fatalf("want one com.example.private:lib result, got %d: %+v", found, r)
	}
	return status, reason, latest
}

// privateErrors drops errors about Maven Central, which sbt, Maven and Mill
// builds also declare: it is asked for the made-up coordinate too, and its
// answer must not decide these tests.
func privateErrors(r privResult) []string {
	var errs []string
	for _, e := range r.Errors {
		if !strings.Contains(e, "(central)") {
			errs = append(errs, e)
		}
	}
	return errs
}

func wantOutdated(t *testing.T, r privResult) {
	t.Helper()
	if status, _, latest := privateLib(t, r); status != "outdated" || latest != "1.1" || len(privateErrors(r)) != 0 {
		t.Fatalf("want 1.0 -> 1.1, got %+v", r)
	}
}

// wantRefused checks for an unchecked row and one 401 error that names the
// repository and contains every part.
func wantRefused(parts ...string) func(*testing.T, privResult) {
	return func(t *testing.T, r privResult) {
		t.Helper()
		errs := privateErrors(r)
		if status, reason, _ := privateLib(t, r); status != "unchecked" || reason != "repository lookup failed" || len(errs) != 1 {
			t.Fatalf("want an unchecked row and one error, got %+v", r)
		}
		for _, part := range append(parts, "HTTP 401") {
			if !strings.Contains(errs[0], part) {
				t.Errorf("error %q does not mention %q", errs[0], part)
			}
		}
	}
}

var fixVariables = regexp.MustCompile(`set (JVMUP_REPO_[A-Z0-9_]+_USERNAME) and (JVMUP_REPO_[A-Z0-9_]+_PASSWORD)`)

// refusedThenFixed is the case without credentials: the error must name the
// JVMUP_REPO_* variables, and setting them must work.
func refusedThenFixed(parts ...string) credCase {
	return credCase{name: "no credentials, then the variables the error names", want: wantRefused(parts...), fix: true}
}

// runCredCases checks the model once per case, with the base files (relative
// to the home) under the case's own. export, when not nil, is called per case
// after the case's files and environment are in place (for a tool that reads
// them itself); otherwise model is checked.
func runCredCases(t *testing.T, repo *privateRepo, model string, export func(*testing.T) string, base map[string]string, cases []credCase) {
	t.Helper()
	port := strings.TrimPrefix(repo.URL, "http://127.0.0.1:")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A case may keep its Gradle user home there.
			home := extracttest.TempDir(t, "jvmup-home-")
			rel, err := filepath.Rel(home, coursierDir(home))
			if err != nil {
				t.Fatal(err)
			}
			expand := strings.NewReplacer("{url}", repo.URL, "{port}", port, "{coursier}", filepath.ToSlash(rel)).Replace
			files := map[string]string{}
			for _, fs := range []map[string]string{base, tc.files} {
				for name, content := range fs {
					files[expand(name)] = expand(content)
				}
			}
			writeHomeFiles(t, home, files)
			for k, v := range tc.env {
				if strings.HasPrefix(v, "{home}") {
					v = filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(v, "{home}/")))
				}
				t.Setenv(k, expand(v))
			}
			m := model
			if export != nil {
				m = export(t)
			}
			useHome(t, home)
			r := checkPrivate(t, m)
			tc.want(t, r)
			if !tc.fix || t.Failed() {
				return
			}
			msg := privateErrors(r)[0]
			t.Logf("without credentials: %s", msg)
			names := fixVariables.FindStringSubmatch(msg)
			if names == nil {
				t.Fatalf("error %q names no JVMUP_REPO_* variables", msg)
			}
			t.Setenv(names[1], privUser)
			t.Setenv(names[2], privPass)
			wantOutdated(t, checkPrivate(t, m))
		})
	}
}

// exportSbt exports the sbt build in dir with sbt's own folders in a
// temporary one (exportEnv), so the export writes nothing into the
// developer's home (#120).
func exportSbt(t *testing.T, dir string) string {
	t.Helper()
	return exportIsolated(t, "sbt", dir)
}

// exportIsolated exports the build in dir with tool, in the environment of
// exportEnv, then puts the developer's back: the check reads the case's
// home.
func exportIsolated(t *testing.T, tool, dir string) string {
	t.Helper()
	var model string
	env, unset := exportEnv(t, tool)
	withEnv(t, env, unset, func() { model = exportModel(t, tool, dir) })
	return model
}

// exportEnv is the environment in which a test exports a build with tool
// (sbt, maven, gradle or mill) without the developer's home (#120, #135).
// HOME, USERPROFILE and the folders jvmup and the tools read under them
// (XDG_CONFIG_HOME, APPDATA, XDG_DATA_HOME, LOCALAPPDATA) go to a
// temporary one, for the exporter's own reads; the JVM takes user.home
// from the user database, not from HOME, so every JVM the tool starts gets
// -Duser.home there too: Maven, Gradle and Mill in JAVA_TOOL_OPTIONS, which
// they all read, and in MAVEN_OPTS or GRADLE_OPTS, which come after it on
// the command line; sbt in SBT_OPTS, with its global base (~/.sbt/1.0,
// ~/.config/sbt/2), boot directory, Ivy home (~/.ivy2, which holds
// .sbt.ivy.lock), coursier cache and Maven local repository. The
// developer's JVM option variables (_JAVA_OPTIONS and the like), which
// would override them, lose those properties. Maven's local repository
// and Mill's and Gradle's other files under user.home follow it; the
// coursier cache stays the tests' own (testcache). unset are the
// variables to remove: SBT_CREDENTIALS, which sbt's exporter reads.
func exportEnv(t *testing.T, tool string) (env map[string]string, unset []string) {
	t.Helper()
	// Not t.TempDir: a subtest's name has a space, at which the sbt
	// script would split the options.
	tmp, err := os.MkdirTemp("", "jvmup-"+tool+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	if strings.ContainsAny(tmp, " \t") {
		t.Fatalf("temporary folder %q has a space, at which the JVM option variables would split", tmp)
	}
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	opts := []string{"-Duser.home=" + home}
	env = map[string]string{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"APPDATA":         filepath.Join(home, "AppData", "Roaming"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"LOCALAPPDATA":    filepath.Join(home, "AppData", "Local"),
	}
	var toolOpts string
	switch tool {
	case "sbt":
		cache := filepath.Join(tmp, "coursier")
		opts = append(opts,
			"-Dsbt.global.base="+filepath.Join(tmp, "sbt-global"),
			"-Dsbt.boot.directory="+filepath.Join(tmp, "sbt-boot"),
			"-Dsbt.ivy.home="+filepath.Join(tmp, "ivy2"),
			"-Dsbt.coursier.home="+cache,
			"-Dcoursier.cache="+cache,
			"-Dmaven.repo.local="+filepath.Join(tmp, "m2"),
		)
		env["COURSIER_CACHE"] = cache
		toolOpts = "SBT_OPTS"
	case "maven":
		toolOpts = "MAVEN_OPTS"
	case "gradle":
		toolOpts = "GRADLE_OPTS"
	}
	var names []string
	for _, o := range opts {
		name, _, _ := strings.Cut(o, "=")
		names = append(names, name+"=")
	}
	for k, v := range testcache.EnvWithoutProperties(names...) {
		env[k] = v
	}
	if tool != "sbt" {
		// sbt's launcher passes JAVA_TOOL_OPTIONS after SBT_OPTS.
		jto, changed := env["JAVA_TOOL_OPTIONS"]
		if !changed {
			jto = os.Getenv("JAVA_TOOL_OPTIONS")
		}
		env["JAVA_TOOL_OPTIONS"] = strings.TrimSpace(jto + " " + strings.Join(opts, " "))
	}
	if toolOpts != "" {
		// The developer's options (the test cache's pins, if any) come
		// first, so these win.
		env[toolOpts] = strings.TrimSpace(os.Getenv(toolOpts) + " " + strings.Join(opts, " "))
	}
	return env, []string{"SBT_CREDENTIALS"}
}

// setEnv sets env and removes the variables in unset until the test ends.
func setEnv(t *testing.T, env map[string]string, unset []string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	for _, k := range unset {
		unsetenv(t, k)
	}
}

// withEnv runs fn with env set and the variables in unset removed, then
// puts the environment back as it was.
func withEnv(t *testing.T, env map[string]string, unset []string, fn func()) {
	t.Helper()
	old := map[string]string{}
	names := append(slices.Collect(maps.Keys(env)), unset...)
	for _, k := range names {
		if prev, had := os.LookupEnv(k); had {
			old[k] = prev
		}
	}
	setEnv(t, env, unset)
	defer func() {
		for _, k := range names {
			if prev, had := old[k]; had {
				os.Setenv(k, prev)
			} else {
				os.Unsetenv(k)
			}
		}
	}()
	fn()
}

func TestIntegrationCredentialsSbt(t *testing.T) {
	integrationOnly(t)
	// The sbt versions of testdata/sbt1-basic and sbt2-basic. sbt runs with
	// its own folders in a temporary one (exportSbt), so each run downloads
	// sbt and the Scala libraries again.
	for _, version := range []string{"1.9.9", "2.1.4"} {
		t.Run("sbt "+version, func(t *testing.T) {
			repo := newPrivateRepo(t)
			dir := writeBuild(t, map[string]string{
				"project/build.properties": "sbt.version=" + version + "\n",
				"build.sbt": `scalaVersion := "2.13.12"
resolvers += ("corp" at "` + repo.URL + `/").withAllowInsecureProtocol(true)
credentials += Credentials(Path.userHome / ".sbt" / ".credentials")
libraryDependencies += "com.example.private" % "lib" % "1.0"
`,
			})
			model := exportSbt(t, dir)
			sbtCredentials := "realm=corp\nhost=127.0.0.1\nuser=" + privUser + "\npassword=" + privPass + "\n"
			runCredCases(t, repo, model, nil, nil, []credCase{
				{"~/.sbt/.credentials", map[string]string{".sbt/.credentials": sbtCredentials}, nil, wantOutdated, false},
				// sbt sends none of coursier's own credentials (sbt 1.11.7 and
				// 2.1.3, observed against a local repository), so jvmup does
				// not either, and says so (#44).
				{"coursier credentials.properties",
					map[string]string{"{coursier}/credentials.properties": "corp.host={url}\ncorp.username=" + privUser + "\ncorp.password=" + privPass + "\n"},
					nil, wantRefused("(corp)", "add them to sbt's `credentials`", "credentials.properties is not used: sbt does not send coursier's credentials"), false},
				{"COURSIER_CREDENTIALS", nil, map[string]string{"COURSIER_CREDENTIALS": "{url} " + privUser + ":" + privPass},
					wantRefused("(corp)", "in COURSIER_CREDENTIALS is not used: sbt does not send coursier's credentials"), false},
				{"wrong password", map[string]string{".sbt/.credentials": strings.Replace(sbtCredentials, privPass, "wrong-corp-pass", 1)}, nil,
					wantRefused("(corp)", "credentials from sbt credentials file .credentials were rejected"), false},
				refusedThenFixed("(corp)", "no credentials found; add them to sbt's `credentials`", "or set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD"),
			})
			repo.onlyJvmupAsked(t)
		})
	}
}

// mavenBuild writes a Maven build whose own Maven runs read an empty
// settings file (-s in .mvn/maven.config), never ~/.m2/settings.xml.
// jvmup reads that -s too, so exportMaven removes .mvn/maven.config after
// the export: the check then reads the temporary home's settings.
func mavenBuild(t *testing.T, repositories string) string {
	t.Helper()
	settings := filepath.Join(t.TempDir(), "settings.xml")
	if err := os.WriteFile(settings, []byte("<settings/>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return writeBuild(t, map[string]string{
		".mvn/maven.config": "-s\n" + settings + "\n",
		"pom.xml": `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.example</groupId>
  <artifactId>app</artifactId>
  <version>1</version>
  ` + repositories + `
  <dependencies>
    <dependency><groupId>com.example.private</groupId><artifactId>lib</artifactId><version>1.0</version></dependency>
  </dependencies>
</project>
`,
	})
}

// exportMaven exports the Maven build in dir, then removes its
// .mvn/maven.config so that the check does not read its -s file.
func exportMaven(t *testing.T, dir string) string {
	t.Helper()
	model := exportIsolated(t, "maven", dir)
	if err := os.Remove(filepath.Join(dir, ".mvn", "maven.config")); err != nil {
		t.Fatal(err)
	}
	return model
}

func TestIntegrationCredentialsMaven(t *testing.T) {
	integrationOnly(t)
	repo := newPrivateRepo(t)
	dir := mavenBuild(t, `<repositories><repository><id>corp</id><url>`+repo.URL+`/</url></repository></repositories>`)
	model := exportMaven(t, dir)
	runCredCases(t, repo, model, nil, nil, []credCase{
		{"settings.xml server", map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", privUser, privPass), "")}, nil, wantOutdated, false},
		{"settings.xml server with ${env.X}",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", "${env.CORP_USER}", "${env.CORP_TOKEN}"), "")},
			map[string]string{"CORP_USER": privUser, "CORP_TOKEN": privPass}, wantOutdated, false},
		{"wrong password", map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", privUser, "wrong-corp-pass"), "")}, nil,
			wantRefused("(corp)", "credentials from settings.xml server corp were rejected"), false},
		refusedThenFixed("(corp)", "no credentials found; set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD"),
	})
	repo.onlyJvmupAsked(t)
}

// A settings.xml mirror sends Maven Central, which the build does not
// declare, to the private repository. Maven itself never sees the mirror
// (it reads an empty -s settings file), so it fetches its help plugin as
// usual, and its default http blocker has nothing to block.
func TestIntegrationMirrorMaven(t *testing.T) {
	integrationOnly(t)
	repo := newPrivateRepo(t)
	model := exportMaven(t, mavenBuild(t, ""))
	mirror := func(of string) string { return mirrorXML("corp-mirror", of, "{url}/") }
	// Without credentials, the mirror is still there.
	base := map[string]string{".m2/settings.xml": settingsXML("", mirror("central"))}
	runCredCases(t, repo, model, nil, base, []credCase{
		{"mirror of central", map[string]string{".m2/settings.xml": settingsXML(serverXML("corp-mirror", privUser, privPass), mirror("central"))}, nil, wantOutdated, false},
		{"mirror of *", map[string]string{".m2/settings.xml": settingsXML(serverXML("corp-mirror", privUser, privPass), mirror("*"))}, nil, wantOutdated, false},
		{"credentials of central are not the mirror's",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("central", privUser, privPass), mirror("central"))}, nil,
			wantRefused("(central via mirror corp-mirror)", "set JVMUP_REPO_CORP_MIRROR_USERNAME"), false},
		refusedThenFixed("(central via mirror corp-mirror)", "no credentials found; set JVMUP_REPO_CORP_MIRROR_USERNAME and JVMUP_REPO_CORP_MIRROR_PASSWORD"),
	})
	repo.onlyJvmupAsked(t)
}

// A settings file named with -s in .mvn/maven.config replaces
// ~/.m2/settings.xml, for the check as for Maven.
func TestIntegrationMavenConfigSettings(t *testing.T) {
	integrationOnly(t)
	repo := newPrivateRepo(t)
	dir := mavenBuild(t, `<repositories><repository><id>corp</id><url>`+repo.URL+`/</url></repository></repositories>`)
	model := exportMaven(t, dir)
	writeHomeFiles(t, dir, map[string]string{
		".mvn/maven.config": "-s\n.mvn/settings.xml\n", // one argument per line, as Maven 3.9+ reads it
		".mvn/settings.xml": settingsXML(serverXML("corp", privUser, privPass), ""),
	})
	home := t.TempDir()
	// Ignored: Maven does not read ~/.m2/settings.xml when -s is given.
	writeHomeFiles(t, home, map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", privUser, "wrong-corp-pass"), "")})
	useHome(t, home)
	wantOutdated(t, checkPrivate(t, model))

	writeHomeFiles(t, dir, map[string]string{".mvn/settings.xml": settingsXML(serverXML("corp", privUser, "wrong-corp-pass"), "")})
	wantRefused("(corp)", "credentials from settings.xml server corp ("+filepath.Join(dir, ".mvn", "settings.xml")+") were rejected")(t, checkPrivate(t, model))
	repo.onlyJvmupAsked(t)
}

func TestIntegrationCredentialsGradle(t *testing.T) {
	integrationOnly(t)
	repo := newPrivateRepo(t)
	dir := writeBuild(t, map[string]string{
		"settings.gradle": "rootProject.name = 'app'\n",
		// No daemon: it would outlive the test in a temporary Gradle home.
		"gradle.properties": "org.gradle.daemon=false\n",
		"build.gradle": `plugins { id 'java' }
repositories {
    maven {
        name = 'corp'
        url = '` + repo.URL + `/'
        allowInsecureProtocol = true
        credentials(PasswordCredentials)
    }
}
dependencies { implementation 'com.example.private:lib:1.0' }
`,
	})
	// Gradle reads the credentials itself, so each case exports with its own
	// Gradle user home in place.
	export := func(t *testing.T) string {
		if home := os.Getenv("GRADLE_USER_HOME"); home == "" {
			t.Setenv("GRADLE_USER_HOME", extracttest.GradleHome(t))
		} else {
			extracttest.StopGradle(t, home)
		}
		return exportIsolated(t, "gradle", dir)
	}
	props := func(pass string) string { return "corpUsername=" + privUser + "\ncorpPassword=" + pass + "\n" }
	runCredCases(t, repo, "", export, nil, []credCase{
		{"gradle.properties in GRADLE_USER_HOME", map[string]string{"gradle-home/gradle.properties": props(privPass)},
			map[string]string{"GRADLE_USER_HOME": "{home}/gradle-home"}, wantOutdated, false},
		{"ORG_GRADLE_PROJECT_ variables", nil,
			map[string]string{"ORG_GRADLE_PROJECT_corpUsername": privUser, "ORG_GRADLE_PROJECT_corpPassword": privPass}, wantOutdated, false},
		{"wrong password", map[string]string{"gradle-home/gradle.properties": props("wrong-corp-pass")},
			map[string]string{"GRADLE_USER_HOME": "{home}/gradle-home"},
			wantRefused("(corp)", "credentials from Gradle properties corpUsername and corpPassword were rejected"), false},
		refusedThenFixed("(corp)", "no credentials found; set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD, or the Gradle properties corpUsername and corpPassword"),
	})
	repo.onlyJvmupAsked(t)
}

func TestIntegrationCredentialsMill(t *testing.T) {
	integrationOnly(t)
	repo := newPrivateRepo(t)
	// The Mill version of testdata/mill-basic.
	dir := writeBuild(t, map[string]string{
		"build.mill": `//| mill-version: 1.4.1
package build
import mill.*, javalib.*

object app extends JavaModule {
  def repositories = Seq("` + repo.URL + `/")
  def mvnDeps = Seq(mvn"com.example.private:lib:1.0")
}
`,
	})
	// The export's home is made first, so that it is removed only after
	// RealMill's cleanup has stopped the daemon, which keeps files open in
	// the build until it exits.
	env, unset := exportEnv(t, "mill")
	extracttest.RealMill(t, dir, "mill")
	var model string
	withEnv(t, env, unset, func() { model = exportModel(t, "mill", dir) })
	entry := "corp.host={url}\ncorp.username=" + privUser + "\ncorp.password=" + privPass + "\n"
	runCredCases(t, repo, model, nil, nil, []credCase{
		{"coursier credentials.properties", map[string]string{"{coursier}/credentials.properties": entry}, nil, wantOutdated, false},
		{"COURSIER_CREDENTIALS file", map[string]string{"corp.properties": entry},
			map[string]string{"COURSIER_CREDENTIALS": "{home}/corp.properties"}, wantOutdated, false},
		{"wrong password", map[string]string{"{coursier}/credentials.properties": strings.Replace(entry, privPass, "wrong-corp-pass", 1)}, nil,
			wantRefused("credentials from coursier credentials.properties were rejected"), false},
		refusedThenFixed("no credentials found; set JVMUP_REPO_"),
	})
	repo.onlyJvmupAsked(t)
}

// A user and password written into a repository URL never reach jvmup
// export (#33), and a check of the build still sends them as the tool
// does: Gradle and Maven send them, sbt does not.
func TestIntegrationUserinfo(t *testing.T) {
	integrationOnly(t)
	repo := newPrivateRepo(t)
	withUser := strings.Replace(repo.URL, "://", "://"+privUser+":"+privPass+"@", 1) + "/"
	for _, tc := range []struct {
		tool string
		dir  func(t *testing.T) string
		sent bool
	}{
		{"gradle", func(t *testing.T) string {
			dir := writeBuild(t, map[string]string{
				"settings.gradle":   "rootProject.name = 'app'\n",
				"gradle.properties": "org.gradle.daemon=false\n",
				"build.gradle": `plugins { id 'java' }
repositories { maven { url = '` + withUser + `'; allowInsecureProtocol = true } }
dependencies { implementation 'com.example.private:lib:1.0' }
`,
			})
			t.Setenv("GRADLE_USER_HOME", extracttest.GradleHome(t))
			return dir
		}, true},
		{"maven", func(t *testing.T) string {
			return mavenBuild(t, `<repositories><repository><id>corp</id><url>`+withUser+`</url></repository></repositories>`)
		}, true},
		{"sbt", func(t *testing.T) string {
			return writeBuild(t, map[string]string{
				"project/build.properties": "sbt.version=1.9.9\n",
				"build.sbt": `scalaVersion := "2.13.12"
resolvers += ("corp" at "` + withUser + `").withAllowInsecureProtocol(true)
libraryDependencies += "com.example.private" % "lib" % "1.0"
`,
			})
		}, false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			// Both runs of the tool (export, check) without the
			// developer's home (exportEnv).
			env, unset := exportEnv(t, tc.tool)
			setEnv(t, env, unset)
			dir := tc.dir(t)
			var stdout, stderr bytes.Buffer
			if code := run([]string{"export", "--tool", tc.tool, dir}, &stdout, &stderr); code != 0 {
				t.Fatalf("export: exit %d\n%s", code, stderr.String())
			}
			out := stdout.String() + stderr.String()
			if strings.Contains(out, privPass) || strings.Contains(out, privUser) {
				t.Fatalf("export prints the user information:\n%s", out)
			}
			if !strings.Contains(stdout.String(), `"url": "`+repo.URL+`/"`) {
				t.Errorf("no repository %s/ in the model:\n%s", repo.URL, stdout.String())
			}
			stdout.Reset()
			stderr.Reset()
			run([]string{"check", "--tool", tc.tool, "--format", "json", "--include", "com.example.private:*", "--timeout", "10s", dir}, &stdout, &stderr)
			if out := stdout.String() + stderr.String(); strings.Contains(out, privPass) {
				t.Fatalf("check prints the password:\n%s", out)
			}
			var r privResult
			if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
				t.Fatalf("%v\n%s%s", err, stdout.String(), stderr.String())
			}
			if tc.sent {
				wantOutdated(t, r)
			} else {
				wantRefused("no credentials found")(t, r)
			}
		})
	}
	repo.onlyJvmupAsked(t)
}
