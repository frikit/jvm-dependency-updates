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
			name: "the wrapper file comes last",
			files: map[string]string{
				"local.properties":               "bld.repo.corp.username=erin\n",
				"lib/bld/bld-wrapper.properties": "bld.repo.corp=https://wrapper.example.com/maven\nbld.repo.corp.username=wrapper\nbld.repo.corp.password=s3cret-w\n",
			},
			want:    []string{"corp wrapper.example.com erin:s3cret-w"},
			corpURL: "https://wrapper.example.com/maven",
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
