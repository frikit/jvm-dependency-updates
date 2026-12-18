package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The user and password of a repository URL, percent-encoded: "ué" and
// "p@é€".
const urlUserinfo = "u%C3%A9:p%40%C3%A9%E2%82%AC"

// userinfoModel writes a model of tool whose repository and plugin
// repository have userinfo in their URLs, and whose warnings and module
// name quote one (an sbt project of a build at a git URL, #48).
func userinfoModel(t *testing.T, tool, toolVersion, repoURL string) string {
	t.Helper()
	withUser := strings.Replace(repoURL, "://", "://"+urlUserinfo+"@", 1)
	m := map[string]any{"schemaVersion": 1, "tool": tool, "toolVersion": toolVersion,
		"warnings": []string{"could not read " + withUser + "/x"},
		"modules": []any{map[string]any{
			"name":               "app in git:" + withUser + "/lib.git",
			"repositories":       []any{map[string]string{"id": "corp", "url": withUser + "/m2"}},
			"pluginRepositories": []any{map[string]string{"id": "corp-plugins", "url": strings.Replace(repoURL, "://", "://pu:pp%41ss@", 1) + "/plugins"}},
			"dependencies":       []any{map[string]string{"group": "org.e2e", "artifact": "lib", "version": "1.0"}},
		}}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// jvmup export never prints the user information of a repository URL (#33):
// not in the model's URLs or IDs, nor in its warnings.
func TestExportDropsUserinfo(t *testing.T) {
	r := cli(t, "export", "--model", userinfoModel(t, "gradle", "9.9.4", "https://repo.example.com"))
	if r.code != 0 {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	for _, secret := range []string{"%C3%A9", "pp%41ss", "@repo.example.com"} {
		if strings.Contains(r.stdout+r.stderr, secret) {
			t.Errorf("output contains %q:\n%s%s", secret, r.stdout, r.stderr)
		}
	}
	var p struct {
		Modules []struct {
			Repositories, PluginRepositories []struct{ ID, URL string }
		}
	}
	if err := json.Unmarshal([]byte(r.stdout), &p); err != nil {
		t.Fatal(err)
	}
	m := p.Modules[0]
	if m.Repositories[0].URL != "https://repo.example.com/m2" || m.PluginRepositories[0].URL != "https://repo.example.com/plugins" {
		t.Errorf("URLs %+v", m)
	}
	if redact.HasUserinfo(r.stdout + r.stderr) {
		t.Errorf("output has userinfo:\n%s%s", r.stdout, r.stderr)
	}
}

// A model with userinfo, as jvmup export wrote it before 0.11 and as other
// adapters may write it, is still checked with those credentials, sent as
// the build tool sends them; the bytes are those Gradle 9.9.4, Maven
// 3.10.3 and Maven 3.8.8 sent to a logging repository for the same URL.
func TestCheckModelWithUserinfo(t *testing.T) {
	e2eHome(t, nil)
	var mu sync.Mutex
	seen := map[string][]string{}
	// Every request is recorded, "" for one without Authorization, so that
	// "not sent" is told apart from "not asked" (#43).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		got := header
		if auth, ok := strings.CutPrefix(header, "Basic "); ok {
			b, _ := base64.StdEncoding.DecodeString(auth)
			got = hex.EncodeToString(b)
		}
		mu.Lock()
		seen[r.URL.Path] = append(seen[r.URL.Path], got)
		mu.Unlock()
		if header == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct{ tool, version, want string }{
		// Percent-decoded, US-ASCII ('?' for é and €), after the 401
		// (observed with Gradle 8.5 and 9.9.4, #147).
		{"gradle", "9.9.4", "753f3a70403f3f"},
		// Percent-decoded, ISO-8859-1, after the 401 (observed with Maven
		// 3.9.11 and 3.10.3, #175).
		{"maven", "3.10.3", "75e93a7040e93f"},
		// As written, after the 401 (Wagon) (#167).
		{"maven", "3.8.8", hex.EncodeToString([]byte(urlUserinfo))},
		// Not sent.
		{"sbt", "1.11.7", ""},
	} {
		t.Run(tc.tool+" "+tc.version, func(t *testing.T) {
			mu.Lock()
			clear(seen)
			mu.Unlock()
			r := cli(t, "check", "--model", userinfoModel(t, tc.tool, tc.version, srv.URL), "--format", "json", "--timeout", "10s")
			if strings.Contains(r.stdout+r.stderr, "%C3") {
				t.Errorf("output contains the userinfo:\n%s%s", r.stdout, r.stderr)
			}
			mu.Lock()
			defer mu.Unlock()
			// One request for the metadata; for sbt, which sends no
			// userinfo, two without Authorization: sbt 1.11.7's coursier
			// asks once more when the 401 names a realm it had not seen
			// (#80). For Gradle and Maven, one without and one after
			// the 401.
			got, asked := seen["/m2/org/e2e/lib/maven-metadata.xml"]
			if !asked {
				t.Fatalf("the metadata was not asked for; requests %q", seen)
			}
			want := []string{tc.want}
			if tc.tool == "sbt" {
				want = []string{"", ""}
			}
			if tc.tool == "gradle" || tc.tool == "maven" {
				want = []string{"", tc.want}
			}
			if !slices.Equal(got, want) {
				t.Errorf("Authorization %q, want %q", got, want)
			}
		})
	}
}

// An export that fails prints the build tool's error without the userinfo
// of a URL it quotes, as Gradle quotes the repositories it searched.
func TestExportErrorDropsUserinfo(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"settings.gradle": "rootProject.name = 'app'\n",
		"gradlew":         "#!/bin/sh\necho '- maven(https://u:s3cret@host.example/gradle)' >&2\nexit 1\n",
		"gradlew.bat":     "@echo off\r\necho - maven(https://u:s3cret@host.example/gradle) 1>&2\r\nexit /b 1\r\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"export", dir}, {"check", "--format", "json", dir}} {
		r := cli(t, args...)
		if r.code != 2 || strings.Contains(r.stdout+r.stderr, "s3cret") || !strings.Contains(r.stdout+r.stderr, "host.example/gradle") {
			t.Errorf("%s: exit %d\n%s%s", args[0], r.code, r.stdout, r.stderr)
		}
	}
}

// Userinfo with an apostrophe, which RFC 3986 allows, and the proxy
// password of a JVM startup line reach none of the outputs (#46): not the
// build tool's output that -v shows, not the error of a failed export on
// stderr or in the JSON report, not the warnings of an exported model.
func TestOutputHidesQuotedUserinfoAndPasswordProperties(t *testing.T) {
	secrets := []string{"pa'ss", "pr0xyS3cret", "t0k3n"}
	lines := []string{
		"Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=pr0xyS3cret -Dhttps.proxyHost=proxy.example",
		"NOTE: Picked up JDK_JAVA_OPTIONS: -Dgpr.token=t0k3n",
		"- maven(https://u:pa'ss@host.example/gradle)",
		"Could not GET 'https://u:pa'ss@host.example/gradle/a.pom'.",
	}
	dir := t.TempDir()
	sh, bat := "#!/bin/sh\n", "@echo off\r\n"
	for _, l := range lines {
		sh += "echo \"" + l + "\" >&2\n"
		bat += "echo " + strings.NewReplacer("(", "^(", ")", "^)").Replace(l) + " 1>&2\r\n"
	}
	for name, content := range map[string]string{
		"settings.gradle": "rootProject.name = 'app'\n",
		"gradlew":         sh + "exit 1\n",
		"gradlew.bat":     bat + "exit /b 1\r\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	model := filepath.Join(t.TempDir(), "model.json")
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "gradle", "warnings": lines,
		"modules": []any{map[string]any{"name": "app", "dependencies": []any{}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(model, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"export", "-v", dir}, {"check", "-v", "--format", "json", dir}, {"export", "--model", model}} {
		r := cli(t, args...)
		out := r.stdout + r.stderr
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("%q: output contains %q:\n%s", args, s, out)
			}
		}
		if !strings.Contains(out, "host.example/gradle/a.pom") || !strings.Contains(out, "-Dhttps.proxyPassword=*** -Dhttps.proxyHost=proxy.example") {
			t.Errorf("%q: output:\n%s", args, out)
		}
		// The verbose log and the error both show the lines.
		if args[1] == "-v" && strings.Count(r.stderr, "-Dgpr.token=***") != 2 {
			t.Errorf("%q: stderr:\n%s", args, r.stderr)
		}
	}
}

// A module whose only plugin repository is refused keeps that it declared
// one (#46): its plugin is unchecked with the reason, and never looked up
// in the library repository, both when the model is checked directly and
// after jvmup export wrote it.
func TestRefusedPluginRepositoryNoFallback(t *testing.T) {
	e2eHome(t, nil)
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		w.Write([]byte("<metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>"))
	}))
	t.Cleanup(srv.Close)
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "maven", "modules": []any{map[string]any{
		"name":               "app",
		"repositories":       []any{map[string]string{"id": "central", "url": srv.URL + "/m2"}},
		"pluginRepositories": []any{map[string]string{"id": "corp", "url": "https://user:12/s3cret@plugins.example.com/m2"}},
		"dependencies": []any{
			map[string]string{"group": "org.e2e", "artifact": "lib", "version": "1.0"},
			map[string]string{"group": "org.e2e", "artifact": "plugin", "version": "1.0", "kind": "plugin"},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(model, data, 0o600); err != nil {
		t.Fatal(err)
	}
	exp := cli(t, "export", "--model", model)
	if exp.code != 0 || strings.Contains(exp.stdout+exp.stderr, "s3cret") || !strings.Contains(exp.stdout, `"pluginRepositoriesIncomplete"`) {
		t.Fatalf("export: exit %d\n%s%s", exp.code, exp.stdout, exp.stderr)
	}
	exported := filepath.Join(t.TempDir(), "exported.json")
	if err := os.WriteFile(exported, []byte(exp.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{model, exported} {
		mu.Lock()
		asked = nil
		mu.Unlock()
		r := cli(t, "check", "--model", m, "--format", "json", "--timeout", "10s")
		var report e2eResult
		if err := json.Unmarshal([]byte(r.stdout), &report); err != nil || strings.Contains(r.stdout+r.stderr, "s3cret") {
			t.Fatalf("%v: exit %d\n%s%s", err, r.code, r.stdout, r.stderr)
		}
		want := "jvmup did not search plugin repository https://plugins.example.com/m2: a password in its URL may have changed its host"
		if len(report.Results) != 2 || report.Results[0].Status != "outdated" ||
			report.Results[1].Status != "unchecked" || report.Results[1].Reason != want {
			t.Errorf("%s: results %+v", filepath.Base(m), report.Results)
		}
		mu.Lock()
		if slices.ContainsFunc(asked, func(p string) bool { return strings.Contains(p, "/plugin/") }) {
			t.Errorf("%s: the plugin was looked up in the library repository: %q", filepath.Base(m), asked)
		}
		mu.Unlock()
	}
}

// The reverse: a refused library repository leaves a plugin missing from
// the complete plugin repositories missing, not unchecked with the library
// list's reason (#46), before and after jvmup export.
func TestRefusedLibraryRepositoryLeavesPluginsAlone(t *testing.T) {
	e2eHome(t, nil)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "tool": "maven", "modules": []any{map[string]any{
		"name":               "app",
		"repositories":       []any{map[string]string{"id": "corp", "url": "https://user:12/s3cret@lib.example.com/m2"}},
		"pluginRepositories": []any{map[string]string{"id": "plugins", "url": srv.URL + "/m2"}},
		"dependencies": []any{
			map[string]string{"group": "org.e2e", "artifact": "lib", "version": "1.0"},
			map[string]string{"group": "org.e2e", "artifact": "plugin", "version": "1.0", "kind": "plugin"},
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(model, data, 0o600); err != nil {
		t.Fatal(err)
	}
	exp := cli(t, "export", "--model", model)
	if exp.code != 0 || strings.Contains(exp.stdout+exp.stderr, "s3cret") {
		t.Fatalf("export: exit %d\n%s%s", exp.code, exp.stdout, exp.stderr)
	}
	exported := filepath.Join(t.TempDir(), "exported.json")
	if err := os.WriteFile(exported, []byte(exp.stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{model, exported} {
		r := cli(t, "check", "--model", m, "--format", "json", "--timeout", "10s")
		var report e2eResult
		if err := json.Unmarshal([]byte(r.stdout), &report); err != nil {
			t.Fatalf("%v: exit %d\n%s%s", err, r.code, r.stdout, r.stderr)
		}
		why := "jvmup did not search repository https://lib.example.com/m2: a password in its URL may have changed its host"
		if len(report.Results) != 2 || report.Results[0].Status != "unchecked" || !strings.Contains(report.Results[0].Reason, why) ||
			report.Results[1].Status != "missing" || strings.Contains(report.Results[1].Reason, why) {
			t.Errorf("%s: results %+v", filepath.Base(m), report.Results)
		}
	}
}
