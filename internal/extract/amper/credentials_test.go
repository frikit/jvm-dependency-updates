package amper

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestCredentials(t *testing.T) {
	absFile := filepath.Join(write(t, map[string]string{"abs.properties": "u=abs-user\np=abs-secret\n"}), "abs.properties")
	for _, tc := range []struct {
		name  string
		files map[string]string
		// want lists "id host user:password" per credential.
		want     []string
		warnings []string
	}{
		{
			name: "relative to the module file",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com:8443/maven
    credentials:
      file: ./local.properties
      usernameKey: corp.user
      passwordKey: corp.pass
`,
				"local.properties": "corp.user=alice\ncorp.pass = s3cret\n",
			},
			want: []string{"corp repo.example.com:8443 alice:s3cret"},
		},
		{
			// As java.util.Properties reads them (#10).
			name: "unicode escapes decoded, trailing space kept",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/maven
    credentials:
      file: ./local.properties
      usernameKey: corp.user
      passwordKey: corp.pass
`,
				"local.properties": "corp.user=\\u0061lice\ncorp.pass=p\\u0040ss \n",
			},
			want: []string{"corp repo.example.com alice:p@ss "},
		},
		{
			// Amper reads the file with Kotlin's bufferedReader(): UTF-8 (#14).
			name: "credentials file is UTF-8",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/maven
    credentials:
      file: ./local.properties
      usernameKey: corp.user
      passwordKey: corp.pass
`,
				"local.properties": "corp.user=\xc3\xa9mile\ncorp.pass=s3cret-\xe9\n",
			},
			want: []string{"corp repo.example.com \u00e9mile:s3cret-\uFFFD"},
		},
		{
			name: "id defaults to the url; template path relative to the template",
			files: map[string]string{
				"module.yaml": "apply:\n  - templates/t.module-template.yaml\n",
				"templates/t.module-template.yaml": `repositories:
  - url: https://repo.example.com/maven
    credentials:
      file: creds.properties
      usernameKey: u
      passwordKey: p
`,
				"templates/creds.properties": "u=bob\np=s3cret-pw\n",
			},
			want: []string{"https://repo.example.com/maven repo.example.com bob:s3cret-pw"},
		},
		{
			name: "project root and absolute paths, in submodules",
			files: map[string]string{
				"project.yaml": "modules:\n  - a\n  - b\n  - c\n",
				"a/module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: //secrets/repo.properties
      usernameKey: u
      passwordKey: p
`,
				"b/module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: //secrets/repo.properties
      usernameKey: u
      passwordKey: p
`,
				"c/module.yaml": fmt.Sprintf(`repositories:
  - id: other
    url: https://other.example.com/
    credentials:
      file: %q
      usernameKey: u
      passwordKey: p
`, filepath.ToSlash(absFile)),
				"secrets/repo.properties": "u=carol\np=s3cret-pw\n",
			},
			// a and b declare the same credential once.
			want: []string{"corp repo.example.com carol:s3cret-pw", "other other.example.com abs-user:abs-secret"},
		},
		{
			name: "a later entry with the same id replaces the credentials",
			files: map[string]string{
				"module.yaml": `apply:
  - t.module-template.yaml
repositories:
  - id: corp
    url: https://repo.example.com/
`,
				"t.module-template.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: local.properties
      usernameKey: u
      passwordKey: p
`,
				"local.properties": "u=dave\np=s3cret-pw\n",
			},
		},
		{
			name: "resolve false sends nothing",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    resolve: false
    credentials:
      file: local.properties
      usernameKey: u
      passwordKey: p
`,
				"local.properties": "u=erin\np=s3cret-pw\n",
			},
		},
		{
			name: "missing file",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: missing.properties
      usernameKey: u
      passwordKey: p
`,
			},
			warnings: []string{"repository corp: credentials file ", "missing.properties cannot be read; none are sent"},
		},
		{
			name: "missing key",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: local.properties
      usernameKey: u
      passwordKey: nope
`,
				"local.properties": "u=frank\np=s3cret\n",
			},
			warnings: []string{"local.properties has no nope; none are sent"},
		},
		{
			name: "incomplete block",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: local.properties
`,
				"local.properties": "u=frank\np=s3cret\n",
			},
			warnings: []string{"line 4: repository corp: credentials need file, usernameKey and passwordKey; none are sent"},
		},
		{
			name: "empty username is not sent",
			files: map[string]string{
				"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: local.properties
      usernameKey: u
      passwordKey: p
`,
				"local.properties": "u=\np=s3cret\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, tc.files)
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if p.Build != nil {
				for _, c := range p.Build.Credentials {
					got = append(got, c.RepositoryID+" "+c.Host+" "+c.Username+":"+c.Password)
					if strings.Contains(c.Source, c.Password) {
						t.Errorf("source %q holds the password", c.Source)
					}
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
			for _, secret := range []string{"s3cret", "abs-secret"} {
				if strings.Contains(warnings, secret) || strings.Contains(fmt.Sprint(p.Build), secret) || strings.Contains(fmt.Sprintf("%v %+v", p, p), secret) {
					t.Errorf("%s leaked", secret)
				}
			}
			exported, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"s3cret", "abs-secret"} {
				if strings.Contains(string(exported), secret) {
					t.Errorf("model holds %s: %s", secret, exported)
				}
			}

			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil {
				t.Fatal(err)
			}
			again, _ := json.Marshal(skipped)
			if skipped.Build != nil || len(skipped.Warnings) > len(p.Warnings) {
				t.Errorf("SkipBuildConfig: build %v, warnings %q", skipped.Build, skipped.Warnings)
			}
			if !reflect.DeepEqual(skipped.Modules, p.Modules) {
				t.Errorf("SkipBuildConfig changed the modules:\n%s\n%s", again, exported)
			}
		})
	}
}

func TestCredentialSourceAndString(t *testing.T) {
	dir := write(t, map[string]string{
		"module.yaml": `repositories:
  - id: corp
    url: https://repo.example.com/
    credentials:
      file: local.properties
      usernameKey: corp.user
      passwordKey: corp.pass
`,
		"local.properties": "corp.user=alice\ncorp.pass=top-secret\n",
	})
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := p.Build.Credentials[0]
	want := "module.yaml repository corp (" + filepath.Join(dir, "local.properties") + " keys corp.user and corp.pass)"
	if c.Source != want {
		t.Errorf("source %q, want %q", c.Source, want)
	}
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%#v", c), fmt.Sprint(p.Build), fmt.Sprint([]model.Credential{c})} {
		if strings.Contains(s, "top-secret") {
			t.Errorf("%s shows the password", s)
		}
	}
}
