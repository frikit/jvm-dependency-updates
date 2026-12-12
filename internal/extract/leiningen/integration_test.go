package leiningen

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// TestIntegrationGPG decrypts credentials.clj.gpg with the real gpg, in a
// throwaway GNUPGHOME with a key that has no passphrase.
func TestIntegrationGPG(t *testing.T) {
	if os.Getenv("JVMUP_INTEGRATION") != "1" {
		t.Skip("set JVMUP_INTEGRATION=1")
	}
	if runtime.GOOS == "windows" {
		t.Skip("gpg's GNUPGHOME handling is not tested on Windows")
	}
	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg is not installed")
	}
	// A short path: gpg-agent's socket lives in GNUPGHOME.
	gnupg, err := os.MkdirTemp("", "g")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(gnupg)
	if err := os.Chmod(gnupg, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GNUPGHOME", gnupg)
	t.Setenv("LEIN_GPG", "")
	defer func() {
		// Stop this GNUPGHOME's agent only, never the user's.
		kill := exec.Command("gpgconf", "--kill", "all")
		kill.Env = append(os.Environ(), "GNUPGHOME="+gnupg)
		kill.Run()
	}()
	home := t.TempDir()
	t.Setenv("LEIN_HOME", home)
	plain := filepath.Join(t.TempDir(), "credentials.clj")
	if err := os.WriteFile(plain, []byte(`{#"repo\.example\.com" {:username "gpg-user" :password "`+secret+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--batch", "--passphrase", "", "--quick-gen-key", "jvmup-test@example.invalid", "default", "default", "never"},
		{"--batch", "--yes", "--trust-model", "always", "--recipient", "jvmup-test@example.invalid", "--output", filepath.Join(home, "credentials.clj.gpg"), "--encrypt", plain},
	} {
		if out, err := exec.CommandContext(context.Background(), "gpg", args...).CombinedOutput(); err != nil {
			t.Fatalf("gpg %v: %v\n%s", args, err, out)
		}
	}
	p := extractString(t, `(defproject app "1" :dependencies [[a/a "1"]] :repositories [["corp" {:url "https://repo.example.com/maven" :creds :gpg}]])`)
	want := []model.Credential{{RepositoryID: "corp", Host: "repo.example.com", Username: "gpg-user", Password: secret,
		Source: "project.clj repository corp (:username :creds :gpg, :password :creds :gpg)"}}
	if p.Build == nil || !reflect.DeepEqual(p.Build.Credentials, want) || len(p.Warnings) > 0 {
		t.Errorf("build %v, warnings %q", p.Build, p.Warnings)
	}
}
