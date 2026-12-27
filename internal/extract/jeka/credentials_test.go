package jeka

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

func TestCredentials(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   map[string]string
		global  string // ~/.jeka/global.properties
		environ []string
		// want lists "id host user:password" per credential.
		want     []string
		repos    []string // repository URLs, when they matter
		warnings []string
	}{
		{
			name: "URL items share jeka.repos.download credentials",
			files: map[string]string{"jeka.properties": `jeka.repos.download=https://a.example.com/maven, https://b.example.com:8443/maven, mavenCentral
jeka.repos.download.username=alice
jeka.repos.download.password=s3cret-a
`},
			// JeKa sends a URL repository Basic authentication twice
			// (observed with 0.11.79).
			want: []string{"https://a.example.com/maven a.example.com alice:s3cret-a then Authorization=Basic YWxpY2U6czNjcmV0LWE=",
				"https://b.example.com:8443/maven b.example.com:8443 alice:s3cret-a then Authorization=Basic YWxpY2U6czNjcmV0LWE="},
		},
		{
			// As java.util.Properties reads them (#10); the URL is trimmed.
			name: "unicode escapes decoded, trailing space kept in credentials only",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven  \n" +
				"jeka.repos.corp.username=\\u0062ob\njeka.repos.corp.password=p\\u0040ss \n"},
			want: []string{"corp corp.example.com bob:p@ss "},
		},
		{
			name:  "system properties win: JAVA_TOOL_OPTIONS < JDK_JAVA_OPTIONS < JEKA_OPTS",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://file.example.com/maven\njeka.repos.corp.username=file\njeka.repos.corp.password=s3cret-file\n"},
			environ: []string{`JAVA_TOOL_OPTIONS=-Djeka.repos.corp=https://tool.example.com/maven "-Djeka.repos.corp.password=s3cret tool"`,
				"JDK_JAVA_OPTIONS=-Djeka.repos.corp.username=jdk -Djeka.repos.corp.password=s3cret-jdk",
				"JEKA_OPTS=-Djeka.repos.corp.password=s3cret-opts -Dignored=x", "jeka.repos.corp.username=env"},
			// JEKA_OPTS is one argument: the password is all of it after the =.
			want:  []string{"corp tool.example.com jdk:s3cret-opts -Dignored=x"},
			repos: []string{"https://tool.example.com/maven"},
		},
		{
			// The JVM reads _JAVA_OPTIONS after its command line (#158).
			name:  "system properties win: JEKA_OPTS < _JAVA_OPTIONS",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://file.example.com/maven\njeka.repos.corp.username=file\njeka.repos.corp.password=s3cret-file\n"},
			environ: []string{"JEKA_OPTS=-Djeka.repos.corp.password=s3cret-opts",
				"_JAVA_OPTIONS=-Djeka.repos.corp.password=s3cret-late -Djeka.repos.corp=https://late.example.com/maven"},
			want:  []string{"corp late.example.com file:s3cret-late"},
			repos: []string{"https://late.example.com/maven"},
		},
		{
			name:    "jekaGithub: GITHUB_TOKEN wins",
			files:   map[string]string{"jeka.properties": "jeka.repos.download=jekaGithub, mavenCentral\njeka.repos.jekaGithub.username=me\njeka.repos.jekaGithub.password=s3cret-pat\njeka.repos.mavenCentral.username=ignored\n"},
			environ: []string{"GITHUB_TOKEN=s3cret-token"},
			want:    []string{"jekaGithub maven.pkg.github.com GITHUB_TOKEN:s3cret-token"},
		},
		{
			name:    "jekaGithub: properties, a blank token does not count",
			files:   map[string]string{"jeka.properties": "jeka.repos.download=jekaGithub\njeka.repos.jekaGithub.username=me\njeka.repos.jekaGithub.password=s3cret-pat\n"},
			environ: []string{"GITHUB_TOKEN= "},
			want:    []string{"jekaGithub maven.pkg.github.com me:s3cret-pat"},
		},
		{
			name: "named repository has its own",
			files: map[string]string{"jeka.properties": `jeka.repos.download=corp, https://open.example.com/maven
jeka.repos.corp=https://corp.example.com/maven
jeka.repos.corp.username=bob
jeka.repos.corp.password=${corp.pass}
corp.pass=s3cret-b
`},
			want: []string{"corp corp.example.com bob:s3cret-b"},
		},
		{
			name:    "environment variables, also in dotted form, win over the files",
			files:   map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\njeka.repos.corp.username=file-user\n"},
			environ: []string{"JEKA_REPOS_CORP_PASSWORD=s3cret-env", "jeka.repos.corp.username=env-user", "NOEQUALS"},
			want:    []string{"corp corp.example.com env-user:s3cret-env"},
		},
		{
			name:    "dotted form does not keep the case of a name",
			files:   map[string]string{"jeka.properties": "jeka.repos.download=myRepo\njeka.repos.myRepo=https://corp.example.com/maven\n"},
			environ: []string{"JEKA_REPOS_MYREPO_USERNAME=env-user"},
		},
		{
			name:   "global.properties is the last source, for URLs as well",
			files:  map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp.password=s3cret-local\n"},
			global: "jeka.repos.corp=https://global.example.com/maven\njeka.repos.corp.username=carol\njeka.repos.corp.password=s3cret-global\n",
			want:   []string{"corp global.example.com carol:s3cret-local"},
			repos:  []string{"https://global.example.com/maven"},
		},
		{
			name:    "JEKA_USER_HOME moves global.properties",
			files:   map[string]string{"jeka.properties": "jeka.repos.download=https://corp.example.com/maven\n", "jekahome/global.properties": "jeka.repos.download.username=dave\njeka.repos.download.password=s3cret-d\n"},
			environ: []string{"JEKA_USER_HOME=<root>/jekahome"},
			want:    []string{"https://corp.example.com/maven corp.example.com dave:s3cret-d then Authorization=Basic ZGF2ZTpzM2NyZXQtZA=="},
		},
		{
			name: "parent jeka.properties is inherited",
			files: map[string]string{
				"jeka.properties":     "jeka.repos.corp.username=erin\njeka.repos.corp.password=s3cret-e\n",
				"app/jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\n",
			},
			want: []string{"corp corp.example.com erin:s3cret-e"},
		},
		{
			name:  "username without password",
			files: map[string]string{"jeka.properties": "jeka.repos.download=https://corp.example.com/maven\njeka.repos.download.username=frank\n"},
			want:  []string{"https://corp.example.com/maven corp.example.com frank: then Authorization=Basic ZnJhbms6"},
		},
		{
			name:     "undefined placeholder sends nothing",
			files:    map[string]string{"jeka.properties": "jeka.repos.download=https://corp.example.com/maven\njeka.repos.download.username=gina\njeka.repos.download.password=${missing.secret}\n"},
			warnings: []string{"jeka.repos.download.password uses an undefined property; no credentials are sent to repository https://corp.example.com/maven"},
		},
		{
			// JkRepoCredentials.toAuthorizationHeader: only both blank send nothing (#14).
			name:  "password without username",
			files: map[string]string{"jeka.properties": "jeka.repos.download=https://corp.example.com/maven\njeka.repos.download.password=s3cret-h\n"},
			want:  []string{"https://corp.example.com/maven corp.example.com : Authorization=Basic OnMzY3JldC1o then Authorization=Basic OnMzY3JldC1o"},
		},
		{
			name:  "blank username and password send nothing",
			files: map[string]string{"jeka.properties": "jeka.repos.download=https://corp.example.com/maven\njeka.repos.download.username=\\  \njeka.repos.download.password=\n"},
		},
		{
			name: "headers of URL items (#14)",
			files: map[string]string{"jeka.properties": "jeka.repos.download=https://a.example.com/maven, mavenCentral\n" +
				"jeka.repos.download.headers.Authorization=Bearer s3cret-t\njeka.repos.download.headers.X-Team=a b\njeka.repos.mavenCentral.headers.X-No=s3cret-n\n"},
			want: []string{"https://a.example.com/maven a.example.com : Authorization=Bearer s3cret-t X-Team=a b"},
		},
		{
			// JeKa puts Basic over the Authorization header of a URL, twice,
			// and sends a named repository both, Basic first (observed with
			// 0.11.79).
			name: "Basic authentication and an Authorization header",
			files: map[string]string{"jeka.properties": "jeka.repos.download=https://a.example.com/maven, corp\njeka.repos.corp=https://corp.example.com/maven\n" +
				"jeka.repos.download.username=u\njeka.repos.download.password=s3cret-p\njeka.repos.download.headers.authorization=Bearer s3cret-t\njeka.repos.download.headers.X-Token=s3cret-x\n" +
				"jeka.repos.corp.username=v\njeka.repos.corp.password=s3cret-q\njeka.repos.corp.headers.Authorization=Bearer s3cret-c\n"},
			want: []string{"https://a.example.com/maven a.example.com u:s3cret-p X-Token=s3cret-x then Authorization=Basic dTpzM2NyZXQtcA==", "corp corp.example.com v:s3cret-q then Authorization=Bearer s3cret-c"},
		},
		{
			name:    "named repository: password only, header from the environment",
			files:   map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\njeka.repos.corp.password=s3cret-q\n"},
			environ: []string{"JEKA_REPOS_CORP_HEADERS_AUTHORIZATION=Bearer s3cret-e"},
			want:    []string{"corp corp.example.com : Authorization=Basic OnMzY3JldC1x then Authorization=Bearer s3cret-e"},
		},
		{
			name: "headers of named repositories from every source",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp, jekaGithub\njeka.repos.corp=https://corp.example.com/maven\n" +
				"_jeka.repos.corp.headers.X-Own=s3cret-own\njeka.repos.corp.headers.X-Sys=file\njeka.repos.jekaGithub.headers.X-Gh=s3cret-gh\n"},
			global:  "jeka.repos.corp.headers.X-Global=s3cret-global\n",
			environ: []string{"JEKA_OPTS=-Djeka.repos.corp.headers.X-Sys=s3cret-sys", "JEKA_REPOS_CORP_HEADERS_TOKEN=s3cret-env"},
			want: []string{"corp corp.example.com : Token=s3cret-env X-Global=s3cret-global X-Own=s3cret-own X-Sys=s3cret-sys",
				"jekaGithub maven.pkg.github.com : X-Gh=s3cret-gh"},
		},
		{
			name: "headers that cannot be sent",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\n" +
				"jeka.repos.corp.headers.X-Missing=${missing.secret}\njeka.repos.corp.headers.Bad\\ Name=s3cret-b\njeka.repos.corp.headers.X-Ok=s3cret-ok\n"},
			want: []string{"corp corp.example.com : X-Ok=s3cret-ok"},
			warnings: []string{"jeka.repos.corp.headers.X-Missing uses an undefined property; it is not sent to repository corp",
				`jeka.repos.corp.headers.Bad Name is not a valid HTTP header; it is not sent to repository corp`},
		},
		{
			// JeKa appends jeka.cmd._append* to its command line, where -D
			// sets a system property over all others (#14).
			name: "-D options in jeka.cmd._append",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\njeka.repos.corp.username=u\n" +
				"jeka.repos.corp.password=s3cret-file\njeka.cmd._append=-Djeka.repos.corp.password=s3cret-app other\n" +
				"jeka.cmd._append.2=\"-Djeka.repos.corp.headers.X-T=s3cret t\" -Dno.value\n"},
			environ: []string{"JEKA_OPTS=-Djeka.repos.corp.password=s3cret-opts"},
			want:    []string{"corp corp.example.com u:s3cret-app X-T=s3cret t"},
		},
		{
			// JeKa 0.11.73 and later send credentials at once, whatever the realm.
			name:  "realm is not waited for",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\njeka.repos.corp.username=u\njeka.repos.corp.password=s3cret-p\njeka.repos.corp.realm=Corp\n"},
			want:  []string{"corp corp.example.com u:s3cret-p"},
		},
		{
			// JeKa loads .properties files from an InputStream: ISO-8859-1 (#14).
			name: "properties files are ISO-8859-1",
			files: map[string]string{"jeka.properties": "jeka.repos.download=corp\njeka.repos.corp=https://corp.example.com/maven\n" +
				"jeka.repos.corp.username=\xe9t\xe9\njeka.repos.corp.password=s3cret-\xc3\xa9\n"},
			want: []string{"corp corp.example.com \u00e9t\u00e9:s3cret-\u00c3\u00a9"},
		},
		{
			name:  "URL user info is not used",
			files: map[string]string{"jeka.properties": "jeka.repos.download=https://ivan:s3cret-i@corp.example.com/maven\n"},
			repos: []string{"https://corp.example.com/maven"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := write(t, tc.files)
			root := dir
			if _, err := os.Stat(filepath.Join(dir, "app")); err == nil {
				root = filepath.Join(dir, "app")
			}
			home := t.TempDir()
			if tc.global != "" {
				writeTo(t, filepath.Join(home, ".jeka", "global.properties"), tc.global)
			}
			var environ []string
			for _, kv := range tc.environ {
				environ = append(environ, strings.ReplaceAll(kv, "<root>", dir))
			}
			p, err := Extractor{}.extract(root, extract.Options{}, home, environ)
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
					if c.ExtraAuthorization != "" {
						line += " then Authorization=" + c.ExtraAuthorization
					}
					if c.Realm != "" || c.Optional {
						line += " held"
					}
					got = append(got, line)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("credentials %q, want %q", got, tc.want)
			}
			if tc.repos != nil {
				var urls []string
				for _, r := range p.Modules[0].Repositories {
					urls = append(urls, r.URL)
				}
				if !reflect.DeepEqual(urls, tc.repos) {
					t.Errorf("repositories %q, want %q", urls, tc.repos)
				}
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
				if strings.Contains(leak, "s3cret") {
					t.Errorf("secret leaked: %s", leak)
				}
			}

			skipped, err := Extractor{}.extract(root, extract.Options{SkipBuildConfig: true}, home, environ)
			if err != nil {
				t.Fatal(err)
			}
			if skipped.Build != nil || len(skipped.Warnings) > len(p.Warnings) {
				t.Errorf("SkipBuildConfig: build %v, warnings %q", skipped.Build, skipped.Warnings)
			}
			extract.MoveUserinfo(skipped)
			if !reflect.DeepEqual(skipped.Modules, p.Modules) {
				t.Errorf("SkipBuildConfig changed the modules")
			}
		})
	}
}

func writeTo(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGlobalProperties(t *testing.T) {
	dir := write(t, map[string]string{"jeka.properties": "jeka.repos.download=corp\n"})

	t.Run("unreadable", func(t *testing.T) {
		home := t.TempDir()
		// A directory where the file should be cannot be read.
		if err := os.MkdirAll(filepath.Join(home, ".jeka", "global.properties"), 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := Extractor{}.extract(dir, extract.Options{}, home, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(p.Warnings, "\n"), "global.properties cannot be read") {
			t.Errorf("warnings %q", p.Warnings)
		}
	})

	t.Run("no home", func(t *testing.T) {
		p, err := Extractor{}.extract(dir, extract.Options{}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if p.Build != nil {
			t.Errorf("build %v", p.Build)
		}
	})

	t.Run("through the process environment", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "jh")
		writeTo(t, filepath.Join(home, "global.properties"), "jeka.repos.corp=https://corp.example.com/maven\n")
		t.Setenv("JEKA_USER_HOME", home)
		t.Setenv("JEKA_REPOS_CORP_USERNAME", "env-user")
		t.Setenv("JEKA_REPOS_CORP_PASSWORD", "s3cret-env")
		p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
		if err != nil {
			t.Fatal(err)
		}
		want := []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Username: "env-user", Password: "s3cret-env",
			Source: "JeKa properties jeka.repos.corp.username and .password"}}
		if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, want) {
			t.Errorf("build %v", p.Build)
		}
	})
}

// The environment and global.properties are read for repositories only: the
// machine's variables must not change the versions jvmup reports.
func TestEnvironmentOnlyForRepositories(t *testing.T) {
	dir := write(t, map[string]string{
		"jeka.properties":   "jeka.version=0.11.75\njeka.classpath=dev.jeka:springboot-plugin\n",
		"jeka.project.deps": "[compile]\ncom.example:lib:${lib.version}\n",
	})
	home := t.TempDir()
	writeTo(t, filepath.Join(home, ".jeka", "global.properties"), "lib.version=9.9\n")
	p, err := Extractor{}.extract(dir, extract.Options{}, home, []string{"JEKA_VERSION=1.0.0", "LIB_VERSION=2.0"})
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, d := range p.Modules[0].Dependencies {
		versions = append(versions, d.Artifact+":"+d.Version)
	}
	want := []string{"jeka-core:0.11.75", "springboot-plugin:0.11.75", "lib:${lib.version}"}
	if !reflect.DeepEqual(versions, want) {
		t.Errorf("versions %q, want %q", versions, want)
	}
}

// The -D options of jeka.cmd._append reach the build's Java system
// properties, which JeKa's HttpClient reads: its proxy and its limits
// (#167). jvmup export reads none.
func TestAppendedProperties(t *testing.T) {
	dir := write(t, map[string]string{"jeka.properties": "jeka.repos.download=https://repo.example/maven\n" +
		"jeka.cmd._append=-Dhttp.proxyHost=proxy.example -Xmx1g\njeka.cmd._append.2=\"-Dhttp.proxyPassword=s3cret p\"\n"})
	p, err := Extractor{}.extract(dir, extract.Options{}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Build == nil || !reflect.DeepEqual(p.Build.AppendedProperties, model.JVMProperties{"http.proxyHost": "proxy.example", "http.proxyPassword": "s3cret p"}) {
		t.Errorf("build %#v", p.Build)
	}
	if p, err := (Extractor{}).extract(dir, extract.Options{SkipBuildConfig: true}, t.TempDir(), nil); err != nil || p.Build != nil {
		t.Errorf("export: %v, %v", p.Build, err)
	}
	if p, err := (Extractor{}).extract(write(t, map[string]string{"jeka.properties": "jeka.repos.download=https://repo.example/maven\n"}), extract.Options{}, t.TempDir(), nil); err != nil || p.Build != nil && p.Build.AppendedProperties != nil {
		t.Errorf("no options: %v, %v", p.Build, err)
	}
}
