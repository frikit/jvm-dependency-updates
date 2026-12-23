package sbt

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/check"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/metadata"
	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

func TestReadCredentials(t *testing.T) {
	// Held back as lm-coursier does, with the realm (#44).
	cred := func(host, user, pass, source string) model.Credential {
		realm := ""
		if _, r, ok := strings.Cut(source, "(realm "); ok {
			realm = strings.TrimSuffix(r, ")")
		}
		return model.Credential{Host: host, Username: user, Password: pass, Source: source, Realm: realm, Optional: true}
	}
	for _, tc := range []struct {
		name    string
		content *string
		want    []model.Credential
		ok      bool
	}{
		{"missing file", nil, nil, true},
		{"empty file", ptr(""), nil, true},
		{"empty list", ptr("[]"), nil, true},
		{"entries", ptr(`[
			{"host":"Repo.Example.com","realm":"Artifactory Realm","username":"u","password":"p"},
			{"host":"a.example.com","realm":"","username":"v","password":""},
			{"host":"repo.example.com","realm":"Other","username":"u","password":"p"},
			{"host":"repo.example.com","realm":"Other","username":"u","password":"p"},
			{"host":"","realm":"x","username":"w","password":"q"},
			{"host":"b.example.com","realm":"x","username":"","password":"q"}
		]`), []model.Credential{
			// The host keeps its case, which sbt compares (#104, #111).
			cred("Repo.Example.com", "u", "p", "sbt's credentials for host Repo.Example.com (realm Artifactory Realm)"),
			cred("a.example.com", "v", "", "sbt's credentials for host a.example.com"),
			// The same user and password for another realm answer that realm
			// too (#53).
			cred("repo.example.com", "u", "p", "sbt's credentials for host repo.example.com (realm Other)"),
		}, true},
		{"several for a host, sorted", ptr(`[
			{"host":"h","realm":"z","username":"u2","password":"p2"},
			{"host":"h","realm":"a","username":"u1","password":"p1"}
		]`), []model.Credential{
			cred("h", "u1", "p1", "sbt's credentials for host h (realm a)"),
			cred("h", "u2", "p2", "sbt's credentials for host h (realm z)"),
		}, true},
		{"truncated", ptr(`[{"host":"h","password":"secret-value"`), nil, false},
		{"not a list", ptr(`{"host":"h"}`), nil, false},
		{"wrong types", ptr(`[{"host":1}]`), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), credentialsFile)
			if tc.content != nil {
				if err := os.WriteFile(file, []byte(*tc.content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, ok := readCredentials(file)
			if !reflect.DeepEqual(got, tc.want) || ok != tc.ok {
				t.Fatalf("got %+v %v, want %+v %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func ptr(s string) *string { return &s }

const (
	itUser = "sbt-reader-4a90"
	itPass = "sbt-secret-c3d8"
)

// newAuthRepo serves com.example.private:lib 1.0 and 1.1 (metadata only) to
// requests that authenticate as itUser.
func newAuthRepo(t *testing.T) *httptest.Server {
	t.Helper()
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
	return server
}

// privateStatus checks com.example.private:lib with the given build
// configuration and a home without any credential file.
func privateStatus(t *testing.T, p *model.Project, build *model.BuildConfig) string {
	t.Helper()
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

// Credentials that only sbt knows (added in build code, from a file named
// by SBT_CREDENTIALS outside ~/.sbt, or in the meta-build) reach jvmup's
// lookups, but never the model or the log.
func TestIntegrationBuildCredentials(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "SBT_CREDENTIALS", "COURSIER_CREDENTIALS"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	repo := newAuthRepo(t)
	direct := `credentials += Credentials("corp", "127.0.0.1", "` + itUser + `", "` + itPass + `")`
	for _, version := range []string{"1.9.9", "2.1.1"} {
		for _, tc := range []struct {
			name  string
			files map[string]string
			env   bool // SBT_CREDENTIALS names a file outside ~/.sbt
		}{
			// A credentials file that does not exist is skipped, as sbt does.
			{name: "build code", files: map[string]string{"build.sbt": direct + "\ncredentials += Credentials(file(\"no-such-credentials\"))\n"}},
			{name: "SBT_CREDENTIALS", env: true},
			{name: "meta-build", files: map[string]string{"project/credentials.sbt": direct + "\n"}},
		} {
			t.Run(version+" "+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				files := map[string]string{
					"project/build.properties": "sbt.version=" + version + "\n",
					"build.sbt": `scalaVersion := "2.13.12"
resolvers += ("corp" at "` + repo.URL + `/").withAllowInsecureProtocol(true)
libraryDependencies += "com.example.private" % "lib" % "1.0"
`,
				}
				for name, content := range tc.files {
					files[name] += content
				}
				for name, content := range files {
					path := filepath.Join(dir, filepath.FromSlash(name))
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.env {
					file := filepath.Join(t.TempDir(), "corp credentials")
					content := "realm=corp\nhost=127.0.0.1\nuser=" + itUser + "\npassword=" + itPass + "\n"
					if err := os.WriteFile(file, []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
					t.Setenv("SBT_CREDENTIALS", file)
				}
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
				if tc.name == "build code" {
					// jvmup export keeps no credentials, and its model is the same.
					skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
					if err != nil {
						t.Fatal(err)
					}
					if again, _ := json.Marshal(skipped); skipped.Build != nil || string(again) != string(exported) {
						t.Errorf("SkipBuildConfig: build %v, model %s, want %s", skipped.Build, again, exported)
					}
				}
				// The developer's global sbt settings may add their own.
				if p.Build == nil || !slices.ContainsFunc(p.Build.Credentials, func(c model.Credential) bool { return c.Host == "127.0.0.1" }) {
					t.Fatalf("sbt's credentials missing: %v", p.Build)
				}
				if got := privateStatus(t, p, p.Build); got != "outdated 1.1" {
					t.Errorf("with sbt's credentials: %s", got)
				}
				if got := privateStatus(t, p, nil); got == "outdated 1.1" {
					t.Errorf("found without sbt's credentials")
				}
			})
		}
	}
}

// sbt reports the proxy properties of its JVM, here from a global sbtopts
// file (SBT_ETC_FILE; with sbt.bat, .jvmopts without a host), without the
// password reaching the model or the log. nonProxyHosts * keeps sbt's own
// downloads direct.
func TestIntegrationProxyProperties(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	const password = "proxy-secret-5d1a"
	options := "-Dhttps.proxyHost=global.example\n-Dhttps.proxyPort=3128 # the proxy\n-Dhttps.proxyPassword=" + password +
		"\n-Dhttp.nonProxyHosts=*\n-DsocksNonProxyHosts=*\n-DsocksProxyVersion=4\n-Duser.name=socks-user\n-Dlmcoursier.internal.shaded.coursier.max-http-retry-after=30s\n" +
		"-Dhttp.auth.preference=basic\n-Djdk.http.auth.tunneling.disabledSchemes=\n"
	for _, version := range []string{"1.9.9", "2.1.1"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{
				"project/build.properties": "sbt.version=" + version + "\n",
				"build.sbt":                "scalaVersion := \"2.13.12\"\n",
			}
			wantHost := "global.example"
			if runtime.GOOS == "windows" {
				// sbt.bat: one option a line, and no proxy host, so that
				// nothing depends on how it passes on a *.
				files[".jvmopts"] = "-Dhttps.proxyPort=3128\n-Dhttps.proxyPassword=" + password + "\n-DsocksProxyVersion=4\n-Duser.name=socks-user\n"
				wantHost = ""
			} else {
				global := filepath.Join(t.TempDir(), "sbtopts")
				if err := os.WriteFile(global, []byte(options), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SBT_ETC_FILE", global)
			}
			for name, content := range files {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var log bytes.Buffer
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: &log})
			if err != nil {
				t.Fatalf("%v\n%s", err, log.String())
			}
			if p.Build == nil || p.Build.ProxyProperties["https.proxyHost"] != wantHost ||
				p.Build.ProxyProperties["https.proxyPort"] != "3128" || p.Build.ProxyProperties["https.proxyPassword"] != password ||
				p.Build.ProxyProperties["socksProxyVersion"] != "4" || p.Build.ProxyProperties["user.name"] != "socks-user" ||
				// coursier's retry settings too (#44).
				runtime.GOOS != "windows" && p.Build.ProxyProperties["lmcoursier.internal.shaded.coursier.max-http-retry-after"] != "30s" ||
				// The JDK's authentication settings, for Ivy (#111).
				runtime.GOOS != "windows" && (p.Build.ProxyProperties["http.auth.preference"] != "basic" || !hasKey(p.Build.ProxyProperties, "jdk.http.auth.tunneling.disabledSchemes")) {
				t.Fatalf("proxy properties %v", p.Build)
			}
			exported, _ := json.Marshal(p)
			if strings.Contains(string(exported)+log.String()+fmt.Sprintf("%v %+v %#v", p, p, p.Build), password) {
				t.Error("the proxy password was printed")
			}
			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil || skipped.Build != nil {
				t.Errorf("SkipBuildConfig: %v, %v", skipped, err)
			}
		})
	}
}

// A build that resolves a repository password jvmup does not read itself
// (sys.env in build.sbt) and prints it: the -v log is held until jvmup has
// read the credentials sbt resolved, then passed on without the password;
// so is the error. With jvmup export, which keeps no credentials, too
// (#52).
func TestVerboseLogWithoutResolvedPassword(t *testing.T) {
	const pass, projectPass = "Scr1ptPassw0rd", "Pr0jectPassw0rd"
	// A project's own credentials (sbt-scalafmt before 2.6) are masked too.
	t.Setenv("JVMUP_FAKE_PROJECT_CONTENT", `[{"build":"file:/b/","project":"app","credentials":[{"host":"fmt.example","realm":"r","username":"fmt","password":"`+projectPass+`"}]}]`)
	for _, skip := range []bool{false, true} {
		for _, exit := range []string{"0", "1"} {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			basic := base64.StdEncoding.EncodeToString([]byte("deployer:" + pass))
			command := fakeTool(t, "credentials", "[info] resolved "+pass+" for corp ("+basic+")\n[info] project "+projectPass+"\n[error] failed\n",
				`[{"host":"repo.example","realm":"corp","username":"deployer","password":"`+pass+`"}]`)
			t.Setenv("JVMUP_FAKE_EXIT", exit)
			var log bytes.Buffer
			_, err := Extractor{}.Extract(t.Context(), t.TempDir(), extract.Options{Command: command, Log: &log, SkipBuildConfig: skip})
			if err == nil || strings.Contains(err.Error(), pass) || strings.Contains(err.Error(), basic) || !strings.Contains(err.Error(), "resolved *** for corp") {
				t.Errorf("export %v, exit %s: error %v", skip, exit, err)
			}
			if l := log.String(); strings.Contains(l, pass) || strings.Contains(l, basic) || strings.Contains(l, projectPass) || !strings.Contains(l, "resolved *** for corp (***)") || !strings.Contains(l, "[info] project ***") || !strings.Contains(l, "[error] failed") {
				t.Errorf("export %v, exit %s: log %q", skip, exit, l)
			}
		}
	}
}

// sbt prints a password that build.sbt takes from the environment, which
// jvmup does not read: the -v log and the model hold no trace of it, with
// jvmup export too (#52).
func TestIntegrationVerboseLogResolvedPassword(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	const password = "env-secret-0c5e"
	t.Setenv("JVMUP_IT_SBT_PW", password)
	for _, version := range []string{"1.9.9", "2.1.1"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"project/build.properties": "sbt.version=" + version + "\n",
				"build.sbt": "scalaVersion := \"2.13.12\"\n" +
					"val corpPassword = { val p = sys.env(\"JVMUP_IT_SBT_PW\"); println(\"resolved \" + p); p }\n" +
					"credentials += Credentials(\"corp\", \"repo.example\", \"deployer\", corpPassword)\n",
			} {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, skip := range []bool{false, true} {
				redact.ForgetSecrets()
				t.Cleanup(redact.ForgetSecrets)
				var log bytes.Buffer
				p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: &log, SkipBuildConfig: skip})
				if err != nil {
					t.Fatalf("%v\n%s", err, log.String())
				}
				exported, _ := json.Marshal(p)
				if l := log.String(); strings.Contains(l+string(exported), password) || !strings.Contains(l, "resolved ***") {
					t.Errorf("export %v: log %q", skip, l)
				}
				if skip != (p.Build == nil) {
					t.Errorf("export %v: build %v", skip, p.Build)
				}
			}
		})
	}
}

// A build that fails while sbt loads it, with a setting that throws with a
// password from a variable whose name does not look like one (#61): the
// plugin never runs, so jvmup masks what the build definition reads, and
// the error and the -v log show the load error without the password.
func TestIntegrationLoadFailureMasked(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	const password = "load-secret-7e1f"
	t.Setenv("JVMUP_IT_CORP_PW", password)
	for _, version := range []string{"1.9.9", "2.1.1"} {
		t.Run(version, func(t *testing.T) {
			redact.ForgetSecrets()
			t.Cleanup(redact.ForgetSecrets)
			dir := t.TempDir()
			for name, content := range map[string]string{
				"project/build.properties": "sbt.version=" + version + "\n",
				"build.sbt": "ThisBuild / version := { sys.error(\"bad: \" + sys.env(\"JVMUP_IT_CORP_PW\")) }\n" +
					"resolvers += \"corp\" at \"https://repo.example/maven\"\n",
			} {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var log bytes.Buffer
			_, err := Extractor{}.Extract(t.Context(), dir, extract.Options{Log: &log})
			if err == nil || strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), "bad: ***") ||
				!strings.Contains(err.Error(), "jvmup: sbt failed before it reported the repository credentials it resolved") {
				t.Errorf("error %v", err)
			}
			if l := log.String(); strings.Contains(l, password) || !strings.Contains(l, "bad: ***") {
				t.Errorf("log %q", l)
			}
		})
	}
}

// hasKey reports whether props sets name, also to "".
func hasKey(props model.JVMProperties, name string) bool {
	_, ok := props[name]
	return ok
}
