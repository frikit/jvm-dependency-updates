package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A value of the build that may hold a password is in no output: the
// folder of the Maven wrapper's distribution is named after distributionUrl,
// which may hold a user and password or a signed URL's token (#159); an
// option's name stands for its value (#167).
func TestMavenValuesNotShown(t *testing.T) {
	const wrapper = ".mvn/wrapper/maven-wrapper.properties"
	const unlisted = "the Maven wrapper's distribution folder in "
	type testCase struct{ name, file, content, want string }
	var cases []testCase
	for _, url := range []string{
		"https://ci:Zq9?secret@repo.example/maven/apache-maven-3.9.9-bin.zip",
		"https://ci:Zq9#secret@repo.example/maven/apache-maven-3.9.9-bin.zip",
		"https://ci:a/Zq9?secret@repo.example/maven/apache-maven-3.9.9-bin.zip",
		"https://ci:a/Zq9secret@repo.example",
		"https://ci:Zq9secret%ZZ@repo.example",
		"https://ci:Zq9secret",
		"ci:Zq9secret@repo.example",
		"ci/Zq9secret",
		"Zq9secret",
		// The script-only wrapper takes what follows the last slash, without
		// what follows its last dot (#167).
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=a/Zq9secret",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=a/Zq9secret.x",
		`https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=a/Zq9secret\b.x`,
		// Its end is also the start of the file name.
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=Zq9secret/a",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip#a/Zq9secret",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=Zq9secret.x",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip;sig=Zq9secret",
		"https://repo.example/maven/apache-maven-3.9.9-bin;sig=Zq9secret.zip",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip%3Fsig%3DZq9secret",
		"https://repo.example/maven/Zq9secret@apache-maven-3.9.9-bin.zip",
	} {
		cases = append(cases, testCase{url, wrapper, "distributionUrl=" + url + "\n", unlisted})
	}
	// No path: maven-wrapper.jar names no folder.
	for _, url := range []string{"https://ci:Zq9secret@repo.example", "https://Zq9secret"} {
		cases = append(cases, testCase{url, wrapper, "distributionUrl=" + url + "\n", ""})
	}
	// A URL whose path ends with a file name of its own: the folder is named,
	// the rest of the URL is not.
	for _, url := range []string{
		"https://ci:Zq9secret@repo.example/maven/apache-maven-3.9.9-bin.zip",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip?sig=Zq9secret",
		"https://repo.example/maven/apache-maven-3.9.9-bin.zip#Zq9secret",
	} {
		cases = append(cases, testCase{url, wrapper, "distributionUrl=" + url + "\n", "apache-maven-3.9.9 cannot be listed"})
	}
	// An option's value may hold the rest of its line (#167).
	for _, content := range []string{"-Daether.transport.http.redirectMode=ANY -Dcorp.pw=Zq9secret\n", "-Daether.transport.http.redirectMode=Zq9secret\n"} {
		cases = append(cases, testCase{content, ".mvn/maven.config", content, "aether.transport.http.redirectMode"})
	}
	for i, tc := range cases {
		// Not by name: the temporary folders have the test's name.
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			home := e2eHome(t, nil)
			for _, k := range []string{"MAVEN_OPTS", "MAVEN_ARGS", "MAVEN_HOME", "MAVEN_USER_HOME", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "MVNW_REPOURL",
				"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
				unsetenv(t, k)
			}
			dir := t.TempDir()
			for name, content := range map[string]string{tc.file: tc.content, "mvnw": "#!/bin/sh\n", "mvnw.cmd": ""} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.file == wrapper {
				dists := filepath.Join(home, ".m2", "wrapper", "dists")
				if err := os.MkdirAll(dists, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dists, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(dists, 0o755) })
				if _, err := os.ReadDir(dists); err == nil {
					t.Skip("the folder can be listed")
				}
			}
			model := filepath.Join(t.TempDir(), "model.json")
			if err := os.WriteFile(model, []byte(`{"schemaVersion": 1, "tool": "maven", "toolVersion": "3.10.3", "root": `+strconv.Quote(filepath.ToSlash(dir))+`, "modules": [{"name": "app",
				"dependencies": [{"group": "org.e2e", "artifact": "lib", "version": "1.0", "kind": "library"}],
				"repositories": [{"id": "corp", "url": "http://127.0.0.1:1/m2"}]}]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{"text", "json", "markdown"} {
				var stdout, stderr bytes.Buffer
				run([]string{"check", "--model", model, "--format", format}, &stdout, &stderr)
				if out := stdout.String() + stderr.String(); strings.Contains(out, "Zq9") || !strings.Contains(out, tc.want) {
					t.Errorf("%s: %s: want %q and no value:\n%s", tc.name, format, tc.want, out)
				}
			}
		})
	}
}
