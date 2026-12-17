package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// When jvmup cannot tell what Bazel's repository environment holds, it
// sends no ~/.netrc or coursier credentials for the build, warns, and a
// dependency it does not find is unchecked rather than missing.
func TestBazelUncertainEnvironment(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC", "BAZELRC")
	var sent []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, _ := r.BasicAuth()
		sent = append(sent, user)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// A backslash in an rc file escapes the next character, and on Windows
	// the rule reads USERPROFILE.
	homeVar := "HOME"
	if runtime.GOOS == "windows" {
		homeVar = "USERPROFILE"
	}
	envRC := "common --repo_env=" + homeVar + "=" + filepath.ToSlash(home) + "\n"
	writeFiles(t, home, map[string]string{".netrc": "machine " + u.Hostname() + " login nu password np\n", "env.bazelrc": envRC})
	const ignored = "common --noincompatible_repo_env_ignores_action_env\n"
	for _, tc := range []struct {
		name, version, rc, bazelrc string
		uncertain                  string // "" when jvmup knows the environment
		stop                       string
	}{
		{name: "a known environment", version: "9.3.3", rc: ignored},
		{name: "--action_env==HOME", version: "9.3.3", rc: ignored + "common --action_env==HOME\n",
			uncertain: "--action_env==HOME removes a variable from the repository environment"},
		{name: "--action_env==HOME that Bazel 9 ignores", version: "9.3.3", rc: "common --action_env==HOME\n"},
		{name: "--action_env==HOME in Bazel 8", version: "8.9.0", rc: "common --action_env==HOME\n",
			uncertain: "--action_env==HOME removes a variable from the repository environment"},
		// Bazel 9 reads the comma-separated files BAZELRC names after the
		// home folder's (checked with 9.3.3, also a relative path and an
		// empty item); Bazel 8 does not.
		{name: "BAZELRC on Bazel 9", version: "9.3.3", bazelrc: ",env.bazelrc"},
		{name: "BAZELRC on Bazel 8", version: "8.9.0", bazelrc: "missing.bazelrc"},
		{name: "a missing BAZELRC file on Bazel 9", version: "9.3.3", bazelrc: "missing.bazelrc",
			stop: "Bazel stops: Unable to read .bazelrc file '"},
		{name: "BAZELRC with an unknown Bazel version", version: "7a3f0c1d2e4b5a6978897a6b5c4d3e2f1a0b9c8d", bazelrc: filepath.Join(home, "env.bazelrc"),
			uncertain: "BAZELRC is set, which Bazel reads from 9.0 only, and the Bazel version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{".bazelversion": tc.version + "\n", ".bazelrc": tc.rc})
			if tc.bazelrc != "" {
				// Relative to the workspace, where Bazel runs.
				writeFiles(t, dir, map[string]string{"env.bazelrc": envRC})
				t.Setenv("BAZELRC", tc.bazelrc)
			} else {
				unsetEnv(t, "BAZELRC")
			}
			sent = nil
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: dir, BazelResolver: "coursier", Build: &model.BuildConfig{
				RulesJVMExternal: "6.7", BazelNetrc: map[string]string{"r": "coursier"}}})
			versions, err := c.Versions(context.Background(), model.Repository{ID: "r", URL: s.URL + "/m2"}, "g", "a")
			switch {
			case tc.stop != "":
				if err == nil || !strings.Contains(err.Error(), tc.stop) {
					t.Errorf("error %v, want %q", err, tc.stop)
				}
			case tc.uncertain != "":
				if strings.Contains(strings.Join(sent, ","), "nu") {
					t.Errorf("sent %q", sent)
				}
				if err == nil || !strings.Contains(err.Error(), tc.uncertain) {
					t.Errorf("a miss: %v %v, want unchecked with %q", versions, err, tc.uncertain)
				}
				if w := strings.Join(c.Warnings(), "\n"); !strings.Contains(w, tc.uncertain) {
					t.Errorf("warnings %q", w)
				}
			default:
				if err != nil || len(versions) != 0 {
					t.Errorf("a miss: %v %v", versions, err)
				}
				// coursier asks again with them after the 404 (#44).
				if !strings.Contains(strings.Join(sent, ","), "nu") {
					t.Errorf("sent %q, want nu", sent)
				}
			}
		})
	}
}

// The pin's -Duser.home names the resolvers' ~/.netrc only as an absolute
// path: an empty or relative one is read from the pin's working directory,
// which jvmup does not know (Netrc.java in rules_jvm_external 7.2).
func TestBazelResolverRelativeHome(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC", "BAZELRC")
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFiles(t, home, map[string]string{".netrc": "machine repo.example.com login u password p\n"})
	for _, value := range []string{"", "relative/home"} {
		t.Setenv("JAVA_TOOL_OPTIONS", "-Duser.home="+value)
		c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
			BazelNetrc: map[string]string{"r": "resolver"}}})
		c.once.Do(c.init)
		if c.initErr != nil {
			t.Fatal(c.initErr)
		}
		if len(c.settings.netrcResolver) != 0 {
			t.Errorf("-Duser.home=%s: credentials %v", value, c.settings.netrcResolver)
		}
		if why := c.settings.withheldFor("r"); !strings.Contains(why, "-Duser.home is not an absolute path") {
			t.Errorf("-Duser.home=%s: %q", value, why)
		}
	}
}

// Without the system's user database jvmup reads /etc/passwd only, which
// gives the JVM's account home only when nsswitch.conf takes passwd from
// files alone.
func TestNsswitchFilesOnly(t *testing.T) {
	for text, want := range map[string]bool{
		"passwd: files\n": true,
		"# comment\npasswd:\tfiles # local\ngroup: files sss\n": true,
		"passwd: files [NOTFOUND=return]\n":                     true,
		"passwd: files systemd\n":                               false,
		"passwd: sss files\n":                                   false,
		"passwd: compat\n":                                      false,
		"group: files\n":                                        false,
		"":                                                      false,
	} {
		if got := nsswitchFilesOnly(text); got != want {
			t.Errorf("nsswitchFilesOnly(%q) = %v, want %v", text, got, want)
		}
	}
}

// A repository that installs with different resolvers share is looked up
// once: only when their proxies agree for it.
func TestBazelMixedRoutes(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC", "BAZELRC")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer s.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	lookup := func() error {
		c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
			BazelResolvers: map[string]string{"shared": model.BazelMixedResolvers}}})
		_, err := c.Versions(context.Background(), model.Repository{ID: "shared", URL: "https://repo.example.invalid/m2"}, "g", "a")
		return err
	}
	// http_proxy reaches rules_jvm_external's coursier, not the pin's JVM.
	t.Setenv("https_proxy", "http://proxy.example.invalid:3128")
	if err := lookup(); err == nil || !strings.Contains(err.Error(), "different proxies") {
		t.Errorf("proxies that differ: %v", err)
	}
	unsetEnv(t, "https_proxy")
	if err := lookup(); err != nil && strings.Contains(err.Error(), "different proxies") {
		t.Errorf("no proxies: %v", err)
	}
}
