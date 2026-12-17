package metadata

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The repositories.credentials of scala-cli's configuration: value:, env:
// and file: users and passwords, the entry's options, and the problems on
// which coursier stops (#120).
func TestReadScalaCliCredentials(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "pw.txt"), "file-secret\n")
	env := func(name string) (string, bool) {
		if name == "CORP_USER" {
			return "env-user", true
		}
		return "", false
	}
	for _, tc := range []struct {
		name, json string
		want       []coursierCredential
		dropped    int
		notes      []string
		warning    string
	}{
		{"none", `{"repositories":{"mirrors":["a=b"]}}`, nil, 0, nil, ""},
		{"value", `{"repositories":{"credentials":[{"host":"repo.example","user":"value:u","password":"value:p"}]}}`,
			[]coursierCredential{{host: "repo.example", username: "u", password: "p", httpsOnly: true, auto: true, optional: true}}, 0, nil, ""},
		{"env, file and options", `{"repositories":{"credentials":[{"host":"http://Repo.Example:8080","user":"env:CORP_USER","password":"file:pw.txt",` +
			`"realm":"R","optional":false,"matchHost":false,"httpsOnly":false,"passOnRedirect":true,"unknown":1}]}}`,
			[]coursierCredential{{scheme: "http", host: "repo.example", port: "8080", username: "env-user", password: "file-secret\n", realm: "R",
				httpsOnly: false, httpsOnlySet: true, auto: false, passOnRedirect: true, optional: false}}, 0, nil, ""},
		{"in order", `{"repositories":{"credentials":[{"host":"b","user":"value:u","password":"value:p"},{"host":"a","user":"value:v","password":"value:q"}]}}`,
			[]coursierCredential{{host: "b", username: "u", password: "p", httpsOnly: true, auto: true, optional: true},
				{host: "a", username: "v", password: "q", httpsOnly: true, auto: true, optional: true}}, 0, nil, ""},
		{"a command is not run", `{"repositories":{"credentials":[{"host":"a","user":"value:u","password":"command:pass show corp"},{"host":"b","user":"value:v","password":"value:q"}]}}`,
			[]coursierCredential{{host: "b", username: "v", password: "q", httpsOnly: true, auto: true, optional: true}}, 1,
			[]string{"scala-cli's repositories.credentials entry 1 not used: its user or password is a command:, which jvmup does not run"}, ""},
		{"no user", `{"repositories":{"credentials":[{"host":"a","password":"value:p"}]}}`, nil, 1,
			[]string{"scala-cli's repositories.credentials entry 1 ignored: no user"}, ""},
		{"not JSON", `{"repositories":`, nil, 0, nil, "it is not valid JSON"},
		{"not a list", `{"repositories":{"credentials":{"host":"a"}}}`, nil, 0, nil, "repositories.credentials is not a list of entries"},
		{"no host", `{"repositories":{"credentials":[{"user":"value:u","password":"value:p"}]}}`, nil, 1, nil, "entry 1 has no host"},
		{"another form", `{"repositories":{"credentials":[{"host":"a","user":"value:u","password":"p"}]}}`, nil, 1, nil,
			"the password of entry 1 is not a scala-cli secret"},
		{"a variable not set", `{"repositories":{"credentials":[{"host":"a","user":"env:NOT_SET","password":"value:p"}]}}`, nil, 1, nil,
			"the user of entry 1 names an environment variable that is not set"},
		{"a missing file", `{"repositories":{"credentials":[{"host":"a","user":"value:u","password":"file:missing.txt"}]}}`, nil, 1, nil,
			"the password of entry 1 names a file that cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.json")
			writeFile(t, file, tc.json)
			got, dropped, notes, warning := readScalaCliCredentials(file, dir, env)
			for i := range got {
				got[i].written, got[i].source = "", ""
			}
			if !reflect.DeepEqual(got, tc.want) || len(dropped) != tc.dropped || !reflect.DeepEqual(notes, tc.notes) {
				t.Errorf("got %+v, %d dropped, notes %q; want %+v, %d, %q", got, len(dropped), notes, tc.want, tc.dropped, tc.notes)
			}
			if tc.warning == "" && warning != "" || !strings.Contains(warning, tc.warning) ||
				tc.warning != "" && !strings.HasSuffix(warning, "coursier stops on it, so jvmup sends none of its repositories.credentials") {
				t.Errorf("warning %q, want %q", warning, tc.warning)
			}
		})
	}
	if got, _, _, w := readScalaCliCredentials(filepath.Join(dir, "absent.json"), dir, env); got != nil || w != "" {
		t.Errorf("a missing configuration: %v %q", got, w)
	}
}

// The tools whose coursier reads scala-cli's repositories.credentials send
// them as coursier does: held back until the repository asks unless
// optional is false, before COURSIER_CREDENTIALS, and not at all when the
// configuration stops coursier; sbt sends none of them, and Pants' default
// coursier before Pants 2.18 (2.1.0-M5) does not read them (observed with
// scala-cli 1.20.0, Mill 1.4.1 and sbt 1.9.9 against a logging repository;
// coursier-cache from the bytecode of 2.1.0-M7 and 2.1.0-RC1) (#120).
func TestScalaCliCredentialsSent(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS", "SCALA_CLI_CONFIG")
	unsetRepoEnv(t, "corp")
	const good, bad = "Basic dTpw", "Basic dTp3cm9uZw=="
	entry := func(pass, extra string) string {
		return `{"repositories":{"credentials":[{"host":"127.0.0.1","user":"value:u","password":"value:` + pass + `","httpsOnly":false` + extra + `}]}}`
	}
	for _, tc := range []struct {
		name, tool, version, coursier string
		config, inline                string
		want                          []string
		warning, err                  string
	}{
		{"scala-cli 1.20.0", "scala-cli", "1.20.0", "", entry("p", ""), "", []string{"", good}, "", ""},
		{"Mill 1.4.1", "mill", "1.4.1", "", entry("p", ""), "", []string{"", good}, "", ""},
		{"optional false goes at once", "scala-cli", "1.20.0", "", entry("p", `,"optional":false`), "", []string{good}, "", ""},
		{"before COURSIER_CREDENTIALS", "mill", "1.4.1", "", entry("wrong", ""), "http://127.0.0.1 u:p", []string{"", bad}, "", ""},
		{"a configuration coursier stops on", "mill", "1.4.1", "", `{"repositories":{"credentials":[{"host":"127.0.0.1","user":"u","password":"value:p"}]}}`,
			"", []string{""}, "the user of entry 1 is not a scala-cli secret", "coursier stops on it"},
		{"sbt sends none", "sbt", "1.9.9", "", entry("p", ""), "", []string{""}, "", "is not used: sbt does not send coursier's credentials"},
		{"sbt: no warning, sbt does not read them", "sbt", "1.9.9", "", `{"repositories":{"credentials":[{"host":"127.0.0.1","user":"u","password":"value:p"}]}}`, "", []string{""}, "", ""},
		{"Pants 2.17's coursier does not read them", "pants", "2.17.0", "2.1.0-M5-18-gfebf9838c", entry("p", ""), "", []string{""}, "", ""},
		{"Pants 2.18's coursier does", "pants", "2.18.0", "2.1.6", entry("p", ""), "", []string{"", good}, "", ""},
		{"Pants 2.17 without its coursier version: its default", "pants", "2.17.0", "", entry("p", ""), "", []string{""}, "", ""},
		{"Pants 2.18 without its coursier version: its default", "pants", "2.18.0", "", entry("p", ""), "", []string{"", good}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Header.Get("Authorization"))
				mu.Unlock()
				if r.Header.Get("Authorization") != good {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Write([]byte(fixture))
			}))
			t.Cleanup(srv.Close)
			config := filepath.Join(t.TempDir(), "config.json")
			writeFile(t, config, tc.config)
			t.Setenv("SCALA_CLI_CONFIG", config)
			if tc.inline != "" {
				t.Setenv("COURSIER_CREDENTIALS", tc.inline)
			}
			opts := Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version,
				CoursierVersion: tc.coursier, Concurrency: 1}
			if tc.tool == "pants" {
				// Pants runs coursier without the environment: the file
				// comes from [coursier].jvm_options.
				opts.Build = &model.BuildConfig{ProxyProperties: model.JVMProperties{"scala-cli.config": config}}
			}
			c := NewClient(opts)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/"}, "org.example", "lib")
			mu.Lock()
			got := slices.Clone(seen)
			mu.Unlock()
			for i, a := range got {
				if a != "" && a != good && a != bad {
					got[i] = "other"
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
			if w := strings.Join(c.Warnings(), "|"); tc.warning != "" && !strings.Contains(w, tc.warning) || tc.warning == "" && strings.Contains(w, "scala-cli") {
				t.Errorf("warnings %q, want %q", w, tc.warning)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
		})
	}
}

// Which coursier reads scala-cli's repositories.credentials: 2.1.0-RC1
// and later, so rules_jvm_external from 5.0 (coursier 2.1.2) or with a
// coursier of that age, and sbt's scalafmt-dynamic (#120).
func TestReadsScalaCliCredentials(t *testing.T) {
	for _, tc := range []struct {
		s    settings
		want bool
	}{
		{settings{tool: "bazel", bazel: &bazelSetup{rje: "4.5"}}, false},
		{settings{tool: "bazel", bazel: &bazelSetup{rje: "5.3"}}, true},
		{settings{tool: "bazel", bazel: &bazelSetup{}}, true},
		{settings{tool: "bazel", bazel: &bazelSetup{rje: "6.7", coursier: "2.0.16"}}, false},
		{settings{tool: "bazel", bazel: &bazelSetup{rje: "4.5", coursier: "2.1.24"}}, true},
		{settings{tool: "pants", coursierTool: true, coursierVersion: "2.0.16-169-g194ebc55c"}, false},
		{settings{tool: "pants", coursierTool: true, coursierVersion: "2.1.6"}, true},
		{settings{tool: "mill", coursierTool: true, coursierVersion: "2.1.25-M18"}, true},
		{settings{tool: "sbt", coursierTool: true, coursierVersion: "2.1.9"}, true},
		{settings{tool: "gradle"}, false},
	} {
		if got := tc.s.readsScalaCliCredentials(); got != tc.want {
			b := ""
			if tc.s.bazel != nil {
				b = tc.s.bazel.rje + " " + tc.s.bazel.coursier
			}
			t.Errorf("%s %s %s: %v", tc.s.tool, tc.s.coursierVersion, b, got)
		}
	}
}
