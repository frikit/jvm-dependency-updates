package main

import (
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A build tool that prints a settings.xml password and a -D password of
// MAVEN_OPTS in plain prose, which no pattern finds: jvmup knows the values,
// and no output has them, in any form, whatever the command, format and
// -v (#46).
func TestKnownSecretsLeaveNoOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake mvn is a shell script")
	}
	const pass, opt = "Pr0se Secret/42", "Env0ptSecret"
	repo := newFakeRepo(t, repoFiles(meta("org.junit.jupiter", "junit-jupiter", "5.11.4", "5.12.0")))
	e2eHome(t, map[string]string{".m2/settings.xml": settingsXML(serverXML("corp", "deployer", pass), mirrorXML("all", "*", repo.URL+"/"))})
	t.Setenv("MAVEN_OPTS", "-Dcorp.password="+opt)
	basic := base64.StdEncoding.EncodeToString([]byte("deployer:" + pass))
	dir := t.TempDir()
	pom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.4</version></dependency></dependencies>
</project>`
	if err := os.WriteFile(filepath.Join(dir, "pom.xml"), []byte(pom), 0o600); err != nil {
		t.Fatal(err)
	}
	mvn := filepath.Join(t.TempDir(), "mvn")
	script := "#!/bin/sh\necho \"[ERROR] the server said no to " + pass + " and " + url.QueryEscape(pass) + " (Basic " + basic + ")\"\n" +
		"echo \"[ERROR] options were " + opt + "\" >&2\nexit 1\n"
	if err := os.WriteFile(mvn, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"export"}, {"export", "-v"},
		{"check"}, {"check", "-v"}, {"check", "--format", "json"}, {"check", "-v", "--format", "markdown"},
	} {
		r := cli(t, append(args, "--command", mvn, dir)...)
		all := r.stdout + r.stderr
		if !strings.Contains(all, "the server said no to ***") && !strings.Contains(all, `the server said no to ***`) {
			t.Errorf("%q: exit %d, the output was not read\n%s%s", args, r.code, r.stdout, r.stderr)
		}
		for _, s := range []string{pass, url.QueryEscape(pass), url.PathEscape(pass), basic, opt} {
			if strings.Contains(all, s) {
				t.Errorf("%q: %q in the output\n%s%s", args, s, r.stdout, r.stderr)
			}
		}
	}
}
