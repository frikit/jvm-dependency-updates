package leiningen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"

	"github.com/frikit/jvm-dependency-updates/internal/testcache"
)

// TestMain keeps the tests away from the user's ~/.lein, and lets the test
// binary stand in for gpg: with JVMUP_FAKE_GPG set it prints the file it
// is asked to decrypt (the tests write plain text), fails or hangs.
func TestMain(m *testing.M) {
	if mode := os.Getenv("JVMUP_FAKE_GPG"); mode != "" {
		fakeGPG(mode)
		return
	}
	home, err := os.MkdirTemp("", "lein-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("LEIN_HOME", home)
	os.Unsetenv("LEIN_NO_USER_PROFILES")
	caches := testcache.Take()
	code := m.Run()
	caches.Clean()
	os.RemoveAll(home)
	os.Exit(code)
}

func fakeGPG(mode string) {
	args := os.Args[1:]
	want := []string{"--quiet", "--batch", "--decrypt", "--"}
	if len(args) != 5 || !reflect.DeepEqual(args[:4], want) || os.Getenv("LANGUAGE") != "en" {
		fmt.Fprintln(os.Stderr, "unexpected arguments", args)
		os.Exit(3)
	}
	switch mode {
	case "fail":
		fmt.Fprintln(os.Stderr, "gpg: decryption failed: No secret key "+secret)
		os.Exit(2)
	case "hang":
		time.Sleep(time.Minute)
	}
	data, err := os.ReadFile(args[4])
	if err != nil {
		os.Exit(4)
	}
	os.Stdout.Write(data)
}

// useFakeGPG writes credentials.clj.gpg (plain text, which the fake gpg
// prints) into a fresh Leiningen home.
func useFakeGPG(t *testing.T, mode, credentials string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("LEIN_HOME", home)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEIN_GPG", exe)
	t.Setenv("JVMUP_FAKE_GPG", mode)
	if credentials != "" {
		if err := os.WriteFile(filepath.Join(home, "credentials.clj.gpg"), []byte(credentials), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestGPGCredentials(t *testing.T) {
	t.Setenv("LEIN_PASSWORD", secret)
	const creds = `{"https://repo.example.com/maven" {:username "exact" :password "` + secret + `"}
 #"example\.com" {:username "regex" :password "` + secret + `"}
 #"(?<=x)lookbehind" {:username "never"}
 #"nexus" {:password "` + secret + `"}
 "https://skipped.example/" "not a map"}`
	cred := func(id, host, user, source string) model.Credential {
		return model.Credential{RepositoryID: id, Host: host, Username: user, Password: secret, Source: source}
	}
	for _, tc := range []struct {
		name, mode, credentials, repos string
		want                           []model.Credential
		warnings                       []string
	}{
		{":creds :gpg, exact URL first", "ok", creds, `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]]`,
			[]model.Credential{cred("corp", "repo.example.com", "exact", "project.clj repository corp (:username :creds :gpg, :password :creds :gpg)")},
			[]string{`credentials pattern #"(?<=x)lookbehind" uses Java regex syntax Go cannot read`}},
		{"regex, first match in order", "ok", creds, `:repositories [["corp" {:url "https://other.example.com/m2" :creds :gpg}]]`,
			[]model.Credential{cred("corp", "other.example.com", "regex", "project.clj repository corp (:username :creds :gpg, :password :creds :gpg)")}, []string{"lookbehind"}},
		{"the map wins over :creds :gpg", "ok", creds, `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg :username "lit"}]]`,
			[]model.Credential{cred("corp", "repo.example.com", "lit", "project.clj repository corp (:password :creds :gpg)")}, []string{"lookbehind"}},
		{"per-value :gpg", "ok", creds, `:repositories [["corp" {:url "https://repo.example.com/maven" :username :gpg :password [:env/missing :gpg]}]]`,
			[]model.Credential{cred("corp", "repo.example.com", "exact", "project.clj repository corp (:username :gpg, :password :gpg)")}, []string{"lookbehind"}},
		{"entry without the key", "ok", creds, `:repositories [["corp" {:url "https://nexus.test/m2" :username :gpg}]]`, nil,
			[]string{"lookbehind", "repository corp: no credentials sent: :username not resolved: :gpg (the entry has no :username)"}},
		{"no entry matches", "ok", creds, `:repositories [["corp" {:url "https://none.test/m2" :creds :gpg}]]`, nil,
			[]string{"lookbehind", "repository corp: no credentials sent: :username not resolved: :creds :gpg (no entry in "}},
		{"gpg fails", "fail", creds, `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]]`, nil,
			[]string{"repository corp: no credentials sent: :username not resolved: :creds :gpg (", "credentials.clj.gpg could not be decrypted: ", "failed (exit status 2))"}},
		{"no file", "ok", "", `:repositories [["corp" {:url "https://repo.example.com/maven" :username :gpg :password :env}]]`, nil,
			[]string{"repository corp: no credentials sent: :username not resolved: :gpg (", "credentials.clj.gpg does not exist)"}},
		{"not a map", "ok", "[1 2]", `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]]`, nil,
			[]string{"credentials.clj.gpg: the credentials are not a literal map; not used", "no credentials sent: :username not resolved: :creds :gpg (no entry in"}},
		{"unreadable", "ok", "{", `:repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]]`, nil,
			[]string{"credentials.clj.gpg does not hold a readable map"}},
		{"only decrypted when asked", "fail", creds, `:repositories [["corp" {:url "https://repo.example.com/maven" :username "u" :password :env}]]`,
			[]model.Credential{cred("corp", "repo.example.com", "u", "project.clj repository corp (:password :env)")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeGPG(t, tc.mode, tc.credentials)
			p := extractString(t, "(defproject app \"1\" :dependencies [[a/a \"1\"]]\n "+tc.repos+")")
			var got []model.Credential
			if p.Build != nil {
				got = p.Build.Credentials
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			warnings := strings.Join(p.Warnings, "\n")
			for _, w := range tc.warnings {
				if !strings.Contains(warnings, w) {
					t.Errorf("warnings %q lack %q", p.Warnings, w)
				}
			}
			if tc.warnings == nil && len(p.Warnings) > 0 {
				t.Errorf("warnings %q", p.Warnings)
			}
			exported, _ := json.Marshal(p)
			for _, text := range []string{string(exported), warnings, fmt.Sprintf("%v %+v", p, p.Build)} {
				if strings.Contains(text, secret) {
					t.Errorf("a secret leaked: %s", text)
				}
			}
		})
	}
}

func TestGPGTimeout(t *testing.T) {
	useFakeGPG(t, "hang", "{}")
	old := gpgTimeout
	gpgTimeout = 200 * time.Millisecond
	defer func() { gpgTimeout = old }()
	p := extractString(t, `(defproject app "1" :dependencies [[a/a "1"]] :repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]])`)
	if p.Build != nil || !strings.Contains(strings.Join(p.Warnings, "\n"), "timed out after 200ms") {
		t.Errorf("build %v, warnings %q", p.Build, p.Warnings)
	}
}

func TestGPGMissing(t *testing.T) {
	useFakeGPG(t, "ok", "{}")
	t.Setenv("LEIN_GPG", filepath.Join(t.TempDir(), "no-gpg"))
	p := extractString(t, `(defproject app "1" :dependencies [[a/a "1"]] :repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]])`)
	if p.Build != nil || !strings.Contains(strings.Join(p.Warnings, "\n"), "no-gpg was not found") {
		t.Errorf("build %v, warnings %q", p.Build, p.Warnings)
	}
}

func TestProfileAuth(t *testing.T) {
	t.Setenv("AUTH_PASS", secret)
	cred := func(id, host, user, source string) model.Credential {
		return model.Credential{RepositoryID: id, Host: host, Username: user, Password: secret, Source: source}
	}
	const profiles = `{:user {:plugins [[lein-ancient "1.0"]]}
 :auth {:repository-auth {#"repo\.example\.com" {:username "regex" :password :env/auth_pass}
                          "https://repo1.maven.org/maven2/" {:username "central" :password "` + secret + `"}
                          #"(?=x)" {:username "never"}}}}`
	for _, tc := range []struct {
		name     string
		files    map[string]string // in Leiningen's home
		env      map[string]string
		repos    string
		want     []model.Credential
		warnings []string
	}{
		{"regex and exact URL, defaults too", map[string]string{"profiles.clj": profiles}, nil,
			`:repositories [["corp" "https://repo.example.com/maven"]]`,
			[]model.Credential{
				cred("central", "repo1.maven.org", "central", "Leiningen repository central (:auth profile in %s)"),
				cred("corp", "repo.example.com", "regex", "Leiningen repository corp (:auth profile in %s, :password :env/auth_pass)"),
			}, []string{`credentials pattern #"(?=x)" uses Java regex syntax Go cannot read`}},
		{"the profile wins over the map", map[string]string{"profiles.clj": profiles}, nil,
			`:repositories [["corp" {:url "https://repo.example.com/maven" :username "mine" :password "mine"}]]`,
			[]model.Credential{
				cred("central", "repo1.maven.org", "central", "Leiningen repository central (:auth profile in %s)"),
				cred("corp", "repo.example.com", "regex", "project.clj repository corp (:auth profile in %s, :password :env/auth_pass)"),
			}, []string{"Java regex"}},
		{"profiles.d", map[string]string{"profiles.d/auth.clj": `{:repository-auth {#"corp" {:username "d" :password "` + secret + `"}}}`}, nil,
			`:repositories [["corp" {:url "https://corp.example.com/maven" :username "mine"}]]`,
			[]model.Credential{cred("corp", "corp.example.com", "d", "project.clj repository corp (:auth profile in %s)")}, nil},
		{"LEIN_NO_USER_PROFILES", map[string]string{"profiles.clj": profiles}, map[string]string{"LEIN_NO_USER_PROFILES": ""},
			`:repositories [["corp" "https://repo.example.com/maven"]]`, nil, nil},
		{"no :auth profile", map[string]string{"profiles.clj": `{:user {}}`}, nil,
			`:repositories [["corp" "https://repo.example.com/maven"]]`, nil, nil},
		{":auth without :repository-auth", map[string]string{"profiles.clj": `{:auth {}}`, "profiles.d/auth.clj": `{:repository-auth {#"corp" {:username "d"}}}`}, nil,
			`:repositories [["corp" "https://repo.example.com/maven"]]`, nil, nil},
		{"unreadable", map[string]string{"profiles.clj": `{:auth {:repository-auth {#"x" {:password "` + secret + `"`}, nil,
			`:repositories [["corp" "https://repo.example.com/maven"]]`, nil, []string{"profiles.clj cannot be read; its :auth profile is not used"}},
		{"not a map", map[string]string{"profiles.clj": `{:auth {:repository-auth (computed)}}`}, nil,
			`:repositories [["corp" "https://repo.example.com/maven"]]`, nil, []string{"profiles.clj: the credentials are not a literal map; not used"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := useFakeGPG(t, "fail", "")
			for name, content := range tc.files {
				path := filepath.Join(home, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			dir := write(t, "(defproject app \"1\" :dependencies [[a/a \"1\"]]\n "+tc.repos+")")
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var got []model.Credential
			if p.Build != nil {
				got = p.Build.Credentials
			}
			var want []model.Credential
			for _, c := range tc.want {
				for name := range tc.files {
					c.Source = fmt.Sprintf(c.Source, filepath.Join(home, filepath.FromSlash(name)))
				}
				want = append(want, c)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
			checkWarnings(t, p.Warnings, tc.warnings)
			if strings.Contains(fmt.Sprint(p.Warnings), secret) {
				t.Errorf("a secret leaked: %q", p.Warnings)
			}
			// jvmup export reads none of it.
			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil || skipped.Build != nil || len(skipped.Warnings) > 0 {
				t.Errorf("SkipBuildConfig: %v %v %q", err, skipped.Build, skipped.Warnings)
			}
		})
	}
}

func TestLeinHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("LEIN_HOME", "")
	dot, xdg := filepath.Join(home, ".lein"), filepath.Join(home, ".config", "leiningen")
	if got := leinHome(); got != dot {
		t.Errorf("neither exists: %q", got)
	}
	if err := os.MkdirAll(xdg, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := leinHome(); got != xdg {
		t.Errorf("XDG only: %q", got)
	}
	if err := os.MkdirAll(dot, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := leinHome(); got != dot {
		t.Errorf("both: %q", got)
	}
	other := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", other)
	os.Remove(dot)
	if got := leinHome(); got != dot {
		t.Errorf("XDG_CONFIG_HOME without leiningen: %q", got)
	}
	t.Setenv("LEIN_HOME", other)
	if got := leinHome(); got != other {
		t.Errorf("LEIN_HOME: %q", got)
	}
}
