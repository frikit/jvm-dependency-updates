package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The login in the options of a Kotlin script's @file:Repository goes after
// a 401 and before a settings.xml server's; the URL's own goes before it, and
// JVMUP_REPO_<ID>_* before all. Without one that can be sent nothing goes, and
// the 401 says why. No output has a password (observed with Kotlin 2.5.0)
// (#241).
func TestKotlinScriptOptions(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		mu.Lock()
		seen = append(seen, user+":"+pass)
		mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	id := strings.NewReplacer(":", "_", "/", "_").Replace(srv.URL + "/m2/")
	settings := "<settings><servers><server><id>" + id + "</id><username>srv</username><password>server-pass</password></server></servers></settings>"
	const login = `["username=own", "password=option-pass"]`
	for _, tc := range []struct {
		name, options string
		inURL, env    bool
		want, says    string
	}{
		{"a login", login, false, false, "own:option-pass", "credentials from the options of its @file:Repository were rejected"},
		{"a variable", `["username=own", "password=\$REPO_PASSWORD"]`, false, false, "own:variable-pass", "were rejected"},
		{"a username", `["username=own"]`, false, false, "own:null", "were rejected"},
		{"a variable that is not set", `["username=own", "password=\$NOT_SET"]`, false, false, "", "environment variable NOT_SET for the password is not set; set JVMUP_REPO_"},
		{"a password", `["password=option-pass"]`, false, false, "", "they have no username; set JVMUP_REPO_"},
		{"no login", `["foo=bar"]`, false, false, "srv:server-pass", "settings.xml server"},
		{"a login in the URL", login, true, false, "url:url-pass", "were rejected"},
		{"a variable that is not set, a login in the URL", `["username=own", "password=\$NOT_SET"]`, true, false, "", "environment variable NOT_SET for the password is not set"},
		{"a password, a login in the URL", `["password=option-pass"]`, true, false, "", "they have no username"},
		{"JVMUP_REPO_", `["password=option-pass"]`, false, true, "env:jvmup-pass", "JVMUP_REPO_"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e2eHome(t, map[string]string{".m2/settings.xml": settings})
			t.Setenv("REPO_PASSWORD", "variable-pass")
			unsetenv(t, "NOT_SET")
			at := srv.URL + "/m2/"
			if tc.inURL {
				at = strings.Replace(at, "://", "://url:url-pass@", 1)
			}
			want := []string{":", tc.want}
			if tc.want == "" {
				want = want[:1]
			}
			if tc.env {
				prefix := "JVMUP_REPO_" + strings.NewReplacer(":", "_", ".", "_").Replace(strings.TrimPrefix(srv.URL, "http://")) + "_"
				t.Setenv(prefix+"USERNAME", "env")
				t.Setenv(prefix+"PASSWORD", "jvmup-pass")
				want = want[1:]
			}
			dir := writeProject(t, map[string]string{"a.main.kts": `@file:Repository("` + at + `", options = ` + tc.options + ")\n@file:DependsOn(\"com.example:lib:1\")\n"})
			for _, args := range [][]string{{"check", dir}, {"check", "--format", "json", dir}, {"export", dir}} {
				mu.Lock()
				seen = nil
				mu.Unlock()
				r := cli(t, args...)
				out := r.stdout + r.stderr
				if strings.Contains(out, "-pass") {
					t.Errorf("%q shows a password:\n%s", args, out)
				}
				if args[0] == "export" {
					continue
				}
				if !slices.Equal(seen, want) {
					t.Errorf("%q sent %q, want %q", args, seen, want)
				}
				if !strings.Contains(out, tc.says) {
					t.Errorf("%q does not say %q:\n%s", args, tc.says, out)
				}
			}
		})
	}
}
