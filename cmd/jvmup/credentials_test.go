package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// End-to-end checks of credentials and mirrors: jvmup check --model against
// local HTTP repositories, with settings read from a temporary home folder.

const (
	e2eUser = "e2e-user-7f3a"
	e2ePass = "e2e-pass-91c2"
)

// authRepo serves org.e2e:lib (versions 1.0 and 1.1) to requests that
// authenticate as e2eUser. It records whether each request carried an
// Authorization header.
type authRepo struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string // "path auth=yes|no"
}

func newAuthRepo(t *testing.T, requireAuth bool) *authRepo {
	t.Helper()
	r := &authRepo{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		user, pass, ok := req.BasicAuth()
		r.mu.Lock()
		r.asked = append(r.asked, fmt.Sprintf("%s auth=%v", req.URL.Path, req.Header.Get("Authorization") != ""))
		r.mu.Unlock()
		if requireAuth && (!ok || user != e2eUser || pass != e2ePass) {
			w.Header().Set("WWW-Authenticate", `Basic realm="e2e"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if req.URL.Path != "/org/e2e/lib/maven-metadata.xml" {
			http.NotFound(w, req)
			return
		}
		fmt.Fprint(w, "<metadata><versioning><versions><version>1.0</version><version>1.1</version></versions></versioning></metadata>")
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *authRepo) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asked...)
}

// e2eHome makes a temporary home folder the only source of settings,
// including coursier's per-OS config folder and the Gradle user home, and
// returns it. Files are relative to it.
func e2eHome(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "COURSIER_CREDENTIALS" || k == "COURSIER_CONFIG_DIR" || k == "GRADLE_USER_HOME" ||
			strings.HasPrefix(k, "ORG_GRADLE_PROJECT_") || strings.HasPrefix(k, "JVMUP_REPO_") {
			unsetenv(t, k)
		}
	}
	writeHomeFiles(t, home, files)
	return home
}

// writeHomeFiles writes files, named with forward slashes relative to home.
func writeHomeFiles(t *testing.T, home string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// unsetenv unsets an environment variable until the test ends.
func unsetenv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	os.Unsetenv(name)
}

func e2eModel(t *testing.T, id, repoURL string) string {
	t.Helper()
	return e2eToolModel(t, "test", "", id, repoURL)
}

// e2eToolModel writes a model exported by tool from the build in root.
func e2eToolModel(t *testing.T, tool, root, id, repoURL string) string {
	t.Helper()
	repo, err := json.Marshal(map[string]string{"id": id, "url": repoURL})
	if err != nil {
		t.Fatal(err)
	}
	header, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": tool, "root": root})
	if err != nil {
		t.Fatal(err)
	}
	m := string(header[:len(header)-1]) + `,"modules":[{"name":"app","repositories":[` + string(repo) + `],
	  "dependencies":[{"group":"org.e2e","artifact":"lib","version":"1.0"}]}]}`
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, []byte(m), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type e2eResult struct {
	Results []struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
		Latest string `json:"latest"`
	} `json:"results"`
	Errors []string `json:"errors"`
}

// e2eCheck runs the check in every format and fails if any output contains
// a secret. It returns the decoded JSON report.
func e2eCheck(t *testing.T, model string, secrets ...string) e2eResult {
	t.Helper()
	var report e2eResult
	for _, format := range []string{"text", "markdown", "json"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"check", "--model", model, "--format", format, "--show-current", "--no-color", "--timeout", "10s"}, &stdout, &stderr); code != 0 {
			t.Fatalf("%s: exit %d\n%s%s", format, code, stdout.String(), stderr.String())
		}
		out := stdout.String() + stderr.String()
		for _, secret := range append(secrets, e2ePass) {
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
	if len(report.Results) != 1 {
		t.Fatalf("results: %+v", report)
	}
	return report
}

func wantUpdate(t *testing.T, r e2eResult) {
	t.Helper()
	if r.Results[0].Status != "outdated" || r.Results[0].Latest != "1.1" || len(r.Errors) != 0 {
		t.Fatalf("want an update to 1.1, got %+v", r)
	}
}

// wantDenied checks that a refused repository is an error and an unchecked
// result, never "missing".
func wantDenied(t *testing.T, r e2eResult, errorParts ...string) {
	t.Helper()
	if r.Results[0].Status != "unchecked" || r.Results[0].Reason != "repository lookup failed" || len(r.Errors) != 1 {
		t.Fatalf("want an unchecked result and one error, got %+v", r)
	}
	for _, part := range append(errorParts, "HTTP 401") {
		if !strings.Contains(r.Errors[0], part) {
			t.Errorf("error %q does not mention %q", r.Errors[0], part)
		}
	}
}

func settingsXML(servers, mirrors string) string {
	return "<settings><servers>" + servers + "</servers><mirrors>" + mirrors + "</mirrors></settings>"
}

func serverXML(id, user, pass string) string {
	return "<server><id>" + id + "</id><username>" + user + "</username><password>" + pass + "</password></server>"
}

func mirrorXML(id, of, url string) string {
	return "<mirror><id>" + id + "</id><mirrorOf>" + of + "</mirrorOf><url>" + url + "</url></mirror>"
}

func TestCredentialsEndToEnd(t *testing.T) {
	repo := newAuthRepo(t, true)
	sbtCredentials := func(host string) string {
		return "realm=Private\nhost=" + host + "\nuser=" + e2eUser + "\npassword=" + e2ePass + "\n"
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		env   map[string]string
		unset []string
		want  func(*testing.T, e2eResult)
	}{
		{"settings.xml server by ID",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("e2e-private", e2eUser, e2ePass), "")}, nil, nil, wantUpdate},
		{"settings.xml server for another ID is not used",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("other", e2eUser, e2ePass), "")}, nil, nil,
			func(t *testing.T, r e2eResult) { wantDenied(t, r, "e2e-private") }},
		{"environment overrides settings.xml",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("e2e-private", e2eUser, "wrong-e2e-pass"), "")},
			map[string]string{"JVMUP_REPO_E2E_PRIVATE_USERNAME": e2eUser, "JVMUP_REPO_E2E_PRIVATE_PASSWORD": e2ePass}, nil, wantUpdate},
		{"environment only", nil,
			map[string]string{"JVMUP_REPO_E2E_PRIVATE_USERNAME": e2eUser, "JVMUP_REPO_E2E_PRIVATE_PASSWORD": e2ePass}, nil, wantUpdate},
		{"${env.X} in settings.xml",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("e2e-private", "${env.E2E_USER}", "${env.E2E_TOKEN}"), "")},
			map[string]string{"E2E_USER": e2eUser, "E2E_TOKEN": e2ePass}, nil, wantUpdate},
		{"${env.X} not set",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("e2e-private", e2eUser, "${env.E2E_UNSET_TOKEN}"), "")}, nil,
			[]string{"E2E_UNSET_TOKEN"},
			func(t *testing.T, r e2eResult) { wantDenied(t, r, "E2E_UNSET_TOKEN") }},
		{"sbt credentials by host",
			map[string]string{".sbt/.credentials": sbtCredentials("127.0.0.1")}, nil, nil, wantUpdate},
		{"sbt credentials in another file name",
			map[string]string{".sbt/corp-credentials.properties": sbtCredentials("127.0.0.1")}, nil, nil, wantUpdate},
		{"sbt credentials for another host are not used",
			map[string]string{".sbt/.credentials": sbtCredentials("repo.example.com")}, nil, nil,
			func(t *testing.T, r e2eResult) { wantDenied(t, r) }},
		{"wrong password",
			map[string]string{".m2/settings.xml": settingsXML(serverXML("e2e-private", e2eUser, "wrong-e2e-pass"), "")}, nil, nil,
			func(t *testing.T, r e2eResult) { wantDenied(t, r, "e2e-private") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e2eHome(t, tc.files)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			for _, k := range tc.unset {
				unsetenv(t, k)
			}
			tc.want(t, e2eCheck(t, e2eModel(t, "e2e-private", repo.URL), "wrong-e2e-pass"))
		})
	}
}

func TestMirrorsEndToEnd(t *testing.T) {
	mirror := newAuthRepo(t, true)
	// The origin is never asked: its host does not resolve.
	const origin = "https://origin.e2e.invalid/maven2/"
	for _, tc := range []struct {
		name     string
		id, url  string
		settings string
		want     func(*testing.T, e2eResult)
	}{
		{"exact ID", "e2e-origin", origin,
			settingsXML(serverXML("e2e-mirror", e2eUser, e2ePass), mirrorXML("e2e-mirror", "e2e-origin", mirror.URL)), wantUpdate},
		{"exact ID wins over *", "e2e-origin", origin,
			settingsXML(serverXML("e2e-mirror", e2eUser, e2ePass), mirrorXML("dead", "*", "http://127.0.0.1:1/")+mirrorXML("e2e-mirror", "e2e-origin", mirror.URL)), wantUpdate},
		{"*", "e2e-origin", origin,
			settingsXML(serverXML("e2e-mirror", e2eUser, e2ePass), mirrorXML("e2e-mirror", "*", mirror.URL)), wantUpdate},
		{"external:*", "e2e-origin", origin,
			settingsXML(serverXML("e2e-mirror", e2eUser, e2ePass), mirrorXML("e2e-mirror", "external:*", mirror.URL)), wantUpdate},
		{"external:* leaves localhost alone", "e2e-local", mirror.URL,
			settingsXML(serverXML("e2e-local", e2eUser, e2ePass), mirrorXML("dead", "external:*", "http://127.0.0.1:1/")), wantUpdate},
		{"!id excludes the repository", "e2e-local", mirror.URL,
			settingsXML(serverXML("e2e-local", e2eUser, e2ePass), mirrorXML("dead", "*,!e2e-local", "http://127.0.0.1:1/")), wantUpdate},
		{"credentials of the mirror, not the origin", "e2e-origin", origin,
			settingsXML(serverXML("e2e-origin", e2eUser, e2ePass), mirrorXML("e2e-mirror", "*", mirror.URL)),
			func(t *testing.T, r e2eResult) { wantDenied(t, r, "e2e-origin via mirror e2e-mirror") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e2eHome(t, map[string]string{".m2/settings.xml": tc.settings})
			tc.want(t, e2eCheck(t, e2eModel(t, tc.id, tc.url)))
		})
	}
}

func TestUserinfoNeverPrinted(t *testing.T) {
	repo := newAuthRepo(t, true)
	u, err := url.Parse(repo.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, pass string
		want       func(*testing.T, e2eResult)
	}{
		{"accepted", e2ePass, wantUpdate},
		{"refused", "wrong-e2e-pass", func(t *testing.T, r e2eResult) { wantDenied(t, r) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e2eHome(t, nil)
			withUser := *u
			withUser.User = url.UserPassword(e2eUser, tc.pass)
			// The ID is empty, so messages name the repository by its host.
			tc.want(t, e2eCheck(t, e2eModel(t, "", withUser.String()), e2eUser, "wrong-e2e-pass"))
		})
	}
}

func TestRedirectToAnotherHostDropsAuthorization(t *testing.T) {
	target := newAuthRepo(t, false)
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != e2eUser || pass != e2ePass {
			w.Header().Set("WWW-Authenticate", `Basic realm="e2e"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(start.Close)
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML(serverXML("e2e-private", e2eUser, e2ePass), "")})
	wantUpdate(t, e2eCheck(t, e2eModel(t, "e2e-private", start.URL)))
	asked := target.requests()
	if len(asked) == 0 {
		t.Fatal("redirect target never asked")
	}
	for _, a := range asked {
		if strings.HasSuffix(a, "auth=true") {
			t.Errorf("credentials sent to another host: %v", asked)
		}
	}
}

// coursierDir is where coursier looks for credentials.properties in the
// home e2eHome set up: the config folder of each OS.
func coursierDir(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Coursier")
	case "windows":
		return filepath.Join(home, "AppData", "Roaming", "Coursier", "config")
	}
	return filepath.Join(home, ".config", "coursier")
}

// wantNoAuth checks that no request to repo carried credentials.
func wantNoAuth(t *testing.T, repo *authRepo) {
	t.Helper()
	for _, a := range repo.requests() {
		if strings.HasSuffix(a, "auth=true") {
			t.Errorf("credentials sent: %v", repo.requests())
		}
	}
}

func TestCoursierCredentialsEndToEnd(t *testing.T) {
	update := func(t *testing.T, r e2eResult, _ *authRepo) { wantUpdate(t, r) }
	deniedNoAuth := func(t *testing.T, r e2eResult, repo *authRepo) {
		wantDenied(t, r, "no credentials found; set JVMUP_REPO_E2E_PRIVATE_USERNAME")
		wantNoAuth(t, repo)
	}
	entry := func(host string, extra ...string) string {
		s := "e2e.host=" + host + "\ne2e.username=" + e2eUser + "\ne2e.password=" + e2ePass + "\n"
		for _, e := range extra {
			s += "e2e." + e + "\n"
		}
		return s
	}
	for _, tc := range []struct {
		name string
		// files and env may use {url} (http://127.0.0.1:port), {host}
		// (127.0.0.1), {coursier} (the default folder, relative to home)
		// and {home}.
		files map[string]string
		env   map[string]string
		want  func(*testing.T, e2eResult, *authRepo)
	}{
		{"default file, host with scheme and port",
			map[string]string{"{coursier}/credentials.properties": entry("{url}")}, nil, update},
		{"default file, credentials folder",
			map[string]string{"{coursier}/credentials/corp.properties": entry("{url}")}, nil, update},
		{"bare host is HTTPS only by default",
			map[string]string{"{coursier}/credentials.properties": entry("{host}")}, nil, deniedNoAuth},
		{"bare host with https-only=false",
			map[string]string{"{coursier}/credentials.properties": entry("{host}", "https-only=false")}, nil, update},
		{"another port",
			map[string]string{"{coursier}/credentials.properties": entry("http://{host}:1")}, nil, deniedNoAuth},
		{"auto=false",
			map[string]string{"{coursier}/credentials.properties": entry("{url}", "auto=false")}, nil, deniedNoAuth},
		{"COURSIER_CONFIG_DIR",
			map[string]string{"elsewhere/credentials.properties": entry("{url}")},
			map[string]string{"COURSIER_CONFIG_DIR": "{home}/elsewhere"}, update},
		{"COURSIER_CREDENTIALS inline", nil,
			map[string]string{"COURSIER_CREDENTIALS": "{url} " + e2eUser + ":" + e2ePass}, update},
		{"COURSIER_CREDENTIALS file path",
			map[string]string{"creds.properties": entry("{url}")},
			map[string]string{"COURSIER_CREDENTIALS": "{home}/creds.properties"}, update},
		{"COURSIER_CREDENTIALS file: URL",
			map[string]string{"creds.properties": entry("{url}")},
			map[string]string{"COURSIER_CREDENTIALS": "{fileurl}/creds.properties"}, update},
		{"COURSIER_CREDENTIALS replaces the default file",
			map[string]string{"{coursier}/credentials.properties": entry("{url}")},
			map[string]string{"COURSIER_CREDENTIALS": "https://other.example " + e2eUser + ":" + e2ePass}, deniedNoAuth},
		{"realm sent after the challenge", nil,
			map[string]string{"COURSIER_CREDENTIALS": "{url}(e2e) " + e2eUser + ":" + e2ePass}, update},
		{"another realm", nil,
			map[string]string{"COURSIER_CREDENTIALS": "{url}(other) " + e2eUser + ":" + e2ePass}, deniedNoAuth},
		{"malformed COURSIER_CREDENTIALS", nil,
			map[string]string{"COURSIER_CREDENTIALS": "{url} " + e2eUser + ":" + e2ePass + "\nnot-a-credential-" + e2ePass},
			func(t *testing.T, r e2eResult, repo *authRepo) {
				wantDenied(t, r, "COURSIER_CREDENTIALS ignored: entry 2", "JVMUP_REPO_E2E_PRIVATE_USERNAME")
				wantNoAuth(t, repo)
			}},
		{"wrong password",
			map[string]string{"{coursier}/credentials.properties": strings.Replace(entry("{url}"), e2ePass, "wrong-e2e-pass", 1)}, nil,
			func(t *testing.T, r e2eResult, _ *authRepo) {
				wantDenied(t, r, "credentials from coursier credentials.properties were rejected")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newAuthRepo(t, true)
			u, err := url.Parse(repo.URL)
			if err != nil {
				t.Fatal(err)
			}
			home := e2eHome(t, nil)
			// file:///tmp/x, or file:///C:/Users/x on Windows.
			fileURL := "file://" + filepath.ToSlash(home)
			if !strings.HasPrefix(filepath.ToSlash(home), "/") {
				fileURL = "file:///" + filepath.ToSlash(home)
			}
			expand := strings.NewReplacer("{url}", repo.URL, "{host}", u.Hostname(), "{home}", home, "{fileurl}", fileURL).Replace
			files := map[string]string{}
			for name, content := range tc.files {
				rel, err := filepath.Rel(home, coursierDir(home))
				if err != nil {
					t.Fatal(err)
				}
				files[strings.Replace(name, "{coursier}", filepath.ToSlash(rel), 1)] = expand(content)
			}
			writeHomeFiles(t, home, files)
			for k, v := range tc.env {
				if strings.HasPrefix(v, "{home}") {
					v = filepath.FromSlash(v)
				}
				t.Setenv(k, expand(v))
			}
			tc.want(t, e2eCheck(t, e2eModel(t, "e2e-private", repo.URL), "wrong-e2e-pass"), repo)
		})
	}
}

func TestGradleCredentialsEndToEnd(t *testing.T) {
	props := func(id, pass string) string {
		return id + "Username=" + e2eUser + "\n" + id + "Password=" + pass + "\n"
	}
	for _, tc := range []struct {
		name, tool, id string
		// project is the build's gradle.properties; files are relative to home.
		project string
		files   map[string]string
		env     map[string]string
		want    func(*testing.T, e2eResult)
	}{
		{"project gradle.properties", "gradle", "e2eSecure", props("e2eSecure", e2ePass), nil, nil, wantUpdate},
		{"~/.gradle overrides the project", "gradle", "e2eSecure", props("e2eSecure", "wrong-e2e-pass"),
			map[string]string{".gradle/gradle.properties": props("e2eSecure", e2ePass)}, nil, wantUpdate},
		{"GRADLE_USER_HOME", "gradle", "e2eSecure", "",
			map[string]string{"gradle-home/gradle.properties": props("e2eSecure", e2ePass), ".gradle/gradle.properties": props("e2eSecure", "wrong-e2e-pass")},
			map[string]string{"GRADLE_USER_HOME": "{home}/gradle-home"}, wantUpdate},
		{"ORG_GRADLE_PROJECT_ overrides the files", "gradle", "e2eSecure", props("e2eSecure", "wrong-e2e-pass"),
			map[string]string{".gradle/gradle.properties": props("e2eSecure", "wrong-e2e-pass")},
			map[string]string{"ORG_GRADLE_PROJECT_e2eSecurePassword": e2ePass}, wantUpdate},
		{"Gradle properties override settings.xml", "gradle", "e2eSecure", props("e2eSecure", e2ePass),
			map[string]string{".m2/settings.xml": settingsXML(serverXML("e2eSecure", e2eUser, "wrong-e2e-pass"), "")}, nil, wantUpdate},
		{"JVMUP_REPO_ overrides Gradle properties", "gradle", "e2eSecure", props("e2eSecure", "wrong-e2e-pass"), nil,
			map[string]string{"JVMUP_REPO_E2ESECURE_PASSWORD": e2ePass}, wantUpdate},
		{"only for Gradle builds", "maven", "e2eSecure", props("e2eSecure", e2ePass), nil, nil,
			func(t *testing.T, r e2eResult) {
				wantDenied(t, r, "no credentials found; set JVMUP_REPO_E2ESECURE_USERNAME and JVMUP_REPO_E2ESECURE_PASSWORD)")
			}},
		{"not for a name Gradle made up", "gradle", "maven2", props("maven2", e2ePass), nil, nil,
			func(t *testing.T, r e2eResult) { wantDenied(t, r, "JVMUP_REPO_MAVEN2_USERNAME") }},
		{"explicit property names are unknown", "gradle", "e2eSecure",
			"artifactoryUser=" + e2eUser + "\nartifactoryPassword=" + e2ePass + "\n", nil, nil,
			func(t *testing.T, r e2eResult) {
				wantDenied(t, r, "JVMUP_REPO_E2ESECURE_USERNAME and JVMUP_REPO_E2ESECURE_PASSWORD, or the Gradle properties e2eSecureUsername and e2eSecurePassword")
			}},
		{"rejected", "gradle", "e2eSecure", props("e2eSecure", "wrong-e2e-pass"), nil, nil,
			func(t *testing.T, r e2eResult) {
				wantDenied(t, r, "credentials from Gradle properties e2eSecureUsername and e2eSecurePassword were rejected")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newAuthRepo(t, true)
			home := e2eHome(t, tc.files)
			project := t.TempDir()
			if tc.project != "" {
				writeHomeFiles(t, project, map[string]string{"gradle.properties": tc.project})
			}
			for k, v := range tc.env {
				t.Setenv(k, strings.Replace(filepath.FromSlash(v), "{home}", home, 1))
			}
			tc.want(t, e2eCheck(t, e2eToolModel(t, tc.tool, project, tc.id, repo.URL), "wrong-e2e-pass"))
		})
	}
}
