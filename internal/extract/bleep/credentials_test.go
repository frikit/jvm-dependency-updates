package bleep

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const credsBuild = `$schema: https://raw.githubusercontent.com/oyvindberg/bleep/master/schema.json
$version: 0.0.13
resolvers:
  - https://repo.example.com/libs-release
  - name: corp
    type: maven
    uri: https://user:pw@corp.example.com:8443/maven/
  - type: ivy
    uri: https://ivy.example.com/ivy
projects:
  app:
    dependencies: com.example:lib:1.0
`

func TestCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string // config.yaml; "" for none
		// want lists "id host user:password" per credential.
		want     []string
		warnings []string
	}{
		{
			name: "exact URIs",
			config: `compileServerMode: NewEachInvocation
authentications:
  https://repo.example.com/libs-release:
    user: alice
    password: s3cret-a
  "https://user:pw@CORP.example.com:8443/maven/":
    user: bob
    password: s3cret-b
    headers:
      X-Token: s3cret-header
  HTTPS://ivy.example.com/ivy:
    user: carol
    password: s3cret-c
    realm: Ivy
`,
			want: []string{
				"https://repo.example.com/libs-release repo.example.com alice:s3cret-a",
				"corp corp.example.com:8443 bob:s3cret-b X-Token=s3cret-header",
				"https://ivy.example.com/ivy ivy.example.com carol:s3cret-c realm=Ivy",
			},
		},
		{
			// coursier holds these back until the repository asks (#14).
			name: "realm and optional",
			config: "authentications:\n  https://repo.example.com/libs-release:\n    user: alice\n    password: s3cret-a\n    optional: true\n" +
				"  https://ivy.example.com/ivy:\n    headers: {X-Token: s3cret-x}\n    realm: \"Corp Realm\"\n    optional: False\n",
			want: []string{"https://repo.example.com/libs-release repo.example.com alice:s3cret-a optional",
				"https://ivy.example.com/ivy ivy.example.com : X-Token=s3cret-x realm=Corp Realm"},
		},
		{
			// bleep passes them on to a redirect's location by default,
			// over HTTPS only (#37).
			name: "passOnRedirect and httpsOnly",
			config: "authentications:\n  https://repo.example.com/libs-release:\n    user: alice\n    password: s3cret-a\n    passOnRedirect: false\n    httpsOnly: TRUE\n" +
				"  https://ivy.example.com/ivy:\n    user: carol\n    password: s3cret-c\n    httpsOnly: False\n" +
				"  \"https://user:pw@CORP.example.com:8443/maven/\":\n    user: bob\n    password: s3cret-b\n    passOnRedirect: maybe\n",
			want: []string{"https://repo.example.com/libs-release repo.example.com alice:s3cret-a no-pass-on-redirect",
				"https://ivy.example.com/ivy ivy.example.com carol:s3cret-c http-too"},
			warnings: []string{"authentication for https://CORP.example.com:8443/maven/: passOnRedirect is not true or false; the authentication is not used"},
		},
		{
			name: "unreadable realm or optional",
			config: "authentications:\n  https://repo.example.com/libs-release:\n    user: alice\n    password: s3cret-a\n    optional: yes\n" +
				"  https://ivy.example.com/ivy:\n    user: u\n    password: s3cret-p\n    realm: [s3cret-r]\n",
			warnings: []string{"authentication for https://repo.example.com/libs-release: optional is not true or false; the authentication is not used",
				"authentication for https://ivy.example.com/ivy: realm is not a string; the authentication is not used"},
		},
		{
			name: "a trailing slash or another path does not match",
			config: `authentications:
  https://repo.example.com/libs-release/:
    user: alice
    password: s3cret-a
  https://corp.example.com:8443/maven/:
    user: bob
    password: s3cret-b
  https://ivy.example.com/IVY:
    user: carol
    password: s3cret-c
`,
		},
		{
			// coursier builds Basic authentication from both or none.
			name:     "user without password",
			config:   "authentications:\n  https://repo.example.com/libs-release:\n    user: dave\n",
			warnings: []string{"config.yaml: line 2: authentication for https://repo.example.com/libs-release has a user or a password alone; bleep sends no Basic authentication"},
		},
		{
			name: "header authentication (#9)",
			config: "authentications:\n  https://repo.example.com/libs-release:\n    headers:\n      Authorization: Bearer s3cret-t\n      X-Team: \"a b\"\n" +
				"  https://ivy.example.com/ivy:\n    user: u\n    password: s3cret-p\n    headers: {x-token: s3cret-x}\n",
			want: []string{"https://repo.example.com/libs-release repo.example.com : Authorization=Bearer s3cret-t X-Team=a b",
				"https://ivy.example.com/ivy ivy.example.com u:s3cret-p X-Token=s3cret-x"},
		},
		{
			name: "headers that cannot be sent",
			config: "authentications:\n  https://repo.example.com/libs-release:\n    headers:\n      \"Bad Name\": s3cret-1\n      X-Nested: {a: s3cret-2}\n      X-Ok: \"s3cret-3\"\n" +
				"  https://ivy.example.com/ivy:\n    headers: [s3cret-4]\n",
			want: []string{"https://repo.example.com/libs-release repo.example.com : X-Ok=s3cret-3"},
			warnings: []string{`authentication for https://repo.example.com/libs-release: header "Bad Name" is not a valid HTTP header`,
				`authentication for https://repo.example.com/libs-release: header "X-Nested" is not a valid HTTP header`,
				"authentication for https://ivy.example.com/ivy: headers is not a map"},
		},
		{
			name:   "no authentications",
			config: "compileServerMode: Shared\n",
		},
		{
			name:     "invalid YAML is not quoted",
			config:   "authentications:\n  https://repo.example.com/libs-release:\n    user: s3cret-u\n    user: s3cret-u\n",
			warnings: []string{"config.yaml: line 4 cannot be read; its authentications are not used"},
		},
		{
			name:     "not a map",
			config:   "- s3cret-list\n",
			warnings: []string{"config.yaml cannot be read; its authentications are not used"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, map[string]string{"bleep.yaml": credsBuild})
			home := t.TempDir()
			cfg := filepath.Join(home, ".config", "bleep")
			if tc.config != "" {
				if err := os.MkdirAll(cfg, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p, err := Extractor{}.extract(dir, extract.Options{}, "linux", home, noEnv)
			if err != nil {
				t.Fatal(err)
			}
			extract.MoveUserinfo(p)
			var got []string
			if p.Build != nil {
				for _, c := range p.Build.Credentials {
					if c.FromURL != "" {
						continue // a URL's, which the lookups do not send
					}
					line := c.RepositoryID + " " + c.Host + " " + c.Username + ":" + c.Password
					for _, k := range slices.Sorted(maps.Keys(c.Headers)) {
						line += " " + k + "=" + c.Headers[k]
					}
					if c.Realm != "" {
						line += " realm=" + c.Realm
					}
					if c.Optional {
						line += " optional"
					}
					// bleep's defaults: passOnRedirect and httpsOnly true.
					if !c.PassOnRedirect {
						line += " no-pass-on-redirect"
					}
					if !c.HTTPSOnly {
						line += " http-too"
					}
					if !c.CoursierRedirects {
						t.Errorf("%s: not dropped on a redirect as coursier drops it", c.Source)
					}
					got = append(got, line)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("credentials %q, want %q", got, tc.want)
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
			exported, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, leak := range []string{string(exported), warnings, fmt.Sprintf("%v %+v", p, p.Build)} {
				if strings.Contains(leak, "s3cret") || strings.Contains(leak, "user:pw") {
					t.Errorf("secret leaked: %s", leak)
				}
			}
			if p.Build != nil {
				for _, c := range p.Build.Credentials {
					if strings.Contains(c.Source, "pw@") {
						t.Errorf("source %q holds user info", c.Source)
					}
				}
			}

			skipped, err := Extractor{}.extract(dir, extract.Options{SkipBuildConfig: true}, "linux", home, noEnv)
			if err != nil {
				t.Fatal(err)
			}
			if skipped.Build != nil || len(skipped.Warnings) > 0 {
				t.Errorf("SkipBuildConfig: build %v, warnings %q", skipped.Build, skipped.Warnings)
			}
			extract.MoveUserinfo(skipped)
			if !reflect.DeepEqual(skipped.Modules, p.Modules) {
				t.Errorf("SkipBuildConfig changed the modules")
			}
		})
	}
}

func TestConfigDir(t *testing.T) {
	env := func(vars map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			v, ok := vars[name]
			return v, ok
		}
	}
	for _, tc := range []struct {
		goos, home string
		vars       map[string]string
		want       string
	}{
		{"linux", "/home/u", nil, filepath.Join("/home/u", ".config", "bleep")},
		{"linux", "/home/u", map[string]string{"XDG_CONFIG_HOME": "/xdg"}, filepath.Join("/xdg", "bleep")},
		{"linux", "", nil, ""},
		{"darwin", "/Users/u", map[string]string{"XDG_CONFIG_HOME": "/xdg"}, filepath.Join("/Users/u", "Library", "Application Support", "build.bleep")},
		{"darwin", "", nil, ""},
		{"windows", `C:\Users\u`, map[string]string{"APPDATA": `C:\Users\u\AppData\Roaming`}, filepath.Join(`C:\Users\u\AppData\Roaming`, "bleep", "config")},
		{"windows", `C:\Users\u`, nil, ""},
	} {
		if got := configDir(tc.goos, tc.home, env(tc.vars)); got != tc.want {
			t.Errorf("configDir(%s, %q, %v) = %q, want %q", tc.goos, tc.home, tc.vars, got, tc.want)
		}
	}
}

func TestConfigEdgeCases(t *testing.T) {
	dir := write(t, map[string]string{"bleep.yaml": credsBuild})

	t.Run("unreadable", func(t *testing.T) {
		home := t.TempDir()
		// A directory where the file should be cannot be read.
		if err := os.MkdirAll(filepath.Join(home, "Library", "Application Support", "build.bleep", "config.yaml"), 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := Extractor{}.extract(dir, extract.Options{}, "darwin", home, noEnv)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(p.Warnings, "\n"), "config.yaml cannot be read") {
			t.Errorf("warnings %q", p.Warnings)
		}
	})

	t.Run("no remote resolvers", func(t *testing.T) {
		d := write(t, map[string]string{"bleep.yaml": "projects:\n  app:\n    dependencies: com.example:lib:1.0\n"})
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".config", "bleep", "config.yaml"), 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := Extractor{}.extract(d, extract.Options{}, "linux", home, noEnv)
		if err != nil {
			t.Fatal(err)
		}
		if p.Build != nil || len(p.Warnings) > 0 {
			t.Errorf("build %v, warnings %q", p.Build, p.Warnings)
		}
	})

	t.Run("through the process environment", func(t *testing.T) {
		// Each OS's location, so the test passes wherever it runs.
		base, home := t.TempDir(), t.TempDir()
		config := "authentications:\n  https://repo.example.com/libs-release:\n    user: erin\n    password: s3cret-e\n"
		for _, d := range []string{filepath.Join(base, "bleep"), filepath.Join(base, "bleep", "config"), filepath.Join(home, "Library", "Application Support", "build.bleep")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, "config.yaml"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("XDG_CONFIG_HOME", base)
		t.Setenv("APPDATA", base)
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
		if err != nil {
			t.Fatal(err)
		}
		want := []model.Credential{{RepositoryID: "https://repo.example.com/libs-release", Host: "repo.example.com", Username: "erin", Password: "s3cret-e",
			CoursierRedirects: true, PassOnRedirect: true, HTTPSOnly: true,
			Source: "bleep config.yaml authentication for https://repo.example.com/libs-release"}}
		if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, want) {
			t.Errorf("build %v", p.Build)
		}
	})
}

func TestSameURI(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://repo.example.com/x", "https://repo.example.com/x", true},
		{"HTTPS://Repo.Example.com/x", "https://repo.example.com/x", true},
		{"https://repo.example.com/x", "https://repo.example.com/x/", false},
		{"https://repo.example.com/X", "https://repo.example.com/x", false},
		{"https://repo.example.com:8443/x", "https://repo.example.com/x", false},
		{"https://u@repo.example.com/x", "https://repo.example.com/x", false},
		{"https://repo.example.com/x?a=1", "https://repo.example.com/x", false},
		{"https://repo.example.com/%zz", "https://repo.example.com/x", false},
	} {
		if got := sameURI(tc.a, tc.b); got != tc.want {
			t.Errorf("sameURI(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

// Resolvers with bleep's private schemes are searched at the HTTPS address
// bleep gives them (PrivateRepoScheme.toHttpsUri). Their token comes from
// gcloud, gh or glab, which jvmup does not run: a warning says how to give
// it (#14).
func TestPrivateSchemes(t *testing.T) {
	const build = `resolvers:
  - github://acme/libs
  - name: gar
    type: maven
    uri: artifactregistry://europe-maven.pkg.dev/proj/repo
  - gitlab://gitlab.example.com/api/v4/projects/42/packages/maven
  - GitHub://acme/other
projects:
  app:
    dependencies: com.example:lib:1.0
`
	dir := write(t, map[string]string{"bleep.yaml": build})
	home := t.TempDir()
	cfg := filepath.Join(home, ".config", "bleep")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	// Entries keyed by a private URI carry an account, never a password.
	config := "authentications:\n  artifactregistry://europe-maven.pkg.dev/proj:\n    account: me@example.com\n  github://acme/libs:\n    user: s3cret-u\n    password: s3cret-p\n"
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(name string) (string, bool) {
		if name == "JVMUP_REPO_GITLAB___GITLAB_EXAMPLE_COM_API_V4_PROJECTS_42_PACKAGES_MAVEN_PASSWORD" {
			return "s3cret-t", true
		}
		return "", false
	}
	p, err := Extractor{}.extract(dir, extract.Options{}, "linux", home, env)
	if err != nil {
		t.Fatal(err)
	}
	var repos []string
	for _, r := range p.Modules[0].Repositories {
		repos = append(repos, r.ID+" "+r.URL)
	}
	want := []string{
		"github://acme/libs https://maven.pkg.github.com/acme/libs",
		"gar https://europe-maven.pkg.dev/proj/repo",
		"gitlab://gitlab.example.com/api/v4/projects/42/packages/maven https://gitlab.example.com/api/v4/projects/42/packages/maven",
	}
	if len(repos) < 3 || !reflect.DeepEqual(repos[:3], want) {
		t.Errorf("repositories %q, want %q first", repos, want)
	}
	if p.Build != nil {
		t.Errorf("credentials %v for private resolvers", p.Build.Credentials)
	}
	warnings := strings.Join(p.Warnings, "\n")
	for _, w := range []string{
		"bleep sends resolver github://acme/libs the token that `gh auth token` prints, and jvmup does not run it; set JVMUP_REPO_GITHUB___ACME_LIBS_USERNAME=token and JVMUP_REPO_GITHUB___ACME_LIBS_PASSWORD to that token",
		"bleep sends resolver gar the token that `gcloud auth print-access-token` prints, and jvmup does not run it; set JVMUP_REPO_GAR_USERNAME=oauth2accesstoken and JVMUP_REPO_GAR_PASSWORD to that token",
	} {
		if !strings.Contains(warnings, w) {
			t.Errorf("warnings %q lack %q", p.Warnings, w)
		}
	}
	if strings.Contains(warnings, "gitlab://") || strings.Contains(warnings, "s3cret") {
		t.Errorf("warnings %q", p.Warnings)
	}
	// java.net.URI keeps the scheme's case: GitHub:// is no private scheme
	// to bleep.
	if strings.Contains(warnings, "GitHub://") {
		t.Errorf("GitHub:// taken as private: %q", p.Warnings)
	}
}
