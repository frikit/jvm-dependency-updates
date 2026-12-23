package bld

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const credsBuild = `package com.example;
public class AppBuild extends Project {
    public AppBuild() {
        repositories = List.of(MAVEN_CENTRAL, repository("corp"), repository("https://open.example.com/maven"));
        scope(compile).include(dependency("org.json:json:20250517"));
    }
}
`

func TestCredentials(t *testing.T) {
	for _, tc := range []struct {
		name      string
		files     map[string]string
		bld       string // ~/.bld/bld.properties
		rife2     string // ~/.rife2/bld.properties
		rife2File string // the file RIFE2_PROPERTIES_FILE names
		env       map[string]string
		// want lists "id host user:password" per credential.
		want     []string
		corpURL  string
		warnings []string
	}{
		{
			name:    "local.properties",
			files:   map[string]string{"local.properties": "bld.repo.corp=https://corp.example.com:8443/maven\nbld.repo.corp.username=alice\nbld.repo.corp.password=s3cret-a\n"},
			want:    []string{"corp corp.example.com:8443 alice:s3cret-a"},
			corpURL: "https://corp.example.com:8443/maven",
		},
		{
			// As java.util.Properties reads them (#10); the URL is trimmed.
			name:    "unicode escapes decoded, trailing space kept in credentials only",
			files:   map[string]string{"local.properties": "bld.repo.corp=https://corp.example.com/maven \nbld.repo.corp.username=\\u0061lice\nbld.repo.corp.password=p\\u0040ss \n"},
			want:    []string{"corp corp.example.com alice:p@ss "},
			corpURL: "https://corp.example.com/maven",
		},
		{
			// bld reads its property files as UTF-8: a lone Latin-1 byte is
			// U+FFFD (#14).
			name:    "property files are UTF-8",
			files:   map[string]string{"local.properties": "bld.repo.corp=https://corp.example.com/maven\nbld.repo.corp.username=\xc3\xa9mile\nbld.repo.corp.password=s3cret-\xe9\n"},
			want:    []string{"corp corp.example.com \u00e9mile:s3cret-\uFFFD"},
			corpURL: "https://corp.example.com/maven",
		},
		{
			name:    "local.properties wins over the user's bld.properties",
			files:   map[string]string{"local.properties": "bld.repo.corp.password=s3cret-local\n"},
			bld:     "bld.repo.corp=https://corp.example.com/maven\nbld.repo.corp.username=bob\nbld.repo.corp.password=s3cret-home\n",
			want:    []string{"corp corp.example.com bob:s3cret-local"},
			corpURL: "https://corp.example.com/maven",
		},
		{
			name:    "~/.rife2 when ~/.bld has no file",
			rife2:   "bld.repo.corp=https://corp.example.com/maven\nbld.repo.corp.username=carol\nbld.repo.corp.password=s3cret-c\n",
			want:    []string{"corp corp.example.com carol:s3cret-c"},
			corpURL: "https://corp.example.com/maven",
		},
		{
			name:    "~/.rife2 is not read when ~/.bld has a file",
			bld:     "bld.repo.corp=https://corp.example.com/maven\n",
			rife2:   "bld.repo.corp.username=carol\nbld.repo.corp.password=s3cret-c\n",
			corpURL: "https://corp.example.com/maven",
		},
		{
			name:      "RIFE2_PROPERTIES_FILE, then environment variables",
			rife2File: "bld.repo.corp=https://corp.example.com/maven\nbld.repo.corp.username=dave\n",
			env:       map[string]string{"bld.repo.corp.username": "ignored", "bld.repo.corp.password": "s3cret-env"},
			want:      []string{"corp corp.example.com dave:s3cret-env"},
			corpURL:   "https://corp.example.com/maven",
		},
		{
			// Only the wrapper reads it, for extensions (see TestExtensionCredentials).
			name: "the build does not read the wrapper file",
			files: map[string]string{
				"local.properties":               "bld.repo.corp.username=erin\n",
				"lib/bld/bld-wrapper.properties": "bld.repo.corp=https://wrapper.example.com/maven\nbld.repo.corp.username=wrapper\nbld.repo.corp.password=s3cret-w\n",
			},
			warnings: []string{`repository "corp" is not a known bld repository or remote URL`},
		},
		{
			name: "system properties win: JAVA_TOOL_OPTIONS < JDK_JAVA_OPTIONS < bld.javaOptions",
			files: map[string]string{
				"local.properties":               "bld.repo.corp=https://local.example.com/maven\nbld.repo.corp.username=local\nbld.repo.corp.password=s3cret-l\n",
				"lib/bld/bld-wrapper.properties": `bld.javaOptions=-Xmx1g "-Dbld.repo.corp.password=s3cret j" -Dbld.repo.corp=https://opts.example.com/maven` + "\n",
			},
			env: map[string]string{
				"JAVA_TOOL_OPTIONS": "-Dbld.repo.corp.username=tool -Dbld.repo.corp=https://tool.example.com/maven",
				"JDK_JAVA_OPTIONS":  "-Dbld.repo.corp.username=jdk",
			},
			want:    []string{"corp opts.example.com jdk:s3cret j"},
			corpURL: "https://opts.example.com/maven",
		},
		{
			// The JVM reads _JAVA_OPTIONS after its command line (#158).
			name: "system properties win: bld.javaOptions < _JAVA_OPTIONS",
			files: map[string]string{
				"local.properties":               "bld.repo.corp=https://local.example.com/maven\nbld.repo.corp.username=local\nbld.repo.corp.password=s3cret-l\n",
				"lib/bld/bld-wrapper.properties": `bld.javaOptions=-Dbld.repo.corp.password=s3cret-j -Dbld.repo.corp=https://opts.example.com/maven` + "\n",
			},
			env:     map[string]string{"_JAVA_OPTIONS": "-Dbld.repo.corp.password=s3cret-late -Dbld.repo.corp=https://late.example.com/maven"},
			want:    []string{"corp late.example.com local:s3cret-late"},
			corpURL: "https://late.example.com/maven",
		},
		{
			name:    "a username alone is not sent",
			files:   map[string]string{"local.properties": "bld.repo.corp=https://corp.example.com/maven\nbld.repo.corp.username=frank\nbld.repo.corp.password=\n"},
			corpURL: "https://corp.example.com/maven",
		},
		{
			name:     "unreadable local.properties",
			files:    map[string]string{"local.properties/x": ""},
			warnings: []string{"local.properties cannot be read; its properties are not used"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"src/bld/java/com/example/AppBuild.java": credsBuild, "bld": "#!/bin/sh\n"}
			for k, v := range tc.files {
				files[k] = v
			}
			dir := write(t, files)
			home := t.TempDir()
			for path, content := range map[string]string{".bld/bld.properties": tc.bld, ".rife2/bld.properties": tc.rife2, "rife2.properties": tc.rife2File} {
				if content != "" {
					writeFile(t, filepath.Join(home, filepath.FromSlash(path)), content)
				}
			}
			env := map[string]string{}
			for k, v := range tc.env {
				env[k] = v
			}
			if tc.rife2File != "" {
				env["RIFE2_PROPERTIES_FILE"] = filepath.Join(home, "rife2.properties")
			}
			lookup := func(name string) (string, bool) {
				v, ok := env[name]
				return v, ok
			}
			p, err := Extractor{}.extract(dir, extract.Options{}, home, lookup)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			if p.Build != nil {
				for _, c := range p.Build.Credentials {
					got = append(got, c.RepositoryID+" "+c.Host+" "+c.Username+":"+c.Password)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("credentials %q, want %q", got, tc.want)
			}
			corpURL := ""
			for _, r := range p.Modules[0].Repositories {
				if r.ID == "corp" {
					corpURL = r.URL
				}
			}
			if corpURL != tc.corpURL {
				t.Errorf("corp at %q, want %q", corpURL, tc.corpURL)
			}
			warnings := strings.Join(p.Warnings, "\n")
			for _, w := range tc.warnings {
				if !strings.Contains(warnings, w) {
					t.Errorf("warnings %q lack %q", p.Warnings, w)
				}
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

			skipped, err := Extractor{}.extract(dir, extract.Options{SkipBuildConfig: true}, home, lookup)
			if err != nil {
				t.Fatal(err)
			}
			if skipped.Build != nil || !reflect.DeepEqual(skipped.Modules, p.Modules) {
				t.Errorf("SkipBuildConfig: build %v, modules changed: %v", skipped.Build, !reflect.DeepEqual(skipped.Modules, p.Modules))
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialsFromProcessEnvironment(t *testing.T) {
	dir := write(t, map[string]string{
		"src/bld/java/com/example/AppBuild.java": credsBuild,
		"bld":                                    "#!/bin/sh\n",
		"lib/bld/bld-wrapper.properties":         "bld.repositories=corp\nbld.extension-x=com.example:ext:1.0\n",
	})
	props := filepath.Join(t.TempDir(), "rife2.properties")
	writeFile(t, props, "bld.repo.corp=https://corp.example.com/maven\nbld.repo.corp.username=gina\nbld.repo.corp.password=s3cret-g\n")
	t.Setenv("RIFE2_PROPERTIES_FILE", props)
	// An empty home, so the machine's ~/.bld/bld.properties cannot win.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// The build class and the wrapper's extension repositories share one.
	want := []model.Credential{{RepositoryID: "corp", Host: "corp.example.com", Username: "gina", Password: "s3cret-g",
		Source: "bld properties bld.repo.corp.username and .password"}}
	if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, want) {
		t.Errorf("build %v", p.Build)
	}
}

// creds renders a project's credentials as "id host user:password".
func creds(p *model.Project) []string {
	var got []string
	if p.Build != nil {
		for _, c := range p.Build.Credentials {
			got = append(got, c.RepositoryID+" "+c.Host+" "+c.Username+":"+c.Password)
		}
	}
	return got
}

// Credentials written in a build class (#9).
func TestCodeCredentials(t *testing.T) {
	const class = `package com.example;
public class AppBuild extends Project {
    static final String USER = "carol";
    public AppBuild() {
        repositories = List.of(
            repository("https://a.example.com/m2", "alice", "s3cret-a"),
            new Repository("https://b.example.com/m2", "bob", property("b.pass")),
            repository("corp").withCredentials(USER, property("missing.pass", "s3cret-default")),
            MAVEN_CENTRAL.withCredentials(property("c.user"), property("c.pass")),
            new Repository("https://d.example.com/m2").withCredentials(null, "s3cret-d"),
            repository("https://e.example.com/m2", "erin", "s3cret-" + computed()),
            repository("https://f.example.com/m2", "frank", property("missing")),
            new Repository("https://g.example.com/m2"),
            new Repository(location(), "u", "s3cret-g"),
            repository("https://h.example.com/m2", "x"),
            new Repository("a", "b"),
            repository(REPO),
            repository(String.format("https://u:s3cret-x@h.example.com/%s", x)));
        scope(compile).include(dependency("org.json:json:20250517"));
    }
}
`
	dir := write(t, map[string]string{
		"bld":              "#!/bin/sh\n",
		buildClass:         class,
		"local.properties": "b.pass=s3cret-b\nbld.repo.corp=https://corp.example.com/m2\nbld.repo.corp.username=prop\nbld.repo.corp.password=s3cret-prop\nc.user=central-user\nc.pass=s3cret-c\n",
	})
	p, err := Extractor{}.extract(dir, extract.Options{}, "", noEnv)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://a.example.com/m2 a.example.com alice:s3cret-a",
		"https://b.example.com/m2 b.example.com bob:s3cret-b",
		"corp corp.example.com carol:s3cret-default",
		"MAVEN_CENTRAL repo1.maven.org central-user:s3cret-c",
	}
	if got := creds(p); !reflect.DeepEqual(got, want) {
		t.Errorf("credentials %q, want %q", got, want)
	}
	var urls []string
	for _, r := range p.Modules[0].Repositories {
		urls = append(urls, r.URL)
	}
	if len(urls) != 8 {
		t.Errorf("repositories %q", urls)
	}
	warnings := strings.Join(p.Warnings, "\n")
	for _, w := range []string{
		"AppBuild.java:11: repository https://e.example.com/m2: credentials computed by code (an expression); none are sent",
		"AppBuild.java:12: repository https://f.example.com/m2: property missing is not set; no credentials are sent",
		"AppBuild.java:14: repository location is computed by code",
		"AppBuild.java:15: repository(...) with 2 arguments is not a bld repository",
		"AppBuild.java:16: new Repository(...) with 2 arguments",
		"AppBuild.java:17: repository(...) is computed by code (unresolved variable REPO)",
		"AppBuild.java:18: repository(...) is computed by code (an expression)",
	} {
		if !strings.Contains(warnings, w) {
			t.Errorf("warnings %q lack %q", p.Warnings, w)
		}
	}
	if len(p.Warnings) != 7 {
		t.Errorf("warnings %q", p.Warnings)
	}
	for _, c := range p.Build.Credentials[:1] {
		if c.Source != "bld build code credentials for repository https://a.example.com/m2 (src/bld/java/com/example/AppBuild.java:6)" {
			t.Errorf("source %q", c.Source)
		}
	}
	exported, _ := json.Marshal(p)
	for _, leak := range []string{string(exported), warnings, fmt.Sprintf("%v %+v", p, p.Build)} {
		if strings.Contains(leak, "s3cret") {
			t.Errorf("secret leaked: %s", leak)
		}
	}
	skipped, err := Extractor{}.extract(dir, extract.Options{SkipBuildConfig: true}, "", noEnv)
	if err != nil || skipped.Build != nil || !reflect.DeepEqual(skipped.Modules, p.Modules) {
		t.Errorf("SkipBuildConfig: %v %v", err, skipped.Build)
	}
}

// The bld wrapper resolves extensions with bld-wrapper.properties above its
// own system properties and the build's sources.
func TestExtensionCredentials(t *testing.T) {
	dir := write(t, map[string]string{
		"lib/bld/bld-wrapper.properties": "bld.version=2.2.0\nbld.extension-x=com.example:ext:1.0\nbld.repositories=corp,other\n" +
			"bld.repo.corp=https://wrapper.example.com/m2\nbld.repo.corp.username=wrapper\n" +
			"bld.javaOptions=-Dbld.repo.corp.password=s3cret-build-only\n",
		"local.properties": "bld.repo.corp.password=s3cret-local\nbld.repo.other=https://other.example.com/m2\nbld.repo.other.username=o\nbld.repo.other.password=s3cret-file\n",
	})
	env := map[string]string{"JAVA_TOOL_OPTIONS": "-Dbld.repo.other.password=s3cret-tool"}
	p, err := Extractor{}.extract(dir, extract.Options{}, "", func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"corp wrapper.example.com wrapper:s3cret-local", "other other.example.com o:s3cret-tool"}
	if got := creds(p); !reflect.DeepEqual(got, want) {
		t.Errorf("credentials %q, want %q", got, want)
	}
}

func TestSplitOptions(t *testing.T) {
	for in, want := range map[string][]string{
		"":                                   nil,
		` -Xmx1g  "-Da=b c" -Dq=\"x\" 'y' z`: {"-Xmx1g", "-Da=b c", `-Dq="x"`, "'y'", "z"},
		`-Dpath=C:\dir\x "`:                  {`-Dpath=C:\dir\x`, ""},
	} {
		if got := splitOptions(in); !reflect.DeepEqual(got, want) {
			t.Errorf("splitOptions(%q) = %q, want %q", in, got, want)
		}
	}
}
