package metadata

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"

	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// TestMain keeps the developer's own coursier and Gradle credentials out of
// every test in this package.
func TestMain(m *testing.M) {
	// No .mvn folder above a test's folder, and no MAVEN_BASEDIR (#179).
	mavenBase, err := testcache.MavenBase()
	if err != nil {
		panic(err)
	}
	// A .bazelversion or .bazeliskrc above the temporary folder stays out
	// of the tests' workspaces (#69).
	removeRoot, err := testcache.TempRoot(".bazelversion", ".bazeliskrc")
	if err != nil {
		panic(err)
	}
	empty, err := os.MkdirTemp("", "jvmup-metadata-test")
	if err != nil {
		panic(err)
	}
	// An empty home folder of its own: Bazel's lookups read ~/.netrc from
	// HOME (and USERPROFILE on Windows) as well as from Options.HomeDir
	// (#69). It goes with the temporary folder.
	home, err := os.MkdirTemp("", "home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	// scala-cli's configuration (its repositories.credentials, mirrors and
	// proxy) is SCALA_CLI_CONFIG, else a file in the data folder (#135);
	// coursier's mirror files are named by the environment too.
	for _, name := range []string{"COURSIER_CONFIG_DIR", "GRADLE_USER_HOME", "XDG_CONFIG_HOME", "APPDATA", "XDG_DATA_HOME", "LOCALAPPDATA"} {
		os.Setenv(name, empty)
	}
	for _, name := range []string{"COURSIER_CREDENTIALS", "SCALA_CLI_CONFIG", "COURSIER_MIRRORS", "COURSIER_EXTRA_MIRRORS"} {
		os.Unsetenv(name)
	}
	// A coursier launcher of the developer's, whose URL may name no
	// version jvmup reads, and so add a warning (#118).
	os.Unsetenv("COURSIER_URL")
	os.Unsetenv("COURSIER_SHA256")
	// The developer's Bazelisk settings too.
	os.Unsetenv("USE_BAZEL_VERSION")
	os.Unsetenv("USE_BAZEL_FALLBACK_VERSION")
	// And the rc files and ~/.netrc Bazel reads from the environment,
	// and the machine's system bazelrc (#94).
	os.Unsetenv("BAZELRC")
	os.Unsetenv("NETRC")
	BazelrcSystemFiles = func() []string { return nil }
	// The developer's JVM options too, whose proxy properties the build
	// tools' JVMs read; a test that needs them sets its own (#106).
	for _, name := range []string{"JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "JAVA_OPTS", "COURSIER_OPTS", "SBT_OPTS", "GRADLE_OPTS", "MAVEN_OPTS", "_JAVA_OPTIONS", "JVM_FLAGS"} {
		os.Unsetenv(name)
	}
	// The developer's ~/.mavenrc and system mavenrc files stay out too.
	os.Setenv("MAVEN_SKIP_RC", "1")
	mavenrcSystemFiles = func(string) []string { return nil }
	// And the system file of Ant's launcher (HOME is a folder of its own).
	antSystemConf = ""
	// The developer's sbt runner does not decide the order of sbt's
	// variables (#158).
	sbtRunnerVersion = func(string) string { return "" }
	// The tests give the pin's JVM the home they set up.
	accountHome = func(home string) (string, bool) { return home, true }
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "ORG_GRADLE_PROJECT_") || strings.HasPrefix(k, "JVMUP_REPO_") {
			os.Unsetenv(k)
		}
	}
	code := testcache.Run(m)
	os.RemoveAll(empty)
	removeRoot()
	mavenBase()
	os.Exit(code)
}

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func lookupEnv(vars map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

func TestParseProperties(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       map[string]string
	}{
		{"separators", "a=1\nb:2\nc 3\nd\t=\t4\ne", map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": ""}},
		{"comments and blanks", "# x=1\n  ! y=2\n\n   z = 3", map[string]string{"z": "3"}},
		{"value keeps = and trailing space", "k = a=b ", map[string]string{"k": "a=b "}},
		{"continuation", "k = one \\\n    two\\\n three", map[string]string{"k": "one twothree"}},
		{"escaped backslash is not a continuation", "k = a\\\\\nl = b", map[string]string{"k": `a\`, "l": "b"}},
		{"escapes", `k = \t\u0041\:\=\x`, map[string]string{"k": "\tA:=x"}},
		{"escaped separator in key", `a\=b\ c = d`, map[string]string{"a=b c": "d"}},
		{"CRLF and last value wins", "k=1\r\nk=2\r\n", map[string]string{"k": "2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseProperties(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCoursierConfigDirs(t *testing.T) {
	home := filepath.FromSlash("/home/me")
	for _, tc := range []struct {
		goos string
		env  map[string]string
		want []string
	}{
		{"linux", nil, []string{filepath.Join(home, ".config", "coursier")}},
		{"linux", map[string]string{"XDG_CONFIG_HOME": filepath.FromSlash("/xdg")}, []string{filepath.Join(filepath.FromSlash("/xdg"), "coursier")}},
		{"freebsd", nil, []string{filepath.Join(home, ".config", "coursier")}},
		{"darwin", nil, []string{
			filepath.Join(home, "Library", "Application Support", "Coursier"),
			filepath.Join(home, "Library", "Preferences", "Coursier"),
		}},
		{"windows", map[string]string{"APPDATA": `C:\Users\me\AppData\Roaming`}, []string{filepath.Join(`C:\Users\me\AppData\Roaming`, "Coursier", "config")}},
		{"windows", nil, nil},
		{"darwin", map[string]string{"COURSIER_CONFIG_DIR": "/cfg"}, []string{"/cfg"}},
		{"windows", map[string]string{"COURSIER_CONFIG_DIR": "/cfg", "APPDATA": "x"}, []string{"/cfg"}},
	} {
		if got := coursierConfigDirs(tc.goos, home, env(tc.env)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %v: got %q, want %q", tc.goos, tc.env, got, tc.want)
		}
	}
}

func TestParseCoursierProperties(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []coursierCredential
		notes      []string
	}{
		{"defaults", "r.host=repo.example.com\nr.username=u\nr.password=p",
			[]coursierCredential{{host: "repo.example.com", username: "u", password: "p", httpsOnly: true, auto: true, optional: true, source: "f"}}, nil},
		{"options", "r.host=http://Repo.Example.com:8080/\nr.username=u\nr.password=p\nr.realm=Corp\nr.https-only=false\nr.auto=FALSE\nr.pass-on-redirect=true",
			[]coursierCredential{{scheme: "http", host: "repo.example.com", port: "8080", username: "u", password: "p", realm: "Corp", httpsOnlySet: true, auto: false, passOnRedirect: true, optional: true, source: "f"}}, nil},
		{"sorted by prefix", "b.host=b\nb.username=u\nb.password=p\na.host=a\na.username=u\na.password=p",
			[]coursierCredential{
				{host: "a", username: "u", password: "p", httpsOnly: true, auto: true, optional: true, source: "f"},
				{host: "b", username: "u", password: "p", httpsOnly: true, auto: true, optional: true, source: "f"}}, nil},
		{"no password", "r.host=h\nr.username=u", nil, []string{"f entry r ignored: no r.password"}},
		{"no host", "r.username=u\nr.password=p", nil, []string{"f entry r ignored: no r.host"}},
		{"bad flag", "r.host=h\nr.username=u\nr.password=topsecret\nr.https-only=yes", nil, []string{"f entry r ignored: r.https-only is not true or false"}},
		{"without username", "r.host=h\nr.password=p", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, notes := parseCoursierProperties(tc.text, "f")
			// The host as written: TestCoursierHostOnly.
			for i := range got {
				got[i].written = ""
			}
			if !reflect.DeepEqual(got, tc.want) || !reflect.DeepEqual(notes, tc.notes) {
				t.Errorf("got %+v %q, want %+v %q", got, notes, tc.want, tc.notes)
			}
		})
	}
}

func TestParseCoursierInline(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        []coursierCredential
		note        string
	}{
		{"bare host", "repo.example.com alice:s3:cret", []coursierCredential{{host: "repo.example.com", username: "alice", password: "s3:cret"}}, ""},
		{"scheme, port and realm", "https://repo.example.com:8443(Corp Realm) bob smith:p w",
			[]coursierCredential{{scheme: "https", host: "repo.example.com", port: "8443", realm: "Corp Realm", username: "bob smith", password: "p w"}}, ""},
		{"several lines", "\n  a.example u:p\r\n\nb.example v:q\n",
			[]coursierCredential{{host: "a.example", username: "u", password: "p"}, {host: "b.example", username: "v", password: "q"}}, ""},
		{"one malformed line drops all", "a.example u:p\nb.example nopassword-secret", nil, `COURSIER_CREDENTIALS ignored: entry 2 is not "host user:password"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, notes := parseCoursierInline(tc.value)
			for i := range got {
				got[i].written = ""
			}
			for i := range tc.want {
				tc.want[i].httpsOnly, tc.want[i].auto, tc.want[i].optional, tc.want[i].source = true, true, true, "COURSIER_CREDENTIALS"
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if strings.Join(notes, "|") != tc.note {
				t.Errorf("notes %q, want %q", notes, tc.note)
			}
		})
	}
}

func TestCoursierMatches(t *testing.T) {
	for _, tc := range []struct {
		host string
		opts string // properties added to the entry
		url  string
		want bool
	}{
		{"repo.example.com", "", "https://repo.example.com/m2/", true},
		{"repo.example.com", "", "https://REPO.example.com:8443/m2/", true},
		{"repo.example.com", "", "http://repo.example.com/m2/", false}, // https-only by default
		{"repo.example.com", "https-only=false", "http://repo.example.com/m2/", true},
		{"repo.example.com", "", "https://other.example.com/", false},
		{"repo.example.com", "", "https://sub.repo.example.com/", false},
		{"repo.example.com:8443", "", "https://repo.example.com:8443/", true},
		{"repo.example.com:8443", "", "https://repo.example.com/", false},
		{"http://127.0.0.1:8080", "", "http://127.0.0.1:8080/m2/", true}, // a scheme overrides https-only
		{"http://127.0.0.1:8080", "", "http://127.0.0.1:8081/m2/", false},
		{"http://127.0.0.1:8080", "", "https://127.0.0.1:8080/m2/", false},
		{"https://repo.example.com", "", "https://repo.example.com:443/", true},
		{"https://repo.example.com", "", "https://repo.example.com:8443/", false},
		{"[::1]", "https-only=false", "http://[::1]:8080/", true},
		{"repo.example.com", "auto=false", "https://repo.example.com/", false},
	} {
		text := "r.host=" + tc.host + "\nr.username=u\nr.password=p\n"
		if tc.opts != "" {
			text += "r." + tc.opts + "\n"
		}
		creds, _ := parseCoursierProperties(text, "f")
		u, _ := url.Parse(tc.url)
		if got := len(creds) == 1 && creds[0].matches(u); got != tc.want {
			t.Errorf("%s %s with %s: got %v", tc.host, tc.opts, tc.url, got)
		}
	}
}

func TestCoursierFile(t *testing.T) {
	for _, tc := range []struct {
		value, goos, path string
		file              bool
	}{
		{"/etc/creds.properties", "linux", "/etc/creds.properties", true},
		{"file:///etc/creds.properties", "linux", "/etc/creds.properties", true},
		{"file:///C:/creds.properties", "windows", `C:\creds.properties`, true},
		{`C:\Users\me\creds.properties`, "windows", `C:\Users\me\creds.properties`, true},
		{`C:\Users\me\creds.properties`, "linux", "", false},
		{"repo.example.com u:p", "windows", "", false},
	} {
		path, file, err := coursierFile(tc.value, tc.goos)
		if err != nil || path != tc.path || file != tc.file {
			t.Errorf("%s on %s: got %q %v %v", tc.value, tc.goos, path, file, err)
		}
	}
}

func TestReadCoursier(t *testing.T) {
	dir := t.TempDir()
	entry := func(prefix, host, user string) string {
		return prefix + ".host=" + host + "\n" + prefix + ".username=" + user + "\n" + prefix + ".password=p\n"
	}
	writeFile(t, filepath.Join(dir, "credentials.properties"), entry("a", "main.example", "main"))
	writeFile(t, filepath.Join(dir, "credentials", "extra.properties"), entry("a", "extra.example", "extra"))
	writeFile(t, filepath.Join(dir, "credentials", ".hidden.properties"), entry("a", "hidden.example", "hidden"))
	writeFile(t, filepath.Join(dir, "credentials", "notes.txt"), entry("a", "txt.example", "txt"))
	writeFile(t, filepath.Join(dir, "inline-file"), entry("a", "file.example", "file"))
	users := func(creds []coursierCredential) string {
		var names []string
		for _, c := range creds {
			names = append(names, c.username)
		}
		return strings.Join(names, ",")
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"config dir", map[string]string{"COURSIER_CONFIG_DIR": dir}, "main,extra"},
		{"inline replaces the files", map[string]string{"COURSIER_CONFIG_DIR": dir, "COURSIER_CREDENTIALS": "  x.example inline:p"}, "inline"},
		{"file replaces the files", map[string]string{"COURSIER_CONFIG_DIR": dir, "COURSIER_CREDENTIALS": filepath.Join(dir, "inline-file")}, "file"},
		{"file: URL", map[string]string{"COURSIER_CREDENTIALS": fileURL(filepath.Join(dir, "inline-file"))}, "file"},
		{"missing file", map[string]string{"COURSIER_CONFIG_DIR": dir, "COURSIER_CREDENTIALS": fileURL(filepath.Join(dir, "absent"))}, ""},
		{"set but empty replaces the files", map[string]string{"COURSIER_CONFIG_DIR": dir, "COURSIER_CREDENTIALS": ""}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds, notes := readCoursier(runtime.GOOS, t.TempDir(), lookupEnv(tc.env))
			if got := users(creds); got != tc.want || len(notes) != 0 {
				t.Errorf("got %q %q, want %q", got, notes, tc.want)
			}
		})
	}
}

// coursier takes a credentials folder it cannot list as one without files,
// and so does jvmup, but with a note, which the hint of a rejected lookup
// shows (#149); a file named credentials is no folder and gets none.
// Before, the folder was skipped without a word.
func TestReadCoursierUnreadableFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder the user cannot list")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "credentials.properties"), "a.host=main.example\na.username=main\na.password=p\n")
	writeFile(t, filepath.Join(dir, "credentials", "extra.properties"), "a.host=extra.example\na.username=extra\na.password=p\n")
	folder := filepath.Join(dir, "credentials")
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(folder, 0o700) })
	creds, notes := readCoursier(runtime.GOOS, t.TempDir(), lookupEnv(map[string]string{"COURSIER_CONFIG_DIR": dir}))
	if len(creds) != 1 || creds[0].username != "main" || !reflect.DeepEqual(notes, []string{"coursier credentials folder cannot be read"}) {
		t.Errorf("got %v %q", creds, notes)
	}
	s := &settings{notes: notes}
	if hint := s.authHint(http.StatusUnauthorized, "", nil, server{}, ""); !strings.Contains(hint, "coursier credentials folder cannot be read") {
		t.Errorf("hint %q", hint)
	}

	other := t.TempDir()
	writeFile(t, filepath.Join(other, "credentials"), "not a folder\n")
	if _, notes := readCoursier(runtime.GOOS, t.TempDir(), lookupEnv(map[string]string{"COURSIER_CONFIG_DIR": other})); len(notes) != 0 {
		t.Errorf("a file named credentials: notes %q", notes)
	}
}

func TestReadGradleProperties(t *testing.T) {
	project, userHome, home := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(project, "gradle.properties"), "aUsername=project\nbUsername=project\ncUsername=project\n")
	writeFile(t, filepath.Join(userHome, "gradle.properties"), "bUsername=user-home\ncUsername=user-home\n")
	writeFile(t, filepath.Join(home, ".gradle", "gradle.properties"), "dUsername=default-home\n")
	environ := []string{"ORG_GRADLE_PROJECT_cUsername=env", "ORG_GRADLE_PROJECT_=x", "OTHER=y"}
	props, notes := readGradleProperties(project, home, env(map[string]string{"GRADLE_USER_HOME": userHome}), environ)
	got := map[string]string{}
	for k, v := range props {
		got[k] = v.value + " from " + v.source
	}
	want := map[string]string{
		"aUsername": "project from the project's gradle.properties",
		"bUsername": "user-home from Gradle user home gradle.properties",
		"cUsername": "env from ORG_GRADLE_PROJECT_cUsername",
	}
	if !reflect.DeepEqual(got, want) || len(notes) != 0 {
		t.Errorf("got %q %q", got, notes)
	}
	// GRADLE_USER_HOME defaults to ~/.gradle; no project directory is fine.
	props, _ = readGradleProperties("", home, env(nil), nil)
	if props["dUsername"].value != "default-home" || len(props) != 1 {
		t.Errorf("default user home: %+v", props)
	}
}

func TestGradleIdentity(t *testing.T) {
	for id, want := range map[string]bool{
		"mySecure": true, "corp2": true, "Ünïcode": true,
		"": false, "my-secure": false, "my secure": false, "my_secure": false,
		"maven": false, "maven2": false, "ivy": false, "ivy3": false, "MavenRepo": false, "Google": false, "MavenLocal": false,
		"Gradle Central Plugin Repository": false, "mavenCorp": true,
	} {
		if got := gradleIdentity(id); got != want {
			t.Errorf("%q: got %v", id, got)
		}
	}
}

func TestCredentialPrecedence(t *testing.T) {
	u, _ := url.Parse("https://repo.example.com/m2/")
	sbt := map[string]server{"repo.example.com": {Username: "sbt", Password: "p", source: "sbt credentials file .credentials"}}
	coursier, _ := parseCoursierInline("repo.example.com coursier:p\nother.example nope:p")
	realmOnly, _ := parseCoursierInline("repo.example.com(Corp) realm:p")
	servers := []server{{ID: "corp", Username: "maven", Password: "p"}}
	gradle := map[string]gradleProperty{"corpUsername": {"gradle", "g"}, "corpPassword": {"p", "g"}, "halfUsername": {"x", "g"},
		"emptyUsername": {"", "g"}, "emptyPassword": {"", "g"}}
	unsent := []model.Credential{{RepositoryID: "corp", Unsent: true, Source: "Gradle's credentials for repository corp"}}
	for _, tc := range []struct {
		name     string
		s        settings
		id       string
		declared bool
		env      map[string]string
		want     string // username and source
	}{
		{"nothing", settings{}, "corp", true, nil, " from "},
		{"sbt by host", settings{hosts: sbt}, "corp", true, nil, "sbt from sbt credentials file .credentials"},
		{"coursier over sbt", settings{hosts: sbt, coursier: coursier}, "corp", true, nil, "coursier from COURSIER_CREDENTIALS"},
		{"realm entries wait for a challenge", settings{coursier: realmOnly}, "corp", true, nil, " from "},
		{"settings.xml over coursier", settings{coursier: coursier, Servers: servers}, "corp", true, nil, "maven from settings.xml server corp"},
		{"Gradle over settings.xml", settings{coursier: coursier, Servers: servers, gradle: gradle}, "corp", true, nil,
			"gradle from Gradle properties corpUsername and corpPassword"},
		{"Gradle not for a mirror", settings{Servers: servers, gradle: gradle}, "corp", false, nil, "maven from settings.xml server corp"},
		{"Gradle needs both properties", settings{coursier: coursier, gradle: gradle}, "half", true, nil, "coursier from COURSIER_CREDENTIALS"},
		{"empty Gradle properties are placeholders", settings{coursier: coursier, gradle: gradle}, "empty", true, nil, "coursier from COURSIER_CREDENTIALS"},
		{"Gradle only for Gradle builds", settings{coursier: coursier}, "corp", true, nil, "coursier from COURSIER_CREDENTIALS"},
		{"environment over everything", settings{coursier: coursier, Servers: servers, gradle: gradle}, "corp", true,
			map[string]string{"JVMUP_REPO_CORP_USERNAME": "env"}, "env from JVMUP_REPO_CORP_USERNAME"},
		// Gradle sends neither its HTTP header credentials without an
		// HttpHeaderAuthentication nor the repository's Gradle properties
		// (#119).
		{"Gradle's unsent credentials over everything", settings{coursier: coursier, Servers: servers, gradle: gradle, build: unsent}, "corp", true, nil,
			" from Gradle's credentials for repository corp"},
		{"environment over Gradle's unsent credentials", settings{gradle: gradle, build: unsent}, "corp", true,
			map[string]string{"JVMUP_REPO_CORP_USERNAME": "env"}, "env from JVMUP_REPO_CORP_USERNAME"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			c, _ := tc.s.credentials(tc.id, u, tc.declared)
			if got := c.Username + " from " + c.source; got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			// Gradle sends its properties' username and password, without
			// the repository's authentication { }, after a Basic 401 (#147),
			// as jvmup does a server's that the tool does not read (#291).
			if waits := strings.HasPrefix(c.source, "Gradle properties") || strings.HasPrefix(c.source, "settings.xml"); c.afterBasic != waits {
				t.Errorf("afterBasic %v", c.afterBasic)
			}
		})
	}
}

func TestAuthHint(t *testing.T) {
	gradle := settings{gradle: map[string]gradleProperty{}}
	notes := settings{notes: []string{"COURSIER_CREDENTIALS ignored: entry 1 is not \"host user:password\""}}
	sent := server{Username: "u", Password: "topsecret", source: "settings.xml server corp"}
	for _, tc := range []struct {
		name   string
		s      settings
		status int
		id     string
		sent   server
		note   string
		want   string
	}{
		{"not an auth status", settings{}, 500, "corp", server{}, "", ""},
		{"none sent", settings{}, 401, "corp-releases", server{}, "",
			" (no credentials found; set JVMUP_REPO_CORP_RELEASES_USERNAME and JVMUP_REPO_CORP_RELEASES_PASSWORD)"},
		{"none sent, Gradle", gradle, 401, "mySecure", server{}, "",
			" (no credentials found; set JVMUP_REPO_MYSECURE_USERNAME and JVMUP_REPO_MYSECURE_PASSWORD, or the Gradle properties mySecureUsername and mySecurePassword)"},
		{"none sent, Gradle name without properties", gradle, 403, "maven2", server{}, "",
			" (no credentials found; set JVMUP_REPO_MAVEN2_USERNAME and JVMUP_REPO_MAVEN2_PASSWORD)"},
		{"skipped source", notes, 401, "corp", server{}, "",
			" (COURSIER_CREDENTIALS ignored: entry 1 is not \"host user:password\"; no credentials found; set JVMUP_REPO_CORP_USERNAME and JVMUP_REPO_CORP_PASSWORD)"},
		// Gradle sends nothing for HTTP header credentials without an
		// HttpHeaderAuthentication, nor the Gradle properties (#119).
		{"unsent, Gradle", gradle, 401, "mySecure", server{unsent: true, source: "Gradle's credentials for repository mySecure"}, "",
			" (Gradle's credentials for repository mySecure are an HTTP header that Gradle does not send without authentication { header(HttpHeaderAuthentication) }; add it, or set JVMUP_REPO_MYSECURE_USERNAME and JVMUP_REPO_MYSECURE_PASSWORD)"},
		{"no ID", settings{}, 401, "", server{}, "", ""},
		{"rejected", settings{}, 401, "corp", sent, "", " (credentials from settings.xml server corp were rejected)"},
		{"forbidden", settings{}, 403, "corp", sent, "", " (credentials from settings.xml server corp have no access)"},
		{"ignored settings.xml entry", settings{}, 401, "corp", server{}, "settings.xml server corp ignored: ${env.X} is not defined",
			" (settings.xml server corp ignored: ${env.X} is not defined)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.s.authHint(tc.status, tc.id, nil, tc.sent, tc.note)
			if got != tc.want || strings.Contains(got, "topsecret") {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBasicRealm(t *testing.T) {
	for _, tc := range []struct {
		headers []string
		want    string
	}{
		{[]string{`Basic realm="Artifactory Realm"`}, "Artifactory Realm"},
		{[]string{`Bearer realm="token"`, `basic charset="UTF-8", realm="Corp"`}, "Corp"},
		{[]string{`Basic`}, ""},
		{nil, ""},
		// The Basic challenge after another in the same field, and a realm
		// with spaces around its = (RFC 9110's BWS) (#56).
		{[]string{`Bearer realm="token", Basic realm="Corp"`}, "Corp"},
		{[]string{`Basic realm = "Corp"`}, "Corp"},
	} {
		b, _ := firstBasic(tc.headers)
		if got := b.Params["realm"]; got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.headers, got, tc.want)
		}
	}
}

// authServer serves fixture to user:pass and answers 401 with a Basic realm
// challenge otherwise.
func authServer(t *testing.T, user, pass, realm string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="`+realm+`"`)
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestCoursierRealmChallenge(t *testing.T) {
	s := authServer(t, "u", "p", "Corp")
	for _, tc := range []struct {
		name, inline string
		ok           bool
		requests     int
	}{
		{"matching realm", s.URL + "(Corp) u:p", true, 2},
		{"other realm", s.URL + "(Other) u:p", false, 1},
		{"no realm is sent at once", s.URL + " u:p", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				s.Config.Handler.ServeHTTP(w, r)
			}))
			defer counting.Close()
			t.Setenv("COURSIER_CREDENTIALS", strings.ReplaceAll(tc.inline, s.URL, counting.URL))
			vs, err := NewClient(Options{HomeDir: t.TempDir()}).Versions(t.Context(), model.Repository{ID: "corp", URL: counting.URL}, "g", "a")
			if n := int(requests.Load()); (err == nil && len(vs) == 2) != tc.ok || n != tc.requests {
				t.Fatalf("got %v %v after %d requests", vs, err, n)
			}
		})
	}
}

func TestCoursierRedirect(t *testing.T) {
	for _, tc := range []struct {
		name, opts string
		forwarded  bool
	}{
		{"not forwarded by default", "", false},
		{"pass-on-redirect", "r.pass-on-redirect=true\n", true},
		{"pass-on-redirect needs HTTPS", "r.pass-on-redirect=true\nr.https-only=true\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var targetAuth atomic.Bool
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _, ok := r.BasicAuth()
				targetAuth.Store(ok)
				fmt.Fprint(w, fixture)
			}))
			defer target.Close()
			start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, _, ok := r.BasicAuth(); !ok {
					w.WriteHeader(401)
					return
				}
				http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
			}))
			defer start.Close()
			dir := t.TempDir()
			host := start.URL // with a scheme, https-only does not apply to the start
			// The target is plain HTTP: forwarding there needs https-only=false
			// unless the entry is only for HTTPS.
			opts := tc.opts
			if !strings.Contains(opts, "https-only") {
				opts += "r.https-only=false\n"
			}
			writeFile(t, filepath.Join(dir, "credentials.properties"), "r.host="+host+"\nr.username=u\nr.password=p\n"+opts)
			t.Setenv("COURSIER_CONFIG_DIR", dir)
			vs, err := NewClient(Options{HomeDir: t.TempDir()}).Versions(t.Context(), model.Repository{ID: "corp", URL: start.URL}, "g", "a")
			if err != nil || len(vs) != 2 || targetAuth.Load() != tc.forwarded {
				t.Fatalf("got %v %v, credentials forwarded: %v", vs, err, targetAuth.Load())
			}
		})
	}
}

func TestGradleCredentialsInClient(t *testing.T) {
	s := authServer(t, "gradle-user", "gradle-pass", "Corp")
	project := t.TempDir()
	writeFile(t, filepath.Join(project, "gradle.properties"), "mySecureUsername=gradle-user\nmySecurePassword=gradle-pass\n")
	for _, tc := range []struct {
		name, tool string
		mirrored   bool
		ok         bool
	}{
		{"Gradle build", "gradle", false, true},
		{"Maven build", "maven", false, false},
		{"mirrored", "gradle", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			repo := model.Repository{ID: "mySecure", URL: s.URL}
			if tc.mirrored {
				// The mirror has the same ID; its credentials must come from settings.xml.
				writeFile(t, filepath.Join(home, ".m2", "settings.xml"), `<settings><mirrors><mirror><id>mySecure</id><mirrorOf>*</mirrorOf><url>`+s.URL+`</url></mirror></mirrors></settings>`)
				repo = model.Repository{ID: "origin", URL: "https://origin.invalid/"}
			}
			vs, err := NewClient(Options{HomeDir: home, Tool: tc.tool, ProjectDir: project}).Versions(t.Context(), repo, "g", "a")
			if (err == nil && len(vs) == 2) != tc.ok {
				t.Fatal(vs, err)
			}
			if err != nil && strings.Contains(err.Error(), "gradle-pass") {
				t.Fatal(err)
			}
		})
	}
}

// The JDK's HttpClient answers the first header field whose first key
// (HeaderParser) is Basic, in UTF-8 when that field has a key charset
// with the value UTF-8 anywhere, a Digest challenge's too; a charset with
// spaces around its '=' is none. Over HTTP/1.1 a tab is a space; over
// HTTP/2 it stays (#56, #74; observed with JDK 21.0.13 and 25 through a
// logging repository, over HTTP/1.1 and HTTP/2).
func TestJDKBasicChallenge(t *testing.T) {
	for _, tc := range []struct {
		headers         []string
		basic, utf8, h2 bool
	}{
		{headers: []string{`Digest realm="corp, Basic realm=x", nonce="n"`}},
		{headers: []string{`Digest realm="a\", Basic charset=UTF-8 x", qop="auth"`}},
		{headers: []string{`Digest realm="d", nonce="n", Basic realm="b", charset="UTF-8"`}},
		{headers: []string{`Negotiate abc==, Basic realm="b"`}},
		{headers: []string{`Digest realm="d"`, `Basic realm="b", charset="UTF-8"`}, basic: true, utf8: true},
		{headers: []string{`Bearer realm="token"`, `basic charset="utf-8", realm="Corp, Inc"`}, basic: true, utf8: true},
		{headers: []string{`Basic realm="r" , charset = UTF-8`}, basic: true},
		{headers: []string{`Basic realm="r", Digest charset=UTF-8`}, basic: true, utf8: true},
		{headers: []string{`Basic realm="r", charset="UTF-8", realm=x`}, basic: true, utf8: true},
		{headers: []string{`Basic realm="R1", charset="UTF-8"`, `Basic realm="R2"`}, basic: true, utf8: true},
		{headers: []string{"Basic\trealm=\"r\", charset=UTF-8"}, h2: true},
		{headers: []string{"\tBasic realm=r, charset=UTF-8"}, h2: true, basic: true, utf8: true},
		{headers: []string{`Basic`}, basic: true},
		{headers: []string{`Basicx realm="r"`}},
		// The JDK reads the first key of the field, whatever follows it.
		{headers: []string{`Basic realm="unterminated`}, basic: true},
		{headers: []string{`Basic realm="r" junk`}, basic: true},
		{headers: []string{`Basic="x"`}, basic: true},
		{headers: []string{`Basic=basic=x`}, basic: true},
		{headers: []string{`Basic,realm=x`}, basic: true},
		{headers: []string{"Basic\trealm=\"r\", charset=UTF-8"}, basic: true, utf8: true},
		{headers: []string{"\tBasic realm=r"}, basic: true},
		// No key Basic: it is not the field's first key.
		{headers: []string{`Basic;x`}},
		{headers: []string{`Basic/x r=1`}},
		{headers: []string{`=Basic`}},
		{headers: []string{`Basic=x=y`}},
		{headers: []string{`, Basic realm=x`}},
		{headers: []string{`"Basic"`}},
		{headers: []string{`(Basic realm=r`}},
		{headers: []string{`Negotiate, Basic realm="p"`}},
		{headers: []string{`Digest realm="p", Basic = "x"`}},
		{headers: []string{`realm="x"`, `Basic=`}, basic: true},
		// The charset of the field the JDK answers.
		{headers: []string{`Digest charset=UTF-8, Basic realm=x`, `Basic realm="r"`}, basic: true},
		{headers: []string{`Digest realm="d", Basic charset=UTF-8`, `Basic realm="r"`}, basic: true},
		{headers: []string{`Basic charset=ISO-8859-1, charset=UTF-8`}, basic: true},
	} {
		basic, utf8 := jdkBasic(tc.headers, tc.h2)
		if basic != tc.basic {
			t.Errorf("%q: basic %v", tc.headers, basic)
		}
		if utf8 != tc.utf8 {
			t.Errorf("%q: UTF-8 %v", tc.headers, utf8)
		}
	}
}
