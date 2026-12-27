//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A named pipe in place of a build file does not hang jvmup (#284).
func TestNamedPipes(t *testing.T) {
	t.Setenv("PATH", "") // no installed build tool runs
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct{ pipe, file, content, want string }{
		{"module.yaml", "", "", "module.yaml: not a regular file"},
		{"libs.versions.toml", "module.yaml", "product: jvm/app\ndependencies:\n  - $libs.a\n", "libs.versions.toml: not a regular file"},
		{"bleep.yaml", "", "", "bleep.yaml: not a regular file"},
		{"jeka.properties", "", "", "jeka.properties: not a regular file"},
		{"ivy.xml", "", "", "ivy.xml: not a regular file"},
		{"lib/bld/bld-wrapper.properties", "bld", "#!/bin/sh\n", "bld-wrapper.properties: not a regular file"},
		{"build.mill", "", "", "build.mill: not a regular file"},
		{"build.sbt", "", "", "build.sbt: not a regular file"},
		// Files that a build names for the lookups.
		{"c.json", ".scala-jvmopts", "-Dscala-cli.config=c.json\n", ""},
		{"d/credentials.properties", ".scala-jvmopts", "-Dcoursier.config-dir=d\n", ""},
		{"c.json", "pants.toml", "[GLOBAL]\npants_version = \"2.33.2\"\n[coursier]\njvm_options = [\"-Dscala-cli.config=c.json\"]\n", ""},
		{"c.json", ".bazelrc", "common --repo_env=SCALA_CLI_CONFIG=c.json --repo_env=NETRC=c.json --repo_env=COURSIER_CREDENTIALS=c.json\n", ""},
		{".bazelrc", "MODULE.bazel", "module(name = 'a')\n", "no rules_jvm_external"},
		{".bazelversion", "MODULE.bazel", "module(name = 'a')\n", "no rules_jvm_external"},
		{"BUILD", ".plzconfig", "[please]\n", "no maven_jar rules found"},
		{".mvn/maven.config", "pom.xml", "<project/>", "maven.config: not a regular file"},
		{"pom.xml", "", "", "no supported build found"},
		{"build.gradle", "settings.gradle", "", "build.gradle: not a regular file"},
		{"d/mirror.properties", ".scala-jvmopts", "-Dcoursier.config-dir=d\n", ""},
		{"gradle.properties", "build.gradle", "", "gradle.properties: not a regular file"},
		{"project/build.properties", "build.sbt", "", "build.properties: not a regular file"},
		{".scala-jvmopts", "a.scala", "//> using dep a:b:1\n", `"b"`},
	} {
		t.Run(tc.pipe+" "+tc.file, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range []string{tc.pipe, tc.file} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			// The paths in the files are those of dir.
			files := map[string]string{tc.file: strings.NewReplacer("=c.json", "="+dir+"/c.json", "=d\n", "="+dir+"/d\n").Replace(tc.content)}
			command := "export"
			switch tc.file {
			case ".scala-jvmopts":
				files["a.scala"] = "//> using repository http://127.0.0.1:1\n//> using dep a:b:1\n"
			case "pants.toml":
				files["BUILD"] = "jvm_artifact(name='b', group='a', artifact='b', version='1')\n"
				files["pants.toml"] += "repos = [\"http://127.0.0.1:1\"]\n"
			case ".bazelrc":
				files["MODULE.bazel"] = "maven = use_extension('@rules_jvm_external//:extensions.bzl', 'maven')\nmaven.install(artifacts = ['a:b:1'], repositories = ['http://127.0.0.1:1'])\n"
			}
			if len(files) > 1 {
				command = "check"
			}
			delete(files, "")
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := syscall.Mkfifo(filepath.Join(dir, tc.pipe), 0o600); err != nil {
				t.Skip(err)
			}
			done := make(chan string, 1)
			go func() {
				var out, errOut bytes.Buffer
				run([]string{command, dir}, &out, &errOut)
				done <- out.String() + errOut.String()
			}()
			select {
			case got := <-done:
				if !strings.Contains(got, tc.want) {
					t.Errorf("got %s", got)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("jvmup waits for the pipe")
			}
		})
	}
}
